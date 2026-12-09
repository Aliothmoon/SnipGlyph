//! Windows NTFS raw `$MFT` direct reader:
//! - Uses `FSCTL_GET_NTFS_VOLUME_DATA` for volume geometry
//! - Uses `FSCTL_GET_RETRIEVAL_POINTERS` on `\\.\X:\$MFT` for fragmented MFT extents
//! - Reads extents in 8 MiB chunks across 4 concurrent volume handles
//! - Applies 512-byte USA (Update Sequence Array) sector fixup before parsing
//! - Extracts authoritative `$STANDARD_INFORMATION` mtime, unnamed `$DATA` real size,
//!   and ALL Win32/POSIX `$FILE_NAME` hardlink names (filtering DOS 8.3 duplicates).

use crate::snapshot::{FLAG_HIDDEN, FLAG_IS_DIR, FLAG_SIZE_KNOWN, FLAG_SYSTEM, RawEntry};
use rayon::prelude::*;
use std::collections::HashMap;
use std::io;

const NTFS_FILE_MAGIC: [u8; 4] = *b"FILE";
const ATTR_STANDARD_INFO: u32 = 0x10;
const ATTR_FILE_NAME: u32 = 0x30;
const ATTR_DATA: u32 = 0x80;
const ATTR_END: u32 = 0xFFFF_FFFF;

const FILE_ATTR_HIDDEN: u32 = 0x0002;
const FILE_ATTR_SYSTEM: u32 = 0x0004;
const FILE_ATTR_DIRECTORY: u32 = 0x0010;

/// Windows FILETIME epoch offset (1601-01-01 to 1970-01-01 in 100ns ticks).
const FILETIME_UNIX_DIFF: u64 = 116_444_736_000_000_000;

#[inline]
pub fn filetime_to_unix_secs(ft: u64) -> u32 {
    if ft <= FILETIME_UNIX_DIFF {
        return 0;
    }
    ((ft - FILETIME_UNIX_DIFF) / 10_000_000).min(u32::MAX as u64) as u32
}

#[derive(Debug, Clone, Copy)]
pub struct NtfsVolumeInfo {
    pub volume_serial: u64,
    pub bytes_per_sector: u32,
    pub bytes_per_cluster: u32,
    pub bytes_per_record: u32,
    pub mft_valid_data_len: u64,
}

#[derive(Debug, Clone, Copy)]
pub struct MftExtent {
    pub vcn: i64,
    pub lcn: i64,
    pub cluster_count: i64,
}

/// Discover all local fixed NTFS drive letters (e.g. `['C', 'D', 'F', 'G']`).
#[cfg(windows)]
pub fn enumerate_fixed_ntfs_drives() -> Vec<u8> {
    use windows_sys::Win32::Storage::FileSystem::{
        GetDriveTypeW, GetLogicalDrives, GetVolumeInformationW,
    };
    const DRIVE_FIXED: u32 = 3;

    let mask = unsafe { GetLogicalDrives() };
    let mut out = Vec::new();
    for i in 0..26u8 {
        if (mask & (1u32 << i)) == 0 {
            continue;
        }
        let letter = b'A' + i;
        let root: [u16; 4] = [letter as u16, b':' as u16, b'\\' as u16, 0];
        if unsafe { GetDriveTypeW(root.as_ptr()) } != DRIVE_FIXED {
            continue;
        }
        let mut fs_name = [0u16; 32];
        let ok = unsafe {
            GetVolumeInformationW(
                root.as_ptr(),
                std::ptr::null_mut(),
                0,
                std::ptr::null_mut(),
                std::ptr::null_mut(),
                std::ptr::null_mut(),
                fs_name.as_mut_ptr(),
                fs_name.len() as u32,
            )
        };
        if ok != 0 {
            let len = fs_name.iter().position(|&c| c == 0).unwrap_or(fs_name.len());
            let fs = String::from_utf16_lossy(&fs_name[..len]);
            if fs.eq_ignore_ascii_case("NTFS") {
                out.push(letter);
            }
        }
    }
    out
}

#[cfg(not(windows))]
pub fn enumerate_fixed_ntfs_drives() -> Vec<u8> {
    Vec::new()
}

