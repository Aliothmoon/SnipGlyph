//! 64-byte-aligned generational zero-copy mmap SoA snapshot format +
//! Win32 PrefetchVirtualMemory + append-only Delta WAL + in-memory DeltaOverlay.

use std::collections::HashMap;
use std::fs::{self, File, OpenOptions};
use std::io::{self, BufWriter, Read, Seek, SeekFrom, Write};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, Ordering};
use xxhash_rust::xxh3::{Xxh3, xxh3_64};

pub const SNAP_MAGIC: [u8; 4] = *b"SGI1";
// v2 drops unused first_child/next_sibling (-79 MiB) and compacts FRN table to 4B u32 slots (-236 MiB).
// v3 adds the cold ExtCols section (ctime/atime/attributes/security id) and stores recursive
// folder sizes in the size column.
pub const SNAP_VERSION: u32 = 3;
pub const HEADER_BYTES: usize = 256;
pub const SECTION_COUNT: usize = 7;
pub const ROOT_PARENT: u32 = u32::MAX;
pub const NO_LINK: u32 = u32::MAX;
pub const ORIG_SAME_AS_FOLDED: u32 = u32::MAX;

pub const FLAG_IS_DIR: u8 = 1 << 0;
pub const FLAG_HIDDEN: u8 = 1 << 1;
pub const FLAG_SYSTEM: u8 = 1 << 2;
pub const FLAG_SIZE_KNOWN: u8 = 1 << 3;

/// Synthetic bits stored above the Win32 attribute range in [`ExtMeta::attrs`]: set when some
/// ancestor directory (not the entry itself) is hidden / system.
pub const ATTR_UNDER_HIDDEN: u32 = 1 << 30;
pub const ATTR_UNDER_SYSTEM: u32 = 1 << 31;
pub const ATTR_SYNTHETIC_MASK: u32 = ATTR_UNDER_HIDDEN | ATTR_UNDER_SYSTEM;

/// Cold per-entry metadata kept out of the hot scan columns.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub struct ExtMeta {
    /// Creation time, Unix seconds.
    pub ctime: u32,
    /// Last access time, Unix seconds.
    pub atime: u32,
    /// Win32 `FILE_ATTRIBUTE_*` bits plus the synthetic `ATTR_UNDER_*` bits.
    pub attrs: u32,
    /// NTFS security id from `$STANDARD_INFORMATION` (0 = unknown / no ACL).
    pub sec_id: u32,
}

pub const WAL_MAGIC: [u8; 4] = *b"SGW2";
const WAL_OP_UPSERT: u8 = 1;
const WAL_OP_DELETE: u8 = 2;
const WAL_OP_META: u8 = 3;
const WAL_OP_CHECKPOINT: u8 = 4;

#[inline]
pub fn align64(n: usize) -> usize {
    (n + 63) & !63
}

/// Fast ASCII/Unicode lowercase folding used in both FoldedNameArena and queries.
pub fn fold_name(s: &str) -> String {
    if s.is_ascii() {
        s.to_ascii_lowercase()
    } else {
        s.to_lowercase()
    }
}

/// Raw entry produced by MFT scan or fallback walk before snapshot compilation.
#[derive(Debug, Clone)]
pub struct RawEntry {
    pub frn: u64,
    pub parent_frn: u64,
    pub name: String,
    pub size: u64,
    pub mtime: u32,
    pub flags: u8,
    pub ext: ExtMeta,
}

#[derive(Debug, Clone, Copy)]
#[repr(C)]
pub struct NameMeta {
    pub folded_off: u32,
    pub folded_len: u16,
    pub flags: u16,
    pub orig_off: u32,
    pub orig_len: u16,
    pub _pad: u16,
    pub first_entry: u32,
    pub count: u32,
}

const _: () = assert!(std::mem::size_of::<NameMeta>() == 24);

#[derive(Debug, Clone, Copy)]
pub struct SnapHeader {
    pub version: u32,
    pub volume_letter: u8,
    pub volume_serial: u64,
    pub usn_journal_id: u64,
    pub base_usn: i64,
    pub entry_count: u32,
    pub unique_names: u32,
    pub frn_table_cap: u32,
    pub sections: [(u64, u64); SECTION_COUNT],
    pub checksum: u64,
}

impl SnapHeader {
    fn encode(&self) -> [u8; HEADER_BYTES] {
        let mut b = [0u8; HEADER_BYTES];
        b[0..4].copy_from_slice(&SNAP_MAGIC);
        b[4..8].copy_from_slice(&self.version.to_le_bytes());
        b[8] = self.volume_letter;
        b[12..16].copy_from_slice(&self.frn_table_cap.to_le_bytes());
        b[16..24].copy_from_slice(&self.volume_serial.to_le_bytes());
        b[24..32].copy_from_slice(&self.usn_journal_id.to_le_bytes());
        b[32..40].copy_from_slice(&self.base_usn.to_le_bytes());
        b[40..44].copy_from_slice(&self.entry_count.to_le_bytes());
        b[44..48].copy_from_slice(&self.unique_names.to_le_bytes());
        b[48..56].copy_from_slice(&self.checksum.to_le_bytes());
        for (i, (off, len)) in self.sections.iter().enumerate() {
            let p = 64 + i * 16;
            b[p..p + 8].copy_from_slice(&off.to_le_bytes());
            b[p + 8..p + 16].copy_from_slice(&len.to_le_bytes());
        }
        b
    }

    fn decode(b: &[u8]) -> io::Result<Self> {
        if b.len() < HEADER_BYTES || b[0..4] != SNAP_MAGIC {
            return Err(io::Error::new(io::ErrorKind::InvalidData, "invalid snapshot magic"));
        }
        let version = u32::from_le_bytes(b[4..8].try_into().unwrap());
        if version != SNAP_VERSION {
            return Err(io::Error::new(
                io::ErrorKind::InvalidData,
                format!("unsupported snapshot version {version}"),
            ));
        }
        let mut sections = [(0u64, 0u64); SECTION_COUNT];
        for (i, slot) in sections.iter_mut().enumerate() {
            let p = 64 + i * 16;
            let off = u64::from_le_bytes(b[p..p + 8].try_into().unwrap());
            let len = u64::from_le_bytes(b[p + 8..p + 16].try_into().unwrap());
            *slot = (off, len);
        }
        Ok(Self {
            version,
            volume_letter: b[8],
            frn_table_cap: u32::from_le_bytes(b[12..16].try_into().unwrap()),
            volume_serial: u64::from_le_bytes(b[16..24].try_into().unwrap()),
            usn_journal_id: u64::from_le_bytes(b[24..32].try_into().unwrap()),
            base_usn: i64::from_le_bytes(b[32..40].try_into().unwrap()),
            entry_count: u32::from_le_bytes(b[40..44].try_into().unwrap()),
            unique_names: u32::from_le_bytes(b[44..48].try_into().unwrap()),
            sections,
            checksum: u64::from_le_bytes(b[48..56].try_into().unwrap()),
        })
    }
}

/// Platform memory-mapped read-only view backed by Win32 MapViewOfFile + PrefetchVirtualMemory.
pub struct MmapBacking {
    #[cfg(windows)]
    ptr: *const u8,
    #[cfg(windows)]
    len: usize,
    #[cfg(windows)]
    h_map: windows_sys::Win32::Foundation::HANDLE,
    #[cfg(windows)]
    h_file: windows_sys::Win32::Foundation::HANDLE,

    #[cfg(not(windows))]
    data: Vec<u8>,
}

unsafe impl Send for MmapBacking {}
unsafe impl Sync for MmapBacking {}

impl MmapBacking {
    #[cfg(windows)]
    pub fn open_readonly(path: &Path) -> io::Result<Self> {
        use std::os::windows::ffi::OsStrExt;
        use windows_sys::Win32::Foundation::{CloseHandle, GENERIC_READ, INVALID_HANDLE_VALUE};
        use windows_sys::Win32::Storage::FileSystem::{
            CreateFileW, FILE_ATTRIBUTE_NORMAL, FILE_SHARE_DELETE, FILE_SHARE_READ, GetFileSizeEx,
            OPEN_EXISTING,
        };
        use windows_sys::Win32::System::Memory::{
            CreateFileMappingW, FILE_MAP_READ, MapViewOfFile, PAGE_READONLY,
        };

        let wide: Vec<u16> = path.as_os_str().encode_wide().chain(std::iter::once(0)).collect();
        // Open without FILE_SHARE_WRITE so no concurrent writer can mutate/truncate our mmap.
        let h_file = unsafe {
            CreateFileW(
                wide.as_ptr(),
                GENERIC_READ,
                FILE_SHARE_READ | FILE_SHARE_DELETE,
                std::ptr::null(),
                OPEN_EXISTING,
                FILE_ATTRIBUTE_NORMAL,
                std::ptr::null_mut(),
            )
        };
        if h_file == INVALID_HANDLE_VALUE || h_file.is_null() {
            return Err(io::Error::last_os_error());
        }
        let mut fsize: i64 = 0;
        if unsafe { GetFileSizeEx(h_file, &mut fsize) } == 0 || fsize < HEADER_BYTES as i64 {
            unsafe { CloseHandle(h_file) };
            return Err(io::Error::new(io::ErrorKind::InvalidData, "snapshot file too small"));
        }
        let len = fsize as usize;
        let h_map = unsafe {
            CreateFileMappingW(h_file, std::ptr::null(), PAGE_READONLY, 0, 0, std::ptr::null())
        };
        if h_map.is_null() {
            let err = io::Error::last_os_error();
            unsafe { CloseHandle(h_file) };
            return Err(err);
        }
        let view = unsafe { MapViewOfFile(h_map, FILE_MAP_READ, 0, 0, len) };
        if view.Value.is_null() {
            let err = io::Error::last_os_error();
            unsafe {
                CloseHandle(h_map);
                CloseHandle(h_file);
            }
            return Err(err);
        }

        Ok(Self {
            ptr: view.Value as *const u8,
            len,
            h_map,
            h_file,
        })
    }

    #[cfg(windows)]
    pub fn prefetch_ranges(&self, ranges: &[(usize, usize)]) {
        use windows_sys::Win32::System::Memory::{PrefetchVirtualMemory, WIN32_MEMORY_RANGE_ENTRY};
        use windows_sys::Win32::System::Threading::GetCurrentProcess;

        let mut entries: Vec<WIN32_MEMORY_RANGE_ENTRY> = Vec::with_capacity(ranges.len());
        for &(off, nbytes) in ranges {
            if nbytes == 0 || off >= self.len {
                continue;
            }
            let clamped = nbytes.min(self.len - off);
            entries.push(WIN32_MEMORY_RANGE_ENTRY {
                VirtualAddress: unsafe { self.ptr.add(off) as *mut _ },
                NumberOfBytes: clamped,
            });
        }
        if !entries.is_empty() {
            unsafe {
                let _ = PrefetchVirtualMemory(
                    GetCurrentProcess(),
                    entries.len(),
                    entries.as_ptr(),
                    0,
                );
            }
        }
    }

    #[cfg(not(windows))]
    pub fn open_readonly(path: &Path) -> io::Result<Self> {
        let data = fs::read(path)?;
        Ok(Self { data })
    }

    #[cfg(not(windows))]
    pub fn prefetch_ranges(&self, _ranges: &[(usize, usize)]) {}

    #[inline]
    pub fn as_bytes(&self) -> &[u8] {
        #[cfg(windows)]
        unsafe {
            std::slice::from_raw_parts(self.ptr, self.len)
        }
        #[cfg(not(windows))]
        &self.data
    }
}

#[cfg(windows)]
impl Drop for MmapBacking {
    fn drop(&mut self) {
        use windows_sys::Win32::Foundation::CloseHandle;
        use windows_sys::Win32::System::Memory::{MEMORY_MAPPED_VIEW_ADDRESS, UnmapViewOfFile};
        unsafe {
            if !self.ptr.is_null() {
                UnmapViewOfFile(MEMORY_MAPPED_VIEW_ADDRESS {
                    Value: self.ptr as *mut _,
                });
            }
            if !self.h_map.is_null() {
                CloseHandle(self.h_map);
            }
            if !self.h_file.is_null() {
                CloseHandle(self.h_file);
            }
        }
    }
}

/// Immutable zero-copy snapshot mapped directly from disk.
pub struct SnapshotView {
    backing: Option<MmapBacking>,
    pub header: SnapHeader,
    pub generation: u64,
    pub path: PathBuf,
    delete_on_drop: AtomicBool,
    /// Name ids containing CJK ideographs (pinyin candidates), built on first pinyin query.
    cjk_nids: std::sync::OnceLock<Vec<u32>>,
}

