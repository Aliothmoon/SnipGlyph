use math_core::{LatexToMathML, MathCoreConfig, MathDisplay};
use ratex_layout::{LayoutOptions, layout, to_display_list};
use ratex_parser::parse;
use ratex_svg::{SvgColorSyntax, SvgOptions, render_to_svg_with_color_syntax};
use ratex_types::{color::Color, math_style::MathStyle};

pub const FMT_MATHML: u32 = 1;
pub const FMT_OMML: u32 = 2;
pub const FMT_TYPST: u32 = 3;
pub const FMT_ASCIIMATH: u32 = 4;

/// Strips outer math delimiters (`$$...$$`, `$...$`, `\[...\]`, `\(...\)`) if present.
pub fn strip_delimiters(raw: &str) -> (&str, bool) {
    let s = raw.trim();
    if s.len() >= 4 && s.starts_with("$$") && s.ends_with("$$") {
        return (s[2..s.len() - 2].trim(), true);
    }
    if s.len() >= 4 && s.starts_with(r"\[") && s.ends_with(r"\]") {
        return (s[2..s.len() - 2].trim(), true);
    }
    if s.len() >= 4 && s.starts_with(r"\(") && s.ends_with(r"\)") {
        return (s[2..s.len() - 2].trim(), false);
    }
    if s.len() >= 2 && s.starts_with('$') && s.ends_with('$') && !s[1..s.len() - 1].contains('$') {
        return (s[1..s.len() - 1].trim(), false);
    }
    (s, true)
}

/// LaTeX formula auto-detection:
/// - <= 2000 chars
/// - rejects Windows paths (`C:\...`, `\\server\...`)
/// - requires delimiters OR known LaTeX math commands, AND must parse cleanly with RaTeX.
pub fn is_latex_formula(raw: &str) -> bool {
    let s = raw.trim();
    if s.is_empty() || s.chars().count() > 2000 {
        return false;
    }
    // Reject Windows drive / UNC paths.
    let bytes = s.as_bytes();
    if bytes.len() >= 3 && bytes[0].is_ascii_alphabetic() && bytes[1] == b':' && bytes[2] == b'\\' {
        return false;
    }
    if s.starts_with(r"\\") {
        return false;
    }

    let has_delims = (s.starts_with("$$") && s.ends_with("$$") && s.len() > 4)
        || (s.starts_with('$') && s.ends_with('$') && s.len() > 2)
        || (s.starts_with(r"\[") && s.ends_with(r"\]") && s.len() > 4)
        || (s.starts_with(r"\(") && s.ends_with(r"\)") && s.len() > 4)
        || (s.starts_with(r"\begin{") && s.contains(r"\end{"));

    let known_cmds = [
        r"\frac", r"\dfrac", r"\tfrac", r"\sqrt", r"\sum", r"\prod", r"\int", r"\iint",
        r"\oint", r"\lim", r"\alpha", r"\beta", r"\gamma", r"\delta", r"\theta", r"\lambda",
        r"\mu", r"\pi", r"\sigma", r"\omega", r"\infty", r"\pm", r"\times", r"\cdot",
        r"\approx", r"\neq", r"\leq", r"\geq", r"\partial", r"\nabla", r"\vec", r"\hat",
        r"\bar", r"\mathbb", r"\mathcal", r"\mathbf", r"\mathrm", r"\left", r"\right",
        r"\begin{", r"\sin", r"\cos", r"\tan", r"\log", r"\ln", r"\exp", r"\ce{",
    ];
    let has_cmd = known_cmds.iter().any(|c| s.contains(c));
    if !has_delims && !has_cmd {
        return false;
    }

    let (inner, _) = strip_delimiters(s);
    if inner.is_empty() {
        return false;
    }
    parse(inner).is_ok()
}

fn color_from_rgba_u32(rgba: u32) -> Color {
    let r = ((rgba >> 24) & 0xFF) as f32 / 255.0;
    let g = ((rgba >> 16) & 0xFF) as f32 / 255.0;
    let b = ((rgba >> 8) & 0xFF) as f32 / 255.0;
    let a = (rgba & 0xFF) as f32 / 255.0;
    Color::new(r, g, b, a)
}

fn layout_formula(latex: &str, display_mode: bool, color_rgba: u32) -> Result<ratex_types::display_item::DisplayList, String> {
    let (inner, inferred_display) = strip_delimiters(latex);
    let nodes = parse(inner).map_err(|e| format!("LaTeX parse error: {e}"))?;
    let mut opts = LayoutOptions::default();
    opts.style = if display_mode || inferred_display {
        MathStyle::Display
    } else {
        MathStyle::Text
    };
    opts.color = color_from_rgba_u32(color_rgba);
    let lbox = layout(&nodes, &opts);
    Ok(to_display_list(&lbox))
}