#[cfg(windows)]
pub fn query_ntfs_volume_info(letter: u8) -> io::Result<NtfsVolumeInfo> {
    use windows_sys::Win32::Foundation::{CloseHandle, INVALID_HANDLE_VALUE};
    use windows_sys::Win32::Storage::FileSystem::{
        CreateFileW, FILE_READ_DATA, FILE_SHARE_DELETE, FILE_SHARE_READ, FILE_SHARE_WRITE,
        OPEN_EXISTING,
    };
    use windows_sys::Win32::System::IO::DeviceIoControl;
    use windows_sys::Win32::System::Ioctl::{FSCTL_GET_NTFS_VOLUME_DATA, NTFS_VOLUME_DATA_BUFFER};

    let path: Vec<u16> = format!(r"\\.\{}:", letter as char)
        .encode_utf16()
        .chain(std::iter::once(0))
        .collect();
    let h = unsafe {
        CreateFileW(
            path.as_ptr(),
            FILE_READ_DATA,
            FILE_SHARE_READ | FILE_SHARE_WRITE | FILE_SHARE_DELETE,
            std::ptr::null(),
            OPEN_EXISTING,
            0,
            std::ptr::null_mut(),
        )
    };
    if h == INVALID_HANDLE_VALUE || h.is_null() {
        return Err(io::Error::last_os_error());
    }
    let mut buf: NTFS_VOLUME_DATA_BUFFER = unsafe { std::mem::zeroed() };
    let mut ret: u32 = 0;
    let ok = unsafe {
        DeviceIoControl(
            h,
            FSCTL_GET_NTFS_VOLUME_DATA,
            std::ptr::null(),
            0,
            &mut buf as *mut _ as *mut _,
            std::mem::size_of::<NTFS_VOLUME_DATA_BUFFER>() as u32,
            &mut ret,
            std::ptr::null_mut(),
        )
    };
    unsafe { CloseHandle(h) };
    if ok == 0 {
        return Err(io::Error::last_os_error());
    }
    Ok(NtfsVolumeInfo {
        volume_serial: buf.VolumeSerialNumber as u64,
        bytes_per_sector: buf.BytesPerSector.max(512),
        bytes_per_cluster: buf.BytesPerCluster.max(512),
        bytes_per_record: buf.BytesPerFileRecordSegment.max(1024),
        mft_valid_data_len: buf.MftValidDataLength.max(0) as u64,
    })
}

#[cfg(not(windows))]
pub fn query_ntfs_volume_info(_letter: u8) -> io::Result<NtfsVolumeInfo> {
    Err(io::Error::new(io::ErrorKind::Unsupported, "Windows only"))
}