impl Drop for SnapshotView {
    fn drop(&mut self) {
        // Release the Windows memory mapping BEFORE removing the backing file.
        self.backing = None;
        if self.delete_on_drop.load(Ordering::Acquire) {
            let _ = fs::remove_file(&self.path);
            if let Some(dir) = self.path.parent() {
                let _ = fs::remove_file(wal_path(dir, self.header.volume_letter, self.generation));
            }
        }
    }
}

fn entry_cols_min_bytes(n: usize) -> Option<usize> {
    let c4 = align64(n.checked_mul(4)?);
    let c8 = align64(n.checked_mul(8)?);
    let c1 = align64(n);
    c4.checked_mul(3)?.checked_add(c8.checked_mul(2)?)?.checked_add(c1)
}

impl SnapshotView {
    /// Name ids whose original name contains a CJK ideograph (pinyin match candidates).
    pub fn cjk_name_ids(&self) -> &[u32] {
        use rayon::prelude::*;
        self.cjk_nids.get_or_init(|| {
            (0..self.name_meta().len() as u32)
                .into_par_iter()
                .filter(|&nid| crate::pinyin::has_cjk(self.orig_name_str(nid)))
                .collect()
        })
    }

    pub fn mark_delete_on_drop(&self) {
        self.delete_on_drop.store(true, Ordering::Release);
    }

    pub fn open(path: PathBuf, generation: u64) -> io::Result<Self> {
        let backing = MmapBacking::open_readonly(&path)?;
        let bytes = backing.as_bytes();
        let header = SnapHeader::decode(bytes)?;

        // Verify section bounds and 64-byte alignment BEFORE any typed slice cast.
        for (off, len) in header.sections {
            if (off & 63) != 0 {
                return Err(io::Error::new(
                    io::ErrorKind::InvalidData,
                    "snapshot section unaligned",
                ));
            }
            let end = off.checked_add(len).ok_or_else(|| {
                io::Error::new(io::ErrorKind::InvalidData, "snapshot section overflow")
            })?;
            if end as usize > bytes.len() {
                return Err(io::Error::new(
                    io::ErrorKind::InvalidData,
                    "snapshot section exceeds file length",
                ));
            }
        }

        let n = header.entry_count as usize;
        let u = header.unique_names as usize;
        let cap = header.frn_table_cap as usize;

        let min_s2 = u
            .checked_mul(std::mem::size_of::<NameMeta>())
            .ok_or_else(|| io::Error::new(io::ErrorKind::InvalidData, "name_meta overflow"))?;
        let min_s3 = entry_cols_min_bytes(n)
            .ok_or_else(|| io::Error::new(io::ErrorKind::InvalidData, "entry_cols overflow"))?;
        let min_s4 = n
            .checked_mul(4)
            .ok_or_else(|| io::Error::new(io::ErrorKind::InvalidData, "links overflow"))?;
        let min_s5 = align64(
            u.checked_mul(4)
                .ok_or_else(|| io::Error::new(io::ErrorKind::InvalidData, "sorted overflow"))?,
        )
        .checked_add(
            cap.checked_mul(4)
                .ok_or_else(|| io::Error::new(io::ErrorKind::InvalidData, "frn_slots overflow"))?,
        )
        .ok_or_else(|| io::Error::new(io::ErrorKind::InvalidData, "sec5 overflow"))?;

        let min_s6 = align64(
            n.checked_mul(4)
                .ok_or_else(|| io::Error::new(io::ErrorKind::InvalidData, "ext_cols overflow"))?,
        )
        .checked_mul(4)
        .ok_or_else(|| io::Error::new(io::ErrorKind::InvalidData, "ext_cols overflow"))?;

        if (header.sections[2].1 as usize) < min_s2
            || (header.sections[3].1 as usize) < min_s3
            || (header.sections[4].1 as usize) < min_s4
            || (header.sections[5].1 as usize) < min_s5
            || (header.sections[6].1 as usize) < min_s6
        {
            return Err(io::Error::new(
                io::ErrorKind::InvalidData,
                "snapshot section shorter than required by header counts",
            ));
        }

        // Selective prefetch ONLY hot search sections (FoldedArena, NameMeta, EntryCols, name_next_entry);
        // keep cold OrigArena & FRN hash table demand-paged to cut Working Set by ~60%.
        let s0 = header.sections[0];
        let s2 = header.sections[2];
        let s3 = header.sections[3];
        let s4 = header.sections[4];
        backing.prefetch_ranges(&[
            (s0.0 as usize, s0.1 as usize),
            (s2.0 as usize, s2.1 as usize),
            (s3.0 as usize, s3.1 as usize),
            (s4.0 as usize, s4.1 as usize),
        ]);

        // Verify hot-section xxh3 checksum (FoldedArena + NameMeta + name_next_entry) without faulting cold pages.
        let mut hasher = Xxh3::new();
        hasher.update(&bytes[s0.0 as usize..(s0.0 + s0.1) as usize]);
        hasher.update(&bytes[s2.0 as usize..(s2.0 + s2.1) as usize]);
        hasher.update(&bytes[s4.0 as usize..(s4.0 + s4.1) as usize]);
        let actual = hasher.digest();
        if actual != header.checksum {
            return Err(io::Error::new(
                io::ErrorKind::InvalidData,
                format!("snapshot checksum mismatch: got {actual:#x} want {:#x}", header.checksum),
            ));
        }

        Ok(Self {
            backing: Some(backing),
            header,
            generation,
            path,
            delete_on_drop: AtomicBool::new(false),
            cjk_nids: std::sync::OnceLock::new(),
        })
    }

    #[inline]
    fn raw_bytes(&self) -> &[u8] {
        self.backing.as_ref().map(|b| b.as_bytes()).unwrap_or(&[])
    }

    #[inline]
    pub fn bytes_len(&self) -> u64 {
        self.raw_bytes().len() as u64
    }

    #[inline]
    fn section(&self, idx: usize) -> &[u8] {
        let (off, len) = self.header.sections[idx];
        &self.raw_bytes()[off as usize..(off + len) as usize]
    }

    #[inline]
    pub fn folded_arena(&self) -> &[u8] {
        self.section(0)
    }

    #[inline]
    pub fn orig_arena(&self) -> &[u8] {
        self.section(1)
    }

    #[inline]
    pub fn name_meta(&self) -> &[NameMeta] {
        let s = self.section(2);
        let n = self.header.unique_names as usize;
        unsafe { std::slice::from_raw_parts(s.as_ptr() as *const NameMeta, n) }
    }

    #[inline]
    fn entry_cols_slice<T: Copy>(&self, col_offset: usize, count: usize) -> &[T] {
        let s = self.section(3);
        unsafe { std::slice::from_raw_parts(s.as_ptr().add(col_offset) as *const T, count) }
    }

    #[inline]
    pub fn entry_count(&self) -> usize {
        self.header.entry_count as usize
    }

    #[inline]
    pub fn parent_idx(&self) -> &[u32] {
        self.entry_cols_slice::<u32>(0, self.entry_count())
    }

    #[inline]
    pub fn name_id(&self) -> &[u32] {
        let n = self.entry_count();
        let off = align64(n * 4);
        self.entry_cols_slice::<u32>(off, n)
    }

    #[inline]
    pub fn frn(&self) -> &[u64] {
        let n = self.entry_count();
        let off = align64(n * 4) * 2;
        self.entry_cols_slice::<u64>(off, n)
    }

    #[inline]
    pub fn size(&self) -> &[u64] {
        let n = self.entry_count();
        let off = align64(n * 4) * 2 + align64(n * 8);
        self.entry_cols_slice::<u64>(off, n)
    }

    #[inline]
    pub fn mtime(&self) -> &[u32] {
        let n = self.entry_count();
        let off = align64(n * 4) * 2 + align64(n * 8) * 2;
        self.entry_cols_slice::<u32>(off, n)
    }

    #[inline]
    pub fn flags(&self) -> &[u8] {
        let n = self.entry_count();
        let off = align64(n * 4) * 3 + align64(n * 8) * 2;
        self.entry_cols_slice::<u8>(off, n)
    }

    #[inline]
    fn ext_col(&self, k: usize) -> &[u32] {
        let s = self.section(6);
        let n = self.entry_count();
        let off = align64(n * 4) * k;
        unsafe { std::slice::from_raw_parts(s.as_ptr().add(off) as *const u32, n) }
    }

    /// Creation times (Unix seconds).
    #[inline]
    pub fn ctime(&self) -> &[u32] {
        self.ext_col(0)
    }

    /// Last access times (Unix seconds).
    #[inline]
    pub fn atime(&self) -> &[u32] {
        self.ext_col(1)
    }

    /// Win32 attributes plus synthetic `ATTR_UNDER_*` bits.
    #[inline]
    pub fn attrs(&self) -> &[u32] {
        self.ext_col(2)
    }

    /// NTFS security ids.
    #[inline]
    pub fn sec_id(&self) -> &[u32] {
        self.ext_col(3)
    }

    #[inline]
    pub fn ext_meta(&self, idx: u32) -> ExtMeta {
        let i = idx as usize;
        ExtMeta { ctime: self.ctime()[i], atime: self.atime()[i], attrs: self.attrs()[i], sec_id: self.sec_id()[i] }
    }

    #[inline]
    pub fn name_next_entry(&self) -> &[u32] {
        let s = self.section(4);
        let n = self.entry_count();
        unsafe { std::slice::from_raw_parts(s.as_ptr() as *const u32, n) }
    }

    #[inline]
    pub fn name_sorted_ids(&self) -> &[u32] {
        let s = self.section(5);
        let u = self.header.unique_names as usize;
        unsafe { std::slice::from_raw_parts(s.as_ptr() as *const u32, u) }
    }

    #[inline]
    fn frn_slots(&self) -> &[u32] {
        let s = self.section(5);
        let u = self.header.unique_names as usize;
        let cap = self.header.frn_table_cap as usize;
        let slots_off = align64(u * 4);
        unsafe { std::slice::from_raw_parts(s.as_ptr().add(slots_off) as *const u32, cap) }
    }

    /// O(1) FRN -> base entry_idx lookup using the compact 4-byte slot table (referencing EntryCols::frn[]).
    pub fn lookup_frn(&self, target_frn: u64) -> Option<u32> {
        let cap = self.header.frn_table_cap as usize;
        if cap == 0 || target_frn == 0 {
            return None;
        }
        let slots = self.frn_slots();
        let frns = self.frn();
        let mut slot = ((frn_hash(target_frn) as u128 * cap as u128) >> 64) as usize;
        for _ in 0..cap {
            let v = slots[slot];
            if v == 0 {
                return None;
            }
            let eidx = v - 1;
            if (eidx as usize) < frns.len() && frns[eidx as usize] == target_frn {
                return Some(eidx);
            }
            slot += 1;
            if slot == cap {
                slot = 0;
            }
        }
        None
    }

    #[inline]
    pub fn orig_name_str(&self, name_id: u32) -> &str {
        let metas = self.name_meta();
        let Some(m) = metas.get(name_id as usize) else {
            return "";
        };
        if m.orig_off == ORIG_SAME_AS_FOLDED {
            let a = self.folded_arena();
            let start = m.folded_off as usize;
            let end = start.saturating_add(m.folded_len as usize);
            a.get(start..end)
                .and_then(|s| std::str::from_utf8(s).ok())
                .unwrap_or("")
        } else {
            let a = self.orig_arena();
            let start = m.orig_off as usize;
            let end = start.saturating_add(m.orig_len as usize);
            a.get(start..end)
                .and_then(|s| std::str::from_utf8(s).ok())
                .unwrap_or("")
        }
    }

    #[inline]
    pub fn folded_name_str(&self, name_id: u32) -> &str {
        let metas = self.name_meta();
        let Some(m) = metas.get(name_id as usize) else {
            return "";
        };
        let a = self.folded_arena();
        let start = m.folded_off as usize;
        let end = start.saturating_add(m.folded_len as usize);
        a.get(start..end)
            .and_then(|s| std::str::from_utf8(s).ok())
            .unwrap_or("")
    }

