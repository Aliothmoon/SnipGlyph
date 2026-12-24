//! Multi-volume index lifecycle coordinator:
//! - Warm boot: generational mmap + selective hot-section PrefetchVirtualMemory + WAL replay
//! - Async USN catch-up (Stale-While-Revalidating) + live blocking tailing
//! - Out-of-lock periodic WAL flush + background compaction + idempotent PRESHUTDOWN flush.

use crate::access::{self, ClientToken, SdCache, Visibility};
use crate::mft::{self, NtfsVolumeInfo};
use crate::protocol::{
    SEARCH_HIDE_HIDDEN, SEARCH_HIDE_SYSTEM, SEARCH_PINYIN, SearchHit, SearchReq, SearchResp, SortField, StatusResp,
    SyncState, VolumeStatus, WatchReq, WatchResp,
};
use crate::query::{
    DeepItem, ParsedQuery, Predicate, QueryAtom, SearchOptions, VisFn, VolRef, collect_matches, entry_hit,
    entry_names, parse_query_with, search_volume, sort_deep, sort_hits, state_matches, uses_paths,
};
use crate::snapshot::{
    DeltaOverlay, EntrySource, FLAG_IS_DIR, MergedSource, OverlayEntry, SnapshotView, WalRecord,
    read_current_generation, snap_path, wal_path, write_current_generation, write_snapshot, write_wal_records,
};
use crate::usn::{self, UsnAction, UsnError, UsnEvent};
use crate::walk::{self, ChangeWatcher, WalkInfo};
use rayon::prelude::*;
use std::collections::{HashMap, HashSet, VecDeque};
use std::collections::hash_map::Entry;
use std::fs;
use std::io;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, AtomicU32, AtomicUsize, Ordering};
use std::sync::{Arc, Condvar, Mutex, RwLock};
use std::thread;
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

const COMPACT_DELTA_THRESHOLD: usize = 50_000;
/// Large, churn-heavy volumes (build output, caches) compact once the overlay reaches this
/// fraction of the base snapshot instead of rewriting millions of entries every 50K changes.
const COMPACT_DELTA_RATIO: usize = 50; // 2%
const COMPACT_WAL_BYTES_THRESHOLD: u64 = 32 * 1024 * 1024; // 32 MiB
const WAL_FLUSH_INTERVAL: Duration = Duration::from_secs(300);
/// Deepest page served from a Top-K window; pages past it come from a full sorted list.
const MAX_TOP_K: usize = 5_000;
/// A full result list is dropped after this long without a page request.
const DEEP_LIST_TTL: Duration = Duration::from_secs(120);
/// A client's folder access per volume is recomputed after this long, picking up folders
/// created with new ACLs in the meantime (hidden until then).
const VISIBILITY_TTL: Duration = Duration::from_secs(60);
/// Follow-up pages of the same query are served from the cached Top-K window for this long,
/// which also keeps pagination stable while the index changes underneath.
const PAGE_CACHE_TTL: Duration = Duration::from_secs(60);
/// After a USN batch, wait this long before reading again so bursts (builds, installs,
/// browser caches) are applied as one batch instead of one wakeup + lock per file.
const USN_BATCH_WINDOW: Duration = Duration::from_millis(100);
/// A 64 KiB journal read holds ~500+ close records; a smaller batch means the journal tail
/// was drained, so waiting for the batch window cannot make the index fall behind.
const USN_DRAINED_EVENTS: usize = 256;
/// Recent entry changes kept for watchers; one that falls further behind just refreshes.
const CHANGE_LOG_CAP: usize = 16_384;
/// Files still open whose creation or rename was already applied (cleared when it overflows).
const OPEN_UPSERTS_CAP: usize = 65_536;
/// A watcher re-checks for cancellation and shutdown at least this often.
const WATCH_SLICE: Duration = Duration::from_millis(250);

/// One entry change for live result updates. Both states None = the whole volume changed
/// (built, rebuilt, added or removed).
struct Change {
    letter: u8,
    before: Option<OverlayEntry>,
    after: Option<OverlayEntry>,
}

/// Whether two states of an entry show the same in results.
fn same_state(a: Option<&OverlayEntry>, b: Option<&OverlayEntry>) -> bool {
    match (a, b) {
        (None, None) => true,
        (Some(a), Some(b)) => {
            a.parent_frn == b.parent_frn
                && a.name == b.name
                && a.size == b.size
                && a.mtime == b.mtime
                && a.flags == b.flags
                && a.ext.attrs == b.ext.attrs
                && a.ext.ctime == b.ext.ctime
        }
        _ => false,
    }
}

/// A folder renamed or moved: every path below it changed too.
fn moves_folder(c: &Change) -> bool {
    matches!((&c.before, &c.after), (Some(b), Some(a))
        if b.flags & FLAG_IS_DIR != 0 && (b.parent_frn != a.parent_frn || b.name != a.name))
}

/// Applies journal events to a volume's overlay. Collects the entries whose metadata must be
/// re-read and the entry changes watchers see. A file still open is applied at its creation
/// or rename (once per name, tracked in `open_upserts`) and refreshed when it is closed.
fn apply_usn_events(
    ov: &mut DeltaOverlay,
    snap: &SnapshotView,
    letter: u8,
    events: Vec<UsnEvent>,
    open_upserts: &mut HashMap<u64, (u64, String)>,
    need_size_refresh: &mut Vec<u64>,
    changes: &mut Vec<Change>,
) {
    for ev in events {
        let before = ov.live_state(snap, ev.frn);
        if ev.closed {
            open_upserts.remove(&ev.frn);
        }
        match ev.action {
            UsnAction::Upsert { parent_frn, name, flags, attrs, created } => {
                if ev.closed {
                    // Refresh every closed upsert: files for their size, folders for their
                    // creation time and security id.
                    need_size_refresh.push(ev.frn);
                } else {
                    if open_upserts.get(&ev.frn).is_some_and(|(p, n)| *p == parent_frn && *n == name) {
                        continue;
                    }
                    if open_upserts.len() >= OPEN_UPSERTS_CAP {
                        open_upserts.clear();
                    }
                    open_upserts.insert(ev.frn, (parent_frn, name.clone()));
                }
                let ext = crate::snapshot::ExtMeta { ctime: if created { ev.mtime } else { 0 }, atime: 0, attrs, sec_id: 0 };
                ov.apply_record(
                    snap,
                    WalRecord::Upsert { frn: ev.frn, parent_frn, size: 0, mtime: ev.mtime, flags, ext, name },
                    true,
                );
            }
            UsnAction::Delete => {
                open_upserts.remove(&ev.frn);
                ov.apply_record(snap, WalRecord::Delete { frn: ev.frn }, true);
            }
            UsnAction::MetaDirty => {
                need_size_refresh.push(ev.frn);
                continue;
            }
        }
        let after = ov.live_state(snap, ev.frn);
        if !same_state(before.as_ref(), after.as_ref()) {
            changes.push(Change { letter, before, after });
        }
    }
}

/// Entry changes in order, numbered by a sequence number that searches report and watchers
/// wait on.
struct ChangeFeed {
    log: Mutex<ChangeLog>,
    cv: Condvar,
}

struct ChangeLog {
    /// Sequence number of the latest change.
    seq: u64,
    /// The most recent changes, oldest first; the last one is number `seq`.
    items: VecDeque<Arc<Change>>,
}

impl ChangeFeed {
    fn new() -> Self {
        // Start past every number an earlier service run handed out, so a client holding
        // one sees its baseline as lost (and refreshes) rather than not reached yet.
        let start = SystemTime::now().duration_since(UNIX_EPOCH).map_or(1, |d| d.as_micros() as u64);
        Self { log: Mutex::new(ChangeLog { seq: start, items: VecDeque::new() }), cv: Condvar::new() }
    }

