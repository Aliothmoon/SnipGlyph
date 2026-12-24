//! Per-client visibility. The service reads every volume as LocalSystem, so each client only
//! sees entries whose containing folder its own token may list (`FILE_LIST_DIRECTORY`), the
//! same rule Explorer applies.
//!
//! Folder ACLs come from NTFS security ids: every folder's `$STANDARD_INFORMATION` names a
//! shared security descriptor, so one `AccessCheck` per distinct id covers the whole volume.

use crate::query::{Cx, Ext};
use crate::snapshot::{DeltaOverlay, FLAG_IS_DIR, ROOT_PARENT, SnapshotView};
use rayon::prelude::*;
use std::collections::HashMap;
use std::io;
use std::sync::{Arc, Mutex};

/// Security descriptor bytes (self-relative).
type Sd = Arc<Vec<u8>>;

/// Folder access of one client on one volume.
pub struct Visibility {
    /// Bit per security id: the client may list folders carrying it.
    allowed: Vec<u64>,
    /// The client may list the volume root.
    root_ok: bool,
    /// Every folder is listable, so no filter is needed.
    pub all: bool,
}

impl Visibility {
    #[inline]
    fn sec_ok(&self, sec_id: u32) -> bool {
        // 0 = not known yet (folder created since the last metadata refresh).
        sec_id == 0 || self.allowed.get((sec_id >> 6) as usize).is_some_and(|w| w & (1 << (sec_id & 63)) != 0)
    }

    #[inline]
    fn base_sec_id(cx: &Cx, idx: u32) -> u32 {
        cx.overlay.ext_override(idx).map_or_else(|| cx.base.sec_id()[idx as usize], |x| x.sec_id)
    }

    /// Whether the client may list the folder holding the entry.
    pub fn visible(&self, cx: &Cx, x: Ext) -> bool {
        match x {
            Ext::Base(i) => {
                let p = cx.base.parent_idx()[i as usize];
                if p == ROOT_PARENT {
                    return self.root_ok;
                }
                self.sec_ok(Self::base_sec_id(cx, p))
            }
            Ext::Overlay(e) => {
                if e.parent_frn == 0 {
                    return self.root_ok;
                }
                if let Some(&ai) = cx.overlay.frn_to_added.get(&e.parent_frn) {
                    return self.sec_ok(cx.overlay.added[ai as usize].ext.sec_id);
                }
                match cx.base.lookup_frn(e.parent_frn) {
                    Some(bi) => self.sec_ok(Self::base_sec_id(cx, bi)),
                    None => self.root_ok,
                }
            }
        }
    }
}

#[cfg(test)]
pub fn test_visibility(max_id: u32, allow: impl Fn(u32) -> bool) -> Visibility {
    let mut allowed = vec![0u64; (max_id as usize >> 6) + 1];
    for s in (0..=max_id).filter(|&s| allow(s)) {
        allowed[(s >> 6) as usize] |= 1 << (s & 63);
    }
    Visibility { allowed, root_ok: true, all: false }
}

/// Distinct folder security ids of a volume, each with one folder (FRN) carrying it.
fn folder_sec_ids(base: &SnapshotView, overlay: &DeltaOverlay) -> HashMap<u32, u64> {
    const CHUNK: usize = 1 << 16;
    let n = base.entry_count();
    let flags = base.flags();
    let frns = base.frn();
    let sec = base.sec_id();
    let mut ids = (0..n.div_ceil(CHUNK))
        .into_par_iter()
        .map(|ci| {
            let mut m: HashMap<u32, u64> = HashMap::new();
            for i in ci * CHUNK..((ci + 1) * CHUNK).min(n) {
                if flags[i] & FLAG_IS_DIR == 0 || overlay.is_tombstoned(i as u32) {
                    continue;
                }
                let s = overlay.ext_override(i as u32).map_or(sec[i], |x| x.sec_id);
                if s != 0 {
                    m.entry(s).or_insert(frns[i]);
                }
            }
            m
        })
        .reduce(HashMap::new, |mut a, b| {
            for (k, v) in b {
                a.entry(k).or_insert(v);
            }
            a
        });
    for e in &overlay.added {
        if !e.deleted && e.flags & FLAG_IS_DIR != 0 && e.ext.sec_id != 0 {
            ids.entry(e.ext.sec_id).or_insert(e.frn);
        }
    }
    ids
}

