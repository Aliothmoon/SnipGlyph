//! Inference backends. Each runs the detector on [1, 3, H, W] and the
//! recogniser on [N, 3, 48, W] float tensors and returns the raw output.

use rayon::prelude::*;

/// Recogniser output: [N, T, C] probabilities with T and C.
pub type RecOut = (Vec<f32>, usize, usize);

pub trait Backend {
    /// Returns the [H, W] text probability map.
    fn det(&mut self, input: Vec<f32>, h: usize, w: usize) -> Result<Vec<f32>, String>;
    /// Runs one batch of n crops padded to width w.
    fn rec(&mut self, input: Vec<f32>, n: usize, w: usize) -> Result<RecOut, String>;
    /// Runs single crops, each [1, 3, 48, w], concurrently where the backend
    /// allows: a short line keeps few threads busy, so lines in parallel use
    /// the cores far better than one line at a time. Defaults to sequential.
    fn rec_many(&mut self, items: Vec<(Vec<f32>, usize)>) -> Result<Vec<RecOut>, String> {
        items.into_iter().map(|(x, w)| self.rec(x, 1, w)).collect()
    }
}

pub fn open(name: &str, det: &str, rec: &str, threads: usize, ort_dll: &str) -> Result<Box<dyn Backend>, String> {
    let _ = (det, rec, threads, ort_dll);
    match name {
        #[cfg(feature = "rten")]
        "rten" => Ok(Box::new(rten_impl::RtenBackend::open(det, rec, threads)?)),
        #[cfg(feature = "tract")]
        "tract" => Ok(Box::new(tract_impl::TractBackend::open(det, rec, threads)?)),
        #[cfg(feature = "ort")]
        "ort" => Ok(Box::new(ort_impl::OrtBackend::open(det, rec, threads, ort_dll)?)),
        #[cfg(feature = "ncnn")]
        "ncnn" => Ok(Box::new(crate::ncnn::NcnnBackend::open(det, rec, threads)?)),
        _ => Err(format!("backend {name} not built in")),
    }
}

/// A rayon pool for running crops concurrently in backends that have no pool
/// of their own to nest into.
pub fn line_pool(threads: usize) -> rayon::ThreadPool {
    let n = if threads > 0 { threads } else { std::thread::available_parallelism().map_or(4, |n| n.get()) };
    rayon::ThreadPoolBuilder::new().num_threads(n).thread_name(|i| format!("ocr-line-{i}")).build().unwrap()
}

#[cfg(feature = "rten")]
mod rten_impl {
    use super::*;
    use rten::Model;
    use rten_tensor::NdTensor;
    use rten_tensor::prelude::*;

    pub struct RtenBackend {
        det: Model,
        rec: Model,
    }

    impl RtenBackend {
        pub fn open(det: &str, rec: &str, threads: usize) -> Result<Self, String> {
            if threads > 0 {
                // Read once, when rten first builds its pool.
                unsafe { std::env::set_var("RTEN_NUM_THREADS", threads.to_string()) };
            }
            let det = Model::load_file(det).map_err(|e| format!("rten load det: {e}"))?;
            let rec = Model::load_file(rec).map_err(|e| format!("rten load rec: {e}"))?;
            Ok(Self { det, rec })
        }

        fn rec_one(&self, input: Vec<f32>, n: usize, w: usize) -> Result<RecOut, String> {
            let x = NdTensor::from_data([n, 3, crate::pipeline::REC_H, w], input);
            let out = self.rec.run_one(x.into(), None).map_err(|e| format!("rten rec: {e}"))?;
            let t: NdTensor<f32, 3> = out.try_into().map_err(|e| format!("rten rec output: {e:?}"))?;
            let [_, steps, classes] = t.shape();
            Ok((t.into_data(), steps, classes))
        }
    }

    impl Backend for RtenBackend {
        fn det(&mut self, input: Vec<f32>, h: usize, w: usize) -> Result<Vec<f32>, String> {
            let x = NdTensor::from_data([1, 3, h, w], input);
            let out = self.det.run_one(x.into(), None).map_err(|e| format!("rten det: {e}"))?;
            let t: NdTensor<f32, 4> = out.try_into().map_err(|e| format!("rten det output: {e:?}"))?;
            Ok(t.into_data())
        }

        fn rec(&mut self, input: Vec<f32>, n: usize, w: usize) -> Result<RecOut, String> {
            self.rec_one(input, n, w)
        }

