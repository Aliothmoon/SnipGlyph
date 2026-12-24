//! A backtracking matcher with the fancy-regex API, covering the syntax `ratex-parser` uses:
//! literals, classes, groups, greedy repeats, anchors and lookahead. Any other syntax is an
//! [`Error`] at construction.

mod parse;

use parse::{Node, Set};

const STEP_LIMIT: usize = 1_000_000;

#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Error {
    Syntax(String),
    StepLimit,
}

impl std::fmt::Display for Error {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            Self::Syntax(what) => write!(f, "unsupported pattern: {what}"),
            Self::StepLimit => f.write_str("step limit for backtracking exceeded"),
        }
    }
}

impl std::error::Error for Error {}

pub type Result<T> = std::result::Result<T, Error>;

#[derive(Clone, Debug)]
enum Inst {
    Char(char),
    Set(Set),
    Start,
    End,
    Save(usize),
    Jump(usize),
    /// Tries the first target, then the second.
    Split(usize, usize),
    /// Runs the body that follows, up to its `Accept`, then continues at `next`.
    Look { negate: bool, next: usize },
    Accept,
}

#[derive(Clone)]
pub struct Regex {
    pattern: String,
    program: Vec<Inst>,
    groups: usize,
}

impl std::fmt::Debug for Regex {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str(&self.pattern)
    }
}

enum Undo {
    Resume { pc: usize, pos: usize },
    Slot { index: usize, value: Option<usize> },
}

impl Regex {
    pub fn new(pattern: &str) -> Result<Self> {
        let (tree, groups) = parse::parse(pattern)?;
        let mut program = Vec::new();
        emit(&tree, &mut program)?;
        program.push(Inst::Accept);
        Ok(Self { pattern: pattern.to_owned(), program, groups })
    }

    pub fn is_match(&self, text: &str) -> Result<bool> {
        Ok(self.captures(text)?.is_some())
    }

    pub fn find<'t>(&self, text: &'t str) -> Result<Option<Match<'t>>> {
        Ok(self.captures(text)?.and_then(|captures| captures.get(0)))
    }

    pub fn captures<'t>(&self, text: &'t str) -> Result<Option<Captures<'t>>> {
        let anchored = matches!(self.program[0], Inst::Start);
        let last_start = if anchored { 0 } else { text.len() };
        let mut steps = 0;
        for start in (0..=last_start).filter(|&at| text.is_char_boundary(at)) {
            let mut slots = vec![None; self.groups * 2];
            if let Some(end) = self.run(text, 0, start, &mut slots, &mut steps)? {
                slots[0] = Some(start);
                slots[1] = Some(end);
                return Ok(Some(Captures { text, slots }));
            }
        }
        Ok(None)
    }

    fn run(
        &self,
        text: &str,
        mut pc: usize,
        mut pos: usize,
        slots: &mut [Option<usize>],
        steps: &mut usize,
    ) -> Result<Option<usize>> {
        let mut undo = Vec::new();
        loop {
            *steps += 1;
            if *steps > STEP_LIMIT {
                return Err(Error::StepLimit);
            }
            let next_char = || text[pos..].chars().next();
            let advanced = match &self.program[pc] {
                Inst::Char(want) => next_char().filter(|c| c == want).map(|c| (pc + 1, pos + c.len_utf8())),
                Inst::Set(set) => next_char().filter(|&c| set.contains(c)).map(|c| (pc + 1, pos + c.len_utf8())),
                Inst::Start => (pos == 0).then_some((pc + 1, pos)),
                Inst::End => (pos == text.len()).then_some((pc + 1, pos)),
                Inst::Save(index) => {
                    undo.push(Undo::Slot { index: *index, value: slots[*index] });
                    slots[*index] = Some(pos);
                    Some((pc + 1, pos))
                }
                Inst::Jump(target) => Some((*target, pos)),
                Inst::Split(first, second) => {
                    undo.push(Undo::Resume { pc: *second, pos });
                    Some((*first, pos))
                }
                Inst::Look { negate, next } => {
                    let found = self.run(text, pc + 1, pos, slots, steps)?.is_some();
                    (found != *negate).then_some((*next, pos))
                }
                Inst::Accept => return Ok(Some(pos)),
            };
            (pc, pos) = match advanced {
                Some(state) => state,
                None => loop {
                    match undo.pop() {
                        Some(Undo::Resume { pc, pos }) => break (pc, pos),
                        Some(Undo::Slot { index, value }) => slots[index] = value,
                        None => return Ok(None),
                    }
                },
            };
        }
    }
}

