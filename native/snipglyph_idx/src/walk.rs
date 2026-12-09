//! Index source for volumes without an NTFS master file table (FAT, exFAT, ReFS) and for
//! removable drives: a parallel directory walk that assigns synthetic file ids. Such volumes
//! have no change journal, so the engine re-walks them when they change.

use crate::snapshot::{ExtMeta, RawEntry};
use std::io;
use std::sync::atomic::AtomicBool;

/// Volume indexed by walking its folders.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct WalkInfo {
    pub serial: u64,
    /// The file system stores ACLs (ReFS); folders then carry synthetic security ids.
    pub acls: bool,
    /// Removable media: polled instead of watched, so no handle blocks safe removal.
    pub removable: bool,
}

/// Entries of a walked volume plus the folder security descriptors their ids refer to.
pub struct WalkResult {
    pub entries: Vec<RawEntry>,
    pub sds: Vec<(u32, Vec<u8>)>,
}

/// First synthetic security id; ids are dense so visibility bitmaps stay small.
const FIRST_SEC_ID: u32 = 0x100;

pub use win::{ChangeWatcher, enumerate_walk_volumes, walk_volume};

#[cfg(windows)]
mod win {
    use super::*;
    use crate::mft::filetime_to_unix_secs;
    use crate::snapshot::{FLAG_HIDDEN, FLAG_IS_DIR, FLAG_SIZE_KNOWN, FLAG_SYSTEM};
    use std::collections::HashMap;
    use std::sync::Mutex;
    use std::sync::atomic::{AtomicU64, Ordering};
    use windows_sys::Win32::Foundation::{HANDLE, INVALID_HANDLE_VALUE, WAIT_OBJECT_0};
    use windows_sys::Win32::Storage::FileSystem::{
        FILE_ATTRIBUTE_DIRECTORY, FILE_ATTRIBUTE_REPARSE_POINT, FILE_NOTIFY_CHANGE_ATTRIBUTES,
        FILE_NOTIFY_CHANGE_DIR_NAME, FILE_NOTIFY_CHANGE_FILE_NAME, FILE_NOTIFY_CHANGE_LAST_WRITE,
        FILE_NOTIFY_CHANGE_SIZE, FIND_FIRST_EX_LARGE_FETCH, FindClose, FindCloseChangeNotification,
        FindExInfoBasic, FindExSearchNameMatch, FindFirstChangeNotificationW, FindFirstFileExW, FindNextChangeNotification,
        FindNextFileW, GetDriveTypeW, GetLogicalDrives, GetVolumeInformationW, WIN32_FIND_DATAW,
    };
    use windows_sys::Win32::System::Threading::WaitForSingleObject;

    const DRIVE_REMOVABLE: u32 = 2;
    const DRIVE_FIXED: u32 = 3;
    const DRIVE_RAMDISK: u32 = 6;
    const FILE_PERSISTENT_ACLS: u32 = 0x8;

    fn wide(s: &str) -> Vec<u16> {
        s.encode_utf16().chain([0]).collect()
    }

    /// Drives to index by walking: removable drives of any file system and fixed drives that
    /// are not NTFS. Drives without media are skipped.
    pub fn enumerate_walk_volumes() -> Vec<(u8, WalkInfo)> {
        let mask = unsafe { GetLogicalDrives() };
        let mut out = Vec::new();
        for i in 0..26u8 {
            if mask & (1 << i) == 0 {
                continue;
            }
            let letter = b'A' + i;
            let root = wide(&format!("{}:\\", letter as char));
            let kind = unsafe { GetDriveTypeW(root.as_ptr()) };
            if !matches!(kind, DRIVE_REMOVABLE | DRIVE_FIXED | DRIVE_RAMDISK) {
                continue;
            }
            let mut serial = 0u32;
            let mut fs_flags = 0u32;
            let mut fs_name = [0u16; 32];
            let ok = unsafe {
                GetVolumeInformationW(
                    root.as_ptr(),
                    std::ptr::null_mut(),
                    0,
                    &mut serial,
                    std::ptr::null_mut(),
                    &mut fs_flags,
                    fs_name.as_mut_ptr(),
                    fs_name.len() as u32,
                )
            };
            if ok == 0 {
                continue;
            }
            let len = fs_name.iter().position(|&c| c == 0).unwrap_or(fs_name.len());
            let ntfs = String::from_utf16_lossy(&fs_name[..len]).eq_ignore_ascii_case("NTFS");
            let removable = kind == DRIVE_REMOVABLE;
            if ntfs && !removable {
                continue; // indexed from the MFT and change journal
            }
            out.push((letter, WalkInfo { serial: serial as u64, acls: fs_flags & FILE_PERSISTENT_ACLS != 0, removable }));
        }
        out
    }

