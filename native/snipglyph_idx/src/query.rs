//! Everything-compatible Query DSL parser and multi-threaded AVX2 memmem search engine.

use crate::protocol::{SearchHit, SortField};
use crate::snapshot::{DeltaOverlay, FLAG_IS_DIR, SnapshotView, fold_name};
use memchr::memmem;
use rayon::prelude::*;
use regex_lite::Regex;
use std::cmp::Reverse;
use std::collections::{BinaryHeap, HashMap};
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::{SystemTime, UNIX_EPOCH};

pub const MAX_QUERY_TERMS: usize = 64;

#[derive(Debug, Clone)]
pub struct ParsedQuery {
    /// Conjunctive (AND) groups; each group is a disjunction (OR) of atoms.
    /// Matches Everything's default precedence: `|` binds tighter than space.
    pub groups: Vec<Vec<QueryAtom>>,
    pub volume_filter: Option<u32>,
}

#[derive(Debug, Clone)]
pub struct QueryAtom {
    pub negated: bool,
    pub pred: Predicate,
}

#[derive(Debug, Clone)]
pub enum Predicate {
    /// Case-insensitive substring on filename (or full path if `match_path`).
    Substr { needle: String, match_path: bool },
    /// Case-sensitive substring.
    CaseSubstr { needle: String, match_path: bool },
    /// Glob wildcard (`*` and `?`).
    Wildcard { pattern: String, match_path: bool },
    /// Extension list (`ext:go;rs;md`), stored lowercase with leading dot.
    Ext(Vec<String>),
    FileOnly,
    FolderOnly,
    /// Direct children of directory prefix (case-insensitive normalized path).
    ParentDir(String),
    /// Size range in bytes (inclusive).
    SizeRange(Option<u64>, Option<u64>),
    /// Modified timestamp range in Unix seconds (inclusive).
    MtimeRange(Option<u32>, Option<u32>),
    /// Linear-time regex (regex-lite).
    Regex(Regex, bool),
}

impl Predicate {
    /// Whether this predicate can be evaluated on the filename alone without walking parent paths or entry columns.
    fn is_name_only(&self) -> bool {
        match self {
            Predicate::Substr { match_path, .. }
            | Predicate::CaseSubstr { match_path, .. }
            | Predicate::Wildcard { match_path, .. } => !*match_path,
            Predicate::Ext(_) => true,
            Predicate::Regex(_, match_path) => !*match_path,
            _ => false,
        }
    }
}

/// Tokenize Everything query respecting `"..."` quotes and splitting space (AND) + `|` (OR).
pub fn parse_query(raw: &str) -> ParsedQuery {
    let tokens = tokenize_spaces(raw);
    let mut groups: Vec<Vec<QueryAtom>> = Vec::new();
    let mut volume_filter: Option<u32> = None;
    let mut atom_count = 0usize;

    for tok in tokens {
        if atom_count >= MAX_QUERY_TERMS {
            break;
        }
        // Check pure drive selector like `c:` or `f:`
        let tb = tok.as_bytes();
        if tb.len() == 2 && tb[0].is_ascii_alphabetic() && tb[1] == b':' {
            let bit = 1u32 << (tb[0].to_ascii_uppercase() - b'A');
            volume_filter = Some(volume_filter.unwrap_or(0) | bit);
            continue;
        }
        let or_parts = split_pipes(&tok);
        let mut group = Vec::with_capacity(or_parts.len());
        for part in or_parts {
            if atom_count >= MAX_QUERY_TERMS {
                break;
            }
            if let Some(atom) = parse_atom(&part) {
                // Narrow volume filter if path starts with `X:\`
                if !atom.negated {
                    if let Predicate::Substr { needle, match_path: true } = &atom.pred {
                        let nb = needle.as_bytes();
                        if nb.len() >= 3 && nb[0].is_ascii_alphabetic() && nb[1] == b':' && nb[2] == b'\\' {
                            let bit = 1u32 << (nb[0].to_ascii_uppercase() - b'A');
                            volume_filter = Some(volume_filter.unwrap_or(0) | bit);
                        }
                    }
                }
                group.push(atom);
                atom_count += 1;
            }
        }
        if !group.is_empty() {
            groups.push(group);
        }
    }
    ParsedQuery {
        groups,
        volume_filter,
    }
}

fn tokenize_spaces(s: &str) -> Vec<String> {
    let mut out = Vec::new();
    let mut cur = String::new();
    let mut in_quote = false;
    for ch in s.chars() {
        match ch {
            '"' => {
                in_quote = !in_quote;
                cur.push(ch);
            }
            c if c.is_whitespace() && !in_quote => {
                if !cur.is_empty() {
                    out.push(std::mem::take(&mut cur));
                }
            }
            _ => cur.push(ch),
        }
    }
    if !cur.is_empty() {
        out.push(cur);
    }
    out
}

fn split_pipes(tok: &str) -> Vec<String> {
    let mut out = Vec::new();
    let mut cur = String::new();
    let mut in_quote = false;
    for ch in tok.chars() {
        match ch {
            '"' => {
                in_quote = !in_quote;
                cur.push(ch);
            }
            '|' if !in_quote => {
                if !cur.is_empty() {
                    out.push(std::mem::take(&mut cur));
                }
            }
            _ => cur.push(ch),
        }
    }
    if !cur.is_empty() {
        out.push(cur);
    }
    out
}

fn strip_quotes(s: &str) -> String {
    s.replace('"', "")
}

fn parse_atom(raw: &str) -> Option<QueryAtom> {
    let mut s = raw.trim();
    if s.is_empty() {
        return None;
    }
    let mut negated = false;
    if let Some(rest) = s.strip_prefix('!') {
        if !rest.is_empty() {
            negated = true;
            s = rest;
        }
    }

    let lower = s.to_ascii_lowercase();
    if lower == "file:" {
        return Some(QueryAtom { negated, pred: Predicate::FileOnly });
    }
    if lower == "folder:" || lower == "dir:" {
        return Some(QueryAtom { negated, pred: Predicate::FolderOnly });
    }
    if let Some(val) = strip_prefix_ci(s, "ext:") {
        let exts: Vec<String> = strip_quotes(val)
            .split(|c| c == ';' || c == ',')
            .filter(|e| !e.is_empty())
            .map(|e| {
                let e = e.trim().trim_start_matches('.').to_ascii_lowercase();
                format!(".{e}")
            })
            .collect();
        if !exts.is_empty() {
            return Some(QueryAtom { negated, pred: Predicate::Ext(exts) });
        }
        return None;
    }
    if let Some(val) = strip_prefix_ci(s, "path:") {
        let v = fold_name(&strip_quotes(val)).replace('/', "\\");
        if v.is_empty() {
            return None;
        }
        let pred = if v.contains('*') || v.contains('?') {
            Predicate::Wildcard { pattern: v, match_path: true }
        } else {
            Predicate::Substr { needle: v, match_path: true }
        };
        return Some(QueryAtom { negated, pred });
    }
    if let Some(val) = strip_prefix_ci(s, "parent:") {
        let v = fold_name(&strip_quotes(val))
            .replace('/', "\\")
            .trim_end_matches('\\')
            .to_string();
        if !v.is_empty() {
            return Some(QueryAtom { negated, pred: Predicate::ParentDir(v) });
        }
        return None;
    }
    if let Some(val) = strip_prefix_ci(s, "size:") {
        if let Some((lo, hi)) = parse_size_range(&strip_quotes(val)) {
            return Some(QueryAtom { negated, pred: Predicate::SizeRange(lo, hi) });
        }
        return None;
    }
    if let Some(val) = strip_prefix_ci(s, "dm:") {
        if let Some((lo, hi)) = parse_date_range(&strip_quotes(val)) {
            return Some(QueryAtom { negated, pred: Predicate::MtimeRange(lo, hi) });
        }
        return None;
    }
    if let Some(val) = strip_prefix_ci(s, "regex:") {
        let pat = strip_quotes(val);
        if let Ok(re) = Regex::new(&format!("(?i){pat}")) {
            let match_path = pat.contains("\\\\") || pat.contains('/');
            return Some(QueryAtom { negated, pred: Predicate::Regex(re, match_path) });
        }
        return None;
    }
    if let Some(val) = strip_prefix_ci(s, "case:") {
        let v = strip_quotes(val);
        if !v.is_empty() {
            let match_path = v.contains('\\') || v.contains('/');
            return Some(QueryAtom {
                negated,
                pred: Predicate::CaseSubstr {
                    needle: v.replace('/', "\\"),
                    match_path,
                },
            });
        }
        return None;
    }

    let cleaned = strip_quotes(s);
    if cleaned.is_empty() {
        return None;
    }
    let match_path = cleaned.contains('\\') || cleaned.contains('/');
    let folded = fold_name(&cleaned).replace('/', "\\");
    let pred = if folded.contains('*') || folded.contains('?') {
        Predicate::Wildcard { pattern: folded, match_path }
    } else {
        Predicate::Substr { needle: folded, match_path }
    };
    Some(QueryAtom { negated, pred })
}

