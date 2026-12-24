use crate::{Error, Result};

const WHITE_SPACE: [(char, char); 10] = [
    ('\t', '\r'),
    (' ', ' '),
    ('\u{85}', '\u{85}'),
    ('\u{a0}', '\u{a0}'),
    ('\u{1680}', '\u{1680}'),
    ('\u{2000}', '\u{200a}'),
    ('\u{2028}', '\u{2029}'),
    ('\u{202f}', '\u{202f}'),
    ('\u{205f}', '\u{205f}'),
    ('\u{3000}', '\u{3000}'),
];

#[derive(Clone, Debug, Default)]
pub(crate) struct Set {
    negate: bool,
    ranges: Vec<(char, char)>,
}

impl Set {
    pub(crate) fn contains(&self, c: char) -> bool {
        self.ranges.iter().any(|&(low, high)| (low..=high).contains(&c)) != self.negate
    }
}

pub(crate) enum Node {
    Char(char),
    Set(Set),
    Start,
    End,
    Capture(usize, Box<Node>),
    Concat(Vec<Node>),
    Alternate(Vec<Node>),
    Repeat { body: Box<Node>, min: usize, max: Option<usize> },
    Look { negate: bool, body: Box<Node> },
}

impl Node {
    pub(crate) fn can_be_empty(&self) -> bool {
        match self {
            Self::Char(_) | Self::Set(_) => false,
            Self::Start | Self::End | Self::Look { .. } => true,
            Self::Capture(_, body) => body.can_be_empty(),
            Self::Concat(parts) => parts.iter().all(Self::can_be_empty),
            Self::Alternate(branches) => branches.iter().any(Self::can_be_empty),
            Self::Repeat { body, min, .. } => *min == 0 || body.can_be_empty(),
        }
    }
}

enum Escape {
    Char(char),
    Class(&'static [(char, char)]),
}

struct Parser<'p> {
    rest: std::iter::Peekable<std::str::Chars<'p>>,
    groups: usize,
}

/// Returns the syntax tree and the number of groups, the whole match included.
pub(crate) fn parse(pattern: &str) -> Result<(Node, usize)> {
    let mut parser = Parser { rest: pattern.chars().peekable(), groups: 1 };
    let tree = parser.alternation()?;
    match parser.rest.next() {
        None => Ok((tree, parser.groups)),
        Some(c) => Err(unexpected(c)),
    }
}

fn unexpected(c: char) -> Error {
    Error::Syntax(format!("unexpected {c:?}"))
}

