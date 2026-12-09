//! 64-byte-aligned generational zero-copy mmap SoA snapshot format +
//! Win32 PrefetchVirtualMemory + append-only Delta WAL + in-memory DeltaOverlay.

use std::collections::HashMap;
use std::fs::{self, File, OpenOptions};
use std::io::{self, BufWriter, Read, Write};
use std::path::{Path, PathBuf};
use xxhash_rust::xxh3::xxh3_64;

pub const SNAP_MAGIC: [u8; 4] = *b"SGI1";
pub const SNAP_VERSION: u32 = 1;
pub const HEADER_BYTES: usize = 128;
pub const ROOT_PARENT: u32 = u32::MAX;
pub const NO_LINK: u32 = u32::MAX;
pub const ORIG_SAME_AS_FOLDED: u32 = u32::MAX;

pub const FLAG_IS_DIR: u8 = 1 << 0;
pub const FLAG_HIDDEN: u8 = 1 << 1;
pub const FLAG_SYSTEM: u8 = 1 << 2;
pub const FLAG_SIZE_KNOWN: u8 = 1 << 3;

pub const WAL_MAGIC: [u8; 4] = *b"SGW1";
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
    pub sections: [(u64, u64); 6],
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
        for (i, (off, len)) in self.sections.iter().enumerate() {
            let p = 48 + i * 12;
            // Store offset (u64) + len (u32 -> up to 4 GiB per section, fits 128B header neatly)
            b[p..p + 8].copy_from_slice(&off.to_le_bytes());
            b[p + 8..p + 12].copy_from_slice(&(*len as u32).to_le_bytes());
        }
        b[120..128].copy_from_slice(&self.checksum.to_le_bytes());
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
        let mut sections = [(0u64, 0u64); 6];
        for (i, slot) in sections.iter_mut().enumerate() {
            let p = 48 + i * 12;
            let off = u64::from_le_bytes(b[p..p + 8].try_into().unwrap());
            let len = u32::from_le_bytes(b[p + 8..p + 12].try_into().unwrap()) as u64;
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
            checksum: u64::from_le_bytes(b[120..128].try_into().unwrap()),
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
    pub fn open_and_prefetch(path: &Path) -> io::Result<Self> {
        use std::os::windows::ffi::OsStrExt;
        use windows_sys::Win32::Foundation::{CloseHandle, GENERIC_READ, INVALID_HANDLE_VALUE};
        use windows_sys::Win32::Storage::FileSystem::{
            CreateFileW, FILE_ATTRIBUTE_NORMAL, FILE_SHARE_DELETE, FILE_SHARE_READ,
            FILE_SHARE_WRITE, GetFileSizeEx, OPEN_EXISTING,
        };
        use windows_sys::Win32::System::Memory::{
            CreateFileMappingW, FILE_MAP_READ, MapViewOfFile, PAGE_READONLY,
            PrefetchVirtualMemory, WIN32_MEMORY_RANGE_ENTRY,
        };
        use windows_sys::Win32::System::Threading::GetCurrentProcess;

        let wide: Vec<u16> = path.as_os_str().encode_wide().chain(std::iter::once(0)).collect();
        let h_file = unsafe {
            CreateFileW(
                wide.as_ptr(),
                GENERIC_READ,
                FILE_SHARE_READ | FILE_SHARE_WRITE | FILE_SHARE_DELETE,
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

        // Prefetch entire snapshot into physical RAM via large concurrent sequential NVMe I/O
        // to eliminate Windows' 4KB lazy page-fault storm.
        let range = WIN32_MEMORY_RANGE_ENTRY {
            VirtualAddress: view.Value,
            NumberOfBytes: len,
        };
        unsafe {
            let _ = PrefetchVirtualMemory(GetCurrentProcess(), 1, &range, 0);
        }

        Ok(Self {
            ptr: view.Value as *const u8,
            len,
            h_map,
            h_file,
        })
    }

    #[cfg(not(windows))]
    pub fn open_and_prefetch(path: &Path) -> io::Result<Self> {
        let data = fs::read(path)?;
        Ok(Self { data })
    }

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
    backing: MmapBacking,
    pub header: SnapHeader,
    pub generation: u64,
    #[allow(dead_code)]
    pub path: PathBuf,
}

impl SnapshotView {
    pub fn open(path: PathBuf, generation: u64) -> io::Result<Self> {
        let backing = MmapBacking::open_and_prefetch(&path)?;
        let bytes = backing.as_bytes();
        let header = SnapHeader::decode(bytes)?;
        // Verify section bounds
        for (off, len) in header.sections {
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
        // Verify xxh3 checksum over payload after header
        let actual = xxh3_64(&bytes[HEADER_BYTES..]);
        if actual != header.checksum {
            return Err(io::Error::new(
                io::ErrorKind::InvalidData,
                format!("snapshot checksum mismatch: got {actual:#x} want {:#x}", header.checksum),
            ));
        }
        Ok(Self {
            backing,
            header,
            generation,
            path,
        })
    }

    #[inline]
    pub fn bytes_len(&self) -> u64 {
        self.backing.as_bytes().len() as u64
    }

    #[inline]
    fn section(&self, idx: usize) -> &[u8] {
        let (off, len) = self.header.sections[idx];
        &self.backing.as_bytes()[off as usize..(off + len) as usize]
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
    pub fn name_next_entry(&self) -> &[u32] {
        let s = self.section(4);
        let n = self.entry_count();
        unsafe { std::slice::from_raw_parts(s.as_ptr() as *const u32, n) }
    }

    #[inline]
    #[allow(dead_code)]
    pub fn first_child(&self) -> &[u32] {
        let s = self.section(4);
        let n = self.entry_count();
        let off = align64(n * 4);
        unsafe { std::slice::from_raw_parts(s.as_ptr().add(off) as *const u32, n) }
    }

    #[inline]
    #[allow(dead_code)]
    pub fn next_sibling(&self) -> &[u32] {
        let s = self.section(4);
        let n = self.entry_count();
        let off = align64(n * 4) * 2;
        unsafe { std::slice::from_raw_parts(s.as_ptr().add(off) as *const u32, n) }
    }

    #[inline]
    pub fn name_sorted_ids(&self) -> &[u32] {
        let s = self.section(5);
        let u = self.header.unique_names as usize;
        unsafe { std::slice::from_raw_parts(s.as_ptr() as *const u32, u) }
    }

    #[inline]
    fn frn_table(&self) -> (&[u64], &[u32]) {
        let s = self.section(5);
        let u = self.header.unique_names as usize;
        let cap = self.header.frn_table_cap as usize;
        let keys_off = align64(u * 4);
        let vals_off = keys_off + align64(cap * 8);
        unsafe {
            let keys = std::slice::from_raw_parts(s.as_ptr().add(keys_off) as *const u64, cap);
            let vals = std::slice::from_raw_parts(s.as_ptr().add(vals_off) as *const u32, cap);
            (keys, vals)
        }
    }

    /// O(1) FRN -> base entry_idx lookup in the open-addressed hash table.
    pub fn lookup_frn(&self, target_frn: u64) -> Option<u32> {
        let cap = self.header.frn_table_cap as usize;
        if cap == 0 || target_frn == 0 {
            return None;
        }
        let (keys, vals) = self.frn_table();
        let mask = cap - 1;
        let mut slot = (frn_hash(target_frn) as usize) & mask;
        for _ in 0..cap {
            let k = keys[slot];
            if k == 0 {
                return None;
            }
            if k == target_frn {
                return Some(vals[slot]);
            }
            slot = (slot + 1) & mask;
        }
        None
    }

    #[inline]
    pub fn orig_name_str(&self, name_id: u32) -> &str {
        let m = &self.name_meta()[name_id as usize];
        if m.orig_off == ORIG_SAME_AS_FOLDED {
            let s = &self.folded_arena()[m.folded_off as usize..m.folded_off as usize + m.folded_len as usize];
            unsafe { std::str::from_utf8_unchecked(s) }
        } else {
            let s = &self.orig_arena()[m.orig_off as usize..m.orig_off as usize + m.orig_len as usize];
            unsafe { std::str::from_utf8_unchecked(s) }
        }
    }

    #[inline]
    pub fn folded_name_str(&self, name_id: u32) -> &str {
        let m = &self.name_meta()[name_id as usize];
        let s = &self.folded_arena()[m.folded_off as usize..m.folded_off as usize + m.folded_len as usize];
        unsafe { std::str::from_utf8_unchecked(s) }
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
}

#[inline]
fn frn_hash(mut x: u64) -> u64 {
    x ^= x >> 33;
    x = x.wrapping_mul(0xff51afd7ed558ccd);
    x ^= x >> 33;
    x = x.wrapping_mul(0xc4ceb9fe1a85ec53);
    x ^ (x >> 33)
}

/// Compile RawEntry list into a 64-byte-aligned generational zero-copy snapshot file.
pub fn write_snapshot(
    path: &Path,
    volume_letter: u8,
    volume_serial: u64,
    usn_journal_id: u64,
    base_usn: i64,
    entries: &[RawEntry],
) -> io::Result<()> {
    let n = entries.len();
    // Map FRN -> first entry_idx (for resolving parent_frn -> parent_idx).
    // Directories have a single canonical FRN; files with hardlinks share FRN but aren't parents.
    let mut frn_to_idx: HashMap<u64, u32> = HashMap::with_capacity(n);
    for (i, e) in entries.iter().enumerate() {
        frn_to_idx.entry(e.frn).or_insert(i as u32);
    }

    // Intern distinct names by (folded, orig) pair -> name_id.
    // Using folded as primary grouping gives ~3-4x deduplication on Windows drives.
    let mut folded_arena: Vec<u8> = Vec::with_capacity(n * 8);
    let mut orig_arena: Vec<u8> = Vec::with_capacity(n * 3);
    let mut name_map: HashMap<(String, String), u32> = HashMap::with_capacity(n / 3 + 16);
    let mut name_metas: Vec<NameMeta> = Vec::with_capacity(n / 3 + 16);
    let mut entry_name_ids: Vec<u32> = Vec::with_capacity(n);
    let mut name_next_entry: Vec<u32> = vec![NO_LINK; n];

    for (i, e) in entries.iter().enumerate() {
        let folded = fold_name(&e.name);
        let key = (folded, e.name.clone());
        let nid = if let Some(&id) = name_map.get(&key) {
            id
        } else {
            let id = name_metas.len() as u32;
            let folded_off = folded_arena.len() as u32;
            let fb = key.0.as_bytes();
            let flen = fb.len().min(u16::MAX as usize);
            folded_arena.extend_from_slice(&fb[..flen]);
            folded_arena.push(0);

            let (orig_off, orig_len) = if key.0 == key.1 {
                (ORIG_SAME_AS_FOLDED, flen as u16)
            } else {
                let off = orig_arena.len() as u32;
                let ob = key.1.as_bytes();
                let olen = ob.len().min(u16::MAX as usize);
                orig_arena.extend_from_slice(&ob[..olen]);
                orig_arena.push(0);
                (off, olen as u16)
            };

            name_metas.push(NameMeta {
                folded_off,
                folded_len: flen as u16,
                flags: 0,
                orig_off,
                orig_len,
                _pad: 0,
                first_entry: NO_LINK,
                count: 0,
            });
            name_map.insert(key, id);
            id
        };
        entry_name_ids.push(nid);
        let meta = &mut name_metas[nid as usize];
        name_next_entry[i] = meta.first_entry;
        meta.first_entry = i as u32;
        meta.count += 1;
    }

    // Build parent_idx & per-folder child chains.
    let mut parent_idx: Vec<u32> = Vec::with_capacity(n);
    let mut first_child: Vec<u32> = vec![NO_LINK; n];
    let mut next_sibling: Vec<u32> = vec![NO_LINK; n];
    let mut frns: Vec<u64> = Vec::with_capacity(n);
    let mut sizes: Vec<u64> = Vec::with_capacity(n);
    let mut mtimes: Vec<u32> = Vec::with_capacity(n);
    let mut flags: Vec<u8> = Vec::with_capacity(n);

    for (i, e) in entries.iter().enumerate() {
        let pidx = if e.parent_frn == 0 || e.parent_frn == e.frn {
            ROOT_PARENT
        } else {
            frn_to_idx.get(&e.parent_frn).copied().unwrap_or(ROOT_PARENT)
        };
        parent_idx.push(pidx);
        if pidx != ROOT_PARENT {
            next_sibling[i] = first_child[pidx as usize];
            first_child[pidx as usize] = i as u32;
        }
        frns.push(e.frn);
        sizes.push(e.size);
        mtimes.push(e.mtime);
        flags.push(e.flags);
    }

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

    // Build flat open-addressed FRN hash table (load factor <= 0.65).
    let frn_cap = ((n * 16 / 10).max(16)).next_power_of_two();
    let mut frn_keys = vec![0u64; frn_cap];
    let mut frn_vals = vec![0u32; frn_cap];
    let mask = frn_cap - 1;
    for (i, &f) in frns.iter().enumerate() {
        if f == 0 {
            continue;
        }
        let mut slot = (frn_hash(f) as usize) & mask;
        loop {
            if frn_keys[slot] == 0 {
                frn_keys[slot] = f;
                frn_vals[slot] = i as u32;
                break;
            }
            if frn_keys[slot] == f {
                break; // keep first entry for hardlinked FRN
            }
            slot = (slot + 1) & mask;
        }
    }

    // Assemble aligned sections into one contiguous buffer so checksum & write are exact.
    let mut body: Vec<u8> = Vec::with_capacity(
        folded_arena.len() + orig_arena.len() + unique_names * 28 + n * 48 + frn_cap * 12 + 4096,
    );
    let mut sections = [(0u64, 0u64); 6];

    let push_pad = |buf: &mut Vec<u8>| {
        let rem = buf.len() & 63;
        if rem != 0 {
            buf.resize(buf.len() + (64 - rem), 0);
        }
    };

    // Section 0: FoldedNameArena
    let s0_off = HEADER_BYTES + body.len();
    body.extend_from_slice(&folded_arena);
    sections[0] = (s0_off as u64, folded_arena.len() as u64);
    push_pad(&mut body);

    // Section 1: OrigNameArena
    let s1_off = HEADER_BYTES + body.len();
    body.extend_from_slice(&orig_arena);
    sections[1] = (s1_off as u64, orig_arena.len() as u64);
    push_pad(&mut body);

    // Section 2: NameMeta
    let s2_off = HEADER_BYTES + body.len();
    let s2_bytes = unsafe {
        std::slice::from_raw_parts(
            name_metas.as_ptr() as *const u8,
            name_metas.len() * std::mem::size_of::<NameMeta>(),
        )
    };
    body.extend_from_slice(s2_bytes);
    sections[2] = (s2_off as u64, s2_bytes.len() as u64);
    push_pad(&mut body);

    // Section 3: EntryCols (parent_idx | name_id | frn | size | mtime | flags, each 64B aligned)
    let s3_off = HEADER_BYTES + body.len();
    let s3_start = body.len();
    extend_pod_aligned(&mut body, &parent_idx);
    extend_pod_aligned(&mut body, &entry_name_ids);
    extend_pod_aligned(&mut body, &frns);
    extend_pod_aligned(&mut body, &sizes);
    extend_pod_aligned(&mut body, &mtimes);
    extend_pod_aligned(&mut body, &flags);
    sections[3] = (s3_off as u64, (body.len() - s3_start) as u64);

    // Section 4: TreeAndNameLinks (name_next_entry | first_child | next_sibling)
    let s4_off = HEADER_BYTES + body.len();
    let s4_start = body.len();
    extend_pod_aligned(&mut body, &name_next_entry);
    extend_pod_aligned(&mut body, &first_child);
    extend_pod_aligned(&mut body, &next_sibling);
    sections[4] = (s4_off as u64, (body.len() - s4_start) as u64);

    // Section 5: PreSorted & FRN HashTable
    let s5_off = HEADER_BYTES + body.len();
    let s5_start = body.len();
    extend_pod_aligned(&mut body, &name_sorted_ids);
    extend_pod_aligned(&mut body, &frn_keys);
    extend_pod_aligned(&mut body, &frn_vals);
    sections[5] = (s5_off as u64, (body.len() - s5_start) as u64);

    let checksum = xxh3_64(&body);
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
        checksum,
    };

    if let Some(parent) = path.parent() {
        fs::create_dir_all(parent)?;
    }
    let file = File::create(path)?;
    let mut w = BufWriter::with_capacity(1024 * 1024, file);
    w.write_all(&header.encode())?;
    w.write_all(&body)?;
    w.flush()?;
    w.into_inner()
        .map_err(|e| e.into_error())?
        .sync_all()?;
    Ok(())
}

fn extend_pod_aligned<T: Copy>(buf: &mut Vec<u8>, slice: &[T]) {
    let raw = unsafe {
        std::slice::from_raw_parts(slice.as_ptr() as *const u8, std::mem::size_of_val(slice))
    };
    buf.extend_from_slice(raw);
    let rem = buf.len() & 63;
    if rem != 0 {
        buf.resize(buf.len() + (64 - rem), 0);
    }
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
    },
    Checkpoint {
        last_usn: i64,
    },
}

/// Live mutable delta layered on top of an immutable zero-copy SnapshotView.
pub struct DeltaOverlay {
    /// Bitset marking base SnapshotView entry_idx values that were deleted or superseded.
    pub tombstones: Vec<u64>,
    pub added: Vec<OverlayEntry>,
    pub frn_to_added: HashMap<u64, u32>,
    /// In-place size/mtime updates for base entries not renamed.
    pub base_meta_updates: HashMap<u32, (u64, u32, u8)>,
    pub last_usn: i64,
    pub pending_wal: Vec<WalRecord>,
}

impl DeltaOverlay {
    pub fn new(base_entries: usize, base_usn: i64) -> Self {
        Self {
            tombstones: vec![0u64; (base_entries + 63) / 64],
            added: Vec::new(),
            frn_to_added: HashMap::new(),
            base_meta_updates: HashMap::new(),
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

    #[inline]
    fn set_tombstone(&mut self, idx: u32) {
        let w = (idx as usize) >> 6;
        let b = (idx as usize) & 63;
        if w < self.tombstones.len() {
            self.tombstones[w] |= 1u64 << b;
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
                name,
            } => {
                if let Some(base_idx) = base.lookup_frn(*frn) {
                    self.set_tombstone(base_idx);
                }
                let folded = fold_name(name);
                if let Some(&add_idx) = self.frn_to_added.get(frn) {
                    let e = &mut self.added[add_idx as usize];
                    e.parent_frn = *parent_frn;
                    e.name = name.clone();
                    e.folded = folded;
                    e.size = *size;
                    e.mtime = *mtime;
                    e.flags = *flags;
                    e.deleted = false;
                } else {
                    let idx = self.added.len() as u32;
                    self.added.push(OverlayEntry {
                        frn: *frn,
                        parent_frn: *parent_frn,
                        name: name.clone(),
                        folded,
                        size: *size,
                        mtime: *mtime,
                        flags: *flags,
                        deleted: false,
                    });
                    self.frn_to_added.insert(*frn, idx);
                }
            }
            WalRecord::Delete { frn } => {
                if let Some(base_idx) = base.lookup_frn(*frn) {
                    self.set_tombstone(base_idx);
                }
                if let Some(&add_idx) = self.frn_to_added.get(frn) {
                    self.added[add_idx as usize].deleted = true;
                }
            }
            WalRecord::MetaUpdate {
                frn,
                size,
                mtime,
                flags,
            } => {
                if let Some(&add_idx) = self.frn_to_added.get(frn) {
                    let e = &mut self.added[add_idx as usize];
                    e.size = *size;
                    e.mtime = *mtime;
                    e.flags = *flags;
                } else if let Some(base_idx) = base.lookup_frn(*frn) {
                    if !self.is_tombstoned(base_idx) {
                        self.base_meta_updates.insert(base_idx, (*size, *mtime, *flags));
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

    pub fn reconstruct_overlay_dir_path(&self, base: &SnapshotView, mut parent_frn: u64) -> String {
        let mut chain: Vec<String> = Vec::with_capacity(8);
        let mut depth = 0usize;
        while parent_frn != 0 && depth < 128 {
            if let Some(&add_idx) = self.frn_to_added.get(&parent_frn) {
                let e = &self.added[add_idx as usize];
                if e.deleted {
                    break;
                }
                chain.push(e.name.clone());
                if e.parent_frn == parent_frn {
                    break;
                }
                parent_frn = e.parent_frn;
            } else if let Some(base_idx) = base.lookup_frn(parent_frn) {
                let base_dir = base.reconstruct_dir_path(base_idx);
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
                return out;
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
        out
    }

    /// Append pending WAL records atomically with per-record xxh3 integrity check.
    pub fn flush_wal(&mut self, wal_path: &Path) -> io::Result<()> {
        if self.pending_wal.is_empty() {
            return Ok(());
        }
        let need_header = !wal_path.exists() || fs::metadata(wal_path)?.len() == 0;
        let mut f = OpenOptions::new().create(true).append(true).open(wal_path)?;
        if need_header {
            f.write_all(&WAL_MAGIC)?;
        }
        let mut buf = Vec::with_capacity(self.pending_wal.len() * 48);
        for rec in self.pending_wal.drain(..) {
            encode_wal_record(&mut buf, &rec);
        }
        f.write_all(&buf)?;
        f.sync_data()?;
        Ok(())
    }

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

    /// Export merged active RawEntries for background compaction into gen+1 snapshot.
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
                .base_meta_updates
                .get(&(i as u32))
                .copied()
                .unwrap_or((sizes[i], mtimes[i], flags[i]));
            out.push(RawEntry {
                frn: frns[i],
                parent_frn: pfrn,
                name: base.orig_name_str(nids[i]).to_string(),
                size: sz,
                mtime: mt,
                flags: fl,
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
        } => {
            body.push(WAL_OP_META);
            body.push(*flags);
            body.extend_from_slice(&frn.to_le_bytes());
            body.extend_from_slice(&size.to_le_bytes());
            body.extend_from_slice(&mtime.to_le_bytes());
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

fn decode_wal_record(body: &[u8]) -> Option<WalRecord> {
    if body.is_empty() {
        return None;
    }
    match body[0] {
        WAL_OP_UPSERT if body.len() >= 32 => {
            let flags = body[1];
            let nlen = u16::from_le_bytes([body[2], body[3]]) as usize;
            if 32 + nlen > body.len() {
                return None;
            }
            Some(WalRecord::Upsert {
                flags,
                frn: u64::from_le_bytes(body[4..12].try_into().ok()?),
                parent_frn: u64::from_le_bytes(body[12..20].try_into().ok()?),
                size: u64::from_le_bytes(body[20..28].try_into().ok()?),
                mtime: u32::from_le_bytes(body[28..32].try_into().ok()?),
                name: String::from_utf8_lossy(&body[32..32 + nlen]).into_owned(),
            })
        }
        WAL_OP_DELETE if body.len() >= 9 => Some(WalRecord::Delete {
            frn: u64::from_le_bytes(body[1..9].try_into().ok()?),
        }),
        WAL_OP_META if body.len() >= 22 => Some(WalRecord::MetaUpdate {
            flags: body[1],
            frn: u64::from_le_bytes(body[2..10].try_into().ok()?),
            size: u64::from_le_bytes(body[10..18].try_into().ok()?),
            mtime: u32::from_le_bytes(body[18..22].try_into().ok()?),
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
    fs::write(&tmp, format!("gen={generation}\n"))?;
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
            RawEntry { frn: 10, parent_frn: 0, name: "Project".into(), size: 0, mtime: 100, flags: FLAG_IS_DIR },
            RawEntry { frn: 20, parent_frn: 10, name: "SnipGlyph".into(), size: 0, mtime: 110, flags: FLAG_IS_DIR },
            RawEntry { frn: 30, parent_frn: 20, name: "Main.go".into(), size: 2048, mtime: 120, flags: FLAG_SIZE_KNOWN },
            RawEntry { frn: 31, parent_frn: 20, name: "readme.md".into(), size: 512, mtime: 130, flags: FLAG_SIZE_KNOWN },
        ];
        let sp = snap_path(&dir, b'F', 1);
        write_snapshot(&sp, b'F', 0xDEAD_BEEF, 999, 1000, &raw).unwrap();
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
        assert_eq!(ov2.reconstruct_overlay_dir_path(&view, 20), r"F:\Project\SnipGlyph");

        // Materialize merged entries for gen=2 compaction
        let merged = ov2.materialize_merged(&view);
        assert_eq!(merged.len(), 4);
        assert!(merged.iter().any(|e| e.name == "Launcher.rs" && e.size == 8192));
        assert!(!merged.iter().any(|e| e.name == "readme.md"));

        drop(view);
        let _ = fs::remove_dir_all(&dir);
    }
}
