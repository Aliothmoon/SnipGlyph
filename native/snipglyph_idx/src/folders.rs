//! Folder terms (`parent:`, excluded folders) resolved once per search against a volume's live
//! tree, so entries are tested by parent index instead of by rebuilding their paths.

use crate::query::{Cx, Ext, ParsedQuery, Predicate, QueryAtom};
use crate::snapshot::{NO_LINK, ROOT_PARENT};
use std::sync::Arc;
use std::sync::atomic::{AtomicU8, Ordering};

/// Longer parent chains are corrupt cycles; path reconstruction stops at the same depth.
const MAX_DEPTH: usize = 128;

const UNKNOWN: u8 = 0;
const OUTSIDE: u8 = 1;
const INSIDE: u8 = 2;

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum Node {
    Root,
    Base(u32),
    Added(u32),
    /// Deleted folder: whatever still points at it has no path.
    Gone,
}

fn node_of_base(cx: &Cx, idx: u32) -> Node {
    if !cx.overlay.has_dir_mutations || !cx.overlay.is_tombstoned(idx) {
        return Node::Base(idx);
    }
    match cx.overlay.frn_to_added.get(&cx.base.frn()[idx as usize]) {
        Some(&ai) if !cx.overlay.added[ai as usize].deleted => Node::Added(ai),
        _ => Node::Gone,
    }
}

fn parent_of_base(cx: &Cx, idx: u32) -> Node {
    let parents = cx.base.parent_idx();
    match parents[idx as usize] {
        ROOT_PARENT => Node::Root,
        p if (p as usize) < parents.len() => node_of_base(cx, p),
        _ => Node::Root,
    }
}

fn node_of_frn(cx: &Cx, frn: u64) -> Node {
    if let Some(&ai) = cx.overlay.frn_to_added.get(&frn) {
        return if cx.overlay.added[ai as usize].deleted { Node::Gone } else { Node::Added(ai) };
    }
    cx.base.lookup_frn(frn).map_or(Node::Root, |idx| node_of_base(cx, idx))
}

/// The entries found at one path of a volume (several when names differ only in case).
#[derive(Debug)]
pub struct Folder {
    nodes: Vec<Node>,
    /// Match everything at or below the path instead of its direct children.
    subtree: bool,
    /// Per base folder, whether it lies at or below the path; filled in as entries are tested.
    inside: Vec<AtomicU8>,
}

impl Folder {
    fn resolve(cx: &Cx, path: &str, subtree: bool) -> Self {
        let mut parts = path.split('\\');
        let drive = [cx.base.header.volume_letter.to_ascii_lowercase(), b':'];
        let mut nodes = Vec::new();
        if parts.next().is_some_and(|d| d.as_bytes() == drive) {
            nodes.push(Node::Root);
        }
        for name in parts {
            nodes = children_named(cx, &nodes, name);
        }
        let folders = if subtree && !nodes.is_empty() { cx.base.entry_count() } else { 0 };
        Self { nodes, subtree, inside: (0..folders).map(|_| AtomicU8::new(UNKNOWN)).collect() }
    }

    pub fn matches(&self, cx: &Cx, x: Ext) -> bool {
        if self.nodes.is_empty() {
            return false;
        }
        let parent = match x {
            Ext::Base(i) => parent_of_base(cx, i),
            Ext::Overlay(e) => node_of_frn(cx, e.parent_frn),
        };
        if !self.subtree {
            return self.nodes.contains(&parent);
        }
        let is_folder_itself = self.nodes.iter().any(|&n| match (n, x) {
            (Node::Base(a), Ext::Base(b)) => a == b,
            (Node::Added(a), Ext::Overlay(e)) => cx.overlay.added[a as usize].frn == e.frn,
            _ => false,
        });
        is_folder_itself || self.contains(cx, parent)
    }