    /// Reconstruct parent directory path (e.g. `F:\Project\Golang`) for a base entry.
    pub fn reconstruct_dir_path(&self, entry_idx: u32) -> String {
        let parents = self.parent_idx();
        let nids = self.name_id();
        let mut chain: Vec<&str> = Vec::with_capacity(8);
        let mut cur = parents[entry_idx as usize];
        let mut depth = 0usize;
        while cur != ROOT_PARENT && (cur as usize) < parents.len() && depth < 128 {
            chain.push(self.orig_name_str(nids[cur as usize]));
            cur = parents[cur as usize];
            depth += 1;
        }
        let mut out = String::with_capacity(3 + chain.iter().map(|s| s.len() + 1).sum::<usize>());
        out.push(self.header.volume_letter as char);
        out.push(':');
        if chain.is_empty() {
            out.push('\\');
        } else {
            for seg in chain.iter().rev() {
                out.push('\\');
                out.push_str(seg);
            }
        }
        out
    }

    /// Overlay-aware parent directory path reconstruction: follows renamed/moved ancestor
    /// directories in `DeltaOverlay` and returns `None` if any ancestor was deleted.
    pub fn reconstruct_dir_path_with_overlay(
        &self,
        overlay: &DeltaOverlay,
        entry_idx: u32,
    ) -> Option<String> {
        if !overlay.has_dir_mutations {
            return Some(self.reconstruct_dir_path(entry_idx));
        }
        let parents = self.parent_idx();
        let nids = self.name_id();
        let frns = self.frn();
        let mut chain: Vec<&str> = Vec::with_capacity(8);
        let mut cur = parents[entry_idx as usize];
        let mut depth = 0usize;
        while cur != ROOT_PARENT && (cur as usize) < parents.len() && depth < 128 {
            if overlay.is_tombstoned(cur) {
                let dir_frn = frns[cur as usize];
                let &add_idx = overlay.frn_to_added.get(&dir_frn)?;
                let oe = &overlay.added[add_idx as usize];
                if oe.deleted {
                    return None;
                }
                let mut prefix = overlay.reconstruct_overlay_dir_path(self, oe.parent_frn)?;
                if !prefix.ends_with('\\') {
                    prefix.push('\\');
                }
                prefix.push_str(&oe.name);
                for seg in chain.iter().rev() {
                    prefix.push('\\');
                    prefix.push_str(seg);
                }
                return Some(prefix);
            }
            chain.push(self.orig_name_str(nids[cur as usize]));
            cur = parents[cur as usize];
            depth += 1;
        }
        let mut out = String::with_capacity(3 + chain.iter().map(|s| s.len() + 1).sum::<usize>());
        out.push(self.header.volume_letter as char);
        out.push(':');
        if chain.is_empty() {
            out.push('\\');
        } else {
            for seg in chain.iter().rev() {
                out.push('\\');
                out.push_str(seg);
            }
        }
        Some(out)
    }
}

#[inline]
fn frn_hash(mut x: u64) -> u64 {
    x ^= x >> 33;
    x = x.wrapping_mul(0xff51afd7ed558ccd);
    x ^= x >> 33;
    x = x.wrapping_mul(0xc4ceb9fe1a85ec53);
    x ^ (x >> 33)
}

/// Random-access columnar input for [`write_snapshot`]. Lets the cold MFT build and the
/// background compaction feed the writer without materializing one owned `String` per entry
/// (the former `Vec<RawEntry>` path peaked at several GiB on 7M+ entry volumes).
pub trait EntrySource {
    fn len(&self) -> usize;
    fn frn(&self, i: usize) -> u64;
    fn parent_frn(&self, i: usize) -> u64;
    fn name(&self, i: usize) -> &str;
    fn size(&self, i: usize) -> u64;
    fn mtime(&self, i: usize) -> u32;
    fn flags(&self, i: usize) -> u8;
    fn ext(&self, _i: usize) -> ExtMeta {
        ExtMeta::default()
    }
}

impl EntrySource for [RawEntry] {
    fn len(&self) -> usize {
        <[RawEntry]>::len(self)
    }
    fn frn(&self, i: usize) -> u64 {
        self[i].frn
    }
    fn parent_frn(&self, i: usize) -> u64 {
        self[i].parent_frn
    }
    fn name(&self, i: usize) -> &str {
        &self[i].name
    }
    fn size(&self, i: usize) -> u64 {
        self[i].size
    }
    fn mtime(&self, i: usize) -> u32 {
        self[i].mtime
    }
    fn flags(&self, i: usize) -> u8 {
        self[i].flags
    }
    fn ext(&self, i: usize) -> ExtMeta {
        self[i].ext
    }
}

/// Cold-build output: fixed-width columns plus names that stay in the UTF-8 byte arenas the
/// MFT reader decoded them into (no per-entry heap allocation).
#[derive(Default)]
pub struct EntryBatch {
    frn: Vec<u64>,
    parent_frn: Vec<u64>,
    size: Vec<u64>,
    mtime: Vec<u32>,
    flags: Vec<u8>,
    ext: Vec<ExtMeta>,
    /// arena id (16 bits) | byte offset (32 bits) | byte length (16 bits)
    name_ref: Vec<u64>,
    arenas: Vec<Vec<u8>>,
}

impl EntryBatch {
    pub fn reserve(&mut self, additional: usize) {
        self.frn.reserve(additional);
        self.parent_frn.reserve(additional);
        self.size.reserve(additional);
        self.mtime.reserve(additional);
        self.flags.reserve(additional);
        self.ext.reserve(additional);
        self.name_ref.reserve(additional);
    }

    /// Registers a UTF-8 name arena; returns its id for [`EntryBatch::push`], or `None`
    /// once the 16-bit id space is exhausted.
    pub fn add_arena(&mut self, arena: Vec<u8>) -> Option<u16> {
        let id = u16::try_from(self.arenas.len()).ok()?;
        self.arenas.push(arena);
        Some(id)
    }

    /// Appends one entry whose name is `arenas[arena][off..off + len]` (must be valid UTF-8).
    #[allow(clippy::too_many_arguments)]
    pub fn push(
        &mut self,
        frn: u64,
        parent_frn: u64,
        size: u64,
        mtime: u32,
        flags: u8,
        ext: ExtMeta,
        arena: u16,
        off: u32,
        len: u16,
    ) {
        self.frn.push(frn);
        self.parent_frn.push(parent_frn);
        self.size.push(size);
        self.mtime.push(mtime);
        self.flags.push(flags);
        self.ext.push(ext);
        self.name_ref.push(((arena as u64) << 48) | ((off as u64) << 16) | len as u64);
    }
}

impl EntrySource for EntryBatch {
    fn len(&self) -> usize {
        self.frn.len()
    }
    fn frn(&self, i: usize) -> u64 {
        self.frn[i]
    }
    fn parent_frn(&self, i: usize) -> u64 {
        self.parent_frn[i]
    }
    fn name(&self, i: usize) -> &str {
        let r = self.name_ref[i];
        let arena = &self.arenas[(r >> 48) as usize];
        let off = ((r >> 16) & 0xFFFF_FFFF) as usize;
        let len = (r & 0xFFFF) as usize;
        arena
            .get(off..off + len)
            .and_then(|b| std::str::from_utf8(b).ok())
            .unwrap_or("")
    }
    fn size(&self, i: usize) -> u64 {
        self.size[i]
    }
    fn mtime(&self, i: usize) -> u32 {
        self.mtime[i]
    }
    fn flags(&self, i: usize) -> u8 {
        self.flags[i]
    }
    fn ext(&self, i: usize) -> ExtMeta {
        self.ext[i]
    }
}

/// Compaction input: live base entries read straight from the mmap (with in-place metadata
/// updates applied) followed by live overlay entries. Costs 4 B per kept entry instead of
/// cloning every name into a `Vec<RawEntry>`.
pub struct MergedSource<'a> {
    base: &'a SnapshotView,
    overlay: &'a DeltaOverlay,
    kept: Vec<u32>,
    added: Vec<u32>,
    frns: &'a [u64],
    parents: &'a [u32],
    name_ids: &'a [u32],
    sizes: &'a [u64],
    mtimes: &'a [u32],
    flags: &'a [u8],
}

impl<'a> MergedSource<'a> {
    pub fn new(base: &'a SnapshotView, overlay: &'a DeltaOverlay) -> Self {
        let n = base.entry_count() as u32;
        let kept: Vec<u32> = (0..n).filter(|&i| !overlay.is_tombstoned(i)).collect();
        let added: Vec<u32> = overlay
            .added
            .iter()
            .enumerate()
            .filter(|(_, e)| !e.deleted)
            .map(|(i, _)| i as u32)
            .collect();
        Self {
            base,
            overlay,
            kept,
            added,
            frns: base.frn(),
            parents: base.parent_idx(),
            name_ids: base.name_id(),
            sizes: base.size(),
            mtimes: base.mtime(),
            flags: base.flags(),
        }
    }

    #[inline]
    fn split(&self, i: usize) -> Result<usize, &'a OverlayEntry> {
        match self.kept.get(i) {
            Some(&idx) => Ok(idx as usize),
            None => Err(&self.overlay.added[self.added[i - self.kept.len()] as usize]),
        }
    }

    #[inline]
    fn base_meta(&self, idx: usize) -> (u64, u32, u8) {
        self.overlay
            .meta_override(idx as u32)
            .unwrap_or((self.sizes[idx], self.mtimes[idx], self.flags[idx]))
    }
}

impl EntrySource for MergedSource<'_> {
    fn len(&self) -> usize {
        self.kept.len() + self.added.len()
    }
    fn frn(&self, i: usize) -> u64 {
        match self.split(i) {
            Ok(idx) => self.frns[idx],
            Err(e) => e.frn,
        }
    }
    fn parent_frn(&self, i: usize) -> u64 {
        match self.split(i) {
            Ok(idx) => {
                let pidx = self.parents[idx];
                if pidx == ROOT_PARENT || (pidx as usize) >= self.frns.len() {
                    0
                } else {
                    self.frns[pidx as usize]
                }
            }
            Err(e) => e.parent_frn,
        }
    }
    fn name(&self, i: usize) -> &str {
        match self.split(i) {
            Ok(idx) => self.base.orig_name_str(self.name_ids[idx]),
            Err(e) => &e.name,
        }
    }
    fn size(&self, i: usize) -> u64 {
        match self.split(i) {
            Ok(idx) => self.base_meta(idx).0,
            Err(e) => e.size,
        }
    }
    fn mtime(&self, i: usize) -> u32 {
        match self.split(i) {
            Ok(idx) => self.base_meta(idx).1,
            Err(e) => e.mtime,
        }
    }
    fn flags(&self, i: usize) -> u8 {
        match self.split(i) {
            Ok(idx) => self.base_meta(idx).2,
            Err(e) => e.flags,
        }
    }
    fn ext(&self, i: usize) -> ExtMeta {
        match self.split(i) {
            Ok(idx) => self.overlay.ext_override(idx as u32).unwrap_or_else(|| self.base.ext_meta(idx as u32)),
            Err(e) => e.ext,
        }
    }
}

#[inline]
fn fast_range(hash: u64, cap: usize) -> usize {
    ((hash as u128 * cap as u128) >> 64) as usize
}

fn intern_name(name: &str, folded_arena: &mut Vec<u8>, orig_arena: &mut Vec<u8>) -> NameMeta {
    let folded = fold_name(name);
    let folded_off = folded_arena.len() as u32;
    let fb = folded.as_bytes();
    let flen = fb.len().min(u16::MAX as usize);
    folded_arena.extend_from_slice(&fb[..flen]);
    folded_arena.push(0);
    let (orig_off, orig_len) = if folded == name {
        (ORIG_SAME_AS_FOLDED, flen as u16)
    } else {
        let off = orig_arena.len() as u32;
        let ob = name.as_bytes();
        let olen = ob.len().min(u16::MAX as usize);
        orig_arena.extend_from_slice(&ob[..olen]);
        orig_arena.push(0);
        (off, olen as u16)
    };
    NameMeta {
        folded_off,
        folded_len: flen as u16,
        flags: 0,
        orig_off,
        orig_len,
        _pad: 0,
        first_entry: NO_LINK,
        count: 0,
    }
}

#[inline]
fn interned_orig_bytes<'a>(m: &NameMeta, folded_arena: &'a [u8], orig_arena: &'a [u8]) -> &'a [u8] {
    if m.orig_off == ORIG_SAME_AS_FOLDED {
        &folded_arena[m.folded_off as usize..m.folded_off as usize + m.folded_len as usize]
    } else {
        &orig_arena[m.orig_off as usize..m.orig_off as usize + m.orig_len as usize]
    }
}