pub fn render_svg(
    latex: &str,
    display_mode: bool,
    font_size_px: u32,
    color_rgba: u32,
) -> Result<String, String> {
    let dl = layout_formula(latex, display_mode, color_rgba)?;
    let fs = (font_size_px.clamp(8, 256)) as f64;
    let opts = SvgOptions {
        font_size: fs,
        padding: (fs * 0.25).max(4.0),
        stroke_width: (fs * 0.04).max(1.0),
        embed_glyphs: true,
        font_dir: String::new(),
    };
    Ok(render_to_svg_with_color_syntax(&dl, &opts, SvgColorSyntax::Rgb))
}

pub fn render_bgra(
    latex: &str,
    display_mode: bool,
    font_size_px: u32,
    dpi_scale_x100: u32,
    color_rgba: u32,
) -> Result<(u32, u32, Vec<u8>), String> {
    let svg_str = render_svg(latex, display_mode, font_size_px, color_rgba)?;
    crate::svg::render_svg_bgra(svg_str.as_bytes(), 0, 0, dpi_scale_x100)
}

pub fn convert(latex: &str, target_fmt: u32, display_mode: bool) -> Result<String, String> {
    let (inner, inferred_display) = strip_delimiters(latex);
    let is_block = display_mode || inferred_display;
    match target_fmt {
        FMT_MATHML => {
            let cfg = MathCoreConfig::default();
            let conv = LatexToMathML::new(cfg, Vec::new())
.map_err(|e| format!("math-core init error: {e:?}"))?;
            let disp = if is_block {
                MathDisplay::Block
            } else {
                MathDisplay::Inline
            };
            conv.convert_with_local_state(inner, disp)
.map(|res| res.mathml)
.map_err(|e| format!("math-core error: {e}"))
        }
        FMT_OMML => {
            let omml = deckmint_math::latex_to_omml(inner)
.map_err(|e| format!("omml convert error: {e}"))?;
            Ok(omml)
        }
        FMT_TYPST => {
            mitex::convert_math(inner, None).map_err(|e| format!("mitex error: {e}"))
        }
        FMT_ASCIIMATH => Ok(latex_to_asciimath(inner)),
        _ => Err(format!("unsupported math target format: {target_fmt}")),
    }
}