    fn seq(&self) -> u64 {
        self.log.lock().unwrap_or_else(|e| e.into_inner()).seq
    }

    fn push(&self, changes: Vec<Change>) {
        if changes.is_empty() {
            return;
        }
        let mut log = self.log.lock().unwrap_or_else(|e| e.into_inner());
        for c in changes {
            log.seq += 1;
            if log.items.len() == CHANGE_LOG_CAP {
                log.items.pop_front();
            }
            log.items.push_back(Arc::new(c));
        }
        drop(log);
        self.cv.notify_all();
    }

    fn volume_changed(&self, letter: u8) {
        self.push(vec![Change { letter, before: None, after: None }]);
    }

    /// Changes after `since`, waiting up to `timeout` for one. Returns the latest sequence
    /// number and the changes (empty on timeout), or None when the log no longer reaches
    /// back to `since`.
    fn wait(&self, since: u64, timeout: Duration) -> (u64, Option<Vec<Arc<Change>>>) {
        let mut log = self.log.lock().unwrap_or_else(|e| e.into_inner());
        if log.seq == since {
            log = self.cv.wait_timeout_while(log, timeout, |l| l.seq == since).unwrap_or_else(|e| e.into_inner()).0;
        }
        if since > log.seq {
            return (log.seq, None);
        }
        let first = log.seq + 1 - log.items.len() as u64;
        if since + 1 < first {
            return (log.seq, None);
        }
        let skip = (since + 1 - first) as usize;
        (log.seq, Some(log.items.iter().skip(skip).cloned().collect()))
    }
}

/// Materializes `limit` rows of a full list starting at `offset`.
fn deep_page(list: &DeepList, offset: usize, limit: usize) -> Vec<SearchHit> {
    let start = offset.min(list.items.len());
    let end = (start + limit).min(list.items.len());
    let guards: Vec<_> = list.vols.iter().map(|lv| lv.overlay.read().unwrap()).collect();
    list.items[start..end]
        .iter()
        .map(|it| entry_hit(&list.vols[it.vol()].snap, &guards[it.vol()], it.id(), &list.q))
        .collect()
}

/// `dupe:` — keeps only hits whose file name occurs more than once among all hits.
fn restrict_to_duplicate_names(per: &mut [(Arc<LiveVolume>, ParsedQuery)], cancel: &AtomicBool) {
    let mut counts: HashMap<u64, u32> = HashMap::new();
    for (lv, vq) in per.iter() {
        let ov = lv.overlay.read().unwrap();
        let hashes: Vec<u64> = collect_matches(&lv.snap, &ov, vq, cancel)
            .into_par_iter()
            .map(|id| xxhash_rust::xxh3::xxh3_64(entry_names(&lv.snap, &ov, id).0.as_bytes()))
            .collect();
        for h in hashes {
            *counts.entry(h).or_default() += 1;
        }
    }
    let dupes: Arc<HashSet<u64>> = Arc::new(counts.into_iter().filter(|&(_, c)| c > 1).map(|(h, _)| h).collect());
    for (_, vq) in per.iter_mut() {
        vq.groups.push(vec![QueryAtom { negated: false, pred: Predicate::NameHashIn(dupes.clone()) }]);
    }
}

/// A drive found by the poller, before it is started.
enum VolKindProbe {
    Ntfs(NtfsVolumeInfo),
    Walk(WalkInfo),
}

impl VolKindProbe {
    fn serial(&self) -> u64 {
        match self {
            VolKindProbe::Ntfs(i) => i.volume_serial,
            VolKindProbe::Walk(w) => w.serial,
        }
    }
}

fn sync_state_rank(st: SyncState) -> u8 {
    match st {
        SyncState::Building => 0,
        SyncState::Degraded => 1,
        SyncState::CatchingUp => 2,
        SyncState::InSync => 3,
    }
}

/// Requesting client. Cached pages are only served to requests with the same key, since
/// clients with different access see different rows. Without a token (in-process callers)
/// every entry is visible.
#[derive(Clone, Default)]
pub struct Client {
    pub key: u64,
    pub token: Option<Arc<ClientToken>>,
}

impl Client {
    pub fn with_token(token: ClientToken) -> Self {
        Self { key: token.key(), token: Some(Arc::new(token)) }
    }
}

/// Cached folder access of one client on one volume snapshot.
struct VisEntry {
    generation: u64,
    at: Instant,
    vis: Arc<Visibility>,
}

/// Everything about a request that decides its rows, apart from the page.
#[derive(Clone, Debug, PartialEq, Eq)]
struct QueryKey {
    query: String,
    sort_field: SortField,
    sort_asc: bool,
    volume_mask: u32,
    flags: u32,
    exclude: Vec<String>,
    client: u64,
}

impl QueryKey {
    fn new(req: &SearchReq, client: &Client) -> Self {
        Self {
            query: req.query.clone(),
            sort_field: req.sort_field,
            sort_asc: req.sort_asc,
            volume_mask: req.volume_mask,
            flags: req.flags,
            exclude: req.exclude.clone(),
            client: client.key,
        }
    }
}

/// Top-K window of the most recent query, so paging does not rescan every volume per page.
struct PageCache {
    key: QueryKey,
    at: Instant,
    /// Change sequence number the hits reflect.
    seq: u64,
    total_hits: u32,
    sync_state: SyncState,
    hits: Vec<SearchHit>,
}

/// Every hit of a query in sorted order, for paging past the Top-K window.
struct DeepList {
    id: u16,
    key: QueryKey,
    /// Change sequence number the items reflect.
    seq: u64,
    /// Last page request; the list expires `DEEP_LIST_TTL` after it.
    at: Instant,
    sync_state: SyncState,
    /// Volumes the items index into (kept alive across compactions while the list lives).
    vols: Vec<Arc<LiveVolume>>,
    /// Query of the first volume, for relevance scores.
    q: ParsedQuery,
    items: Vec<DeepItem>,
}

/// Parsed query plus the per-volume variant (options, client filter, `dupe:` names).
struct Prepared {
    vols: Vec<(Arc<LiveVolume>, ParsedQuery)>,
    /// Drives the query covers (0 = all).
    mask: u32,
}

/// Handle on a volume's USN tailer thread. With `BytesToWaitFor > 0`, FSCTL_READ_USN_JOURNAL
/// stays outstanding until a record arrives or the I/O is cancelled, so on a quiet volume the
/// tailer would never notice a rescan request without being woken explicitly.
#[derive(Default)]
struct TailerCtl {
    /// Thread HANDLE opened with THREAD_TERMINATE (required by CancelSynchronousIo); 0 = none.
    thread: AtomicUsize,
    in_read: AtomicBool,
}

impl TailerCtl {
    #[cfg(windows)]
    fn bind_current_thread(&self) {
        use windows_sys::Win32::Foundation::CloseHandle;
        use windows_sys::Win32::System::Threading::{GetCurrentThreadId, OpenThread, THREAD_TERMINATE};
        let h = unsafe { OpenThread(THREAD_TERMINATE, 0, GetCurrentThreadId()) };
        let old = self.thread.swap(h as usize, Ordering::AcqRel);
        if old != 0 {
            unsafe { CloseHandle(old as _) };
        }
    }

    #[cfg(not(windows))]
    fn bind_current_thread(&self) {}

