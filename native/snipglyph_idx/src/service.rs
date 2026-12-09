//! Windows SCM Service wrapper (`SnipGlyphIndex`) with SERVICE_CONTROL_PRESHUTDOWN
//! so Windows waits cleanly while we flush the tail WAL + LastUsn (<10 ms) before power-off.

use std::io;

pub const SERVICE_NAME: &str = "SnipGlyphIndex";
pub const SERVICE_DISPLAY: &str = "SnipGlyph Fast File Index Service";

#[cfg(windows)]
mod win_svc {
    use super::*;
    use crate::engine::IndexEngine;
    use crate::pipe;
    use std::sync::atomic::{AtomicBool, Ordering};
    use std::sync::{Arc, OnceLock};
    use windows_sys::Win32::Foundation::{ERROR_SERVICE_DOES_NOT_EXIST, NO_ERROR};
    use windows_sys::Win32::System::Services::*;

    struct SvcContext {
        status_handle: SERVICE_STATUS_HANDLE,
        engine: Arc<IndexEngine>,
        shutdown: Arc<AtomicBool>,
    }

    unsafe impl Send for SvcContext {}
    unsafe impl Sync for SvcContext {}

    static CTX: OnceLock<SvcContext> = OnceLock::new();

    fn wide_nul(s: &str) -> Vec<u16> {
        s.encode_utf16().chain(std::iter::once(0)).collect()
    }

    fn set_status(handle: SERVICE_STATUS_HANDLE, state: u32, controls: u32, wait_hint: u32) {
        let ss = SERVICE_STATUS {
            dwServiceType: SERVICE_WIN32_OWN_PROCESS,
            dwCurrentState: state,
            dwControlsAccepted: controls,
            dwWin32ExitCode: NO_ERROR,
            dwServiceSpecificExitCode: 0,
            dwCheckPoint: 0,
            dwWaitHint: wait_hint,
        };
        unsafe {
            SetServiceStatus(handle, &ss);
        }
    }

    unsafe extern "system" fn ctrl_handler(
        control: u32,
        _event_type: u32,
        _event_data: *mut std::ffi::c_void,
        _context: *mut std::ffi::c_void,
    ) -> u32 {
        match control {
            SERVICE_CONTROL_STOP | SERVICE_CONTROL_SHUTDOWN | SERVICE_CONTROL_PRESHUTDOWN => {
                if let Some(ctx) = CTX.get() {
                    set_status(ctx.status_handle, SERVICE_STOP_PENDING, 0, 5000);
                    ctx.shutdown.store(true, Ordering::SeqCst);
                    ctx.engine.flush_and_shutdown();
                    // Wake blocking ConnectNamedPipe via a dummy self-ping.
                    let _ = pipe::client_ping();
                }
                NO_ERROR
            }
            SERVICE_CONTROL_INTERROGATE => NO_ERROR,
            _ => NO_ERROR,
        }
    }

    unsafe extern "system" fn service_main(_argc: u32, _argv: *mut *mut u16) {
        let name = wide_nul(SERVICE_NAME);
        let handle = unsafe {
            RegisterServiceCtrlHandlerExW(name.as_ptr(), Some(ctrl_handler), std::ptr::null_mut())
        };
        if handle.is_null() {
            return;
        }
        set_status(handle, SERVICE_START_PENDING, 0, 3000);

        let engine = IndexEngine::new(IndexEngine::default_data_dir());
        let shutdown = Arc::new(AtomicBool::new(false));
        let _ = CTX.set(SvcContext {
            status_handle: handle,
            engine: engine.clone(),
            shutdown: shutdown.clone(),
        });

        // Warm-load generational mmap snapshots (<100 ms) before marking RUNNING.
        engine.start();

        set_status(
            handle,
            SERVICE_RUNNING,
            SERVICE_ACCEPT_STOP | SERVICE_ACCEPT_SHUTDOWN | SERVICE_ACCEPT_PRESHUTDOWN,
            0,
        );

        pipe::serve_named_pipe(engine.clone(), shutdown);

        engine.flush_and_shutdown();
        set_status(handle, SERVICE_STOPPED, 0, 0);
    }