/// Clean LaTeX -> AsciiMath converter covering common expressions, fractions, roots, scripts,
/// big operators, Greek letters, relations, and environments.
fn latex_to_asciimath(input: &str) -> String {
    let mut s = input.trim().to_string();

    // Normalize common environments first.
    s = s
.replace(r"\left(", "(")
.replace(r"\right)", ")")
.replace(r"\left[", "[")
.replace(r"\right]", "]")
.replace(r"\left\{", "{")
.replace(r"\right\}", "}")
.replace(r"\left|", "|")
.replace(r"\right|", "|")
.replace(r"\left.", "")
.replace(r"\right.", "")
.replace(r"\,", " ")
.replace(r"\;", " ")
.replace(r"\:", " ")
.replace(r"\!", "")
.replace(r"\quad", "  ")
.replace(r"\qquad", "   ");

    // Convert \frac{a}{b}, \dfrac{a}{b}, \tfrac{a}{b} -> (a)/(b)
    for cmd in [r"\dfrac", r"\tfrac", r"\frac"] {
        while let Some(pos) = s.find(cmd) {
            let rest = &s[pos + cmd.len()..];
            if let Some((num, after_num)) = take_braced(rest)
                && let Some((den, after_den)) = take_braced(after_num)
            {
                let num_am = latex_to_asciimath(num);
                let den_am = latex_to_asciimath(den);
                let repl = format!("({num_am})/({den_am})");
                let consumed = cmd.len() + (rest.len() - after_den.len());
                s.replace_range(pos..pos + consumed, &repl);
                continue;
            }
            break;
        }
    }

    // Convert \sqrt[n]{x} -> root(n)(x) and \sqrt{x} -> sqrt(x)
    while let Some(pos) = s.find(r"\sqrt") {
        let rest = &s[pos + 5..];
        let trimmed = rest.trim_start();
        let lead_ws = rest.len() - trimmed.len();
        if trimmed.starts_with('[')
            && let Some(close_br) = trimmed.find(']')
            && let Some((arg, after)) = take_braced(&trimmed[close_br + 1..])
        {
            let deg = latex_to_asciimath(&trimmed[1..close_br]);
            let body = latex_to_asciimath(arg);
            let repl = format!("root({deg})({body})");
            let consumed = 5 + lead_ws + (trimmed.len() - after.len());
            s.replace_range(pos..pos + consumed, &repl);
            continue;
        }
        if let Some((arg, after)) = take_braced(rest) {
            let body = latex_to_asciimath(arg);
            let repl = format!("sqrt({body})");
            let consumed = 5 + (rest.len() - after.len());
            s.replace_range(pos..pos + consumed, &repl);
            continue;
        }
        break;
    }

    // Convert \text{...} / \mathrm{...} -> "..."
    for cmd in [r"\text", r"\mathrm", r"\operatorname"] {
        while let Some(pos) = s.find(cmd) {
            let rest = &s[pos + cmd.len()..];
            if let Some((arg, after)) = take_braced(rest) {
                let repl = if cmd == r"\text" {
                    format!("\"{arg}\"")
                } else {
                    arg.to_string()
                };
                let consumed = cmd.len() + (rest.len() - after.len());
                s.replace_range(pos..pos + consumed, &repl);
                continue;
            }
            break;
        }
    }

    // Symbol replacements (longest match first).
    let symbols = [
        (r"\leftrightarrow", "hArr"),
        (r"\Leftrightarrow", "iff"),
        (r"\Rightarrow", "=>"),
        (r"\Leftarrow", "lArr"),
        (r"\rightarrow", "->"),
        (r"\leftarrow", "<-"),
        (r"\mapsto", "|->"),
        (r"\approx", "~~"),
        (r"\equiv", "-="),
        (r"\propto", "prop"),
        (r"\subset", "sub"),
        (r"\subseteq", "sube"),
        (r"\supset", "sup"),
        (r"\supseteq", "supe"),
        (r"\forall", "AA"),
        (r"\exists", "EE"),
        (r"\partial", "del"),
        (r"\nabla", "grad"),
        (r"\infty", "oo"),
        (r"\times", "xx"),
        (r"\cdot", "*"),
        (r"\div", "-:"),
        (r"\pm", "+-"),
        (r"\mp", "-+"),
        (r"\neq", "!="),
        (r"\ne", "!="),
        (r"\leq", "<="),
        (r"\le", "<="),
        (r"\geq", ">="),
        (r"\ge", ">="),
        (r"\ll", "<<" ),
        (r"\gg", ">>"),
        (r"\in", "in"),
        (r"\notin", "!in"),
        (r"\cup", "uu"),
        (r"\cap", "nn"),
        (r"\emptyset", "O/"),
        (r"\sum", "sum"),
        (r"\prod", "prod"),
        (r"\oint", "oint"),
        (r"\int", "int"),
        (r"\lim", "lim"),
        (r"\sin", "sin"),
        (r"\cos", "cos"),
        (r"\tan", "tan"),
        (r"\log", "log"),
        (r"\ln", "ln"),
        (r"\exp", "exp"),
        (r"\to", "->"),
        (r"\alpha", "alpha"),
        (r"\beta", "beta"),
        (r"\gamma", "gamma"),
        (r"\delta", "delta"),
        (r"\epsilon", "epsilon"),
        (r"\varepsilon", "varepsilon"),
        (r"\zeta", "zeta"),
        (r"\eta", "eta"),
        (r"\theta", "theta"),
        (r"\iota", "iota"),
        (r"\kappa", "kappa"),
        (r"\lambda", "lambda"),
        (r"\mu", "mu"),
        (r"\nu", "nu"),
        (r"\xi", "xi"),
        (r"\pi", "pi"),
        (r"\rho", "rho"),
        (r"\sigma", "sigma"),
        (r"\tau", "tau"),
        (r"\phi", "phi"),
        (r"\varphi", "varphi"),
        (r"\chi", "chi"),
        (r"\psi", "psi"),
        (r"\omega", "omega"),
        (r"\Gamma", "Gamma"),
        (r"\Delta", "Delta"),
        (r"\Theta", "Theta"),
        (r"\Lambda", "Lambda"),
        (r"\Xi", "Xi"),
        (r"\Pi", "Pi"),
        (r"\Sigma", "Sigma"),
        (r"\Phi", "Phi"),
        (r"\Psi", "Psi"),
        (r"\Omega", "Omega"),
    ];
    for (from, to) in symbols {
        s = s.replace(from, to);
    }

    // Replace grouped braces ^{...} / _{...} -> ^(...) / _(...)
    s = replace_script_braces(&s);
    s.split_whitespace().collect::<Vec<_>>().join(" ")
}

fn take_braced(s: &str) -> Option<(&str, &str)> {
    let trimmed = s.trim_start();
    if !trimmed.starts_with('{') {
        return None;
    }
    let mut depth = 0usize;
    for (idx, ch) in trimmed.char_indices() {
        match ch {
            '{' => depth += 1,
            '}' => {
                depth -= 1;
                if depth == 0 {
                    return Some((&trimmed[1..idx], &trimmed[idx + 1..]));
                }
            }
            _ => {}
        }
    }
    None
}

fn replace_script_braces(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    let mut i = 0usize;
    let bytes = s.as_bytes();
    while i < bytes.len() {
        if (bytes[i] == b'^' || bytes[i] == b'_') && i + 1 < bytes.len() {
            let op = bytes[i] as char;
            if let Some((inner, after)) = take_braced(&s[i + 1..]) {
                out.push(op);
                out.push('(');
                out.push_str(&replace_script_braces(inner));
                out.push(')');
                i = s.len() - after.len();
                continue;
            }
        }
        let ch = s[i..].chars().next().unwrap();
        out.push(ch);
        i += ch.len_utf8();
    }
    out
}
