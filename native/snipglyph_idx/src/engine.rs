//! Multi-volume index lifecycle coordinator:
//! - Warm boot: generational mmap + PrefetchVirtualMemory + WAL replay -> query-ready in <50-120ms
//! - Async USN catch-up (Stale-While-Revalidating) + live blocking tailing
//! - Periodic WAL flush + background compaction + SERVICE_CONTROL_PRESHUTDOWN fast tail flush.

use crate::mft::{self, NtfsVolumeInfo};
use crate::protocol::{SearchHit, SearchReq, SearchResp, SortField, StatusResp, SyncState, VolumeStatus};
use crate::query::{parse_query, search_volume, sort_hits};
use crate::snapshot::{
    DeltaOverlay, SnapshotView, WalRecord, read_current_generation, snap_path, wal_path,
    write_current_generation, write_snapshot,
};
use crate::usn::{self, UsnAction, UsnError};
use std::collections::HashMap;
use std::fs;
use std::io;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, AtomicU32, Ordering};
use std::sync::{Arc, Mutex, RwLock};
use std::thread;
use rayon::prelude::*;
use std::time::{Duration, Instant};

const COMPACT_DELTA_THRESHOLD: usize = 50_000;
const WAL_FLUSH_INTERVAL: Duration = Duration::from_secs(300);

struct LiveVolume {
    letter: u8,
    info: NtfsVolumeInfo,
    snap: Arc<SnapshotView>,
    overlay: RwLock<DeltaOverlay>,
    sync_state: Mutex<SyncState>,
    last_wal_flush: Mutex<Instant>,
}

pub struct IndexEngine {
    data_dir: PathBuf,
    volumes: RwLock<HashMap<u8, Arc<LiveVolume>>>,
    shutdown: Arc<AtomicBool>,
    boot_ready_ms: AtomicU32,
}

impl IndexEngine {
    pub fn new(data_dir: PathBuf) -> Arc<Self> {
        let _ = fs::create_dir_all(&data_dir);
        Arc::new(Self {
            data_dir,
            volumes: RwLock::new(HashMap::new()),
            shutdown: Arc::new(AtomicBool::new(false)),
            boot_ready_ms: AtomicU32::new(0),
        })
    }

    pub fn start(self: &Arc<Self>) {
        let t0 = Instant::now();
        let drives = mft::enumerate_fixed_ntfs_drives();

        // Phase 1 (Synchronous fast path): warm-load every existing generational mmap snapshot
        // so queries become available immediately (~25-60 ms total on NVMe).
        let mut need_cold: Vec<(u8, NtfsVolumeInfo)> = Vec::new();
        let mut loaded_warm: Vec<Arc<LiveVolume>> = Vec::new();

        for letter in drives {
            let Ok(info) = mft::query_ntfs_volume_info(letter) else {
                continue;
            };
            if let Some(lv) = self.try_warm_load_volume(letter, info) {
                self.volumes.write().unwrap().insert(letter, lv.clone());
                loaded_warm.push(lv);
            } else {
                need_cold.push((letter, info));
            }
        }
        self.boot_ready_ms
            .store(t0.elapsed().as_millis() as u32, Ordering::Relaxed);

        // Phase 2: Spawn async USN catch-up + live tailer for each warm-loaded volume.
        for lv in loaded_warm {
            let eng = self.clone();
            thread::spawn(move || eng.run_volume_usn_loop(lv));
        }

        // Phase 3: Spawn background cold MFT builds for volumes without a valid snapshot.
        for (letter, info) in need_cold {
            let eng = self.clone();
            thread::spawn(move || {
                if let Ok(lv) = eng.cold_build_volume(letter, info, 1) {
                    eng.volumes.write().unwrap().insert(letter, lv.clone());
                    eng.run_volume_usn_loop(lv);
                }
            });
        }

        // Trim process working set gently after initial load stabilizes.
        #[cfg(windows)]
        {
            let shutdown = self.shutdown.clone();
            thread::spawn(move || {
                for _ in 0..30 {
                    if shutdown.load(Ordering::Relaxed) {
                        return;
                    }
                    thread::sleep(Duration::from_secs(1));
                }
                trim_working_set();
            });
        }
    }

