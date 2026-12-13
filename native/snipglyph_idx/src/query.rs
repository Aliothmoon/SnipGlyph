//! Everything-compatible Query DSL parser and multi-threaded AVX2 memmem search engine.

use crate::pinyin::PinyinMatcher;
use crate::protocol::{SearchHit, SortField};
use crate::snapshot::{
    ATTR_UNDER_HIDDEN, ATTR_UNDER_SYSTEM, DeltaOverlay, ExtMeta, FLAG_IS_DIR, NO_LINK, OverlayEntry, SnapshotView,
    fold_name,
};
use memchr::memmem;
use rayon::prelude::*;
use regex::Regex;
use std::cmp::Reverse;
use std::collections::{BinaryHeap, HashMap, HashSet};
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::{SystemTime, UNIX_EPOCH};

pub const MAX_QUERY_TERMS: usize = 64;

#[derive(Debug, Clone)]
pub struct ParsedQuery {
    /// Conjunctive (AND) groups; each group is a disjunction (OR) of atoms.
    /// Matches Everything's default precedence: `|` binds tighter than space.
    pub groups: Vec<Vec<QueryAtom>>,
    pub volume_filter: Option<u32>,
    /// `dupe:` — keep only results whose file name occurs more than once among the results.
    pub dupe: bool,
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
    /// Creation timestamp range in Unix seconds (inclusive).
    CtimeRange(Option<u32>, Option<u32>),
    /// Last-access timestamp range in Unix seconds (inclusive).
    AtimeRange(Option<u32>, Option<u32>),
    /// Linear-time regex.
    Regex(Regex, bool),
    /// Every attribute bit in the mask is set (`attrib:RH`).
    Attrib(u32),
    /// Any attribute bit in the mask is set (internal: hidden/system exclusion).
    AttrAny(u32),
    /// Number of path components, the volume root counting as depth 0 (`depth:2`).
    Depth(Option<u32>, Option<u32>),
    /// File name length in characters (`len:>40`).
    Len(Option<u32>, Option<u32>),
    /// Whole-word substring (`ww:log`).
    WholeWord { needle: String, match_path: bool },
    /// Entry lives on one of the drives in the mask (bit 0 = A:).
    Drive(u32),
    /// Full path equals or lies below a folded folder path (internal: excluded folders).
    UnderPath { exact: String, prefix: String },
    /// xxh3 hash of the folded name is in the set (internal: `dupe:` second pass).
    NameHashIn(Arc<HashSet<u64>>),
    /// Caller may list the entry's parent folder (internal: per-client ACL filter).
    Visible(VisFn),
    /// Case-insensitive name substring that also matches CJK names by full or initial pinyin.
    Pinyin { needle: String, m: PyMatch },
}

/// Shared pinyin matcher of one query term.
#[derive(Clone)]
pub struct PyMatch(pub Arc<PinyinMatcher>);

impl std::fmt::Debug for PyMatch {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("PyMatch")
    }
}

/// Per-client visibility check (see `Predicate::Visible`).
#[derive(Clone)]
pub struct VisFn(pub Arc<dyn Fn(&Cx, Ext) -> bool + Send + Sync>);

impl std::fmt::Debug for VisFn {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("VisFn")
    }
}

/// Read-only state entry predicates may consult beyond the hot columns.
pub struct Cx<'a> {
    pub base: &'a SnapshotView,
    pub overlay: &'a DeltaOverlay,
}

impl<'a> Cx<'a> {
    pub fn new(base: &'a SnapshotView, overlay: &'a DeltaOverlay) -> Self {
        Self { base, overlay }
    }

    #[inline]
    pub fn ext(&self, x: Ext) -> ExtMeta {
        match x {
            Ext::Base(i) => self.overlay.ext_override(i).unwrap_or_else(|| self.base.ext_meta(i)),
            Ext::Overlay(e) => e.ext,
        }
    }
}

/// Identity of the entry being evaluated.
#[derive(Clone, Copy)]
pub enum Ext<'a> {
    Base(u32),
    Overlay(&'a OverlayEntry),
}

impl Predicate {
    /// Whether this predicate can be evaluated on the filename alone without walking parent paths or entry columns.
    fn is_name_only(&self) -> bool {
        match self {
            Predicate::Substr { match_path, .. }
            | Predicate::CaseSubstr { match_path, .. }
            | Predicate::Wildcard { match_path, .. } => !*match_path,
            Predicate::Ext(_) | Predicate::Len(..) | Predicate::NameHashIn(_) | Predicate::Pinyin { .. } => true,
            Predicate::Regex(_, match_path) => !*match_path,
            Predicate::WholeWord { match_path, .. } => !*match_path,
            _ => false,
        }
    }
}

#[derive(Debug, Clone, PartialEq)]
enum Tok {
    Word(String),
    Or,
    Not,
    Open,
    Close,
    Sep,
}

/// Splits a query into words and operators: space (AND), `|` (OR), leading `!` (NOT) and
/// Everything's `< >` grouping. `<`/`>` right after `function:` are comparisons (`size:>1mb`).
fn lex(raw: &str) -> Vec<Tok> {
    let mut out = Vec::new();
    let mut cur = String::new();
    let mut in_quote = false;
    fn flush(cur: &mut String, out: &mut Vec<Tok>) {
        if !cur.is_empty() {
            out.push(Tok::Word(std::mem::take(cur)));
        }
    }
    for ch in raw.chars() {
        if ch == '"' {
            in_quote = !in_quote;
            cur.push(ch);
            continue;
        }
        if in_quote {
            cur.push(ch);
            continue;
        }
        match ch {
            c if c.is_whitespace() => {
                flush(&mut cur, &mut out);
                out.push(Tok::Sep);
            }
            '|' => {
                flush(&mut cur, &mut out);
                out.push(Tok::Or);
            }
            '!' if cur.is_empty() => out.push(Tok::Not),
            '<' | '>' if cur.ends_with(':') => cur.push(ch),
            '<' => {
                flush(&mut cur, &mut out);
                out.push(Tok::Open);
            }
            '>' => {
                flush(&mut cur, &mut out);
                out.push(Tok::Close);
            }
            _ => cur.push(ch),
        }
    }
    flush(&mut cur, &mut out);

    // A `!` that negates nothing is a literal; spaces around `|` and inside `< >` are not ANDs.
    let mut toks: Vec<Tok> = Vec::with_capacity(out.len());
    for i in 0..out.len() {
        let t = out[i].clone();
        if t == Tok::Not && matches!(out.get(i + 1), None | Some(Tok::Sep) | Some(Tok::Or) | Some(Tok::Close)) {
            toks.push(Tok::Word("!".into()));
            continue;
        }
        if t == Tok::Sep {
            let prev = toks.last();
            let next = out.get(i + 1);
            if prev.is_none()
                || matches!(prev, Some(Tok::Sep | Tok::Or | Tok::Open | Tok::Not))
                || matches!(next, None | Some(Tok::Or | Tok::Close | Tok::Sep))
            {
                continue;
            }
        }
        toks.push(t);
    }
    toks
}

#[derive(Debug, Clone)]
enum Node {
    Atom(QueryAtom),
    /// Matches everything (empty or unparseable term).
    All,
    And(Vec<Node>),
    Or(Vec<Node>),
    Not(Box<Node>),
}

struct Parser {
    toks: Vec<Tok>,
    pos: usize,
    dupe: bool,
}

impl Parser {
    fn peek(&self) -> Option<&Tok> {
        self.toks.get(self.pos)
    }

    fn parse_and(&mut self) -> Node {
        let mut items = Vec::new();
        loop {
            match self.peek() {
                None | Some(Tok::Close) => break,
                Some(Tok::Sep) => self.pos += 1,
                _ => items.push(self.parse_or()),
            }
        }
        if items.len() == 1 { items.pop().unwrap() } else { Node::And(items) }
    }

    fn parse_or(&mut self) -> Node {
        let mut alts = vec![self.parse_unary()];
        while self.peek() == Some(&Tok::Or) {
            self.pos += 1;
            if matches!(self.peek(), None | Some(Tok::Sep) | Some(Tok::Close)) {
                break;
            }
            alts.push(self.parse_unary());
        }
        if alts.len() == 1 { alts.pop().unwrap() } else { Node::Or(alts) }
    }

    fn parse_unary(&mut self) -> Node {
        let Some(t) = self.toks.get(self.pos).cloned() else {
            return Node::All;
        };
        self.pos += 1;
        match t {
            Tok::Not => Node::Not(Box::new(self.parse_unary())),
            Tok::Open => {
                let inner = self.parse_and();
                if self.peek() == Some(&Tok::Close) {
                    self.pos += 1;
                }
                inner
            }
            Tok::Word(w) => self.word(&w),
            Tok::Or | Tok::Close | Tok::Sep => Node::All,
        }
    }

    fn word(&mut self, w: &str) -> Node {
        let b = w.as_bytes();
        if b.len() == 2 && b[0].is_ascii_alphabetic() && b[1] == b':' {
            let bit = 1u32 << (b[0].to_ascii_uppercase() - b'A');
            return Node::Atom(QueryAtom { negated: false, pred: Predicate::Drive(bit) });
        }
        if w.eq_ignore_ascii_case("dupe:") {
            self.dupe = true;
            return Node::All;
        }
        match parse_atom(w) {
            Some(a) => Node::Atom(a),
            None => Node::All,
        }
    }
}

/// Conjunctive normal form: AND of OR-groups. `[]` is true, a group `[]` is false.
fn to_cnf(n: Node, neg: bool, budget: &mut usize) -> Vec<Vec<QueryAtom>> {
    match (n, neg) {
        (Node::All, false) => Vec::new(),
        (Node::All, true) => vec![Vec::new()],
        (Node::Atom(mut a), neg) => {
            if *budget == 0 {
                return Vec::new();
            }
            *budget -= 1;
            a.negated ^= neg;
            vec![vec![a]]
        }
        (Node::Not(x), neg) => to_cnf(*x, !neg, budget),
        (Node::And(xs), false) | (Node::Or(xs), true) => {
            xs.into_iter().flat_map(|x| to_cnf(x, neg, budget)).collect()
        }
        (Node::Or(xs), false) | (Node::And(xs), true) => {
            let mut acc: Option<Vec<Vec<QueryAtom>>> = None;
            for x in xs {
                let c = to_cnf(x, neg, budget);
                acc = Some(match acc {
                    None => c,
                    Some(a) => {
                        if a.is_empty() || c.is_empty() {
                            Vec::new()
                        } else {
                            let mut out = Vec::with_capacity(a.len() * c.len());
                            for ga in &a {
                                for gc in &c {
                                    if out.len() >= MAX_QUERY_TERMS {
                                        break;
                                    }
                                    let mut g = ga.clone();
                                    g.extend(gc.iter().cloned());
                                    out.push(g);
                                }
                            }
                            out
                        }
                    }
                });
            }
            acc.unwrap_or_default()
        }
    }
}

/// Parse an Everything-style query: space = AND, `|` = OR (binds tighter than space),
/// `!` = NOT, `< >` = grouping, `x:` = drive filter, plus search functions.
#[cfg(test)]
pub fn parse_query(raw: &str) -> ParsedQuery {
    parse_query_with(raw, false)
}

/// Parses `raw`; with `pinyin`, plain name terms of ASCII letters/digits also match CJK
/// names by pinyin (`wjj` finds `文件夹`).
pub fn parse_query_with(raw: &str, pinyin: bool) -> ParsedQuery {
    let mut p = Parser { toks: lex(raw), pos: 0, dupe: false };
    let mut items = Vec::new();
    while p.pos < p.toks.len() {
        items.push(p.parse_and());
        if p.peek() == Some(&Tok::Close) {
            p.pos += 1; // stray `>`
        }
    }
    let root = if items.len() == 1 { items.pop().unwrap() } else { Node::And(items) };
    let mut budget = MAX_QUERY_TERMS;
    let cnf = to_cnf(root, false, &mut budget);

    let mut groups = Vec::with_capacity(cnf.len());
    let mut volume_filter: Option<u32> = None;
    let mut narrow = |m: u32| volume_filter = Some(volume_filter.map_or(m, |prev| prev & m));
    for g in cnf {
        let mut drive_mask = 0u32;
        let mut only_drives = !g.is_empty();
        let mut all_branches_have_drive = !g.is_empty();
        for a in &g {
            match &a.pred {
                Predicate::Drive(m) if !a.negated => drive_mask |= m,
                Predicate::Substr { needle, match_path: true } if !a.negated => {
                    only_drives = false;
                    let nb = needle.as_bytes();
                    if nb.len() >= 3 && nb[0].is_ascii_alphabetic() && nb[1] == b':' && nb[2] == b'\\' {
                        drive_mask |= 1u32 << (nb[0].to_ascii_uppercase() - b'A');
                    } else {
                        all_branches_have_drive = false;
                    }
                }
                _ => {
                    only_drives = false;
                    all_branches_have_drive = false;
                }
            }
        }
        if only_drives {
            narrow(drive_mask); // a pure drive group is fully expressed by the volume filter
            continue;
        }
        if all_branches_have_drive && drive_mask != 0 {
            narrow(drive_mask);
        }
        groups.push(g);
    }
    if pinyin {
        for a in groups.iter_mut().flatten() {
            if let Predicate::Substr { needle, match_path: false } = &a.pred {
                let nb = needle.as_bytes();
                if nb.len() >= 2
                    && nb.iter().all(|b| b.is_ascii_lowercase() || b.is_ascii_digit())
                    && nb.iter().any(|b| b.is_ascii_lowercase())
                {
                    if let Some(m) = PinyinMatcher::new(needle) {
                        a.pred = Predicate::Pinyin { needle: needle.clone(), m: PyMatch(Arc::new(m)) };
                    }
                }
            }
        }
    }
    ParsedQuery { groups, volume_filter, dupe: p.dupe }
}