    /// Abort the tailer's pending journal read, if it is blocked in one.
    #[cfg(windows)]
    fn interrupt_read(&self) {
        let h = self.thread.load(Ordering::Acquire);
        if h != 0 && self.in_read.load(Ordering::SeqCst) {
            unsafe { windows_sys::Win32::System::IO::CancelSynchronousIo(h as _) };
        }
    }

    #[cfg(not(windows))]
    fn interrupt_read(&self) {}
}

struct LiveVolume {
    letter: u8,
    kind: VolKind,
    snap: Arc<SnapshotView>,
    overlay: RwLock<DeltaOverlay>,
    sync_state: Mutex<SyncState>,
    last_wal_flush: Mutex<Instant>,
    rescan_requested: AtomicBool,
    /// The drive went away; its loop exits and searches no longer see it.
    removed: AtomicBool,
}

/// How a volume is indexed and kept current.
#[derive(Clone, Copy, Debug)]
enum VolKind {
    /// Master file table scan plus change journal.
    Ntfs(NtfsVolumeInfo),
    /// Directory walk, repeated when the volume changes.
    Walk(WalkInfo),
}

impl VolKind {
    fn serial(&self) -> u64 {
        match self {
            VolKind::Ntfs(i) => i.volume_serial,
            VolKind::Walk(w) => w.serial,
        }
    }
}

/// Drive letters are re-enumerated this often to pick up mounted and removed drives.
const DRIVE_POLL: Duration = Duration::from_secs(5);
/// A watched walk volume is re-walked once changes have been quiet this long...
const WALK_QUIET: Duration = Duration::from_secs(3);
/// ...or once it has been dirty this long despite ongoing changes.
const WALK_MAX_DIRTY: Duration = Duration::from_secs(60);

pub struct IndexEngine {
    data_dir: PathBuf,
    volumes: RwLock<HashMap<u8, Arc<LiveVolume>>>,
    shutdown: Arc<AtomicBool>,
    flushed: AtomicBool,
    boot_ready_ms: AtomicU32,
    /// Serializes cold MFT builds and compactions across volumes: each one holds O(entries)
    /// scratch memory, so running them concurrently (e.g. rescan of every drive) would stack
    /// their peaks.
    build_lock: Mutex<()>,
    page_cache: Mutex<Option<PageCache>>,
    deep_list: Mutex<Option<DeepList>>,
    next_list_id: AtomicU32,
    sd_cache: SdCache,
    vis_cache: Mutex<HashMap<(u64, u8), VisEntry>>,
    /// Letters with a running loop (or a pending cold build), so the drive poller starts
    /// each volume once.
    managed: Mutex<HashMap<u8, u64>>,
    tailers: Mutex<HashMap<u8, Arc<TailerCtl>>>,
    changes: ChangeFeed,
}

impl IndexEngine {
    pub fn new(data_dir: PathBuf) -> Arc<Self> {
        let _ = fs::create_dir_all(&data_dir);
        #[cfg(windows)]
        harden_data_dir_acl(&data_dir);
        Self::with_dir(data_dir)
    }

    /// The engine over `data_dir` as is (tests keep their scratch folder deletable).
    fn with_dir(data_dir: PathBuf) -> Arc<Self> {
        Arc::new(Self {
            data_dir,
            volumes: RwLock::new(HashMap::new()),
            shutdown: Arc::new(AtomicBool::new(false)),
            flushed: AtomicBool::new(false),
            boot_ready_ms: AtomicU32::new(0),
            build_lock: Mutex::new(()),
            page_cache: Mutex::new(None),
            deep_list: Mutex::new(None),
            next_list_id: AtomicU32::new(0),
            sd_cache: SdCache::default(),
            vis_cache: Mutex::new(HashMap::new()),
            managed: Mutex::new(HashMap::new()),
            tailers: Mutex::new(HashMap::new()),
            changes: ChangeFeed::new(),
        })
    }