    fn try_warm_load_volume(&self, letter: u8, info: NtfsVolumeInfo) -> Option<Arc<LiveVolume>> {
        let generation = read_current_generation(&self.data_dir, letter)?;
        let sp = snap_path(&self.data_dir, letter, generation);
        let snap = Arc::new(SnapshotView::open(sp, generation).ok()?);
        if snap.header.volume_serial != info.volume_serial {
            return None;
        }
        let mut ov = DeltaOverlay::new(snap.entry_count(), snap.header.base_usn);
        let wp = wal_path(&self.data_dir, letter, generation);
        let _ = ov.replay_wal(&snap, &wp);

        Some(Arc::new(LiveVolume {
            letter,
            info,
            snap,
            overlay: RwLock::new(ov),
            sync_state: Mutex::new(SyncState::CatchingUp),
            last_wal_flush: Mutex::new(Instant::now()),
        }))
    }

    fn cold_build_volume(
        &self,
        letter: u8,
        info: NtfsVolumeInfo,
        generation: u64,
    ) -> io::Result<Arc<LiveVolume>> {
        // CRITICAL INVARIANT: lock USN anchor BEFORE reading raw $MFT!
        let journal = usn::ensure_and_query_journal(letter)?;
        let entries = mft::scan_mft_volume(letter, &info)?;
        let sp = snap_path(&self.data_dir, letter, generation);
        write_snapshot(
            &sp,
            letter,
            info.volume_serial,
            journal.journal_id,
            journal.next_usn,
            &entries,
        )?;
        write_current_generation(&self.data_dir, letter, generation)?;
        let snap = Arc::new(SnapshotView::open(sp, generation)?);
        let ov = DeltaOverlay::new(snap.entry_count(), journal.next_usn);
        Ok(Arc::new(LiveVolume {
            letter,
            info,
            snap,
            overlay: RwLock::new(ov),
            sync_state: Mutex::new(SyncState::CatchingUp),
            last_wal_flush: Mutex::new(Instant::now()),
        }))
    }