/// Security descriptors by (volume letter, security id). NTFS never rebinds an id to another
/// descriptor, so entries stay valid for the life of the volume.
#[derive(Default)]
pub struct SdCache {
    map: Mutex<HashMap<(u8, u32), Sd>>,
}

impl SdCache {
    /// Replaces a walked volume's descriptors (its synthetic ids are renumbered per walk).
    pub fn replace_volume(&self, letter: u8, sds: Vec<(u32, Vec<u8>)>) {
        let mut m = self.map.lock().unwrap();
        m.retain(|k, _| k.0 != letter);
        for (id, sd) in sds {
            m.insert((letter, id), Arc::new(sd));
        }
    }
}

/// Computes which folders `token` may list on a volume. `by_file_id` reads descriptors not
/// cached yet from the folders themselves (NTFS ids); walked volumes register theirs instead.
pub fn compute_visibility(
    letter: u8,
    base: &SnapshotView,
    overlay: &DeltaOverlay,
    token: &ClientToken,
    sds: &SdCache,
    by_file_id: bool,
) -> Visibility {
    let ids = folder_sec_ids(base, overlay);
    let root = win::open_root(letter);
    let known: HashMap<u32, Sd> = {
        let m = sds.map.lock().unwrap();
        ids.keys().filter_map(|&s| m.get(&(letter, s)).map(|sd| (s, sd.clone()))).collect()
    };
    let fetched: Vec<(u32, Sd)> = match &root {
        Some(root) if by_file_id => ids
            .par_iter()
            .filter(|(s, _)| !known.contains_key(s))
            .filter_map(|(&s, &frn)| win::sd_by_file_id(root, frn).map(|sd| (s, Arc::new(sd))))
            .collect(),
        _ => Vec::new(),
    };
    if !fetched.is_empty() {
        let mut m = sds.map.lock().unwrap();
        for (s, sd) in &fetched {
            m.insert((letter, *s), sd.clone());
        }
    }
    let max = ids.keys().copied().max().unwrap_or(0);
    let mut allowed = vec![0u64; (max as usize >> 6) + 1];
    let granted: Vec<u32> = known
        .iter()
        .map(|(s, sd)| (*s, sd))
        .chain(fetched.iter().map(|(s, sd)| (*s, sd)))
        .collect::<Vec<_>>()
        .into_par_iter()
        .filter(|(_, sd)| token.can_list(sd))
        .map(|(s, _)| s)
        .collect();
    for s in &granted {
        allowed[(*s >> 6) as usize] |= 1 << (s & 63);
    }
    // Folders whose descriptor could not be read stay hidden.
    let root_ok = root.as_ref().and_then(win::sd_of_handle).is_some_and(|sd| token.can_list(&sd));
    let all = root_ok && granted.len() == ids.len();
    Visibility { allowed, root_ok, all }
}

pub use win::{ClientToken, enable_backup_privilege, sd_of_path};

#[cfg(windows)]
mod win {
    use super::*;
    use windows_sys::Win32::Foundation::{CloseHandle, HANDLE, INVALID_HANDLE_VALUE, LocalFree};
    use windows_sys::Win32::Security::Authorization::{GetSecurityInfo, SE_FILE_OBJECT};
    use windows_sys::Win32::Security::{
        AccessCheck, AdjustTokenPrivileges, DACL_SECURITY_INFORMATION, GENERIC_MAPPING, GROUP_SECURITY_INFORMATION,
        GetLengthSid, GetSecurityDescriptorLength, GetTokenInformation, LUID_AND_ATTRIBUTES, LookupPrivilegeValueW,
        OWNER_SECURITY_INFORMATION, PRIVILEGE_SET, PSECURITY_DESCRIPTOR, RevertToSelf, SE_PRIVILEGE_ENABLED,
        TOKEN_ADJUST_PRIVILEGES, TOKEN_GROUPS, TOKEN_PRIVILEGES, TOKEN_QUERY, TOKEN_USER, TokenGroups, TokenUser,
    };
    use windows_sys::Win32::Storage::FileSystem::{
        CreateFileW, FILE_FLAG_BACKUP_SEMANTICS, FILE_ID_DESCRIPTOR, FILE_ID_DESCRIPTOR_0, FILE_SHARE_DELETE,
        FILE_SHARE_READ, FILE_SHARE_WRITE, FileIdType, OPEN_EXISTING, OpenFileById, READ_CONTROL,
    };
    use windows_sys::Win32::System::Pipes::ImpersonateNamedPipeClient;
    use windows_sys::Win32::System::Threading::{GetCurrentProcess, GetCurrentThread, OpenProcessToken, OpenThreadToken};