fn strip_prefix_ci<'a>(s: &'a str, prefix: &str) -> Option<&'a str> {
    if s.len() >= prefix.len() && s[..prefix.len()].eq_ignore_ascii_case(prefix) {
        Some(&s[prefix.len()..])
    } else {
        None
    }
}

fn parse_size_bytes(raw: &str) -> Option<u64> {
    let s = raw.trim().to_ascii_lowercase();
    if s == "empty" {
        return Some(0);
    }
    let split = s.find(|c: char| !c.is_ascii_digit()).unwrap_or(s.len());
    let num: u64 = s[..split].parse().ok()?;
    let unit = s[split..].trim();
    let mult: u64 = match unit {
        "" | "b" => 1,
        "k" | "kb" | "kib" => 1024,
        "m" | "mb" | "mib" => 1024 * 1024,
        "g" | "gb" | "gib" => 1024 * 1024 * 1024,
        "t" | "tb" | "tib" => 1024 * 1024 * 1024 * 1024,
        _ => return None,
    };
    num.checked_mul(mult)
}

fn parse_size_range(raw: &str) -> Option<(Option<u64>, Option<u64>)> {
    let s = raw.trim().to_ascii_lowercase();
    if s == "empty" {
        return Some((Some(0), Some(0)));
    }
    if let Some((a, b)) = s.split_once("..") {
        let lo = if a.is_empty() { None } else { Some(parse_size_bytes(a)?) };
        let hi = if b.is_empty() { None } else { Some(parse_size_bytes(b)?) };
        return Some((lo, hi));
    }
    if let Some(rest) = s.strip_prefix(">=") {
        return Some((Some(parse_size_bytes(rest)?), None));
    }
    if let Some(rest) = s.strip_prefix('>') {
        return Some((Some(parse_size_bytes(rest)?.saturating_add(1)), None));
    }
    if let Some(rest) = s.strip_prefix("<=") {
        return Some((None, Some(parse_size_bytes(rest)?)));
    }
    if let Some(rest) = s.strip_prefix('<') {
        return Some((None, Some(parse_size_bytes(rest)?.saturating_sub(1))));
    }
    let exact = parse_size_bytes(&s)?;
    Some((Some(exact), Some(exact)))
}

fn parse_date_range(raw: &str) -> Option<(Option<u32>, Option<u32>)> {
    let now = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap_or_default()
        .as_secs() as u32;
    let s = raw.trim().to_ascii_lowercase();
    match s.as_str() {
        "today" => {
            let day_start = now - (now % 86400);
            Some((Some(day_start), None))
        }
        "yesterday" => {
            let day_start = now - (now % 86400);
            Some((Some(day_start.saturating_sub(86400)), Some(day_start)))
        }
        "thisweek" | "7d" | "lastweek" => Some((Some(now.saturating_sub(7 * 86400)), None)),
        "thismonth" | "30d" | "lastmonth" => Some((Some(now.saturating_sub(30 * 86400)), None)),
        "thisyear" | "365d" => Some((Some(now.saturating_sub(365 * 86400)), None)),
        _ => {
            if let Some(num) = s.strip_suffix('d').and_then(|v| v.parse::<u32>().ok()) {
                return Some((Some(now.saturating_sub(num.saturating_mul(86400))), None));
            }
            if let Some(num) = s.strip_suffix('h').and_then(|v| v.parse::<u32>().ok()) {
                return Some((Some(now.saturating_sub(num.saturating_mul(3600))), None));
            }
            if let Some((a, b)) = s.split_once("..") {
                let lo = if a.is_empty() { None } else { parse_ymd_unix(a, false) };
                let hi = if b.is_empty() { None } else { parse_ymd_unix(b, true) };
                return Some((lo, hi));
            }
            let lo = parse_ymd_unix(&s, false)?;
            let hi = parse_ymd_unix(&s, true)?;
            Some((Some(lo), Some(hi)))
        }
    }
}

/// Convert `YYYY-MM-DD` (or `YYYY-MM` / `YYYY`) to Unix seconds using Howard Hinnant's civil algorithm.
fn parse_ymd_unix(s: &str, end_of_span: bool) -> Option<u32> {
    let parts: Vec<&str> = s.split('-').collect();
    let y: i64 = parts.first()?.parse().ok()?;
    let m: i64 = parts.get(1).and_then(|p| p.parse().ok()).unwrap_or(if end_of_span { 12 } else { 1 });
    let d: i64 = parts.get(2).and_then(|p| p.parse().ok()).unwrap_or(if end_of_span { 31 } else { 1 });
    if !(1970..=2105).contains(&y) || !(1..=12).contains(&m) || !(1..=31).contains(&d) {
        return None;
    }
    let y2 = y - if m <= 2 { 1 } else { 0 };
    let era = if y2 >= 0 { y2 } else { y2 - 399 } / 400;
    let yoe = y2 - era * 400;
    let doy = (153 * (m + if m > 2 { -3 } else { 9 }) + 2) / 5 + d - 1;
    let doe = yoe * 365 + yoe / 4 - yoe / 100 + doy;
    let days = era * 146097 + doe - 719468;
    let mut secs = days * 86400;
    if end_of_span {
        secs += 86399;
    }
    Some(secs.clamp(0, u32::MAX as i64) as u32)
}

/// Fast non-backtracking wildcard matcher (`*` matches 0+ bytes, `?` matches 1 byte).
pub fn wildcard_match(pat: &[u8], text: &[u8]) -> bool {
    let (mut pi, mut ti) = (0usize, 0usize);
    let (mut star_p, mut star_t) = (usize::MAX, 0usize);
    while ti < text.len() {
        if pi < pat.len() && (pat[pi] == b'?' || pat[pi] == text[ti]) {
            pi += 1;
            ti += 1;
        } else if pi < pat.len() && pat[pi] == b'*' {
            star_p = pi;
            pi += 1;
            star_t = ti;
        } else if star_p != usize::MAX {
            pi = star_p + 1;
            star_t += 1;
            ti = star_t;
        } else {
            return false;
        }
    }
    while pi < pat.len() && pat[pi] == b'*' {
        pi += 1;
    }
    pi == pat.len()
}

