//! NTFS / ReFS USN Journal V2/V3 monitor:
//! - Grow-only 128 MiB `FSCTL_CREATE_USN_JOURNAL` (never shrinks, preserves JournalID)
//! - `FSCTL_QUERY_USN_JOURNAL` & `FSCTL_READ_USN_JOURNAL` with V2/V3 record parsing
//! - `OpenFileById` + `GetFileInformationByHandleEx` size/mtime refresh.

use crate::mft::filetime_to_unix_secs;
use crate::snapshot::{ExtMeta, FLAG_HIDDEN, FLAG_IS_DIR, FLAG_SIZE_KNOWN, FLAG_SYSTEM};
use std::io;

pub const MIN_USN_MAX_SIZE: u64 = 128 * 1024 * 1024; // 128 MiB
pub const USN_ALLOC_DELTA: u64 = 8 * 1024 * 1024; // 8 MiB

const FILE_ATTR_HIDDEN: u32 = 0x0002;
const FILE_ATTR_SYSTEM: u32 = 0x0004;
const FILE_ATTR_DIRECTORY: u32 = 0x0010;

#[derive(Debug, Clone, Copy)]
pub struct UsnJournalInfo {
    pub journal_id: u64,
    pub first_usn: i64,
    pub next_usn: i64,
    #[allow(dead_code)]
    pub max_size: u64,
}

#[derive(Debug)]
pub enum UsnError {
    NeedRescan,
    #[allow(dead_code)]
    Io(io::Error),
}

#[derive(Debug, Clone)]
pub enum UsnAction {
    Upsert {
        parent_frn: u64,
        name: String,
        flags: u8,
        /// Win32 attributes from the journal record.
        attrs: u32,
        /// The record created the file (its timestamp is the creation time).
        created: bool,
    },
    Delete,
    MetaDirty,
}

#[derive(Debug, Clone)]
pub struct UsnEvent {
    pub frn: u64,
    pub mtime: u32,
    pub action: UsnAction,
    /// The record closes the file's change session (its reasons are final).
    pub closed: bool,
}

#[cfg(windows)]
pub type VolHandle = windows_sys::Win32::Foundation::HANDLE;
#[cfg(not(windows))]
pub type VolHandle = usize;

/// RAII wrapper around a Win32 volume handle so handles can never be double-closed or leaked.
pub struct OwnedVolHandle {
    raw: VolHandle,
}

impl OwnedVolHandle {
    #[inline]
    pub fn raw(&self) -> VolHandle {
        self.raw
    }
}

impl Drop for OwnedVolHandle {
    fn drop(&mut self) {
        #[cfg(windows)]
        {
            use windows_sys::Win32::Foundation::{CloseHandle, INVALID_HANDLE_VALUE};
            if !self.raw.is_null() && self.raw != INVALID_HANDLE_VALUE {
                unsafe { CloseHandle(self.raw) };
            }
        }
    }
}

#[cfg(windows)]
pub fn open_volume_read_handle(letter: u8) -> io::Result<OwnedVolHandle> {
    use windows_sys::Win32::Foundation::INVALID_HANDLE_VALUE;
    use windows_sys::Win32::Storage::FileSystem::{
        CreateFileW, FILE_READ_DATA, FILE_SHARE_DELETE, FILE_SHARE_READ, FILE_SHARE_WRITE,
        OPEN_EXISTING,
    };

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
    Ok(OwnedVolHandle { raw: h })
}

#[cfg(not(windows))]
pub fn open_volume_read_handle(_letter: u8) -> io::Result<OwnedVolHandle> {
    Err(io::Error::new(io::ErrorKind::Unsupported, "Windows only"))
}