    const FILE_LIST_DIRECTORY: u32 = 0x1;
    const SE_GROUP_ENABLED: u32 = 0x4;
    const SE_GROUP_USE_FOR_DENY_ONLY: u32 = 0x10;
    const MAPPING: GENERIC_MAPPING = GENERIC_MAPPING {
        GenericRead: 0x0012_0089,
        GenericWrite: 0x0012_0116,
        GenericExecute: 0x0012_00A0,
        GenericAll: 0x001F_01FF,
    };

    pub struct Handle(HANDLE);

    // A file handle may be used from any thread; `OpenFileById` only reads it as a volume hint.
    unsafe impl Send for Handle {}
    unsafe impl Sync for Handle {}

    impl Drop for Handle {
        fn drop(&mut self) {
            unsafe { CloseHandle(self.0) };
        }
    }

    fn valid(h: HANDLE) -> Option<Handle> {
        (!h.is_null() && h != INVALID_HANDLE_VALUE).then_some(Handle(h))
    }

    /// Identification token of a pipe client plus a hash of the SIDs that decide its access.
    pub struct ClientToken {
        token: Handle,
        key: u64,
    }

    // The token handle is only used for read-only queries (AccessCheck), which are thread-safe.
    unsafe impl Send for ClientToken {}
    unsafe impl Sync for ClientToken {}

    impl ClientToken {
        /// Token of the client at the other end of `pipe`. The client must open the pipe with
        /// at least `SECURITY_IDENTIFICATION` and have written a request already.
        pub fn from_pipe(pipe: HANDLE) -> io::Result<Self> {
            if unsafe { ImpersonateNamedPipeClient(pipe) } == 0 {
                return Err(io::Error::last_os_error());
            }
            let mut h: HANDLE = std::ptr::null_mut();
            let ok = unsafe { OpenThreadToken(GetCurrentThread(), TOKEN_QUERY, 1, &mut h) };
            let err = io::Error::last_os_error();
            if unsafe { RevertToSelf() } == 0 {
                // Never keep serving as the client.
                std::process::abort();
            }
            if ok == 0 {
                return Err(err);
            }
            let token = Handle(h);
            let key = access_key(token.0).ok_or_else(io::Error::last_os_error)?;
            Ok(Self { token, key })
        }

        /// Equal keys mean equal user and group SIDs, hence equal access.
        pub fn key(&self) -> u64 {
            self.key
        }

        pub fn can_list(&self, sd: &[u8]) -> bool {
            let mut privs = [0u8; 256];
            let mut privs_len = privs.len() as u32;
            let mut granted = 0u32;
            let mut status = 0i32;
            let ok = unsafe {
                AccessCheck(
                    sd.as_ptr() as PSECURITY_DESCRIPTOR,
                    self.token.0,
                    FILE_LIST_DIRECTORY,
                    &MAPPING,
                    privs.as_mut_ptr() as *mut PRIVILEGE_SET,
                    &mut privs_len,
                    &mut granted,
                    &mut status,
                )
            };
            ok != 0 && status != 0 && granted & FILE_LIST_DIRECTORY != 0
        }
    }

    fn token_info(token: HANDLE, class: i32) -> Option<Vec<u64>> {
        let mut len = 0u32;
        unsafe { GetTokenInformation(token, class, std::ptr::null_mut(), 0, &mut len) };
        if len == 0 {
            return None;
        }
        let mut buf = vec![0u64; (len as usize).div_ceil(8)];
        let ok = unsafe { GetTokenInformation(token, class, buf.as_mut_ptr().cast(), len, &mut len) };
        (ok != 0).then_some(buf)
    }

    unsafe fn sid_bytes<'a>(sid: *mut std::ffi::c_void) -> &'a [u8] {
        unsafe { std::slice::from_raw_parts(sid as *const u8, GetLengthSid(sid) as usize) }
    }