/// Client-side result filters layered onto a parsed query per volume.
#[derive(Clone, Debug, Default, PartialEq, Eq, Hash)]
pub struct SearchOptions {
    pub hide_hidden: bool,
    pub hide_system: bool,
    /// Excluded folders as folded full paths (`c:\windows\winsxs`).
    pub exclude: Vec<String>,
}

const FILE_ATTRIBUTE_HIDDEN: u32 = 0x2;
const FILE_ATTRIBUTE_SYSTEM: u32 = 0x4;

impl ParsedQuery {
    /// Copy of the query restricted by `opts` on the volume `letter`.
    pub fn for_volume(&self, letter: u8, opts: &SearchOptions, extra: &[Vec<QueryAtom>]) -> ParsedQuery {
        let mut q = self.clone();
        let not = |pred| vec![QueryAtom { negated: true, pred }];
        if opts.hide_hidden {
            q.groups.push(not(Predicate::AttrAny(FILE_ATTRIBUTE_HIDDEN | ATTR_UNDER_HIDDEN)));
        }
        if opts.hide_system {
            q.groups.push(not(Predicate::AttrAny(FILE_ATTRIBUTE_SYSTEM | ATTR_UNDER_SYSTEM)));
        }
        let drive = letter.to_ascii_lowercase();
        for p in &opts.exclude {
            let p = fold_name(p.trim_end_matches('\\'));
            let pb = p.as_bytes();
            if pb.len() < 2 || pb[0] != drive || pb[1] != b':' {
                continue;
            }
            let prefix = format!("{p}\\");
            q.groups.push(not(Predicate::UnderPath { exact: p, prefix }));
        }
        q.groups.extend(extra.iter().cloned());
        q
    }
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
    if lower == "file:" || lower == "files:" {
        return Some(QueryAtom { negated, pred: Predicate::FileOnly });
    }
    if let Some(exts) = macro_exts(&lower) {
        let exts = exts.split(';').map(|e| format!(".{e}")).collect();
        return Some(QueryAtom { negated, pred: Predicate::Ext(exts) });
    }
    for (prefix, kind) in [
        ("dc:", 'c'),
        ("datecreated:", 'c'),
        ("da:", 'a'),
        ("dateaccessed:", 'a'),
        ("datemodified:", 'm'),
    ] {
        if let Some(val) = strip_prefix_ci(s, prefix) {
            let (lo, hi) = parse_date_range(&strip_quotes(val))?;
            let pred = match kind {
                'c' => Predicate::CtimeRange(lo, hi),
                'a' => Predicate::AtimeRange(lo, hi),
                _ => Predicate::MtimeRange(lo, hi),
            };
            return Some(QueryAtom { negated, pred });
        }
    }
    for prefix in ["attrib:", "attributes:"] {
        if let Some(val) = strip_prefix_ci(s, prefix) {
            return Some(QueryAtom { negated, pred: Predicate::Attrib(parse_attrib_letters(&strip_quotes(val))?) });
        }
    }
    if let Some(val) = strip_prefix_ci(s, "depth:") {
        let (lo, hi) = parse_num_range(&strip_quotes(val))?;
        return Some(QueryAtom { negated, pred: Predicate::Depth(lo, hi) });
    }
    if let Some(val) = strip_prefix_ci(s, "len:") {
        let (lo, hi) = parse_num_range(&strip_quotes(val))?;
        return Some(QueryAtom { negated, pred: Predicate::Len(lo, hi) });
    }
    for prefix in ["ww:", "wholeword:"] {
        if let Some(val) = strip_prefix_ci(s, prefix) {
            let v = strip_quotes(val);
            if v.is_empty() {
                return None;
            }
            let match_path = v.contains('\\') || v.contains('/');
            let needle = fold_name(&v).replace('/', "\\");
            return Some(QueryAtom { negated, pred: Predicate::WholeWord { needle, match_path } });
        }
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

/// Everything's built-in extension macros.
fn macro_exts(lower: &str) -> Option<&'static str> {
    Some(match lower {
        "audio:" => "aac;ac3;aif;aifc;aiff;amr;ape;au;cda;dts;fla;flac;it;m1a;m2a;m3u;m4a;mid;midi;mka;mod;mp2;mp3;mpa;ogg;opus;ra;rmi;snd;spc;umx;voc;wav;wma;xm",
        "video:" => "3g2;3gp;3gp2;3gpp;amv;asf;avi;bdmv;bik;divx;drc;dsa;dsm;dss;dsv;evo;f4v;flc;fli;flic;flv;hdmov;ifo;ivf;m1v;m2p;m2t;m2ts;m2v;m4b;m4p;m4v;mkv;mov;mp2v;mp4;mp4v;mpe;mpeg;mpg;mpls;mpv2;mpv4;mts;ogm;ogv;pss;pva;qt;ram;ratdvd;rm;rmm;rmvb;roq;rpm;smil;smk;swf;tp;tpr;ts;vob;vp6;webm;wm;wmp;wmv",
        "pic:" | "image:" => "ani;avif;bmp;gif;heic;ico;jfif;jpe;jpeg;jpg;pcx;png;psd;svg;tga;tif;tiff;webp;wmf",
        "doc:" => "c;chm;cpp;csv;cxx;doc;docm;docx;dot;dotm;dotx;epub;h;hpp;htm;html;hxx;ini;java;lua;md;mht;mhtml;odp;ods;odt;pdf;potm;potx;ppam;pps;ppsm;ppsx;ppt;pptm;pptx;rtf;sldm;sldx;thmx;txt;vsd;wpd;wps;wri;xlam;xls;xlsb;xlsm;xlsx;xltm;xltx;xml",
        "zip:" => "7z;ace;arj;br;bz2;cab;gz;gzip;jar;lz;lzh;lzma;rar;tar;tbz2;tgz;txz;xz;z;zip;zst",
        "exe:" => "bat;cmd;com;exe;msi;msix;msp;ps1;scr",
        _ => return None,
    })
}

/// `attrib:` letters (Everything / `attrib.exe` notation) to a `FILE_ATTRIBUTE_*` mask.
fn parse_attrib_letters(v: &str) -> Option<u32> {
    let mut mask = 0u32;
    for c in v.chars() {
        mask |= match c.to_ascii_uppercase() {
            'R' => 0x1,
            'H' => 0x2,
            'S' => 0x4,
            'D' => 0x10,
            'A' => 0x20,
            'N' => 0x80,
            'T' => 0x100,
            'P' => 0x200,
            'L' => 0x400,
            'C' => 0x800,
            'O' => 0x1000,
            'I' => 0x2000,
            'E' => 0x4000,
            'V' => 0x8000,
            'X' => 0x20000,
            'U' => 0x100000,
            'M' => 0x400000,
            _ => return None,
        };
    }
    (mask != 0).then_some(mask)
}

/// `5`, `>5`, `>=5`, `<5`, `<=5`, `2..8`.
fn parse_num_range(raw: &str) -> Option<(Option<u32>, Option<u32>)> {
    let s = raw.trim();
    let num = |t: &str| t.trim().parse::<u32>().ok();
    if let Some((a, b)) = s.split_once("..") {
        let lo = if a.is_empty() { None } else { Some(num(a)?) };
        let hi = if b.is_empty() { None } else { Some(num(b)?) };
        return Some((lo, hi));
    }
    if let Some(r) = s.strip_prefix(">=") {
        return Some((Some(num(r)?), None));
    }
    if let Some(r) = s.strip_prefix('>') {
        return Some((Some(num(r)?.saturating_add(1)), None));
    }
    if let Some(r) = s.strip_prefix("<=") {
        return Some((None, Some(num(r)?)));
    }
    if let Some(r) = s.strip_prefix('<') {
        return Some((None, Some(num(r)?.checked_sub(1)?)));
    }
    let v = num(s)?;
    Some((Some(v), Some(v)))
}

#[inline]
fn in_range<T: PartialOrd + Copy>(v: T, lo: Option<T>, hi: Option<T>) -> bool {
    lo.is_none_or(|l| v >= l) && hi.is_none_or(|h| v <= h)
}

/// Substring match whose ends sit on word boundaries.
fn whole_word_find(hay: &str, needle: &str) -> bool {
    if needle.is_empty() {
        return false;
    }
    for (pos, _) in hay.match_indices(needle) {
        let before = hay[..pos].chars().next_back().is_none_or(|c| !c.is_alphanumeric());
        let after = hay[pos + needle.len()..].chars().next().is_none_or(|c| !c.is_alphanumeric());
        if before && after {
            return true;
        }
    }
    false
}

/// Depth of an entry whose parent folder is `dir_folded` (`c:\` -> 1, `c:\a` -> 2).
fn depth_of(dir_folded: &str) -> u32 {
    dir_folded.trim_end_matches('\\').matches('\\').count() as u32 + 1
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
            if let Some(r) = s.strip_prefix(">=") {
                return Some((Some(parse_ymd_unix(r, false)?), None));
            }
            if let Some(r) = s.strip_prefix('>') {
                return Some((Some(parse_ymd_unix(r, true)?.saturating_add(1)), None));
            }
            if let Some(r) = s.strip_prefix("<=") {
                return Some((None, Some(parse_ymd_unix(r, true)?)));
            }
            if let Some(r) = s.strip_prefix('<') {
                return Some((None, Some(parse_ymd_unix(r, false)?.saturating_sub(1))));
            }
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
        Predicate::Len(lo, hi) => in_range(folded_name.chars().count() as u32, *lo, *hi),
        Predicate::WholeWord { needle, match_path: false } => whole_word_find(folded_name, needle),
        Predicate::NameHashIn(set) => set.contains(&xxhash_rust::xxh3::xxh3_64(folded_name.as_bytes())),
        Predicate::Pinyin { needle, m } => {
            memmem::find(folded_name.as_bytes(), needle.as_bytes()).is_some() || m.0.is_match(folded_name)
        }
        _ => true,
    }
}

