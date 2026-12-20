//! ncnn backend over ncnn's C API, on models converted with pnnx
//! (<name>.ncnn.param / <name>.ncnn.bin, blobs in0 / out0). ncnn takes any
//! input size without rebuilding anything, but runs one image at a time.

use std::ffi::{CString, c_char, c_int, c_void};

use crate::backends::Backend;

#[allow(non_camel_case_types)]
type ptr = *mut c_void;

unsafe extern "C" {
    fn ncnn_option_create() -> ptr;
    fn ncnn_option_destroy(opt: ptr);
    fn ncnn_option_set_num_threads(opt: ptr, n: c_int);
    fn ncnn_option_set_use_fp16_packed(opt: ptr, enable: c_int);
    fn ncnn_option_set_use_fp16_storage(opt: ptr, enable: c_int);
    fn ncnn_option_set_use_fp16_arithmetic(opt: ptr, enable: c_int);
    fn ncnn_net_create() -> ptr;
    fn ncnn_net_destroy(net: ptr);
    fn ncnn_net_set_option(net: ptr, opt: ptr);
    fn ncnn_net_load_param(net: ptr, path: *const c_char) -> c_int;
    fn ncnn_net_load_model(net: ptr, path: *const c_char) -> c_int;
    fn ncnn_extractor_create(net: ptr) -> ptr;
    fn ncnn_extractor_destroy(ex: ptr);
    fn ncnn_extractor_set_option(ex: ptr, opt: ptr);
    fn ncnn_extractor_input(ex: ptr, name: *const c_char, mat: ptr) -> c_int;
    fn ncnn_extractor_extract(ex: ptr, name: *const c_char, mat: *mut ptr) -> c_int;
    fn ncnn_mat_create_3d(w: c_int, h: c_int, c: c_int, alloc: ptr) -> ptr;
    fn ncnn_mat_destroy(mat: ptr);
    fn ncnn_mat_get_dims(mat: ptr) -> c_int;
    fn ncnn_mat_get_w(mat: ptr) -> c_int;
    fn ncnn_mat_get_h(mat: ptr) -> c_int;
    fn ncnn_mat_get_c(mat: ptr) -> c_int;
    fn ncnn_mat_get_channel_data(mat: ptr, c: c_int) -> *mut c_void;
}

struct Net(ptr);

impl Drop for Net {
    fn drop(&mut self) {
        unsafe { ncnn_net_destroy(self.0) }
    }
}

pub struct NcnnBackend {
    det: Net,
    rec: Net,
    opt: ptr,
    /// Single-threaded options for lines run concurrently.
    opt1: ptr,
    pool: rayon::ThreadPool,
}

// ncnn allows concurrent extractors on one net.
unsafe impl Sync for Net {}
unsafe impl Send for Net {}

#[derive(Clone, Copy)]
struct Opt(ptr);
unsafe impl Sync for Opt {}
unsafe impl Send for Opt {}

impl Drop for NcnnBackend {
    fn drop(&mut self) {
        unsafe {
            ncnn_option_destroy(self.opt);
            ncnn_option_destroy(self.opt1);
        }
    }
}

fn load(opt: ptr, base: &str) -> Result<Net, String> {
    let net = Net(unsafe { ncnn_net_create() });
    unsafe { ncnn_net_set_option(net.0, opt) };
    let param = CString::new(format!("{base}.param")).unwrap();
    let bin = CString::new(format!("{base}.bin")).unwrap();
    if unsafe { ncnn_net_load_param(net.0, param.as_ptr()) } != 0 {
        return Err(format!("ncnn load {base}.param"));
    }
    if unsafe { ncnn_net_load_model(net.0, bin.as_ptr()) } != 0 {
        return Err(format!("ncnn load {base}.bin"));
    }
    Ok(net)
}