    fn access_key(token: HANDLE) -> Option<u64> {
        let user = token_info(token, TokenUser)?;
        let groups = token_info(token, TokenGroups)?;
        let mut h = xxhash_rust::xxh3::Xxh3::new();
        unsafe {
            let u = &*(user.as_ptr() as *const TOKEN_USER);
            h.update(sid_bytes(u.User.Sid));
            let g = &*(groups.as_ptr() as *const TOKEN_GROUPS);
            let list = std::slice::from_raw_parts(g.Groups.as_ptr(), g.GroupCount as usize);
            let mut parts: Vec<(Vec<u8>, u32)> = list
                .iter()
                .map(|e| (sid_bytes(e.Sid).to_vec(), e.Attributes & (SE_GROUP_ENABLED | SE_GROUP_USE_FOR_DENY_ONLY)))
                .collect();
            parts.sort();
            for (sid, attrs) in parts {
                h.update(&sid);
                h.update(&attrs.to_le_bytes());
            }
        }
        Some(h.digest())
    }

    /// Handle on the volume root, used as the hint for `OpenFileById` and for the root's ACL.
    pub fn open_root(letter: u8) -> Option<Handle> {
        let path: Vec<u16> = format!("{}:\\", letter as char).encode_utf16().chain([0]).collect();
        valid(unsafe {
            CreateFileW(
                path.as_ptr(),
                READ_CONTROL,
                FILE_SHARE_READ | FILE_SHARE_WRITE | FILE_SHARE_DELETE,
                std::ptr::null(),
                OPEN_EXISTING,
                FILE_FLAG_BACKUP_SEMANTICS,
                std::ptr::null_mut(),
            )
        })
    }

    pub fn sd_of_handle(h: &Handle) -> Option<Vec<u8>> {
        let mut psd: PSECURITY_DESCRIPTOR = std::ptr::null_mut();
        let err = unsafe {
            GetSecurityInfo(
                h.0,
                SE_FILE_OBJECT,
                OWNER_SECURITY_INFORMATION | GROUP_SECURITY_INFORMATION | DACL_SECURITY_INFORMATION,
                std::ptr::null_mut(),
                std::ptr::null_mut(),
                std::ptr::null_mut(),
                std::ptr::null_mut(),
                &mut psd,
            )
        };
        if err != 0 || psd.is_null() {
            return None;
        }
        let len = unsafe { GetSecurityDescriptorLength(psd) } as usize;
        let bytes = unsafe { std::slice::from_raw_parts(psd as *const u8, len) }.to_vec();
        unsafe { LocalFree(psd) };
        Some(bytes)
    }

    pub fn sd_of_path(path: &str) -> Option<Vec<u8>> {
        let w: Vec<u16> = path.encode_utf16().chain([0]).collect();
        let h = valid(unsafe {
            CreateFileW(
                w.as_ptr(),
                READ_CONTROL,
                FILE_SHARE_READ | FILE_SHARE_WRITE | FILE_SHARE_DELETE,
                std::ptr::null(),
                OPEN_EXISTING,
                FILE_FLAG_BACKUP_SEMANTICS,
                std::ptr::null_mut(),
            )
        })?;
        sd_of_handle(&h)
    }

    pub fn sd_by_file_id(root: &Handle, frn: u64) -> Option<Vec<u8>> {
        let id = FILE_ID_DESCRIPTOR {
            dwSize: std::mem::size_of::<FILE_ID_DESCRIPTOR>() as u32,
            Type: FileIdType,
            Anonymous: FILE_ID_DESCRIPTOR_0 { FileId: frn as i64 },
        };
        let h = valid(unsafe {
            OpenFileById(
                root.0,
                &id,
                READ_CONTROL,
                FILE_SHARE_READ | FILE_SHARE_WRITE | FILE_SHARE_DELETE,
                std::ptr::null(),
                FILE_FLAG_BACKUP_SEMANTICS,
            )
        })?;
        sd_of_handle(&h)
    }

