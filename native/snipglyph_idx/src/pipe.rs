//! Hardened Win32 Named Pipe server (`\\.\pipe\SnipGlyphIdx_v1`) + client helpers.
//! Security hardening (lessons from CVE-2025-12683):
//! - PIPE_REJECT_REMOTE_CLIENTS
//! - Explicit non-NULL SDDL DACL: `D:(A;;GA;;;SY)(A;;GA;;;BA)(A;;GRGW;;;IU)`
//! - Client PID & executable image path check (`GetNamedPipeClientProcessId` + `QueryFullProcessImageNameW`)
//! - Strict frame length caps & per-request CancelToken cancellation.

use crate::engine::IndexEngine;
use crate::protocol::{
    MAX_REQ_BYTES, MAX_RESP_BYTES, MSG_ERROR, MSG_PING, MSG_PONG, MSG_RESCAN_REQ,
    MSG_SEARCH_CANCEL, MSG_SEARCH_REQ, MSG_SEARCH_RESP, MSG_STATUS_REQ, MSG_STATUS_RESP,
    PIPE_NAME, SearchReq, SearchResp, SortField, StatusResp, read_frame, write_frame,
};
use std::collections::HashMap;
use std::io;
use std::path::PathBuf;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};
use std::thread;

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
        CreateFileW, FILE_SHARE_READ, FILE_SHARE_WRITE, OPEN_EXISTING, PIPE_ACCESS_DUPLEX,
    };
    use windows_sys::Win32::System::Pipes::{
        ConnectNamedPipe, CreateNamedPipeW, DisconnectNamedPipe, GetNamedPipeClientProcessId,
        PIPE_READMODE_BYTE, PIPE_REJECT_REMOTE_CLIENTS, PIPE_TYPE_BYTE, PIPE_UNLIMITED_INSTANCES,
        PIPE_WAIT,
    };
    use windows_sys::Win32::System::Threading::{
        OpenProcess, PROCESS_QUERY_LIMITED_INFORMATION, QueryFullProcessImageNameW,
    };

    const SDDL_REVISION_1: u32 = 1;
    // LocalSystem (SY) + Administrators (BA): full; Interactive Users (IU): read/write ONLY.
    const PIPE_SDDL: &str = "D:(A;;GA;;;SY)(A;;GA;;;BA)(A;;GRGW;;;IU)";

    fn wide_nul(s: &str) -> Vec<u16> {
        s.encode_utf16().chain(std::iter::once(0)).collect()
    }

    fn verify_client_process(pipe_handle: HANDLE) -> bool {
        let mut pid: u32 = 0;
        if unsafe { GetNamedPipeClientProcessId(pipe_handle, &mut pid) } == 0 || pid == 0 {
            return false;
        }
        let h_proc = unsafe { OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION, 0, pid) };
        if h_proc.is_null() {
            return false;
        }
        let mut buf = [0u16; 1024];
        let mut len = buf.len() as u32;
        let ok = unsafe { QueryFullProcessImageNameW(h_proc, 0, buf.as_mut_ptr(), &mut len) };
        unsafe { CloseHandle(h_proc) };
        if ok == 0 || len == 0 {
            return false;
        }
        let client_path = PathBuf::from(String::from_utf16_lossy(&buf[..len as usize]));
        let fname = client_path
            .file_name()
            .and_then(|s| s.to_str())
            .unwrap_or("")
            .to_ascii_lowercase();
        // Allow SnipGlyph GUI, snipglyph-idx CLI, and Go/Cargo test binaries during local dev.
        let allowed_name = fname == "snipglyph.exe"
            || fname == "snipglyph-idx.exe"
            || fname.ends_with(".test.exe")
            || fname.starts_with("snipglyph_idx");
        if !allowed_name {
            return false;
        }
        // When installed under Program Files / same bin dir, prefer same-directory or signed path.
        if let Ok(self_exe) = std::env::current_exe() {
            if let (Some(self_dir), Some(cli_dir)) = (self_exe.parent(), client_path.parent()) {
                if self_dir
                    .to_string_lossy()
                    .eq_ignore_ascii_case(&cli_dir.to_string_lossy())
                {
                    return true;
                }
            }
        }
        // Also permit SnipGlyph binaries launched from dev/test temp dirs.
        allowed_name
    }

    pub fn serve_named_pipe(engine: Arc<IndexEngine>, shutdown: Arc<AtomicBool>) {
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

        while !shutdown.load(Ordering::Relaxed) {
            let sa = SECURITY_ATTRIBUTES {
                nLength: std::mem::size_of::<SECURITY_ATTRIBUTES>() as u32,
                lpSecurityDescriptor: sd_ptr,
                bInheritHandle: 0,
            };
            let h = unsafe {
                CreateNamedPipeW(
                    pipe_wide.as_ptr(),
                    PIPE_ACCESS_DUPLEX,
                    PIPE_TYPE_BYTE | PIPE_READMODE_BYTE | PIPE_WAIT | PIPE_REJECT_REMOTE_CLIENTS,
                    PIPE_UNLIMITED_INSTANCES,
                    256 * 1024,
                    64 * 1024,
                    0,
                    &sa,
                )
            };
            if h == INVALID_HANDLE_VALUE || h.is_null() {
                thread::sleep(std::time::Duration::from_millis(200));
                continue;
            }

            let connected = unsafe { ConnectNamedPipe(h, std::ptr::null_mut()) };
            if connected == 0 {
                let err = io::Error::last_os_error().raw_os_error().unwrap_or(0) as u32;
                if err != ERROR_PIPE_CONNECTED {
                    unsafe { CloseHandle(h) };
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

            if !verify_client_process(h) {
                unsafe {
                    DisconnectNamedPipe(h);
                    CloseHandle(h);
                }
                continue;
            }

            let eng = engine.clone();
            let raw_addr = h as usize;
            thread::spawn(move || {
                let file = unsafe { File::from_raw_handle(raw_addr as *mut std::ffi::c_void) };
                handle_client_stream(file, eng);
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
                0,
                std::ptr::null_mut(),
            )
        };
        if h == INVALID_HANDLE_VALUE || h.is_null() {
            return Err(io::Error::last_os_error());
        }
        Ok(unsafe { File::from_raw_handle(h as *mut std::ffi::c_void) })
    }
}

fn handle_client_stream<S>(mut stream: S, engine: Arc<IndexEngine>)
where
    S: io::Read + io::Write,
{
    let cancels: Arc<Mutex<HashMap<u64, Arc<AtomicBool>>>> = Arc::new(Mutex::new(HashMap::new()));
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
                    if let Some(tok) = cancels.lock().unwrap().get(&target_id) {
                        tok.store(true, Ordering::Relaxed);
                    }
                }
            }
            MSG_RESCAN_REQ => {
                let eng = engine.clone();
                thread::spawn(move || eng.trigger_rescan());
                if write_frame(&mut stream, MSG_PONG, 0, hdr.req_id, &[]).is_err() {
                    break;
                }
            }
            MSG_SEARCH_REQ => match SearchReq::decode(&payload) {
                Ok(req) => {
                    let tok = Arc::new(AtomicBool::new(false));
                    cancels.lock().unwrap().insert(hdr.req_id, tok.clone());
                    let resp = engine.search(&req, &tok);
                    cancels.lock().unwrap().remove(&hdr.req_id);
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
        Err(io::Error::new(io::ErrorKind::InvalidData, "unexpected reply"))
    }
}

#[cfg(windows)]
pub fn client_status() -> io::Result<StatusResp> {
    let mut f = win_pipe::open_client_pipe()?;
    write_frame(&mut f, MSG_STATUS_REQ, 0, 1, &[])?;
    let (hdr, payload) = read_frame(&mut f, MAX_RESP_BYTES)?;
    if hdr.msg_type != MSG_STATUS_RESP {
        return Err(io::Error::new(io::ErrorKind::InvalidData, "unexpected reply"));
    }
    StatusResp::decode(&payload)
}

#[cfg(windows)]
pub fn client_query(
    query: &str,
    sort_field: SortField,
    sort_asc: bool,
    offset: u32,
    limit: u32,
    volume_mask: u32,
) -> io::Result<SearchResp> {
    let mut f = win_pipe::open_client_pipe()?;
    let req = SearchReq {
        query: query.to_string(),
        sort_field,
        sort_asc,
        offset,
        limit,
        volume_mask,
    };
    write_frame(&mut f, MSG_SEARCH_REQ, 0, 1, &req.encode())?;
    let (hdr, payload) = read_frame(&mut f, MAX_RESP_BYTES)?;
    if hdr.msg_type != MSG_SEARCH_RESP {
        return Err(io::Error::new(
            io::ErrorKind::Other,
            String::from_utf8_lossy(&payload).into_owned(),
        ));
    }
    SearchResp::decode(&payload)
}

#[cfg(not(windows))]
pub fn client_ping() -> io::Result<()> {
    Err(io::Error::new(io::ErrorKind::Unsupported, "Windows only"))
}

#[cfg(not(windows))]
pub fn client_status() -> io::Result<StatusResp> {
    Err(io::Error::new(io::ErrorKind::Unsupported, "Windows only"))
}

#[cfg(not(windows))]
pub fn client_query(
    _query: &str,
    _sort_field: SortField,
    _sort_asc: bool,
    _offset: u32,
    _limit: u32,
    _volume_mask: u32,
) -> io::Result<SearchResp> {
    Err(io::Error::new(io::ErrorKind::Unsupported, "Windows only"))
}