    fn run_volume_usn_loop(self: Arc<Self>, mut lv: Arc<LiveVolume>) {
        let letter = lv.letter;
        while !self.shutdown.load(Ordering::Relaxed) {
            let journal = match usn::ensure_and_query_journal(letter) {
                Ok(j) => j,
                Err(_) => {
                    *lv.sync_state.lock().unwrap() = SyncState::Degraded;
                    thread::sleep(Duration::from_secs(5));
                    continue;
                }
            };

            let journal_mismatch = journal.journal_id != lv.snap.header.usn_journal_id;
            let cur_usn = lv.overlay.read().unwrap().last_usn;
            let wrapped = cur_usn < journal.first_usn;

            if journal_mismatch || wrapped {
                *lv.sync_state.lock().unwrap() = SyncState::Building;
                let next_gen = lv.snap.generation + 1;
                if let Ok(new_lv) = self.cold_build_volume(letter, lv.info, next_gen) {
                    let old_gen = lv.snap.generation;
                    self.volumes.write().unwrap().insert(letter, new_lv.clone());
                    lv = new_lv;
                    self.cleanup_old_generation(letter, old_gen);
                } else {
                    *lv.sync_state.lock().unwrap() = SyncState::Degraded;
                    thread::sleep(Duration::from_secs(10));
                    continue;
                }
            }

            let Ok(vol_handle) = usn::open_volume_read_handle(letter) else {
                *lv.sync_state.lock().unwrap() = SyncState::Degraded;
                thread::sleep(Duration::from_secs(5));
                continue;
            };

            let mut start_usn = lv.overlay.read().unwrap().last_usn;
            let mut caught_up = false;

            while !self.shutdown.load(Ordering::Relaxed) {
                // Non-blocking drain during CatchingUp; once InSync, kernel blocks for 1s max.
                let wait_bytes = if caught_up { 1 } else { 0 };
                match usn::read_usn_batch(vol_handle, journal.journal_id, start_usn, wait_bytes) {
                    Ok((next_usn, events)) => {
                        let had_events = !events.is_empty();
                        let mut need_size_refresh: Vec<u64> = Vec::new();
                        if had_events || next_usn > start_usn {
                            let mut ov = lv.overlay.write().unwrap();
                            for ev in events {
                                match ev.action {
                                    UsnAction::Upsert { parent_frn, name, flags } => {
                                        let is_dir = (flags & crate::snapshot::FLAG_IS_DIR) != 0;
                                        if !is_dir {
                                            need_size_refresh.push(ev.frn);
                                        }
                                        ov.apply_record(
                                            &lv.snap,
                                            WalRecord::Upsert {
                                                frn: ev.frn,
                                                parent_frn,
                                                size: 0,
                                                mtime: ev.mtime,
                                                flags,
                                                name,
                                            },
                                            true,
                                        );
                                    }
                                    UsnAction::Delete => {
                                        ov.apply_record(
                                            &lv.snap,
                                            WalRecord::Delete { frn: ev.frn },
                                            true,
                                        );
                                    }
                                    UsnAction::MetaDirty => {
                                        need_size_refresh.push(ev.frn);
                                    }
                                }
                            }
                            if next_usn > ov.last_usn {
                                ov.apply_record(
                                    &lv.snap,
                                    WalRecord::Checkpoint { last_usn: next_usn },
                                    had_events,
                                );
                            }
                            start_usn = next_usn;
                        }

                        // Refresh file sizes/mtimes outside the overlay write lock.
                        if !need_size_refresh.is_empty() {
                            need_size_refresh.sort_unstable();
                            need_size_refresh.dedup();
                            let updates: Vec<(u64, u64, u32, u8)> = need_size_refresh
                                .into_iter()
                                .filter_map(|frn| {
                                    usn::query_file_meta_by_id(vol_handle, frn)
                                        .map(|(sz, mt, fl)| (frn, sz, mt, fl))
                                })
                                .collect();
                            if !updates.is_empty() {
                                let mut ov = lv.overlay.write().unwrap();
                                for (frn, size, mtime, flags) in updates {
                                    ov.apply_record(
                                        &lv.snap,
                                        WalRecord::MetaUpdate {
                                            frn,
                                            size,
                                            mtime,
                                            flags,
                                        },
                                        true,
                                    );
                                }
                            }
                        }

                        if !caught_up && !had_events {
                            caught_up = true;
                            *lv.sync_state.lock().unwrap() = SyncState::InSync;
                        }

                        // Periodic WAL flush (every 5 minutes when dirty) + compaction check.
                        self.maybe_flush_or_compact(&mut lv);

                        if caught_up && !had_events {
                            // Kernel timed out or returned empty; sleep briefly before next check.
                            thread::sleep(Duration::from_millis(250));
                        }
                    }
                    Err(UsnError::NeedRescan) => {
                        usn::close_handle(vol_handle);
                        *lv.sync_state.lock().unwrap() = SyncState::Building;
                        let next_gen = lv.snap.generation + 1;
                        if let Ok(new_lv) = self.cold_build_volume(letter, lv.info, next_gen) {
                            let old_gen = lv.snap.generation;
                            self.volumes.write().unwrap().insert(letter, new_lv.clone());
                            lv = new_lv;
                            self.cleanup_old_generation(letter, old_gen);
                        }
                        break;
                    }
                    Err(UsnError::Io(_)) => {
                        usn::close_handle(vol_handle);
                        thread::sleep(Duration::from_secs(2));
                        break;
                    }
                }
            }
            usn::close_handle(vol_handle);
        }
    }