#[allow(clippy::too_many_arguments)]
fn eval_entry_pred(
    pred: &Predicate,
    cx: &Cx,
    x: Ext,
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
        // Folders carry their recursive content size.
        Predicate::SizeRange(lo, hi) => in_range(size, *lo, *hi),
        Predicate::MtimeRange(lo, hi) => in_range(mtime, *lo, *hi),
        // 0 = not known yet (journal records carry no creation/access time).
        Predicate::CtimeRange(lo, hi) => {
            let v = cx.ext(x).ctime;
            v != 0 && in_range(v, *lo, *hi)
        }
        Predicate::AtimeRange(lo, hi) => {
            let v = cx.ext(x).atime;
            v != 0 && in_range(v, *lo, *hi)
        }
        Predicate::Attrib(mask) => (cx.ext(x).attrs & mask) == *mask,
        Predicate::AttrAny(mask) => (cx.ext(x).attrs & mask) != 0,
        Predicate::Drive(mask) => {
            let letter = cx.base.header.volume_letter.to_ascii_uppercase();
            letter.is_ascii_uppercase() && (mask >> (letter - b'A')) & 1 != 0
        }
        Predicate::Visible(f) => (f.0)(cx, x),
        Predicate::Depth(lo, hi) => dir_path_folded.is_some_and(|d| in_range(depth_of(d), *lo, *hi)),
        Predicate::UnderPath { exact, prefix } => {
            let Some(d) = dir_path_folded else { return false };
            let full = join_path(d, folded_name);
            full == *exact || full.starts_with(prefix.as_str())
        }
        Predicate::WholeWord { needle, match_path: true } => {
            let Some(d) = dir_path_folded else { return false };
            whole_word_find(&join_path(d, folded_name), needle)
        }
        Predicate::ParentDir(target) => {
            dir_path_folded.map_or(false, |d| d.trim_end_matches('\\') == target.as_str())
        }
        Predicate::Substr { needle, match_path: true } => {
            let Some(d) = dir_path_folded else { return false };
            path_contains_substr(d, folded_name, needle)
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

/// Zero-allocation exact equivalent of `join_path(dir_folded, name_folded).contains(needle)`.
#[inline]
fn path_contains_substr(dir_folded: &str, name_folded: &str, needle: &str) -> bool {
    let dir_trim = dir_folded.trim_end_matches('\\');
    if let Some(last_sep) = needle.rfind('\\') {
        let prefix_dir = &needle[..last_sep];
        let suffix_name = &needle[last_sep + 1..];
        (dir_trim.ends_with(prefix_dir) && name_folded.starts_with(suffix_name))
            || memmem::find(dir_trim.as_bytes(), needle.as_bytes()).is_some()
    } else {
        memmem::find(name_folded.as_bytes(), needle.as_bytes()).is_some()
            || memmem::find(dir_trim.as_bytes(), needle.as_bytes()).is_some()
    }
}

fn pick_primary_needle(q: &ParsedQuery) -> Option<&str> {
    pick_primary(q).map(|p| p.0)
}

/// Longest positive single-term path substring (e.g. `f:\project\golang\snipglyph`).
fn pick_primary_path(q: &ParsedQuery) -> Option<&str> {
    let mut best: Option<&str> = None;
    for grp in &q.groups {
        if grp.len() == 1 && !grp[0].negated {
            let cand = match &grp[0].pred {
                Predicate::Substr { needle, match_path: true }
                | Predicate::WholeWord { needle, match_path: true } => needle.as_str(),
                _ => continue,
            };
            if cand.trim_matches('\\').is_empty() {
                continue;
            }
            if best.map_or(true, |b| cand.len() > b.len()) {
                best = Some(cand);
            }
        }
    }
    best
}

/// Longest positive single-term name substring, and whether that term also matches by pinyin.
fn pick_primary(q: &ParsedQuery) -> Option<(&str, bool)> {
    let mut best: Option<(&str, bool)> = None;
    for grp in &q.groups {
        if grp.len() == 1 && !grp[0].negated {
            let cand = match &grp[0].pred {
                Predicate::Substr { needle, match_path: false } => (needle.as_str(), false),
                Predicate::Pinyin { needle, .. } => (needle.as_str(), true),
                _ => continue,
            };
            if best.map_or(true, |b| cand.0.len() > b.0.len()) {
                best = Some(cand);
            }
        }
    }
    best
}

/// Name ids passing every name-only group, using the primary needle as a SIMD prefilter.
/// A pinyin primary also scans the CJK names the literal prefilter cannot see.
fn candidate_nids(base: &SnapshotView, q: &ParsedQuery, name_groups: &[&Vec<QueryAtom>], cancel: &AtomicBool) -> Vec<u32> {
    let pass = |nid: u32| {
        let fname = base.folded_name_str(nid);
        let oname = base.orig_name_str(nid);
        name_groups.iter().all(|g| g.iter().any(|a| eval_name_pred(&a.pred, fname, oname) ^ a.negated))
    };
    match pick_primary(q) {
        Some((needle, pinyin)) => {
            let mut nids = find_nids_simd(base, needle.as_bytes(), name_groups, cancel);
            if pinyin && !cancel.load(Ordering::Relaxed) {
                let finder = memmem::Finder::new(needle.as_bytes());
                let extra: Vec<u32> = base
                    .cjk_name_ids()
                    .par_iter()
                    .copied()
                    .filter(|&nid| finder.find(base.folded_name_str(nid).as_bytes()).is_none() && pass(nid))
                    .collect();
                nids.extend(extra);
            }
            nids
        }
        None if name_groups.is_empty() => base.name_sorted_ids().to_vec(),
        None => (0..base.name_meta().len() as u32)
            .into_par_iter()
            .filter(|&nid| !cancel.load(Ordering::Relaxed) && pass(nid))
            .collect(),
    }
}

fn needs_path_eval(q: &ParsedQuery) -> bool {
    q.groups.iter().flatten().any(|a| predicate_needs_path(&a.pred))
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

/// Ranks a path-query match so an exact folder/file path always ranks #1, followed by
/// relative-path suffix matches, direct children, and shallower descendants.
fn score_path(dir_folded: &str, name_folded: &str, needle: &str, is_dir: bool) -> u32 {
    let dir_bonus: u32 = if is_dir { 15 } else { 0 };
    let needle_ends_slash = needle.ends_with('\\');
    let needle_trim = needle.trim_end_matches('\\');
    let dir_trim = dir_folded.trim_end_matches('\\');
    let sep_len = if dir_folded.ends_with('\\') { 0 } else { 1 };
    let full_len = dir_folded.len() + sep_len + name_folded.len();

    // 1. Exact full-path match (e.g. searching `F:\Project\Golang\SnipGlyph` -> that folder itself).
    if !needle_ends_slash
        && full_len == needle.len()
        && needle.starts_with(dir_folded)
        && (sep_len == 0 || needle.as_bytes()[dir_folded.len()] == b'\\')
        && needle.ends_with(name_folded)
    {
        return 2000 + dir_bonus;
    }

    // 2. Direct child of an exact parent path (e.g. `F:\Project\Golang\SnipGlyph\go.mod`).
    if !needle_trim.is_empty() && dir_trim == needle_trim {
        let len_pen = (name_folded.len().min(80) as u32) / 2;
        return 1200u32.saturating_sub(len_pen).saturating_add(dir_bonus);
    }

    let full = join_path(dir_folded, name_folded);
    let full_slashes = full.bytes().filter(|&b| b == b'\\').count() as u32;

    // 3. Path ends cleanly with `\needle` (e.g. searching `Golang\SnipGlyph` -> `F:\Project\Golang\SnipGlyph`).
    if !needle_ends_slash
        && full.len() > needle.len()
        && full.ends_with(needle)
        && full.as_bytes()[full.len() - needle.len() - 1] == b'\\'
    {
        let depth_pen = (full_slashes * 20).min(200);
        let len_pen = (full.len().min(120) as u32) / 2;
        return 1600u32.saturating_sub(depth_pen).saturating_sub(len_pen).saturating_add(dir_bonus);
    }

    // 4. Direct child of a relative folder match (e.g. `Golang\SnipGlyph` -> `...\Golang\SnipGlyph\go.mod`).
    if !needle_trim.is_empty()
        && dir_trim.len() > needle_trim.len()
        && dir_trim.ends_with(needle_trim)
        && dir_trim.as_bytes()[dir_trim.len() - needle_trim.len() - 1] == b'\\'
    {
        let depth_pen = (full_slashes * 15).min(150);
        let len_pen = (name_folded.len().min(80) as u32) / 2;
        return 1050u32.saturating_sub(depth_pen).saturating_sub(len_pen).saturating_add(dir_bonus);
    }

    // 5. Prefix match or deeper descendant under the path (shallower ranks higher).
    if full.starts_with(needle) {
        let extra_depth = full[needle.len()..].bytes().filter(|&b| b == b'\\').count() as u32;
        let depth_pen = (extra_depth * 60).min(420);
        let len_pen = (full.len().min(160) as u32) / 2;
        return 900u32.saturating_sub(depth_pen).saturating_sub(len_pen).saturating_add(dir_bonus);
    }

    if let Some(pos) = memmem::find(full.as_bytes(), needle.as_bytes()) {
        let boundary = pos == 0 || full.as_bytes()[pos - 1] == b'\\';
        let extra_depth = full[pos + needle.len()..].bytes().filter(|&b| b == b'\\').count() as u32;
        let len_pen = (full.len().min(160) as u32) / 2;
        let (base, depth_pen) = if boundary {
            (750u32, (extra_depth * 50).min(300))
        } else {
            (600u32, (extra_depth * 50).min(250))
        };
        return base.saturating_sub(depth_pen).saturating_sub(len_pen).saturating_add(dir_bonus);
    }

    400 + dir_bonus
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
            | Predicate::Depth(..)
            | Predicate::UnderPath { .. }
            | Predicate::WholeWord { match_path: true, .. }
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
    let cx = &Cx::new(base, overlay);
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
    let primary_path = pick_primary_path(q);
    let need_path = needs_path_eval(q);
    let vol = base.header.volume_letter;
    // Without a name or path term nothing ranks text, so relevance means newest first (as in the
    // fast numeric path).
    let rel_by_mtime = name_groups.is_empty() && primary_path.is_none();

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

    // Ultra-fast zero-allocation directory-tree-pruned scan for absolute path queries
    // (e.g. `F:\Project\Golang\SnipGlyph`, `F:\Project\Golang\SnipGlyph a`, `F:\`),
    // skipping >99% of unrelated files on multi-million-entry volumes in ~5-15ms!
    if matches!(sort_field, SortField::Size | SortField::Mtime | SortField::Relevance) {
        if let Some((abs_grp_idx, abs_needle)) = pick_primary_abs_path_substr(q, vol) {
            if primary.is_none() || abs_needle.len() > 3 {
                return search_volume_abs_path_fast(
                    base,
                    overlay,
                    q,
                    abs_grp_idx,
                    abs_needle,
                    primary,
                    primary_path,
                    &name_groups,
                    sort_field,
                    sort_asc,
                    target_k,
                    cancel,
                    out_hits,
                );
            }
        }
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

    let mut matched_nids: Vec<u32> = candidate_nids(base, q, &name_groups, cancel);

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
                                                    eval_entry_pred(&a.pred, cx, Ext::Base(eidx), fname, oname, None, None, sz, mt, fl) ^ a.negated
                                                })
                                            });
                                        if pass_cheap {
                                            let mut matched_dir_folded: Option<&str> = None;
                                            let pass_path = if !need_path {
                                                true
                                            } else if let Some(cd) = dir_path_cached(base, overlay, eidx, &mut lcache) {
                                                let ok = path_groups.iter().all(|g| {
                                                    g.iter().any(|a| {
                                                        eval_entry_pred(
                                                            &a.pred,
                                                            cx,
                                                            Ext::Base(eidx),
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
                                                if ok {
                                                    matched_dir_folded = Some(&cd.folded);
                                                }
                                                ok
                                            } else {
                                                false
                                            };
                                            if pass_path {
                                                if !count_by_name {
                                                    ltotal = ltotal.saturating_add(1);
                                                }
                                                let sc = if sort_field == SortField::Relevance {
                                                    if rel_by_mtime {
                                                        mt
                                                    } else if primary.is_none() {
                                                        if let (Some(pp), Some(df)) = (primary_path, matched_dir_folded) {
                                                            score_path(df, fname, pp, (fl & FLAG_IS_DIR) != 0)
                                                        } else if (fl & FLAG_IS_DIR) != 0 {
                                                            base_sc.saturating_add(15)
                                                        } else {
                                                            base_sc
                                                        }
                                                    } else if (fl & FLAG_IS_DIR) != 0 {
                                                        base_sc.saturating_add(15)
                                                    } else {
                                                        base_sc
                                                    }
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
                                        eval_entry_pred(&a.pred, cx, Ext::Base(eidx), fname, oname, None, None, sz, mt, fl) ^ a.negated
                                    })
                                });
                            if pass_cheap {
                                let mut matched_dir_folded: Option<&str> = None;
                                let pass_path = if !need_path {
                                    true
                                } else if let Some(cd) = dir_path_cached(base, overlay, eidx, &mut dir_cache) {
                                    let ok = path_groups.iter().all(|g| {
                                        g.iter().any(|a| {
                                            eval_entry_pred(
                                                &a.pred,
                                                cx,
                                                Ext::Base(eidx),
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
                                    if ok {
                                        matched_dir_folded = Some(&cd.folded);
                                    }
                                    ok
                                } else {
                                    false
                                };
                                if pass_path {
                                    total_hits = total_hits.saturating_add(1);
                                    let sc = if sort_field == SortField::Relevance {
                                        if rel_by_mtime {
                                            mt
                                        } else if primary.is_none() {
                                            if let (Some(pp), Some(df)) = (primary_path, matched_dir_folded) {
                                                score_path(df, fname, pp, (fl & FLAG_IS_DIR) != 0)
                                            } else if (fl & FLAG_IS_DIR) != 0 {
                                                base_sc.saturating_add(15)
                                            } else {
                                                base_sc
                                            }
                                        } else if (fl & FLAG_IS_DIR) != 0 {
                                            base_sc.saturating_add(15)
                                        } else {
                                            base_sc
                                        }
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
                            eval_entry_pred(&a.pred, cx, Ext::Overlay(oe), &oe.folded, &oe.name, None, None, oe.size, oe.mtime, oe.flags) ^ a.negated
                        })
                    });
                if !pass_cheap {
                    continue;
                }
                let mut matched_dir_folded: Option<String> = None;
                let pass_path = if !need_path {
                    true
                } else if let Some(d) = overlay.reconstruct_overlay_dir_path(base, oe.parent_frn) {
                    let df = fold_name(&d);
                    let ok = path_groups.iter().all(|g| {
                        g.iter().any(|a| {
                            eval_entry_pred(
                                &a.pred,
                                cx,
                                Ext::Overlay(oe),
                                &oe.folded,
                                &oe.name,
                                Some(&df),
                                Some(&d),
                                oe.size,
                                oe.mtime,
                                oe.flags,
                            ) ^ a.negated
                        })
                    });
                    if ok {
                        matched_dir_folded = Some(df);
                    }
                    ok
                } else {
                    false
                };
                if pass_path {
                    total_hits = total_hits.saturating_add(1);
                    let sc = if sort_field == SortField::Relevance {
                        if rel_by_mtime {
                            oe.mtime
                        } else if primary.is_none() {
                            if let (Some(pp), Some(df)) = (primary_path, matched_dir_folded.as_deref()) {
                                score_path(df, &oe.folded, pp, (oe.flags & FLAG_IS_DIR) != 0)
                            } else {
                                score_name(&oe.folded, primary, (oe.flags & FLAG_IS_DIR) != 0)
                            }
                        } else {
                            score_name(&oe.folded, primary, (oe.flags & FLAG_IS_DIR) != 0)
                        }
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
                                    eval_entry_pred(&a.pred, cx, Ext::Base(eidx), fname, oname, None, None, sz, mt, fl) ^ a.negated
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
                                            cx,
                                            Ext::Base(eidx),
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
                                                eval_entry_pred(&a.pred, cx, Ext::Base(eidx), fname, oname, None, None, sz, mt, fl) ^ a.negated
                                            })
                                        });
                                    if pass_cheap {
                                        if let Some(cd) = dir_path_cached(base, overlay, eidx, &mut lcache) {
                                            let pass_path = !need_path
                                                || path_groups.iter().all(|g| {
                                                    g.iter().any(|a| {
                                                        eval_entry_pred(
                                                            &a.pred,
                                                            cx,
                                                            Ext::Base(eidx),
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

const ADS_UNKNOWN: u32 = 0;
const ADS_NO_MATCH: u32 = 1;
const ADS_EXACT_DIR: u32 = 2; // P(d) == needle_trim && !needle_ends_slash
const ADS_TAG_SHIFT: u32 = 28;
const ADS_TAG_PREFIX: u32 = 1; // low 28 bits = pos (P(d) == &needle[..pos], needle[pos] == '\\')
const ADS_TAG_DESCENDANT: u32 = 2; // bits 20..28 = extra_slashes (clamped 255), low 20 bits = dir_len (clamped 0xFFFFF)

#[inline]
fn ads_prefix(pos: usize) -> u32 {
    (ADS_TAG_PREFIX << ADS_TAG_SHIFT) | ((pos as u32) & 0x0FFF_FFFF)
}

#[inline]
fn ads_desc(extra_slashes: u32, dir_len: usize) -> u32 {
    (ADS_TAG_DESCENDANT << ADS_TAG_SHIFT) | ((extra_slashes.min(255) & 0xFF) << 20) | (dir_len.min(0x000F_FFFF) as u32)
}

/// Finds the longest positive single-term `Predicate::Substr { match_path: true }` whose
/// needle begins with `<vol>:\` for the current volume, returning `(group_index, needle)`.
fn pick_primary_abs_path_substr(q: &ParsedQuery, vol_letter: u8) -> Option<(usize, &str)> {
    let vol_lower = vol_letter.to_ascii_lowercase();
    let mut best: Option<(usize, &str)> = None;
    for (gi, grp) in q.groups.iter().enumerate() {
        if grp.len() == 1 && !grp[0].negated {
            if let Predicate::Substr { needle, match_path: true } = &grp[0].pred {
                let nb = needle.as_bytes();
                if nb.len() >= 3 && nb[0] == vol_lower && nb[1] == b':' && nb[2] == b'\\' {
                    if best.map_or(true, |b| needle.len() > b.1.len()) {
                        best = Some((gi, needle.as_str()));
                    }
                }
            }
        }
    }
    best
}

#[inline]
fn classify_abs_dir_trim(dir_trim: &str, needle: &str, needle_trim: &str, needle_ends_slash: bool) -> u32 {
    if !needle_ends_slash && dir_trim == needle_trim {
        return ADS_EXACT_DIR;
    }
    if dir_trim.starts_with(needle) {
        let extra = dir_trim[needle.len()..].bytes().filter(|&b| b == b'\\').count() as u32;
        return ads_desc(extra, dir_trim.len());
    }
    if dir_trim.len() < needle.len()
        && needle.starts_with(dir_trim)
        && needle.as_bytes()[dir_trim.len()] == b'\\'
    {
        return ads_prefix(dir_trim.len());
    }
    ADS_NO_MATCH
}

#[inline]
fn advance_abs_dir(parent_st: u32, name_folded: &str, needle: &str, needle_ends_slash: bool) -> u32 {
    match parent_st {
        ADS_UNKNOWN | ADS_NO_MATCH => ADS_NO_MATCH,
        ADS_EXACT_DIR => {
            // Parent equals `needle` (no trailing slash); child adds `\<name>`.
            ads_desc(1, needle.len() + 1 + name_folded.len())
        }
        v => match v >> ADS_TAG_SHIFT {
            ADS_TAG_DESCENDANT => {
                let extra = ((v >> 20) & 0xFF).saturating_add(1);
                let dlen = (v & 0x000F_FFFF) as usize;
                ads_desc(extra, dlen + 1 + name_folded.len())
            }
            ADS_TAG_PREFIX => {
                let pos = (v & 0x0FFF_FFFF) as usize;
                let rest = &needle[pos + 1..];
                if rest.is_empty() {
                    // `needle` ended with `\` at `pos`; child sits directly under it.
                    return ads_desc(0, pos + 1 + name_folded.len());
                }
                if !needle_ends_slash && name_folded == rest {
                    return ADS_EXACT_DIR;
                }
                if name_folded.starts_with(rest) {
                    return ads_desc(0, pos + 1 + name_folded.len());
                }
                if rest.starts_with(name_folded)
                    && rest.len() > name_folded.len()
                    && rest.as_bytes()[name_folded.len()] == b'\\'
                {
                    return ads_prefix(pos + 1 + name_folded.len());
                }
                ADS_NO_MATCH
            }
            _ => ADS_NO_MATCH,
        },
    }
}

#[inline]
fn eval_and_score_abs_child(
    parent_st: u32,
    name_folded: &str,
    last_sep: usize,
    suffix_name: &str,
    needle_ends_slash: bool,
    is_dir: bool,
) -> Option<u32> {
    let dir_bonus: u32 = if is_dir { 15 } else { 0 };
    match parent_st {
        ADS_UNKNOWN | ADS_NO_MATCH => None,
        ADS_EXACT_DIR => {
            let len_pen = (name_folded.len().min(80) as u32) / 2;
            Some(1200u32.saturating_sub(len_pen).saturating_add(dir_bonus))
        }
        v => match v >> ADS_TAG_SHIFT {
            ADS_TAG_DESCENDANT => {
                let extra_depth = ((v >> 20) & 0xFF).saturating_add(1);
                let dlen = (v & 0x000F_FFFF) as usize;
                let full_len = dlen + 1 + name_folded.len();
                let depth_pen = (extra_depth * 60).min(420);
                let len_pen = (full_len.min(160) as u32) / 2;
                Some(900u32.saturating_sub(depth_pen).saturating_sub(len_pen).saturating_add(dir_bonus))
            }
            ADS_TAG_PREFIX => {
                let pos = (v & 0x0FFF_FFFF) as usize;
                if pos != last_sep {
                    return None;
                }
                if !name_folded.starts_with(suffix_name) {
                    return None;
                }
                if needle_ends_slash {
                    let len_pen = (name_folded.len().min(80) as u32) / 2;
                    return Some(1200u32.saturating_sub(len_pen).saturating_add(dir_bonus));
                }
                if name_folded.len() == suffix_name.len() {
                    return Some(2000 + dir_bonus);
                }
                let full_len = pos + 1 + name_folded.len();
                let len_pen = (full_len.min(160) as u32) / 2;
                Some(900u32.saturating_sub(len_pen).saturating_add(dir_bonus))
            }
            _ => None,
        },
    }
}

/// Builds a compact per-entry directory state table for an absolute path prefix query.
/// Unrelated subtrees are pruned at their top-level folder with zero string allocations.
fn build_abs_dir_states(
    base: &SnapshotView,
    overlay: &DeltaOverlay,
    needle: &str,
    needle_trim: &str,
    needle_ends_slash: bool,
    cancel: &AtomicBool,
) -> (u32, Vec<u32>) {
    let n = base.entry_count();
    let parents = base.parent_idx();
    let flags = base.flags();
    let nids = base.name_id();
    let frns = base.frn();
    let has_mut = overlay.has_dir_mutations;

    let root_bytes = [base.header.volume_letter.to_ascii_lowercase(), b':'];
    let root_str = std::str::from_utf8(&root_bytes).unwrap_or("c:");
    let root_state = classify_abs_dir_trim(root_str, needle, needle_trim, needle_ends_slash);

    let mut states = vec![ADS_UNKNOWN; n];
    let mut chain: Vec<u32> = Vec::with_capacity(32);

    for i in 0..n {
        if (i & 16383) == 0 && cancel.load(Ordering::Relaxed) {
            break;
        }
        if (flags[i] & FLAG_IS_DIR) == 0 || states[i] != ADS_UNKNOWN {
            continue;
        }
        chain.clear();
        let mut cur = i as u32;
        let mut anchor_st = ADS_NO_MATCH;
        for _ in 0..128 {
            if cur == crate::snapshot::ROOT_PARENT || (cur as usize) >= n {
                anchor_st = root_state;
                break;
            }
            let st = states[cur as usize];
            if st != ADS_UNKNOWN {
                anchor_st = st;
                break;
            }
            if has_mut && overlay.is_tombstoned(cur) {
                let dir_frn = frns[cur as usize];
                let computed = overlay
                    .frn_to_added
                    .get(&dir_frn)
                    .and_then(|&add_idx| {
                        let oe = &overlay.added[add_idx as usize];
                        if oe.deleted {
                            return None;
                        }
                        let parent_orig = overlay.reconstruct_overlay_dir_path(base, oe.parent_frn)?;
                        let full = join_path(&fold_name(&parent_orig), &oe.folded);
                        let trimmed = full.trim_end_matches('\\');
                        Some(classify_abs_dir_trim(trimmed, needle, needle_trim, needle_ends_slash))
                    })
                    .unwrap_or(ADS_NO_MATCH);
                states[cur as usize] = computed;
                anchor_st = computed;
                break;
            }
            chain.push(cur);
            cur = parents[cur as usize];
        }
        let mut st = anchor_st;
        for &node in chain.iter().rev() {
            st = if st == ADS_NO_MATCH {
                ADS_NO_MATCH
            } else {
                advance_abs_dir(st, base.folded_name_str(nids[node as usize]), needle, needle_ends_slash)
            };
            states[node as usize] = st;
        }
    }

    (root_state, states)
}

#[allow(clippy::too_many_arguments)]
fn search_volume_abs_path_fast(
    base: &SnapshotView,
    overlay: &DeltaOverlay,
    q: &ParsedQuery,
    abs_grp_idx: usize,
    abs_needle: &str,
    primary: Option<&str>,
    primary_path: Option<&str>,
    name_groups: &[&Vec<QueryAtom>],
    sort_field: SortField,
    sort_asc: bool,
    target_k: usize,
    cancel: &AtomicBool,
    out_hits: &mut Vec<SearchHit>,
) -> u32 {
    let cx = &Cx::new(base, overlay);
    let needle_ends_slash = abs_needle.ends_with('\\');
    let needle_trim = abs_needle.trim_end_matches('\\');
    let last_sep = abs_needle.rfind('\\').unwrap_or(2);
    let suffix_name = &abs_needle[last_sep + 1..];
    let exact_primary = primary_path == Some(abs_needle);

    let (root_state, dir_states) =
        build_abs_dir_states(base, overlay, abs_needle, needle_trim, needle_ends_slash, cancel);
    if cancel.load(Ordering::Relaxed) {
        return 0;
    }

    let other_entry_groups: Vec<&Vec<QueryAtom>> = q
        .groups
        .iter()
        .enumerate()
        .filter(|(gi, g)| *gi != abs_grp_idx && g.iter().any(|a| !a.pred.is_name_only()))
        .map(|(_, g)| g)
        .collect();
    let cheap_groups: Vec<&Vec<QueryAtom>> = other_entry_groups
        .iter()
        .copied()
        .filter(|g| !group_needs_path(g))
        .collect();
    let extra_path_groups: Vec<&Vec<QueryAtom>> = other_entry_groups
        .iter()
        .copied()
        .filter(|g| group_needs_path(g))
        .collect();
    let need_extra_path = !extra_path_groups.is_empty() || (primary.is_none() && !exact_primary);
    let need_orig = other_entry_groups.iter().any(|g| group_needs_orig_name(g))
        || name_groups.iter().any(|g| group_needs_orig_name(g));

    let n = base.entry_count();
    let parents = base.parent_idx();
    let nids = base.name_id();
    let sizes = base.size();
    let mtimes = base.mtime();
    let flags_col = base.flags();
    let has_meta_updates = !overlay.base_meta_updates.is_empty();
    let vol = base.header.volume_letter;

    let chunk_size = 65_536usize;
    let num_chunks = (n + chunk_size - 1) / chunk_size;

    let (mut total_hits, mut merged) = (0..num_chunks)
        .into_par_iter()
        .fold(
            || {
                (
                    0u32,
                    BinaryHeap::<Reverse<NumericCandidate>>::with_capacity(target_k + 1),
                    HashMap::<u32, Option<CachedDir>>::new(),
                )
            },
            |(mut ltotal, mut lheap, mut lcache), ci| {
                let start = ci * chunk_size;
                let end = (start + chunk_size).min(n);
                for i in start..end {
                    if (i & 4095) == 0 && cancel.load(Ordering::Relaxed) {
                        break;
                    }
                    let p = parents[i];
                    let pst = if p == crate::snapshot::ROOT_PARENT {
                        root_state
                    } else if (p as usize) < dir_states.len() {
                        dir_states[p as usize]
                    } else {
                        ADS_NO_MATCH
                    };
                    if pst == ADS_NO_MATCH || pst == ADS_UNKNOWN {
                        continue;
                    }
                    // Skip files under intermediate ancestor directories before `last_sep`.
                    if (pst >> ADS_TAG_SHIFT) == ADS_TAG_PREFIX && ((pst & 0x0FFF_FFFF) as usize) != last_sep {
                        continue;
                    }
                    let eidx = i as u32;
                    if overlay.is_tombstoned(eidx) {
                        continue;
                    }
                    let nid = nids[i];
                    let fname = base.folded_name_str(nid);
                    let (sz, mt, fl) = if has_meta_updates {
                        overlay
                            .meta_override(eidx)
                            .unwrap_or((sizes[i], mtimes[i], flags_col[i]))
                    } else {
                        (sizes[i], mtimes[i], flags_col[i])
                    };
                    let Some(fast_sc) = eval_and_score_abs_child(
                        pst,
                        fname,
                        last_sep,
                        suffix_name,
                        needle_ends_slash,
                        (fl & FLAG_IS_DIR) != 0,
                    ) else {
                        continue;
                    };
                    let oname = if need_orig { base.orig_name_str(nid) } else { "" };
                    if !name_groups.is_empty()
                        && !name_groups
                            .iter()
                            .all(|g| g.iter().any(|a| eval_name_pred(&a.pred, fname, oname) ^ a.negated))
                    {
                        continue;
                    }
                    if !cheap_groups.is_empty()
                        && !cheap_groups.iter().all(|g| {
                            g.iter().any(|a| {
                                eval_entry_pred(&a.pred, cx, Ext::Base(eidx), fname, oname, None, None, sz, mt, fl)
                                    ^ a.negated
                            })
                        })
                    {
                        continue;
                    }
                    let mut sc = if sort_field == SortField::Relevance {
                        if primary.is_some() {
                            score_name(fname, primary, (fl & FLAG_IS_DIR) != 0)
                        } else {
                            fast_sc
                        }
                    } else {
                        0
                    };
                    if need_extra_path {
                        let Some(cd) = dir_path_cached(base, overlay, eidx, &mut lcache) else {
                            continue;
                        };
                        if !extra_path_groups.is_empty()
                            && !extra_path_groups.iter().all(|g| {
                                g.iter().any(|a| {
                                    eval_entry_pred(
                                        &a.pred,
                                        cx,
                                        Ext::Base(eidx),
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
                        {
                            continue;
                        }
                        if sort_field == SortField::Relevance && primary.is_none() && !exact_primary {
                            if let Some(pp) = primary_path {
                                sc = score_path(&cd.folded, fname, pp, (fl & FLAG_IS_DIR) != 0);
                            }
                        }
                    }

                    ltotal = ltotal.saturating_add(1);
                    let (rank_key, tie_key) = make_numeric_rank(sort_field, sort_asc, sc, fname.len(), sz, mt);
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

    // Evaluate live overlay additions/renames with full path predicates.
    let all_path_groups: Vec<&Vec<QueryAtom>> = q
        .groups
        .iter()
        .filter(|g| g.iter().any(|a| !a.pred.is_name_only()) && group_needs_path(g))
        .collect();
    for (oidx, oe) in overlay.added.iter().enumerate() {
        if oe.deleted || cancel.load(Ordering::Relaxed) {
            continue;
        }
        if !name_groups
            .iter()
            .all(|g| g.iter().any(|a| eval_name_pred(&a.pred, &oe.folded, &oe.name) ^ a.negated))
        {
            continue;
        }
        if !cheap_groups.is_empty()
            && !cheap_groups.iter().all(|g| {
                g.iter().any(|a| {
                    eval_entry_pred(
                        &a.pred,
                        cx,
                        Ext::Overlay(oe),
                        &oe.folded,
                        &oe.name,
                        None,
                        None,
                        oe.size,
                        oe.mtime,
                        oe.flags,
                    ) ^ a.negated
                })
            })
        {
            continue;
        }
        let Some(d) = overlay.reconstruct_overlay_dir_path(base, oe.parent_frn) else {
            continue;
        };
        let df = fold_name(&d);
        if !all_path_groups.iter().all(|g| {
            g.iter().any(|a| {
                eval_entry_pred(
                    &a.pred,
                    cx,
                    Ext::Overlay(oe),
                    &oe.folded,
                    &oe.name,
                    Some(&df),
                    Some(&d),
                    oe.size,
                    oe.mtime,
                    oe.flags,
                ) ^ a.negated
            })
        }) {
            continue;
        }
        total_hits = total_hits.saturating_add(1);
        let sc = if sort_field == SortField::Relevance {
            if primary.is_some() {
                score_name(&oe.folded, primary, (oe.flags & FLAG_IS_DIR) != 0)
            } else {
                score_path(&df, &oe.folded, primary_path.unwrap_or(abs_needle), (oe.flags & FLAG_IS_DIR) != 0)
            }
        } else {
            0
        };
        let (rank_key, tie_key) = make_numeric_rank(sort_field, sort_asc, sc, oe.folded.len(), oe.size, oe.mtime);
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
        } else if let Some(dp) = base.reconstruct_dir_path_with_overlay(overlay, c.idx) {
            out_hits.push(SearchHit {
                flags: c.flags,
                volume: vol,
                size: c.size,
                mtime: c.mtime,
                score: c.score,
                name: base.orig_name_str(c.nid).to_string(),
                dir_path: dp,
            });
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
    let cx = &Cx::new(base, overlay);
    let n = base.entry_count();
    let sizes = base.size();
    let mtimes = base.mtime();
    let flags_col = base.flags();
    let name_ids = base.name_id();
    let vol = base.header.volume_letter;
    let has_meta_updates = !overlay.base_meta_updates.is_empty();
    // Mixed groups (`<foo|size:>1mb>`) also test name terms.
    let need_names = entry_groups.iter().any(|g| g.iter().any(|a| a.pred.is_name_only()));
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
                        let (fname, oname) = if need_names {
                            (base.folded_name_str(name_ids[i]), base.orig_name_str(name_ids[i]))
                        } else {
                            ("", "")
                        };
                        let pass = entry_groups.iter().all(|g| {
                            g.iter().any(|a| {
                                eval_entry_pred(&a.pred, cx, Ext::Base(eidx), fname, oname, None, None, sz, mt, fl) ^ a.negated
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
                    eval_entry_pred(&a.pred, cx, Ext::Overlay(oe), &oe.folded, &oe.name, None, None, oe.size, oe.mtime, oe.flags) ^ a.negated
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
    let cx = &Cx::new(base, overlay);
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
                            eval_entry_pred(&a.pred, cx, Ext::Base(eidx), fname, oname, None, None, sz, mt, fl) ^ a.negated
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
                                    cx,
                                    Ext::Base(eidx),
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
                                                    let nid = base.name_id()[i];
                                                    let (fname, oname) = (base.folded_name_str(nid), base.orig_name_str(nid));
                                                    let ok = cheap_groups.iter().all(|g| {
                                                        g.iter().any(|a| {
                                                            eval_entry_pred(&a.pred, cx, Ext::Base(idx), fname, oname, None, None, csz, cmt, cfl)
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
    let cx = &Cx::new(base, overlay);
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
                                eval_entry_pred(&a.pred, cx, Ext::Base(eidx), fname, oname, None, None, sz, mt, fl) ^ a.negated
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
                                    cx,
                                    Ext::Base(eidx),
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
    let cx = &Cx::new(base, overlay);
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
                        cx,
                        Ext::Overlay(oe),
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

/// Entry of one volume: a base snapshot row or an overlay row.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum EntryId {
    Base(u32),
    Overlay(u32),
}

/// Live (size, mtime, flags) of an entry.
fn entry_meta(base: &SnapshotView, overlay: &DeltaOverlay, id: EntryId) -> (u64, u32, u8) {
    match id {
        EntryId::Base(i) => overlay.meta_override(i).unwrap_or_else(|| {
            let i = i as usize;
            (base.size()[i], base.mtime()[i], base.flags()[i])
        }),
        EntryId::Overlay(i) => {
            let e = &overlay.added[i as usize];
            (e.size, e.mtime, e.flags)
        }
    }
}

/// Folded and original name of an entry.
pub fn entry_names<'a>(base: &'a SnapshotView, overlay: &'a DeltaOverlay, id: EntryId) -> (&'a str, &'a str) {
    match id {
        EntryId::Base(i) => {
            let nid = base.name_id()[i as usize];
            (base.folded_name_str(nid), base.orig_name_str(nid))
        }
        EntryId::Overlay(i) => {
            let e = &overlay.added[i as usize];
            (e.folded.as_str(), e.name.as_str())
        }
    }
}

/// Whether an overlay entry passes the name, cheap and path groups.
fn overlay_entry_matches(
    cx: &Cx,
    oe: &OverlayEntry,
    name_groups: &[&Vec<QueryAtom>],
    cheap_groups: &[&Vec<QueryAtom>],
    path_groups: &[&Vec<QueryAtom>],
) -> bool {
    if oe.deleted {
        return false;
    }
    let all = |groups: &[&Vec<QueryAtom>], dir: Option<(&str, &str)>| {
        groups.iter().all(|g| {
            g.iter().any(|a| {
                eval_entry_pred(
                    &a.pred,
                    cx,
                    Ext::Overlay(oe),
                    &oe.folded,
                    &oe.name,
                    dir.map(|d| d.0),
                    dir.map(|d| d.1),
                    oe.size,
                    oe.mtime,
                    oe.flags,
                ) ^ a.negated
            })
        })
    };
    if !name_groups.iter().all(|g| g.iter().any(|a| eval_name_pred(&a.pred, &oe.folded, &oe.name) ^ a.negated)) {
        return false;
    }
    if !all(cheap_groups, None) {
        return false;
    }
    if path_groups.is_empty() {
        return true;
    }
    let Some(d) = cx.overlay.reconstruct_overlay_dir_path(cx.base, oe.parent_frn) else {
        return false;
    };
    all(path_groups, Some((&fold_name(&d), &d)))
}

/// Whether an entry in state `oe` matches `q` on this volume. The state need not be stored
/// in the overlay: live result updates match an entry's states before and after a change.
pub fn state_matches(base: &SnapshotView, overlay: &DeltaOverlay, q: &ParsedQuery, oe: &OverlayEntry) -> bool {
    let cx = Cx::new(base, overlay);
    let name_groups: Vec<&Vec<QueryAtom>> =
        q.groups.iter().filter(|g| g.iter().all(|a| a.pred.is_name_only())).collect();
    let (path_groups, cheap_groups): (Vec<&Vec<QueryAtom>>, Vec<&Vec<QueryAtom>>) = q
        .groups
        .iter()
        .filter(|g| g.iter().any(|a| !a.pred.is_name_only()))
        .partition(|g| group_needs_path(g));
    overlay_entry_matches(&cx, oe, &name_groups, &cheap_groups, &path_groups)
}

/// Whether `q` looks at folder paths, so renaming or moving a folder can change its results.
pub fn uses_paths(q: &ParsedQuery) -> bool {
    q.groups.iter().any(|g| group_needs_path(g))
}

/// Every live entry of the volume matching `q`, unordered (full-list paging and `dupe:`).
pub fn collect_matches(base: &SnapshotView, overlay: &DeltaOverlay, q: &ParsedQuery, cancel: &AtomicBool) -> Vec<EntryId> {
    const CHUNK: usize = 65_536;
    let cx = &Cx::new(base, overlay);
    let name_groups: Vec<&Vec<QueryAtom>> =
        q.groups.iter().filter(|g| g.iter().all(|a| a.pred.is_name_only())).collect();
    let entry_groups: Vec<&Vec<QueryAtom>> =
        q.groups.iter().filter(|g| g.iter().any(|a| !a.pred.is_name_only())).collect();
    let cheap_groups: Vec<&Vec<QueryAtom>> = entry_groups.iter().copied().filter(|g| !group_needs_path(g)).collect();
    let path_groups: Vec<&Vec<QueryAtom>> = entry_groups.iter().copied().filter(|g| group_needs_path(g)).collect();

    let base_ok = |eidx: u32, fname: &str, oname: &str, cache: &mut HashMap<u32, Option<CachedDir>>| -> bool {
        if overlay.is_tombstoned(eidx) {
            return false;
        }
        let (sz, mt, fl) = entry_meta(base, overlay, EntryId::Base(eidx));
        let ok = cheap_groups.iter().all(|g| {
            g.iter().any(|a| eval_entry_pred(&a.pred, cx, Ext::Base(eidx), fname, oname, None, None, sz, mt, fl) ^ a.negated)
        });
        if !ok || path_groups.is_empty() {
            return ok;
        }
        let Some(cd) = dir_path_cached(base, overlay, eidx, cache) else {
            return false;
        };
        path_groups.iter().all(|g| {
            g.iter().any(|a| {
                eval_entry_pred(&a.pred, cx, Ext::Base(eidx), fname, oname, Some(&cd.folded), Some(&cd.orig), sz, mt, fl)
                    ^ a.negated
            })
        })
    };

    let abs_fast = pick_primary_abs_path_substr(q, base.header.volume_letter)
        .filter(|(_, n)| pick_primary_needle(q).is_none() || n.len() > 3);
    let mut out: Vec<EntryId> = if let Some((abs_grp_idx, abs_needle)) = abs_fast {
            let needle_ends_slash = abs_needle.ends_with('\\');
            let needle_trim = abs_needle.trim_end_matches('\\');
            let last_sep = abs_needle.rfind('\\').unwrap_or(2);
            let suffix_name = &abs_needle[last_sep + 1..];
            let (root_state, dir_states) =
                build_abs_dir_states(base, overlay, abs_needle, needle_trim, needle_ends_slash, cancel);
            let extra_path_groups: Vec<&Vec<QueryAtom>> = q
                .groups
                .iter()
                .enumerate()
                .filter(|(gi, g)| *gi != abs_grp_idx && g.iter().any(|a| !a.pred.is_name_only()) && group_needs_path(g))
                .map(|(_, g)| g)
                .collect();
            let n = base.entry_count();
            let parents = base.parent_idx();
            let nids = base.name_id();
            (0..n.div_ceil(CHUNK))
                .into_par_iter()
                .flat_map_iter(|ci| {
                    let mut cache = HashMap::new();
                    let mut v = Vec::new();
                    for i in ci * CHUNK..((ci + 1) * CHUNK).min(n) {
                        if (i & 4095) == 0 && cancel.load(Ordering::Relaxed) {
                            break;
                        }
                        let p = parents[i];
                        let pst = if p == crate::snapshot::ROOT_PARENT {
                            root_state
                        } else if (p as usize) < dir_states.len() {
                            dir_states[p as usize]
                        } else {
                            ADS_NO_MATCH
                        };
                        if pst == ADS_NO_MATCH || pst == ADS_UNKNOWN {
                            continue;
                        }
                        if (pst >> ADS_TAG_SHIFT) == ADS_TAG_PREFIX && ((pst & 0x0FFF_FFFF) as usize) != last_sep {
                            continue;
                        }
                        let eidx = i as u32;
                        if overlay.is_tombstoned(eidx) {
                            continue;
                        }
                        let nid = nids[i];
                        let fname = base.folded_name_str(nid);
                        if eval_and_score_abs_child(pst, fname, last_sep, suffix_name, needle_ends_slash, false).is_none() {
                            continue;
                        }
                        let oname = base.orig_name_str(nid);
                        if !name_groups
                            .iter()
                            .all(|g| g.iter().any(|a| eval_name_pred(&a.pred, fname, oname) ^ a.negated))
                        {
                            continue;
                        }
                        let (sz, mt, fl) = entry_meta(base, overlay, EntryId::Base(eidx));
                        if !cheap_groups.iter().all(|g| {
                            g.iter().any(|a| {
                                eval_entry_pred(&a.pred, cx, Ext::Base(eidx), fname, oname, None, None, sz, mt, fl)
                                    ^ a.negated
                            })
                        }) {
                            continue;
                        }
                        if !extra_path_groups.is_empty() {
                            let Some(cd) = dir_path_cached(base, overlay, eidx, &mut cache) else {
                                continue;
                            };
                            if !extra_path_groups.iter().all(|g| {
                                g.iter().any(|a| {
                                    eval_entry_pred(
                                        &a.pred,
                                        cx,
                                        Ext::Base(eidx),
                                        fname,
                                        oname,
                                        Some(&cd.folded),
                                        Some(&cd.orig),
                                        sz,
                                        mt,
                                        fl,
                                    ) ^ a.negated
                                })
                            }) {
                                continue;
                            }
                        }
                        v.push(EntryId::Base(eidx));
                    }
                    v
                })
                .collect()
    } else if name_groups.is_empty() {
            let n = base.entry_count();
            let need_names = !entry_groups.is_empty();
            (0..n.div_ceil(CHUNK))
                .into_par_iter()
                .flat_map_iter(|ci| {
                    let mut cache = HashMap::new();
                    let mut v = Vec::new();
                    for i in ci * CHUNK..((ci + 1) * CHUNK).min(n) {
                        if (i & 4095) == 0 && cancel.load(Ordering::Relaxed) {
                            break;
                        }
                        let (fname, oname) = if need_names {
                            let nid = base.name_id()[i];
                            (base.folded_name_str(nid), base.orig_name_str(nid))
                        } else {
                            ("", "")
                        };
                        if base_ok(i as u32, fname, oname, &mut cache) {
                            v.push(EntryId::Base(i as u32));
                        }
                    }
                    v
                })
                .collect()
        } else {
            let nids = candidate_nids(base, q, &name_groups, cancel);
            let metas = base.name_meta();
            let next = base.name_next_entry();
            nids.par_chunks(4096)
                .flat_map_iter(|chunk| {
                    let mut cache = HashMap::new();
                    let mut v = Vec::new();
                    for &nid in chunk {
                        if cancel.load(Ordering::Relaxed) {
                            break;
                        }
                        let (fname, oname) = (base.folded_name_str(nid), base.orig_name_str(nid));
                        let mut e = metas[nid as usize].first_entry;
                        while e != NO_LINK {
                            if base_ok(e, fname, oname, &mut cache) {
                                v.push(EntryId::Base(e));
                            }
                            e = next[e as usize];
                        }
                    }
                    v
                })
                .collect()
    };
    for (i, oe) in overlay.added.iter().enumerate() {
        if overlay_entry_matches(cx, oe, &name_groups, &cheap_groups, &path_groups) {
            out.push(EntryId::Overlay(i as u32));
        }
    }
    out
}

/// Result row for an entry. Rows of a cached list stay addressable after the entry is
/// deleted (last known name; empty folder when its chain is gone) so pages keep their size.
pub fn entry_hit(base: &SnapshotView, overlay: &DeltaOverlay, id: EntryId, q: &ParsedQuery) -> SearchHit {
    let (size, mtime, flags) = entry_meta(base, overlay, id);
    let (folded, orig) = entry_names(base, overlay, id);
    let dir_path = match id {
        EntryId::Base(i) => base.reconstruct_dir_path_with_overlay(overlay, i),
        EntryId::Overlay(i) => overlay.reconstruct_overlay_dir_path(base, overlay.added[i as usize].parent_frn),
    }
    .unwrap_or_default();
    let dir_folded = if pick_primary_needle(q).is_none() && pick_primary_path(q).is_some() {
        Some(fold_name(&dir_path))
    } else {
        None
    };
    SearchHit {
        flags,
        volume: base.header.volume_letter,
        size,
        mtime,
        score: relevance_score(q, dir_folded.as_deref(), folded, (flags & FLAG_IS_DIR) != 0, mtime),
        name: orig.to_string(),
        dir_path,
    }
}

/// One volume's state as seen by a full-list sort.
pub struct VolRef<'a> {
    pub base: &'a SnapshotView,
    pub overlay: &'a DeltaOverlay,
}

/// Item of a full sorted result list: volume slot, overlay bit and entry index in one u64
/// (8 bytes per hit keeps multi-million-hit lists small).
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord)]
pub struct DeepItem(u64);

impl DeepItem {
    pub fn new(vol: u8, id: EntryId) -> Self {
        let v = (vol as u64) << 40;
        match id {
            EntryId::Base(i) => Self(v | i as u64),
            EntryId::Overlay(i) => Self(v | 1 << 32 | i as u64),
        }
    }

    pub fn vol(self) -> usize {
        (self.0 >> 40) as usize
    }

    pub fn id(self) -> EntryId {
        let i = self.0 as u32;
        if (self.0 >> 32) & 1 != 0 { EntryId::Overlay(i) } else { EntryId::Base(i) }
    }
}

/// Relevance score an entry gets in the Top-K paths (mtime when neither name nor path term ranks it).
pub fn relevance_score(q: &ParsedQuery, dir_folded: Option<&str>, folded_name: &str, is_dir: bool, mtime: u32) -> u32 {
    if relevance_is_mtime(q) {
        mtime
    } else if let Some(primary) = pick_primary_needle(q) {
        score_name(folded_name, Some(primary), is_dir)
    } else if let (Some(pp), Some(df)) = (pick_primary_path(q), dir_folded) {
        score_path(df, folded_name, pp, is_dir)
    } else {
        score_name(folded_name, None, is_dir)
    }
}

/// Relevance falls back to newest-first when neither a name term nor a path term ranks entries.
fn relevance_is_mtime(q: &ParsedQuery) -> bool {
    q.groups.iter().all(|g| g.iter().any(|a| !a.pred.is_name_only())) && pick_primary_path(q).is_none()
}

/// The folded path of every distinct parent folder of `items`, keyed by (volume, parent key).
/// A broad query can span hundreds of thousands of folders, so the paths are rebuilt in
/// parallel. Gives `None` once `cancel` is set: the caller holds the overlays' read locks.
fn folded_parent_dirs(
    items: &[DeepItem],
    vols: &[VolRef],
    cancel: &AtomicBool,
) -> Option<HashMap<(usize, u64), String>> {
    let mut reps: HashMap<(usize, u64), EntryId> = HashMap::new();
    for (n, it) in items.iter().enumerate() {
        if n % 65536 == 0 && cancel.load(Ordering::Relaxed) {
            return None;
        }
        reps.entry((it.vol(), parent_key(&vols[it.vol()], it.id()))).or_insert(it.id());
    }
    let dirs: HashMap<(usize, u64), String> = reps
        .into_par_iter()
        .map(|(key, id)| {
            if cancel.load(Ordering::Relaxed) {
                return (key, String::new());
            }
            let v = &vols[key.0];
            let d = match id {
                EntryId::Base(i) => v.base.reconstruct_dir_path_with_overlay(v.overlay, i),
                EntryId::Overlay(i) => {
                    v.overlay.reconstruct_overlay_dir_path(v.base, v.overlay.added[i as usize].parent_frn)
                }
            };
            (key, fold_name(&d.unwrap_or_default()))
        })
        .collect();
    (!cancel.load(Ordering::Relaxed)).then_some(dirs)
}

/// Sorts a full result list in the order `sort_hits` gives, ties broken by volume and entry.
/// Once `cancel` is set it may return early, leaving `items` unsorted.
pub fn sort_deep(
    items: &mut Vec<DeepItem>,
    vols: &[VolRef],
    q: &ParsedQuery,
    field: SortField,
    asc: bool,
    cancel: &AtomicBool,
) {
    struct Key<'a> {
        num: u64,
        dir: u32,
        name: &'a str,
        item: DeepItem,
    }
    // Path order ranks every distinct folder once, then sorts entries by (folder, name).
    let mut dir_rank: HashMap<(usize, u64), u32> = HashMap::new();
    if field == SortField::Path {
        let Some(dirs) = folded_parent_dirs(items, vols, cancel) else {
            return;
        };
        let mut sorted: Vec<((usize, u64), String)> = dirs.into_iter().collect();
        sorted.par_sort_unstable_by(|a, b| a.1.cmp(&b.1));
        // Equal paths (a folder reachable as both a base and an overlay parent) share a rank.
        let mut rank = 0u32;
        for i in 0..sorted.len() {
            if i > 0 && sorted[i].1 != sorted[i - 1].1 {
                rank += 1;
            }
            dir_rank.insert(sorted[i].0, rank);
        }
    }
    let by_mtime = field == SortField::Relevance && relevance_is_mtime(q);
    let primary = pick_primary_needle(q);
    let primary_path = pick_primary_path(q);
    let by_path = field == SortField::Relevance && !by_mtime && primary.is_none() && primary_path.is_some();
    let dir_folded_map: HashMap<(usize, u64), String> = if by_path {
        match folded_parent_dirs(items, vols, cancel) {
            Some(m) => m,
            None => return,
        }
    } else {
        HashMap::new()
    };
    if cancel.load(Ordering::Relaxed) {
        return;
    }
    let mut keys: Vec<Key> = items
        .par_iter()
        .map(|it| {
            let v = &vols[it.vol()];
            let (fname, oname) = entry_names(v.base, v.overlay, it.id());
            let (size, mtime, flags) = entry_meta(v.base, v.overlay, it.id());
            let num = match field {
                SortField::Size => size,
                SortField::Mtime => mtime as u64,
                SortField::Relevance if by_mtime => (u32::MAX - mtime) as u64,
                SortField::Relevance if by_path => {
                    let df = &dir_folded_map[&(it.vol(), parent_key(v, it.id()))];
                    let sc = score_path(df, fname, primary_path.unwrap(), (flags & FLAG_IS_DIR) != 0);
                    ((u32::MAX - sc) as u64) << 32 | oname.len() as u64
                }
                SortField::Relevance => {
                    let sc = score_name(fname, primary, (flags & FLAG_IS_DIR) != 0);
                    ((u32::MAX - sc) as u64) << 32 | oname.len() as u64
                }
                _ => 0,
            };
            let dir = if field == SortField::Path { dir_rank[&(it.vol(), parent_key(v, it.id()))] } else { 0 };
            Key { num, dir, name: fname, item: *it }
        })
        .collect();
    let use_name = matches!(field, SortField::Name | SortField::Path) || (field == SortField::Relevance && !by_mtime);
    keys.par_sort_unstable_by(|a, b| {
        let ord = a
            .num
            .cmp(&b.num)
            .then(a.dir.cmp(&b.dir))
            .then_with(|| if use_name { a.name.cmp(b.name) } else { std::cmp::Ordering::Equal })
            .then(a.item.cmp(&b.item));
        if field == SortField::Relevance || asc { ord } else { ord.reverse() }
    });
    *items = keys.into_iter().map(|k| k.item).collect();
}

/// Identity of an entry's parent folder within its volume.
fn parent_key(v: &VolRef, id: EntryId) -> u64 {
    match id {
        EntryId::Base(i) => v.base.parent_idx()[i as usize] as u64,
        EntryId::Overlay(i) => 1u64 << 63 | v.overlay.added[i as usize].parent_frn,
    }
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
                ext: Default::default(),
            });
        }
        write_snapshot(&sp, b'F', 1, 1, 100, entries.as_slice()).unwrap();
        let view = SnapshotView::open(sp, 1).unwrap();
        let mut ov = DeltaOverlay::new(view.entry_count(), 100);
        for i in (0..60_000u64).step_by(17) {
            ov.apply_record(&view, WalRecord::Delete { frn: 100 + i }, false);
        }
        for i in (3..60_000u64).step_by(29) {
            ov.apply_record(&view, WalRecord::MetaUpdate { frn: 100 + i, size: 1, mtime: 9, flags: 0, ext: Default::default() }, false);
        }
        ov.apply_record(
            &view,
            WalRecord::Upsert { frn: 900_000, parent_frn: 100, size: 1, mtime: 1, flags: 0, name: "a".into(), ext: Default::default() },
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
            RawEntry { frn: 10, parent_frn: 0, name: "Work".into(), size: 0, mtime: 1000, flags: FLAG_IS_DIR, ext: Default::default() },
            RawEntry { frn: 20, parent_frn: 10, name: "report.pdf".into(), size: 25 * 1024 * 1024, mtime: 2000, flags: 0, ext: Default::default() },
            RawEntry { frn: 30, parent_frn: 10, name: "notes.txt".into(), size: 1024, mtime: 1500, flags: 0, ext: Default::default() },
            RawEntry { frn: 40, parent_frn: 10, name: "Archive".into(), size: 0, mtime: 1200, flags: FLAG_IS_DIR, ext: Default::default() },
            RawEntry { frn: 50, parent_frn: 40, name: "中文报告.pdf".into(), size: 4096, mtime: 2500, flags: 0, ext: Default::default() },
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
                ext: Default::default(),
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

    fn syntax_fixture(tag: &str) -> (std::path::PathBuf, SnapshotView) {
        use crate::snapshot::{FLAG_HIDDEN, FLAG_SYSTEM};
        let dir = std::env::temp_dir().join(format!("sg_q_{tag}_{}", std::process::id()));
        let _ = fs::remove_dir_all(&dir);
        let sp = dir.join("vol_F.1.snap");
        let x = |attrs: u32, ctime: u32| ExtMeta { ctime, atime: 0, attrs, sec_id: 0 };
        let e = |frn: u64, parent_frn: u64, name: &str, size: u64, flags: u8, ext: ExtMeta| RawEntry {
            frn,
            parent_frn,
            name: name.into(),
            size,
            mtime: 1_000 + frn as u32,
            flags,
            ext,
        };
        let entries = vec![
            e(10, 0, "Work", 0, FLAG_IS_DIR, x(0x10, 0)),
            e(20, 10, "report.pdf", 25 << 20, 0, x(0x20, 1_577_836_800)), // 2020-01-01
            e(30, 10, "notes.txt", 1024, 0, x(0x20, 1_704_067_200)),      // 2024-01-01
            e(40, 10, "Archive", 0, FLAG_IS_DIR, x(0x10, 0)),
            e(50, 40, "中文报告.pdf", 4096, 0, x(0x20, 0)),
            e(55, 40, "文件夹", 0, FLAG_IS_DIR, x(0x10, 0)),
            e(60, 0, "Hidden", 0, FLAG_IS_DIR | FLAG_HIDDEN, x(0x12, 0)),
            e(61, 60, "secret.txt", 10, 0, x(0x20, 0)),
            e(62, 60, "notes.txt", 20, 0, x(0x20, 0)),
            e(70, 10, "my log.txt", 30, 0, x(0x20, 0)),
            e(71, 10, "catalog.txt", 40, 0, x(0x20, 0)),
            e(80, 0, "sys.dat", 50, FLAG_SYSTEM, x(0x24, 0)),
        ];
        write_snapshot(&sp, b'F', 1, 1, 100, entries.as_slice()).unwrap();
        (dir.clone(), SnapshotView::open(sp, 1).unwrap())
    }

    /// Sorted names of every hit, checking that the Top-K scan and `collect_matches` agree.
    fn hit_names(view: &SnapshotView, ov: &DeltaOverlay, q: &ParsedQuery, field: SortField) -> Vec<String> {
        let cancel = AtomicBool::new(false);
        let mut hits = Vec::new();
        let n = search_volume(view, ov, q, field, true, 1000, &cancel, &mut hits);
        assert_eq!(n as usize, hits.len());
        let mut a: Vec<String> = hits.into_iter().map(|h| h.name).collect();
        a.sort();
        let mut b: Vec<String> = collect_matches(view, ov, q, &cancel)
            .into_iter()
            .map(|id| entry_names(view, ov, id).1.to_string())
            .collect();
        b.sort();
        assert_eq!(a, b, "collect_matches disagrees for {q:?}");
        a
    }

    #[test]
    fn extended_syntax_options_and_pinyin() {
        let (dir, view) = syntax_fixture("syntax");
        let ov = DeltaOverlay::new(view.entry_count(), 100);
        let run = |query: &str, field: SortField| hit_names(&view, &ov, &parse_query(query), field);
        let check = |query: &str, want: &[&str]| {
            for field in [SortField::Relevance, SortField::Name, SortField::Path, SortField::Size, SortField::Mtime] {
                assert_eq!(run(query, field), want, "{query} sorted by {field:?}");
            }
        };
        check("<report|notes> ext:txt", &["notes.txt", "notes.txt"]);
        check("<report | notes> ext:pdf", &["report.pdf"]);
        check("!<ext:txt|ext:pdf> file:", &["sys.dat"]);
        check("dc:<2022 file:", &["report.pdf"]);
        check("dc:2024", &["notes.txt"]);
        check("attrib:h", &["Hidden"]);
        check("attrib:ds", &[]);
        check("depth:1", &["Hidden", "Work", "sys.dat"]);
        check("depth:3 file:", &["中文报告.pdf"]);
        check("len:<=7 file:", &["sys.dat"]);
        check("ww:log", &["my log.txt"]);
        check("log", &["catalog.txt", "my log.txt"]);
        check("folder: size:>20mb", &["Work"]);
        // Name terms inside mixed groups are tested against the real name on every path.
        check("<notes|size:>20mb>", &["Work", "notes.txt", "notes.txt", "report.pdf"]);
        assert_eq!(run("doc:", SortField::Size).len(), 7);
        assert!(parse_query("dupe: notes").dupe);

        // Options: hidden/system attributes (with descendants) and excluded folders.
        let base = parse_query("");
        let with = |o: SearchOptions| hit_names(&view, &ov, &base.for_volume(b'F', &o, &[]), SortField::Name);
        let all = with(SearchOptions::default());
        assert_eq!(all.len(), 12);
        let no_hidden = with(SearchOptions { hide_hidden: true, ..Default::default() });
        assert!(!no_hidden.iter().any(|n| n == "Hidden" || n == "secret.txt"));
        assert_eq!(no_hidden.len(), 9);
        let no_system = with(SearchOptions { hide_system: true, ..Default::default() });
        assert!(!no_system.iter().any(|n| n == "sys.dat"));
        assert_eq!(no_system.len(), 11);
        let excl = with(SearchOptions { exclude: vec![r"F:\Work\Archive\".into(), r"F:\Work\Arch".into()], ..Default::default() });
        assert_eq!(excl.len(), 9, "{excl:?}");
        assert!(excl.iter().any(|n| n == "Work"));
        let other_drive = with(SearchOptions { exclude: vec![r"C:\Work".into()], ..Default::default() });
        assert_eq!(other_drive.len(), 12);
        assert_eq!(with(SearchOptions { exclude: vec![r"f:\".into()], ..Default::default() }).len(), 0);

        // Pinyin: full, initials and mixed spellings of CJK names; plain parse stays literal.
        let py = |query: &str| hit_names(&view, &ov, &parse_query_with(query, true), SortField::Relevance);
        assert_eq!(py("wjj"), ["文件夹"]);
        assert_eq!(py("wenjianjia"), ["文件夹"]);
        assert_eq!(py("zwbg"), ["中文报告.pdf"]);
        assert_eq!(py("baogao pdf"), ["中文报告.pdf"]);
        assert_eq!(py("notes"), ["notes.txt", "notes.txt"]);
        assert!(run("wjj", SortField::Relevance).is_empty());

        drop(view);
        let _ = fs::remove_dir_all(&dir);
    }

    #[test]
    fn deep_list_sorts_like_top_k() {
        let (dir, view) = syntax_fixture("deep");
        let mut ov = DeltaOverlay::new(view.entry_count(), 100);
        ov.apply_record(
            &view,
            WalRecord::Upsert { frn: 90, parent_frn: 40, size: 0, mtime: 5, flags: 0, name: "zeta notes.md".into(), ext: Default::default() },
            false,
        );
        ov.apply_record(&view, WalRecord::MetaUpdate { frn: 90, size: 77, mtime: 5, flags: 0, ext: Default::default() }, false);
        let cancel = AtomicBool::new(false);
        let refs = [VolRef { base: &view, overlay: &ov }];
        for query in ["", "notes", "file:", "<txt|pdf> !log"] {
            let q = parse_query(query);
            for field in [SortField::Relevance, SortField::Name, SortField::Path, SortField::Size, SortField::Mtime] {
                for asc in [true, false] {
                    let mut items: Vec<DeepItem> =
                        collect_matches(&view, &ov, &q, &cancel).into_iter().map(|id| DeepItem::new(0, id)).collect();
                    sort_deep(&mut items, &refs, &q, field, asc, &cancel);
                    let deep: Vec<SearchHit> = items.iter().map(|it| entry_hit(&view, &ov, it.id(), &q)).collect();
                    let mut top = Vec::new();
                    search_volume(&view, &ov, &q, field, asc, 1000, &cancel, &mut top);
                    sort_hits(&mut top, field, asc);
                    assert_eq!(deep.len(), top.len(), "{query:?} {field:?}");
                    // Same order up to rows the Top-K comparator considers equal.
                    let mut resorted = deep.clone();
                    sort_hits(&mut resorted, field, asc);
                    let key = |h: &SearchHit| match field {
                        SortField::Relevance => format!("{:010}|{:04}", u32::MAX - h.score, h.name.len()),
                        SortField::Name => h.name.to_lowercase(),
                        SortField::Path => format!("{}|{}", h.dir_path.to_lowercase(), h.name.to_lowercase()),
                        SortField::Size => format!("{:020}", h.size),
                        SortField::Mtime => format!("{:010}", h.mtime),
                    };
                    let a: Vec<String> = deep.iter().map(key).collect();
                    let b: Vec<String> = top.iter().map(key).collect();
                    assert_eq!(a, b, "{query:?} {field:?} asc={asc}");
                }
            }
        }
        // A cancelled sort gives up but keeps every item.
        let cancelled = AtomicBool::new(true);
        for query in ["notes", r"\"] {
            let q = parse_query(query);
            let mut items: Vec<DeepItem> =
                collect_matches(&view, &ov, &q, &cancel).into_iter().map(|id| DeepItem::new(0, id)).collect();
            let n = items.len();
            for field in [SortField::Relevance, SortField::Path] {
                sort_deep(&mut items, &refs, &q, field, false, &cancelled);
                assert_eq!(items.len(), n, "{query:?} {field:?}");
            }
        }
        drop(view);
        let _ = fs::remove_dir_all(&dir);
    }

    #[test]
    fn path_query_ranks_exact_folder_first_in_top_k_and_deep_list() {
        use crate::snapshot::{RawEntry, write_snapshot};

        let dir = std::env::temp_dir().join(format!("sg_q_path_rank_{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&dir);
        let sp = dir.join("vol_F.1.snap");
        let e = |frn: u64, parent_frn: u64, name: &str, size: u64, mtime: u32, flags: u8| RawEntry {
            frn,
            parent_frn,
            name: name.into(),
            size,
            mtime,
            flags,
            ext: ExtMeta::default(),
        };
        let entries = vec![
            e(10, 0, "Project", 0, 50, FLAG_IS_DIR),
            e(20, 10, "Golang", 0, 60, FLAG_IS_DIR),
            e(30, 20, "SnipGlyph", 0, 100, FLAG_IS_DIR),
            e(40, 30, "cmd", 0, 200, FLAG_IS_DIR),
            e(50, 30, "go.mod", 128, 500, 0),
            e(60, 30, "internal", 0, 300, FLAG_IS_DIR),
            e(70, 60, "app", 0, 400, FLAG_IS_DIR),
            e(80, 70, "app.go", 4096, 999_999, 0),
            e(90, 20, "SnipGlyph-backup", 0, 888_888, FLAG_IS_DIR),
        ];
        write_snapshot(&sp, b'F', 1, 1, 100, entries.as_slice()).unwrap();
        let view = SnapshotView::open(sp, 1).unwrap();
        let ov = DeltaOverlay::new(view.entry_count(), 100);
        let cancel = AtomicBool::new(false);

        // 1. Exact fixed folder path -> SnipGlyph folder itself must be #1 in both Top-K and deep list.
        let q = parse_query(r"F:\Project\Golang\SnipGlyph");
        let mut hits = Vec::new();
        let total = search_volume(&view, &ov, &q, SortField::Relevance, false, 20, &cancel, &mut hits);
        sort_hits(&mut hits, SortField::Relevance, false);
        assert_eq!(total as usize, hits.len());
        assert_eq!(join_path(&hits[0].dir_path, &hits[0].name), r"F:\Project\Golang\SnipGlyph");
        assert!(hits[0].score >= 2000);
        // Direct children (`cmd`, `go.mod`, `internal`) rank before nested `app.go` despite `app.go` having newest mtime.
        let pos = |p: &str| hits.iter().position(|h| join_path(&h.dir_path, &h.name) == p).unwrap();
        assert!(pos(r"F:\Project\Golang\SnipGlyph\cmd") < pos(r"F:\Project\Golang\SnipGlyph\internal\app\app.go"));
        assert!(pos(r"F:\Project\Golang\SnipGlyph\go.mod") < pos(r"F:\Project\Golang\SnipGlyph\internal\app\app.go"));

        // Verify sort_deep matches Top-K ordering and scores.
        let mut deep: Vec<DeepItem> = collect_matches(&view, &ov, &q, &cancel)
            .into_iter()
            .map(|id| DeepItem::new(0, id))
            .collect();
        let vols = [VolRef { base: &view, overlay: &ov }];
        sort_deep(&mut deep, &vols, &q, SortField::Relevance, false, &cancel);
        let deep_hits: Vec<SearchHit> = deep.iter().map(|it| entry_hit(&view, &ov, it.id(), &q)).collect();
        let to_paths = |hs: &[SearchHit]| {
            hs.iter().map(|h| (h.score, join_path(&h.dir_path, &h.name))).collect::<Vec<_>>()
        };
        assert_eq!(to_paths(&deep_hits), to_paths(&hits));

        // 2. Relative folder path (`Golang\SnipGlyph`) -> exact folder suffix ranks #1.
        let q_rel = parse_query(r"Golang\SnipGlyph");
        let mut rel_hits = Vec::new();
        search_volume(&view, &ov, &q_rel, SortField::Relevance, false, 20, &cancel, &mut rel_hits);
        sort_hits(&mut rel_hits, SortField::Relevance, false);
        assert_eq!(join_path(&rel_hits[0].dir_path, &rel_hits[0].name), r"F:\Project\Golang\SnipGlyph");

        // 3. Trailing backslash (`F:\Project\Golang\SnipGlyph\`) -> direct children rank before deep files.
        let q_in = parse_query(r"F:\Project\Golang\SnipGlyph\");
        let mut in_hits = Vec::new();
        search_volume(&view, &ov, &q_in, SortField::Relevance, false, 20, &cancel, &mut in_hits);
        sort_hits(&mut in_hits, SortField::Relevance, false);
        assert_eq!(in_hits[0].dir_path, r"F:\Project\Golang\SnipGlyph");

        // 4. Partial folder prefix (`F:\Project\Golang\Snip`) -> folder ranks before deeper files.
        let q_pre = parse_query(r"F:\Project\Golang\Snip");
        let mut pre_hits = Vec::new();
        search_volume(&view, &ov, &q_pre, SortField::Relevance, false, 20, &cancel, &mut pre_hits);
        sort_hits(&mut pre_hits, SortField::Relevance, false);
        assert_eq!(join_path(&pre_hits[0].dir_path, &pre_hits[0].name), r"F:\Project\Golang\SnipGlyph");

        drop(view);
        let _ = std::fs::remove_dir_all(&dir);
    }

    #[test]
    fn abs_path_fast_scan_handles_prefix_traps_ext_and_overlay_moves() {
        use crate::snapshot::{RawEntry, WalRecord, write_snapshot};

        let dir = std::env::temp_dir().join(format!("sg_q_abs_fast_{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&dir);
        let sp = dir.join("vol_F.1.snap");
        let e = |frn: u64, parent_frn: u64, name: &str, size: u64, mtime: u32, flags: u8| RawEntry {
            frn,
            parent_frn,
            name: name.into(),
            size,
            mtime,
            flags,
            ext: ExtMeta::default(),
        };
        // Includes `F:\Pro` (false-prefix trap for `F:\Project`), sibling `SnipGlyph-bak`,
        // and a directory `TempDir` that will be moved under `SnipGlyph` via DeltaOverlay.
        let entries = vec![
            e(1, 0, "Pro", 0, 10, FLAG_IS_DIR),
            e(2, 1, "ject", 0, 20, FLAG_IS_DIR),
            e(3, 2, "fake.go", 10, 30, 0),
            e(10, 0, "Project", 0, 50, FLAG_IS_DIR),
            e(20, 10, "Golang", 0, 60, FLAG_IS_DIR),
            e(30, 20, "SnipGlyph", 0, 100, FLAG_IS_DIR),
            e(40, 30, "main.go", 200, 200, 0),
            e(50, 30, "README.md", 300, 300, 0),
            e(60, 0, "TempDir", 0, 70, FLAG_IS_DIR),
            e(61, 60, "moved_child.go", 400, 900, 0),
            e(70, 20, "SnipGlyph-bak", 0, 80, FLAG_IS_DIR),
            e(71, 70, "old.go", 500, 850, 0),
        ];
        write_snapshot(&sp, b'F', 1, 1, 100, entries.as_slice()).unwrap();
        let view = SnapshotView::open(sp, 1).unwrap();
        let mut ov = DeltaOverlay::new(view.entry_count(), 100);
        // Move `F:\TempDir` (frn=60) under `F:\Project\Golang\SnipGlyph` (frn=30) as `Moved`.
        ov.apply_record(
            &view,
            WalRecord::Upsert {
                frn: 60,
                parent_frn: 30,
                size: 0,
                mtime: 950,
                flags: FLAG_IS_DIR,
                ext: ExtMeta::default(),
                name: "Moved".into(),
            },
            false,
        );
        // Add a brand-new overlay file directly inside `SnipGlyph`.
        ov.apply_record(
            &view,
            WalRecord::Upsert {
                frn: 999,
                parent_frn: 30,
                size: 123,
                mtime: 999,
                flags: 0,
                ext: ExtMeta::default(),
                name: "live.go".into(),
            },
            false,
        );

        let cancel = AtomicBool::new(false);
        for raw in [
            r"F:\Project\Golang\SnipGlyph",
            r"F:\Project\Golang\SnipGlyph ext:go",
            r"F:\Project\Golang\SnipGlyph a",
            r"F:\Project\Golang\SnipGlyph main.go",
            r"F:\Project\Golang\SnipGlyph\",
            r"F:\Project\Golang\Snip",
            r"F:\",
        ] {
            let q = parse_query(raw);
            let mut hits = Vec::new();
            let total = search_volume(&view, &ov, &q, SortField::Relevance, false, 100, &cancel, &mut hits);
            sort_hits(&mut hits, SortField::Relevance, false);

            // Cross-check against direct exhaustive path match over every live entry.
            let mut want: Vec<String> = Vec::new();
            for i in 0..view.entry_count() {
                if ov.is_tombstoned(i as u32) {
                    continue;
                }
                let Some(dp) = view.reconstruct_dir_path_with_overlay(&ov, i as u32) else {
                    continue;
                };
                let full = join_path(&dp, view.orig_name_str(view.name_id()[i]));
                let full_l = fold_name(&full);
                let q_needle = pick_primary_path(&q).unwrap();
                let mut ok = full_l.contains(q_needle);
                if raw.contains("ext:go") {
                    ok = ok && full_l.ends_with(".go");
                }
                if let Some(p) = pick_primary_needle(&q) {
                    let name_l = full_l.rsplit('\\').next().unwrap_or("");
                    ok = ok && name_l.contains(p);
                }
                if ok {
                    want.push(full);
                }
            }
            for oe in &ov.added {
                if oe.deleted {
                    continue;
                }
                let Some(dp) = ov.reconstruct_overlay_dir_path(&view, oe.parent_frn) else {
                    continue;
                };
                let full = join_path(&dp, &oe.name);
                let full_l = fold_name(&full);
                let q_needle = pick_primary_path(&q).unwrap();
                let mut ok = full_l.contains(q_needle);
                if raw.contains("ext:go") {
                    ok = ok && full_l.ends_with(".go");
                }
                if let Some(p) = pick_primary_needle(&q) {
                    let name_l = full_l.rsplit('\\').next().unwrap_or("");
                    ok = ok && name_l.contains(p);
                }
                if ok {
                    want.push(full);
                }
            }
            want.sort();
            let mut got: Vec<String> = hits.iter().map(|h| join_path(&h.dir_path, &h.name)).collect();
            got.sort();
            assert_eq!(total as usize, want.len(), "total mismatch for {raw}");
            assert_eq!(got, want, "hit set mismatch for {raw}");

            // Deep list must match Top-K order and scores identically.
            let mut deep: Vec<DeepItem> = collect_matches(&view, &ov, &q, &cancel)
                .into_iter()
                .map(|id| DeepItem::new(0, id))
                .collect();
            let vols = [VolRef { base: &view, overlay: &ov }];
            sort_deep(&mut deep, &vols, &q, SortField::Relevance, false, &cancel);
            let deep_hits: Vec<SearchHit> = deep.iter().map(|it| entry_hit(&view, &ov, it.id(), &q)).collect();
            let sig = |hs: &[SearchHit]| hs.iter().map(|h| (h.score, join_path(&h.dir_path, &h.name))).collect::<Vec<_>>();
            assert_eq!(sig(&deep_hits), sig(&hits), "deep_list != top_k for {raw}");
        }

        // Specifically verify moved folder child is found and false-prefix `F:\Pro\ject\fake.go` is NOT found.
        let q = parse_query(r"F:\Project\Golang\SnipGlyph");
        let mut hits = Vec::new();
        search_volume(&view, &ov, &q, SortField::Relevance, false, 100, &cancel, &mut hits);
        sort_hits(&mut hits, SortField::Relevance, false);
        assert_eq!(join_path(&hits[0].dir_path, &hits[0].name), r"F:\Project\Golang\SnipGlyph");
        assert!(hits.iter().any(|h| h.name == "moved_child.go"));
        assert!(hits.iter().any(|h| h.name == "live.go"));
        assert!(!hits.iter().any(|h| h.name == "fake.go"));

        drop(view);
        let _ = std::fs::remove_dir_all(&dir);
    }
}