/// Compile entries into a 64-byte-aligned generational zero-copy snapshot file.
///
/// Heap use is the 4 B/entry index tables plus the unique-name arenas; the wide entry columns
/// (frn/size/mtime/flags) are streamed from `src` straight into the file. Output is
/// byte-identical to the original `Vec<RawEntry>` writer for the same entry order.
pub fn write_snapshot<S: EntrySource + ?Sized>(
    path: &Path,
    volume_letter: u8,
    volume_serial: u64,
    usn_journal_id: u64,
    base_usn: i64,
    src: &S,
) -> io::Result<()> {
    let n = src.len();
    if n >= NO_LINK as usize {
        return Err(io::Error::new(
            io::ErrorKind::InvalidData,
            "too many entries for one snapshot",
        ));
    }

    // Compact 4-byte FRN slot table (~0.75 load factor, non-power-of-2 Lemire fast-range).
    // Each slot stores `entry_idx + 1` (0 = empty) and compares keys against `src.frn(idx)`.
    // Built first so it also resolves parent_frn -> parent_idx without a 16 B/entry HashMap.
    let frn_cap = ((n * 4) / 3 + 1).max(16);
    let mut frn_slots = vec![0u32; frn_cap];
    for i in 0..n {
        let f = src.frn(i);
        if f == 0 {
            continue;
        }
        let mut slot = fast_range(frn_hash(f), frn_cap);
        loop {
            let cur = frn_slots[slot];
            if cur == 0 {
                frn_slots[slot] = (i as u32) + 1;
                break;
            }
            if src.frn((cur - 1) as usize) == f {
                break; // keep first entry for hardlinked FRN
            }
            slot += 1;
            if slot == frn_cap {
                slot = 0;
            }
        }
    }
    let lookup_frn = |target: u64| -> Option<u32> {
        let mut slot = fast_range(frn_hash(target), frn_cap);
        loop {
            let cur = frn_slots[slot];
            if cur == 0 {
                return None;
            }
            if src.frn((cur - 1) as usize) == target {
                return Some(cur - 1);
            }
            slot += 1;
            if slot == frn_cap {
                slot = 0;
            }
        }
    };
    let mut parent_idx: Vec<u32> = Vec::with_capacity(n);
    for i in 0..n {
        let pf = src.parent_frn(i);
        parent_idx.push(if pf == 0 || pf == src.frn(i) {
            ROOT_PARENT
        } else {
            lookup_frn(pf).unwrap_or(ROOT_PARENT)
        });
    }

    // Recursive folder sizes (sum of descendant file sizes) and ancestor hidden/system bits.
    // Walks are capped at MAX_DEPTH so corrupt parent cycles cannot hang the writer.
    const MAX_DEPTH: usize = 256;
    let mut dir_size = vec![0u64; n];
    for i in 0..n {
        if (src.flags(i) & FLAG_IS_DIR) != 0 {
            continue;
        }
        let sz = src.size(i);
        if sz == 0 {
            continue;
        }
        let mut cur = parent_idx[i];
        let mut depth = 0;
        while cur != ROOT_PARENT && depth < MAX_DEPTH {
            dir_size[cur as usize] = dir_size[cur as usize].saturating_add(sz);
            cur = parent_idx[cur as usize];
            depth += 1;
        }
    }
    // anc[i]: bit0 = some ancestor hidden, bit1 = some ancestor system, bit7 = resolved.
    let mut anc = vec![0u8; n];
    let own_bits = |i: usize| -> u8 {
        let f = src.flags(i);
        u8::from((f & FLAG_HIDDEN) != 0) | (u8::from((f & FLAG_SYSTEM) != 0) << 1)
    };
    let mut chain: Vec<u32> = Vec::with_capacity(64);
    for i in 0..n {
        if (anc[i] & 0x80) != 0 {
            continue;
        }
        chain.clear();
        let mut cur = i as u32;
        let mut inherited = 0u8;
        loop {
            chain.push(cur);
            let p = parent_idx[cur as usize];
            if p == ROOT_PARENT || chain.len() >= MAX_DEPTH {
                break;
            }
            if (anc[p as usize] & 0x80) != 0 {
                inherited = (anc[p as usize] & 0x03) | own_bits(p as usize);
                break;
            }
            cur = p;
        }
        let mut bits = inherited;
        for &c in chain.iter().rev() {
            anc[c as usize] = 0x80 | bits;
            bits |= own_bits(c as usize);
        }
    }
    drop(chain);

    // Intern distinct names (keyed by original spelling; the folded form derives from it)
    // through an open-addressing table of name ids, folding only first occurrences.
    let name_cap = ((n * 4) / 3 + 1).max(16);
    let mut name_slots = vec![0u32; name_cap];
    let mut folded_arena: Vec<u8> = Vec::with_capacity(n * 4);
    let mut orig_arena: Vec<u8> = Vec::with_capacity(n / 2);
    let mut name_metas: Vec<NameMeta> = Vec::with_capacity(n / 3 + 16);
    let mut entry_name_ids: Vec<u32> = Vec::with_capacity(n);
    let mut name_next_entry: Vec<u32> = vec![NO_LINK; n];

    for i in 0..n {
        let name = src.name(i);
        let mut slot = fast_range(xxh3_64(name.as_bytes()), name_cap);
        let nid = loop {
            let cur = name_slots[slot];
            if cur == 0 {
                let id = name_metas.len() as u32;
                name_metas.push(intern_name(name, &mut folded_arena, &mut orig_arena));
                name_slots[slot] = id + 1;
                break id;
            }
            let id = cur - 1;
            if interned_orig_bytes(&name_metas[id as usize], &folded_arena, &orig_arena) == name.as_bytes() {
                break id;
            }
            slot += 1;
            if slot == name_cap {
                slot = 0;
            }
        };
        entry_name_ids.push(nid);
        let meta = &mut name_metas[nid as usize];
        name_next_entry[i] = meta.first_entry;
        meta.first_entry = i as u32;
        meta.count += 1;
    }
    drop(name_slots);

    // Pre-sort distinct name IDs lexicographically by folded name for O(1) name-sorted streaming.
    let unique_names = name_metas.len();
    let mut name_sorted_ids: Vec<u32> = (0..unique_names as u32).collect();
    name_sorted_ids.sort_unstable_by(|&a, &b| {
        let ma = &name_metas[a as usize];
        let mb = &name_metas[b as usize];
        let sa = &folded_arena[ma.folded_off as usize..ma.folded_off as usize + ma.folded_len as usize];
        let sb = &folded_arena[mb.folded_off as usize..mb.folded_off as usize + mb.folded_len as usize];
        sa.cmp(sb)
    });

    // Stream sections directly to BufWriter (no intermediate body Vec).
    if let Some(parent) = path.parent() {
        fs::create_dir_all(parent)?;
    }
    let file = File::create(path)?;
    let mut w = BufWriter::with_capacity(1024 * 1024, file);
    w.write_all(&[0u8; HEADER_BYTES])?;

    let mut pos: u64 = HEADER_BYTES as u64;
    let mut sections = [(0u64, 0u64); SECTION_COUNT];
    let mut hot_hasher = Xxh3::new();
    const ZEROS: [u8; 64] = [0u8; 64];

    let write_pad = |w: &mut BufWriter<File>, pos: &mut u64| -> io::Result<()> {
        let rem = (*pos as usize) & 63;
        if rem != 0 {
            let pad = 64 - rem;
            w.write_all(&ZEROS[..pad])?;
            *pos += pad as u64;
        }
        Ok(())
    };

    // Section 0: FoldedNameArena (hot)
    let s0_off = pos;
    w.write_all(&folded_arena)?;
    hot_hasher.update(&folded_arena);
    pos += folded_arena.len() as u64;
    sections[0] = (s0_off, folded_arena.len() as u64);
    write_pad(&mut w, &mut pos)?;

    // Section 1: OrigNameArena (cold)
    let s1_off = pos;
    w.write_all(&orig_arena)?;
    pos += orig_arena.len() as u64;
    sections[1] = (s1_off, orig_arena.len() as u64);
    write_pad(&mut w, &mut pos)?;

    // Section 2: NameMeta (hot)
    let s2_off = pos;
    let s2_bytes = unsafe {
        std::slice::from_raw_parts(
            name_metas.as_ptr() as *const u8,
            name_metas.len() * std::mem::size_of::<NameMeta>(),
        )
    };
    w.write_all(s2_bytes)?;
    hot_hasher.update(s2_bytes);
    pos += s2_bytes.len() as u64;
    sections[2] = (s2_off, s2_bytes.len() as u64);
    write_pad(&mut w, &mut pos)?;

    // Section 3: EntryCols (parent_idx | name_id | frn | size | mtime | flags, each 64B aligned)
    let s3_off = pos;
    write_pod_aligned(&mut w, &mut pos, &parent_idx, None)?;
    write_pod_aligned(&mut w, &mut pos, &entry_name_ids, None)?;
    write_col_aligned(&mut w, &mut pos, n, |i| src.frn(i))?;
    write_col_aligned(&mut w, &mut pos, n, |i| {
        if (src.flags(i) & FLAG_IS_DIR) != 0 { dir_size[i] } else { src.size(i) }
    })?;
    drop(dir_size);
    write_col_aligned(&mut w, &mut pos, n, |i| src.mtime(i))?;
    write_col_aligned(&mut w, &mut pos, n, |i| {
        let f = src.flags(i);
        if (f & FLAG_IS_DIR) != 0 { f | FLAG_SIZE_KNOWN } else { f }
    })?;
    sections[3] = (s3_off, pos - s3_off);

    // Section 4: name_next_entry ONLY (hot)
    let s4_off = pos;
    write_pod_aligned(&mut w, &mut pos, &name_next_entry, Some(&mut hot_hasher))?;
    sections[4] = (s4_off, pos - s4_off);

    // Section 5: PreSorted + Compact 4B FRN Slot Table (cold)
    let s5_off = pos;
    write_pod_aligned(&mut w, &mut pos, &name_sorted_ids, None)?;
    write_pod_aligned(&mut w, &mut pos, &frn_slots, None)?;
    sections[5] = (s5_off, pos - s5_off);

    // Section 6: ExtCols (ctime | atime | attrs | sec_id, each 64B aligned; cold)
    let s6_off = pos;
    write_col_aligned(&mut w, &mut pos, n, |i| src.ext(i).ctime)?;
    write_col_aligned(&mut w, &mut pos, n, |i| src.ext(i).atime)?;
    write_col_aligned(&mut w, &mut pos, n, |i| {
        let a = anc[i];
        let synth = if (a & 1) != 0 { ATTR_UNDER_HIDDEN } else { 0 } | if (a & 2) != 0 { ATTR_UNDER_SYSTEM } else { 0 };
        (src.ext(i).attrs & !ATTR_SYNTHETIC_MASK) | synth
    })?;
    write_col_aligned(&mut w, &mut pos, n, |i| src.ext(i).sec_id)?;
    sections[6] = (s6_off, pos - s6_off);

    let header = SnapHeader {
        version: SNAP_VERSION,
        volume_letter,
        volume_serial,
        usn_journal_id,
        base_usn,
        entry_count: n as u32,
        unique_names: unique_names as u32,
        frn_table_cap: frn_cap as u32,
        sections,
        checksum: hot_hasher.digest(),
    };

    w.flush()?;
    let mut inner = w.into_inner().map_err(|e| e.into_error())?;
    inner.seek(SeekFrom::Start(0))?;
    inner.write_all(&header.encode())?;
    inner.sync_all()?;
    Ok(())
}

/// Streams `n` POD values produced by `f` as one 64-byte-aligned column (same bytes as
/// `write_pod_aligned` over the materialized Vec, without allocating it).
fn write_col_aligned<T: Copy>(
    w: &mut BufWriter<File>,
    pos: &mut u64,
    n: usize,
    f: impl Fn(usize) -> T,
) -> io::Result<()> {
    const CHUNK: usize = 16 * 1024;
    let mut buf: Vec<T> = Vec::with_capacity(CHUNK.min(n));
    let mut i = 0;
    while i < n {
        let end = (i + CHUNK).min(n);
        buf.clear();
        buf.extend((i..end).map(&f));
        let raw = unsafe {
            std::slice::from_raw_parts(buf.as_ptr() as *const u8, std::mem::size_of_val(buf.as_slice()))
        };
        w.write_all(raw)?;
        *pos += raw.len() as u64;
        i = end;
    }
    const ZEROS: [u8; 64] = [0u8; 64];
    let rem = (*pos as usize) & 63;
    if rem != 0 {
        let pad = 64 - rem;
        w.write_all(&ZEROS[..pad])?;
        *pos += pad as u64;
    }
    Ok(())
}