fn emit(node: &Node, program: &mut Vec<Inst>) -> Result<()> {
    match node {
        Node::Char(c) => program.push(Inst::Char(*c)),
        Node::Set(set) => program.push(Inst::Set(set.clone())),
        Node::Start => program.push(Inst::Start),
        Node::End => program.push(Inst::End),
        Node::Capture(index, body) => {
            program.push(Inst::Save(index * 2));
            emit(body, program)?;
            program.push(Inst::Save(index * 2 + 1));
        }
        Node::Concat(parts) => {
            for part in parts {
                emit(part, program)?;
            }
        }
        Node::Alternate(branches) => {
            let mut exits = Vec::new();
            for branch in &branches[..branches.len() - 1] {
                let split = program.len();
                program.push(Inst::Accept);
                emit(branch, program)?;
                exits.push(program.len());
                program.push(Inst::Accept);
                program[split] = Inst::Split(split + 1, program.len());
            }
            emit(&branches[branches.len() - 1], program)?;
            let end = program.len();
            for exit in exits {
                program[exit] = Inst::Jump(end);
            }
        }
        Node::Repeat { body, min, max } => {
            for _ in 0..*min {
                emit(body, program)?;
            }
            let Some(max) = max else {
                if body.can_be_empty() {
                    return Err(Error::Syntax("unbounded repeat of an empty match".into()));
                }
                let split = program.len();
                program.push(Inst::Accept);
                emit(body, program)?;
                program.push(Inst::Jump(split));
                program[split] = Inst::Split(split + 1, program.len());
                return Ok(());
            };
            let mut splits = Vec::new();
            for _ in *min..*max {
                splits.push(program.len());
                program.push(Inst::Accept);
                emit(body, program)?;
            }
            let end = program.len();
            for split in splits {
                program[split] = Inst::Split(split + 1, end);
            }
        }
        Node::Look { negate, body } => {
            let look = program.len();
            program.push(Inst::Accept);
            emit(body, program)?;
            program.push(Inst::Accept);
            program[look] = Inst::Look { negate: *negate, next: program.len() };
        }
    }
    Ok(())
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Match<'t> {
    text: &'t str,
    start: usize,
    end: usize,
}

impl<'t> Match<'t> {
    pub fn start(&self) -> usize {
        self.start
    }

    pub fn end(&self) -> usize {
        self.end
    }

    pub fn as_str(&self) -> &'t str {
        &self.text[self.start..self.end]
    }
}

#[derive(Debug)]
pub struct Captures<'t> {
    text: &'t str,
    slots: Vec<Option<usize>>,
}

impl<'t> Captures<'t> {
    pub fn get(&self, group: usize) -> Option<Match<'t>> {
        let start = (*self.slots.get(group * 2)?)?;
        let end = self.slots[group * 2 + 1]?;
        Some(Match { text: self.text, start, end })
    }

    #[allow(clippy::len_without_is_empty)]
    pub fn len(&self) -> usize {
        self.slots.len() / 2
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn groups(pattern: &str, text: &str) -> Option<Vec<Option<String>>> {
        let captures = Regex::new(pattern).unwrap().captures(text).unwrap()?;
        Some((0..captures.len()).map(|i| captures.get(i).map(|m| m.as_str().to_owned())).collect())
    }

    fn whole(pattern: &str, text: &str) -> Option<String> {
        groups(pattern, text)?.swap_remove(0)
    }

    #[test]
    fn alternation_prefers_the_first_branch_and_backtracks() {
        assert_eq!(whole("^(?:a|ab)", "abc").as_deref(), Some("a"));
        assert_eq!(whole("^(?:a|ab)c", "abc").as_deref(), Some("abc"));
        assert_eq!(whole("^[a-z]{1,3}c", "abcc").as_deref(), Some("abcc"));
        assert_eq!(whole("^[a-z]{2}$", "abc"), None);
    }

    #[test]
    fn a_failed_branch_leaves_no_capture_behind() {
        assert_eq!(groups("^(?:(a)b|a(c))", "ac"), Some(vec![Some("ac".into()), None, Some("c".into())]));
    }

    #[test]
    fn lookahead_consumes_nothing() {
        assert_eq!(whole(r"^-(?=[0-9])", "-9").as_deref(), Some("-"));
        assert_eq!(whole(r"^-(?=[0-9])", "-a"), None);
        assert_eq!(whole(r"^\\ca(?:\s+|(?![a-zA-Z]))", r"\ca  x").as_deref(), Some(r"\ca  "));
        assert_eq!(whole(r"^\\ca(?:\s+|(?![a-zA-Z]))", r"\cat"), None);
    }

    #[test]
    fn classes_ranges_and_escapes() {
        assert_eq!(whole(r"^[^\\_]", "\n").as_deref(), Some("\n"));
        assert_eq!(whole("^.", "\n"), None);
        assert_eq!(whole(r"^[\u03B1-\u03C9]\s", "α\u{2003}").as_deref(), Some("α\u{2003}"));
        assert_eq!(whole(r"\u{00D7}[+-]", "2×-").as_deref(), Some("×-"));
    }

    #[test]
    fn unsupported_syntax_is_an_error() {
        for pattern in ["a+?", "(?<!a)b", r"\bword", "(a", "a)", "[a", "*", "(?:a*)*", "[[a]]", "a{2"] {
            assert!(Regex::new(pattern).is_err(), "{pattern}");
        }
    }

    #[test]
    fn runaway_backtracking_stops() {
        let text = "a".repeat(64);
        assert_eq!(Regex::new("^(?:a|aa)+$b").unwrap().find(&text), Err(Error::StepLimit));
    }
}