/// Query exact VCN -> LCN extents of `\\.\X:\$MFT` using `FSCTL_GET_RETRIEVAL_POINTERS`.
#[cfg(windows)]
fn get_mft_extents(letter: u8) -> io::Result<Vec<MftExtent>> {
    use windows_sys::Win32::Foundation::{CloseHandle, ERROR_MORE_DATA, INVALID_HANDLE_VALUE};
    use windows_sys::Win32::Storage::FileSystem::{
        CreateFileW, FILE_READ_ATTRIBUTES, FILE_SHARE_DELETE, FILE_SHARE_READ, FILE_SHARE_WRITE,
        OPEN_EXISTING,
    };
    use windows_sys::Win32::System::IO::DeviceIoControl;
    use windows_sys::Win32::System::Ioctl::{
        FSCTL_GET_RETRIEVAL_POINTERS, STARTING_VCN_INPUT_BUFFER,
    };

    let path: Vec<u16> = format!(r"\\.\{}:\$MFT", letter as char)
        .encode_utf16()
        .chain(std::iter::once(0))
        .collect();
    let h = unsafe {
        CreateFileW(
            path.as_ptr(),
            FILE_READ_ATTRIBUTES,
            FILE_SHARE_READ | FILE_SHARE_WRITE | FILE_SHARE_DELETE,
            std::ptr::null(),
            OPEN_EXISTING,
            0,
            std::ptr::null_mut(),
        )
    };
    if h == INVALID_HANDLE_VALUE || h.is_null() {
        return Err(io::Error::last_os_error());
    }

    let mut extents = Vec::new();
    let mut start_vcn: i64 = 0;
    let mut out_buf = vec![0u8; 64 * 1024];

    loop {
        let input = STARTING_VCN_INPUT_BUFFER {
            StartingVcn: start_vcn,
        };
        let mut ret: u32 = 0;
        let ok = unsafe {
            DeviceIoControl(
                h,
                FSCTL_GET_RETRIEVAL_POINTERS,
                &input as *const _ as *const _,
                std::mem::size_of::<STARTING_VCN_INPUT_BUFFER>() as u32,
                out_buf.as_mut_ptr() as *mut _,
                out_buf.len() as u32,
                &mut ret,
                std::ptr::null_mut(),
            )
        };
        let last_err = if ok == 0 {
            io::Error::last_os_error().raw_os_error().unwrap_or(0) as u32
        } else {
            0
        };
        if ok == 0 && last_err != ERROR_MORE_DATA {
            unsafe { CloseHandle(h) };
            return Err(io::Error::from_raw_os_error(last_err as i32));
        }

        // RETRIEVAL_POINTERS_BUFFER layout (64-bit):
        // 0..4: ExtentCount (u32), 4..8: padding, 8..16: StartingVcn (i64),
        // 16..: Extents[] { NextVcn: i64, Lcn: i64 }
        if (ret as usize) < 16 {
            break;
        }
        let count = u32::from_le_bytes(out_buf[0..4].try_into().unwrap()) as usize;
        let mut cur_vcn = i64::from_le_bytes(out_buf[8..16].try_into().unwrap());
        for i in 0..count {
            let off = 16 + i * 16;
            if off + 16 > ret as usize {
                break;
            }
            let next_vcn = i64::from_le_bytes(out_buf[off..off + 8].try_into().unwrap());
            let lcn = i64::from_le_bytes(out_buf[off + 8..off + 16].try_into().unwrap());
            let clusters = next_vcn - cur_vcn;
            if clusters > 0 && lcn >= 0 {
                extents.push(MftExtent {
                    vcn: cur_vcn,
                    lcn,
                    cluster_count: clusters,
                });
            }
            cur_vcn = next_vcn;
        }
        start_vcn = cur_vcn;
        if ok != 0 {
            break;
        }
    }

    unsafe { CloseHandle(h) };
    Ok(extents)
}

#[derive(Debug, Clone)]
struct ParsedRecord {
    frn: u64,
    base_record_idx: u64, // 0 if this IS a base record; non-zero if extension record
    is_dir: bool,
    hidden: bool,
    system: bool,
    mtime: u32,
    size: Option<u64>,
    names: Vec<(u64, String, u8)>, // (parent_frn, name, namespace)
}

/// Apply NTFS USA (Update Sequence Array) fixup to every 512-byte sector in `rec`.
pub fn apply_usa_fixup(rec: &mut [u8], sector_size: usize) -> bool {
    if rec.len() < 48 || rec[0..4] != NTFS_FILE_MAGIC {
        return false;
    }
    let usa_off = u16::from_le_bytes([rec[4], rec[5]]) as usize;
    let usa_cnt = u16::from_le_bytes([rec[6], rec[7]]) as usize;
    if usa_cnt < 2 || usa_off + usa_cnt * 2 > rec.len() {
        return false;
    }
    let usn = u16::from_le_bytes([rec[usa_off], rec[usa_off + 1]]);
    let sectors = usa_cnt - 1;
    for s in 0..sectors {
        let end_off = (s + 1) * sector_size;
        if end_off > rec.len() {
            return false;
        }
        let sec_tag = u16::from_le_bytes([rec[end_off - 2], rec[end_off - 1]]);
        if sec_tag != usn {
            return false;
        }
        let fix_off = usa_off + (s + 1) * 2;
        rec[end_off - 2] = rec[fix_off];
        rec[end_off - 1] = rec[fix_off + 1];
    }
    true
}

