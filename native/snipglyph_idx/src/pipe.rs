//! Hardened Win32 Named Pipe server (`\\.\pipe\SnipGlyphIdx_v1`) + client helpers.
//! Security hardening:
//! - `PIPE_REJECT_REMOTE_CLIENTS` + `FILE_FLAG_FIRST_PIPE_INSTANCE` on initial instance
//! - Explicit non-NULL SDDL DACL: `D:(A;;GA;;;SY)(A;;GA;;;BA)(A;;0x0012019B;;;IU)`
//!   (Interactive Users get read + write-data + write-attributes ONLY, explicitly excluding `FILE_CREATE_PIPE_INSTANCE`)
//! - Client PID & executable image verification + bounded concurrency
//! - Clients connect at `SECURITY_IDENTIFICATION`; each search only returns entries in folders
//!   the client's own token may list (see `access`)
//! - Global `(client_pid, req_id)` cancellation registry so `MSG_SEARCH_CANCEL` works across connections.

use crate::engine::{Client, IndexEngine};
use crate::protocol::{
    MAX_REQ_BYTES, MAX_RESP_BYTES, MSG_ERROR, MSG_PING, MSG_PONG, MSG_RESCAN_REQ,
    MSG_SEARCH_CANCEL, MSG_SEARCH_REQ, MSG_SEARCH_RESP, MSG_STATUS_REQ, MSG_STATUS_RESP,
    MSG_WATCH_REQ, MSG_WATCH_RESP, PIPE_NAME, SearchReq, SearchResp, SortField, StatusResp,
    WatchReq, WatchResp, read_frame, write_frame,
};
use std::collections::HashMap;
use std::io;
use std::path::PathBuf;
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
use std::sync::{Arc, Mutex};
use std::thread;

const MAX_PIPE_INSTANCES: u32 = 32;
const MAX_ACTIVE_WORKERS: usize = 32;

/// Global cancellation registry keyed by `(client_pid, req_id)` so a client can send
/// `MSG_SEARCH_CANCEL` over a dedicated cancel connection and immediately abort an
/// in-flight search running on another worker thread.
#[derive(Default)]
pub struct CancelRegistry {
    map: Mutex<HashMap<(u32, u64), Arc<AtomicBool>>>,
}

impl CancelRegistry {
    pub fn new() -> Arc<Self> {
        Arc::new(Self::default())
    }

    pub fn register(&self, client_pid: u32, req_id: u64) -> Arc<AtomicBool> {
        let tok = Arc::new(AtomicBool::new(false));
        self.map.lock().unwrap().insert((client_pid, req_id), tok.clone());
        tok
    }

    pub fn unregister(&self, client_pid: u32, req_id: u64) {
        self.map.lock().unwrap().remove(&(client_pid, req_id));
    }

    pub fn cancel(&self, client_pid: u32, req_id: u64) -> bool {
        let guard = self.map.lock().unwrap();
        if let Some(tok) = guard.get(&(client_pid, req_id)) {
            tok.store(true, Ordering::Relaxed);
            return true;
        }
        false
    }
}

fn is_allowed_client_filename(fname_lower: &str, debug_mode: bool) -> bool {
    if fname_lower == "snipglyph.exe" || fname_lower == "snipglyph-idx.exe" {
        return true;
    }
    // Support versioned standalone release binaries like `SnipGlyph-v0.4.0-windows-amd64.exe`
    // and atomic staging binaries like `snipglyph.new.exe`.
    if fname_lower.starts_with("snipglyph") && fname_lower.ends_with(".exe") {
        return true;
    }
    if debug_mode && (fname_lower.ends_with(".test.exe") || fname_lower.starts_with("snipglyph_idx"))
    {
        return true;
    }
    false
}