    struct Walker<'a> {
        next_frn: AtomicU64,
        entries: Mutex<Vec<RawEntry>>,
        sds: Mutex<(HashMap<u64, u32>, Vec<(u32, Vec<u8>)>)>,
        acls: bool,
        cancel: &'a AtomicBool,
    }

    impl Walker<'_> {
        fn sec_id(&self, path: &str) -> u32 {
            let Some(sd) = crate::access::sd_of_path(path) else {
                return 0;
            };
            let h = xxhash_rust::xxh3::xxh3_64(&sd);
            let mut g = self.sds.lock().unwrap();
            if let Some(&id) = g.0.get(&h) {
                return id;
            }
            let id = FIRST_SEC_ID + g.1.len() as u32;
            g.0.insert(h, id);
            g.1.push((id, sd));
            id
        }

        /// Lists `dir` (a path ending in `\`) and walks its subfolders in parallel.
        fn walk<'s>(&'s self, scope: &rayon::Scope<'s>, dir: String, dir_frn: u64) {
            if self.cancel.load(Ordering::Relaxed) {
                return;
            }
            let pattern = wide(&format!("{dir}*"));
            let mut fd: WIN32_FIND_DATAW = unsafe { std::mem::zeroed() };
            let h = unsafe {
                FindFirstFileExW(
                    pattern.as_ptr(),
                    FindExInfoBasic,
                    (&mut fd as *mut WIN32_FIND_DATAW).cast(),
                    FindExSearchNameMatch,
                    std::ptr::null(),
                    FIND_FIRST_EX_LARGE_FETCH,
                )
            };
            if h == INVALID_HANDLE_VALUE {
                return;
            }
            let mut local = Vec::new();
            let mut subdirs = Vec::new();
            loop {
                let len = fd.cFileName.iter().position(|&c| c == 0).unwrap_or(fd.cFileName.len());
                let name = String::from_utf16_lossy(&fd.cFileName[..len]);
                if name != "." && name != ".." {
                    let attrs = fd.dwFileAttributes;
                    let is_dir = attrs & FILE_ATTRIBUTE_DIRECTORY != 0;
                    let ft = |t: windows_sys::Win32::Foundation::FILETIME| {
                        filetime_to_unix_secs((t.dwHighDateTime as u64) << 32 | t.dwLowDateTime as u64)
                    };
                    let mut flags = if is_dir { FLAG_IS_DIR } else { FLAG_SIZE_KNOWN };
                    if attrs & 0x2 != 0 {
                        flags |= FLAG_HIDDEN;
                    }
                    if attrs & 0x4 != 0 {
                        flags |= FLAG_SYSTEM;
                    }
                    let frn = self.next_frn.fetch_add(1, Ordering::Relaxed);
                    let path = format!("{dir}{name}\\");
                    let sec_id = if is_dir && self.acls { self.sec_id(path.trim_end_matches('\\')) } else { 0 };
                    local.push(RawEntry {
                        frn,
                        parent_frn: dir_frn,
                        size: if is_dir { 0 } else { (fd.nFileSizeHigh as u64) << 32 | fd.nFileSizeLow as u64 },
                        mtime: ft(fd.ftLastWriteTime),
                        flags,
                        ext: ExtMeta { ctime: ft(fd.ftCreationTime), atime: ft(fd.ftLastAccessTime), attrs, sec_id },
                        name,
                    });
                    // Junctions and symlinks are listed but not followed (no cycles, no duplicates).
                    if is_dir && attrs & FILE_ATTRIBUTE_REPARSE_POINT == 0 {
                        subdirs.push((path, frn));
                    }
                }
                if unsafe { FindNextFileW(h, &mut fd) } == 0 {
                    break;
                }
            }
            unsafe { FindClose(h) };
            self.entries.lock().unwrap().append(&mut local);
            for (path, frn) in subdirs {
                scope.spawn(move |s| self.walk(s, path, frn));
            }
        }
    }

    /// Lists every file and folder of the volume. Root children have parent id 0.
    pub fn walk_volume(letter: u8, acls: bool, cancel: &AtomicBool) -> io::Result<WalkResult> {
        // Extended-length paths: deep trees on removable media often exceed MAX_PATH.
        walk_tree(&format!("\\\\?\\{}:\\", letter as char), acls, cancel)
    }

    /// Walks the tree under `root` (a path ending in a backslash).
    pub fn walk_tree(root: &str, acls: bool, cancel: &AtomicBool) -> io::Result<WalkResult> {
        let root = root.to_string();
        let w = Walker {
            next_frn: AtomicU64::new(1),
            entries: Mutex::new(Vec::new()),
            sds: Mutex::new((HashMap::new(), Vec::new())),
            acls,
            cancel,
        };
        if !std::path::Path::new(&root).exists() {
            return Err(io::Error::new(io::ErrorKind::NotFound, "volume not mounted"));
        }
        rayon::scope(|s| w.walk(s, root, 0));
        if cancel.load(Ordering::Relaxed) {
            return Err(io::Error::new(io::ErrorKind::Interrupted, "walk cancelled"));
        }
        Ok(WalkResult { entries: w.entries.into_inner().unwrap(), sds: w.sds.into_inner().unwrap().1 })
    }

    /// Change notification over a whole volume.
    pub struct ChangeWatcher(HANDLE);

    // The handle is only waited on and re-armed by the owning loop.
    unsafe impl Send for ChangeWatcher {}

    impl ChangeWatcher {
        pub fn new(letter: u8) -> Option<Self> {
            let root = wide(&format!("{}:\\", letter as char));
            let filter = FILE_NOTIFY_CHANGE_FILE_NAME
                | FILE_NOTIFY_CHANGE_DIR_NAME
                | FILE_NOTIFY_CHANGE_SIZE
                | FILE_NOTIFY_CHANGE_LAST_WRITE
                | FILE_NOTIFY_CHANGE_ATTRIBUTES;
            let h = unsafe { FindFirstChangeNotificationW(root.as_ptr(), 1, filter) };
            (h != INVALID_HANDLE_VALUE && !h.is_null()).then_some(Self(h))
        }

        /// Waits up to `ms` for a change; true when something changed.
        pub fn wait(&self, ms: u32) -> bool {
            if unsafe { WaitForSingleObject(self.0, ms) } == WAIT_OBJECT_0 {
                unsafe { FindNextChangeNotification(self.0) };
                return true;
            }
            false
        }
    }

    impl Drop for ChangeWatcher {
        fn drop(&mut self) {
            unsafe { FindCloseChangeNotification(self.0) };
        }
    }
}