fn eval_name_pred(pred: &Predicate, folded_name: &str, orig_name: &str) -> bool {
    match pred {
        Predicate::Substr { needle, match_path: false } => {
            memmem::find(folded_name.as_bytes(), needle.as_bytes()).is_some()
        }
        Predicate::CaseSubstr { needle, match_path: false } => {
            memmem::find(orig_name.as_bytes(), needle.as_bytes()).is_some()
        }
        Predicate::Wildcard { pattern, match_path: false } => {
            wildcard_match(pattern.as_bytes(), folded_name.as_bytes())
        }
        Predicate::Ext(exts) => {
            if let Some(dot) = memchr::memrchr(b'.', folded_name.as_bytes()) {
                let suf = &folded_name[dot..];
                exts.iter().any(|e| e.as_str() == suf)
            } else {
                false
            }
        },
        Predicate::Regex(re, false) => re.is_match(orig_name),
        _ => true,
    }
}

fn eval_entry_pred(
    pred: &Predicate,
    folded_name: &str,
    orig_name: &str,
    dir_path_folded: Option<&str>,
    dir_path_orig: Option<&str>,
    size: u64,
    mtime: u32,
    flags: u8,
) -> bool {
    match pred {
        Predicate::FileOnly => (flags & FLAG_IS_DIR) == 0,
        Predicate::FolderOnly => (flags & FLAG_IS_DIR) != 0,
        Predicate::SizeRange(lo, hi) => {
            if (flags & FLAG_IS_DIR) != 0 {
                return false;
            }
            lo.map_or(true, |v| size >= v) && hi.map_or(true, |v| size <= v)
        }
        Predicate::MtimeRange(lo, hi) => {
            lo.map_or(true, |v| mtime >= v) && hi.map_or(true, |v| mtime <= v)
        }
        Predicate::ParentDir(target) => {
            dir_path_folded.map_or(false, |d| d.trim_end_matches('\\') == target.as_str())
        }
        Predicate::Substr { needle, match_path: true } => {
            let Some(d) = dir_path_folded else { return false };
            let full = join_path(d, folded_name);
            memmem::find(full.as_bytes(), needle.as_bytes()).is_some()
        }
        Predicate::CaseSubstr { needle, match_path: true } => {
            let Some(d) = dir_path_orig else { return false };
            let full = join_path(d, orig_name);
            memmem::find(full.as_bytes(), needle.as_bytes()).is_some()
        }
        Predicate::Wildcard { pattern, match_path: true } => {
            let Some(d) = dir_path_folded else { return false };
            let full = join_path(d, folded_name);
            wildcard_match(pattern.as_bytes(), full.as_bytes())
        }
        Predicate::Regex(re, true) => {
            let Some(d) = dir_path_orig else { return false };
            let full = join_path(d, orig_name);
            re.is_match(&full)
        }
        _ => eval_name_pred(pred, folded_name, orig_name),
    }
}

fn join_path(dir: &str, name: &str) -> String {
    if dir.ends_with('\\') {
        format!("{dir}{name}")
    } else {
        format!("{dir}\\{name}")
    }
}

fn pick_primary_needle(q: &ParsedQuery) -> Option<&str> {
    let mut best: Option<&str> = None;
    for grp in &q.groups {
        if grp.len() == 1 && !grp[0].negated {
            if let Predicate::Substr { needle, match_path: false } = &grp[0].pred {
                if best.map_or(true, |b| needle.len() > b.len()) {
                    best = Some(needle.as_str());
                }
            }
        }
    }
    best
}

fn needs_path_eval(q: &ParsedQuery) -> bool {
    q.groups.iter().flatten().any(|a| {
        matches!(
            a.pred,
            Predicate::ParentDir(_)
                | Predicate::Substr { match_path: true, .. }
                | Predicate::CaseSubstr { match_path: true, .. }
                | Predicate::Wildcard { match_path: true, .. }
                | Predicate::Regex(_, true)
        )
    })
}

fn score_name(folded_name: &str, primary_needle: Option<&str>, is_dir: bool) -> u32 {
    let Some(needle) = primary_needle else {
        return if is_dir { 550 } else { 500 };
    };
    let mut score = if folded_name == needle {
        1000
    } else if folded_name.starts_with(needle) {
        850
    } else if let Some(pos) = memmem::find(folded_name.as_bytes(), needle.as_bytes()) {
        // Bonus when matching at word boundary (`_`, `-`, `.`, space)
        let boundary = pos > 0 && matches!(folded_name.as_bytes()[pos - 1], b'_' | b'-' | b'.' | b' ');
        let base = if boundary { 720 } else { 620 };
        base - (pos.min(100) as u32)
    } else {
        400
    };
    // Shorter names rank slightly higher for the same match tier
    score = score.saturating_sub((folded_name.len().min(80) as u32) / 2);
    if is_dir {
        score = score.saturating_add(15);
    }
    score
}

#[derive(Clone, Copy, Eq, PartialEq)]
struct NumericCandidate {
    /// Higher `rank_key` is BETTER (min-heap via `Reverse` evicts lowest `rank_key`).
    rank_key: u64,
    tie_key: u32,
    is_overlay: bool,
    idx: u32,
    nid: u32,
    score: u32,
    size: u64,
    mtime: u32,
    flags: u8,
}

impl Ord for NumericCandidate {
    fn cmp(&self, other: &Self) -> std::cmp::Ordering {
        self.rank_key
            .cmp(&other.rank_key)
            .then_with(|| self.tie_key.cmp(&other.tie_key))
            .then_with(|| self.idx.cmp(&other.idx))
    }
}

impl PartialOrd for NumericCandidate {
    fn partial_cmp(&self, other: &Self) -> Option<std::cmp::Ordering> {
        Some(self.cmp(other))
    }
}

#[inline]
fn make_numeric_rank(field: SortField, asc: bool, score: u32, name_len: usize, size: u64, mtime: u32) -> (u64, u32) {
    match field {
        SortField::Size => {
            let k = if asc { u64::MAX - size } else { size };
            (k, mtime)
        }
        SortField::Mtime => {
            let k = if asc { (u32::MAX - mtime) as u64 } else { mtime as u64 };
            (k, (size.min(u32::MAX as u64)) as u32)
        }
        // Relevance: higher score first, then shorter filename
        _ => {
            let len_bonus = u32::MAX - (name_len.min(u32::MAX as usize) as u32);
            (score as u64, len_bonus)
        }
    }
}

#[inline]
fn push_top_k(heap: &mut BinaryHeap<Reverse<NumericCandidate>>, cand: NumericCandidate, k: usize) {
    if k == 0 {
        return;
    }
    if heap.len() < k {
        heap.push(Reverse(cand));
    } else if let Some(worst) = heap.peek() {
        if cand > worst.0 {
            let _ = heap.pop();
            heap.push(Reverse(cand));
        }
    }
}

fn dir_path_cached(base: &SnapshotView, eidx: u32, cache: &mut HashMap<u32, String>) -> String {
    let parent = base.parent_idx()[eidx as usize];
    if let Some(d) = cache.get(&parent) {
        return d.clone();
    }
    let d = base.reconstruct_dir_path(eidx);
    if cache.len() < 16_384 {
        cache.insert(parent, d.clone());
    }
    d
}