    fn contains(&self, cx: &Cx, mut node: Node) -> bool {
        let mut walked = [0u32; MAX_DEPTH];
        let mut len = 0;
        let mut found = false;
        for _ in 0..MAX_DEPTH {
            if node == Node::Gone || self.nodes.contains(&node) {
                found = true;
                break;
            }
            node = match node {
                Node::Base(i) => {
                    match self.inside[i as usize].load(Ordering::Relaxed) {
                        UNKNOWN => {}
                        known => {
                            found = known == INSIDE;
                            break;
                        }
                    }
                    walked[len] = i;
                    len += 1;
                    parent_of_base(cx, i)
                }
                Node::Added(i) => node_of_frn(cx, cx.overlay.added[i as usize].parent_frn),
                Node::Root | Node::Gone => break,
            };
        }
        for &i in &walked[..len] {
            self.inside[i as usize].store(if found { INSIDE } else { OUTSIDE }, Ordering::Relaxed);
        }
        found
    }
}

fn children_named(cx: &Cx, parents: &[Node], name: &str) -> Vec<Node> {
    if parents.is_empty() {
        return Vec::new();
    }
    let ids = cx.base.name_sorted_ids();
    let (metas, next) = (cx.base.name_meta(), cx.base.name_next_entry());
    let first = ids.partition_point(|&id| cx.base.folded_name_str(id) < name);
    let mut out = Vec::new();
    for &id in ids[first..].iter().take_while(|&&id| cx.base.folded_name_str(id) == name) {
        let mut idx = metas[id as usize].first_entry;
        while idx != NO_LINK {
            if !cx.overlay.is_tombstoned(idx) && parents.contains(&parent_of_base(cx, idx)) {
                out.push(Node::Base(idx));
            }
            idx = next[idx as usize];
        }
    }
    for (i, e) in cx.overlay.added.iter().enumerate() {
        if !e.deleted && e.folded == name && parents.contains(&node_of_frn(cx, e.parent_frn)) {
            out.push(Node::Added(i as u32));
        }
    }
    out
}

/// `q` with its folder terms resolved on this volume; None when it has none.
pub fn bind(cx: &Cx, q: &ParsedQuery) -> Option<ParsedQuery> {
    let is_folder_term = |a: &QueryAtom| matches!(a.pred, Predicate::ParentDir(_) | Predicate::UnderPath { .. });
    if !q.groups.iter().flatten().any(is_folder_term) {
        return None;
    }
    let mut q = q.clone();
    q.groups.retain_mut(|g| {
        for a in g.iter_mut() {
            let (path, subtree) = match &a.pred {
                Predicate::ParentDir(path) => (path, false),
                Predicate::UnderPath { exact, .. } => (exact, true),
                _ => continue,
            };
            a.pred = Predicate::Folder(Arc::new(Folder::resolve(cx, path, subtree)));
        }
        // Excluding a folder the volume does not have excludes nothing.
        !matches!(g.as_slice(), [QueryAtom { negated: true, pred: Predicate::Folder(f) }] if f.nodes.is_empty())
    });
    Some(q)
}

#[cfg(test)]
mod tests {
    use crate::protocol::SortField;
    use crate::query::{SearchOptions, collect_matches, entry_names, parse_query, search_volume, state_matches};
    use crate::snapshot::{DeltaOverlay, FLAG_IS_DIR, RawEntry, SnapshotView, WalRecord, write_snapshot};
    use std::sync::atomic::AtomicBool;

