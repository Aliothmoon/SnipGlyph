//! Embeds the PP-OCRv6 models. build.py downloads them (see models.json)
//! into SNIPGLYPH_OCR_MODELS, default <crate>/models, as det/ and rec/; this
//! script fails with a pointer to build.py when they are missing. The
//! recogniser's character dictionary is lifted out of its inference.yml.

use std::env;
use std::fmt::Write as _;
use std::fs;
use std::path::PathBuf;

fn main() {
    println!("cargo:rerun-if-env-changed=SNIPGLYPH_OCR_MODELS");
    println!("cargo:rerun-if-changed=models.json");
    let root = env::var_os("SNIPGLYPH_OCR_MODELS")
        .map(PathBuf::from)
        .unwrap_or_else(|| PathBuf::from(env::var("CARGO_MANIFEST_DIR").unwrap()).join("models"));
    let det = root.join("det").join("inference.onnx");
    let rec = root.join("rec").join("inference.onnx");
    let rec_yml = root.join("rec").join("inference.yml");
    for p in [&det, &rec, &rec_yml] {
        println!("cargo:rerun-if-changed={}", p.display());
        if !p.is_file() {
            panic!(
                "OCR model {} is missing: run `python build.py --native-only` to download the models listed in models.json, \
                 or point SNIPGLYPH_OCR_MODELS at a folder holding det/ and rec/",
                p.display()
            );
        }
    }

    let yml = fs::read_to_string(&rec_yml).expect("read rec inference.yml");
    let docs = yaml_rust2::YamlLoader::load_from_str(&yml).expect("parse rec inference.yml");
    let chars = docs[0]["PostProcess"]["character_dict"]
        .as_vec()
        .expect("PostProcess.character_dict in rec inference.yml");
    let mut dict = String::new();
    for c in chars {
        let s = match c {
            yaml_rust2::Yaml::String(s) => s.clone(),
            yaml_rust2::Yaml::Integer(i) => i.to_string(),
            yaml_rust2::Yaml::Real(r) => r.clone(),
            yaml_rust2::Yaml::Boolean(b) => b.to_string(),
            other => panic!("unexpected dictionary entry {other:?}"),
        };
        assert!(
            !s.contains('\n') && !s.is_empty(),
            "dictionary entry {s:?} cannot be stored one per line"
        );
        dict.push_str(&s);
        dict.push('\n');
    }

    let out = PathBuf::from(env::var("OUT_DIR").unwrap());
    fs::write(out.join("dict.txt"), &dict).unwrap();
    let mut rs = String::new();
    let lit = |p: &PathBuf| format!("{:?}", p.canonicalize().unwrap().display().to_string());
    writeln!(
        rs,
        "pub static DET_ONNX: &[u8] = include_bytes!({});",
        lit(&det)
    )
    .unwrap();
    writeln!(
        rs,
        "pub static REC_ONNX: &[u8] = include_bytes!({});",
        lit(&rec)
    )
    .unwrap();
    writeln!(
        rs,
        "pub static DICT: &str = include_str!(concat!(env!(\"OUT_DIR\"), \"/dict.txt\"));"
    )
    .unwrap();
    fs::write(out.join("models.rs"), rs).unwrap();
}