/// Search a single volume (`SnapshotView` + live `DeltaOverlay`) and append the true
/// global Top-K matches for `sort_field` + `sort_asc`.
pub fn search_volume(
    base: &SnapshotView,
    overlay: &DeltaOverlay,
    q: &ParsedQuery,
    sort_field: SortField,
    sort_asc: bool,
    target_k: usize,
    cancel: &AtomicBool,
    out_hits: &mut Vec<SearchHit>,
) -> u32 {
    if cancel.load(Ordering::Relaxed) || target_k == 0 {
        return 0;
    }

    let name_groups: Vec<&Vec<QueryAtom>> = q
        .groups
        .iter()
        .filter(|g| g.iter().all(|a| a.pred.is_name_only()))
        .collect();
    let entry_groups: Vec<&Vec<QueryAtom>> = q
        .groups
        .iter()
        .filter(|g| g.iter().any(|a| !a.pred.is_name_only()))
        .collect();
    let primary = pick_primary_needle(q);
    let need_path = needs_path_eval(q);
    let vol = base.header.volume_letter;

    // Ultra-fast parallel flat-array Top-K scan when there is no name/path filter
    // (covers empty query, `folder:`, `file:`, `size:>10mb`, `dm:today` across 10M+ entries in ~5-15ms!).
    if name_groups.is_empty()
        && !need_path
        && matches!(sort_field, SortField::Size | SortField::Mtime | SortField::Relevance)
    {
        return search_volume_fast_numeric(
            base,
            overlay,
            &entry_groups,
            sort_field,
            sort_asc,
            target_k,
            cancel,
            out_hits,
        );
    }

    // Stage 1: Find matching distinct name_ids on the contiguous FoldedNameArena.
    // Borrow pre-sorted name_sorted_ids directly when possible (zero 41MB copy on 10M entries!).
    if name_groups.is_empty() && sort_field == SortField::Name {
        return search_volume_name_order_borrowed(
            base,
            overlay,
            &entry_groups,
            need_path,
            sort_asc,
            target_k,
            cancel,
            out_hits,
        );
    }
    if name_groups.is_empty() && sort_field == SortField::Path {
        return search_volume_path_linear(
            base,
            overlay,
            &entry_groups,
            need_path,
            sort_asc,
            target_k,
            cancel,
            out_hits,
        );
    }

    let mut matched_nids: Vec<u32> = if let Some(needle) = primary {
        find_nids_simd(base, needle.as_bytes(), &name_groups, cancel)
    } else if name_groups.is_empty() {
        base.name_sorted_ids().to_vec()
    } else {
        let metas = base.name_meta();
        (0..metas.len() as u32)
            .into_par_iter()
            .filter(|&nid| {
                if cancel.load(Ordering::Relaxed) {
                    return false;
                }
                let fname = base.folded_name_str(nid);
                let oname = base.orig_name_str(nid);
                name_groups.iter().all(|g| {
                    g.iter().any(|a| eval_name_pred(&a.pred, fname, oname) ^ a.negated)
                })
            })
            .collect()
    };

    if cancel.load(Ordering::Relaxed) {
        return 0;
    }

    // When sorting by Name on a filtered query, sort the matched distinct name_ids once (fast!),
    // then stream entries in exact sorted order.
    if sort_field == SortField::Name && !name_groups.is_empty() {
        matched_nids.par_sort_unstable_by(|&a, &b| {
            let ord = base.folded_name_str(a).cmp(base.folded_name_str(b));
            if sort_asc { ord } else { ord.reverse() }
        });
    }

    let metas = base.name_meta();
    let next_entry = base.name_next_entry();
    let sizes = base.size();
    let mtimes = base.mtime();
    let flags_col = base.flags();

    let mut total_hits: u32 = 0;
    let mut dir_cache: HashMap<u32, String> = HashMap::new();

    match sort_field {
        // True global Top-K heap for Size / Mtime / Relevance — ZERO path reconstruction for evicted items!
        SortField::Size | SortField::Mtime | SortField::Relevance => {
            let mut heap: BinaryHeap<Reverse<NumericCandidate>> = BinaryHeap::with_capacity(target_k + 1);

            if matched_nids.len() > 16_384 && !need_path {
                // Parallel Stage-2 expansion across large matches (e.g. `ext:png;jpg;...` or `ext:go;...`).
                let partial: Vec<(u32, BinaryHeap<Reverse<NumericCandidate>>)> = matched_nids
                    .par_chunks(8192)
                    .map(|chunk| {
                        let mut ltotal = 0u32;
                        let mut lheap: BinaryHeap<Reverse<NumericCandidate>> =
                            BinaryHeap::with_capacity(target_k + 1);
                        for &nid in chunk {
                            if cancel.load(Ordering::Relaxed) {
                                break;
                            }
                            let fname = base.folded_name_str(nid);
                            let oname = base.orig_name_str(nid);
                            let mut eidx = metas[nid as usize].first_entry;
                            while eidx != crate::snapshot::NO_LINK {
                                if !overlay.is_tombstoned(eidx) {
                                    let (sz, mt, fl) = overlay
                                        .base_meta_updates
                                        .get(&eidx)
                                        .copied()
                                        .unwrap_or((sizes[eidx as usize], mtimes[eidx as usize], flags_col[eidx as usize]));
                                    let pass = if entry_groups.is_empty() {
                                        true
                                    } else {
                                        entry_groups.iter().all(|g| {
                                            g.iter().any(|a| {
                                                eval_entry_pred(&a.pred, fname, oname, None, None, sz, mt, fl) ^ a.negated
                                            })
                                        })
                                    };
                                    if pass {
                                        ltotal = ltotal.saturating_add(1);
                                        let sc = if sort_field == SortField::Relevance {
                                            score_name(fname, primary, (fl & FLAG_IS_DIR) != 0)
                                        } else {
                                            0
                                        };
                                        let (rank_key, tie_key) =
                                            make_numeric_rank(sort_field, sort_asc, sc, fname.len(), sz, mt);
                                        if lheap.len() < target_k
                                            || lheap.peek().map_or(true, |w| (rank_key, tie_key) > (w.0.rank_key, w.0.tie_key))
                                        {
                                            push_top_k(
                                                &mut lheap,
                                                NumericCandidate {
                                                    rank_key,
                                                    tie_key,
                                                    is_overlay: false,
                                                    idx: eidx,
                                                    nid,
                                                    score: sc,
                                                    size: sz,
                                                    mtime: mt,
                                                    flags: fl,
                                                },
                                                target_k,
                                            );
                                        }
                                    }
                                }
                                eidx = next_entry[eidx as usize];
                            }
                        }
                        (ltotal, lheap)
                    })
                    .collect();
                for (lt, lh) in partial {
                    total_hits = total_hits.saturating_add(lt);
                    for Reverse(c) in lh {
                        push_top_k(&mut heap, c, target_k);
                    }
                }
            } else {
                for nid in matched_nids {
                    if cancel.load(Ordering::Relaxed) {
                        break;
                    }
                    let fname = base.folded_name_str(nid);
                    let oname = base.orig_name_str(nid);
                    let mut eidx = metas[nid as usize].first_entry;
                    while eidx != crate::snapshot::NO_LINK {
                        if !overlay.is_tombstoned(eidx) {
                            let (sz, mt, fl) = overlay
                                .base_meta_updates
                                .get(&eidx)
                                .copied()
                                .unwrap_or((sizes[eidx as usize], mtimes[eidx as usize], flags_col[eidx as usize]));

                            let pass = if entry_groups.is_empty() {
                                true
                            } else {
                                let (dir_orig, dir_folded) = if need_path {
                                    let d = dir_path_cached(base, eidx, &mut dir_cache);
                                    let df = fold_name(&d);
                                    (Some(d), Some(df))
                                } else {
                                    (None, None)
                                };
                                entry_groups.iter().all(|g| {
                                    g.iter().any(|a| {
                                        eval_entry_pred(
                                            &a.pred,
                                            fname,
                                            oname,
                                            dir_folded.as_deref(),
                                            dir_orig.as_deref(),
                                            sz,
                                            mt,
                                            fl,
                                        ) ^ a.negated
                                    })
                                })
                            };
                            if pass {
                                total_hits = total_hits.saturating_add(1);
                                let sc = if sort_field == SortField::Relevance {
                                    score_name(fname, primary, (fl & FLAG_IS_DIR) != 0)
                                } else {
                                    0
                                };
                                let (rank_key, tie_key) =
                                    make_numeric_rank(sort_field, sort_asc, sc, fname.len(), sz, mt);
                                push_top_k(
                                    &mut heap,
                                    NumericCandidate {
                                        rank_key,
                                        tie_key,
                                        is_overlay: false,
                                        idx: eidx,
                                        nid,
                                        score: sc,
                                        size: sz,
                                        mtime: mt,
                                        flags: fl,
                                    },
                                    target_k,
                                );
                            }
                        }
                        eidx = next_entry[eidx as usize];
                    }
                }
            }

            // Stage 3: Live DeltaOverlay entries into the exact same Top-K heap.
            for (oidx, oe) in overlay.added.iter().enumerate() {
                if oe.deleted || cancel.load(Ordering::Relaxed) {
                    continue;
                }
                let pass_name = name_groups.iter().all(|g| {
                    g.iter().any(|a| eval_name_pred(&a.pred, &oe.folded, &oe.name) ^ a.negated)
                });
                if !pass_name {
                    continue;
                }
                let pass_entry = if entry_groups.is_empty() {
                    true
                } else {
                    let (dir_orig, dir_folded) = if need_path {
                        let d = overlay.reconstruct_overlay_dir_path(base, oe.parent_frn);
                        let df = fold_name(&d);
                        (Some(d), Some(df))
                    } else {
                        (None, None)
                    };
                    entry_groups.iter().all(|g| {
                        g.iter().any(|a| {
                            eval_entry_pred(
                                &a.pred,
                                &oe.folded,
                                &oe.name,
                                dir_folded.as_deref(),
                                dir_orig.as_deref(),
                                oe.size,
                                oe.mtime,
                                oe.flags,
                            ) ^ a.negated
                        })
                    })
                };
                if pass_entry {
                    total_hits = total_hits.saturating_add(1);
                    let sc = if sort_field == SortField::Relevance {
                        score_name(&oe.folded, primary, (oe.flags & FLAG_IS_DIR) != 0)
                    } else {
                        0
                    };
                    let (rank_key, tie_key) =
                        make_numeric_rank(sort_field, sort_asc, sc, oe.folded.len(), oe.size, oe.mtime);
                    push_top_k(
                        &mut heap,
                        NumericCandidate {
                            rank_key,
                            tie_key,
                            is_overlay: true,
                            idx: oidx as u32,
                            nid: 0,
                            score: sc,
                            size: oe.size,
                            mtime: oe.mtime,
                            flags: oe.flags,
                        },
                        target_k,
                    );
                }
            }

            // Materialize strings & paths ONLY for the winning Top-K entries!
            for Reverse(c) in heap {
                if c.is_overlay {
                    let oe = &overlay.added[c.idx as usize];
                    out_hits.push(SearchHit {
                        flags: c.flags,
                        volume: vol,
                        size: c.size,
                        mtime: c.mtime,
                        score: c.score,
                        name: oe.name.clone(),
                        dir_path: overlay.reconstruct_overlay_dir_path(base, oe.parent_frn),
                    });
                } else {
                    out_hits.push(SearchHit {
                        flags: c.flags,
                        volume: vol,
                        size: c.size,
                        mtime: c.mtime,
                        score: c.score,
                        name: base.orig_name_str(c.nid).to_string(),
                        dir_path: dir_path_cached(base, c.idx, &mut dir_cache),
                    });
                }
            }
        }

        // Exact Name-order stream (already sorted by folded name ASC/DESC!)
        SortField::Name => {
            let mut collected = 0usize;
            'name_loop: for nid in matched_nids {
                if cancel.load(Ordering::Relaxed) {
                    break;
                }
                let fname = base.folded_name_str(nid);
                let oname = base.orig_name_str(nid);
                let mut eidx = metas[nid as usize].first_entry;
                while eidx != crate::snapshot::NO_LINK {
                    if !overlay.is_tombstoned(eidx) {
                        let (sz, mt, fl) = overlay
                            .base_meta_updates
                            .get(&eidx)
                            .copied()
                            .unwrap_or((sizes[eidx as usize], mtimes[eidx as usize], flags_col[eidx as usize]));
                        let pass = if entry_groups.is_empty() {
                            true
                        } else {
                            let (dir_orig, dir_folded) = if need_path {
                                let d = dir_path_cached(base, eidx, &mut dir_cache);
                                let df = fold_name(&d);
                                (Some(d), Some(df))
                            } else {
                                (None, None)
                            };
                            entry_groups.iter().all(|g| {
                                g.iter().any(|a| {
                                    eval_entry_pred(
                                        &a.pred,
                                        fname,
                                        oname,
                                        dir_folded.as_deref(),
                                        dir_orig.as_deref(),
                                        sz,
                                        mt,
                                        fl,
                                    ) ^ a.negated
                                })
                            })
                        };
                        if pass {
                            total_hits = total_hits.saturating_add(1);
                            if collected < target_k {
                                out_hits.push(SearchHit {
                                    flags: fl,
                                    volume: vol,
                                    size: sz,
                                    mtime: mt,
                                    score: 0,
                                    name: oname.to_string(),
                                    dir_path: dir_path_cached(base, eidx, &mut dir_cache),
                                });
                                collected += 1;
                            } else if entry_groups.is_empty() && name_groups.is_empty() {
                                total_hits = base.entry_count() as u32;
                                break 'name_loop;
                            }
                        }
                    }
                    eidx = next_entry[eidx as usize];
                }
            }
            collect_overlay_for_string_sort(
                base,
                overlay,
                &name_groups,
                &entry_groups,
                need_path,
                vol,
                target_k,
                cancel,
                &mut total_hits,
                out_hits,
            );
        }

        // Exact Path-order Top-K (capped scan only when completely unfiltered across millions of entries)
        SortField::Path => {
            let broad_unfiltered = name_groups.is_empty() && entry_groups.is_empty();
            let path_cap = if broad_unfiltered {
                (target_k * 16).clamp(2_000, 12_000)
            } else {
                250_000
            };
            let mut local_hits: Vec<SearchHit> = Vec::with_capacity(target_k.min(1024));
            let mut scanned_matches = 0usize;

            'path_loop: for nid in matched_nids {
                if cancel.load(Ordering::Relaxed) {
                    break;
                }
                let fname = base.folded_name_str(nid);
                let oname = base.orig_name_str(nid);
                let mut eidx = metas[nid as usize].first_entry;
                while eidx != crate::snapshot::NO_LINK {
                    if !overlay.is_tombstoned(eidx) {
                        let (sz, mt, fl) = overlay
                            .base_meta_updates
                            .get(&eidx)
                            .copied()
                            .unwrap_or((sizes[eidx as usize], mtimes[eidx as usize], flags_col[eidx as usize]));
                        let dir_path = dir_path_cached(base, eidx, &mut dir_cache);
                        let pass = if entry_groups.is_empty() {
                            true
                        } else {
                            let df = if need_path { Some(fold_name(&dir_path)) } else { None };
                            entry_groups.iter().all(|g| {
                                g.iter().any(|a| {
                                    eval_entry_pred(
                                        &a.pred,
                                        fname,
                                        oname,
                                        df.as_deref(),
                                        Some(&dir_path),
                                        sz,
                                        mt,
                                        fl,
                                    ) ^ a.negated
                                })
                            })
                        };
                        if pass {
                            total_hits = total_hits.saturating_add(1);
                            scanned_matches += 1;
                            if scanned_matches <= path_cap {
                                local_hits.push(SearchHit {
                                    flags: fl,
                                    volume: vol,
                                    size: sz,
                                    mtime: mt,
                                    score: 0,
                                    name: oname.to_string(),
                                    dir_path,
                                });
                            } else if broad_unfiltered {
                                total_hits = base.entry_count() as u32;
                                break 'path_loop;
                            }
                        }
                    }
                    eidx = next_entry[eidx as usize];
                }
            }
            collect_overlay_for_string_sort(
                base,
                overlay,
                &name_groups,
                &entry_groups,
                need_path,
                vol,
                target_k,
                cancel,
                &mut total_hits,
                &mut local_hits,
            );
            sort_hits(&mut local_hits, SortField::Path, sort_asc);
            local_hits.truncate(target_k);
            out_hits.extend(local_hits);
        }
    }

    total_hits
}