fn write_pod_aligned<T: Copy>(
    w: &mut BufWriter<File>,
    pos: &mut u64,
    slice: &[T],
    mut hasher: Option<&mut Xxh3>,
) -> io::Result<()> {
    const ZEROS: [u8; 64] = [0u8; 64];
    let raw = unsafe {
        std::slice::from_raw_parts(slice.as_ptr() as *const u8, std::mem::size_of_val(slice))
    };
    w.write_all(raw)?;
    if let Some(h) = hasher.as_deref_mut() {
        h.update(raw);
    }
    *pos += raw.len() as u64;
    let rem = (*pos as usize) & 63;
    if rem != 0 {
        let pad = 64 - rem;
        w.write_all(&ZEROS[..pad])?;
        if let Some(h) = hasher {
            h.update(&ZEROS[..pad]);
        }
        *pos += pad as u64;
    }
    Ok(())
}

/// Mutable entry in the live DeltaOverlay (new or renamed files since the base snapshot).
#[derive(Debug, Clone)]
pub struct OverlayEntry {
    pub frn: u64,
    pub parent_frn: u64,
    pub name: String,
    pub folded: String,
    pub size: u64,
    pub mtime: u32,
    pub flags: u8,
    pub ext: ExtMeta,
    pub deleted: bool,
}

#[derive(Debug, Clone)]
pub enum WalRecord {
    Upsert {
        frn: u64,
        parent_frn: u64,
        size: u64,
        mtime: u32,
        flags: u8,
        ext: ExtMeta,
        name: String,
    },
    Delete {
        frn: u64,
    },
    MetaUpdate {
        frn: u64,
        size: u64,
        mtime: u32,
        flags: u8,
        ext: ExtMeta,
    },
    Checkpoint {
        last_usn: i64,
    },
}

/// Live mutable delta layered on top of an immutable zero-copy SnapshotView.
pub struct DeltaOverlay {
    /// Bitset marking base SnapshotView entry_idx values that were deleted or superseded.
    pub tombstones: Vec<u64>,
    pub tombstone_count: u32,
    pub added: Vec<OverlayEntry>,
    pub active_added_count: u32,
    pub frn_to_added: HashMap<u64, u32>,
    /// In-place size/mtime updates for base entries not renamed (folder sizes included).
    pub base_meta_updates: HashMap<u32, (u64, u32, u8)>,
    /// In-place ctime/atime/attribute/security updates for base entries not renamed.
    base_ext_updates: HashMap<u32, ExtMeta>,
    /// Bitset over base entry_idx marking keys of either update map, so hot scan loops skip
    /// the HashMap probe for the >99% of entries without an update.
    meta_bits: Vec<u64>,
    /// True once any directory entry in base or overlay has been renamed, moved, or deleted.
    pub has_dir_mutations: bool,
    pub last_usn: i64,
    pub pending_wal: Vec<WalRecord>,
}

impl DeltaOverlay {
    pub fn new(base_entries: usize, base_usn: i64) -> Self {
        Self {
            tombstones: vec![0u64; (base_entries + 63) / 64],
            meta_bits: vec![0u64; (base_entries + 63) / 64],
            tombstone_count: 0,
            added: Vec::new(),
            active_added_count: 0,
            frn_to_added: HashMap::new(),
            base_meta_updates: HashMap::new(),
            base_ext_updates: HashMap::new(),
            has_dir_mutations: false,
            last_usn: base_usn,
            pending_wal: Vec::new(),
        }
    }

    #[inline]
    pub fn is_tombstoned(&self, idx: u32) -> bool {
        let w = (idx as usize) >> 6;
        let b = (idx as usize) & 63;
        w < self.tombstones.len() && (self.tombstones[w] & (1u64 << b)) != 0
    }

    /// In-place (size, mtime, flags) update for a base entry, if any.
    #[inline]
    pub fn meta_override(&self, idx: u32) -> Option<(u64, u32, u8)> {
        let w = (idx as usize) >> 6;
        if w < self.meta_bits.len() && (self.meta_bits[w] & (1u64 << (idx & 63))) != 0 {
            self.base_meta_updates.get(&idx).copied()
        } else {
            None
        }
    }

    /// In-place ext metadata update for a base entry, if any.
    #[inline]
    pub fn ext_override(&self, idx: u32) -> Option<ExtMeta> {
        let w = (idx as usize) >> 6;
        if w < self.meta_bits.len() && (self.meta_bits[w] & (1u64 << (idx & 63))) != 0 {
            self.base_ext_updates.get(&idx).copied()
        } else {
            None
        }
    }

    #[inline]
    fn mark_meta_bit(&mut self, idx: u32) {
        let w = (idx as usize) >> 6;
        if w < self.meta_bits.len() {
            self.meta_bits[w] |= 1u64 << (idx & 63);
        }
    }

    #[inline]
    fn base_triple(&self, base: &SnapshotView, idx: u32) -> (u64, u32, u8) {
        self.meta_override(idx).unwrap_or_else(|| {
            let i = idx as usize;
            (base.size()[i], base.mtime()[i], base.flags()[i])
        })
    }

    /// Frn of a base entry's parent directory (0 = volume root).
    #[inline]
    fn base_parent_frn(base: &SnapshotView, idx: u32) -> u64 {
        let p = base.parent_idx()[idx as usize];
        if p == ROOT_PARENT { 0 } else { base.frn()[p as usize] }
    }

    /// Current state of `frn` as an overlay entry (None = not live), so the states of an
    /// entry before and after a change can be matched against queries.
    pub fn live_state(&self, base: &SnapshotView, frn: u64) -> Option<OverlayEntry> {
        if let Some(&ai) = self.frn_to_added.get(&frn) {
            let e = &self.added[ai as usize];
            return (!e.deleted).then(|| e.clone());
        }
        let bi = base.lookup_frn(frn)?;
        if self.is_tombstoned(bi) {
            return None;
        }
        let (size, mtime, flags) = self.base_triple(base, bi);
        let nid = base.name_id()[bi as usize];
        Some(OverlayEntry {
            frn,
            parent_frn: Self::base_parent_frn(base, bi),
            name: base.orig_name_str(nid).to_string(),
            folded: base.folded_name_str(nid).to_string(),
            size,
            mtime,
            flags,
            ext: self.ext_override(bi).unwrap_or_else(|| base.ext_meta(bi)),
            deleted: false,
        })
    }

    /// Live location of `frn` before a record is applied: (parent frn, size, flags).
    fn live_entry(&self, base: &SnapshotView, frn: u64) -> Option<(u64, u64, u8)> {
        if let Some(&ai) = self.frn_to_added.get(&frn) {
            let e = &self.added[ai as usize];
            return (!e.deleted).then_some((e.parent_frn, e.size, e.flags));
        }
        let bi = base.lookup_frn(frn)?;
        if self.is_tombstoned(bi) {
            return None;
        }
        let (sz, _, fl) = self.base_triple(base, bi);
        Some((Self::base_parent_frn(base, bi), sz, fl))
    }

    /// Live ext metadata of `frn` before a record is applied.
    fn live_ext(&self, base: &SnapshotView, frn: u64) -> Option<ExtMeta> {
        if let Some(&ai) = self.frn_to_added.get(&frn) {
            let e = &self.added[ai as usize];
            return (!e.deleted).then_some(e.ext);
        }
        let bi = base.lookup_frn(frn)?;
        if self.is_tombstoned(bi) {
            return None;
        }
        Some(self.ext_override(bi).unwrap_or_else(|| base.ext_meta(bi)))
    }

    /// Adds `delta` bytes to the recursive size of directory `frn` and all its ancestors.
    fn add_dir_size(&mut self, base: &SnapshotView, mut frn: u64, delta: i64) {
        if delta == 0 {
            return;
        }
        let apply = |v: u64| if delta < 0 { v.saturating_sub(delta.unsigned_abs()) } else { v.saturating_add(delta as u64) };
        for _ in 0..256 {
            if frn == 0 {
                return;
            }
            if let Some(&ai) = self.frn_to_added.get(&frn) {
                let e = &mut self.added[ai as usize];
                if e.deleted {
                    return;
                }
                e.size = apply(e.size);
                if e.parent_frn == frn {
                    return;
                }
                frn = e.parent_frn;
            } else if let Some(bi) = base.lookup_frn(frn) {
                if self.is_tombstoned(bi) {
                    return;
                }
                let (sz, mt, fl) = self.base_triple(base, bi);
                self.base_meta_updates.insert(bi, (apply(sz), mt, fl));
                self.mark_meta_bit(bi);
                frn = Self::base_parent_frn(base, bi);
            } else {
                return;
            }
        }
    }

    /// Synthetic `ATTR_UNDER_*` bits for a child of directory `parent_frn`.
    fn inherited_attr_bits(&self, base: &SnapshotView, parent_frn: u64) -> u32 {
        let (attrs, flags) = if let Some(&ai) = self.frn_to_added.get(&parent_frn) {
            let e = &self.added[ai as usize];
            (e.ext.attrs, e.flags)
        } else if let Some(bi) = base.lookup_frn(parent_frn) {
            let attrs = self.ext_override(bi).map_or(base.attrs()[bi as usize], |x| x.attrs);
            (attrs, self.base_triple(base, bi).2)
        } else {
            return 0;
        };
        let mut bits = attrs & ATTR_SYNTHETIC_MASK;
        if (flags & FLAG_HIDDEN) != 0 {
            bits |= ATTR_UNDER_HIDDEN;
        }
        if (flags & FLAG_SYSTEM) != 0 {
            bits |= ATTR_UNDER_SYSTEM;
        }
        bits
    }

    #[inline]
    fn set_tombstone(&mut self, idx: u32) {
        let w = (idx as usize) >> 6;
        let b = (idx as usize) & 63;
        if w < self.tombstones.len() {
            let mask = 1u64 << b;
            if (self.tombstones[w] & mask) == 0 {
                self.tombstones[w] |= mask;
                self.tombstone_count = self.tombstone_count.saturating_add(1);
            }
        }
    }