impl Parser<'_> {
    fn take(&mut self) -> Result<char> {
        self.rest.next().ok_or_else(|| Error::Syntax("ends too early".into()))
    }

    fn expect(&mut self, want: char) -> Result<()> {
        match self.take()? {
            c if c == want => Ok(()),
            c => Err(unexpected(c)),
        }
    }

    fn alternation(&mut self) -> Result<Node> {
        let mut branches = vec![self.concat()?];
        while self.rest.next_if_eq(&'|').is_some() {
            branches.push(self.concat()?);
        }
        Ok(if branches.len() == 1 { branches.remove(0) } else { Node::Alternate(branches) })
    }

    fn concat(&mut self) -> Result<Node> {
        let mut parts = Vec::new();
        while let Some(c) = self.rest.next_if(|c| !matches!(c, '|' | ')')) {
            let atom = self.atom(c)?;
            parts.push(self.quantified(atom)?);
        }
        Ok(Node::Concat(parts))
    }

    fn atom(&mut self, c: char) -> Result<Node> {
        Ok(match c {
            '^' => Node::Start,
            '$' => Node::End,
            '.' => Node::Set(Set { negate: true, ranges: vec![('\n', '\n')] }),
            '(' => self.group()?,
            '[' => self.class()?,
            '\\' => match self.escape()? {
                Escape::Char(c) => Node::Char(c),
                Escape::Class(ranges) => Node::Set(Set { negate: false, ranges: ranges.to_vec() }),
            },
            '*' | '+' | '?' | '{' | '}' | ']' => return Err(unexpected(c)),
            c => Node::Char(c),
        })
    }

    fn quantified(&mut self, body: Node) -> Result<Node> {
        let Some(c) = self.rest.next_if(|c| matches!(c, '*' | '+' | '?' | '{')) else {
            return Ok(body);
        };
        let (min, max) = match c {
            '*' => (0, None),
            '+' => (1, None),
            '?' => (0, Some(1)),
            _ => self.counts()?,
        };
        match self.rest.peek() {
            Some(&c @ ('*' | '+' | '?' | '{')) => Err(unexpected(c)),
            _ => Ok(Node::Repeat { body: Box::new(body), min, max }),
        }
    }

    fn counts(&mut self) -> Result<(usize, Option<usize>)> {
        let min = self.number()?;
        match self.take()? {
            '}' => Ok((min, Some(min))),
            ',' => {
                let max = self.number()?;
                self.expect('}')?;
                Ok((min, Some(max)))
            }
            c => Err(unexpected(c)),
        }
    }

    fn number(&mut self) -> Result<usize> {
        let digits: String = std::iter::from_fn(|| self.rest.next_if(char::is_ascii_digit)).collect();
        digits.parse().map_err(|_| Error::Syntax(format!("repeat count {digits:?}")))
    }

    fn group(&mut self) -> Result<Node> {
        let mut wrap: Box<dyn FnOnce(Box<Node>) -> Node> = Box::new(|body| *body);
        if self.rest.next_if_eq(&'?').is_none() {
            let index = self.groups;
            self.groups += 1;
            wrap = Box::new(move |body| Node::Capture(index, body));
        } else {
            match self.take()? {
                ':' => {}
                c @ ('=' | '!') => wrap = Box::new(move |body| Node::Look { negate: c == '!', body }),
                c => return Err(unexpected(c)),
            }
        }
        let body = self.alternation()?;
        self.expect(')')?;
        Ok(wrap(Box::new(body)))
    }

    fn class(&mut self) -> Result<Node> {
        let mut set = Set { negate: self.rest.next_if_eq(&'^').is_some(), ranges: Vec::new() };
        loop {
            let low = match self.take()? {
                ']' if !set.ranges.is_empty() => return Ok(Node::Set(set)),
                c @ ('[' | ']') => return Err(unexpected(c)),
                '\\' => match self.escape()? {
                    Escape::Char(c) => c,
                    Escape::Class(ranges) => {
                        set.ranges.extend_from_slice(ranges);
                        continue;
                    }
                },
                c => c,
            };
            if self.rest.next_if_eq(&'-').is_none() {
                set.ranges.push((low, low));
                continue;
            }
            if self.rest.peek() == Some(&']') {
                set.ranges.extend([(low, low), ('-', '-')]);
                continue;
            }
            let high = match self.take()? {
                '\\' => match self.escape()? {
                    Escape::Char(c) => c,
                    Escape::Class(_) => return Err(Error::Syntax("class as a range end".into())),
                },
                c => c,
            };
            if high < low {
                return Err(Error::Syntax(format!("range {low:?}-{high:?}")));
            }
            set.ranges.push((low, high));
        }
    }

    fn escape(&mut self) -> Result<Escape> {
        Ok(match self.take()? {
            's' => Escape::Class(&WHITE_SPACE),
            'd' => Escape::Class(&[('0', '9')]),
            'u' => {
                let braced = self.rest.next_if_eq(&'{').is_some();
                let hex: String = if braced {
                    std::iter::from_fn(|| self.rest.next_if(char::is_ascii_hexdigit)).collect()
                } else {
                    self.rest.by_ref().take(4).collect()
                };
                if braced {
                    self.expect('}')?;
                }
                let c = u32::from_str_radix(&hex, 16).ok().and_then(char::from_u32);
                Escape::Char(c.ok_or_else(|| Error::Syntax(format!("code point {hex:?}")))?)
            }
            c if !c.is_alphanumeric() => Escape::Char(c),
            c => return Err(Error::Syntax(format!("escape \\{c}"))),
        })
    }
}