/// Parse one fixup'd NTFS MFT record buffer (`record_index` = 48-bit MFT slot index).
fn parse_mft_record(rec: &mut [u8], record_index: u64, sector_size: usize) -> Option<ParsedRecord> {
    if !apply_usa_fixup(rec, sector_size) {
        return None;
    }
    let rec_flags = u16::from_le_bytes([rec[22], rec[23]]);
    if (rec_flags & 0x0001) == 0 {
        return None; // record not in use
    }
    let is_dir = (rec_flags & 0x0002) != 0;
    let seq = u16::from_le_bytes([rec[16], rec[17]]) as u64;
    let frn = (seq << 48) | (record_index & 0x0000_FFFF_FFFF_FFFF);
    let base_ref_raw = u64::from_le_bytes(rec[32..40].try_into().ok()?);
    let base_record_idx = base_ref_raw & 0x0000_FFFF_FFFF_FFFF;

    let first_attr = u16::from_le_bytes([rec[20], rec[21]]) as usize;
    let used_size = u32::from_le_bytes(rec[24..28].try_into().ok()?) as usize;
    let limit = used_size.min(rec.len());
    if first_attr >= limit {
        return None;
    }

    let mut mtime: u32 = 0;
    let mut hidden = false;
    let mut system = false;
    let mut size: Option<u64> = None;
    let mut names: Vec<(u64, String, u8)> = Vec::new();

    let mut off = first_attr;
    while off + 8 <= limit {
        let attr_type = u32::from_le_bytes(rec[off..off + 4].try_into().ok()?);
        if attr_type == ATTR_END {
            break;
        }
        let attr_len = u32::from_le_bytes(rec[off + 4..off + 8].try_into().ok()?) as usize;
        if attr_len < 16 || off + attr_len > limit {
            break;
        }
        let non_resident = rec[off + 8];
        let name_len = rec[off + 9];

        match attr_type {
            ATTR_STANDARD_INFO if non_resident == 0 && off + 24 <= limit => {
                let val_len = u32::from_le_bytes(rec[off + 16..off + 20].try_into().ok()?) as usize;
                let val_off = u16::from_le_bytes([rec[off + 20], rec[off + 21]]) as usize;
                let v = off + val_off;
                if val_len >= 36 && v + 36 <= off + attr_len {
                    // +8..+16: LastDataChangeTime (authoritative mtime)
                    let ft_mod = u64::from_le_bytes(rec[v + 8..v + 16].try_into().ok()?);
                    mtime = filetime_to_unix_secs(ft_mod);
                    let dos_attrs = u32::from_le_bytes(rec[v + 32..v + 36].try_into().ok()?);
                    hidden = (dos_attrs & FILE_ATTR_HIDDEN) != 0;
                    system = (dos_attrs & FILE_ATTR_SYSTEM) != 0;
                }
            }
            ATTR_FILE_NAME if non_resident == 0 && off + 24 <= limit => {
                let val_len = u32::from_le_bytes(rec[off + 16..off + 20].try_into().ok()?) as usize;
                let val_off = u16::from_le_bytes([rec[off + 20], rec[off + 21]]) as usize;
                let v = off + val_off;
                if val_len >= 66 && v + 66 <= off + attr_len {
                    let parent_frn = u64::from_le_bytes(rec[v..v + 8].try_into().ok()?);
                    let fn_len = rec[v + 64] as usize;
                    let ns = rec[v + 65];
                    let fn_bytes = fn_len * 2;
                    if v + 66 + fn_bytes <= off + attr_len {
                        let mut u16s = Vec::with_capacity(fn_len);
                        for k in 0..fn_len {
                            let p = v + 66 + k * 2;
                            u16s.push(u16::from_le_bytes([rec[p], rec[p + 1]]));
                        }
                        let name = String::from_utf16_lossy(&u16s);
                        if !name.is_empty() {
                            names.push((parent_frn, name, ns));
                        }
                    }
                }
            }
            ATTR_DATA if name_len == 0 => {
                if non_resident == 0 && off + 24 <= limit {
                    let val_len = u32::from_le_bytes(rec[off + 16..off + 20].try_into().ok()?) as u64;
                    size = Some(val_len);
                } else if non_resident != 0 && off + 56 <= limit {
                    let lowest_vcn = i64::from_le_bytes(rec[off + 16..off + 24].try_into().ok()?);
                    if lowest_vcn == 0 {
                        let real_size = u64::from_le_bytes(rec[off + 48..off + 56].try_into().ok()?);
                        size = Some(real_size);
                    }
                }
            }
            _ => {}
        }

        off += attr_len;
    }

    Some(ParsedRecord {
        frn,
        base_record_idx,
        is_dir,
        hidden,
        system,
        mtime,
        size,
        names,
    })
}