/// Query USN Journal and safely grow `MaximumSize` to at least 128 MiB in-place
/// (preserving existing records and `UsnJournalID`).
#[cfg(windows)]
pub fn ensure_and_query_journal(letter: u8) -> io::Result<UsnJournalInfo> {
    use windows_sys::Win32::Foundation::{CloseHandle, ERROR_JOURNAL_NOT_ACTIVE, INVALID_HANDLE_VALUE};
    use windows_sys::Win32::Storage::FileSystem::{
        CreateFileW, FILE_READ_DATA, FILE_SHARE_DELETE, FILE_SHARE_READ, FILE_SHARE_WRITE,
        FILE_WRITE_DATA, OPEN_EXISTING,
    };
    use windows_sys::Win32::System::IO::DeviceIoControl;
    use windows_sys::Win32::System::Ioctl::{
        CREATE_USN_JOURNAL_DATA, FSCTL_CREATE_USN_JOURNAL, FSCTL_QUERY_USN_JOURNAL,
        USN_JOURNAL_DATA_V0,
    };

    let path: Vec<u16> = format!(r"\\.\{}:", letter as char)
        .encode_utf16()
        .chain(std::iter::once(0))
        .collect();
    // Open with READ|WRITE so FSCTL_CREATE_USN_JOURNAL can grow size if needed; fall back to READ.
    let mut h = unsafe {
        CreateFileW(
            path.as_ptr(),
            FILE_READ_DATA | FILE_WRITE_DATA,
            FILE_SHARE_READ | FILE_SHARE_WRITE | FILE_SHARE_DELETE,
            std::ptr::null(),
            OPEN_EXISTING,
            0,
            std::ptr::null_mut(),
        )
    };
    let can_write = h != INVALID_HANDLE_VALUE && !h.is_null();
    if !can_write {
        h = unsafe {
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
    }

    let query_once = |handle| -> io::Result<USN_JOURNAL_DATA_V0> {
        let mut jd: USN_JOURNAL_DATA_V0 = unsafe { std::mem::zeroed() };
        let mut ret = 0u32;
        let ok = unsafe {
            DeviceIoControl(
                handle,
                FSCTL_QUERY_USN_JOURNAL,
                std::ptr::null(),
                0,
                &mut jd as *mut _ as *mut _,
                std::mem::size_of::<USN_JOURNAL_DATA_V0>() as u32,
                &mut ret,
                std::ptr::null_mut(),
            )
        };
        if ok == 0 {
            Err(io::Error::last_os_error())
        } else {
            Ok(jd)
        }
    };

    let mut jd = match query_once(h) {
        Ok(j) => j,
        Err(e) if can_write && e.raw_os_error() == Some(ERROR_JOURNAL_NOT_ACTIVE as i32) => {
            let create = CREATE_USN_JOURNAL_DATA {
                MaximumSize: MIN_USN_MAX_SIZE,
                AllocationDelta: USN_ALLOC_DELTA,
            };
            let mut ret = 0u32;
            unsafe {
                let _ = DeviceIoControl(
                    h,
                    FSCTL_CREATE_USN_JOURNAL,
                    &create as *const _ as *const _,
                    std::mem::size_of::<CREATE_USN_JOURNAL_DATA>() as u32,
                    std::ptr::null_mut(),
                    0,
                    &mut ret,
                    std::ptr::null_mut(),
                );
            }
            match query_once(h) {
                Ok(v) => v,
                Err(e) => {
                    unsafe { CloseHandle(h) };
                    return Err(e);
                }
            }
        }
        Err(e) => {
            unsafe { CloseHandle(h) };
            return Err(e);
        }
    };

    // Grow-only in-place resize if below 128 MiB.
    if can_write && jd.MaximumSize < MIN_USN_MAX_SIZE {
        let grow = CREATE_USN_JOURNAL_DATA {
            MaximumSize: MIN_USN_MAX_SIZE,
            AllocationDelta: USN_ALLOC_DELTA,
        };
        let mut ret = 0u32;
        let ok = unsafe {
            DeviceIoControl(
                h,
                FSCTL_CREATE_USN_JOURNAL,
                &grow as *const _ as *const _,
                std::mem::size_of::<CREATE_USN_JOURNAL_DATA>() as u32,
                std::ptr::null_mut(),
                0,
                &mut ret,
                std::ptr::null_mut(),
            )
        };
        if ok != 0 {
            if let Ok(jd2) = query_once(h) {
                jd = jd2;
            }
        }
    }

    unsafe { CloseHandle(h) };
    Ok(UsnJournalInfo {
        journal_id: jd.UsnJournalID,
        first_usn: jd.FirstUsn,
        next_usn: jd.NextUsn,
        max_size: jd.MaximumSize,
    })
}

#[cfg(not(windows))]
pub fn ensure_and_query_journal(_letter: u8) -> io::Result<UsnJournalInfo> {
    Err(io::Error::new(io::ErrorKind::Unsupported, "Windows only"))
}

/// Read one batch of USN_RECORD_V2/V3 records starting at `start_usn`.
#[cfg(windows)]
pub fn read_usn_batch(
    h: VolHandle,
    journal_id: u64,
    start_usn: i64,
    bytes_to_wait: u64,
) -> Result<(i64, Vec<UsnEvent>), UsnError> {
    use windows_sys::Win32::Foundation::{
        ERROR_JOURNAL_DELETE_IN_PROGRESS, ERROR_JOURNAL_ENTRY_DELETED, ERROR_JOURNAL_NOT_ACTIVE,
    };
    use windows_sys::Win32::System::IO::DeviceIoControl;
    use windows_sys::Win32::System::Ioctl::{
        FSCTL_READ_USN_JOURNAL, READ_USN_JOURNAL_DATA_V0, USN_REASON_BASIC_INFO_CHANGE,
        USN_REASON_CLOSE, USN_REASON_DATA_EXTEND, USN_REASON_DATA_OVERWRITE,
        USN_REASON_DATA_TRUNCATION, USN_REASON_FILE_CREATE, USN_REASON_FILE_DELETE,
        USN_REASON_HARD_LINK_CHANGE, USN_REASON_RENAME_NEW_NAME,
        USN_REASON_SECURITY_CHANGE,
    };

    let reason_mask = USN_REASON_FILE_CREATE
        | USN_REASON_FILE_DELETE
        | USN_REASON_RENAME_NEW_NAME
        | USN_REASON_DATA_OVERWRITE
        | USN_REASON_DATA_EXTEND
        | USN_REASON_DATA_TRUNCATION
        | USN_REASON_BASIC_INFO_CHANGE
        | USN_REASON_SECURITY_CHANGE
        | USN_REASON_HARD_LINK_CHANGE
        | USN_REASON_CLOSE;

    let input = READ_USN_JOURNAL_DATA_V0 {
        StartUsn: start_usn,
        ReasonMask: reason_mask,
        // Every record, not just close records: a new or renamed file shows up while it is
        // still open (downloads, editors). Writes before the close are skipped below, so
        // metadata refreshes still happen once per close.
        ReturnOnlyOnClose: 0,
        // Seconds between internal re-checks; the read itself stays pending until a record
        // arrives or the I/O is cancelled (see TailerCtl in engine.rs).
        Timeout: if bytes_to_wait > 0 { 1 } else { 0 },
        BytesToWaitFor: bytes_to_wait,
        UsnJournalID: journal_id,
    };

    let mut buf = vec![0u8; 64 * 1024];
    let mut ret: u32 = 0;
    let ok = unsafe {
        DeviceIoControl(
            h,
            FSCTL_READ_USN_JOURNAL,
            &input as *const _ as *const _,
            std::mem::size_of::<READ_USN_JOURNAL_DATA_V0>() as u32,
            buf.as_mut_ptr() as *mut _,
            buf.len() as u32,
            &mut ret,
            std::ptr::null_mut(),
        )
    };
    if ok == 0 {
        let err = io::Error::last_os_error();
        let code = err.raw_os_error().unwrap_or(0) as u32;
        if code == ERROR_JOURNAL_ENTRY_DELETED
            || code == ERROR_JOURNAL_NOT_ACTIVE
            || code == ERROR_JOURNAL_DELETE_IN_PROGRESS
        {
            return Err(UsnError::NeedRescan);
        }
        return Err(UsnError::Io(err));
    }

    Ok(parse_usn_buffer(&buf[..(ret as usize).min(buf.len())], start_usn))
}

/// Events of a `FSCTL_READ_USN_JOURNAL` output buffer (next USN, then V2/V3 records).
#[cfg(windows)]
fn parse_usn_buffer(buf: &[u8], start_usn: i64) -> (i64, Vec<UsnEvent>) {
    use windows_sys::Win32::System::Ioctl::{
        USN_REASON_BASIC_INFO_CHANGE, USN_REASON_CLOSE, USN_REASON_DATA_EXTEND, USN_REASON_DATA_OVERWRITE,
        USN_REASON_DATA_TRUNCATION, USN_REASON_FILE_CREATE, USN_REASON_FILE_DELETE, USN_REASON_RENAME_NEW_NAME,
        USN_REASON_RENAME_OLD_NAME, USN_REASON_SECURITY_CHANGE,
    };

    if buf.len() < 8 {
        return (start_usn, Vec::new());
    }
    let next_usn = i64::from_le_bytes(buf[0..8].try_into().unwrap());
    let mut events = Vec::new();
    let mut pos = 8usize;
    let total = buf.len();

    while pos + 8 <= total {
        let rlen = u32::from_le_bytes(buf[pos..pos + 4].try_into().unwrap()) as usize;
        if rlen < 60 || pos + rlen > total {
            break;
        }
        let major = u16::from_le_bytes([buf[pos + 4], buf[pos + 5]]);
        let (frn, parent_frn, ts, reason, attrs, name_len, name_off) = if major == 2 {
            let frn = u64::from_le_bytes(buf[pos + 8..pos + 16].try_into().unwrap());
            let pfrn = u64::from_le_bytes(buf[pos + 16..pos + 24].try_into().unwrap());
            let ts = u64::from_le_bytes(buf[pos + 32..pos + 40].try_into().unwrap());
            let reason = u32::from_le_bytes(buf[pos + 40..pos + 44].try_into().unwrap());
            let attrs = u32::from_le_bytes(buf[pos + 52..pos + 56].try_into().unwrap());
            let nlen = u16::from_le_bytes([buf[pos + 56], buf[pos + 57]]) as usize;
            let noff = u16::from_le_bytes([buf[pos + 58], buf[pos + 59]]) as usize;
            (frn, pfrn, ts, reason, attrs, nlen, noff)
        } else if major == 3 && rlen >= 76 {
            let frn = u64::from_le_bytes(buf[pos + 8..pos + 16].try_into().unwrap());
            let pfrn = u64::from_le_bytes(buf[pos + 24..pos + 32].try_into().unwrap());
            let ts = u64::from_le_bytes(buf[pos + 48..pos + 56].try_into().unwrap());
            let reason = u32::from_le_bytes(buf[pos + 56..pos + 60].try_into().unwrap());
            let attrs = u32::from_le_bytes(buf[pos + 68..pos + 72].try_into().unwrap());
            let nlen = u16::from_le_bytes([buf[pos + 72], buf[pos + 73]]) as usize;
            let noff = u16::from_le_bytes([buf[pos + 74], buf[pos + 75]]) as usize;
            (frn, pfrn, ts, reason, attrs, nlen, noff)
        } else {
            pos += rlen;
            continue;
        };

        let mtime = filetime_to_unix_secs(ts);
        let closed = (reason & USN_REASON_CLOSE) != 0;
        if (reason & USN_REASON_FILE_DELETE) != 0 {
            events.push(UsnEvent {
                frn,
                mtime,
                action: UsnAction::Delete,
                closed,
            });
        } else if (reason & USN_REASON_RENAME_OLD_NAME) != 0 && (reason & USN_REASON_RENAME_NEW_NAME) == 0 {
            // The record of a rename in progress carries the old name.
        } else if (reason & (USN_REASON_FILE_CREATE | USN_REASON_RENAME_NEW_NAME)) != 0 {
            if name_off + name_len <= rlen && name_len >= 2 {
                let u16_cnt = name_len / 2;
                let mut u16s = Vec::with_capacity(u16_cnt);
                for k in 0..u16_cnt {
                    let p = pos + name_off + k * 2;
                    u16s.push(u16::from_le_bytes([buf[p], buf[p + 1]]));
                }
                let name = String::from_utf16_lossy(&u16s);
                let mut flags = 0u8;
                if (attrs & FILE_ATTR_DIRECTORY) != 0 {
                    flags |= FLAG_IS_DIR | FLAG_SIZE_KNOWN;
                }
                if (attrs & FILE_ATTR_HIDDEN) != 0 {
                    flags |= FLAG_HIDDEN;
                }
                if (attrs & FILE_ATTR_SYSTEM) != 0 {
                    flags |= FLAG_SYSTEM;
                }
                let parent_idx_48 = parent_frn & 0x0000_FFFF_FFFF_FFFF;
                let pfrn_clean = if parent_idx_48 == 5 { 0 } else { parent_frn };
                events.push(UsnEvent {
                    frn,
                    mtime,
                    action: UsnAction::Upsert {
                        parent_frn: pfrn_clean,
                        name,
                        flags,
                        attrs,
                        created: (reason & USN_REASON_FILE_CREATE) != 0,
                    },
                    closed,
                });
            }
        } else if closed
            && (reason
                & (USN_REASON_DATA_OVERWRITE
                    | USN_REASON_DATA_EXTEND
                    | USN_REASON_DATA_TRUNCATION
                    | USN_REASON_BASIC_INFO_CHANGE
                    | USN_REASON_SECURITY_CHANGE))
                != 0
        {
            // Writes are picked up once, when the file is closed.
            events.push(UsnEvent {
                frn,
                mtime,
                action: UsnAction::MetaDirty,
                closed,
            });
        }

        pos += rlen;
    }

    (next_usn, events)
}

#[cfg(not(windows))]
pub fn read_usn_batch(
    _h: VolHandle,
    _journal_id: u64,
    start_usn: i64,
    _bytes_to_wait: u64,
) -> Result<(i64, Vec<UsnEvent>), UsnError> {
    Ok((start_usn, Vec::new()))
}

/// Out-of-lock metadata refresh via `OpenFileById` + `GetFileInformationByHandleEx`
/// (directories also get their NTFS security id from the MFT record).
#[cfg(windows)]
pub fn query_file_meta_by_id(vol_handle: VolHandle, frn: u64) -> Option<(u64, u32, u8, ExtMeta)> {
    use windows_sys::Win32::Foundation::{CloseHandle, INVALID_HANDLE_VALUE};
    use windows_sys::Win32::Storage::FileSystem::{
        FILE_BASIC_INFO, FILE_FLAG_BACKUP_SEMANTICS, FILE_ID_DESCRIPTOR, FILE_ID_DESCRIPTOR_0,
        FILE_READ_ATTRIBUTES, FILE_SHARE_DELETE, FILE_SHARE_READ, FILE_SHARE_WRITE,
        FILE_STANDARD_INFO, FileBasicInfo, FileIdType, FileStandardInfo,
        GetFileInformationByHandleEx, OpenFileById,
    };

    let desc = FILE_ID_DESCRIPTOR {
        dwSize: std::mem::size_of::<FILE_ID_DESCRIPTOR>() as u32,
        Type: FileIdType,
        Anonymous: FILE_ID_DESCRIPTOR_0 { FileId: frn as i64 },
    };
    let fh = unsafe {
        OpenFileById(
            vol_handle,
            &desc,
            FILE_READ_ATTRIBUTES,
            FILE_SHARE_READ | FILE_SHARE_WRITE | FILE_SHARE_DELETE,
            std::ptr::null(),
            FILE_FLAG_BACKUP_SEMANTICS,
        )
    };
    if fh == INVALID_HANDLE_VALUE || fh.is_null() {
        return None;
    }

    let mut basic: FILE_BASIC_INFO = unsafe { std::mem::zeroed() };
    let mut stdi: FILE_STANDARD_INFO = unsafe { std::mem::zeroed() };
    let ok_b = unsafe {
        GetFileInformationByHandleEx(
            fh,
            FileBasicInfo,
            &mut basic as *mut _ as *mut _,
            std::mem::size_of::<FILE_BASIC_INFO>() as u32,
        )
    };
    let ok_s = unsafe {
        GetFileInformationByHandleEx(
            fh,
            FileStandardInfo,
            &mut stdi as *mut _ as *mut _,
            std::mem::size_of::<FILE_STANDARD_INFO>() as u32,
        )
    };
    unsafe { CloseHandle(fh) };
    if ok_b == 0 || ok_s == 0 {
        return None;
    }

    let mut flags = FLAG_SIZE_KNOWN;
    if stdi.Directory != 0 || (basic.FileAttributes & FILE_ATTR_DIRECTORY) != 0 {
        flags |= FLAG_IS_DIR;
    }
    if (basic.FileAttributes & FILE_ATTR_HIDDEN) != 0 {
        flags |= FLAG_HIDDEN;
    }
    if (basic.FileAttributes & FILE_ATTR_SYSTEM) != 0 {
        flags |= FLAG_SYSTEM;
    }
    let size = if (flags & FLAG_IS_DIR) != 0 {
        0
    } else {
        stdi.EndOfFile.max(0) as u64
    };
    let mtime = filetime_to_unix_secs(basic.LastWriteTime as u64);
    let ext = ExtMeta {
        ctime: filetime_to_unix_secs(basic.CreationTime as u64),
        atime: filetime_to_unix_secs(basic.LastAccessTime as u64),
        attrs: basic.FileAttributes,
        sec_id: if (flags & FLAG_IS_DIR) != 0 { query_security_id(vol_handle, frn).unwrap_or(0) } else { 0 },
    };
    Some((size, mtime, flags, ext))
}

#[cfg(not(windows))]
pub fn query_file_meta_by_id(_vol_handle: VolHandle, _frn: u64) -> Option<(u64, u32, u8, ExtMeta)> {
    None
}

/// NTFS security id of one file from its MFT record (`FSCTL_GET_NTFS_FILE_RECORD`).
#[cfg(windows)]
pub fn query_security_id(vol_handle: VolHandle, frn: u64) -> Option<u32> {
    use windows_sys::Win32::System::IO::DeviceIoControl;
    use windows_sys::Win32::System::Ioctl::FSCTL_GET_NTFS_FILE_RECORD;

    const INDEX_MASK: u64 = 0x0000_FFFF_FFFF_FFFF;
    let input = (frn & INDEX_MASK) as i64;
    let mut out = vec![0u8; 12 + 8192];
    let mut ret: u32 = 0;
    let ok = unsafe {
        DeviceIoControl(
            vol_handle,
            FSCTL_GET_NTFS_FILE_RECORD,
            &input as *const i64 as *const _,
            8,
            out.as_mut_ptr() as *mut _,
            out.len() as u32,
            &mut ret,
            std::ptr::null_mut(),
        )
    };
    if ok == 0 || (ret as usize) < 12 {
        return None;
    }
    // The FSCTL returns the nearest lower in-use record when the requested one is free.
    let got = u64::from_le_bytes(out[0..8].try_into().ok()?);
    if (got & INDEX_MASK) != (frn & INDEX_MASK) {
        return None;
    }
    let len = (u32::from_le_bytes(out[8..12].try_into().ok()?) as usize).min(ret as usize - 12);
    crate::mft::std_info_from_record(&out[12..12 + len]).map(|si| si.sec_id)
}

#[cfg(not(windows))]
pub fn query_security_id(_vol_handle: VolHandle, _frn: u64) -> Option<u32> {
    None
}

#[cfg(all(test, windows))]
mod tests {
    use super::*;
    use windows_sys::Win32::System::Ioctl::{
        USN_REASON_CLOSE, USN_REASON_DATA_EXTEND, USN_REASON_FILE_CREATE, USN_REASON_FILE_DELETE,
        USN_REASON_RENAME_NEW_NAME, USN_REASON_RENAME_OLD_NAME,
    };

    /// A USN_RECORD_V2.
    fn rec(frn: u64, parent: u64, reason: u32, name: &str) -> Vec<u8> {
        let n: Vec<u16> = name.encode_utf16().collect();
        let len = (60 + n.len() * 2 + 7) & !7;
        let mut r = vec![0u8; len];
        r[0..4].copy_from_slice(&(len as u32).to_le_bytes());
        r[4..6].copy_from_slice(&2u16.to_le_bytes());
        r[8..16].copy_from_slice(&frn.to_le_bytes());
        r[16..24].copy_from_slice(&parent.to_le_bytes());
        r[32..40].copy_from_slice(&133_800_000_000_000_000i64.to_le_bytes());
        r[40..44].copy_from_slice(&reason.to_le_bytes());
        r[52..56].copy_from_slice(&0x20u32.to_le_bytes());
        r[56..58].copy_from_slice(&((n.len() * 2) as u16).to_le_bytes());
        r[58..60].copy_from_slice(&60u16.to_le_bytes());
        for (i, c) in n.iter().enumerate() {
            r[60 + i * 2..62 + i * 2].copy_from_slice(&c.to_le_bytes());
        }
        r
    }

    #[test]
    fn records_of_open_files_and_renames() {
        let root = 0x0005_0000_0000_0005u64;
        let (create, extend, close) = (USN_REASON_FILE_CREATE, USN_REASON_DATA_EXTEND, USN_REASON_CLOSE);
        let (old, new) = (USN_REASON_RENAME_OLD_NAME, USN_REASON_RENAME_NEW_NAME);
        let mut buf = 777i64.to_le_bytes().to_vec();
        for r in [
            rec(100, root, create, "a.part"),
            rec(100, root, create | extend, "a.part"),
            rec(100, root, create | extend | close, "a.part"),
            rec(200, 42, extend, "log.txt"),
            rec(200, 42, extend | close, "log.txt"),
            rec(300, 42, old, "old.txt"),
            rec(300, 42, old | new, "new.txt"),
            rec(400, 42, USN_REASON_FILE_DELETE | close, "gone.txt"),
        ] {
            buf.extend_from_slice(&r);
        }
        let (next, events) = parse_usn_buffer(&buf, 1);
        assert_eq!(next, 777);
        let got: Vec<(u64, String, bool)> = events
            .iter()
            .map(|e| {
                let what = match &e.action {
                    UsnAction::Upsert { name, parent_frn, .. } => format!("upsert {name} in {parent_frn}"),
                    UsnAction::Delete => "delete".into(),
                    UsnAction::MetaDirty => "meta".into(),
                };
                (e.frn, what, e.closed)
            })
            .collect();
        let want: Vec<(u64, String, bool)> = vec![
            (100, "upsert a.part in 0".into(), false),
            (100, "upsert a.part in 0".into(), false),
            (100, "upsert a.part in 0".into(), true),
            (200, "meta".into(), true),
            (300, "upsert new.txt in 42".into(), false),
            (400, "delete".into(), true),
        ];
        assert_eq!(got, want);
    }
}
