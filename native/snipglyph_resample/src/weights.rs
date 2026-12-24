use crate::Filter;
use std::f64::consts::PI;
use std::ops::Range;

/// Bits a sum may use: 32 less the 8 of a channel and 2 for weights that overshoot.
const MAX_SHIFT: u32 = 22;

impl Filter {
    /// Distance in source pixels at which the weight becomes zero.
    fn radius(self) -> f64 {
        match self {
            Filter::Nearest | Filter::Box => 0.5,
            Filter::Bilinear => 1.0,
            Filter::CatmullRom => 2.0,
            Filter::Lanczos3 => 3.0,
        }
    }

    fn weight(self, x: f64) -> f64 {
        let sinc = |x: f64| if x == 0.0 { 1.0 } else { (x * PI).sin() / (x * PI) };
        let d = x.abs();
        match self {
            Filter::Nearest | Filter::Box => (x > -0.5 && x <= 0.5) as u8 as f64,
            Filter::Bilinear => (1.0 - d).max(0.0),
            Filter::CatmullRom if d < 1.0 => (1.5 * d - 2.5) * d * d + 1.0,
            Filter::CatmullRom if d < 2.0 => (((d - 5.0) * d + 8.0) * d - 4.0) * -0.5,
            Filter::Lanczos3 if (-3.0..3.0).contains(&x) => sinc(x) * sinc(x / 3.0),
            _ => 0.0,
        }
    }
}

/// For each output row or column, the source ones it sums and their fixed-point weights.
pub struct Weights {
    /// Fraction bits of a weight.
    pub shift: u32,
    pub window: usize,
    starts: Vec<usize>,
    values: Vec<i16>,
    span: Range<usize>,
}

impl Weights {
    /// Maps `out` positions onto `from..from + size` of a source `len` long, with windows padded to a multiple of `step`.
    pub fn new(len: usize, from: f64, size: f64, out: usize, filter: Filter, step: usize) -> Self {
        let scale = size / out as f64;
        let stretch = scale.max(1.0);
        let radius = filter.radius() * stretch;
        let mut exact = Vec::new();
        let mut windows = Vec::with_capacity(out);
        for i in 0..out {
            let center = from + (i as f64 + 0.5) * scale;
            let first = (center - radius).floor().max(0.0) as usize;
            let last = ((center + radius).ceil() as usize).min(len);
            let at = exact.len();
            let weight = |x: usize| filter.weight((x as f64 - (center - 0.5)) * (1.0 / stretch));
            exact.extend((first..last).map(weight).skip_while(|w| *w == 0.0));
            let start = last - (exact.len() - at);
            while exact.len() > at && exact.last() == Some(&0.0) {
                exact.pop();
            }
            let sum: f64 = exact[at..].iter().sum();
            exact[at..].iter_mut().for_each(|w| *w /= sum);
            windows.push((start, at..exact.len()));
        }

        let largest = exact.iter().copied().fold(0.0, f64::max);
        let overflows = |shift: &u32| (largest * (2u32 << shift) as f64).round() >= 32768.0;
        let shift = (0..MAX_SHIFT).find(overflows).unwrap_or(MAX_SHIFT - 1);
        let window = windows.iter().map(|(_, w)| w.len()).max().unwrap_or(0).max(1).next_multiple_of(step);
        let mut values = vec![0i16; window * out];
        for (fixed, (_, w)) in values.chunks_exact_mut(window).zip(&windows) {
            for (fixed, w) in fixed.iter_mut().zip(&exact[w.clone()]) {
                *fixed = (w * (1u32 << shift) as f64).round() as i16;
            }
        }
        let span = windows.iter().map(|(start, _)| *start).min().unwrap_or(0)
            ..windows.iter().map(|(start, w)| start + w.len()).max().unwrap_or(0);
        Self { shift, window, starts: windows.into_iter().map(|(start, _)| start).collect(), values, span }
    }

    /// The source positions that have a weight.
    pub fn span(&self) -> Range<usize> {
        self.span.clone()
    }

    pub fn at(&self, i: usize) -> (usize, &[i16]) {
        (self.starts[i], &self.values[i * self.window..][..self.window])
    }

    pub fn iter(&self) -> impl ExactSizeIterator<Item = (usize, &[i16])> {
        self.starts.iter().copied().zip(self.values.chunks_exact(self.window))
    }
}