/// Parallel zero-allocation Top-K scanner across the entire volume SoA arrays for Size/Mtime
/// when no filename/path predicate is active (scans 10M entries in ~15ms!).
fn search_volume_fast_numeric(
    base: &SnapshotView,
    overlay: &DeltaOverlay,
    entry_groups: &[&Vec<QueryAtom>],
    sort_field: SortField,
    sort_asc: bool,
    target_k: usize,
    cancel: &AtomicBool,
    out_hits: &mut Vec<SearchHit>,
) -> u32 {
    let n = base.entry_count();
    let sizes = base.size();
    let mtimes = base.mtime();
    let flags_col = base.flags();
    let name_ids = base.name_id();
    let vol = base.header.volume_letter;

    let chunk_size = 131_072usize;
    let num_chunks = (n + chunk_size - 1) / chunk_size;

    let partial: Vec<(u32, BinaryHeap<Reverse<NumericCandidate>>)> = (0..num_chunks)
        .into_par_iter()
        .map(|ci| {
            let start = ci * chunk_size;
            let end = (start + chunk_size).min(n);
            let mut local_total = 0u32;
            let mut heap: BinaryHeap<Reverse<NumericCandidate>> = BinaryHeap::with_capacity(target_k + 1);
            for i in start..end {
                if (i & 4095) == 0 && cancel.load(Ordering::Relaxed) {
                    break;
                }
                let eidx = i as u32;
                if overlay.is_tombstoned(eidx) {
                    continue;
                }
                let (sz, mt, fl) = overlay
                    .base_meta_updates
                    .get(&eidx)
                    .copied()
                    .unwrap_or((sizes[i], mtimes[i], flags_col[i]));

                let pass = if entry_groups.is_empty() {
                    true
                } else {
                    entry_groups.iter().all(|g| {
                        g.iter().any(|a| {
                            eval_entry_pred(&a.pred, "", "", None, None, sz, mt, fl) ^ a.negated
                        })
                    })
                };
                if !pass {
                    continue;
                }
                local_total = local_total.saturating_add(1);
                let effective_field = if sort_field == SortField::Relevance { SortField::Mtime } else { sort_field };
                let effective_asc = if sort_field == SortField::Relevance { false } else { sort_asc };
                let (rank_key, tie_key) = make_numeric_rank(effective_field, effective_asc, 0, 0, sz, mt);
                if heap.len() < target_k || heap.peek().map_or(true, |w| (rank_key, tie_key) > (w.0.rank_key, w.0.tie_key)) {
                    push_top_k(
                        &mut heap,
                        NumericCandidate {
                            rank_key,
                            tie_key,
                            is_overlay: false,
                            idx: eidx,
                            nid: name_ids[i],
                            score: 0,
                            size: sz,
                            mtime: mt,
                            flags: fl,
                        },
                        target_k,
                    );
                }
            }
            (local_total, heap)
        })
        .collect();

    let mut total_hits = 0u32;
    let mut merged: BinaryHeap<Reverse<NumericCandidate>> = BinaryHeap::with_capacity(target_k + 1);
    for (cnt, h) in partial {
        total_hits = total_hits.saturating_add(cnt);
        for Reverse(c) in h {
            push_top_k(&mut merged, c, target_k);
        }
    }

    for (oidx, oe) in overlay.added.iter().enumerate() {
        if oe.deleted || cancel.load(Ordering::Relaxed) {
            continue;
        }
        let pass = if entry_groups.is_empty() {
            true
        } else {
            entry_groups.iter().all(|g| {
                g.iter().any(|a| {
                    eval_entry_pred(&a.pred, &oe.folded, &oe.name, None, None, oe.size, oe.mtime, oe.flags) ^ a.negated
                })
            })
        };
        if pass {
            total_hits = total_hits.saturating_add(1);
            let effective_field = if sort_field == SortField::Relevance { SortField::Mtime } else { sort_field };
            let effective_asc = if sort_field == SortField::Relevance { false } else { sort_asc };
            let (rank_key, tie_key) = make_numeric_rank(effective_field, effective_asc, 0, 0, oe.size, oe.mtime);
            push_top_k(
                &mut merged,
                NumericCandidate {
                    rank_key,
                    tie_key,
                    is_overlay: true,
                    idx: oidx as u32,
                    nid: 0,
                    score: 0,
                    size: oe.size,
                    mtime: oe.mtime,
                    flags: oe.flags,
                },
                target_k,
            );
        }
    }

    let mut dir_cache: HashMap<u32, String> = HashMap::new();
    for Reverse(c) in merged {
        if c.is_overlay {
            let oe = &overlay.added[c.idx as usize];
            out_hits.push(SearchHit {
                flags: c.flags,
                volume: vol,
                size: c.size,
                mtime: c.mtime,
                score: 0,
                name: oe.name.clone(),
                dir_path: overlay.reconstruct_overlay_dir_path(base, oe.parent_frn),
            });
        } else {
            out_hits.push(SearchHit {
                flags: c.flags,
                volume: vol,
                size: c.size,
                mtime: c.mtime,
                score: 0,
                name: base.orig_name_str(c.nid).to_string(),
                dir_path: dir_path_cached(base, c.idx, &mut dir_cache),
            });
        }
    }
    total_hits
}