    fn maybe_flush_or_compact(&self, lv: &mut Arc<LiveVolume>) {
        let should_flush = {
            let last = lv.last_wal_flush.lock().unwrap();
            last.elapsed() >= WAL_FLUSH_INTERVAL
        };
        if !should_flush {
            return;
        }
        let wp = wal_path(&self.data_dir, lv.letter, lv.snap.generation);
        let delta_len = {
            let mut ov = lv.overlay.write().unwrap();
            let _ = ov.flush_wal(&wp);
            ov.added.len()
        };
        *lv.last_wal_flush.lock().unwrap() = Instant::now();

        if delta_len >= COMPACT_DELTA_THRESHOLD {
            let (merged, last_usn) = {
                let ov = lv.overlay.read().unwrap();
                (ov.materialize_merged(&lv.snap), ov.last_usn)
            };
            let next_gen = lv.snap.generation + 1;
            let sp = snap_path(&self.data_dir, lv.letter, next_gen);
            if write_snapshot(
                &sp,
                lv.letter,
                lv.info.volume_serial,
                lv.snap.header.usn_journal_id,
                last_usn,
                &merged,
            )
            .is_ok()
            {
                if write_current_generation(&self.data_dir, lv.letter, next_gen).is_ok() {
                    if let Ok(new_snap) = SnapshotView::open(sp, next_gen) {
                        let old_gen = lv.snap.generation;
                        let new_lv = Arc::new(LiveVolume {
                            letter: lv.letter,
                            info: lv.info,
                            snap: Arc::new(new_snap),
                            overlay: RwLock::new(DeltaOverlay::new(merged.len(), last_usn)),
                            sync_state: Mutex::new(SyncState::InSync),
                            last_wal_flush: Mutex::new(Instant::now()),
                        });
                        self.volumes
                            .write()
                            .unwrap()
                            .insert(lv.letter, new_lv.clone());
                        *lv = new_lv;
                        self.cleanup_old_generation(lv.letter, old_gen);
                    }
                }
            }
        }
    }

    fn cleanup_old_generation(&self, letter: u8, old_gen: u64) {
        let _ = fs::remove_file(snap_path(&self.data_dir, letter, old_gen));
        let _ = fs::remove_file(wal_path(&self.data_dir, letter, old_gen));
    }

    /// Called by SERVICE_CONTROL_PRESHUTDOWN / STOP: flushes tail WAL + LastUsn in <10 ms.
    pub fn flush_and_shutdown(&self) {
        self.shutdown.store(true, Ordering::SeqCst);
        let vols: Vec<Arc<LiveVolume>> = self.volumes.read().unwrap().values().cloned().collect();
        for lv in vols {
            let wp = wal_path(&self.data_dir, lv.letter, lv.snap.generation);
            let mut ov = lv.overlay.write().unwrap();
            let usn = ov.last_usn;
            ov.pending_wal.push(WalRecord::Checkpoint { last_usn: usn });
            let _ = ov.flush_wal(&wp);
        }
    }

    pub fn trigger_rescan(&self) {
        let vols: Vec<(u8, NtfsVolumeInfo, u64)> = self
            .volumes
            .read()
            .unwrap()
            .values()
            .map(|lv| (lv.letter, lv.info, lv.snap.generation))
            .collect();
        for (letter, info, old_gen) in vols {
            if let Ok(new_lv) = self.cold_build_volume(letter, info, old_gen + 1) {
                self.volumes.write().unwrap().insert(letter, new_lv);
                self.cleanup_old_generation(letter, old_gen);
            }
        }
    }