    #[test]
    fn folder_terms_match_like_full_paths() {
        const DIRS: u64 = 400;
        const FILES: u64 = 4_000;
        let dir = std::env::temp_dir().join(format!("sg_folders_{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&dir);
        let names = ["src", "Src", "docs", "Ünï", "测试", "a"];
        let mut seed = 0x2545_F491_4F6C_DD1Du64;
        let mut next = |n: u64| {
            seed ^= seed << 13;
            seed ^= seed >> 7;
            seed ^= seed << 17;
            seed % n
        };
        let entries: Vec<RawEntry> = (0..DIRS + FILES)
            .map(|i| RawEntry {
                frn: 100 + i,
                parent_frn: if i < 6 { 0 } else { 100 + next(i.min(DIRS)) },
                name: names[next(6) as usize].to_string(),
                size: 1,
                mtime: 1,
                flags: if i < DIRS { FLAG_IS_DIR } else { 0 },
                ext: Default::default(),
            })
            .collect();
        let sp = dir.join("vol_F.1.snap");
        write_snapshot(&sp, b'F', 1, 1, 100, entries.as_slice()).unwrap();
        let view = SnapshotView::open(sp, 1).unwrap();
        let mut ov = DeltaOverlay::new(view.entry_count(), 100);
        // Later folders only ever move below earlier ones, so the tree stays free of cycles.
        for i in 0..200 {
            let is_dir = i % 2 == 0;
            let target = if is_dir { 6 + next(DIRS - 6) } else { DIRS + next(FILES + 500) };
            let rec = WalRecord::Upsert {
                frn: 100 + target,
                parent_frn: if next(10) == 0 { 0 } else { 100 + next(target.min(DIRS)) },
                size: 1,
                mtime: 1,
                flags: if is_dir { FLAG_IS_DIR } else { 0 },
                ext: Default::default(),
                name: names[next(6) as usize].to_string(),
            };
            ov.apply_record(&view, rec, false);
            ov.apply_record(&view, WalRecord::Delete { frn: 100 + DIRS + next(FILES) }, false);
        }
        assert!(ov.has_dir_mutations);

        let cancel = AtomicBool::new(false);
        let none = SearchOptions::default();
        let paths = [r"F:\", r"F:\src", r"f:\SRC\docs", r"F:\a\src", r"F:\docs\a\src\", r"F:\测试", r"F:\Ünï\a", r"F:\src\missing", r"G:\src"];
        let mut queries = Vec::new();
        for p in paths {
            for raw in [format!("parent:{p}"), format!("!parent:{p}"), format!("<parent:{p}|docs>"), format!("parent:{p} src")] {
                queries.push((raw.clone(), parse_query(&raw).for_volume(b'F', &none, &[])));
            }
            let exclude = SearchOptions { exclude: vec![p.to_string(), r"F:\docs\src".into()], ..none.clone() };
            for raw in ["", "src", "file:", r"F:\src\"] {
                queries.push((format!("{raw} without {p}"), parse_query(raw).for_volume(b'F', &exclude, &[])));
            }
        }
        let mut matched = 0;
        for (label, q) in &queries {
            let mut want: Vec<u64> = (100..100 + DIRS + FILES + 500)
                .filter_map(|frn| ov.live_state(&view, frn))
                .filter(|e| state_matches(&view, &ov, q, e))
                .map(|e| e.frn)
                .collect();
            let frn_of = |id| match id {
                crate::query::EntryId::Base(i) => view.frn()[i as usize],
                crate::query::EntryId::Overlay(i) => ov.added[i as usize].frn,
            };
            let found = collect_matches(&view, &ov, q, &cancel);
            assert!(found.iter().all(|&id| !entry_names(&view, &ov, id).0.is_empty()));
            let mut got: Vec<u64> = found.into_iter().map(frn_of).collect();
            got.sort_unstable();
            want.sort_unstable();
            assert_eq!(got, want, "{label}");
            for field in [SortField::Relevance, SortField::Name, SortField::Path, SortField::Mtime] {
                let total = search_volume(&view, &ov, q, field, true, 10, &cancel, &mut Vec::new());
                assert_eq!(total as usize, want.len(), "{label} by {field:?}");
            }
            matched += want.len();
        }
        assert!(matched > 10_000);
        drop(view);
        let _ = std::fs::remove_dir_all(&dir);
    }
}