    pub fn run_service() -> io::Result<()> {
        let mut name = wide_nul(SERVICE_NAME);
        let table = [
            SERVICE_TABLE_ENTRYW {
                lpServiceName: name.as_mut_ptr(),
                lpServiceProc: Some(service_main),
            },
            SERVICE_TABLE_ENTRYW {
                lpServiceName: std::ptr::null_mut(),
                lpServiceProc: None,
            },
        ];
        let ok = unsafe { StartServiceCtrlDispatcherW(table.as_ptr()) };
        if ok == 0 {
            return Err(io::Error::last_os_error());
        }
        Ok(())
    }

    /// Stage `snipglyph-idx.exe` into `%ProgramFiles%\SnipGlyph\snipglyph-idx.exe`
    /// (Admin-only write ACL) so a LocalSystem service never executes from a user-writable
    /// portable directory (prevents CWE-427/732 privilege escalation).
    fn stage_protected_service_binary() -> io::Result<std::path::PathBuf> {
        let src = std::env::current_exe()?;
        let pf = std::env::var("ProgramFiles")
            .ok()
            .filter(|s| !s.is_empty())
            .unwrap_or_else(|| r"C:\Program Files".to_string());
        let dst_dir = std::path::PathBuf::from(pf).join("SnipGlyph");
        std::fs::create_dir_all(&dst_dir)?;
        let dst = dst_dir.join("snipglyph-idx.exe");

        if src
            .to_string_lossy()
            .eq_ignore_ascii_case(&dst.to_string_lossy())
        {
            return Ok(dst);
        }
        let tmp = dst_dir.join("snipglyph-idx.new.exe");
        std::fs::copy(&src, &tmp)?;
        if std::fs::rename(&tmp, &dst).is_err() {
            let _ = std::fs::remove_file(&dst);
            std::fs::rename(&tmp, &dst)?;
        }
        Ok(dst)
    }

