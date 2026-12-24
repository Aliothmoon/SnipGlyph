#![cfg_attr(all(not(test), windows), windows_subsystem = "windows")]

mod access;
mod engine;
mod folders;
mod mft;
#[allow(dead_code)] // the free functions and span API are exercised by its tests only
mod pinyin;
mod pipe;
mod protocol;
mod query;
mod service;
mod snapshot;
mod usn;
mod walk;

use engine::IndexEngine;
use protocol::{SortField, SyncState};
use std::env;
use std::path::PathBuf;
use std::process::ExitCode;

#[cfg(windows)]
fn attach_parent_console() {
    use windows_sys::Win32::System::Console::{ATTACH_PARENT_PROCESS, AttachConsole};
    unsafe {
        let _ = AttachConsole(ATTACH_PARENT_PROCESS);
    }
}

fn main() -> ExitCode {
    let args: Vec<String> = env::args().collect();
    let cmd = args.get(1).map(|s| s.as_str()).unwrap_or("--service");

    match cmd {
        "--service" => {
            if let Err(e) = service::run_service() {
                attach_parent_console();
                eprintln!("snipglyph-idx service error: {e}");
                return ExitCode::FAILURE;
            }
            ExitCode::SUCCESS
        }
        "--install" => {
            attach_parent_console();
            match service::install_service() {
                Ok(()) => {
                    println!("SnipGlyphIndex service installed and started.");
                    ExitCode::SUCCESS
                }
                Err(e) => {
                    eprintln!("install service failed: {e}");
                    ExitCode::FAILURE
                }
            }
        }
        "--uninstall" => {
            attach_parent_console();
            match service::uninstall_service() {
                Ok(()) => {
                    println!("SnipGlyphIndex service uninstalled.");
                    ExitCode::SUCCESS
                }
                Err(e) => {
                    eprintln!("uninstall service failed: {e}");
                    ExitCode::FAILURE
                }
            }
        }
        "--foreground" => {
            attach_parent_console();
            let dir = args
                .get(2)
                .map(PathBuf::from)
                .unwrap_or_else(IndexEngine::default_data_dir);
            let eng = IndexEngine::new(dir);
            eng.start();
            let st = eng.status();
            println!(
                "SnipGlyphIndex foreground ready in {} ms ({} entries across {} volumes)",
                st.boot_ready_ms,
                st.total_entries,
                st.volumes.len()
            );
            let shutdown = std::sync::Arc::new(std::sync::atomic::AtomicBool::new(false));
            pipe::serve_named_pipe(eng, shutdown);
            ExitCode::SUCCESS
        }
        "--query" => {
            attach_parent_console();
            let q = args.get(2).map(|s| s.as_str()).unwrap_or("");
            let limit: u32 = args.get(3).and_then(|s| s.parse().ok()).unwrap_or(20);
            let offset: u32 = args.get(4).and_then(|s| s.parse().ok()).unwrap_or(0);
            match pipe::client_query(q, SortField::Relevance, true, 0, limit, offset) {
                Ok(resp) => {
                    println!(
                        "hits={} elapsed={}us state={:?}",
                        resp.total_hits, resp.elapsed_us, resp.sync_state
                    );
                    for it in resp.items {
                        let sep = if it.dir_path.ends_with('\\') { "" } else { "\\" };
                        println!("{}{}{}\t({} B)", it.dir_path, sep, it.name, it.size);
                    }
                    ExitCode::SUCCESS
                }
                Err(e) => {
                    eprintln!("query failed: {e}");
                    ExitCode::FAILURE
                }
            }
        }
        "--watch" => {
            attach_parent_console();
            let q = args.get(2).map(|s| s.as_str()).unwrap_or("");
            let timeout: u32 = args.get(3).and_then(|s| s.parse().ok()).unwrap_or(30_000);
            let t0 = std::time::Instant::now();
            match pipe::client_watch(q, timeout) {
                Ok((first, w)) => {
                    println!(
                        "hits={} seq={} -> changed={} seq={} after {} ms",
                        first.total_hits,
                        first.change_seq,
                        w.changed,
                        w.seq,
                        t0.elapsed().as_millis()
                    );
                    ExitCode::SUCCESS
                }
                Err(e) => {
                    eprintln!("watch failed: {e}");
                    ExitCode::FAILURE
                }
            }
        }
        "--status" => {
            attach_parent_console();
            match pipe::client_status() {
                Ok(st) => {
                    println!(
                        "state={:?} total={} boot_ready_ms={}",
                        st.sync_state, st.total_entries, st.boot_ready_ms
                    );
                    for v in st.volumes {
                        let st_name = match v.sync_state {
                            SyncState::Building => "building",
                            SyncState::CatchingUp => "catching_up",
                            SyncState::InSync => "in_sync",
                            SyncState::Degraded => "degraded",
                        };
                        println!(
                            "  {}: {} entries={} unique={} delta={} gen={} usn={} snap={:.1} MiB",
                            v.letter as char,
                            st_name,
                            v.entries,
                            v.unique_names,
                            v.delta_count,
                            v.generation,
                            v.last_usn,
                            v.snap_bytes as f64 / (1024.0 * 1024.0)
                        );
                    }
                    ExitCode::SUCCESS
                }
                Err(e) => {
                    eprintln!("status failed: {e}");
                    ExitCode::FAILURE
                }
            }
        }
        "--rescan" => {
            attach_parent_console();
            match pipe::client_rescan() {
                Ok(()) => {
                    println!("rescan requested");
                    ExitCode::SUCCESS
                }
                Err(e) => {
                    eprintln!("rescan failed: {e}");
                    ExitCode::FAILURE
                }
            }
        }
        "--ping" => {
            attach_parent_console();
            match pipe::client_ping() {
                Ok(()) => {
                    println!("pong");
                    ExitCode::SUCCESS
                }
                Err(e) => {
                    eprintln!("ping failed: {e}");
                    ExitCode::FAILURE
                }
            }
        }
        _ => {
            attach_parent_console();
            eprintln!("Usage: snipglyph-idx [--service|--install|--uninstall|--foreground [dir]|--query <q> [limit] [offset]|--status|--rescan|--ping]");
            ExitCode::FAILURE
        }
    }
}
