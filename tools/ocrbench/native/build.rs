// Links the ncnn static library built by scripts/build_ncnn.sh when the
// `ncnn` feature is on. Rust bundles it into libocrbench_native.a; the final
// link also needs zig's libc++ (-lc++), which main.go passes.
fn main() {
    println!("cargo:rerun-if-env-changed=NCNN_LIB_DIR");
    if std::env::var_os("CARGO_FEATURE_NCNN").is_some() {
        let dir = std::env::var("NCNN_LIB_DIR").expect("set NCNN_LIB_DIR to the folder holding libncnn.a");
        println!("cargo:rustc-link-search=native={dir}");
        println!("cargo:rustc-link-lib=static=ncnn");
    }
}