#[cfg(windows)]
mod win_pipe {
    use super::*;
    use std::fs::File;
    use std::os::windows::io::FromRawHandle;
    use windows_sys::Win32::Foundation::{
        CloseHandle, ERROR_PIPE_CONNECTED, GENERIC_READ, GENERIC_WRITE, HANDLE,
        INVALID_HANDLE_VALUE, LocalFree,
    };
    use windows_sys::Win32::Security::Authorization::ConvertStringSecurityDescriptorToSecurityDescriptorW;
    use windows_sys::Win32::Security::SECURITY_ATTRIBUTES;
    use windows_sys::Win32::Storage::FileSystem::{
        CreateFileW, FILE_FLAG_FIRST_PIPE_INSTANCE, FILE_SHARE_READ, FILE_SHARE_WRITE,
        OPEN_EXISTING, PIPE_ACCESS_DUPLEX, SECURITY_IDENTIFICATION, SECURITY_SQOS_PRESENT,
    };
    use windows_sys::Win32::System::Pipes::{
        ConnectNamedPipe, CreateNamedPipeW, DisconnectNamedPipe, GetNamedPipeClientProcessId,
        PIPE_READMODE_BYTE, PIPE_REJECT_REMOTE_CLIENTS, PIPE_TYPE_BYTE, PIPE_WAIT,
    };
    use windows_sys::Win32::System::Threading::{
        OpenProcess, PROCESS_QUERY_LIMITED_INFORMATION, QueryFullProcessImageNameW,
    };

    const SDDL_REVISION_1: u32 = 1;
    // LocalSystem (SY) + Administrators (BA): full access;
    // Interactive Users (IU): 0x0012019B = FILE_GENERIC_READ | FILE_WRITE_DATA | FILE_WRITE_ATTRIBUTES
    // (explicitly excludes FILE_CREATE_PIPE_INSTANCE = 0x4 to prevent local pipe squatting).
    const PIPE_SDDL: &str = "D:(A;;GA;;;SY)(A;;GA;;;BA)(A;;0x0012019B;;;IU)";

    fn wide_nul(s: &str) -> Vec<u16> {
        s.encode_utf16().chain(std::iter::once(0)).collect()
    }

    fn verify_client_process(pipe_handle: HANDLE) -> Option<u32> {
        let mut pid: u32 = 0;
        if unsafe { GetNamedPipeClientProcessId(pipe_handle, &mut pid) } == 0 || pid == 0 {
            return None;
        }
        let h_proc = unsafe { OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION, 0, pid) };
        if h_proc.is_null() {
            return None;
        }
        let mut buf = [0u16; 1024];
        let mut len = buf.len() as u32;
        let ok = unsafe { QueryFullProcessImageNameW(h_proc, 0, buf.as_mut_ptr(), &mut len) };
        unsafe { CloseHandle(h_proc) };
        if ok == 0 || len == 0 {
            return None;
        }
        let client_path = PathBuf::from(String::from_utf16_lossy(&buf[..len as usize]));
        let fname = client_path
            .file_name()
            .and_then(|s| s.to_str())
            .unwrap_or("")
            .to_ascii_lowercase();

