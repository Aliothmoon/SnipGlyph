//! Multi-volume index lifecycle coordinator:
//! - Warm boot: generational mmap + selective hot-section PrefetchVirtualMemory + WAL replay
//! - Async USN catch-up (Stale-While-Revalidating) + live blocking tailing
//! - Out-of-lock periodic WAL flush + background compaction + idempotent PRESHUTDOWN flush.

use crate::mft::{self, NtfsVolumeInfo};
use crate::protocol::{SearchHit, SearchReq, SearchResp, SortField, StatusResp, SyncState, VolumeStatus};
use crate::query::{parse_query, search_volume, sort_hits};
use crate::snapshot::{
    DeltaOverlay, SnapshotView, WalRecord, read_current_generation, snap_path, wal_path,
    write_current_generation, write_snapshot, write_wal_records,
};
use crate::usn::{self, UsnAction, UsnError};
use rayon::prelude::*;
use std::collections::HashMap;
use std::fs;
use std::io;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, AtomicU32, Ordering};
use std::sync::{Arc, Mutex, RwLock};
use std::thread;
use std::time::{Duration, Instant};

const COMPACT_DELTA_THRESHOLD: usize = 50_000;
const COMPACT_WAL_BYTES_THRESHOLD: u64 = 32 * 1024 * 1024; // 32 MiB
const WAL_FLUSH_INTERVAL: Duration = Duration::from_secs(300);

fn sync_state_rank(st: SyncState) -> u8 {
    match st {
        SyncState::Building => 0,
        SyncState::Degraded => 1,
        SyncState::CatchingUp => 2,
        SyncState::InSync => 3,
    }
}

struct LiveVolume {
    letter: u8,
    info: NtfsVolumeInfo,
    snap: Arc<SnapshotView>,
    overlay: RwLock<DeltaOverlay>,
    sync_state: Mutex<SyncState>,
    last_wal_flush: Mutex<Instant>,
    rescan_requested: AtomicBool,
}

pub struct IndexEngine {
    data_dir: PathBuf,
    volumes: RwLock<HashMap<u8, Arc<LiveVolume>>>,
    shutdown: Arc<AtomicBool>,
    flushed: AtomicBool,
    boot_ready_ms: AtomicU32,
}

impl IndexEngine {
    pub fn new(data_dir: PathBuf) -> Arc<Self> {
        let _ = fs::create_dir_all(&data_dir);
        #[cfg(windows)]
        harden_data_dir_acl(&data_dir);
        Arc::new(Self {
            data_dir,
            volumes: RwLock::new(HashMap::new()),
            shutdown: Arc::new(AtomicBool::new(false)),
            flushed: AtomicBool::new(false),
            boot_ready_ms: AtomicU32::new(0),
        })
    }

    pub fn start(self: &Arc<Self>) {
        let t0 = Instant::now();
        let drives = mft::enumerate_fixed_ntfs_drives();

        // Sweep any stale snapshot/WAL files from interrupted prior runs before loading.
        self.sweep_stale_generations(&drives);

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

        // Phase 3: Serialize cold MFT builds across volumes in one worker thread to avoid
        // simultaneous multi-GB peak RAM spikes when rebuilding multiple drives.
        if !need_cold.is_empty() {
            let eng = self.clone();
            thread::spawn(move || {
                for (letter, info) in need_cold {
                    if eng.shutdown.load(Ordering::Relaxed) {
                        break;
                    }
                    let next_gen = read_current_generation(&eng.data_dir, letter)
                        .unwrap_or(0)
                        .saturating_add(1);
                    if let Ok(lv) = eng.cold_build_volume(letter, info, next_gen) {
                        eng.volumes.write().unwrap().insert(letter, lv.clone());
                        let eng_tail = eng.clone();
                        thread::spawn(move || eng_tail.run_volume_usn_loop(lv));
                    }
                }
            });
        }
    }