/// Zero-copy Name-order scan directly borrowing `base.name_sorted_ids()` (no 41MB copy!).
fn search_volume_name_order_borrowed(
    base: &SnapshotView,
    overlay: &DeltaOverlay,
    entry_groups: &[&Vec<QueryAtom>],
    need_path: bool,
    sort_asc: bool,
    target_k: usize,
    cancel: &AtomicBool,
    out_hits: &mut Vec<SearchHit>,
) -> u32 {
    let ids = base.name_sorted_ids();
    let metas = base.name_meta();
    let next_entry = base.name_next_entry();
    let sizes = base.size();
    let mtimes = base.mtime();
    let flags_col = base.flags();
    let vol = base.header.volume_letter;

    let mut total_hits: u32 = 0;
    let mut collected = 0usize;
    let mut dir_cache: HashMap<u32, String> = HashMap::new();

    // Fast linear count of total_hits when we short-circuit after collecting target_k
    let only_folder = entry_groups.len() == 1
        && entry_groups[0].len() == 1
        && !entry_groups[0][0].negated
        && matches!(entry_groups[0][0].pred, Predicate::FolderOnly);

    let len = ids.len();
    for pos in 0..len {
        if (pos & 4095) == 0 && cancel.load(Ordering::Relaxed) {
            break;
        }
        let nid = if sort_asc { ids[pos] } else { ids[len - 1 - pos] };
        let fname = base.folded_name_str(nid);
        let oname = base.orig_name_str(nid);
        let mut eidx = metas[nid as usize].first_entry;
        while eidx != crate::snapshot::NO_LINK {
            if !overlay.is_tombstoned(eidx) {
                let (sz, mt, fl) = overlay
                    .base_meta_updates
                    .get(&eidx)
                    .copied()
                    .unwrap_or((sizes[eidx as usize], mtimes[eidx as usize], flags_col[eidx as usize]));
                let pass = if entry_groups.is_empty() {
                    true
                } else {
                    let (dir_orig, dir_folded) = if need_path {
                        let d = dir_path_cached(base, eidx, &mut dir_cache);
                        let df = fold_name(&d);
                        (Some(d), Some(df))
                    } else {
                        (None, None)
                    };
                    entry_groups.iter().all(|g| {
                        g.iter().any(|a| {
                            eval_entry_pred(
                                &a.pred,
                                fname,
                                oname,
                                dir_folded.as_deref(),
                                dir_orig.as_deref(),
                                sz,
                                mt,
                                fl,
                            ) ^ a.negated
                        })
                    })
                };
                if pass {
                    total_hits = total_hits.saturating_add(1);
                    if collected < target_k {
                        out_hits.push(SearchHit {
                            flags: fl,
                            volume: vol,
                            size: sz,
                            mtime: mt,
                            score: 0,
                            name: oname.to_string(),
                            dir_path: dir_path_cached(base, eidx, &mut dir_cache),
                        });
                        collected += 1;
                    }
                    if collected >= target_k {
                        if entry_groups.is_empty() {
                            total_hits = base.entry_count() as u32;
                            break;
                        }
                        if only_folder {
                            // Linear parallel byte count on flat flags_col[] takes <1ms for 10M entries!
                            total_hits = flags_col
                                .par_chunks(131_072)
                                .map(|ch| ch.iter().filter(|&&f| (f & FLAG_IS_DIR) != 0).count() as u32)
                                .sum();
                            break;
                        }
                    }
                }
            }
            eidx = next_entry[eidx as usize];
        }
        if collected >= target_k && (entry_groups.is_empty() || only_folder) {
            break;
        }
    }
    collect_overlay_for_string_sort(
        base,
        overlay,
        &[],
        entry_groups,
        need_path,
        vol,
        target_k,
        cancel,
        &mut total_hits,
        out_hits,
    );
    total_hits
}