        if !is_allowed_client_filename(&fname, cfg!(debug_assertions)) {
            return None;
        }
        Some(pid)
    }

    fn create_pipe_instance(
        pipe_wide: &[u16],
        sd_ptr: *mut std::ffi::c_void,
        first_instance: bool,
    ) -> HANDLE {
        let sa = SECURITY_ATTRIBUTES {
            nLength: std::mem::size_of::<SECURITY_ATTRIBUTES>() as u32,
            lpSecurityDescriptor: sd_ptr,
            bInheritHandle: 0,
        };
        let mut open_mode = PIPE_ACCESS_DUPLEX;
        if first_instance {
            open_mode |= FILE_FLAG_FIRST_PIPE_INSTANCE;
        }
        unsafe {
            CreateNamedPipeW(
                pipe_wide.as_ptr(),
                open_mode,
                PIPE_TYPE_BYTE | PIPE_READMODE_BYTE | PIPE_WAIT | PIPE_REJECT_REMOTE_CLIENTS,
                MAX_PIPE_INSTANCES,
                256 * 1024,
                64 * 1024,
                0,
                &sa,
            )
        }
    }

    pub fn serve_named_pipe(engine: Arc<IndexEngine>, shutdown: Arc<AtomicBool>) {
        crate::access::enable_backup_privilege();
        let pipe_wide = wide_nul(PIPE_NAME);
        let sddl_wide = wide_nul(PIPE_SDDL);

        let mut sd_ptr: *mut std::ffi::c_void = std::ptr::null_mut();
        let sd_ok = unsafe {
            ConvertStringSecurityDescriptorToSecurityDescriptorW(
                sddl_wide.as_ptr(),
                SDDL_REVISION_1,
                &mut sd_ptr,
                std::ptr::null_mut(),
            )
        };
        if sd_ok == 0 || sd_ptr.is_null() {
            return;
        }

        let cancels = CancelRegistry::new();
        let active_workers = Arc::new(AtomicUsize::new(0));

        // Create initial pipe instance exclusively (blocks squatters from taking our pipe name).
        let mut cur_handle = create_pipe_instance(&pipe_wide, sd_ptr, true);
        if cur_handle == INVALID_HANDLE_VALUE || cur_handle.is_null() {
            thread::sleep(std::time::Duration::from_millis(150));
            cur_handle = create_pipe_instance(&pipe_wide, sd_ptr, false);
        }

        while !shutdown.load(Ordering::Relaxed) {
            if cur_handle == INVALID_HANDLE_VALUE || cur_handle.is_null() {
                thread::sleep(std::time::Duration::from_millis(100));
                cur_handle = create_pipe_instance(&pipe_wide, sd_ptr, false);
                continue;
            }

            let h = cur_handle;
            let connected = unsafe { ConnectNamedPipe(h, std::ptr::null_mut()) };
            if connected == 0 {
                let err = io::Error::last_os_error().raw_os_error().unwrap_or(0) as u32;
                if err != ERROR_PIPE_CONNECTED {
                    unsafe { CloseHandle(h) };
                    cur_handle = create_pipe_instance(&pipe_wide, sd_ptr, false);
                    continue;
                }
            }

            if shutdown.load(Ordering::Relaxed) {
                unsafe {
                    DisconnectNamedPipe(h);
                    CloseHandle(h);
                }
                break;
            }

            // Immediately create the next listening pipe instance BEFORE verifying/handling
            // this client so concurrent clients never see a zero-instance gap.
            cur_handle = create_pipe_instance(&pipe_wide, sd_ptr, false);

            if active_workers.load(Ordering::Relaxed) >= MAX_ACTIVE_WORKERS {
                unsafe {
                    DisconnectNamedPipe(h);
                    CloseHandle(h);
                }
                continue;
            }

            let eng = engine.clone();
            let reg = cancels.clone();
            let workers = active_workers.clone();
            let raw_addr = h as usize;
            workers.fetch_add(1, Ordering::Relaxed);
            thread::spawn(move || {
                struct WorkerGuard(Arc<AtomicUsize>);
                impl Drop for WorkerGuard {
                    fn drop(&mut self) {
                        self.0.fetch_sub(1, Ordering::Relaxed);
                    }
                }
                let _guard = WorkerGuard(workers);

                let handle = raw_addr as HANDLE;
                let Some(client_pid) = verify_client_process(handle) else {
                    unsafe {
                        DisconnectNamedPipe(handle);
                        CloseHandle(handle);
                    }
                    return;
                };
                let file = unsafe { File::from_raw_handle(raw_addr as *mut std::ffi::c_void) };
                let identify = || {
                    crate::access::ClientToken::from_pipe(raw_addr as HANDLE).map(Client::with_token)
                };
                handle_client_stream(file, client_pid, eng, reg, &identify);
            });
        }

        unsafe {
            LocalFree(sd_ptr);
        }
    }

    pub fn open_client_pipe() -> io::Result<File> {
        let pipe_wide = wide_nul(PIPE_NAME);
        let h = unsafe {
            CreateFileW(
                pipe_wide.as_ptr(),
                GENERIC_READ | GENERIC_WRITE,
                FILE_SHARE_READ | FILE_SHARE_WRITE,
                std::ptr::null(),
                OPEN_EXISTING,
                SECURITY_SQOS_PRESENT | SECURITY_IDENTIFICATION,
                std::ptr::null_mut(),
            )
        };
        if h == INVALID_HANDLE_VALUE || h.is_null() {
            return Err(io::Error::last_os_error());
        }
        Ok(unsafe { File::from_raw_handle(h as *mut std::ffi::c_void) })
    }
}