#[cfg(not(windows))]
mod win {
    use super::*;

    pub fn enumerate_walk_volumes() -> Vec<(u8, WalkInfo)> {
        Vec::new()
    }

    pub fn walk_volume(_letter: u8, _acls: bool, _cancel: &AtomicBool) -> io::Result<WalkResult> {
        Err(io::Error::new(io::ErrorKind::Unsupported, "Windows only"))
    }

    pub struct ChangeWatcher;

    impl ChangeWatcher {
        pub fn new(_letter: u8) -> Option<Self> {
            None
        }

        pub fn wait(&self, _ms: u32) -> bool {
            false
        }
    }
}

#[cfg(all(test, windows))]
mod tests {
    use super::*;
    use crate::snapshot::{FLAG_IS_DIR, SnapshotView, write_snapshot};
    use std::fs;

    #[test]
    fn walk_lists_tree_with_parents_metadata_and_acls() {
        let dir = std::env::temp_dir().join(format!("sg_walk_{}", std::process::id()));
        let _ = fs::remove_dir_all(&dir);
        let tree = dir.join("tree");
        fs::create_dir_all(tree.join("a").join("b")).unwrap();
        fs::write(tree.join("top.txt"), b"12345").unwrap();
        fs::write(tree.join("a").join("b").join("deep.bin"), vec![0u8; 3000]).unwrap();
        let root = format!(r"\\?\{}\", tree.display());
        let r = win::walk_tree(&root, true, &AtomicBool::new(false)).unwrap();
        assert_eq!(r.entries.len(), 4);
        let by_name = |n: &str| r.entries.iter().find(|e| e.name == n).unwrap();
        let (a, b, deep, top) = (by_name("a"), by_name("b"), by_name("deep.bin"), by_name("top.txt"));
        assert_eq!((a.parent_frn, top.parent_frn), (0, 0));
        assert_eq!(b.parent_frn, a.frn);
        assert_eq!(deep.parent_frn, b.frn);
        assert_eq!((deep.size, top.size), (3000, 5));
        assert!(a.flags & FLAG_IS_DIR != 0 && top.flags & FLAG_IS_DIR == 0);
        assert!(top.ext.ctime > 1_600_000_000 && top.mtime > 1_600_000_000);
        // Folders share one synthetic security id per distinct descriptor.
        assert!(a.ext.sec_id >= FIRST_SEC_ID && b.ext.sec_id == a.ext.sec_id && top.ext.sec_id == 0);
        assert_eq!(r.sds.len(), 1);

        // The walk becomes a snapshot with recursive folder sizes and full paths.
        let sp = dir.join("vol_Q.1.snap");
        write_snapshot(&sp, b'Q', 7, 0, 0, r.entries.as_slice()).unwrap();
        let view = SnapshotView::open(sp, 1).unwrap();
        let ai = view.lookup_frn(a.frn).unwrap();
        assert_eq!(view.size()[ai as usize], 3000);
        let di = view.lookup_frn(deep.frn).unwrap();
        assert_eq!(view.reconstruct_dir_path(di), r"Q:\a\b");
        drop(view);
        let _ = fs::remove_dir_all(&dir);
    }
}