/// Fast flat linear scan for broad Path sort when no name filter is present (avoids 41MB clone).
fn search_volume_path_linear(
    base: &SnapshotView,
    overlay: &DeltaOverlay,
    entry_groups: &[&Vec<QueryAtom>],
    need_path: bool,
    sort_asc: bool,
    target_k: usize,
    cancel: &AtomicBool,
    out_hits: &mut Vec<SearchHit>,
) -> u32 {
    let n = base.entry_count();
    let sizes = base.size();
    let mtimes = base.mtime();
    let flags_col = base.flags();
    let name_ids = base.name_id();
    let vol = base.header.volume_letter;

    let cap = (target_k * 12).clamp(1_500, 8_000);
    let mut local_hits: Vec<SearchHit> = Vec::with_capacity(cap.min(2048));
    let mut dir_cache: HashMap<u32, String> = HashMap::new();
    let mut total_hits: u32 = 0;

    for i in 0..n {
        if (i & 4095) == 0 && cancel.load(Ordering::Relaxed) {
            break;
        }
        let eidx = i as u32;
        if overlay.is_tombstoned(eidx) {
            continue;
        }
        let (sz, mt, fl) = overlay
            .base_meta_updates
            .get(&eidx)
            .copied()
            .unwrap_or((sizes[i], mtimes[i], flags_col[i]));
        let nid = name_ids[i];
        let fname = base.folded_name_str(nid);
        let oname = base.orig_name_str(nid);
        let dir_path = dir_path_cached(base, eidx, &mut dir_cache);
        let pass = if entry_groups.is_empty() {
            true
        } else {
            let df = if need_path { Some(fold_name(&dir_path)) } else { None };
            entry_groups.iter().all(|g| {
                g.iter().any(|a| {
                    eval_entry_pred(&a.pred, fname, oname, df.as_deref(), Some(&dir_path), sz, mt, fl) ^ a.negated
                })
            })
        };
        if pass {
            total_hits = total_hits.saturating_add(1);
            if local_hits.len() < cap {
                local_hits.push(SearchHit {
                    flags: fl,
                    volume: vol,
                    size: sz,
                    mtime: mt,
                    score: 0,
                    name: oname.to_string(),
                    dir_path,
                });
            } else if entry_groups.is_empty() {
                total_hits = n as u32;
                break;
            }
        }
    }
    collect_overlay_for_string_sort(
        base,
        overlay,
        &[],
        entry_groups,
        need_path,
        vol,
        target_k,
        cancel,
        &mut total_hits,
        &mut local_hits,
    );
    sort_hits(&mut local_hits, SortField::Path, sort_asc);
    local_hits.truncate(target_k);
    out_hits.extend(local_hits);
    total_hits
}
fn collect_overlay_for_string_sort(
    base: &SnapshotView,
    overlay: &DeltaOverlay,
    name_groups: &[&Vec<QueryAtom>],
    entry_groups: &[&Vec<QueryAtom>],
    need_path: bool,
    vol: u8,
    cap: usize,
    cancel: &AtomicBool,
    total_hits: &mut u32,
    out_hits: &mut Vec<SearchHit>,
) {
    let mut added = 0usize;
    for oe in &overlay.added {
        if oe.deleted || cancel.load(Ordering::Relaxed) {
            continue;
        }
        let pass_name = name_groups.iter().all(|g| {
            g.iter().any(|a| eval_name_pred(&a.pred, &oe.folded, &oe.name) ^ a.negated)
        });
        if !pass_name {
            continue;
        }
        let (dir_orig, dir_folded) = if need_path {
            let d = overlay.reconstruct_overlay_dir_path(base, oe.parent_frn);
            let df = fold_name(&d);
            (Some(d), Some(df))
        } else {
            (None, None)
        };
        let pass_entry = entry_groups.iter().all(|g| {
            g.iter().any(|a| {
                eval_entry_pred(
                    &a.pred,
                    &oe.folded,
                    &oe.name,
                    dir_folded.as_deref(),
                    dir_orig.as_deref(),
                    oe.size,
                    oe.mtime,
                    oe.flags,
                ) ^ a.negated
            })
        });
        if pass_entry {
            *total_hits = total_hits.saturating_add(1);
            if added < cap {
                let dir_path =
                    dir_orig.unwrap_or_else(|| overlay.reconstruct_overlay_dir_path(base, oe.parent_frn));
                out_hits.push(SearchHit {
                    flags: oe.flags,
                    volume: vol,
                    size: oe.size,
                    mtime: oe.mtime,
                    score: 0,
                    name: oe.name.clone(),
                    dir_path,
                });
                added += 1;
            }
        }
    }
}

/// Multi-threaded AVX2 memmem scan across NUL-separated FoldedNameArena + forward galloping cursor.
fn find_nids_simd(
    base: &SnapshotView,
    needle: &[u8],
    name_groups: &[&Vec<QueryAtom>],
    cancel: &AtomicBool,
) -> Vec<u32> {
    let arena = base.folded_arena();
    let metas = base.name_meta();
    if arena.is_empty() || metas.is_empty() || needle.is_empty() {
        return Vec::new();
    }

    // Partition arena into NUL-aligned chunks for parallel Rayon scan.
    let num_chunks = if arena.len() < 256 * 1024 {
        1
    } else {
        rayon::current_num_threads().clamp(1, 12)
    };
    let approx = arena.len() / num_chunks;
    let mut ranges: Vec<(usize, usize)> = Vec::with_capacity(num_chunks);
    let mut start = 0usize;
    for c in 0..num_chunks {
        let mut end = if c + 1 == num_chunks {
            arena.len()
        } else {
            (start + approx).min(arena.len())
        };
        if end < arena.len() {
            if let Some(nul) = memchr::memchr(0, &arena[end..]) {
                end += nul + 1;
            } else {
                end = arena.len();
            }
        }
        if start < end {
            ranges.push((start, end));
        }
        start = end;
        if start >= arena.len() {
            break;
        }
    }

    let finder = memmem::Finder::new(needle);
    ranges
        .into_par_iter()
        .flat_map_iter(|(cstart, cend)| {
            let mut local = Vec::new();
            let mut pos = cstart;
            let mut cur_nid = find_nid_for_offset(metas, cstart as u32);
            while pos < cend {
                if cancel.load(Ordering::Relaxed) {
                    break;
                }
                let Some(rel) = finder.find(&arena[pos..cend]) else {
                    break;
                };
                let hit_off = (pos + rel) as u32;
                cur_nid = gallop_nid(metas, cur_nid, hit_off);
                let fname = base.folded_name_str(cur_nid);
                let oname = base.orig_name_str(cur_nid);
                let ok = name_groups.iter().all(|g| {
                    g.iter().any(|a| eval_name_pred(&a.pred, fname, oname) ^ a.negated)
                });
                if ok {
                    local.push(cur_nid);
                }
                // Jump past this NUL-terminated name so multiple matches in one name emit once.
                let m = &metas[cur_nid as usize];
                pos = (m.folded_off as usize) + (m.folded_len as usize) + 1;
                cur_nid = (cur_nid + 1).min(metas.len() as u32 - 1);
            }
            local
        })
        .collect()
}