fn handle_client_stream<S>(
    mut stream: S,
    client_pid: u32,
    engine: Arc<IndexEngine>,
    cancels: Arc<CancelRegistry>,
    identify: &dyn Fn() -> io::Result<Client>,
) where
    S: io::Read + io::Write,
{
    // Identified on the first search: impersonation needs a request read from the client.
    let mut client: Option<Client> = None;
    loop {
        let (hdr, payload) = match read_frame(&mut stream, MAX_REQ_BYTES) {
            Ok(v) => v,
            Err(_) => break,
        };
        match hdr.msg_type {
            MSG_PING => {
                if write_frame(&mut stream, MSG_PONG, 0, hdr.req_id, &[]).is_err() {
                    break;
                }
            }
            MSG_STATUS_REQ => {
                let st = engine.status();
                if write_frame(&mut stream, MSG_STATUS_RESP, 0, hdr.req_id, &st.encode()).is_err() {
                    break;
                }
            }
            MSG_SEARCH_CANCEL => {
                if payload.len() >= 8 {
                    let target_id = u64::from_le_bytes(payload[0..8].try_into().unwrap());
                    cancels.cancel(client_pid, target_id);
                }
            }
            MSG_RESCAN_REQ => {
                engine.trigger_rescan();
                if write_frame(&mut stream, MSG_PONG, 0, hdr.req_id, &[]).is_err() {
                    break;
                }
            }
            MSG_SEARCH_REQ => match SearchReq::decode(&payload) {
                Ok(req) => {
                    if client.is_none() {
                        match identify() {
                            Ok(c) => client = Some(c),
                            Err(e) => {
                                let msg = format!("cannot identify client: {e}");
                                let _ = write_frame(&mut stream, MSG_ERROR, 0, hdr.req_id, msg.as_bytes());
                                break;
                            }
                        }
                    }
                    let tok = cancels.register(client_pid, hdr.req_id);
                    let resp = engine.search(&req, client.as_ref().unwrap(), &tok);
                    cancels.unregister(client_pid, hdr.req_id);
                    if write_frame(&mut stream, MSG_SEARCH_RESP, 0, hdr.req_id, &resp.encode())
                        .is_err()
                    {
                        break;
                    }
                }
                Err(e) => {
                    let msg = e.to_string();
                    let _ = write_frame(&mut stream, MSG_ERROR, 0, hdr.req_id, msg.as_bytes());
                }
            },
            // Holds this connection until a relevant change or the timeout; clients watch on
            // a connection of its own and cancel like a search.
            MSG_WATCH_REQ => match WatchReq::decode(&payload) {
                Ok(req) => {
                    if client.is_none() {
                        match identify() {
                            Ok(c) => client = Some(c),
                            Err(e) => {
                                let msg = format!("cannot identify client: {e}");
                                let _ = write_frame(&mut stream, MSG_ERROR, 0, hdr.req_id, msg.as_bytes());
                                break;
                            }
                        }
                    }
                    let tok = cancels.register(client_pid, hdr.req_id);
                    let resp = engine.watch(&req, client.as_ref().unwrap(), &tok);
                    cancels.unregister(client_pid, hdr.req_id);
                    if write_frame(&mut stream, MSG_WATCH_RESP, 0, hdr.req_id, &resp.encode()).is_err() {
                        break;
                    }
                }
                Err(e) => {
                    let msg = e.to_string();
                    let _ = write_frame(&mut stream, MSG_ERROR, 0, hdr.req_id, msg.as_bytes());
                }
            },
            _ => {
                let _ = write_frame(&mut stream, MSG_ERROR, 0, hdr.req_id, b"unknown msg_type");
            }
        }
    }
}