    pub fn install_service() -> io::Result<()> {
        let name_wide = wide_nul(SERVICE_NAME);
        let disp_wide = wide_nul(SERVICE_DISPLAY);
        let desc_wide = wide_nul(
            "Maintains an ultra-low-overhead NTFS MFT/USN file index for SnipGlyph instant search.",
        );

        let scm = unsafe { OpenSCManagerW(std::ptr::null(), std::ptr::null(), SC_MANAGER_ALL_ACCESS) };
        if scm.is_null() {
            return Err(io::Error::last_os_error());
        }

        // Open existing service and stop it BEFORE replacing the protected Program Files binary.
        let mut svc = unsafe { OpenServiceW(scm, name_wide.as_ptr(), SERVICE_ALL_ACCESS) };
        if !svc.is_null() {
            unsafe {
                let mut st: SERVICE_STATUS = std::mem::zeroed();
                let _ = ControlService(svc, SERVICE_CONTROL_STOP, &mut st);
                for _ in 0..50 {
                    if QueryServiceStatus(svc, &mut st) != 0 && st.dwCurrentState == SERVICE_STOPPED {
                        break;
                    }
                    std::thread::sleep(std::time::Duration::from_millis(100));
                }
            }
        }

        let installed_exe = match stage_protected_service_binary() {
            Ok(p) => p,
            Err(e) => {
                unsafe {
                    if !svc.is_null() {
                        CloseServiceHandle(svc);
                    }
                    CloseServiceHandle(scm);
                }
                return Err(e);
            }
        };
        let bin_path = format!("\"{}\" --service", installed_exe.display());
        let bin_wide = wide_nul(&bin_path);

        if svc.is_null() {
            svc = unsafe {
                CreateServiceW(
                    scm,
                    name_wide.as_ptr(),
                    disp_wide.as_ptr(),
                    SERVICE_ALL_ACCESS,
                    SERVICE_WIN32_OWN_PROCESS,
                    SERVICE_AUTO_START,
                    SERVICE_ERROR_NORMAL,
                    bin_wide.as_ptr(),
                    std::ptr::null(),
                    std::ptr::null_mut(),
                    std::ptr::null(),
                    std::ptr::null(), // LocalSystem
                    std::ptr::null(),
                )
            };
        } else {
            unsafe {
                ChangeServiceConfigW(
                    svc,
                    SERVICE_WIN32_OWN_PROCESS,
                    SERVICE_AUTO_START,
                    SERVICE_ERROR_NORMAL,
                    bin_wide.as_ptr(),
                    std::ptr::null(),
                    std::ptr::null_mut(),
                    std::ptr::null(),
                    std::ptr::null(),
                    std::ptr::null(),
                    disp_wide.as_ptr(),
                );
            }
        }
        if svc.is_null() {
            let err = io::Error::last_os_error();
            unsafe { CloseServiceHandle(scm) };
            return Err(err);
        }

        // Configure description and 10s preshutdown timeout for guaranteed tail WAL flush.
        let mut sd = SERVICE_DESCRIPTIONW {
            lpDescription: desc_wide.as_ptr() as *mut u16,
        };
        let mut ps = SERVICE_PRESHUTDOWN_INFO {
            dwPreshutdownTimeout: 10_000,
        };
        unsafe {
            ChangeServiceConfig2W(svc, SERVICE_CONFIG_DESCRIPTION, &mut sd as *mut _ as *mut _);
            ChangeServiceConfig2W(svc, SERVICE_CONFIG_PRESHUTDOWN_INFO, &mut ps as *mut _ as *mut _);
            let _ = StartServiceW(svc, 0, std::ptr::null());
            CloseServiceHandle(svc);
            CloseServiceHandle(scm);
        }
        Ok(())
    }

    pub fn uninstall_service() -> io::Result<()> {
        let name_wide = wide_nul(SERVICE_NAME);
        let scm = unsafe { OpenSCManagerW(std::ptr::null(), std::ptr::null(), SC_MANAGER_ALL_ACCESS) };
        if scm.is_null() {
            return Err(io::Error::last_os_error());
        }
        let svc = unsafe { OpenServiceW(scm, name_wide.as_ptr(), SERVICE_ALL_ACCESS) };
        if svc.is_null() {
            let err = io::Error::last_os_error();
            unsafe { CloseServiceHandle(scm) };
            if err.raw_os_error() == Some(ERROR_SERVICE_DOES_NOT_EXIST as i32) {
                return Ok(());
            }
            return Err(err);
        }
        let mut ss: SERVICE_STATUS = unsafe { std::mem::zeroed() };
        unsafe {
            let _ = ControlService(svc, SERVICE_CONTROL_STOP, &mut ss);
            let ok = DeleteService(svc);
            CloseServiceHandle(svc);
            CloseServiceHandle(scm);
            if ok == 0 {
                return Err(io::Error::last_os_error());
            }
        }
        Ok(())
    }
}

#[cfg(windows)]
pub fn run_service() -> io::Result<()> {
    win_svc::run_service()
}

#[cfg(windows)]
pub fn install_service() -> io::Result<()> {
    win_svc::install_service()
}

#[cfg(windows)]
pub fn uninstall_service() -> io::Result<()> {
    win_svc::uninstall_service()
}

#[cfg(not(windows))]
pub fn run_service() -> io::Result<()> {
    Err(io::Error::new(io::ErrorKind::Unsupported, "Windows only"))
}

#[cfg(not(windows))]
pub fn install_service() -> io::Result<()> {
    Err(io::Error::new(io::ErrorKind::Unsupported, "Windows only"))
}

#[cfg(not(windows))]
pub fn uninstall_service() -> io::Result<()> {
    Err(io::Error::new(io::ErrorKind::Unsupported, "Windows only"))
}