    pub fn apply_record(&mut self, base: &SnapshotView, rec: WalRecord, record_for_wal: bool) {
        match &rec {
            WalRecord::Upsert {
                frn,
                parent_frn,
                size,
                mtime,
                flags,
                ext,
                name,
            } => {
                let old = self.live_entry(base, *frn);
                let old_ext = self.live_ext(base, *frn);
                let mut preserved_size = *size;
                let mut eff_flags = *flags;
                let base_idx_opt = base.lookup_frn(*frn);
                if let Some(base_idx) = base_idx_opt {
                    if (base.flags()[base_idx as usize] & FLAG_IS_DIR) != 0 {
                        self.has_dir_mutations = true;
                    }
                    if preserved_size == 0 && (eff_flags & FLAG_SIZE_KNOWN) == 0 {
                        if let Some(&(bsz, _, bfl)) = self.base_meta_updates.get(&base_idx) {
                            preserved_size = bsz;
                            if (bfl & FLAG_SIZE_KNOWN) != 0 {
                                eff_flags |= FLAG_SIZE_KNOWN;
                            }
                        } else {
                            preserved_size = base.size()[base_idx as usize];
                            if (base.flags()[base_idx as usize] & FLAG_SIZE_KNOWN) != 0 {
                                eff_flags |= FLAG_SIZE_KNOWN;
                            }
                        }
                    }
                    self.set_tombstone(base_idx);
                }
                if (eff_flags & FLAG_IS_DIR) != 0 {
                    self.has_dir_mutations = true;
                    // A directory's size is the recursive total of its contents; renames keep it.
                    preserved_size = old.map_or(0, |o| o.1);
                    eff_flags |= FLAG_SIZE_KNOWN;
                }
                let mut eff_ext = *ext;
                if let Some(prev) = old_ext {
                    // Journal records carry no creation/access time or security id; keep the
                    // known values until the metadata refresh that follows a rename.
                    if eff_ext.ctime == 0 {
                        eff_ext.ctime = prev.ctime;
                    }
                    if eff_ext.atime == 0 {
                        eff_ext.atime = prev.atime;
                    }
                    if eff_ext.sec_id == 0 {
                        eff_ext.sec_id = prev.sec_id;
                    }
                }
                eff_ext.attrs = (eff_ext.attrs & !ATTR_SYNTHETIC_MASK) | self.inherited_attr_bits(base, *parent_frn);
                let folded = fold_name(name);
                if let Some(&add_idx) = self.frn_to_added.get(frn) {
                    let e = &mut self.added[add_idx as usize];
                    if e.deleted {
                        self.active_added_count = self.active_added_count.saturating_add(1);
                    }
                    if preserved_size == 0 && (eff_flags & FLAG_SIZE_KNOWN) == 0 && e.size > 0 {
                        preserved_size = e.size;
                        if (e.flags & FLAG_SIZE_KNOWN) != 0 {
                            eff_flags |= FLAG_SIZE_KNOWN;
                        }
                    }
                    e.parent_frn = *parent_frn;
                    e.name = name.clone();
                    e.folded = folded;
                    e.size = preserved_size;
                    e.mtime = *mtime;
                    e.flags = eff_flags;
                    e.ext = eff_ext;
                    e.deleted = false;
                } else {
                    let idx = self.added.len() as u32;
                    self.added.push(OverlayEntry {
                        frn: *frn,
                        parent_frn: *parent_frn,
                        name: name.clone(),
                        folded,
                        size: preserved_size,
                        mtime: *mtime,
                        flags: eff_flags,
                        ext: eff_ext,
                        deleted: false,
                    });
                    self.frn_to_added.insert(*frn, idx);
                    self.active_added_count = self.active_added_count.saturating_add(1);
                }
                match old {
                    Some((old_parent, old_size, _)) if old_parent != *parent_frn => {
                        self.add_dir_size(base, old_parent, -(old_size as i64));
                        self.add_dir_size(base, *parent_frn, preserved_size as i64);
                    }
                    Some((_, old_size, _)) => {
                        self.add_dir_size(base, *parent_frn, preserved_size as i64 - old_size as i64);
                    }
                    None => self.add_dir_size(base, *parent_frn, preserved_size as i64),
                }
            }
            WalRecord::Delete { frn } => {
                if let Some((old_parent, old_size, _)) = self.live_entry(base, *frn) {
                    self.add_dir_size(base, old_parent, -(old_size as i64));
                }
                if let Some(base_idx) = base.lookup_frn(*frn) {
                    if (base.flags()[base_idx as usize] & FLAG_IS_DIR) != 0 {
                        self.has_dir_mutations = true;
                    }
                    self.set_tombstone(base_idx);
                }
                if let Some(&add_idx) = self.frn_to_added.get(frn) {
                    let e = &mut self.added[add_idx as usize];
                    if (e.flags & FLAG_IS_DIR) != 0 {
                        self.has_dir_mutations = true;
                    }
                    if !e.deleted {
                        e.deleted = true;
                        self.active_added_count = self.active_added_count.saturating_sub(1);
                    }
                }
            }
            WalRecord::MetaUpdate {
                frn,
                size,
                mtime,
                flags,
                ext,
            } => {
                if let Some((parent, old_size, old_flags)) = self.live_entry(base, *frn) {
                    let is_dir = ((*flags | old_flags) & FLAG_IS_DIR) != 0;
                    // Folder sizes are maintained from their contents, never from the file system.
                    let (new_size, new_flags) =
                        if is_dir { (old_size, *flags | FLAG_IS_DIR | FLAG_SIZE_KNOWN) } else { (*size, *flags) };
                    let mut eff_ext = *ext;
                    eff_ext.attrs = (eff_ext.attrs & !ATTR_SYNTHETIC_MASK) | self.inherited_attr_bits(base, parent);
                    if let Some(&add_idx) = self.frn_to_added.get(frn) {
                        let e = &mut self.added[add_idx as usize];
                        e.size = new_size;
                        e.mtime = *mtime;
                        e.flags = new_flags;
                        e.ext = eff_ext;
                    } else if let Some(base_idx) = base.lookup_frn(*frn) {
                        self.base_meta_updates.insert(base_idx, (new_size, *mtime, new_flags));
                        self.base_ext_updates.insert(base_idx, eff_ext);
                        self.mark_meta_bit(base_idx);
                    }
                    if !is_dir {
                        self.add_dir_size(base, parent, new_size as i64 - old_size as i64);
                    }
                }
            }
            WalRecord::Checkpoint { last_usn } => {
                if *last_usn > self.last_usn {
                    self.last_usn = *last_usn;
                }
            }
        }
        if record_for_wal {
            self.pending_wal.push(rec);
        }
    }

    /// Reconstruct parent directory path for an overlay entry, returning `None` if any
    /// ancestor directory was deleted in the live overlay.
    pub fn reconstruct_overlay_dir_path(
        &self,
        base: &SnapshotView,
        mut parent_frn: u64,
    ) -> Option<String> {
        let mut chain: Vec<String> = Vec::with_capacity(8);
        let mut depth = 0usize;
        while parent_frn != 0 && depth < 128 {
            if let Some(&add_idx) = self.frn_to_added.get(&parent_frn) {
                let e = &self.added[add_idx as usize];
                if e.deleted {
                    return None;
                }
                chain.push(e.name.clone());
                if e.parent_frn == parent_frn {
                    break;
                }
                parent_frn = e.parent_frn;
            } else if let Some(base_idx) = base.lookup_frn(parent_frn) {
                if self.is_tombstoned(base_idx) {
                    return None;
                }
                let base_dir = base.reconstruct_dir_path_with_overlay(self, base_idx)?;
                let base_name = base.orig_name_str(base.name_id()[base_idx as usize]);
                let mut out = if base_dir.ends_with('\\') {
                    format!("{base_dir}{base_name}")
                } else {
                    format!("{base_dir}\\{base_name}")
                };
                for seg in chain.iter().rev() {
                    out.push('\\');
                    out.push_str(seg);
                }
                return Some(out);
            } else {
                break;
            }
            depth += 1;
        }
        let mut out = format!("{}:", base.header.volume_letter as char);
        if chain.is_empty() {
            out.push('\\');
        } else {
            for seg in chain.iter().rev() {
                out.push('\\');
                out.push_str(seg);
            }
        }
        Some(out)
    }

    /// Take pending WAL records so disk I/O + `sync_data()` can run outside the write lock.
    pub fn take_pending_wal(&mut self) -> Vec<WalRecord> {
        std::mem::take(&mut self.pending_wal)
    }

    /// Restore unsaved WAL records to the front of `pending_wal` if disk flush failed.
    pub fn restore_pending_wal(&mut self, mut failed: Vec<WalRecord>) {
        if failed.is_empty() {
            return;
        }
        failed.append(&mut self.pending_wal);
        self.pending_wal = failed;
    }

    /// Append pending WAL records atomically with per-record xxh3 integrity check.
    /// Does not drop records from `pending_wal` until `write_all` + `sync_data` succeed.
    #[cfg(test)]
    pub fn flush_wal(&mut self, wal_path: &Path) -> io::Result<()> {
        if self.pending_wal.is_empty() {
            return Ok(());
        }
        let batch = self.take_pending_wal();
        if let Err(e) = write_wal_records(wal_path, &batch) {
            self.restore_pending_wal(batch);
            return Err(e);
        }
        Ok(())
    }
}

/// Write a detached batch of WAL records to disk with `sync_data()`, callable outside locks.
pub fn write_wal_records(wal_path: &Path, records: &[WalRecord]) -> io::Result<u64> {
    if records.is_empty() {
        return Ok(fs::metadata(wal_path).map(|m| m.len()).unwrap_or(0));
    }
    let need_header = !wal_path.exists() || fs::metadata(wal_path)?.len() == 0;
    let mut f = OpenOptions::new().create(true).append(true).open(wal_path)?;
    if need_header {
        f.write_all(&WAL_MAGIC)?;
    }
    let mut buf = Vec::with_capacity(records.len() * 48);
    for rec in records {
        encode_wal_record(&mut buf, rec);
    }
    f.write_all(&buf)?;
    f.sync_data()?;
    Ok(f.metadata().map(|m| m.len()).unwrap_or(0))
}

impl DeltaOverlay {

    /// Replay existing WAL records onto this overlay (ignoring any truncated crash tail).
    pub fn replay_wal(&mut self, base: &SnapshotView, wal_path: &Path) -> io::Result<usize> {
        let mut f = match File::open(wal_path) {
            Ok(f) => f,
            Err(e) if e.kind() == io::ErrorKind::NotFound => return Ok(0),
            Err(e) => return Err(e),
        };
        let mut data = Vec::new();
        f.read_to_end(&mut data)?;
        if data.len() < 4 || data[0..4] != WAL_MAGIC {
            return Ok(0);
        }
        let mut pos = 4;
        let mut replayed = 0;
        while pos + 12 <= data.len() {
            let rlen = u32::from_le_bytes(data[pos..pos + 4].try_into().unwrap()) as usize;
            let crc = u64::from_le_bytes(data[pos + 4..pos + 12].try_into().unwrap());
            pos += 12;
            if pos + rlen > data.len() {
                break; // truncated tail from power loss; stop cleanly
            }
            let body = &data[pos..pos + rlen];
            pos += rlen;
            if xxh3_64(body) != crc {
                break;
            }
            if let Some(rec) = decode_wal_record(body) {
                self.apply_record(base, rec, false);
                replayed += 1;
            }
        }
        Ok(replayed)
    }

    /// Export merged active RawEntries (test oracle for `MergedSource`).
    #[cfg(test)]
    pub fn materialize_merged(&self, base: &SnapshotView) -> Vec<RawEntry> {
        let n = base.entry_count();
        let parents = base.parent_idx();
        let nids = base.name_id();
        let frns = base.frn();
        let sizes = base.size();
        let mtimes = base.mtime();
        let flags = base.flags();

        let mut out = Vec::with_capacity(n + self.added.len());
        for i in 0..n {
            if self.is_tombstoned(i as u32) {
                continue;
            }
            let pidx = parents[i];
            let pfrn = if pidx == ROOT_PARENT || (pidx as usize) >= n {
                0
            } else {
                frns[pidx as usize]
            };
            let (sz, mt, fl) = self
                .meta_override(i as u32)
                .unwrap_or((sizes[i], mtimes[i], flags[i]));
            out.push(RawEntry {
                frn: frns[i],
                parent_frn: pfrn,
                name: base.orig_name_str(nids[i]).to_string(),
                size: sz,
                mtime: mt,
                flags: fl,
                ext: self.ext_override(i as u32).unwrap_or_else(|| base.ext_meta(i as u32)),
            });
        }
        for e in &self.added {
            if e.deleted {
                continue;
            }
            out.push(RawEntry {
                frn: e.frn,
                parent_frn: e.parent_frn,
                name: e.name.clone(),
                size: e.size,
                mtime: e.mtime,
                flags: e.flags,
                ext: e.ext,
            });
        }
        out
    }
}

fn encode_wal_record(out: &mut Vec<u8>, rec: &WalRecord) {
    let mut body = Vec::with_capacity(64);
    match rec {
        WalRecord::Upsert {
            frn,
            parent_frn,
            size,
            mtime,
            flags,
            ext,
            name,
        } => {
            let nb = name.as_bytes();
            body.push(WAL_OP_UPSERT);
            body.push(*flags);
            body.extend_from_slice(&(nb.len().min(u16::MAX as usize) as u16).to_le_bytes());
            body.extend_from_slice(&frn.to_le_bytes());
            body.extend_from_slice(&parent_frn.to_le_bytes());
            body.extend_from_slice(&size.to_le_bytes());
            body.extend_from_slice(&mtime.to_le_bytes());
            encode_ext(&mut body, ext);
            body.extend_from_slice(&nb[..nb.len().min(u16::MAX as usize)]);
        }
        WalRecord::Delete { frn } => {
            body.push(WAL_OP_DELETE);
            body.extend_from_slice(&frn.to_le_bytes());
        }
        WalRecord::MetaUpdate {
            frn,
            size,
            mtime,
            flags,
            ext,
        } => {
            body.push(WAL_OP_META);
            body.push(*flags);
            body.extend_from_slice(&frn.to_le_bytes());
            body.extend_from_slice(&size.to_le_bytes());
            body.extend_from_slice(&mtime.to_le_bytes());
            encode_ext(&mut body, ext);
        }
        WalRecord::Checkpoint { last_usn } => {
            body.push(WAL_OP_CHECKPOINT);
            body.extend_from_slice(&last_usn.to_le_bytes());
        }
    }
    let crc = xxh3_64(&body);
    out.extend_from_slice(&(body.len() as u32).to_le_bytes());
    out.extend_from_slice(&crc.to_le_bytes());
    out.extend_from_slice(&body);
}

fn encode_ext(body: &mut Vec<u8>, ext: &ExtMeta) {
    body.extend_from_slice(&ext.ctime.to_le_bytes());
    body.extend_from_slice(&ext.atime.to_le_bytes());
    body.extend_from_slice(&ext.attrs.to_le_bytes());
    body.extend_from_slice(&ext.sec_id.to_le_bytes());
}