#[cfg(windows)]
pub fn serve_named_pipe(engine: Arc<IndexEngine>, shutdown: Arc<AtomicBool>) {
    win_pipe::serve_named_pipe(engine, shutdown);
}

#[cfg(not(windows))]
pub fn serve_named_pipe(_engine: Arc<IndexEngine>, _shutdown: Arc<AtomicBool>) {}

#[cfg(windows)]
pub fn client_ping() -> io::Result<()> {
    let mut f = win_pipe::open_client_pipe()?;
    write_frame(&mut f, MSG_PING, 0, 1, &[])?;
    let (hdr, _) = read_frame(&mut f, MAX_RESP_BYTES)?;
    if hdr.msg_type == MSG_PONG {
        Ok(())
    } else {
        Err(io::Error::new(io::ErrorKind::InvalidData, "unexpected ping reply"))
    }
}

#[cfg(not(windows))]
pub fn client_ping() -> io::Result<()> {
    Err(io::Error::new(io::ErrorKind::Unsupported, "Windows only"))
}

/// Ask the service to rebuild every volume from a fresh MFT scan (one volume at a time).
#[cfg(windows)]
pub fn client_rescan() -> io::Result<()> {
    let mut f = win_pipe::open_client_pipe()?;
    write_frame(&mut f, MSG_RESCAN_REQ, 0, 3, &[])?;
    let (hdr, _) = read_frame(&mut f, MAX_RESP_BYTES)?;
    if hdr.msg_type == MSG_PONG {
        Ok(())
    } else {
        Err(io::Error::new(io::ErrorKind::InvalidData, "unexpected rescan reply"))
    }
}

#[cfg(not(windows))]
pub fn client_rescan() -> io::Result<()> {
    Err(io::Error::new(io::ErrorKind::Unsupported, "Windows only"))
}

#[cfg(windows)]
pub fn client_status() -> io::Result<StatusResp> {
    let mut f = win_pipe::open_client_pipe()?;
    write_frame(&mut f, MSG_STATUS_REQ, 0, 2, &[])?;
    let (hdr, body) = read_frame(&mut f, MAX_RESP_BYTES)?;
    if hdr.msg_type != MSG_STATUS_RESP {
        return Err(io::Error::new(io::ErrorKind::InvalidData, "unexpected status reply"));
    }
    StatusResp::decode(&body)
}

#[cfg(not(windows))]
pub fn client_status() -> io::Result<StatusResp> {
    Err(io::Error::new(io::ErrorKind::Unsupported, "Windows only"))
}

#[cfg(windows)]
pub fn client_query(
    query: &str,
    sort_field: SortField,
    sort_asc: bool,
    volume_mask: u32,
    limit: u32,
    offset: u32,
) -> io::Result<SearchResp> {
    let mut f = win_pipe::open_client_pipe()?;
    let req = SearchReq {
        query: query.to_string(),
        limit,
        offset,
        volume_mask,
        sort_field,
        sort_asc,
        flags: crate::protocol::SEARCH_PINYIN,
        list_id: 0,
        exclude: Vec::new(),
        min_seq: 0,
    };
    write_frame(&mut f, MSG_SEARCH_REQ, 0, 3, &req.encode())?;
    let (hdr, body) = read_frame(&mut f, MAX_RESP_BYTES)?;
    if hdr.msg_type != MSG_SEARCH_RESP {
        return Err(io::Error::new(io::ErrorKind::InvalidData, "unexpected search reply"));
    }
    SearchResp::decode(&body)
}

#[cfg(not(windows))]
pub fn client_query(
    _query: &str,
    _sort_field: SortField,
    _sort_asc: bool,
    _volume_mask: u32,
    _limit: u32,
    _offset: u32,
) -> io::Result<SearchResp> {
    Err(io::Error::new(io::ErrorKind::Unsupported, "Windows only"))
}