        fn rec_many(&mut self, items: Vec<(Vec<f32>, usize)>) -> Result<Vec<RecOut>, String> {
            // Lines in parallel inside rten's own pool, so each line's operators
            // and the other lines share the same workers through work stealing.
            let this = &*self;
            rten::thread_pool().run(|| items.into_par_iter().map(|(x, w)| this.rec_one(x, 1, w)).collect())
        }
    }
}

#[cfg(feature = "tract")]
mod tract_impl {
    use super::*;
    use std::collections::HashMap;
    use std::sync::Arc;
    use tract_onnx::prelude::*;

    /// Width bucket for recogniser plans: inputs are zero-padded up to it.
    const REC_BUCKET: usize = 128;

    /// tract cannot keep these exports symbolic: their value_info hints use
    /// DynamicDimension.N symbols it will not bind to a concrete batch, and
    /// without the hints it cannot prove the detector's 2x upsampling of
    /// ceil(H/32) equals ceil(H/16). So each input shape gets its own
    /// optimised plan, built on first use and cached.
    pub struct TractBackend {
        det_model: InferenceModel,
        rec_model: InferenceModel,
        plans: HashMap<(bool, Vec<usize>), Arc<TypedRunnableModel>>,
        pool: rayon::ThreadPool,
    }

    fn parse(path: &str) -> TractResult<InferenceModel> {
        tract_onnx::onnx()
            .with_ignore_output_shapes(true)
            .with_ignore_value_info(true)
            .model_for_path(path)
    }

    fn plain(t: &TValue) -> Result<Vec<f32>, String> {
        let v = t.try_as_plain_ram().map_err(|e| e.to_string())?;
        Ok(v.as_slice::<f32>().map_err(|e| e.to_string())?.to_vec())
    }

    fn run_rec(plan: &Arc<TypedRunnableModel>, input: &[f32], n: usize, w: usize) -> Result<RecOut, String> {
        let h = crate::pipeline::REC_H;
        let wp = w.div_ceil(REC_BUCKET) * REC_BUCKET;
        let mut padded = vec![0f32; n * 3 * h * wp];
        for row in 0..n * 3 * h {
            padded[row * wp..row * wp + w].copy_from_slice(&input[row * w..row * w + w]);
        }
        let x = Tensor::from_shape(&[n, 3, h, wp], &padded).map_err(|e| e.to_string())?;
        let out = plan.run(tvec!(x.into())).map_err(|e| format!("tract rec: {e:?}"))?;
        let shape = out[0].shape().to_vec();
        let (tp, c) = (shape[1], shape[2]);
        // Keep the time steps that cover the unpadded width.
        let t = (tp * w).div_ceil(wp).min(tp);
        let data = plain(&out[0])?;
        let mut trimmed = Vec::with_capacity(n * t * c);
        for k in 0..n {
            trimmed.extend_from_slice(&data[k * tp * c..k * tp * c + t * c]);
        }
        Ok((trimmed, t, c))
    }

    impl TractBackend {
        pub fn open(det: &str, rec: &str, threads: usize) -> Result<Self, String> {
            if threads > 1 {
                tract_linalg::multithread::set_default_executor(tract_linalg::multithread::Executor::multithread(threads));
            }
            let det_model = parse(det).map_err(|e| format!("tract load det: {e:?}"))?;
            let rec_model = parse(rec).map_err(|e| format!("tract load rec: {e:?}"))?;
            Ok(Self { det_model, rec_model, plans: HashMap::new(), pool: line_pool(threads) })
        }

        fn plan(&mut self, det: bool, shape: &[usize]) -> Result<Arc<TypedRunnableModel>, String> {
            let key = (det, shape.to_vec());
            if let Some(p) = self.plans.get(&key) {
                return Ok(p.clone());
            }
            let m = if det { self.det_model.clone() } else { self.rec_model.clone() };
            let p = m
                .with_input_fact(0, f32::fact(shape).into())
                .and_then(|m| m.into_optimized())
                .and_then(|m| m.into_runnable())
                .map_err(|e| format!("tract plan {shape:?}: {e:?}"))?;
            self.plans.insert(key, p.clone());
            Ok(p)
        }

        fn rec_plan(&mut self, n: usize, w: usize) -> Result<Arc<TypedRunnableModel>, String> {
            let wp = w.div_ceil(REC_BUCKET) * REC_BUCKET;
            self.plan(false, &[n, 3, crate::pipeline::REC_H, wp])
        }
    }