/// Filter out pure DOS 8.3 (`namespace == 2`) entries when a Win32/POSIX name exists for the same parent.
fn select_canonical_names(names: &[(u64, String, u8)]) -> Vec<(u64, String)> {
    let mut by_parent: HashMap<u64, Vec<(&str, u8)>> = HashMap::new();
    for (p, n, ns) in names {
        by_parent.entry(*p).or_default().push((n.as_str(), *ns));
    }
    let mut out = Vec::with_capacity(names.len());
    for (p, list) in by_parent {
        let has_long = list.iter().any(|(_, ns)| *ns != 2);
        for (n, ns) in list {
            if has_long && ns == 2 {
                continue;
            }
            out.push((p, n.to_string()));
        }
    }
    out
}

/// Perform a full multi-handle parallel raw `$MFT` scan for one NTFS volume.
#[cfg(windows)]
pub fn scan_mft_volume(letter: u8, info: &NtfsVolumeInfo) -> io::Result<Vec<RawEntry>> {
    use windows_sys::Win32::Foundation::{CloseHandle, INVALID_HANDLE_VALUE};
    use windows_sys::Win32::Storage::FileSystem::{
        CreateFileW, FILE_FLAG_SEQUENTIAL_SCAN, FILE_READ_DATA, FILE_SHARE_DELETE,
        FILE_SHARE_READ, FILE_SHARE_WRITE, OPEN_EXISTING, ReadFile, SetFilePointerEx,
    };

    let extents = get_mft_extents(letter)?;
    let rec_size = info.bytes_per_record as usize;
    let sec_size = info.bytes_per_sector as usize;
    let cluster_bytes = info.bytes_per_cluster as u64;
    let max_bytes = info.mft_valid_data_len;

    // Slice extents into <= 8 MiB read tasks for parallel 4-8 handle NVMe streaming.
    const CHUNK_BYTES: u64 = 8 * 1024 * 1024;
    #[derive(Clone, Copy)]
    struct ReadTask {
        disk_offset: u64,
        byte_len: usize,
        first_record_idx: u64,
    }
    let mut tasks = Vec::new();
    for ext in extents {
        let ext_start_byte = (ext.vcn as u64) * cluster_bytes;
        if ext_start_byte >= max_bytes {
            break;
        }
        let ext_len = ((ext.cluster_count as u64) * cluster_bytes).min(max_bytes - ext_start_byte);
        let mut rel = 0u64;
        while rel < ext_len {
            let take = CHUNK_BYTES.min(ext_len - rel);
            // Align chunk length down to multiple of rec_size
            let aligned_take = (take / rec_size as u64) * rec_size as u64;
            if aligned_take == 0 {
                break;
            }
            tasks.push(ReadTask {
                disk_offset: (ext.lcn as u64) * cluster_bytes + rel,
                byte_len: aligned_take as usize,
                first_record_idx: (ext_start_byte + rel) / rec_size as u64,
            });
            rel += aligned_take;
        }
    }

    let vol_wide: Vec<u16> = format!(r"\\.\{}:", letter as char)
        .encode_utf16()
        .chain(std::iter::once(0))
        .collect();

    struct ThreadVolHandle(windows_sys::Win32::Foundation::HANDLE);
    impl Drop for ThreadVolHandle {
        fn drop(&mut self) {
            if !self.0.is_null() && self.0 != INVALID_HANDLE_VALUE {
                unsafe { CloseHandle(self.0) };
            }
        }
    }

    // Parallel scan across Rayon worker threads (1 volume handle per worker, propagating I/O failures).
    let parsed_chunks: Vec<Vec<ParsedRecord>> = tasks
        .into_par_iter()
        .map_init(
            || {
                let h = unsafe {
                    CreateFileW(
                        vol_wide.as_ptr(),
                        FILE_READ_DATA,
                        FILE_SHARE_READ | FILE_SHARE_WRITE | FILE_SHARE_DELETE,
                        std::ptr::null(),
                        OPEN_EXISTING,
                        FILE_FLAG_SEQUENTIAL_SCAN,
                        std::ptr::null_mut(),
                    )
                };
                if h == INVALID_HANDLE_VALUE || h.is_null() {
                    Err(io::Error::last_os_error())
                } else {
                    Ok(ThreadVolHandle(h))
                }
            },
            |handle_res, task| -> io::Result<Vec<ParsedRecord>> {
                let h = match handle_res {
                    Ok(th) => th.0,
                    Err(e) => return Err(io::Error::new(e.kind(), e.to_string())),
                };
                let mut new_pos: i64 = 0;
                if unsafe { SetFilePointerEx(h, task.disk_offset as i64, &mut new_pos, 0) } == 0 {
                    return Err(io::Error::last_os_error());
                }
                let mut buf = vec![0u8; task.byte_len];
                let mut read_total = 0usize;
                while read_total < buf.len() {
                    let mut n: u32 = 0;
                    let ok = unsafe {
                        ReadFile(
                            h,
                            buf.as_mut_ptr().add(read_total),
                            (buf.len() - read_total).min(u32::MAX as usize) as u32,
                            &mut n,
                            std::ptr::null_mut(),
                        )
                    };
                    if ok == 0 {
                        return Err(io::Error::last_os_error());
                    }
                    if n == 0 {
                        break;
                    }
                    read_total += n as usize;
                }

                let recs = read_total / rec_size;
                let mut out = Vec::with_capacity(recs / 2);
                for i in 0..recs {
                    let slice = &mut buf[i * rec_size..(i + 1) * rec_size];
                    if let Some(pr) =
                        parse_mft_record(slice, task.first_record_idx + i as u64, sec_size)
                    {
                        out.push(pr);
                    }
                }
                Ok(out)
            },
        )
        .collect::<io::Result<Vec<_>>>()?;

    // Merge base records and extension records (e.g. $ATTRIBUTE_LIST overflow).
    let est = (max_bytes / rec_size as u64) as usize;
    let mut base_map: HashMap<u64, ParsedRecord> = HashMap::with_capacity(est / 2 + 64);
    let mut extensions: Vec<ParsedRecord> = Vec::new();

    for chunk in parsed_chunks {
        for pr in chunk {
            if pr.base_record_idx == 0 {
                let idx = pr.frn & 0x0000_FFFF_FFFF_FFFF;
                base_map.insert(idx, pr);
            } else {
                extensions.push(pr);
            }
        }
    }

    for ext in extensions {
        if let Some(base) = base_map.get_mut(&ext.base_record_idx) {
            if base.size.is_none() && ext.size.is_some() {
                base.size = ext.size;
            }
            if !ext.names.is_empty() {
                base.names.extend(ext.names);
            }
        }
    }

    // Emit RawEntries (skip NTFS internal metadata records 0..15 except root dir 5).
    const ROOT_FRN_INDEX: u64 = 5;
    let mut entries = Vec::with_capacity(base_map.len());
    for (&idx, pr) in &base_map {
        if idx < 16 {
            continue; // skip $MFT, $LogFile, root '.', etc. (root children point to parent_idx=ROOT_PARENT)
        }
        let chosen = select_canonical_names(&pr.names);
        let mut flags = 0u8;
        if pr.is_dir {
            flags |= FLAG_IS_DIR;
        }
        if pr.hidden {
            flags |= FLAG_HIDDEN;
        }
        if pr.system {
            flags |= FLAG_SYSTEM;
        }
        if pr.size.is_some() || pr.is_dir {
            flags |= FLAG_SIZE_KNOWN;
        }
        let sz = if pr.is_dir { 0 } else { pr.size.unwrap_or(0) };

        for (pfrn, name) in chosen {
            let parent_idx_48 = pfrn & 0x0000_FFFF_FFFF_FFFF;
            // Skip NTFS internal metadata children (e.g. $Extend FRN 11) and orphaned records
            // whose parent MFT record does not exist in base_map.
            if parent_idx_48 != ROOT_FRN_INDEX
                && (parent_idx_48 < 16 || !base_map.contains_key(&parent_idx_48))
            {
                continue;
            }
            let parent_frn = if parent_idx_48 == ROOT_FRN_INDEX {
                0
            } else {
                pfrn
            };
            entries.push(RawEntry {
                frn: pr.frn,
                parent_frn,
                name,
                size: sz,
                mtime: pr.mtime,
                flags,
            });
        }
    }

    let _ = FILE_ATTR_DIRECTORY;
    Ok(entries)
}