/// Runs `query`, then waits up to `timeout_ms` for a change to its results (CLI `--watch`).
#[cfg(windows)]
pub fn client_watch(query: &str, timeout_ms: u32) -> io::Result<(SearchResp, WatchResp)> {
    let mut f = win_pipe::open_client_pipe()?;
    let search = SearchReq {
        query: query.to_string(),
        limit: 5,
        offset: 0,
        volume_mask: 0,
        sort_field: SortField::Relevance,
        sort_asc: false,
        flags: crate::protocol::SEARCH_PINYIN,
        list_id: 0,
        exclude: Vec::new(),
        min_seq: 0,
    };
    write_frame(&mut f, MSG_SEARCH_REQ, 0, 1, &search.encode())?;
    let (hdr, body) = read_frame(&mut f, MAX_RESP_BYTES)?;
    if hdr.msg_type != MSG_SEARCH_RESP {
        return Err(io::Error::new(io::ErrorKind::InvalidData, "unexpected search reply"));
    }
    let first = SearchResp::decode(&body)?;
    let req = WatchReq { since: first.change_seq, timeout_ms, search };
    write_frame(&mut f, MSG_WATCH_REQ, 0, 2, &req.encode())?;
    let (hdr, body) = read_frame(&mut f, MAX_RESP_BYTES)?;
    if hdr.msg_type != MSG_WATCH_RESP {
        return Err(io::Error::new(io::ErrorKind::InvalidData, "unexpected watch reply"));
    }
    Ok((first, WatchResp::decode(&body)?))
}

#[cfg(not(windows))]
pub fn client_watch(_query: &str, _timeout_ms: u32) -> io::Result<(SearchResp, WatchResp)> {
    Err(io::Error::new(io::ErrorKind::Unsupported, "Windows only"))
}

#[cfg(windows)]
#[allow(dead_code)]
pub fn client_search(query: &str, limit: u32) -> io::Result<SearchResp> {
    let mut f = win_pipe::open_client_pipe()?;
    let req = SearchReq {
        query: query.to_string(),
        limit,
        offset: 0,
        volume_mask: 0,
        sort_field: SortField::Relevance,
        sort_asc: false,
        flags: crate::protocol::SEARCH_PINYIN,
        list_id: 0,
        exclude: Vec::new(),
        min_seq: 0,
    };
    write_frame(&mut f, MSG_SEARCH_REQ, 0, 3, &req.encode())?;
    let (hdr, body) = read_frame(&mut f, MAX_RESP_BYTES)?;
    if hdr.msg_type != MSG_SEARCH_RESP {
        return Err(io::Error::new(io::ErrorKind::InvalidData, "unexpected search reply"));
    }
    SearchResp::decode(&body)
}

#[cfg(not(windows))]
pub fn client_search(_query: &str, _limit: u32) -> io::Result<SearchResp> {
    Err(io::Error::new(io::ErrorKind::Unsupported, "Windows only"))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn cancel_registry_cancels_across_connections() {
        let reg = CancelRegistry::new();
        let tok = reg.register(4242, 99);
        assert!(!tok.load(Ordering::Relaxed));
        assert!(!reg.cancel(9999, 99));
        assert!(!tok.load(Ordering::Relaxed));
        assert!(reg.cancel(4242, 99));
        assert!(tok.load(Ordering::Relaxed));
        reg.unregister(4242, 99);
        assert!(!reg.cancel(4242, 99));
    }

    #[test]
    fn client_filename_policy_blocks_test_exe_in_release() {
        assert!(is_allowed_client_filename("snipglyph.exe", false));
        assert!(is_allowed_client_filename("snipglyph-idx.exe", false));
        assert!(is_allowed_client_filename("snipglyph-v0.4.0-windows-amd64.exe", false));
        assert!(!is_allowed_client_filename("evil.test.exe", false));
        assert!(!is_allowed_client_filename("cmd.exe", false));
        assert!(is_allowed_client_filename("filesearch.test.exe", true));
    }
}