    fn sweep_stale_generations(&self, drives: &[u8]) {
        let mut active: HashMap<u8, u64> = HashMap::new();
        for &letter in drives {
            if let Some(generation) = read_current_generation(&self.data_dir, letter) {
                active.insert(letter.to_ascii_uppercase(), generation);
            }
        }
        let Ok(entries) = fs::read_dir(&self.data_dir) else {
            return;
        };
        for entry in entries.flatten() {
            let fname = entry.file_name();
            let Some(name) = fname.to_str() else {
                continue;
            };
            if let Some(rest) = name.strip_prefix("vol_") {
                let bytes = rest.as_bytes();
                if bytes.len() > 3 && bytes[0].is_ascii_alphabetic() && bytes[1] == b'.' {
                    let letter = bytes[0].to_ascii_uppercase();
                    let tail = &rest[2..];
                    let gen_str = tail
                        .strip_suffix(".snap")
                        .or_else(|| tail.strip_suffix(".wal"));
                    if let Some(gs) = gen_str {
                        if let Ok(generation) = gs.parse::<u64>() {
                            if active.get(&letter).copied() != Some(generation) {
                                let _ = fs::remove_file(entry.path());
                            }
                        }
                    }
                }
            }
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
            rescan_requested: AtomicBool::new(false),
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
            rescan_requested: AtomicBool::new(false),
        }))
    }

    fn run_volume_usn_loop(self: Arc<Self>, mut lv: Arc<LiveVolume>) {
        let letter = lv.letter;
        while !self.shutdown.load(Ordering::Relaxed) {
            if lv.rescan_requested.swap(false, Ordering::AcqRel) {
                *lv.sync_state.lock().unwrap() = SyncState::Building;
                let next_gen = lv.snap.generation + 1;
                if let Ok(new_lv) = self.cold_build_volume(letter, lv.info, next_gen) {
                    lv.snap.mark_delete_on_drop();
                    self.volumes.write().unwrap().insert(letter, new_lv.clone());
                    lv = new_lv;
                } else {
                    *lv.sync_state.lock().unwrap() = SyncState::Degraded;
                }
            }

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
                    lv.snap.mark_delete_on_drop();
                    self.volumes.write().unwrap().insert(letter, new_lv.clone());
                    lv = new_lv;
                } else {
                    *lv.sync_state.lock().unwrap() = SyncState::Degraded;
                    thread::sleep(Duration::from_secs(10));
                    continue;
                }
            }

            // OwnedVolHandle automatically closes on scope exit (eliminates double CloseHandle).
            let Ok(vol_handle) = usn::open_volume_read_handle(letter) else {
                *lv.sync_state.lock().unwrap() = SyncState::Degraded;
                thread::sleep(Duration::from_secs(5));
                continue;
            };

            let mut start_usn = lv.overlay.read().unwrap().last_usn;
            let mut caught_up = false;

            while !self.shutdown.load(Ordering::Relaxed) {
                if lv.rescan_requested.load(Ordering::Acquire) {
                    break;
                }
                let wait_bytes = if caught_up { 1 } else { 0 };
                match usn::read_usn_batch(vol_handle.raw(), journal.journal_id, start_usn, wait_bytes)
                {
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

                        if !need_size_refresh.is_empty() {
                            need_size_refresh.sort_unstable();
                            need_size_refresh.dedup();
                            let updates: Vec<(u64, u64, u32, u8)> = need_size_refresh
                                .into_iter()
                                .filter_map(|frn| {
                                    usn::query_file_meta_by_id(vol_handle.raw(), frn)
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

                        if !caught_up && !had_events && next_usn >= journal.next_usn {
                            caught_up = true;
                            *lv.sync_state.lock().unwrap() = SyncState::InSync;
                        }

                        self.maybe_flush_or_compact(&mut lv);

                        if caught_up && !had_events {
                            thread::sleep(Duration::from_millis(250));
                        }
                    }
                    Err(UsnError::NeedRescan) => {
                        drop(vol_handle);
                        *lv.sync_state.lock().unwrap() = SyncState::Building;
                        let next_gen = lv.snap.generation + 1;
                        if let Ok(new_lv) = self.cold_build_volume(letter, lv.info, next_gen) {
                            lv.snap.mark_delete_on_drop();
                            self.volumes.write().unwrap().insert(letter, new_lv.clone());
                            lv = new_lv;
                        }
                        break;
                    }
                    Err(UsnError::Io(_)) => {
                        drop(vol_handle);
                        thread::sleep(Duration::from_secs(2));
                        break;
                    }
                }
            }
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
        let (batch, delta_len, meta_len) = {
            let mut ov = lv.overlay.write().unwrap();
            (
                ov.take_pending_wal(),
                ov.added.len(),
                ov.base_meta_updates.len(),
            )
        };
        let wal_bytes = if !batch.is_empty() {
            match write_wal_records(&wp, &batch) {
                Ok(sz) => sz,
                Err(_) => {
                    lv.overlay.write().unwrap().restore_pending_wal(batch);
                    0
                }
            }
        } else {
            fs::metadata(&wp).map(|m| m.len()).unwrap_or(0)
        };
        *lv.last_wal_flush.lock().unwrap() = Instant::now();

        if delta_len >= COMPACT_DELTA_THRESHOLD
            || meta_len >= COMPACT_DELTA_THRESHOLD
            || wal_bytes >= COMPACT_WAL_BYTES_THRESHOLD
        {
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
                        lv.snap.mark_delete_on_drop();
                        let new_lv = Arc::new(LiveVolume {
                            letter: lv.letter,
                            info: lv.info,
                            snap: Arc::new(new_snap),
                            overlay: RwLock::new(DeltaOverlay::new(merged.len(), last_usn)),
                            sync_state: Mutex::new(SyncState::InSync),
                            last_wal_flush: Mutex::new(Instant::now()),
                            rescan_requested: AtomicBool::new(false),
                        });
                        self.volumes
                            .write()
                            .unwrap()
                            .insert(lv.letter, new_lv.clone());
                        *lv = new_lv;
                    }
                }
            }
        }
    }

    /// Idempotent shutdown WAL tail flush (called by PRESHUTDOWN / STOP / service_main exit).
    pub fn flush_and_shutdown(&self) {
        self.shutdown.store(true, Ordering::SeqCst);
        if self.flushed.swap(true, Ordering::AcqRel) {
            return;
        }
        let vols: Vec<Arc<LiveVolume>> = self.volumes.read().unwrap().values().cloned().collect();
        for lv in vols {
            let wp = wal_path(&self.data_dir, lv.letter, lv.snap.generation);
            let batch = {
                let mut ov = lv.overlay.write().unwrap();
                let usn = ov.last_usn;
                ov.pending_wal.push(WalRecord::Checkpoint { last_usn: usn });
                ov.take_pending_wal()
            };
            let _ = write_wal_records(&wp, &batch);
        }
    }

    /// Signal every owning volume USN loop to perform a clean coalesced rescan
    /// without spawning conflicting threads or orphaning live USN tailers.
    pub fn trigger_rescan(&self) {
        let vols: Vec<Arc<LiveVolume>> = self.volumes.read().unwrap().values().cloned().collect();
        for lv in vols {
            lv.rescan_requested.store(true, Ordering::Release);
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
            if sync_state_rank(st) < sync_state_rank(overall_state) {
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
            if sync_state_rank(st) < sync_state_rank(overall) {
                overall = st;
            }
            let ov = lv.overlay.read().unwrap();
            let base_live = (lv.snap.entry_count() as u32).saturating_sub(ov.tombstone_count);
            let delta_live = ov.active_added_count;
            total_entries += base_live as u64 + delta_live as u64;
            vlist.push(VolumeStatus {
                letter: lv.letter,
                sync_state: st,
                entries: base_live,
                unique_names: lv.snap.header.unique_names,
                delta_count: delta_live,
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
        std::env::temp_dir().join("SnipGlyph").join("index")
    }
}

/// Apply an Admin + LocalSystem-only DACL on `%ProgramData%\SnipGlyph\index` so unprivileged
/// local processes cannot tamper with memory-mapped snapshots.
#[cfg(windows)]
fn harden_data_dir_acl(dir: &Path) {
    use std::os::windows::ffi::OsStrExt;
    use windows_sys::Win32::Foundation::LocalFree;
    use windows_sys::Win32::Security::Authorization::{
        ConvertStringSecurityDescriptorToSecurityDescriptorW, SE_FILE_OBJECT,
        SetNamedSecurityInfoW,
    };
    use windows_sys::Win32::Security::{
        DACL_SECURITY_INFORMATION, GetSecurityDescriptorDacl, PROTECTED_DACL_SECURITY_INFORMATION,
    };

    let sddl: Vec<u16> = "D:P(A;OICI;GA;;;SY)(A;OICI;GA;;;BA)"
        .encode_utf16()
        .chain(std::iter::once(0))
        .collect();
    let mut sd_ptr: *mut std::ffi::c_void = std::ptr::null_mut();
    let ok = unsafe {
        ConvertStringSecurityDescriptorToSecurityDescriptorW(
            sddl.as_ptr(),
            1,
            &mut sd_ptr,
            std::ptr::null_mut(),
        )
    };
    if ok == 0 || sd_ptr.is_null() {
        return;
    }
    let mut dacl_present: i32 = 0;
    let mut dacl: *mut windows_sys::Win32::Security::ACL = std::ptr::null_mut();
    let mut dacl_defaulted: i32 = 0;
    let got = unsafe {
        GetSecurityDescriptorDacl(sd_ptr, &mut dacl_present, &mut dacl, &mut dacl_defaulted)
    };
    if got != 0 && dacl_present != 0 {
        let mut path_wide: Vec<u16> = dir
            .as_os_str()
            .encode_wide()
            .chain(std::iter::once(0))
            .collect();
        unsafe {
            let _ = SetNamedSecurityInfoW(
                path_wide.as_mut_ptr(),
                SE_FILE_OBJECT,
                DACL_SECURITY_INFORMATION | PROTECTED_DACL_SECURITY_INFORMATION,
                std::ptr::null_mut(),
                std::ptr::null_mut(),
                dacl,
                std::ptr::null_mut(),
            );
        }
    }
    unsafe {
        LocalFree(sd_ptr);
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn sync_state_degraded_outranks_insync() {
        assert!(sync_state_rank(SyncState::Building) < sync_state_rank(SyncState::Degraded));
        assert!(sync_state_rank(SyncState::Degraded) < sync_state_rank(SyncState::CatchingUp));
        assert!(sync_state_rank(SyncState::CatchingUp) < sync_state_rank(SyncState::InSync));
    }
}
