//! Everything-compatible Query DSL parser and multi-threaded AVX2 memmem search engine.

use crate::protocol::{SearchHit, SortField};
use crate::snapshot::{DeltaOverlay, FLAG_IS_DIR, SnapshotView, fold_name};
use memchr::memmem;
use rayon::prelude::*;
use regex::Regex;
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
        let mut group_vol_mask: u32 = 0;
        let mut all_branches_have_drive = true;
        for part in or_parts {
            if atom_count >= MAX_QUERY_TERMS {
                break;
            }
            if let Some(atom) = parse_atom(&part) {
                let mut branch_drive: Option<u32> = None;
                if !atom.negated {
                    if let Predicate::Substr { needle, match_path: true } = &atom.pred {
                        let nb = needle.as_bytes();
                        if nb.len() >= 3 && nb[0].is_ascii_alphabetic() && nb[1] == b':' && nb[2] == b'\\' {
                            branch_drive = Some(1u32 << (nb[0].to_ascii_uppercase() - b'A'));
                        }
                    }
                }
                if let Some(bit) = branch_drive {
                    group_vol_mask |= bit;
                } else {
                    all_branches_have_drive = false;
                }
                group.push(atom);
                atom_count += 1;
            }
        }
        if !group.is_empty() {
            if all_branches_have_drive && group_vol_mask != 0 {
                volume_filter = Some(match volume_filter {
                    Some(prev) => prev & group_vol_mask,
                    None => group_vol_mask,
                });
            }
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
    if s.as_bytes()
        .get(..prefix.len())
        .is_some_and(|b| b.eq_ignore_ascii_case(prefix.as_bytes()))
    {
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

/// Compute local-timezone midnight (Unix seconds) for `now` so `dm:today` / `dm:yesterday`
/// match the user's local calendar day instead of UTC.
fn local_day_start_unix(now: u32) -> u32 {
    let offset_secs: i64 = local_utc_offset_secs();
    let local_now = (now as i64) + offset_secs;
    let local_midnight = local_now - local_now.rem_euclid(86400);
    (local_midnight - offset_secs).clamp(0, u32::MAX as i64) as u32
}

#[cfg(windows)]
fn local_utc_offset_secs() -> i64 {
    use windows_sys::Win32::System::Time::{GetTimeZoneInformation, TIME_ZONE_INFORMATION};
    let mut tzi: TIME_ZONE_INFORMATION = unsafe { std::mem::zeroed() };
    let id = unsafe { GetTimeZoneInformation(&mut tzi) };
    let bias_mins = match id {
        1 => tzi.Bias as i64 + tzi.StandardBias as i64,
        2 => tzi.Bias as i64 + tzi.DaylightBias as i64,
        _ => tzi.Bias as i64,
    };
    -bias_mins * 60
}

#[cfg(not(windows))]
fn local_utc_offset_secs() -> i64 {
    0
}

fn parse_date_range(raw: &str) -> Option<(Option<u32>, Option<u32>)> {
    let now = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap_or_default()
        .as_secs() as u32;
    let s = raw.trim().to_ascii_lowercase();
    match s.as_str() {
        "today" => {
            let day_start = local_day_start_unix(now);
            Some((Some(day_start), None))
        }
        "yesterday" => {
            let day_start = local_day_start_unix(now);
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
    let mut secs = days * 86400 - local_utc_offset_secs();
    if end_of_span {
        secs += 86399;
    }
    Some(secs.clamp(0, u32::MAX as i64) as u32)
}

/// Fast non-backtracking wildcard matcher (`*` matches 0+ chars, `?` matches 1 Unicode char).
pub fn wildcard_match(pat: &[u8], text: &[u8]) -> bool {
    if pat.is_ascii() && text.is_ascii() {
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
        return pi == pat.len();
    }
    let pchars: Vec<char> = String::from_utf8_lossy(pat).chars().collect();
    let tchars: Vec<char> = String::from_utf8_lossy(text).chars().collect();
    let (mut pi, mut ti) = (0usize, 0usize);
    let (mut star_p, mut star_t) = (usize::MAX, 0usize);
    while ti < tchars.len() {
        if pi < pchars.len() && (pchars[pi] == '?' || pchars[pi] == tchars[ti]) {
            pi += 1;
            ti += 1;
        } else if pi < pchars.len() && pchars[pi] == '*' {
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
    while pi < pchars.len() && pchars[pi] == '*' {
        pi += 1;
    }
    pi == pchars.len()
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

/// Zero-allocation ASCII case-insensitive lexicographical comparison.
#[inline]
fn cmp_ascii_ci(a: &str, b: &str) -> std::cmp::Ordering {
    let ab = a.as_bytes();
    let bb = b.as_bytes();
    let len = ab.len().min(bb.len());
    for i in 0..len {
        let ca = ab[i].to_ascii_lowercase();
        let cb = bb[i].to_ascii_lowercase();
        if ca != cb {
            return ca.cmp(&cb);
        }
    }
    ab.len().cmp(&bb.len())
}

#[cfg(test)]
thread_local! {
    /// Lets tests compare the pruned scan against the exhaustive one on the same data.
    static DISABLE_NAME_PRUNING: std::cell::Cell<bool> = const { std::cell::Cell::new(false) };
}

#[inline]
fn name_pruning_enabled() -> bool {
    #[cfg(test)]
    {
        !DISABLE_NAME_PRUNING.with(|c| c.get())
    }
    #[cfg(not(test))]
    {
        true
    }
}

/// Number of tombstoned base entries whose name id is in `nids` (corrects hit counts taken
/// from per-name totals).
fn tombstoned_entries_with_names(base: &SnapshotView, overlay: &DeltaOverlay, nids: &[u32]) -> u32 {
    let mut wanted = vec![0u64; base.name_meta().len().div_ceil(64)];
    for &nid in nids {
        wanted[(nid as usize) >> 6] |= 1u64 << (nid & 63);
    }
    let name_ids = base.name_id();
    let mut removed = 0u32;
    for (w, &word) in overlay.tombstones.iter().enumerate() {
        let mut bits = word;
        while bits != 0 {
            let idx = w * 64 + bits.trailing_zeros() as usize;
            bits &= bits - 1;
            if let Some(&nid) = name_ids.get(idx) {
                if wanted[(nid as usize) >> 6] & (1u64 << (nid & 63)) != 0 {
                    removed += 1;
                }
            }
        }
    }
    removed
}

#[derive(Clone)]
struct CachedDir {
    orig: String,
    folded: String,
}

fn dir_path_cached<'a>(
    base: &SnapshotView,
    overlay: &DeltaOverlay,
    eidx: u32,
    cache: &'a mut HashMap<u32, Option<CachedDir>>,
) -> Option<&'a CachedDir> {
    let parent = base.parent_idx()[eidx as usize];
    if !cache.contains_key(&parent) {
        let entry = base
            .reconstruct_dir_path_with_overlay(overlay, eidx)
            .map(|orig| {
                let folded = fold_name(&orig);
                CachedDir { orig, folded }
            });
        if cache.len() >= 65_536 {
            cache.clear();
        }
        cache.insert(parent, entry);
    }
    cache.get(&parent).and_then(|o| o.as_ref())
}

#[inline]
fn predicate_needs_path(pred: &Predicate) -> bool {
    matches!(
        pred,
        Predicate::Substr { match_path: true, .. }
            | Predicate::CaseSubstr { match_path: true, .. }
            | Predicate::Wildcard { match_path: true, .. }
            | Predicate::Regex(_, true)
            | Predicate::ParentDir(_)
    )
}

#[inline]
fn group_needs_path(g: &[QueryAtom]) -> bool {
    g.iter().any(|a| predicate_needs_path(&a.pred))
}

#[inline]
fn group_needs_orig_name(g: &[QueryAtom]) -> bool {
    g.iter().any(|a| {
        matches!(
            a.pred,
            Predicate::CaseSubstr { .. } | Predicate::Regex(_, _)
        )
    })
}

/// Candidate for true bounded Top-K `SortField::Path` without collecting 250K SearchHits.
#[derive(Clone)]
struct PathCandidate {
    dir_folded: String,
    name_folded: String,
    sort_asc: bool,
    hit: SearchHit,
}

impl PathCandidate {
    #[inline]
    fn cmp_key(&self, other_dir: &str, other_name: &str) -> std::cmp::Ordering {
        if self.sort_asc {
            other_dir
                .cmp(self.dir_folded.as_str())
                .then_with(|| other_name.cmp(self.name_folded.as_str()))
        } else {
            self.dir_folded
                .as_str()
                .cmp(other_dir)
                .then_with(|| self.name_folded.as_str().cmp(other_name))
        }
    }
}

impl PartialEq for PathCandidate {
    fn eq(&self, other: &Self) -> bool {
        self.dir_folded == other.dir_folded && self.name_folded == other.name_folded
    }
}
impl Eq for PathCandidate {}
impl PartialOrd for PathCandidate {
    fn partial_cmp(&self, other: &Self) -> Option<std::cmp::Ordering> {
        Some(self.cmp(other))
    }
}
impl Ord for PathCandidate {
    fn cmp(&self, other: &Self) -> std::cmp::Ordering {
        self.cmp_key(&other.dir_folded, &other.name_folded)
    }
}

#[inline]
fn path_would_enter_heap(
    heap: &BinaryHeap<Reverse<PathCandidate>>,
    target_k: usize,
    dir_folded: &str,
    name_folded: &str,
    sort_asc: bool,
) -> bool {
    if heap.len() < target_k {
        return true;
    }
    let Some(Reverse(worst)) = heap.peek() else {
        return true;
    };
    let cmp_cand_vs_worst = if sort_asc {
        worst
            .dir_folded
            .as_str()
            .cmp(dir_folded)
            .then_with(|| worst.name_folded.as_str().cmp(name_folded))
    } else {
        dir_folded
            .cmp(worst.dir_folded.as_str())
            .then_with(|| name_folded.cmp(worst.name_folded.as_str()))
    };
    cmp_cand_vs_worst == std::cmp::Ordering::Greater
}

fn push_top_k_path(
    heap: &mut BinaryHeap<Reverse<PathCandidate>>,
    cand: PathCandidate,
    k: usize,
) {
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

    let has_meta_updates = !overlay.base_meta_updates.is_empty();
    let cheap_groups: Vec<&Vec<QueryAtom>> = entry_groups
        .iter()
        .copied()
        .filter(|g| !group_needs_path(g))
        .collect();
    let path_groups: Vec<&Vec<QueryAtom>> = entry_groups
        .iter()
        .copied()
        .filter(|g| group_needs_path(g))
        .collect();
    let need_orig = entry_groups.iter().any(|g| group_needs_orig_name(g));

    let mut total_hits: u32 = 0;
    let mut dir_cache: HashMap<u32, Option<CachedDir>> = HashMap::new();
    // Relevance rank is per-name (plus a fixed directory bonus) when no entry-level predicate
    // applies, so hit counts come from per-name totals and names whose best possible rank
    // cannot beat the current Top-K floor are never expanded entry by entry.
    let count_by_name =
        sort_field == SortField::Relevance && entry_groups.is_empty() && !need_path && name_pruning_enabled();

    match sort_field {
        SortField::Size | SortField::Mtime | SortField::Relevance => {
            let mut heap: BinaryHeap<Reverse<NumericCandidate>> = BinaryHeap::with_capacity(target_k + 1);

            if matched_nids.len() > 8_192 {
                let (ptotal, pheap) = matched_nids
                    .par_chunks(8192)
                    .fold(
                        || {
                            (
                                0u32,
                                BinaryHeap::<Reverse<NumericCandidate>>::with_capacity(target_k + 1),
                                HashMap::<u32, Option<CachedDir>>::new(),
                            )
                        },
                        |(mut ltotal, mut lheap, mut lcache), chunk| {
                            for &nid in chunk {
                                if cancel.load(Ordering::Relaxed) {
                                    break;
                                }
                                let fname = base.folded_name_str(nid);
                                let oname = if need_orig { base.orig_name_str(nid) } else { "" };
                                let base_sc = if sort_field == SortField::Relevance {
                                    score_name(fname, primary, false)
                                } else {
                                    0
                                };
                                if count_by_name {
                                    ltotal = ltotal.saturating_add(metas[nid as usize].count);
                                    let best = make_numeric_rank(
                                        sort_field,
                                        sort_asc,
                                        base_sc.saturating_add(15),
                                        fname.len(),
                                        0,
                                        0,
                                    );
                                    if lheap.len() >= target_k
                                        && lheap.peek().is_some_and(|w| best < (w.0.rank_key, w.0.tie_key))
                                    {
                                        continue;
                                    }
                                }
                                let mut eidx = metas[nid as usize].first_entry;
                                while eidx != crate::snapshot::NO_LINK {
                                    if !overlay.is_tombstoned(eidx) {
                                        let (sz, mt, fl) = if has_meta_updates {
                                            overlay.meta_override(eidx)
                                                .unwrap_or((sizes[eidx as usize], mtimes[eidx as usize], flags_col[eidx as usize]))
                                        } else {
                                            (sizes[eidx as usize], mtimes[eidx as usize], flags_col[eidx as usize])
                                        };
                                        let pass_cheap = cheap_groups.is_empty()
                                            || cheap_groups.iter().all(|g| {
                                                g.iter().any(|a| {
                                                    eval_entry_pred(&a.pred, fname, oname, None, None, sz, mt, fl) ^ a.negated
                                                })
                                            });
                                        if pass_cheap {
                                            let pass_path = if !need_path {
                                                true
                                            } else if let Some(cd) = dir_path_cached(base, overlay, eidx, &mut lcache) {
                                                path_groups.iter().all(|g| {
                                                    g.iter().any(|a| {
                                                        eval_entry_pred(
                                                            &a.pred,
                                                            fname,
                                                            oname,
                                                            Some(&cd.folded),
                                                            Some(&cd.orig),
                                                            sz,
                                                            mt,
                                                            fl,
                                                        ) ^ a.negated
                                                    })
                                                })
                                            } else {
                                                false
                                            };
                                            if pass_path {
                                                if !count_by_name {
                                                    ltotal = ltotal.saturating_add(1);
                                                }
                                                let sc = if sort_field == SortField::Relevance {
                                                    if (fl & FLAG_IS_DIR) != 0 { base_sc.saturating_add(15) } else { base_sc }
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
                                    }
                                    eidx = next_entry[eidx as usize];
                                }
                            }
                            (ltotal, lheap, lcache)
                        },
                    )
                    .map(|(t, h, _)| (t, h))
                    .reduce(
                        || (0u32, BinaryHeap::with_capacity(target_k + 1)),
                        |(t1, mut h1), (t2, h2)| {
                            for Reverse(c) in h2 {
                                push_top_k(&mut h1, c, target_k);
                            }
                            (t1.saturating_add(t2), h1)
                        },
                    );
                let removed = if count_by_name && overlay.tombstone_count > 0 {
                    tombstoned_entries_with_names(base, overlay, &matched_nids)
                } else {
                    0
                };
                total_hits = total_hits.saturating_add(ptotal.saturating_sub(removed));
                heap = pheap;
            } else {
                for nid in matched_nids {
                    if cancel.load(Ordering::Relaxed) {
                        break;
                    }
                    let fname = base.folded_name_str(nid);
                    let oname = if need_orig { base.orig_name_str(nid) } else { "" };
                    let base_sc = if sort_field == SortField::Relevance {
                        score_name(fname, primary, false)
                    } else {
                        0
                    };
                    let mut eidx = metas[nid as usize].first_entry;
                    while eidx != crate::snapshot::NO_LINK {
                        if !overlay.is_tombstoned(eidx) {
                            let (sz, mt, fl) = if has_meta_updates {
                                overlay.meta_override(eidx)
                                    .unwrap_or((sizes[eidx as usize], mtimes[eidx as usize], flags_col[eidx as usize]))
                            } else {
                                (sizes[eidx as usize], mtimes[eidx as usize], flags_col[eidx as usize])
                            };
                            let pass_cheap = cheap_groups.is_empty()
                                || cheap_groups.iter().all(|g| {
                                    g.iter().any(|a| {
                                        eval_entry_pred(&a.pred, fname, oname, None, None, sz, mt, fl) ^ a.negated
                                    })
                                });
                            if pass_cheap {
                                let pass_path = if !need_path {
                                    true
                                } else if let Some(cd) = dir_path_cached(base, overlay, eidx, &mut dir_cache) {
                                    path_groups.iter().all(|g| {
                                        g.iter().any(|a| {
                                            eval_entry_pred(
                                                &a.pred,
                                                fname,
                                                oname,
                                                Some(&cd.folded),
                                                Some(&cd.orig),
                                                sz,
                                                mt,
                                                fl,
                                            ) ^ a.negated
                                        })
                                    })
                                } else {
                                    false
                                };
                                if pass_path {
                                    total_hits = total_hits.saturating_add(1);
                                    let sc = if sort_field == SortField::Relevance {
                                        if (fl & FLAG_IS_DIR) != 0 { base_sc.saturating_add(15) } else { base_sc }
                                    } else {
                                        0
                                    };
                                    let (rank_key, tie_key) =
                                        make_numeric_rank(sort_field, sort_asc, sc, fname.len(), sz, mt);
                                    if heap.len() < target_k
                                        || heap.peek().map_or(true, |w| (rank_key, tie_key) > (w.0.rank_key, w.0.tie_key))
                                    {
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
                            }
                        }
                        eidx = next_entry[eidx as usize];
                    }
                }
            }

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
                let pass_cheap = cheap_groups.is_empty()
                    || cheap_groups.iter().all(|g| {
                        g.iter().any(|a| {
                            eval_entry_pred(&a.pred, &oe.folded, &oe.name, None, None, oe.size, oe.mtime, oe.flags) ^ a.negated
                        })
                    });
                if !pass_cheap {
                    continue;
                }
                let pass_path = if !need_path {
                    true
                } else if let Some(d) = overlay.reconstruct_overlay_dir_path(base, oe.parent_frn) {
                    let df = fold_name(&d);
                    path_groups.iter().all(|g| {
                        g.iter().any(|a| {
                            eval_entry_pred(
                                &a.pred,
                                &oe.folded,
                                &oe.name,
                                Some(&df),
                                Some(&d),
                                oe.size,
                                oe.mtime,
                                oe.flags,
                            ) ^ a.negated
                        })
                    })
                } else {
                    false
                };
                if pass_path {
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

            for Reverse(c) in heap {
                if c.is_overlay {
                    let oe = &overlay.added[c.idx as usize];
                    if let Some(dp) = overlay.reconstruct_overlay_dir_path(base, oe.parent_frn) {
                        out_hits.push(SearchHit {
                            flags: c.flags,
                            volume: vol,
                            size: c.size,
                            mtime: c.mtime,
                            score: c.score,
                            name: oe.name.clone(),
                            dir_path: dp,
                        });
                    }
                } else if let Some(cd) = dir_path_cached(base, overlay, c.idx, &mut dir_cache) {
                    out_hits.push(SearchHit {
                        flags: c.flags,
                        volume: vol,
                        size: c.size,
                        mtime: c.mtime,
                        score: c.score,
                        name: base.orig_name_str(c.nid).to_string(),
                        dir_path: cd.orig.clone(),
                    });
                }
            }
        }

        SortField::Name => {
            let mut collected = 0usize;
            for nid in matched_nids {
                if cancel.load(Ordering::Relaxed) {
                    break;
                }
                let fname = base.folded_name_str(nid);
                let oname = if need_orig { base.orig_name_str(nid) } else { "" };
                let mut eidx = metas[nid as usize].first_entry;
                while eidx != crate::snapshot::NO_LINK {
                    if !overlay.is_tombstoned(eidx) {
                        let (sz, mt, fl) = if has_meta_updates {
                            overlay.meta_override(eidx)
                                .unwrap_or((sizes[eidx as usize], mtimes[eidx as usize], flags_col[eidx as usize]))
                        } else {
                            (sizes[eidx as usize], mtimes[eidx as usize], flags_col[eidx as usize])
                        };
                        let pass_cheap = cheap_groups.is_empty()
                            || cheap_groups.iter().all(|g| {
                                g.iter().any(|a| {
                                    eval_entry_pred(&a.pred, fname, oname, None, None, sz, mt, fl) ^ a.negated
                                })
                            });
                        if pass_cheap {
                            let pass_path = if !need_path {
                                true
                            } else if let Some(cd) = dir_path_cached(base, overlay, eidx, &mut dir_cache) {
                                path_groups.iter().all(|g| {
                                    g.iter().any(|a| {
                                        eval_entry_pred(
                                            &a.pred,
                                            fname,
                                            oname,
                                            Some(&cd.folded),
                                            Some(&cd.orig),
                                            sz,
                                            mt,
                                            fl,
                                        ) ^ a.negated
                                    })
                                })
                            } else {
                                false
                            };
                            if pass_path {
                                total_hits = total_hits.saturating_add(1);
                                if collected < target_k {
                                    if let Some(cd) = dir_path_cached(base, overlay, eidx, &mut dir_cache) {
                                        out_hits.push(SearchHit {
                                            flags: fl,
                                            volume: vol,
                                            size: sz,
                                            mtime: mt,
                                            score: 0,
                                            name: base.orig_name_str(nid).to_string(),
                                            dir_path: cd.orig.clone(),
                                        });
                                        collected += 1;
                                    }
                                }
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
                SortField::Name,
                sort_asc,
                target_k,
                cancel,
                &mut total_hits,
                out_hits,
            );
        }

        SortField::Path => {
            let (ptotal, mut pheap) = matched_nids
                .par_chunks(4096)
                .fold(
                    || {
                        (
                            0u32,
                            BinaryHeap::<Reverse<PathCandidate>>::with_capacity(target_k + 1),
                            HashMap::<u32, Option<CachedDir>>::with_capacity(1024),
                        )
                    },
                    |(mut ltotal, mut lheap, mut lcache), chunk| {
                        for &nid in chunk {
                            if cancel.load(Ordering::Relaxed) {
                                break;
                            }
                            let fname = base.folded_name_str(nid);
                            let oname = if need_orig { base.orig_name_str(nid) } else { "" };
                            let mut eidx = metas[nid as usize].first_entry;
                            while eidx != crate::snapshot::NO_LINK {
                                if !overlay.is_tombstoned(eidx) {
                                    let (sz, mt, fl) = if has_meta_updates {
                                        overlay.meta_override(eidx)
                                            .unwrap_or((sizes[eidx as usize], mtimes[eidx as usize], flags_col[eidx as usize]))
                                    } else {
                                        (sizes[eidx as usize], mtimes[eidx as usize], flags_col[eidx as usize])
                                    };
                                    let pass_cheap = cheap_groups.is_empty()
                                        || cheap_groups.iter().all(|g| {
                                            g.iter().any(|a| {
                                                eval_entry_pred(&a.pred, fname, oname, None, None, sz, mt, fl) ^ a.negated
                                            })
                                        });
                                    if pass_cheap {
                                        if let Some(cd) = dir_path_cached(base, overlay, eidx, &mut lcache) {
                                            let pass_path = !need_path
                                                || path_groups.iter().all(|g| {
                                                    g.iter().any(|a| {
                                                        eval_entry_pred(
                                                            &a.pred,
                                                            fname,
                                                            oname,
                                                            Some(&cd.folded),
                                                            Some(&cd.orig),
                                                            sz,
                                                            mt,
                                                            fl,
                                                        ) ^ a.negated
                                                    })
                                                });
                                            if pass_path {
                                                ltotal = ltotal.saturating_add(1);
                                                if path_would_enter_heap(&lheap, target_k, &cd.folded, fname, sort_asc) {
                                                    push_top_k_path(
                                                        &mut lheap,
                                                        PathCandidate {
                                                            dir_folded: cd.folded.clone(),
                                                            name_folded: fname.to_string(),
                                                            sort_asc,
                                                            hit: SearchHit {
                                                                flags: fl,
                                                                volume: vol,
                                                                size: sz,
                                                                mtime: mt,
                                                                score: 0,
                                                                name: base.orig_name_str(nid).to_string(),
                                                                dir_path: cd.orig.clone(),
                                                            },
                                                        },
                                                        target_k,
                                                    );
                                                }
                                            }
                                        }
                                    }
                                }
                                eidx = next_entry[eidx as usize];
                            }
                        }
                        (ltotal, lheap, lcache)
                    },
                )
                .map(|(t, h, _)| (t, h))
                .reduce(
                    || (0u32, BinaryHeap::with_capacity(target_k + 1)),
                    |(t1, mut h1), (t2, h2)| {
                        for Reverse(c) in h2 {
                            push_top_k_path(&mut h1, c, target_k);
                        }
                        (t1.saturating_add(t2), h1)
                    },
                );
            total_hits = ptotal;
            let mut local_hits: Vec<SearchHit> = pheap.drain().map(|Reverse(c)| c.hit).collect();
            collect_overlay_for_string_sort(
                base,
                overlay,
                &name_groups,
                &entry_groups,
                need_path,
                SortField::Path,
                sort_asc,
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
    let has_meta_updates = !overlay.base_meta_updates.is_empty();
    let effective_field = if sort_field == SortField::Relevance {
        SortField::Mtime
    } else {
        sort_field
    };
    let effective_asc = if sort_field == SortField::Relevance {
        false
    } else {
        sort_asc
    };

    let chunk_size = 131_072usize;
    let num_chunks = (n + chunk_size - 1) / chunk_size;

    let (mut total_hits, mut merged) = (0..num_chunks)
        .into_par_iter()
        .fold(
            || (0u32, BinaryHeap::<Reverse<NumericCandidate>>::with_capacity(target_k + 1)),
            |(mut local_total, mut heap), ci| {
                let start = ci * chunk_size;
                let end = (start + chunk_size).min(n);
                for i in start..end {
                    if (i & 4095) == 0 && cancel.load(Ordering::Relaxed) {
                        break;
                    }
                    let eidx = i as u32;
                    if overlay.is_tombstoned(eidx) {
                        continue;
                    }
                    let (sz, mt, fl) = if has_meta_updates {
                        overlay.meta_override(eidx)
                            .unwrap_or((sizes[i], mtimes[i], flags_col[i]))
                    } else {
                        (sizes[i], mtimes[i], flags_col[i])
                    };

                    if !entry_groups.is_empty() {
                        let pass = entry_groups.iter().all(|g| {
                            g.iter().any(|a| {
                                eval_entry_pred(&a.pred, "", "", None, None, sz, mt, fl) ^ a.negated
                            })
                        });
                        if !pass {
                            continue;
                        }
                    }
                    local_total = local_total.saturating_add(1);
                    let (rank_key, tie_key) =
                        make_numeric_rank(effective_field, effective_asc, 0, 0, sz, mt);
                    if heap.len() < target_k
                        || heap
                            .peek()
                            .map_or(true, |w| (rank_key, tie_key) > (w.0.rank_key, w.0.tie_key))
                    {
                        let sc = if sort_field == SortField::Relevance { mt } else { 0 };
                        push_top_k(
                            &mut heap,
                            NumericCandidate {
                                rank_key,
                                tie_key,
                                is_overlay: false,
                                idx: eidx,
                                nid: name_ids[i],
                                score: sc,
                                size: sz,
                                mtime: mt,
                                flags: fl,
                            },
                            target_k,
                        );
                    }
                }
                (local_total, heap)
            },
        )
        .reduce(
            || (0u32, BinaryHeap::with_capacity(target_k + 1)),
            |(t1, mut h1), (t2, h2)| {
                for Reverse(c) in h2 {
                    push_top_k(&mut h1, c, target_k);
                }
                (t1.saturating_add(t2), h1)
            },
        );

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
            let (rank_key, tie_key) =
                make_numeric_rank(effective_field, effective_asc, 0, 0, oe.size, oe.mtime);
            let sc = if sort_field == SortField::Relevance { oe.mtime } else { 0 };
            push_top_k(
                &mut merged,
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

    let mut dir_cache: HashMap<u32, Option<CachedDir>> = HashMap::new();
    for Reverse(c) in merged {
        if c.is_overlay {
            let oe = &overlay.added[c.idx as usize];
            if let Some(dp) = overlay.reconstruct_overlay_dir_path(base, oe.parent_frn) {
                out_hits.push(SearchHit {
                    flags: c.flags,
                    volume: vol,
                    size: c.size,
                    mtime: c.mtime,
                    score: c.score,
                    name: oe.name.clone(),
                    dir_path: dp,
                });
            }
        } else if let Some(cd) = dir_path_cached(base, overlay, c.idx, &mut dir_cache) {
            out_hits.push(SearchHit {
                flags: c.flags,
                volume: vol,
                size: c.size,
                mtime: c.mtime,
                score: c.score,
                name: base.orig_name_str(c.nid).to_string(),
                dir_path: cd.orig.clone(),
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
    let has_meta_updates = !overlay.base_meta_updates.is_empty();

    let cheap_groups: Vec<&Vec<QueryAtom>> = entry_groups
        .iter()
        .copied()
        .filter(|g| !group_needs_path(g))
        .collect();
    let path_groups: Vec<&Vec<QueryAtom>> = entry_groups
        .iter()
        .copied()
        .filter(|g| group_needs_path(g))
        .collect();
    let need_orig = entry_groups.iter().any(|g| group_needs_orig_name(g));

    let mut total_hits: u32 = 0;
    let mut collected = 0usize;
    let mut dir_cache: HashMap<u32, Option<CachedDir>> = HashMap::new();

    let len = ids.len();
    for pos in 0..len {
        if (pos & 4095) == 0 && cancel.load(Ordering::Relaxed) {
            break;
        }
        let nid = if sort_asc { ids[pos] } else { ids[len - 1 - pos] };
        let fname = base.folded_name_str(nid);
        let oname = if need_orig { base.orig_name_str(nid) } else { "" };
        let mut eidx = metas[nid as usize].first_entry;
        while eidx != crate::snapshot::NO_LINK {
            if !overlay.is_tombstoned(eidx) {
                let (sz, mt, fl) = if has_meta_updates {
                    overlay.meta_override(eidx)
                        .unwrap_or((sizes[eidx as usize], mtimes[eidx as usize], flags_col[eidx as usize]))
                } else {
                    (sizes[eidx as usize], mtimes[eidx as usize], flags_col[eidx as usize])
                };

                let pass_cheap = cheap_groups.is_empty()
                    || cheap_groups.iter().all(|g| {
                        g.iter().any(|a| {
                            eval_entry_pred(&a.pred, fname, oname, None, None, sz, mt, fl) ^ a.negated
                        })
                    });
                if pass_cheap {
                    let pass_path = if !need_path {
                        true
                    } else if let Some(cd) = dir_path_cached(base, overlay, eidx, &mut dir_cache) {
                        path_groups.iter().all(|g| {
                            g.iter().any(|a| {
                                eval_entry_pred(
                                    &a.pred,
                                    fname,
                                    oname,
                                    Some(&cd.folded),
                                    Some(&cd.orig),
                                    sz,
                                    mt,
                                    fl,
                                ) ^ a.negated
                            })
                        })
                    } else {
                        false
                    };
                    if pass_path {
                        if collected < target_k {
                            if let Some(cd) = dir_path_cached(base, overlay, eidx, &mut dir_cache) {
                                total_hits = total_hits.saturating_add(1);
                                out_hits.push(SearchHit {
                                    flags: fl,
                                    volume: vol,
                                    size: sz,
                                    mtime: mt,
                                    score: 0,
                                    name: base.orig_name_str(nid).to_string(),
                                    dir_path: cd.orig.clone(),
                                });
                                collected += 1;
                                if collected >= target_k && !need_path && !need_orig {
                                    let n = base.entry_count();
                                    let exact_total: u32 = if entry_groups.is_empty() {
                                        (n as u32).saturating_sub(overlay.tombstone_count)
                                    } else {
                                        let chunk_sz = 131_072usize;
                                        let nchunks = (n + chunk_sz - 1) / chunk_sz;
                                        (0..nchunks)
                                            .into_par_iter()
                                            .map(|ci| {
                                                let s = ci * chunk_sz;
                                                let e = (s + chunk_sz).min(n);
                                                let mut cnt = 0u32;
                                                for i in s..e {
                                                    let idx = i as u32;
                                                    if overlay.is_tombstoned(idx) {
                                                        continue;
                                                    }
                                                    let (csz, cmt, cfl) = if has_meta_updates {
                                                        overlay.meta_override(idx)
                                                            .unwrap_or((sizes[i], mtimes[i], flags_col[i]))
                                                    } else {
                                                        (sizes[i], mtimes[i], flags_col[i])
                                                    };
                                                    let ok = cheap_groups.iter().all(|g| {
                                                        g.iter().any(|a| {
                                                            eval_entry_pred(&a.pred, "", "", None, None, csz, cmt, cfl)
                                                                ^ a.negated
                                                        })
                                                    });
                                                    if ok {
                                                        cnt = cnt.saturating_add(1);
                                                    }
                                                }
                                                cnt
                                            })
                                            .sum()
                                    };
                                    total_hits = exact_total;
                                    collect_overlay_for_string_sort(
                                        base,
                                        overlay,
                                        &[],
                                        entry_groups,
                                        need_path,
                                        SortField::Name,
                                        sort_asc,
                                        target_k,
                                        cancel,
                                        &mut total_hits,
                                        out_hits,
                                    );
                                    return total_hits;
                                }
                            }
                        } else {
                            total_hits = total_hits.saturating_add(1);
                        }
                    }
                }
            }
            eidx = next_entry[eidx as usize];
        }
    }

    collect_overlay_for_string_sort(
        base,
        overlay,
        &[],
        entry_groups,
        need_path,
        SortField::Name,
        sort_asc,
        target_k,
        cancel,
        &mut total_hits,
        out_hits,
    );
    total_hits
}

/// Parallel true bounded Top-K Path-order scan across ALL entries (no 3.6K truncation!).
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
    let has_meta_updates = !overlay.base_meta_updates.is_empty();

    let cheap_groups: Vec<&Vec<QueryAtom>> = entry_groups
        .iter()
        .copied()
        .filter(|g| !group_needs_path(g))
        .collect();
    let path_groups: Vec<&Vec<QueryAtom>> = entry_groups
        .iter()
        .copied()
        .filter(|g| group_needs_path(g))
        .collect();
    let need_orig = entry_groups.iter().any(|g| group_needs_orig_name(g));

    let chunk_size = 65_536usize;
    let num_chunks = (n + chunk_size - 1) / chunk_size;

    let (mut total_hits, mut merged) = (0..num_chunks)
        .into_par_iter()
        .fold(
            || {
                (
                    0u32,
                    BinaryHeap::<Reverse<PathCandidate>>::with_capacity(target_k + 1),
                    HashMap::<u32, Option<CachedDir>>::with_capacity(4096),
                )
            },
            |(mut local_total, mut heap, mut dir_cache), ci| {
                let start = ci * chunk_size;
                let end = (start + chunk_size).min(n);
                for i in start..end {
                    if (i & 4095) == 0 && cancel.load(Ordering::Relaxed) {
                        break;
                    }
                    let eidx = i as u32;
                    if overlay.is_tombstoned(eidx) {
                        continue;
                    }
                    let (sz, mt, fl) = if has_meta_updates {
                        overlay.meta_override(eidx)
                            .unwrap_or((sizes[i], mtimes[i], flags_col[i]))
                    } else {
                        (sizes[i], mtimes[i], flags_col[i])
                    };

                    let nid = name_ids[i];
                    let fname = base.folded_name_str(nid);
                    let oname = if need_orig { base.orig_name_str(nid) } else { "" };

                    if !cheap_groups.is_empty() {
                        let pass = cheap_groups.iter().all(|g| {
                            g.iter().any(|a| {
                                eval_entry_pred(&a.pred, fname, oname, None, None, sz, mt, fl) ^ a.negated
                            })
                        });
                        if !pass {
                            continue;
                        }
                    }

                    let Some(cd) = dir_path_cached(base, overlay, eidx, &mut dir_cache) else {
                        continue;
                    };

                    if need_path {
                        let pass = path_groups.iter().all(|g| {
                            g.iter().any(|a| {
                                eval_entry_pred(
                                    &a.pred,
                                    fname,
                                    oname,
                                    Some(&cd.folded),
                                    Some(&cd.orig),
                                    sz,
                                    mt,
                                    fl,
                                ) ^ a.negated
                            })
                        });
                        if !pass {
                            continue;
                        }
                    }

                    local_total = local_total.saturating_add(1);
                    if path_would_enter_heap(&heap, target_k, &cd.folded, fname, sort_asc) {
                        push_top_k_path(
                            &mut heap,
                            PathCandidate {
                                dir_folded: cd.folded.clone(),
                                name_folded: fname.to_string(),
                                sort_asc,
                                hit: SearchHit {
                                    flags: fl,
                                    volume: vol,
                                    size: sz,
                                    mtime: mt,
                                    score: 0,
                                    name: base.orig_name_str(nid).to_string(),
                                    dir_path: cd.orig.clone(),
                                },
                            },
                            target_k,
                        );
                    }
                }
                (local_total, heap, dir_cache)
            },
        )
        .map(|(t, h, _)| (t, h))
        .reduce(
            || (0u32, BinaryHeap::with_capacity(target_k + 1)),
            |(t1, mut h1), (t2, h2)| {
                for Reverse(c) in h2 {
                    push_top_k_path(&mut h1, c, target_k);
                }
                (t1.saturating_add(t2), h1)
            },
        );

    let mut local_hits: Vec<SearchHit> = merged.drain().map(|Reverse(c)| c.hit).collect();
    collect_overlay_for_string_sort(
        base,
        overlay,
        &[],
        entry_groups,
        need_path,
        SortField::Path,
        sort_asc,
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
    sort_field: SortField,
    sort_asc: bool,
    target_k: usize,
    cancel: &AtomicBool,
    total_hits: &mut u32,
    out_hits: &mut Vec<SearchHit>,
) {
    let vol = base.header.volume_letter;
    let mut ov_hits: Vec<SearchHit> = Vec::new();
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
        let Some(dir_orig) = overlay.reconstruct_overlay_dir_path(base, oe.parent_frn) else {
            continue;
        };
        let pass_entry = if entry_groups.is_empty() {
            true
        } else {
            let dir_folded = if need_path { Some(fold_name(&dir_orig)) } else { None };
            entry_groups.iter().all(|g| {
                g.iter().any(|a| {
                    eval_entry_pred(
                        &a.pred,
                        &oe.folded,
                        &oe.name,
                        dir_folded.as_deref(),
                        Some(&dir_orig),
                        oe.size,
                        oe.mtime,
                        oe.flags,
                    ) ^ a.negated
                })
            })
        };
        if pass_entry {
            *total_hits = total_hits.saturating_add(1);
            ov_hits.push(SearchHit {
                flags: oe.flags,
                volume: vol,
                size: oe.size,
                mtime: oe.mtime,
                score: 0,
                name: oe.name.clone(),
                dir_path: dir_orig,
            });
        }
    }
    if !ov_hits.is_empty() {
        out_hits.extend(ov_hits);
        sort_hits(out_hits, sort_field, sort_asc);
        out_hits.truncate(target_k);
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
                .then_with(|| cmp_ascii_ci(&a.name, &b.name)),
            SortField::Name => cmp_ascii_ci(&a.name, &b.name),
            SortField::Path => cmp_ascii_ci(&a.dir_path, &b.dir_path)
                .then_with(|| cmp_ascii_ci(&a.name, &b.name)),
            SortField::Size => a.size.cmp(&b.size),
            SortField::Mtime => a.mtime.cmp(&b.mtime),
        };
        if field == SortField::Relevance || asc {
            ord
        } else {
            ord.reverse()
        }
    });
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::snapshot::{FLAG_IS_DIR, RawEntry, SnapshotView, WalRecord, write_snapshot};
    use std::fs;

    #[test]
    fn relevance_name_pruning_matches_exhaustive_scan() {
        let dir = std::env::temp_dir().join(format!("sg_q_prune_{}", std::process::id()));
        let _ = fs::remove_dir_all(&dir);
        let sp = dir.join("vol_F.1.snap");
        let words = ["alpha", "beta", "gamma", "delta", "data", "cache", "abc", "a", "Ab", "readme"];
        let mut entries = Vec::new();
        for i in 0..60_000u64 {
            let w = words[(i % words.len() as u64) as usize];
            // ~16K distinct names (> the 8192-name parallel threshold), each used by 3 entries.
            let name = if i % 5 == 0 { w.to_string() } else { format!("{w}_{}{}", i % 20_000, [".txt", ".a"][(i % 2) as usize]) };
            entries.push(RawEntry {
                frn: 100 + i,
                parent_frn: if i < 50 { 0 } else { 100 + i % 50 },
                name,
                size: i * 3,
                mtime: (i * 7 % 5_000) as u32,
                flags: if i % 11 == 0 { FLAG_IS_DIR } else { 0 },
            });
        }
        write_snapshot(&sp, b'F', 1, 1, 100, entries.as_slice()).unwrap();
        let view = SnapshotView::open(sp, 1).unwrap();
        let mut ov = DeltaOverlay::new(view.entry_count(), 100);
        for i in (0..60_000u64).step_by(17) {
            ov.apply_record(&view, WalRecord::Delete { frn: 100 + i }, false);
        }
        for i in (3..60_000u64).step_by(29) {
            ov.apply_record(&view, WalRecord::MetaUpdate { frn: 100 + i, size: 1, mtime: 9, flags: 0 }, false);
        }
        ov.apply_record(
            &view,
            WalRecord::Upsert { frn: 900_000, parent_frn: 100, size: 1, mtime: 1, flags: 0, name: "a".into() },
            false,
        );
        let cancel = AtomicBool::new(false);
        for query in ["a", "e", "data", "a !txt", "ab|cache", "_1"] {
            let q = parse_query(query);
            for k in [1usize, 10, 300, 5_000] {
                let run = |disable: bool| {
                    DISABLE_NAME_PRUNING.with(|c| c.set(disable));
                    let mut hits = Vec::new();
                    let total = search_volume(&view, &ov, &q, SortField::Relevance, false, k, &cancel, &mut hits);
                    DISABLE_NAME_PRUNING.with(|c| c.set(false));
                    (total, hits)
                };
                let (pruned_total, pruned_hits) = run(false);
                let (full_total, full_hits) = run(true);
                assert_eq!(pruned_total, full_total, "total for {query:?} k={k}");
                assert!(pruned_hits == full_hits, "top-{k} hits differ for {query:?}");
            }
        }
        drop(view);
        let _ = fs::remove_dir_all(&dir);
    }

    #[test]
    fn utf8_chinese_query_does_not_panic() {
        let q = parse_query("中文 测试文件 报告.pdf");
        assert_eq!(q.groups.len(), 3);
        assert!(q.volume_filter.is_none());
    }

    #[test]
    fn or_query_with_drive_does_not_restrict_non_drive_branch() {
        let q = parse_query(r"c:\windows|readme");
        assert!(q.volume_filter.is_none());
        let q2 = parse_query(r"c:\windows|d:\docs");
        assert_eq!(q2.volume_filter, Some((1 << 2) | (1 << 3)));
    }

    #[test]
    fn wildcard_question_mark_matches_single_unicode_char() {
        assert!(wildcard_match("测?文件".as_bytes(), "测试文件".as_bytes()));
        assert!(!wildcard_match("测?文件".as_bytes(), "测文件".as_bytes()));
    }

    #[test]
    fn everything_dsl_search_operators() {
        let dir = std::env::temp_dir().join(format!("sg_q_test_{}", std::process::id()));
        let _ = fs::remove_dir_all(&dir);
        let sp = dir.join("vol_F.1.snap");
        let entries = vec![
            RawEntry { frn: 10, parent_frn: 0, name: "Work".into(), size: 0, mtime: 1000, flags: FLAG_IS_DIR },
            RawEntry { frn: 20, parent_frn: 10, name: "report.pdf".into(), size: 25 * 1024 * 1024, mtime: 2000, flags: 0 },
            RawEntry { frn: 30, parent_frn: 10, name: "notes.txt".into(), size: 1024, mtime: 1500, flags: 0 },
            RawEntry { frn: 40, parent_frn: 10, name: "Archive".into(), size: 0, mtime: 1200, flags: FLAG_IS_DIR },
            RawEntry { frn: 50, parent_frn: 40, name: "中文报告.pdf".into(), size: 4096, mtime: 2500, flags: 0 },
        ];
        write_snapshot(&sp, b'F', 1, 1, 100, entries.as_slice()).unwrap();
        let view = SnapshotView::open(sp, 1).unwrap();
        let mut ov = DeltaOverlay::new(view.entry_count(), 100);
        let cancel = AtomicBool::new(false);

        let mut hits = Vec::new();
        let q = parse_query("ext:pdf size:>10mb");
        let n = search_volume(&view, &ov, &q, SortField::Relevance, false, 10, &cancel, &mut hits);
        assert_eq!(n, 1);
        assert_eq!(hits[0].name, "report.pdf");

        hits.clear();
        let q_cn = parse_query("中文");
        let n_cn = search_volume(&view, &ov, &q_cn, SortField::Relevance, false, 10, &cancel, &mut hits);
        assert_eq!(n_cn, 1);
        assert_eq!(hits[0].name, "中文报告.pdf");

        hits.clear();
        let q_all = parse_query("");
        let n_path = search_volume(&view, &ov, &q_all, SortField::Path, false, 10, &cancel, &mut hits);
        assert_eq!(n_path, 5);
        assert!(hits[0].dir_path >= hits[hits.len() - 1].dir_path);

        // Directory rename propagates to existing base children via overlay!
        ov.apply_record(
            &view,
            WalRecord::Upsert {
                frn: 40,
                parent_frn: 10,
                size: 0,
                mtime: 3000,
                flags: FLAG_IS_DIR,
                name: "ArchiveRenamed".into(),
            },
            false,
        );
        hits.clear();
        let n_ren = search_volume(&view, &ov, &q_cn, SortField::Relevance, false, 10, &cancel, &mut hits);
        assert_eq!(n_ren, 1);
        assert_eq!(hits[0].dir_path, r"F:\Work\ArchiveRenamed");

        // Directory deletion hides children cleanly
        ov.apply_record(&view, WalRecord::Delete { frn: 40 }, false);
        hits.clear();
        let _ = search_volume(&view, &ov, &q_cn, SortField::Relevance, false, 10, &cancel, &mut hits);
        assert!(hits.is_empty());

        hits.clear();
        let q2 = parse_query("folder: !archive");
        let n2 = search_volume(&view, &ov, &q2, SortField::Relevance, false, 10, &cancel, &mut hits);
        assert_eq!(n2, 1);
        assert_eq!(hits[0].name, "Work");

        drop(view);
        let _ = fs::remove_dir_all(&dir);
    }
}