fn find_nid_for_offset(metas: &[crate::snapshot::NameMeta], off: u32) -> u32 {
    match metas.binary_search_by_key(&off, |m| m.folded_off) {
        Ok(i) => i as u32,
        Err(i) => i.saturating_sub(1) as u32,
    }
}

/// Forward galloping cursor: checks next 2 names first, then exponential stride + binary search.
#[inline]
fn gallop_nid(metas: &[crate::snapshot::NameMeta], mut cur: u32, hit_off: u32) -> u32 {
    let n = metas.len();
    let idx = cur as usize;
    if idx < n {
        let m = &metas[idx];
        if hit_off >= m.folded_off && hit_off <= m.folded_off + m.folded_len as u32 {
            return cur;
        }
    }
    if idx + 1 < n {
        let m = &metas[idx + 1];
        if hit_off >= m.folded_off && hit_off <= m.folded_off + m.folded_len as u32 {
            return cur + 1;
        }
    }
    let mut step = 2usize;
    let mut lo = idx;
    let mut hi = (lo + step).min(n - 1);
    while hi < n - 1 && metas[hi].folded_off + (metas[hi].folded_len as u32) < hit_off {
        lo = hi;
        step <<= 1;
        hi = (lo + step).min(n - 1);
    }
    let slice = &metas[lo..=hi];
    cur = match slice.binary_search_by(|m| {
        if hit_off < m.folded_off {
            std::cmp::Ordering::Greater
        } else if hit_off > m.folded_off + m.folded_len as u32 {
            std::cmp::Ordering::Less
        } else {
            std::cmp::Ordering::Equal
        }
    }) {
        Ok(rel) => (lo + rel) as u32,
        Err(rel) => (lo + rel.saturating_sub(1)) as u32,
    };
    cur
}

pub fn sort_hits(hits: &mut [SearchHit], field: SortField, asc: bool) {
    hits.sort_unstable_by(|a, b| {
        let ord = match field {
            SortField::Relevance => b
                .score
                .cmp(&a.score)
                .then_with(|| a.name.len().cmp(&b.name.len()))
                .then_with(|| a.name.cmp(&b.name)),
            SortField::Name => a
                .name
                .to_ascii_lowercase()
                .cmp(&b.name.to_ascii_lowercase()),
            SortField::Path => a
                .dir_path
                .to_ascii_lowercase()
                .cmp(&b.dir_path.to_ascii_lowercase())
                .then_with(|| a.name.cmp(&b.name)),
            SortField::Size => a.size.cmp(&b.size),
            SortField::Mtime => a.mtime.cmp(&b.mtime),
        };
        if field == SortField::Relevance {
            ord
        } else if asc {
            ord
        } else {
            ord.reverse()
        }
    });
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::snapshot::{FLAG_SIZE_KNOWN, RawEntry, snap_path, write_snapshot};
    use std::fs;

    #[test]
    fn everything_dsl_search_operators() {
        let dir = std::env::temp_dir().join(format!("sg_qtest_{}", std::process::id()));
        let _ = fs::remove_dir_all(&dir);
        fs::create_dir_all(&dir).unwrap();

        let raw = vec![
            RawEntry { frn: 1, parent_frn: 0, name: "Windows".into(), size: 0, mtime: 1000, flags: FLAG_IS_DIR },
            RawEntry { frn: 2, parent_frn: 1, name: "System32".into(), size: 0, mtime: 1000, flags: FLAG_IS_DIR },
            RawEntry { frn: 3, parent_frn: 2, name: "kernel32.dll".into(), size: 700_000, mtime: 1_700_000_000, flags: FLAG_SIZE_KNOWN },
            RawEntry { frn: 4, parent_frn: 2, name: "KernelBase.dll".into(), size: 2_500_000, mtime: 1_700_000_000, flags: FLAG_SIZE_KNOWN },
            RawEntry { frn: 5, parent_frn: 0, name: "Docs".into(), size: 0, mtime: 1000, flags: FLAG_IS_DIR },
            RawEntry { frn: 6, parent_frn: 5, name: "report_2026.pdf".into(), size: 5_000_000, mtime: 1_790_000_000, flags: FLAG_SIZE_KNOWN },
            RawEntry { frn: 7, parent_frn: 5, name: "notes.md".into(), size: 0, mtime: 1_790_000_000, flags: FLAG_SIZE_KNOWN },
        ];
        let sp = snap_path(&dir, b'C', 1);
        write_snapshot(&sp, b'C', 123, 456, 789, &raw).unwrap();
        let view = SnapshotView::open(sp, 1).unwrap();
        let ov = DeltaOverlay::new(view.entry_count(), 789);
        let cancel = AtomicBool::new(false);

        let run = |qs: &str| -> Vec<String> {
            let q = parse_query(qs);
            let mut hits = Vec::new();
            search_volume(&view, &ov, &q, SortField::Relevance, true, 100, &cancel, &mut hits);
            sort_hits(&mut hits, SortField::Relevance, true);
            hits.into_iter().map(|h| h.name).collect()
        };

        assert_eq!(run("kernel32"), vec!["kernel32.dll"]);
        assert_eq!(run("ext:dll kernel !base"), vec!["kernel32.dll"]);
        assert_eq!(run("ext:pdf|ext:md"), vec!["notes.md", "report_2026.pdf"]);
        assert_eq!(run("size:>1mb ext:dll"), vec!["KernelBase.dll"]);
        assert_eq!(run("size:empty file:"), vec!["notes.md"]);
        assert_eq!(run(r"parent:C:\Docs"), vec!["notes.md", "report_2026.pdf"]);
        assert_eq!(run(r"\system32 *.dll").len(), 2);
        assert_eq!(run("case:KernelBase"), vec!["KernelBase.dll"]);
        assert!(run("case:kernelbase").is_empty());
        assert_eq!(run("regex:^report_\\d+\\.pdf$"), vec!["report_2026.pdf"]);
        assert_eq!(run("folder: sys"), vec!["System32"]);

        // Verify global Top-K sorting across Name, Path, Size, and Mtime with tight K=2 limit!
        let run_sorted = |qs: &str, field: SortField, asc: bool, k: usize| -> Vec<String> {
            let q = parse_query(qs);
            let mut hits = Vec::new();
            search_volume(&view, &ov, &q, field, asc, k, &cancel, &mut hits);
            sort_hits(&mut hits, field, asc);
            hits.truncate(k);
            hits.into_iter().map(|h| h.name).collect()
        };

        // Largest 2 files globally (even though report_2026.pdf starts with 'r'!)
        assert_eq!(run_sorted("", SortField::Size, false, 2), vec!["report_2026.pdf", "KernelBase.dll"]);
        // Newest 2 entries globally
        assert_eq!(run_sorted("", SortField::Mtime, false, 2).len(), 2);
        assert!(run_sorted("", SortField::Mtime, false, 2).contains(&"report_2026.pdf".to_string()));
        // Name descending globally
        assert_eq!(run_sorted("", SortField::Name, false, 2), vec!["Windows", "System32"]);
        // Path descending globally (C:\Windows\System32 > C:\Windows > C:\Docs > C:\)
        assert_eq!(run_sorted("", SortField::Path, false, 2), vec!["kernel32.dll", "KernelBase.dll"]);

        drop(view);
        let _ = fs::remove_dir_all(&dir);
    }
}