fn decode_ext(b: &[u8]) -> Option<ExtMeta> {
    Some(ExtMeta {
        ctime: u32::from_le_bytes(b.get(0..4)?.try_into().ok()?),
        atime: u32::from_le_bytes(b.get(4..8)?.try_into().ok()?),
        attrs: u32::from_le_bytes(b.get(8..12)?.try_into().ok()?),
        sec_id: u32::from_le_bytes(b.get(12..16)?.try_into().ok()?),
    })
}

fn decode_wal_record(body: &[u8]) -> Option<WalRecord> {
    if body.is_empty() {
        return None;
    }
    match body[0] {
        WAL_OP_UPSERT if body.len() >= 48 => {
            let flags = body[1];
            let nlen = u16::from_le_bytes([body[2], body[3]]) as usize;
            if 48 + nlen > body.len() {
                return None;
            }
            Some(WalRecord::Upsert {
                flags,
                frn: u64::from_le_bytes(body[4..12].try_into().ok()?),
                parent_frn: u64::from_le_bytes(body[12..20].try_into().ok()?),
                size: u64::from_le_bytes(body[20..28].try_into().ok()?),
                mtime: u32::from_le_bytes(body[28..32].try_into().ok()?),
                ext: decode_ext(&body[32..48])?,
                name: String::from_utf8_lossy(&body[48..48 + nlen]).into_owned(),
            })
        }
        WAL_OP_DELETE if body.len() >= 9 => Some(WalRecord::Delete {
            frn: u64::from_le_bytes(body[1..9].try_into().ok()?),
        }),
        WAL_OP_META if body.len() >= 38 => Some(WalRecord::MetaUpdate {
            flags: body[1],
            frn: u64::from_le_bytes(body[2..10].try_into().ok()?),
            size: u64::from_le_bytes(body[10..18].try_into().ok()?),
            mtime: u32::from_le_bytes(body[18..22].try_into().ok()?),
            ext: decode_ext(&body[22..38])?,
        }),
        WAL_OP_CHECKPOINT if body.len() >= 9 => Some(WalRecord::Checkpoint {
            last_usn: i64::from_le_bytes(body[1..9].try_into().ok()?),
        }),
        _ => None,
    }
}

/// Generational snapshot pointer helpers (`vol_C.current` -> `vol_C.<gen>.snap` / `.wal`).
pub fn snap_path(dir: &Path, letter: u8, generation: u64) -> PathBuf {
    dir.join(format!("vol_{}.{}.snap", (letter as char).to_ascii_uppercase(), generation))
}

pub fn wal_path(dir: &Path, letter: u8, generation: u64) -> PathBuf {
    dir.join(format!("vol_{}.{}.wal", (letter as char).to_ascii_uppercase(), generation))
}

pub fn current_ptr_path(dir: &Path, letter: u8) -> PathBuf {
    dir.join(format!("vol_{}.current", (letter as char).to_ascii_uppercase()))
}

pub fn read_current_generation(dir: &Path, letter: u8) -> Option<u64> {
    let txt = fs::read_to_string(current_ptr_path(dir, letter)).ok()?;
    txt.trim().strip_prefix("gen=")?.parse::<u64>().ok()
}

pub fn write_current_generation(dir: &Path, letter: u8, generation: u64) -> io::Result<()> {
    fs::create_dir_all(dir)?;
    let ptr = current_ptr_path(dir, letter);
    let tmp = dir.join(format!(
        "vol_{}.current.tmp",
        (letter as char).to_ascii_uppercase()
    ));
    {
        let mut f = File::create(&tmp)?;
        f.write_all(format!("gen={generation}\n").as_bytes())?;
        f.sync_all()?;
    }
    atomic_replace(&tmp, &ptr)
}

#[cfg(windows)]
fn atomic_replace(src: &Path, dst: &Path) -> io::Result<()> {
    use std::os::windows::ffi::OsStrExt;
    use windows_sys::Win32::Storage::FileSystem::{
        MOVEFILE_REPLACE_EXISTING, MOVEFILE_WRITE_THROUGH, MoveFileExW,
    };
    let s: Vec<u16> = src.as_os_str().encode_wide().chain(std::iter::once(0)).collect();
    let d: Vec<u16> = dst.as_os_str().encode_wide().chain(std::iter::once(0)).collect();
    let ok = unsafe { MoveFileExW(s.as_ptr(), d.as_ptr(), MOVEFILE_REPLACE_EXISTING | MOVEFILE_WRITE_THROUGH) };
    if ok == 0 {
        return Err(io::Error::last_os_error());
    }
    Ok(())
}

#[cfg(not(windows))]
fn atomic_replace(src: &Path, dst: &Path) -> io::Result<()> {
    fs::rename(src, dst)
}

#[cfg(test)]
mod tests {
    use super::*;

    // ---- Peak-memory benches (run one per process):
    // cargo test --release -- --ignored --nocapture bench_peak_<name>
    #[cfg(windows)]
    fn peak_private_mib() -> f64 {
        #[repr(C)]
        struct Pmc {
            cb: u32,
            page_fault_count: u32,
            peak_working_set: usize,
            working_set: usize,
            quota_peak_paged: usize,
            quota_paged: usize,
            quota_peak_nonpaged: usize,
            quota_nonpaged: usize,
            pagefile: usize,
            peak_pagefile: usize,
        }
        unsafe extern "system" {
            fn GetCurrentProcess() -> isize;
            fn K32GetProcessMemoryInfo(h: isize, pmc: *mut Pmc, cb: u32) -> i32;
        }
        let mut pmc: Pmc = unsafe { std::mem::zeroed() };
        pmc.cb = std::mem::size_of::<Pmc>() as u32;
        unsafe { K32GetProcessMemoryInfo(GetCurrentProcess(), &mut pmc, pmc.cb) };
        pmc.peak_pagefile as f64 / (1024.0 * 1024.0)
    }

    fn bench_n() -> usize {
        std::env::var("SG_BENCH_N").ok().and_then(|v| v.parse().ok()).unwrap_or(7_000_000)
    }

    /// ~3.5 entries per distinct name, ~20 byte names, directory-like parent fan-out.
    fn bench_name(i: usize) -> String {
        let k = (i as u64).wrapping_mul(0x9E37_79B9_7F4A_7C15) % (i as u64 / 3 + 1).max(1);
        format!("file_{k:08}_{}.dat", k % 7)
    }

    fn bench_entry(i: usize) -> (u64, u64, u64, u32, u8) {
        let frn = 1000 + i as u64;
        let parent = if i < 64 { 0 } else { 1000 + (i as u64 % (i as u64 / 16 + 1)) };
        (frn, parent, i as u64 * 7, i as u32, 0)
    }

    #[cfg(windows)]
    #[test]
    #[ignore]
    fn bench_peak_stream_writer() {
        let n = bench_n();
        let dir = temp_dir("bench_stream");
        let mut batch = EntryBatch::default();
        batch.reserve(n);
        let mut arena = Vec::new();
        let mut refs = Vec::with_capacity(n);
        for i in 0..n {
            let name = bench_name(i);
            refs.push((arena.len() as u32, name.len() as u16));
            arena.extend_from_slice(name.as_bytes());
        }
        let aid = batch.add_arena(arena).unwrap();
        for (i, (off, len)) in refs.into_iter().enumerate() {
            let (frn, parent_frn, size, mtime, flags) = bench_entry(i);
            batch.push(frn, parent_frn, size, mtime, flags, ExtMeta::default(), aid, off, len);
        }
        let t = std::time::Instant::now();
        write_snapshot(&dir.join("b.snap"), b'F', 1, 1, 1, &batch).unwrap();
        println!("stream writer: n={n} {:?} peak_private={:.0} MiB", t.elapsed(), peak_private_mib());
        let _ = fs::remove_dir_all(&dir);
    }

    #[cfg(windows)]
    fn bench_base_with_overlay(dir: &Path) -> (SnapshotView, DeltaOverlay) {
        let n = bench_n();
        let sp = dir.join("vol_F.1.snap");
        if !sp.exists() {
            let entries: Vec<RawEntry> = (0..n)
                .map(|i| {
                    let (frn, parent_frn, size, mtime, flags) = bench_entry(i);
                    RawEntry { frn, parent_frn, name: bench_name(i), size, mtime, flags, ext: Default::default() }
                })
                .collect();
            write_snapshot(&sp, b'F', 1, 1, 1, entries.as_slice()).unwrap();
        }
        let view = SnapshotView::open(sp, 1).unwrap();
        let mut ov = DeltaOverlay::new(view.entry_count(), 1);
        for k in 0..60_000u64 {
            let frn = 1000 + (k * 97) % n as u64;
            let rec = match k % 3 {
                0 => WalRecord::Delete { frn },
                1 => WalRecord::MetaUpdate { frn, size: k, mtime: 5, flags: FLAG_SIZE_KNOWN, ext: Default::default() },
                _ => WalRecord::Upsert { frn: 50_000_000 + k, parent_frn: frn, size: 1, mtime: 2, flags: 0, name: format!("new_{k}.txt"), ext: Default::default() },
            };
            ov.apply_record(&view, rec, false);
        }
        (view, ov)
    }

    #[cfg(windows)]
    #[test]
    #[ignore]
    fn bench_peak_compaction_stream() {
        let dir = std::env::temp_dir().join("sg_idx_bench_compact_stream");
        let _ = fs::create_dir_all(&dir);
        let (view, ov) = bench_base_with_overlay(&dir);
        let base_peak = peak_private_mib();
        let t = std::time::Instant::now();
        let merged = MergedSource::new(&view, &ov);
        write_snapshot(&dir.join("d.snap"), b'F', 1, 1, 2, &merged).unwrap();
        println!("stream compaction: {:?} peak_private={:.0} MiB (before={base_peak:.0})", t.elapsed(), peak_private_mib());
    }

    /// Deterministic synthetic volume: duplicate names (dedup), case variants (orig arena),
    /// non-ASCII names, hardlinks (repeated FRN), FRN 0, self-parented and missing parents.
    fn synthetic_entries(n: usize, seed: u64) -> Vec<RawEntry> {
        let mut x = seed;
        let mut next = move || {
            x ^= x << 13;
            x ^= x >> 7;
            x ^= x << 17;
            x
        };
        let stems = ["readme", "Main", "MAIN", "lib", "报告", "Ünïcödé", "a", "build.rs", "x"];
        let exts = ["", ".txt", ".GO", ".pdf", ".rs"];
        let mut out = Vec::with_capacity(n);
        for i in 0..n {
            let r = next();
            let frn = match r % 97 {
                0 => 0,
                1 if i > 0 => out.get(i - 1).map(|e: &RawEntry| e.frn).unwrap_or(1),
                _ => 1000 + i as u64,
            };
            let parent_frn = match (r >> 8) % 11 {
                0 => 0,
                1 => frn,
                2 => 77_777_777,
                _ => 1000 + (next() % (i as u64 + 1)),
            };
            let name = format!(
                "{}{}{}",
                stems[(r >> 16) as usize % stems.len()],
                if (r >> 24) % 3 == 0 { String::new() } else { ((r >> 28) % 50).to_string() },
                exts[(r >> 40) as usize % exts.len()]
            );
            out.push(RawEntry {
                frn,
                parent_frn,
                name,
                size: next() % 1_000_000,
                mtime: (next() % 2_000_000_000) as u32,
                flags: (next() % 16) as u8,
                ext: Default::default(),
            });
        }
        out
    }

    #[test]
    fn merged_source_matches_materialized_compaction() {
        let dir = temp_dir("merged_equiv");
        let base_entries = synthetic_entries(5_000, 42);
        let sp = dir.join("vol_F.1.snap");
        write_snapshot(&sp, b'F', 9, 8, 7, base_entries.as_slice()).unwrap();
        let view = SnapshotView::open(sp, 1).unwrap();
        let mut ov = DeltaOverlay::new(view.entry_count(), 7);
        for (k, e) in base_entries.iter().enumerate().filter(|(_, e)| e.frn != 0).step_by(13) {
            let rec = match k % 4 {
                0 => WalRecord::Delete { frn: e.frn },
                1 => WalRecord::MetaUpdate { frn: e.frn, size: 123, mtime: 456, flags: FLAG_SIZE_KNOWN, ext: Default::default() },
                2 => WalRecord::Upsert {
                    frn: e.frn,
                    parent_frn: 1000,
                    size: 0,
                    mtime: 9,
                    flags: 0,
                    name: format!("renamed_{k}.TXT"),
                    ext: Default::default(),
                },
                _ => WalRecord::Upsert {
                    frn: 9_000_000 + k as u64,
                    parent_frn: e.frn,
                    size: 5,
                    mtime: 10,
                    flags: FLAG_SIZE_KNOWN,
                    name: format!("新文件{k}"),
                    ext: Default::default(),
                },
            };
            ov.apply_record(&view, rec, false);
        }
        ov.apply_record(&view, WalRecord::Delete { frn: 9_000_000 + 3 }, false);

        let a = dir.join("legacy.snap");
        let b = dir.join("merged.snap");
        write_snapshot(&a, b'F', 9, 8, 11, ov.materialize_merged(&view).as_slice()).unwrap();
        let merged = MergedSource::new(&view, &ov);
        write_snapshot(&b, b'F', 9, 8, 11, &merged).unwrap();
        assert!(fs::read(&a).unwrap() == fs::read(&b).unwrap(), "compacted snapshot bytes differ");
        drop(merged);
        drop(view);
        let _ = fs::remove_dir_all(&dir);
    }