    /// Lets the service read every folder's ACL regardless of its DACL.
    pub fn enable_backup_privilege() {
        let mut tok: HANDLE = std::ptr::null_mut();
        if unsafe { OpenProcessToken(GetCurrentProcess(), TOKEN_ADJUST_PRIVILEGES | TOKEN_QUERY, &mut tok) } == 0 {
            return;
        }
        let tok = Handle(tok);
        let name: Vec<u16> = "SeBackupPrivilege".encode_utf16().chain([0]).collect();
        let mut tp = TOKEN_PRIVILEGES {
            PrivilegeCount: 1,
            Privileges: [LUID_AND_ATTRIBUTES { Luid: unsafe { std::mem::zeroed() }, Attributes: SE_PRIVILEGE_ENABLED }],
        };
        if unsafe { LookupPrivilegeValueW(std::ptr::null(), name.as_ptr(), &mut tp.Privileges[0].Luid) } == 0 {
            return;
        }
        unsafe { AdjustTokenPrivileges(tok.0, 0, &tp, 0, std::ptr::null_mut(), std::ptr::null_mut()) };
    }
}

#[cfg(not(windows))]
mod win {
    use super::*;

    pub struct Handle;

    pub struct ClientToken;

    impl ClientToken {
        pub fn key(&self) -> u64 {
            0
        }

        pub fn can_list(&self, _sd: &[u8]) -> bool {
            true
        }
    }

    pub fn open_root(_letter: u8) -> Option<Handle> {
        None
    }

    pub fn sd_of_handle(_h: &Handle) -> Option<Vec<u8>> {
        None
    }

    pub fn sd_by_file_id(_root: &Handle, _frn: u64) -> Option<Vec<u8>> {
        None
    }

    pub fn sd_of_path(_path: &str) -> Option<Vec<u8>> {
        None
    }

    pub fn enable_backup_privilege() {}
}

#[cfg(all(test, windows))]
mod tests {
    use super::*;
    use std::fs::OpenOptions;
    use std::io::{Read, Write};
    use std::os::windows::fs::OpenOptionsExt;
    use std::os::windows::io::{FromRawHandle, IntoRawHandle};
    use windows_sys::Win32::Foundation::LocalFree;
    use windows_sys::Win32::Security::Authorization::ConvertStringSecurityDescriptorToSecurityDescriptorW;
    use windows_sys::Win32::Security::GetSecurityDescriptorLength;
    use windows_sys::Win32::Storage::FileSystem::{PIPE_ACCESS_DUPLEX, SECURITY_IDENTIFICATION, SECURITY_SQOS_PRESENT};
    use windows_sys::Win32::System::Pipes::{ConnectNamedPipe, CreateNamedPipeW, PIPE_TYPE_BYTE, PIPE_WAIT};

    fn sd(sddl: &str) -> Vec<u8> {
        let w: Vec<u16> = sddl.encode_utf16().chain([0]).collect();
        let mut p = std::ptr::null_mut();
        assert_ne!(unsafe { ConvertStringSecurityDescriptorToSecurityDescriptorW(w.as_ptr(), 1, &mut p, std::ptr::null_mut()) }, 0);
        let len = unsafe { GetSecurityDescriptorLength(p) } as usize;
        let v = unsafe { std::slice::from_raw_parts(p as *const u8, len) }.to_vec();
        unsafe { LocalFree(p) };
        v
    }

    /// Identifies this process through a pipe it connects to itself, as the service would.
    fn own_token() -> ClientToken {
        let name = format!(r"\\.\pipe\sg_acl_test_{}", std::process::id());
        let w: Vec<u16> = name.encode_utf16().chain([0]).collect();
        let server = unsafe {
            CreateNamedPipeW(w.as_ptr(), PIPE_ACCESS_DUPLEX, PIPE_TYPE_BYTE | PIPE_WAIT, 1, 4096, 4096, 0, std::ptr::null())
        };
        assert!(server != windows_sys::Win32::Foundation::INVALID_HANDLE_VALUE, "{}", std::io::Error::last_os_error());
        let client = std::thread::spawn(move || {
            let mut f = OpenOptions::new()
                .read(true)
                .write(true)
                .security_qos_flags(SECURITY_SQOS_PRESENT | SECURITY_IDENTIFICATION)
                .open(&name)
                .unwrap();
            f.write_all(b"x").unwrap();
            let mut b = [0u8; 1];
            let _ = f.read(&mut b);
        });
        unsafe { ConnectNamedPipe(server, std::ptr::null_mut()) };
        let mut srv = unsafe { std::fs::File::from_raw_handle(server as _) };
        let mut b = [0u8; 1];
        srv.read_exact(&mut b).unwrap();
        let tok = ClientToken::from_pipe(server).unwrap();
        srv.write_all(b"y").unwrap();
        client.join().unwrap();
        let _ = srv.into_raw_handle();
        unsafe { windows_sys::Win32::Foundation::CloseHandle(server) };
        tok
    }