    impl Backend for TractBackend {
        fn det(&mut self, input: Vec<f32>, h: usize, w: usize) -> Result<Vec<f32>, String> {
            let plan = self.plan(true, &[1, 3, h, w])?;
            let x = Tensor::from_shape(&[1, 3, h, w], &input).map_err(|e| e.to_string())?;
            let out = plan.run(tvec!(x.into())).map_err(|e| format!("tract det: {e:?}"))?;
            plain(&out[0])
        }

        fn rec(&mut self, input: Vec<f32>, n: usize, w: usize) -> Result<RecOut, String> {
            let plan = self.rec_plan(n, w)?;
            run_rec(&plan, &input, n, w)
        }

        fn rec_many(&mut self, items: Vec<(Vec<f32>, usize)>) -> Result<Vec<RecOut>, String> {
            let plans: Vec<_> = items.iter().map(|(_, w)| self.rec_plan(1, *w)).collect::<Result<_, _>>()?;
            self.pool.install(|| {
                items.into_par_iter().zip(plans).map(|((x, w), plan)| run_rec(&plan, &x, 1, w)).collect()
            })
        }
    }
}

#[cfg(feature = "ort")]
mod ort_impl {
    use super::*;
    use ort::session::Session;
    use ort::value::Tensor;
    use std::sync::Mutex;

    /// The detector session uses every thread; recognition runs one
    /// single-threaded session per worker, since ort's Session::run takes
    /// &mut self.
    pub struct OrtBackend {
        det: Session,
        rec: Session,
        rec_pool: Vec<Mutex<Session>>,
        pool: rayon::ThreadPool,
    }

    impl OrtBackend {
        pub fn open(det: &str, rec: &str, threads: usize, dll: &str) -> Result<Self, String> {
            let env = ort::init_from(dll).map_err(|e| format!("ort load {dll}: {e}"))?.build().map_err(|e| e.to_string())?;
            let mk = |path: &str, n: usize| -> Result<Session, String> {
                let mut b = Session::builder(&env).map_err(|e| e.to_string())?;
                if n > 0 {
                    b = b.with_intra_threads(n).map_err(|e| e.to_string())?;
                }
                b.commit_from_file(path).map_err(|e| format!("ort load {path}: {e}"))
            };
            let pool = line_pool(threads);
            let rec_pool = (0..pool.current_num_threads()).map(|_| mk(rec, 1).map(Mutex::new)).collect::<Result<_, _>>()?;
            Ok(Self { det: mk(det, threads)?, rec: mk(rec, threads)?, rec_pool, pool })
        }
    }

    fn run(s: &mut Session, shape: [usize; 4], input: Vec<f32>) -> Result<(Vec<usize>, Vec<f32>), String> {
        let x = Tensor::from_array((shape, input)).map_err(|e| e.to_string())?;
        let out = s.run(ort::inputs![x]).map_err(|e| e.to_string())?;
        let (shape, data) = out[0].try_extract_tensor::<f32>().map_err(|e| e.to_string())?;
        Ok((shape.iter().map(|&d| d as usize).collect(), data.to_vec()))
    }

    impl Backend for OrtBackend {
        fn det(&mut self, input: Vec<f32>, h: usize, w: usize) -> Result<Vec<f32>, String> {
            Ok(run(&mut self.det, [1, 3, h, w], input)?.1)
        }

        fn rec(&mut self, input: Vec<f32>, n: usize, w: usize) -> Result<RecOut, String> {
            let (shape, data) = run(&mut self.rec, [n, 3, crate::pipeline::REC_H, w], input)?;
            Ok((data, shape[1], shape[2]))
        }

        fn rec_many(&mut self, items: Vec<(Vec<f32>, usize)>) -> Result<Vec<RecOut>, String> {
            let sessions = &self.rec_pool;
            self.pool.install(|| {
                items
                    .into_par_iter()
                    .map(|(x, w)| {
                        let i = rayon::current_thread_index().unwrap_or(0) % sessions.len();
                        let mut s = sessions[i].lock().unwrap();
                        let (shape, data) = run(&mut s, [1, 3, crate::pipeline::REC_H, w], x)?;
                        Ok((data, shape[1], shape[2]))
                    })
                    .collect()
            })
        }
    }
}