    fn temp_dir(tag: &str) -> PathBuf {
        let p = std::env::temp_dir().join(format!(
            "sg_idx_test_{}_{}",
            tag,
            std::process::id()
        ));
        let _ = fs::remove_dir_all(&p);
        fs::create_dir_all(&p).unwrap();
        p
    }

    #[test]
    fn snapshot_mmap_and_wal_roundtrip() {
        let dir = temp_dir("snap_wal");
        let raw = vec![
            RawEntry { frn: 10, parent_frn: 0, name: "Project".into(), size: 0, mtime: 100, flags: FLAG_IS_DIR, ext: Default::default() },
            RawEntry { frn: 20, parent_frn: 10, name: "SnipGlyph".into(), size: 0, mtime: 110, flags: FLAG_IS_DIR, ext: Default::default() },
            RawEntry { frn: 30, parent_frn: 20, name: "Main.go".into(), size: 2048, mtime: 120, flags: FLAG_SIZE_KNOWN, ext: Default::default() },
            RawEntry { frn: 31, parent_frn: 20, name: "readme.md".into(), size: 512, mtime: 130, flags: FLAG_SIZE_KNOWN, ext: Default::default() },
        ];
        let sp = snap_path(&dir, b'F', 1);
        write_snapshot(&sp, b'F', 0xDEAD_BEEF, 999, 1000, raw.as_slice()).unwrap();
        write_current_generation(&dir, b'F', 1).unwrap();
        assert_eq!(read_current_generation(&dir, b'F'), Some(1));

        let view = SnapshotView::open(sp.clone(), 1).unwrap();
        assert_eq!(view.entry_count(), 4);
        assert_eq!(view.header.base_usn, 1000);
        let main_idx = view.lookup_frn(30).unwrap();
        assert_eq!(view.orig_name_str(view.name_id()[main_idx as usize]), "Main.go");
        assert_eq!(view.reconstruct_dir_path(main_idx), r"F:\Project\SnipGlyph");

        // Apply WAL delta: delete readme.md, add new file, checkpoint USN
        let wp = wal_path(&dir, b'F', 1);
        let mut ov = DeltaOverlay::new(view.entry_count(), view.header.base_usn);
        ov.apply_record(&view, WalRecord::Delete { frn: 31 }, true);
        ov.apply_record(
            &view,
            WalRecord::Upsert {
                frn: 40,
                parent_frn: 20,
                size: 8192,
                mtime: 200,
                flags: FLAG_SIZE_KNOWN,
                name: "Launcher.rs".into(),
                ext: Default::default(),
            },
            true,
        );
        ov.apply_record(&view, WalRecord::Checkpoint { last_usn: 2500 }, true);
        ov.flush_wal(&wp).unwrap();

        // Reload fresh overlay from WAL
        let mut ov2 = DeltaOverlay::new(view.entry_count(), view.header.base_usn);
        let replayed = ov2.replay_wal(&view, &wp).unwrap();
        assert_eq!(replayed, 3);
        assert_eq!(ov2.last_usn, 2500);
        assert!(ov2.is_tombstoned(view.lookup_frn(31).unwrap()));
        assert_eq!(
            ov2.reconstruct_overlay_dir_path(&view, 20).as_deref(),
            Some(r"F:\Project\SnipGlyph")
        );

        // Materialize merged entries for gen=2 compaction
        let merged = ov2.materialize_merged(&view);
        assert_eq!(merged.len(), 4);
        assert!(merged.iter().any(|e| e.name == "Launcher.rs" && e.size == 8192));
        assert!(!merged.iter().any(|e| e.name == "readme.md"));

        drop(view);
        let _ = fs::remove_dir_all(&dir);
    }

    #[test]
    fn snapshot_rejects_truncated_and_corrupted_sections() {
        let dir = temp_dir("corrupt");
        let sp = dir.join("vol_C.1.snap");
        let entries = vec![RawEntry {
            frn: 10,
            parent_frn: 0,
            name: "hello.txt".into(),
            size: 42,
            mtime: 1000,
            flags: 0,
            ext: Default::default(),
        }];
        write_snapshot(&sp, b'C', 1, 1, 1, entries.as_slice()).unwrap();
        let mut raw = fs::read(&sp).unwrap();
        raw[40..44].copy_from_slice(&999_999u32.to_le_bytes());
        let bad = dir.join("vol_C.bad.snap");
        fs::write(&bad, &raw).unwrap();
        assert!(SnapshotView::open(bad, 1).is_err());

        let mut raw2 = fs::read(&sp).unwrap();
        raw2[HEADER_BYTES] ^= 0xFF;
        let bad2 = dir.join("vol_C.bad2.snap");
        fs::write(&bad2, &raw2).unwrap();
        assert!(SnapshotView::open(bad2, 1).is_err());

        let _ = fs::remove_dir_all(&dir);
    }

    #[test]
    fn snapshot_delete_on_drop_cleans_files() {
        let dir = temp_dir("dropclean");
        let sp = dir.join("vol_D.7.snap");
        let entries = vec![RawEntry {
            frn: 10,
            parent_frn: 0,
            name: "a.bin".into(),
            size: 1,
            mtime: 100,
            flags: 0,
            ext: Default::default(),
        }];
        write_snapshot(&sp, b'D', 1, 1, 1, entries.as_slice()).unwrap();
        {
            let view = SnapshotView::open(sp.clone(), 7).unwrap();
            view.mark_delete_on_drop();
        }
        assert!(!sp.exists());
        let _ = fs::remove_dir_all(&dir);
    }

    fn ent(frn: u64, parent_frn: u64, name: &str, size: u64, flags: u8) -> RawEntry {
        RawEntry { frn, parent_frn, name: name.into(), size, mtime: 1, flags, ext: ExtMeta { ctime: 7, atime: 8, attrs: 0x20, sec_id: 0x101 } }
    }

    /// Effective recursive size of `frn` (base entry with overlay updates, or overlay entry).
    fn eff_size(view: &SnapshotView, ov: &DeltaOverlay, frn: u64) -> u64 {
        if let Some(&ai) = ov.frn_to_added.get(&frn) {
            return ov.added[ai as usize].size;
        }
        let bi = view.lookup_frn(frn).unwrap();
        ov.meta_override(bi).map_or(view.size()[bi as usize], |m| m.0)
    }

    fn eff_attrs(view: &SnapshotView, ov: &DeltaOverlay, frn: u64) -> u32 {
        if let Some(&ai) = ov.frn_to_added.get(&frn) {
            return ov.added[ai as usize].ext.attrs;
        }
        let bi = view.lookup_frn(frn).unwrap();
        ov.ext_override(bi).map_or(view.attrs()[bi as usize], |x| x.attrs)
    }

    #[test]
    fn folder_sizes_and_hidden_ancestors_follow_overlay_changes() {
        let dir = temp_dir("dirsizes");
        let sp = dir.join("vol_F.1.snap");
        let entries = vec![
            ent(22, 12, "f3.txt", 7, 0),
            ent(10, 0, "A", 999, FLAG_IS_DIR | FLAG_HIDDEN),
            ent(11, 10, "B", 0, FLAG_IS_DIR),
            ent(20, 11, "f1.txt", 100, 0),
            ent(21, 10, "f2.txt", 50, 0),
            ent(12, 0, "C", 0, FLAG_IS_DIR),
        ];
        write_snapshot(&sp, b'F', 1, 1, 1, entries.as_slice()).unwrap();
        let view = SnapshotView::open(sp, 1).unwrap();
        let none = DeltaOverlay::new(view.entry_count(), 1);
        assert_eq!(eff_size(&view, &none, 10), 150);
        assert_eq!(eff_size(&view, &none, 11), 100);
        assert_eq!(eff_size(&view, &none, 12), 7);
        assert_eq!(eff_attrs(&view, &none, 10) & ATTR_SYNTHETIC_MASK, 0);
        assert_eq!(eff_attrs(&view, &none, 11) & ATTR_SYNTHETIC_MASK, ATTR_UNDER_HIDDEN);
        assert_eq!(eff_attrs(&view, &none, 20), 0x20 | ATTR_UNDER_HIDDEN);
        assert_eq!(eff_attrs(&view, &none, 22), 0x20);
        let bi = view.lookup_frn(11).unwrap();
        assert_eq!(view.ext_meta(bi), ExtMeta { ctime: 7, atime: 8, attrs: 0x20 | ATTR_UNDER_HIDDEN, sec_id: 0x101 });
        assert!((view.flags()[bi as usize] & FLAG_SIZE_KNOWN) != 0);

        let x = |sec_id: u32| ExtMeta { ctime: 1, atime: 2, attrs: 0x20, sec_id };
        let records = vec![
            WalRecord::MetaUpdate { frn: 20, size: 300, mtime: 2, flags: FLAG_SIZE_KNOWN, ext: x(0) },
            WalRecord::Upsert { frn: 20, parent_frn: 12, size: 0, mtime: 2, flags: 0, ext: x(0), name: "f1.txt".into() },
            WalRecord::Delete { frn: 22 },
            WalRecord::Upsert { frn: 30, parent_frn: 11, size: 0, mtime: 3, flags: 0, ext: x(0), name: "g".into() },
            WalRecord::MetaUpdate { frn: 30, size: 5, mtime: 3, flags: FLAG_SIZE_KNOWN, ext: x(0) },
            WalRecord::Upsert { frn: 11, parent_frn: 12, size: 0, mtime: 4, flags: FLAG_IS_DIR, ext: x(0), name: "B".into() },
            WalRecord::MetaUpdate { frn: 11, size: 0, mtime: 4, flags: FLAG_IS_DIR, ext: x(0x222) },
        ];
        let mut ov = DeltaOverlay::new(view.entry_count(), 1);
        for r in records.clone() {
            ov.apply_record(&view, r, true);
        }
        let check = |ov: &DeltaOverlay| {
            assert_eq!(eff_size(&view, ov, 10), 50, "A keeps only f2");
            assert_eq!(eff_size(&view, ov, 11), 5, "B holds g");
            assert_eq!(eff_size(&view, ov, 12), 305, "C holds f1 and B");
            assert_eq!(eff_attrs(&view, ov, 20) & ATTR_SYNTHETIC_MASK, 0, "f1 left the hidden tree");
            assert_eq!(eff_attrs(&view, ov, 11) & ATTR_SYNTHETIC_MASK, 0, "B left the hidden tree");
            let b = &ov.added[ov.frn_to_added[&11] as usize];
            assert_eq!((b.ext.ctime, b.ext.sec_id), (1, 0x222));
        };
        check(&ov);

        // The WAL replays to the same state.
        let wal = dir.join("vol_F.1.wal");
        ov.flush_wal(&wal).unwrap();
        let mut replayed = DeltaOverlay::new(view.entry_count(), 1);
        assert_eq!(replayed.replay_wal(&view, &wal).unwrap(), records.len());
        check(&replayed);

        // Compaction recomputes the same folder sizes from file sizes.
        let sp2 = dir.join("vol_F.2.snap");
        write_snapshot(&sp2, b'F', 1, 1, 1, &MergedSource::new(&view, &ov)).unwrap();
        let v2 = SnapshotView::open(sp2, 2).unwrap();
        let fresh = DeltaOverlay::new(v2.entry_count(), 1);
        for frn in [10u64, 11, 12] {
            assert_eq!(eff_size(&v2, &fresh, frn), eff_size(&view, &ov, frn), "frn {frn}");
        }
        let gi = v2.lookup_frn(11).unwrap();
        assert_eq!(v2.sec_id()[gi as usize], 0x222);
        drop(v2);
        drop(view);
        let _ = fs::remove_dir_all(&dir);
    }
}