    #[test]
    fn client_token_access_checks_folder_acls() {
        let tok = own_token();
        assert_eq!(tok.key(), own_token().key(), "same user and groups hash alike");
        assert!(tok.can_list(&sd("O:BAG:SYD:(A;;FA;;;WD)")), "Everyone may list");
        assert!(tok.can_list(&sd("O:BAG:SYD:(A;;0x1;;;AU)")), "list right alone suffices");
        assert!(!tok.can_list(&sd("O:BAG:SYD:(A;;FA;;;SY)")), "SYSTEM-only folder is hidden");
        assert!(!tok.can_list(&sd("O:BAG:SYD:(A;;FX;;;WD)")), "traverse without list is hidden");
        assert!(!tok.can_list(&sd("O:BAG:SYD:(D;;0x1;;;WD)(A;;FA;;;WD)")), "explicit deny wins");
    }
}

#[cfg(test)]
mod visibility_tests {
    use super::*;
    use crate::query::{Predicate, QueryAtom, VisFn, collect_matches, entry_names, parse_query};
    use crate::snapshot::{ExtMeta, RawEntry, WalRecord, write_snapshot};
    use std::sync::atomic::AtomicBool;

    #[test]
    fn entries_in_unlistable_folders_are_dropped() {
        let dir = std::env::temp_dir().join(format!("sg_vis_{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&dir);
        let sp = dir.join("vol_F.1.snap");
        let e = |frn: u64, parent_frn: u64, name: &str, flags: u8, sec_id: u32| RawEntry {
            frn,
            parent_frn,
            name: name.into(),
            size: 1,
            mtime: 1,
            flags,
            ext: ExtMeta { sec_id, ..Default::default() },
        };
        let entries = vec![
            e(10, 0, "open", FLAG_IS_DIR, 0x101),
            e(11, 10, "a.txt", 0, 0x105),
            e(20, 0, "private", FLAG_IS_DIR, 0x102),
            e(21, 20, "b.txt", 0, 0x101),
            e(22, 20, "inner", FLAG_IS_DIR, 0x101),
            e(23, 22, "c.txt", 0, 0x102),
            e(30, 0, "fresh", FLAG_IS_DIR, 0),
            e(31, 30, "d.txt", 0, 0x101),
            e(40, 0, "root.txt", 0, 0x101),
        ];
        write_snapshot(&sp, b'F', 1, 1, 100, entries.as_slice()).unwrap();
        let view = SnapshotView::open(sp, 1).unwrap();
        let mut ov = DeltaOverlay::new(view.entry_count(), 100);
        ov.apply_record(
            &view,
            WalRecord::Upsert { frn: 50, parent_frn: 20, size: 1, mtime: 1, flags: 0, name: "e.txt".into(), ext: Default::default() },
            false,
        );
        let mut allowed = vec![0u64; 5];
        allowed[0x101 >> 6] |= 1 << (0x101 & 63);
        let cancel = AtomicBool::new(false);
        let names = |root_ok: bool| {
            let vis = Arc::new(Visibility { allowed: allowed.clone(), root_ok, all: false });
            let mut q = parse_query("file:");
            q.groups.push(vec![QueryAtom {
                negated: false,
                pred: Predicate::Visible(VisFn(Arc::new(move |cx, x| vis.visible(cx, x)))),
            }]);
            let mut v: Vec<String> = collect_matches(&view, &ov, &q, &cancel)
                .into_iter()
                .map(|id| entry_names(&view, &ov, id).1.to_string())
                .collect();
            v.sort();
            v
        };
        // Visibility follows the containing folder only: inner (listable) inside private still shows c.txt.
        assert_eq!(names(true), ["a.txt", "c.txt", "d.txt", "root.txt"]);
        assert_eq!(names(false), ["a.txt", "c.txt", "d.txt"]);
        drop(view);
        let _ = std::fs::remove_dir_all(&dir);
    }
}