#[cfg(not(windows))]
pub fn scan_mft_volume(_letter: u8, _info: &NtfsVolumeInfo) -> io::Result<Vec<RawEntry>> {
    Err(io::Error::new(io::ErrorKind::Unsupported, "Windows only"))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parse_synthetic_mft_record_with_usa_and_dos_filter() {
        let mut rec = vec![0u8; 1024];
        rec[0..4].copy_from_slice(&NTFS_FILE_MAGIC);
        // USA at offset 48, count 3 (1 USN + 2 sectors)
        rec[4..6].copy_from_slice(&48u16.to_le_bytes());
        rec[6..8].copy_from_slice(&3u16.to_le_bytes());
        // Seq = 7, first_attr = 56, flags = 1 (in use, file)
        rec[16..18].copy_from_slice(&7u16.to_le_bytes());
        rec[20..22].copy_from_slice(&56u16.to_le_bytes());
        rec[22..24].copy_from_slice(&1u16.to_le_bytes());
        rec[24..28].copy_from_slice(&1024u32.to_le_bytes());

        // Write USA tag 0x1234 at sector ends and real bytes in USA array
        rec[48..50].copy_from_slice(&0x1234u16.to_le_bytes());
        rec[50..52].copy_from_slice(&0x0000u16.to_le_bytes());
        rec[52..54].copy_from_slice(&0x0000u16.to_le_bytes());
        rec[510..512].copy_from_slice(&0x1234u16.to_le_bytes());
        rec[1022..1024].copy_from_slice(&0x1234u16.to_le_bytes());

        let mut off = 56usize;
        // 1. $STANDARD_INFORMATION (0x10), resident, 48B payload -> total 72B
        rec[off..off + 4].copy_from_slice(&ATTR_STANDARD_INFO.to_le_bytes());
        rec[off + 4..off + 8].copy_from_slice(&72u32.to_le_bytes());
        rec[off + 16..off + 20].copy_from_slice(&48u32.to_le_bytes());
        rec[off + 20..off + 22].copy_from_slice(&24u16.to_le_bytes());
        let ft = FILETIME_UNIX_DIFF + 1_750_000_000u64 * 10_000_000;
        rec[off + 24 + 8..off + 24 + 16].copy_from_slice(&ft.to_le_bytes());
        off += 72;

        // 2. $FILE_NAME DOS 8.3 (ns=2)
        let write_fn = |buf: &mut [u8], o: usize, parent: u64, name: &str, ns: u8| -> usize {
            let u16s: Vec<u16> = name.encode_utf16().collect();
            let vlen = 66 + u16s.len() * 2;
            let alen = ((24 + vlen) + 7) & !7;
            buf[o..o + 4].copy_from_slice(&ATTR_FILE_NAME.to_le_bytes());
            buf[o + 4..o + 8].copy_from_slice(&(alen as u32).to_le_bytes());
            buf[o + 16..o + 20].copy_from_slice(&(vlen as u32).to_le_bytes());
            buf[o + 20..o + 22].copy_from_slice(&24u16.to_le_bytes());
            let v = o + 24;
            buf[v..v + 8].copy_from_slice(&parent.to_le_bytes());
            buf[v + 64] = u16s.len() as u8;
            buf[v + 65] = ns;
            for (k, c) in u16s.iter().enumerate() {
                buf[v + 66 + k * 2..v + 66 + k * 2 + 2].copy_from_slice(&c.to_le_bytes());
            }
            alen
        };
        off += write_fn(&mut rec, off, 100, "SNIPGL~1.EXE", 2);
        off += write_fn(&mut rec, off, 100, "SnipGlyph.exe", 1);

        // 3. $DATA (0x80) non-resident, unnamed, lowest_vcn=0, real_size=44_000_000
        rec[off..off + 4].copy_from_slice(&ATTR_DATA.to_le_bytes());
        rec[off + 4..off + 8].copy_from_slice(&64u32.to_le_bytes());
        rec[off + 8] = 1; // non-resident
        rec[off + 48..off + 56].copy_from_slice(&44_000_000u64.to_le_bytes());
        off += 64;
        rec[off..off + 4].copy_from_slice(&ATTR_END.to_le_bytes());

        let pr = parse_mft_record(&mut rec, 42, 512).expect("record parsed");
        assert_eq!(pr.frn, (7u64 << 48) | 42);
        assert_eq!(pr.mtime, 1_750_000_000);
        assert_eq!(pr.size, Some(44_000_000));
        let chosen = select_canonical_names(&pr.names);
        assert_eq!(chosen, vec![(100, "SnipGlyph.exe".to_string())]);
    }
}