    pub fn start(self: &Arc<Self>) {
        let t0 = Instant::now();
        let drives = mft::enumerate_fixed_ntfs_drives();
        let walked = walk::enumerate_walk_volumes();

        // Sweep any stale snapshot/WAL files from interrupted prior runs before loading.
        let all: Vec<u8> = drives.iter().copied().chain(walked.iter().map(|w| w.0)).collect();
        self.sweep_stale_generations(&all);

        // Phase 1 (Synchronous fast path): warm-load every existing generational mmap snapshot
        // so queries become available immediately (~25-60 ms total on NVMe).
        let mut need_cold: Vec<(u8, NtfsVolumeInfo)> = Vec::new();
        let mut loaded_warm: Vec<Arc<LiveVolume>> = Vec::new();

        for letter in drives {
            let Ok(info) = mft::query_ntfs_volume_info(letter) else {
                continue;
            };
            self.managed.lock().unwrap().insert(letter, info.volume_serial);
            if let Some(lv) = self.try_warm_load_volume(letter, VolKind::Ntfs(info)) {
                self.publish(letter, lv.clone());
                loaded_warm.push(lv);
            } else {
                need_cold.push((letter, info));
            }
        }
        // Walked volumes serve their last snapshot (if any) until the first walk finishes.
        for (letter, info) in walked {
            self.start_walk_volume(letter, info);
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
                        eng.publish(letter, lv.clone());
                        let eng_tail = eng.clone();
                        thread::spawn(move || eng_tail.run_volume_usn_loop(lv));
                    } else {
                        eng.managed.lock().unwrap().remove(&letter);
                    }
                }
            });
        }

        let eng = self.clone();
        thread::spawn(move || eng.poll_drives());
    }

    /// Starts volumes that appear (USB drives, mounted VHDs) and retires ones that disappear
    /// or change media.
    fn poll_drives(self: Arc<Self>) {
        while !self.shutdown.load(Ordering::Relaxed) {
            thread::sleep(DRIVE_POLL);
            self.release_expired_list();
            let mut present: HashMap<u8, VolKindProbe> = HashMap::new();
            for letter in mft::enumerate_fixed_ntfs_drives() {
                if let Ok(info) = mft::query_ntfs_volume_info(letter) {
                    present.insert(letter, VolKindProbe::Ntfs(info));
                }
            }
            for (letter, info) in walk::enumerate_walk_volumes() {
                present.insert(letter, VolKindProbe::Walk(info));
            }
            let managed: Vec<(u8, u64)> = self.managed.lock().unwrap().iter().map(|(&l, &s)| (l, s)).collect();
            for (letter, serial) in managed {
                let same = present.get(&letter).is_some_and(|p| p.serial() == serial);
                if !same {
                    self.retire_volume(letter);
                }
            }
            for (letter, probe) in present {
                if self.managed.lock().unwrap().contains_key(&letter) {
                    continue;
                }
                match probe {
                    VolKindProbe::Walk(info) => self.start_walk_volume(letter, info),
                    VolKindProbe::Ntfs(info) => {
                        self.managed.lock().unwrap().insert(letter, info.volume_serial);
                        let eng = self.clone();
                        thread::spawn(move || {
                            let next_gen = read_current_generation(&eng.data_dir, letter).unwrap_or(0).saturating_add(1);
                            let lv = eng
                                .try_warm_load_volume(letter, VolKind::Ntfs(info))
                                .or_else(|| eng.cold_build_volume(letter, info, next_gen).ok());
                            match lv {
                                Some(lv) => {
                                    eng.publish(letter, lv.clone());
                                    eng.run_volume_usn_loop(lv);
                                }
                                None => {
                                    eng.managed.lock().unwrap().remove(&letter);
                                }
                            }
                        });
                    }
                }
            }
        }
    }

    /// Makes `lv` the live index of `letter` and tells watchers its entries changed.
    fn publish(&self, letter: u8, lv: Arc<LiveVolume>) {
        self.volumes.write().unwrap().insert(letter, lv);
        self.changes.volume_changed(letter);
    }

    /// Drops a volume that went away; its loop notices `removed` and exits.
    fn retire_volume(&self, letter: u8) {
        self.managed.lock().unwrap().remove(&letter);
        let removed = self.volumes.write().unwrap().remove(&letter);
        if removed.is_some() {
            self.changes.volume_changed(letter);
        }
        if let Some(lv) = removed {
            lv.removed.store(true, Ordering::SeqCst);
            lv.rescan_requested.store(false, Ordering::SeqCst);
            if let Some(t) = self.tailers.lock().unwrap().get(&letter) {
                t.interrupt_read();
            }
        }
        self.vis_cache.lock().unwrap().retain(|k, _| k.1 != letter);
    }

    /// Registers a walked volume and runs its loop on a new thread.
    fn start_walk_volume(self: &Arc<Self>, letter: u8, info: WalkInfo) {
        match self.managed.lock().unwrap().entry(letter) {
            Entry::Occupied(_) => return,
            Entry::Vacant(v) => {
                v.insert(info.serial);
            }
        }
        let warm = self.try_warm_load_volume(letter, VolKind::Walk(info));
        if let Some(lv) = &warm {
            self.publish(letter, lv.clone());
        }
        let eng = self.clone();
        thread::spawn(move || eng.run_walk_loop(letter, info, warm));
    }

    /// Walks the volume into a new snapshot generation; None when the contents still have `digest`,
    /// which is updated otherwise.
    fn rebuild_walk_volume(
        &self,
        letter: u8,
        info: WalkInfo,
        prev: Option<&Arc<LiveVolume>>,
        digest: &mut Option<u64>,
    ) -> io::Result<Option<Arc<LiveVolume>>> {
        let _build = self.build_lock.lock().unwrap_or_else(|e| e.into_inner());
        let walked = walk::walk_volume(letter, info.acls, &self.shutdown)?;
        if prev.is_some() && *digest == Some(walked.digest) {
            return Ok(None);
        }
        *digest = None;
        let generation = prev
            .map(|p| p.snap.generation)
            .or_else(|| read_current_generation(&self.data_dir, letter))
            .unwrap_or(0)
            + 1;
        let sp = snap_path(&self.data_dir, letter, generation);
        write_snapshot(&sp, letter, info.serial, 0, 0, walked.entries.as_slice())?;
        let n = walked.entries.len();
        drop(walked.entries);
        write_current_generation(&self.data_dir, letter, generation)?;
        let snap = Arc::new(SnapshotView::open(sp, generation)?);
        self.sd_cache.replace_volume(letter, walked.sds);
        let lv = Arc::new(LiveVolume {
            letter,
            kind: VolKind::Walk(info),
            snap,
            overlay: RwLock::new(DeltaOverlay::new(n, 0)),
            sync_state: Mutex::new(SyncState::InSync),
            last_wal_flush: Mutex::new(Instant::now()),
            rescan_requested: AtomicBool::new(false),
            removed: AtomicBool::new(false),
        });
        if let Some(p) = prev {
            p.snap.mark_delete_on_drop();
        }
        *digest = Some(walked.digest);
        Ok(Some(lv))
    }

    /// Keeps a walked volume current: fixed volumes are watched and re-walked once changes
    /// settle; removable ones are re-walked periodically so no open handle blocks ejection.
    fn run_walk_loop(self: Arc<Self>, letter: u8, info: WalkInfo, mut lv: Option<Arc<LiveVolume>>) {
        let watcher = if info.removable { None } else { ChangeWatcher::new(letter) };
        let mut dirty_since: Option<Instant> = Some(Instant::now());
        let mut last_change = Instant::now() - WALK_QUIET;
        let mut last_build: Option<(Instant, Duration)> = None;
        let mut digest: Option<u64> = None;
        loop {
            if self.shutdown.load(Ordering::Relaxed)
                || lv.as_ref().is_some_and(|l| l.removed.load(Ordering::SeqCst))
                || self.managed.lock().unwrap().get(&letter) != Some(&info.serial)
            {
                break;
            }
            if lv.as_ref().is_some_and(|l| l.rescan_requested.swap(false, Ordering::AcqRel)) {
                dirty_since.get_or_insert(Instant::now());
                last_build = None;
            }
            // Never spend more than ~10% of the time walking.
            let gap = last_build.map_or(Duration::ZERO, |(_, d)| (d * 10).max(Duration::from_secs(10)));
            let since_build = last_build.map_or(Duration::MAX, |(t, _)| t.elapsed());
            let periodic = info.removable && since_build >= gap.max(Duration::from_secs(60));
            let settled = dirty_since.is_some_and(|t| last_change.elapsed() >= WALK_QUIET || t.elapsed() >= WALK_MAX_DIRTY);
            if (settled || periodic) && since_build >= gap {
                if let Some(l) = &lv {
                    *l.sync_state.lock().unwrap() = SyncState::Building;
                }
                let t0 = Instant::now();
                match self.rebuild_walk_volume(letter, info, lv.as_ref(), &mut digest) {
                    Ok(_) if self.managed.lock().unwrap().get(&letter) != Some(&info.serial) => break,
                    Ok(Some(new_lv)) => {
                        self.publish(letter, new_lv.clone());
                        lv = Some(new_lv);
                    }
                    Ok(None) => {
                        if let Some(l) = &lv {
                            *l.sync_state.lock().unwrap() = SyncState::InSync;
                        }
                    }
                    Err(_) => {
                        if let Some(l) = &lv {
                            *l.sync_state.lock().unwrap() = SyncState::Degraded;
                        }
                    }
                }
                last_build = Some((Instant::now(), t0.elapsed()));
                dirty_since = None;
            }
            let changed = match &watcher {
                Some(w) => w.wait(1000),
                None => {
                    thread::sleep(Duration::from_secs(1));
                    false
                }
            };
            if changed {
                last_change = Instant::now();
                dirty_since.get_or_insert(last_change);
                if let Some(l) = &lv {
                    *l.sync_state.lock().unwrap() = SyncState::CatchingUp;
                }
            }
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

    fn try_warm_load_volume(&self, letter: u8, kind: VolKind) -> Option<Arc<LiveVolume>> {
        let generation = read_current_generation(&self.data_dir, letter)?;
        let sp = snap_path(&self.data_dir, letter, generation);
        let snap = Arc::new(SnapshotView::open(sp, generation).ok()?);
        if snap.header.volume_serial != kind.serial() {
            return None;
        }
        let mut ov = DeltaOverlay::new(snap.entry_count(), snap.header.base_usn);
        let wp = wal_path(&self.data_dir, letter, generation);
        let _ = ov.replay_wal(&snap, &wp);

        Some(Arc::new(LiveVolume {
            letter,
            kind,
            snap,
            overlay: RwLock::new(ov),
            sync_state: Mutex::new(SyncState::CatchingUp),
            last_wal_flush: Mutex::new(Instant::now()),
            rescan_requested: AtomicBool::new(false),
            removed: AtomicBool::new(false),
        }))
    }

    fn cold_build_volume(
        &self,
        letter: u8,
        info: NtfsVolumeInfo,
        generation: u64,
    ) -> io::Result<Arc<LiveVolume>> {
        let _build = self.build_lock.lock().unwrap_or_else(|e| e.into_inner());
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
        drop(entries);
        write_current_generation(&self.data_dir, letter, generation)?;
        let snap = Arc::new(SnapshotView::open(sp, generation)?);
        let ov = DeltaOverlay::new(snap.entry_count(), journal.next_usn);
        Ok(Arc::new(LiveVolume {
            letter,
            kind: VolKind::Ntfs(info),
            snap,
            overlay: RwLock::new(ov),
            sync_state: Mutex::new(SyncState::CatchingUp),
            last_wal_flush: Mutex::new(Instant::now()),
            rescan_requested: AtomicBool::new(false),
            removed: AtomicBool::new(false),
        }))
    }

    fn run_volume_usn_loop(self: Arc<Self>, mut lv: Arc<LiveVolume>) {
        let letter = lv.letter;
        let VolKind::Ntfs(info) = lv.kind else {
            return;
        };
        let tailer = Arc::new(TailerCtl::default());
        tailer.bind_current_thread();
        self.tailers.lock().unwrap().insert(letter, tailer.clone());
        while !self.shutdown.load(Ordering::Relaxed) && !lv.removed.load(Ordering::SeqCst) {
            if lv.rescan_requested.swap(false, Ordering::AcqRel) {
                *lv.sync_state.lock().unwrap() = SyncState::Building;
                let next_gen = lv.snap.generation + 1;
                if let Ok(new_lv) = self.cold_build_volume(letter, info, next_gen) {
                    lv.snap.mark_delete_on_drop();
                    self.publish(letter, new_lv.clone());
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
                if let Ok(new_lv) = self.cold_build_volume(letter, info, next_gen) {
                    lv.snap.mark_delete_on_drop();
                    self.publish(letter, new_lv.clone());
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
            // Files created or renamed but not closed yet: (parent, name) already applied.
            let mut open_upserts: HashMap<u64, (u64, String)> = HashMap::new();

            while !self.shutdown.load(Ordering::Relaxed) {
                // Publish `in_read` before re-checking the flag: either this check sees a rescan
                // request, or the requester sees `in_read` and cancels the blocking read.
                tailer.in_read.store(true, Ordering::SeqCst);
                if lv.rescan_requested.load(Ordering::SeqCst) {
                    tailer.in_read.store(false, Ordering::SeqCst);
                    break;
                }
                let wait_bytes = if caught_up { 1 } else { 0 };
                let read = usn::read_usn_batch(vol_handle.raw(), journal.journal_id, start_usn, wait_bytes);
                tailer.in_read.store(false, Ordering::SeqCst);
                match read {
                    Ok((next_usn, events)) => {
                        let had_events = !events.is_empty();
                        let drained = events.len() < USN_DRAINED_EVENTS;
                        let mut need_size_refresh: Vec<u64> = Vec::new();
                        let mut changes: Vec<Change> = Vec::new();
                        if had_events || next_usn > start_usn {
                            let mut ov = lv.overlay.write().unwrap();
                            apply_usn_events(
                                &mut ov,
                                &lv.snap,
                                letter,
                                events,
                                &mut open_upserts,
                                &mut need_size_refresh,
                                &mut changes,
                            );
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
                            let updates: Vec<(u64, u64, u32, u8, crate::snapshot::ExtMeta)> = need_size_refresh
                                .into_iter()
                                .filter_map(|frn| {
                                    usn::query_file_meta_by_id(vol_handle.raw(), frn)
                                        .map(|(sz, mt, fl, ext)| (frn, sz, mt, fl, ext))
                                })
                                .collect();
                            if !updates.is_empty() {
                                let mut ov = lv.overlay.write().unwrap();
                                for (frn, size, mtime, flags, ext) in updates {
                                    let before = ov.live_state(&lv.snap, frn);
                                    ov.apply_record(
                                        &lv.snap,
                                        WalRecord::MetaUpdate {
                                            frn,
                                            size,
                                            mtime,
                                            flags,
                                            ext,
                                        },
                                        true,
                                    );
                                    let after = ov.live_state(&lv.snap, frn);
                                    if !same_state(before.as_ref(), after.as_ref()) {
                                        changes.push(Change { letter, before, after });
                                    }
                                }
                            }
                        }
                        // After the overlay took them, so a search that already sees a change
                        // never reports a sequence number before it.
                        self.changes.push(changes);

                        if !caught_up && !had_events && next_usn >= journal.next_usn {
                            caught_up = true;
                            *lv.sync_state.lock().unwrap() = SyncState::InSync;
                        }

                        self.maybe_flush_or_compact(&mut lv);

                        if caught_up && !had_events {
                            thread::sleep(USN_BATCH_WINDOW);
                        } else if caught_up && drained {
                            thread::sleep(USN_BATCH_WINDOW);
                        }
                    }
                    Err(UsnError::NeedRescan) => {
                        drop(vol_handle);
                        *lv.sync_state.lock().unwrap() = SyncState::Building;
                        let next_gen = lv.snap.generation + 1;
                        if let Ok(new_lv) = self.cold_build_volume(letter, info, next_gen) {
                            lv.snap.mark_delete_on_drop();
                            self.publish(letter, new_lv.clone());
                            lv = new_lv;
                        }
                        break;
                    }
                    Err(UsnError::Io(_)) => {
                        drop(vol_handle);
                        // A read cancelled for a rescan is not a device error: rebuild right away.
                        if !lv.rescan_requested.load(Ordering::Acquire) {
                            thread::sleep(Duration::from_secs(2));
                        }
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

        let delta_threshold = COMPACT_DELTA_THRESHOLD.max(lv.snap.entry_count() / COMPACT_DELTA_RATIO);
        if delta_len >= delta_threshold
            || meta_len >= delta_threshold
            || wal_bytes >= COMPACT_WAL_BYTES_THRESHOLD
        {
            let _build = self.build_lock.lock().unwrap_or_else(|e| e.into_inner());
            let next_gen = lv.snap.generation + 1;
            let sp = snap_path(&self.data_dir, lv.letter, next_gen);
            // Stream base + overlay straight into the new generation. The read lock only
            // excludes this same USN thread's writers; concurrent searches keep running.
            let (written, last_usn) = {
                let ov = lv.overlay.read().unwrap();
                let merged = MergedSource::new(&lv.snap, &ov);
                let res = write_snapshot(
                    &sp,
                    lv.letter,
                    lv.kind.serial(),
                    lv.snap.header.usn_journal_id,
                    ov.last_usn,
                    &merged,
                )
                .map(|()| merged.len());
                (res, ov.last_usn)
            };
            if let Ok(merged_len) = written {
                if write_current_generation(&self.data_dir, lv.letter, next_gen).is_ok() {
                    if let Ok(new_snap) = SnapshotView::open(sp, next_gen) {
                        lv.snap.mark_delete_on_drop();
                        let new_lv = Arc::new(LiveVolume {
                            letter: lv.letter,
                            kind: lv.kind,
                            snap: Arc::new(new_snap),
                            overlay: RwLock::new(DeltaOverlay::new(merged_len, last_usn)),
                            sync_state: Mutex::new(SyncState::InSync),
                            last_wal_flush: Mutex::new(Instant::now()),
                            rescan_requested: AtomicBool::new(false),
                            removed: AtomicBool::new(false),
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
        for lv in &vols {
            lv.rescan_requested.store(true, Ordering::SeqCst);
        }
        let tailers = self.tailers.lock().unwrap().clone();
        let pairs: Vec<(Arc<LiveVolume>, Arc<TailerCtl>)> = vols
            .into_iter()
            .filter_map(|lv| tailers.get(&lv.letter).cloned().map(|t| (lv, t)))
            .collect();
        // Quiet volumes sit in a journal read that only returns on a new record; keep cancelling
        // until each tailer has picked up its request (retries cover a read that starts just
        // after a cancel).
        thread::spawn(move || {
            for _ in 0..100 {
                let mut pending = false;
                for (lv, t) in &pairs {
                    if lv.rescan_requested.load(Ordering::SeqCst) {
                        pending = true;
                        t.interrupt_read();
                    }
                }
                if !pending {
                    break;
                }
                thread::sleep(Duration::from_millis(50));
            }
        });
    }

    pub fn search(&self, req: &SearchReq, client: &Client, cancel: &AtomicBool) -> SearchResp {
        let t0 = Instant::now();
        // Read before the volumes: the results reflect at least this change.
        let seq = self.changes.seq();
        let key = QueryKey::new(req, client);
        let offset = req.offset as usize;
        let limit = req.limit as usize;
        if let Some(resp) = self.page_from_deep(&key, req.list_id, req.min_seq, offset, limit, t0) {
            return resp;
        }
        let want = offset.saturating_add(limit);
        if want > MAX_TOP_K {
            return self.search_deep(req, key, client, cancel, t0, seq);
        }
        if offset > 0 {
            if let Some(resp) = self.page_from_cache(&key, req.min_seq, offset, limit, t0) {
                return resp;
            }
        }
        // The first page only ranks what it shows; a request for a later page ranks the whole
        // window once and caches it, so the remaining pages are slices instead of full rescans.
        let target_k = if offset > 0 { MAX_TOP_K } else { want.max(1) };
        let prep = self.prepare(req, client, cancel, true);
        let (total_hits, overall_state, mut all_hits) = self.search_top_k(&prep, req, target_k, cancel);
        all_hits.truncate(target_k);
        let start = offset.min(all_hits.len());
        let end = (start + limit).min(all_hits.len());
        let items = all_hits[start..end].to_vec();
        if !cancel.load(Ordering::Relaxed) {
            *self.page_cache.lock().unwrap_or_else(|e| e.into_inner()) = Some(PageCache {
                key,
                at: Instant::now(),
                seq,
                total_hits,
                sync_state: overall_state,
                hits: all_hits,
            });
        }
        SearchResp {
            total_hits,
            sync_state: overall_state,
            elapsed_us: t0.elapsed().as_micros() as u32,
            list_id: 0,
            items,
            change_seq: seq,
        }
    }

    fn page_from_cache(&self, key: &QueryKey, min_seq: u64, offset: usize, limit: usize, t0: Instant) -> Option<SearchResp> {
        let cache = self.page_cache.lock().unwrap_or_else(|e| e.into_inner());
        let c = cache.as_ref()?;
        if c.key != *key || c.seq < min_seq || c.at.elapsed() > PAGE_CACHE_TTL {
            return None;
        }
        // The cached window must cover the requested page (or already hold every hit).
        let want = (offset + limit).min(MAX_TOP_K);
        if c.hits.len() < want && c.hits.len() < c.total_hits as usize {
            return None;
        }
        let start = offset.min(c.hits.len());
        let end = (start + limit).min(c.hits.len());
        Some(SearchResp {
            total_hits: c.total_hits,
            sync_state: c.sync_state,
            elapsed_us: t0.elapsed().as_micros() as u32,
            list_id: 0,
            items: c.hits[start..end].to_vec(),
            change_seq: c.seq,
        })
    }

    /// Drops the expired full list together with the snapshots it pins.
    fn release_expired_list(&self) {
        let mut list = self.deep_list.lock().unwrap_or_else(|e| e.into_inner());
        if list.as_ref().is_some_and(|l| l.at.elapsed() > DEEP_LIST_TTL) {
            *list = None;
        }
    }

    /// Page of the full list the client is paging through, if it is still cached.
    fn page_from_deep(
        &self,
        key: &QueryKey,
        list_id: u32,
        min_seq: u64,
        offset: usize,
        limit: usize,
        t0: Instant,
    ) -> Option<SearchResp> {
        self.release_expired_list();
        let mut guard = self.deep_list.lock().unwrap_or_else(|e| e.into_inner());
        let list = guard.as_mut()?;
        if list_id == 0 || list.id as u32 != list_id || list.key != *key || list.seq < min_seq {
            return None;
        }
        list.at = Instant::now();
        Some(SearchResp {
            total_hits: list.items.len() as u32,
            sync_state: list.sync_state,
            elapsed_us: t0.elapsed().as_micros() as u32,
            list_id: list.id,
            items: deep_page(list, offset, limit),
            change_seq: list.seq,
        })
    }

    /// Collects and sorts every hit, caches the list and returns the requested page of it.
    fn search_deep(
        &self,
        req: &SearchReq,
        key: QueryKey,
        client: &Client,
        cancel: &AtomicBool,
        t0: Instant,
        seq: u64,
    ) -> SearchResp {
        let prep = self.prepare(req, client, cancel, true);
        let vols: Vec<Arc<LiveVolume>> = prep.vols.iter().map(|(lv, _)| lv.clone()).collect();
        let q = prep.vols.first().map(|v| v.1.clone()).unwrap_or_else(|| parse_query_with("", false));
        let mut state = SyncState::InSync;
        let mut items: Vec<DeepItem> = Vec::new();
        {
            let guards: Vec<_> = vols.iter().map(|lv| lv.overlay.read().unwrap()).collect();
            for (slot, ((lv, vq), ov)) in prep.vols.iter().zip(&guards).enumerate() {
                let st = *lv.sync_state.lock().unwrap();
                if sync_state_rank(st) < sync_state_rank(state) {
                    state = st;
                }
                let ids = collect_matches(&lv.snap, ov, vq, cancel);
                items.extend(ids.into_iter().map(|id| DeepItem::new(slot as u8, id)));
            }
            if !cancel.load(Ordering::Relaxed) {
                let refs: Vec<VolRef> =
                    vols.iter().zip(&guards).map(|(lv, ov)| VolRef { base: &lv.snap, overlay: ov }).collect();
                sort_deep(&mut items, &refs, &q, req.sort_field, req.sort_asc, cancel);
            }
        }
        if cancel.load(Ordering::Relaxed) {
            return SearchResp {
                total_hits: 0,
                sync_state: state,
                elapsed_us: 0,
                list_id: 0,
                items: Vec::new(),
                change_seq: 0,
            };
        }
        let id = loop {
            let n = (self.next_list_id.fetch_add(1, Ordering::Relaxed) + 1) as u16;
            if n != 0 {
                break n;
            }
        };
        let list = DeepList { id, key, seq, at: Instant::now(), sync_state: state, vols, q, items };
        let page = deep_page(&list, req.offset as usize, req.limit as usize);
        let total_hits = list.items.len() as u32;
        *self.deep_list.lock().unwrap_or_else(|e| e.into_inner()) = Some(list);
        SearchResp {
            total_hits,
            sync_state: state,
            elapsed_us: t0.elapsed().as_micros() as u32,
            list_id: id,
            items: page,
            change_seq: seq,
        }
    }

    /// Waits until an entry matching the watched query changes after `req.since` (its state
    /// before or after the change matches, the client's folder access and options included),
    /// or until the timeout.
    pub fn watch(&self, req: &WatchReq, client: &Client, cancel: &AtomicBool) -> WatchResp {
        let deadline = Instant::now() + Duration::from_millis(req.timeout_ms as u64);
        // `dupe:` would need a full pass per wakeup; any change to a matching name counts.
        let prep = self.prepare(&req.search, client, cancel, false);
        let mut since = req.since;
        loop {
            let now = Instant::now();
            if now >= deadline || cancel.load(Ordering::Relaxed) || self.shutdown.load(Ordering::Relaxed) {
                return WatchResp { seq: since, changed: false };
            }
            let (seq, changes) = self.changes.wait(since, (deadline - now).min(WATCH_SLICE));
            match changes {
                None => return WatchResp { seq, changed: true },
                Some(cs) if self.any_relevant(&prep, &cs) => return WatchResp { seq, changed: true },
                Some(_) => since = seq,
            }
        }
    }

    fn any_relevant(&self, prep: &Prepared, changes: &[Arc<Change>]) -> bool {
        if changes.is_empty() {
            return false;
        }
        let live: HashMap<u8, Arc<LiveVolume>> = self.volumes.read().unwrap().clone();
        for c in changes {
            let whole_volume = c.before.is_none() && c.after.is_none();
            let Some((_, q)) = prep.vols.iter().find(|(lv, _)| lv.letter == c.letter) else {
                // A drive the query did not cover yet: it counts once it appears.
                let bit = 1u32 << c.letter.to_ascii_uppercase().saturating_sub(b'A');
                if whole_volume && (prep.mask == 0 || prep.mask & bit != 0) {
                    return true;
                }
                continue;
            };
            if whole_volume {
                return true;
            }
            let Some(lv) = live.get(&c.letter) else {
                return true;
            };
            let ov = lv.overlay.read().unwrap();
            let hit = |s: &Option<OverlayEntry>| s.as_ref().is_some_and(|e| state_matches(&lv.snap, &ov, q, e));
            if hit(&c.before) || hit(&c.after) || (moves_folder(c) && uses_paths(q)) {
                return true;
            }
        }
        false
    }

    /// Resolves the target volumes and builds each one's query: the parsed request plus the
    /// option filters, the client's visibility filter and the `dupe:` name set.
    fn prepare(&self, req: &SearchReq, client: &Client, cancel: &AtomicBool, dupe: bool) -> Prepared {
        let parsed = parse_query_with(&req.query, req.flags & SEARCH_PINYIN != 0);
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
        let opts = SearchOptions {
            hide_hidden: req.flags & SEARCH_HIDE_HIDDEN != 0,
            hide_system: req.flags & SEARCH_HIDE_SYSTEM != 0,
            exclude: req.exclude.clone(),
        };
        let mut per: Vec<(Arc<LiveVolume>, ParsedQuery)> = vols
            .into_iter()
            .filter(|lv| {
                let bit = 1u32 << (lv.letter.to_ascii_uppercase().saturating_sub(b'A'));
                effective_mask == 0 || (effective_mask & bit) != 0
            })
            .map(|lv| {
                let extra = self.client_groups(&lv, client);
                let vq = parsed.for_volume(lv.letter, &opts, &extra);
                (lv, vq)
            })
            .collect();
        if parsed.dupe && dupe {
            restrict_to_duplicate_names(&mut per, cancel);
        }
        Prepared { vols: per, mask: effective_mask }
    }

    /// Visibility filter of a client on a volume: entries in folders it may not list are
    /// dropped. No filter when the client may list every folder.
    fn client_groups(&self, lv: &LiveVolume, client: &Client) -> Vec<Vec<QueryAtom>> {
        let Some(token) = &client.token else {
            return Vec::new();
        };
        let key = (client.key, lv.letter);
        let cached = self
            .vis_cache
            .lock()
            .unwrap()
            .get(&key)
            .filter(|c| c.generation == lv.snap.generation && c.at.elapsed() < VISIBILITY_TTL)
            .map(|c| c.vis.clone());
        let vis = match cached {
            Some(v) => v,
            None => {
                let v = {
                    let ov = lv.overlay.read().unwrap();
                    let by_id = matches!(lv.kind, VolKind::Ntfs(_));
                    Arc::new(access::compute_visibility(lv.letter, &lv.snap, &ov, token, &self.sd_cache, by_id))
                };
                let mut m = self.vis_cache.lock().unwrap();
                m.retain(|_, c| c.at.elapsed() < VISIBILITY_TTL);
                m.insert(key, VisEntry { generation: lv.snap.generation, at: Instant::now(), vis: v.clone() });
                v
            }
        };
        if vis.all {
            return Vec::new();
        }
        let pred = Predicate::Visible(VisFn(Arc::new(move |cx, x| vis.visible(cx, x))));
        vec![vec![QueryAtom { negated: false, pred }]]
    }

    /// Globally sorted Top-K hits across volumes plus the total hit count and overall state.
    fn search_top_k(
        &self,
        prep: &Prepared,
        req: &SearchReq,
        target_k: usize,
        cancel: &AtomicBool,
    ) -> (u32, SyncState, Vec<SearchHit>) {
        let per_vol: Vec<(SyncState, u32, Vec<SearchHit>)> = prep
            .vols
            .par_iter()
            .map(|(lv, vq)| {
                let st = *lv.sync_state.lock().unwrap();
                if cancel.load(Ordering::Relaxed) {
                    return (st, 0, Vec::new());
                }
                let ov = lv.overlay.read().unwrap();
                let mut local = Vec::with_capacity(target_k.min(512));
                let cnt = search_volume(
                    &lv.snap,
                    &ov,
                    vq,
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
        (total_hits, overall_state, all_hits)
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

    use crate::snapshot::{RawEntry, write_snapshot};

    fn entry(frn: u64, parent_frn: u64, name: &str, flags: u8) -> RawEntry {
        RawEntry { frn, parent_frn, name: name.into(), size: 10, mtime: 1_000, flags, ext: Default::default() }
    }

    /// F: holding Work\notes.txt and Work\photo.jpg, indexed like a walked volume.
    fn fixture_volume(tag: &str) -> (PathBuf, Arc<LiveVolume>) {
        let dir = std::env::temp_dir().join(format!("sg_eng_{tag}_{}", std::process::id()));
        let _ = fs::remove_dir_all(&dir);
        fs::create_dir_all(&dir).unwrap();
        let sp = dir.join("vol_F.1.snap");
        let entries = [entry(10, 0, "Work", FLAG_IS_DIR), entry(20, 10, "notes.txt", 0), entry(30, 10, "photo.jpg", 0)];
        write_snapshot(&sp, b'F', 1, 1, 100, entries.as_slice()).unwrap();
        let snap = Arc::new(SnapshotView::open(sp, 1).unwrap());
        let lv = Arc::new(LiveVolume {
            letter: b'F',
            kind: VolKind::Walk(WalkInfo { serial: 1, acls: false, removable: false }),
            overlay: RwLock::new(DeltaOverlay::new(snap.entry_count(), 100)),
            snap,
            sync_state: Mutex::new(SyncState::InSync),
            last_wal_flush: Mutex::new(Instant::now()),
            rescan_requested: AtomicBool::new(false),
            removed: AtomicBool::new(false),
        });
        (dir, lv)
    }

    fn upsert(frn: u64, parent_frn: u64, name: &str, closed: bool) -> UsnEvent {
        UsnEvent {
            frn,
            mtime: 2_000,
            action: UsnAction::Upsert { parent_frn, name: name.into(), flags: 0, attrs: 0x20, created: true },
            closed,
        }
    }

    /// Applies events the way the journal loop does and publishes their changes.
    fn journal(eng: &IndexEngine, lv: &LiveVolume, events: Vec<UsnEvent>) -> Vec<u64> {
        let mut refresh = Vec::new();
        let mut changes = Vec::new();
        {
            let mut ov = lv.overlay.write().unwrap();
            apply_usn_events(&mut ov, &lv.snap, lv.letter, events, &mut HashMap::new(), &mut refresh, &mut changes);
        }
        eng.changes.push(changes);
        refresh
    }

    fn search_req(query: &str, offset: u32, min_seq: u64) -> SearchReq {
        SearchReq {
            query: query.into(),
            sort_field: SortField::Name,
            sort_asc: true,
            offset,
            limit: 1,
            volume_mask: 0,
            flags: 0,
            list_id: 0,
            exclude: Vec::new(),
            min_seq,
        }
    }

    #[test]
    fn change_feed_waits_and_reports_lost_baselines() {
        let feed = Arc::new(ChangeFeed::new());
        let s0 = feed.seq();
        let (seq, got) = feed.wait(s0, Duration::from_millis(10));
        assert_eq!((seq, got.unwrap().len()), (s0, 0), "times out without changes");

        let f2 = feed.clone();
        let h = thread::spawn(move || {
            thread::sleep(Duration::from_millis(30));
            f2.volume_changed(b'C');
        });
        let (seq, got) = feed.wait(s0, Duration::from_secs(10));
        h.join().unwrap();
        let got = got.unwrap();
        assert_eq!((seq, got.len(), got[0].letter), (s0 + 1, 1, b'C'), "a push wakes the waiter");

        feed.push(vec![
            Change { letter: b'D', before: None, after: None },
            Change { letter: b'E', before: None, after: None },
        ]);
        let (seq, got) = feed.wait(s0 + 1, Duration::ZERO);
        let letters: Vec<u8> = got.unwrap().iter().map(|c| c.letter).collect();
        assert_eq!((seq, letters), (s0 + 3, vec![b'D', b'E']), "only changes after the baseline");

        for _ in 0..CHANGE_LOG_CAP {
            feed.volume_changed(b'F');
        }
        assert!(feed.wait(s0, Duration::ZERO).1.is_none(), "baseline fell out of the log");
        assert!(feed.wait(feed.seq() + 5, Duration::ZERO).1.is_none(), "baseline from another run");
        assert_eq!(feed.wait(feed.seq() - 1, Duration::ZERO).1.unwrap().len(), 1);
    }

    #[test]
    fn journal_events_show_open_files_once_and_record_changes() {
        let (dir, lv) = fixture_volume("journal");
        let eng = IndexEngine::with_dir(dir.clone());
        let s0 = eng.changes.seq();
        // A download: created, written while open, then closed.
        let refresh = journal(
            &eng,
            &lv,
            vec![
                upsert(40, 10, "big.iso.part", false),
                upsert(40, 10, "big.iso.part", false),
                upsert(40, 10, "big.iso", false),
                upsert(40, 10, "big.iso", true),
                UsnEvent { frn: 30, mtime: 3_000, action: UsnAction::MetaDirty, closed: true },
                UsnEvent { frn: 20, mtime: 3_000, action: UsnAction::Delete, closed: true },
            ],
        );
        // Metadata is re-read for the closed file and the written one, not for open records.
        assert_eq!(refresh, vec![40, 30]);
        let (_, got) = eng.changes.wait(s0, Duration::ZERO);
        let got = got.unwrap();
        let names = |c: &Change| {
            (c.before.as_ref().map(|e| e.name.clone()), c.after.as_ref().map(|e| e.name.clone()))
        };
        let seen: Vec<_> = got.iter().map(|c| names(c)).collect();
        assert_eq!(
            seen,
            vec![
                (None, Some("big.iso.part".into())),
                (Some("big.iso.part".into()), Some("big.iso".into())),
                (Some("notes.txt".into()), None),
            ],
            "the repeated open record and the unchanged close record are not changes"
        );
        let ov = lv.overlay.read().unwrap();
        assert_eq!(ov.live_state(&lv.snap, 40).unwrap().name, "big.iso");
        assert!(ov.live_state(&lv.snap, 20).is_none());
        drop(ov);
        let _ = fs::remove_dir_all(dir);
    }

    #[test]
    fn watch_wakes_for_matching_changes_only() {
        let (dir, lv) = fixture_volume("watch");
        let eng = IndexEngine::with_dir(dir.clone());
        eng.publish(b'F', lv.clone());
        let client = Client { key: 1, token: None };
        let cancel = AtomicBool::new(false);
        let first = eng.search(&search_req("notes", 0, 0), &client, &cancel);
        assert_eq!(first.total_hits, 1);
        let watch = |since: u64, ms: u32| {
            let req = WatchReq { since, timeout_ms: ms, search: search_req("notes", 0, 0) };
            eng.watch(&req, &client, &cancel)
        };

        // Unrelated files come and go: the watch times out, past them.
        journal(&eng, &lv, vec![upsert(50, 10, "clip.mp4", true)]);
        let w = watch(first.change_seq, 50);
        assert!(!w.changed);
        assert_eq!(w.seq, eng.changes.seq());

        // A new match wakes it, as does a match renamed away (its old state matched).
        journal(&eng, &lv, vec![upsert(60, 10, "more notes.md", false)]);
        let w2 = watch(w.seq, 5_000);
        assert!(w2.changed);
        journal(&eng, &lv, vec![upsert(20, 10, "plans.txt", true)]);
        let w3 = watch(w2.seq, 5_000);
        assert!(w3.changed);
        // Moving a folder only matters to queries that look at paths.
        journal(&eng, &lv, vec![UsnEvent {
            frn: 10,
            mtime: 4_000,
            action: UsnAction::Upsert { parent_frn: 0, name: "Job".into(), flags: FLAG_IS_DIR, attrs: 0x10, created: false },
            closed: true,
        }]);
        assert!(!watch(w3.seq, 50).changed);
        let req = WatchReq { since: w3.seq, timeout_ms: 5_000, search: search_req(r"job\ md", 0, 0) };
        assert!(eng.watch(&req, &client, &cancel).changed);
        // A drive the query covers appearing or being rebuilt always counts.
        let s = eng.changes.seq();
        eng.changes.volume_changed(b'G');
        assert!(watch(s, 5_000).changed);
        let _ = fs::remove_dir_all(dir);
    }

    #[test]
    fn cached_pages_honor_min_seq() {
        let (dir, lv) = fixture_volume("minseq");
        let eng = IndexEngine::with_dir(dir.clone());
        eng.publish(b'F', lv.clone());
        let client = Client { key: 1, token: None };
        let cancel = AtomicBool::new(false);
        // Page 2 of "o" (notes.txt, photo.jpg, Work by name) fills the window cache.
        let p = eng.search(&search_req("o", 1, 0), &client, &cancel);
        assert_eq!(p.items[0].name, "photo.jpg");
        journal(&eng, &lv, vec![upsert(70, 10, "alpha.doc", true)]);
        // A client still on the old results keeps paging them ...
        let old = eng.search(&search_req("o", 1, p.change_seq), &client, &cancel);
        assert_eq!((old.items[0].name.as_str(), old.change_seq), ("photo.jpg", p.change_seq));
        // ... one that saw the change gets fresh rows.
        let fresh = eng.search(&search_req("o", 1, eng.changes.seq()), &client, &cancel);
        assert_eq!(fresh.items[0].name, "notes.txt");
        assert!(fresh.change_seq > p.change_seq);
        let _ = fs::remove_dir_all(dir);
    }

    #[test]
    fn sync_state_degraded_outranks_insync() {
        assert!(sync_state_rank(SyncState::Building) < sync_state_rank(SyncState::Degraded));
        assert!(sync_state_rank(SyncState::Degraded) < sync_state_rank(SyncState::CatchingUp));
        assert!(sync_state_rank(SyncState::CatchingUp) < sync_state_rank(SyncState::InSync));
    }
}