impl NcnnBackend {
    pub fn open(det: &str, rec: &str, threads: usize) -> Result<Self, String> {
        let mk = |n: usize| unsafe {
            let opt = ncnn_option_create();
            if n > 0 {
                ncnn_option_set_num_threads(opt, n as c_int);
            }
            // fp32 throughout, like the other backends (fp16 can also yield NaN on some CPUs).
            ncnn_option_set_use_fp16_packed(opt, 0);
            ncnn_option_set_use_fp16_storage(opt, 0);
            ncnn_option_set_use_fp16_arithmetic(opt, 0);
            opt
        };
        let (opt, opt1) = (mk(threads), mk(1));
        Ok(Self { det: load(opt, det)?, rec: load(opt, rec)?, opt, opt1, pool: crate::backends::line_pool(threads) })
    }

    /// Runs net on one CHW image and returns the output's channels concatenated
    /// with (dims, w, h, c).
    fn run(net: &Net, opt: Option<Opt>, chw: &[f32], c: usize, h: usize, w: usize) -> Result<(Vec<f32>, [usize; 4]), String> {
        unsafe {
            let input = ncnn_mat_create_3d(w as c_int, h as c_int, c as c_int, std::ptr::null_mut());
            for ch in 0..c {
                let dst = ncnn_mat_get_channel_data(input, ch as c_int) as *mut f32;
                std::ptr::copy_nonoverlapping(chw[ch * h * w..].as_ptr(), dst, h * w);
            }
            let ex = ncnn_extractor_create(net.0);
            if let Some(o) = opt {
                ncnn_extractor_set_option(ex, o.0);
            }
            let in0 = c"in0";
            let out0 = c"out0";
            let mut out: ptr = std::ptr::null_mut();
            let rc_in = ncnn_extractor_input(ex, in0.as_ptr(), input);
            let rc = if rc_in == 0 { ncnn_extractor_extract(ex, out0.as_ptr(), &mut out) } else { rc_in };
            ncnn_extractor_destroy(ex);
            ncnn_mat_destroy(input);
            if rc != 0 || out.is_null() {
                return Err(format!("ncnn extract failed ({rc})"));
            }
            let dims = ncnn_mat_get_dims(out) as usize;
            let (ow, oh, oc) = (ncnn_mat_get_w(out) as usize, ncnn_mat_get_h(out) as usize, ncnn_mat_get_c(out) as usize);
            let mut data = Vec::with_capacity(ow * oh * oc);
            for ch in 0..oc {
                let src = ncnn_mat_get_channel_data(out, ch as c_int) as *const f32;
                data.extend_from_slice(std::slice::from_raw_parts(src, ow * oh));
            }
            ncnn_mat_destroy(out);
            Ok((data, [dims, ow, oh, oc]))
        }
    }
}

impl Backend for NcnnBackend {
    fn det(&mut self, input: Vec<f32>, h: usize, w: usize) -> Result<Vec<f32>, String> {
        Ok(Self::run(&self.det, None, &input, 3, h, w)?.0)
    }

    fn rec(&mut self, input: Vec<f32>, n: usize, w: usize) -> Result<(Vec<f32>, usize, usize), String> {
        let h = crate::pipeline::REC_H;
        let mut all = Vec::new();
        let (mut steps, mut classes) = (0, 0);
        for k in 0..n {
            let (data, [_, ow, oh, _]) = Self::run(&self.rec, None, &input[k * 3 * h * w..(k + 1) * 3 * h * w], 3, h, w)?;
            // [T, C] comes back as w = C, h = T.
            (steps, classes) = (oh, ow);
            all.extend_from_slice(&data);
        }
        Ok((all, steps, classes))
    }

    fn rec_many(&mut self, items: Vec<(Vec<f32>, usize)>) -> Result<Vec<crate::backends::RecOut>, String> {
        use rayon::prelude::*;
        let (net, opt1) = (&self.rec, Opt(self.opt1));
        let h = crate::pipeline::REC_H;
        self.pool.install(|| {
            items
                .into_par_iter()
                .map(|(x, w)| {
                    let (data, [_, ow, oh, _]) = Self::run(net, Some(opt1), &x, 3, h, w)?;
                    Ok((data, oh, ow))
                })
                .collect()
        })
    }
}