    pub fn search(&self, req: &SearchReq, cancel: &AtomicBool) -> SearchResp {
        let t0 = Instant::now();
        let parsed = parse_query(&req.query);
        let effective_mask = match (req.volume_mask, parsed.volume_filter) {
            (0, None) => 0,
            (m, None) => m,
            (0, Some(v)) => v,
            (m, Some(v)) => m & v,
        };

        let mut vols: Vec<Arc<LiveVolume>> = self.volumes.read().unwrap().values().cloned().collect();
        vols.sort_by_key(|v| v.letter);
        if req.sort_field == SortField::Path && !req.sort_asc {
            vols.reverse();
        }
        let active_vols: Vec<Arc<LiveVolume>> = vols
            .into_iter()
            .filter(|lv| {
                let bit = 1u32 << (lv.letter.to_ascii_uppercase().saturating_sub(b'A'));
                effective_mask == 0 || (effective_mask & bit) != 0
            })
            .collect();
        let target_k = ((req.offset as usize).saturating_add(req.limit as usize)).clamp(1, 5_000);
        let per_vol: Vec<(SyncState, u32, Vec<SearchHit>)> = active_vols
            .into_par_iter()
            .map(|lv| {
                let st = *lv.sync_state.lock().unwrap();
                if cancel.load(Ordering::Relaxed) {
                    return (st, 0, Vec::new());
                }
                let ov = lv.overlay.read().unwrap();
                let mut local = Vec::with_capacity(target_k.min(512));
                let cnt = search_volume(
                    &lv.snap,
                    &ov,
                    &parsed,
                    req.sort_field,
                    req.sort_asc,
                    target_k,
                    cancel,
                    &mut local,
                );
                (st, cnt, local)
            })
            .collect();

        let mut all_hits: Vec<SearchHit> = Vec::with_capacity(target_k.min(1024));
        let mut total_hits: u32 = 0;
        let mut overall_state = SyncState::InSync;
        for (st, cnt, local) in per_vol {
            if (st as u8) < (overall_state as u8) {
                overall_state = st;
            }
            total_hits = total_hits.saturating_add(cnt);
            all_hits.extend(local);
        }

        sort_hits(&mut all_hits, req.sort_field, req.sort_asc);
        let start = (req.offset as usize).min(all_hits.len());
        let end = (start + req.limit as usize).min(all_hits.len());
        let items = all_hits[start..end].to_vec();

        SearchResp {
            total_hits,
            sync_state: overall_state,
            elapsed_us: t0.elapsed().as_micros() as u32,
            items,
        }
    }

    pub fn status(&self) -> StatusResp {
        let vols: Vec<Arc<LiveVolume>> = self.volumes.read().unwrap().values().cloned().collect();
        let mut overall = SyncState::InSync;
        let mut total_entries = 0u64;
        let mut vlist = Vec::with_capacity(vols.len());
        for lv in vols {
            let st = *lv.sync_state.lock().unwrap();
            if (st as u8) < (overall as u8) {
                overall = st;
            }
            let ov = lv.overlay.read().unwrap();
            let base_n = lv.snap.entry_count() as u32;
            let delta_n = ov.added.len() as u32;
            total_entries += base_n as u64 + delta_n as u64;
            vlist.push(VolumeStatus {
                letter: lv.letter,
                sync_state: st,
                entries: base_n,
                unique_names: lv.snap.header.unique_names,
                delta_count: delta_n,
                generation: lv.snap.generation,
                last_usn: ov.last_usn,
                snap_bytes: lv.snap.bytes_len(),
            });
        }
        vlist.sort_by_key(|v| v.letter);
        StatusResp {
            sync_state: overall,
            total_entries,
            boot_ready_ms: self.boot_ready_ms.load(Ordering::Relaxed),
            volumes: vlist,
        }
    }

    pub fn default_data_dir() -> PathBuf {
        if let Ok(pd) = std::env::var("ProgramData") {
            if !pd.is_empty() {
                return Path::new(&pd).join("SnipGlyph").join("index");
            }
        }
        std::env::temp_dir().join("SnipGlyphIndex")
    }
}

#[cfg(windows)]
fn trim_working_set() {
    use windows_sys::Win32::System::Memory::SetProcessWorkingSetSizeEx;
    use windows_sys::Win32::System::Threading::GetCurrentProcess;
    unsafe {
        let _ = SetProcessWorkingSetSizeEx(GetCurrentProcess(), usize::MAX, usize::MAX, 0);
    }
}
