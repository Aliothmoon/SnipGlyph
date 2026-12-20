//! Expands the int8 weights build.py stores in the embedded models.
//!
//! build.py (`_quantize_tensor_q8`) keeps the recogniser's [K, N] MatMul
//! weights as int8 with one FP32 scale per output column: the tensor is
//! tagged INT8, carries the doc_string "sgq8:<axis>" and its scales in
//! float_data. That halves the largest part of the model in the exe; this
//! turns those tensors back into FP32 before rten loads the model, so the
//! graph and everything downstream see ordinary weights.

const TENSOR_FLOAT: u64 = 1;
const TENSOR_INT8: u64 = 3;
const MARK: &[u8] = b"sgq8:";

fn read_varint(buf: &[u8], i: &mut usize) -> Result<u64, String> {
    let mut v = 0u64;
    for shift in (0..64).step_by(7) {
        let b = *buf.get(*i).ok_or("truncated varint")?;
        *i += 1;
        v |= u64::from(b & 0x7F) << shift;
        if b & 0x80 == 0 {
            return Ok(v);
        }
    }
    Err("varint too long".into())
}

fn put_varint(out: &mut Vec<u8>, mut v: u64) {
    while v >= 0x80 {
        out.push((v as u8) | 0x80);
        v >>= 7;
    }
    out.push(v as u8);
}

/// One protobuf field: number, wire type, its whole encoding and its value
/// (the varint, or the bytes of a fixed or length-delimited field).
struct Field<'a> {
    num: u64,
    wire: u64,
    raw: &'a [u8],
    varint: u64,
    data: &'a [u8],
}

fn fields(buf: &[u8]) -> Result<Vec<Field<'_>>, String> {
    let mut out = Vec::new();
    let mut i = 0;
    while i < buf.len() {
        let start = i;
        let tag = read_varint(buf, &mut i)?;
        let (num, wire) = (tag >> 3, tag & 7);
        let (mut varint, mut data): (u64, &[u8]) = (0, &[]);
        match wire {
            0 => varint = read_varint(buf, &mut i)?,
            1 | 5 => {
                let n = if wire == 1 { 8 } else { 4 };
                data = buf.get(i..i + n).ok_or("truncated fixed field")?;
                i += n;
            }
            2 => {
                let n = read_varint(buf, &mut i)? as usize;
                data = buf.get(i..i + n).ok_or("truncated field")?;
                i += n;
            }
            _ => return Err(format!("unsupported protobuf wire type {wire}")),
        }
        out.push(Field {
            num,
            wire,
            raw: &buf[start..i],
            varint,
            data,
        });
    }
    Ok(out)
}

fn put_bytes(out: &mut Vec<u8>, num: u64, data: &[u8]) {
    put_varint(out, num << 3 | 2);
    put_varint(out, data.len() as u64);
    out.extend_from_slice(data);
}

/// Returns the model with every sgq8 tensor expanded to FP32, or None when it
/// has none.
pub fn expand(model: &[u8]) -> Result<Option<Vec<u8>>, String> {
    if !model.windows(MARK.len()).any(|w| w == MARK) {
        return Ok(None);
    }
    let mut out = Vec::with_capacity(model.len() * 2);
    let mut expanded = 0;
    for f in fields(model)? {
        if f.num != 7 || f.wire != 2 {
            out.extend_from_slice(f.raw);
            continue;
        }
        // ModelProto.graph
        let mut graph = Vec::with_capacity(f.data.len() * 2);
        for g in fields(f.data)? {
            if g.num == 5 && g.wire == 2 {
                // GraphProto.initializer
                if let Some(t) = expand_tensor(g.data)? {
                    put_bytes(&mut graph, 5, &t);
                    expanded += 1;
                    continue;
                }
            }
            graph.extend_from_slice(g.raw);
        }
        put_bytes(&mut out, 7, &graph);
    }
    Ok((expanded > 0).then_some(out))
}

fn expand_tensor(t: &[u8]) -> Result<Option<Vec<u8>>, String> {
    let fs = fields(t)?;
    let Some(doc) = fs.iter().find(|f| f.num == 12 && f.wire == 2) else {
        return Ok(None);
    };
    let Some(axis) = doc.data.strip_prefix(MARK) else {
        return Ok(None);
    };
    let axis: usize = std::str::from_utf8(axis)
        .ok()
        .and_then(|s| s.parse().ok())
        .ok_or("bad sgq8 axis")?;
    let mut dims = Vec::new();
    let (mut dtype, mut q, mut scales) = (0, None, Vec::new());
    for f in &fs {
        match (f.num, f.wire) {
            (1, 0) => dims.push(f.varint as usize),
            (1, 2) => {
                let mut i = 0;
                while i < f.data.len() {
                    dims.push(read_varint(f.data, &mut i)? as usize);
                }
            }
            (2, 0) => dtype = f.varint,
            (4, 2) => scales.extend(
                f.data
                    .chunks_exact(4)
                    .map(|c| f32::from_le_bytes([c[0], c[1], c[2], c[3]])),
            ),
            (4, 5) => scales.push(f32::from_le_bytes([
                f.data[0], f.data[1], f.data[2], f.data[3],
            ])),
            (9, 2) => q = Some(f.data),
            _ => {}
        }
    }
    let q = q.ok_or("sgq8 tensor without data")?;
    let n: usize = dims.iter().product();
    if dtype != TENSOR_INT8 || axis >= dims.len() || q.len() != n || scales.len() != dims[axis] {
        return Err(format!(
            "malformed sgq8 tensor: type {dtype}, dims {dims:?}, axis {axis}, {} values, {} scales",
            q.len(),
            scales.len()
        ));
    }
    let inner: usize = dims[axis + 1..].iter().product();
    let mut data = Vec::with_capacity(n * 4);
    for (i, &v) in q.iter().enumerate() {
        let s = scales[(i / inner) % dims[axis]];
        data.extend_from_slice(&(f32::from(v as i8) * s).to_le_bytes());
    }
    let mut out = Vec::with_capacity(data.len() + 64);
    for f in &fs {
        if !matches!(f.num, 2 | 4 | 9 | 12) {
            out.extend_from_slice(f.raw);
        }
    }
    put_varint(&mut out, 2 << 3);
    put_varint(&mut out, TENSOR_FLOAT);
    put_bytes(&mut out, 9, &data);
    Ok(Some(out))
}

#[cfg(test)]
mod tests {
    use super::*;

    fn tensor(name: &str, dims: &[u64], extra: impl FnOnce(&mut Vec<u8>)) -> Vec<u8> {
        let mut t = Vec::new();
        for &d in dims {
            put_varint(&mut t, 1 << 3);
            put_varint(&mut t, d);
        }
        extra(&mut t);
        put_bytes(&mut t, 8, name.as_bytes());
        t
    }

    fn model(tensors: &[Vec<u8>]) -> Vec<u8> {
        let mut g = Vec::new();
        put_bytes(&mut g, 1, b"node-bytes-kept-as-is");
        for t in tensors {
            put_bytes(&mut g, 5, t);
        }
        let mut m = Vec::new();
        put_varint(&mut m, 1 << 3); // ir_version
        put_varint(&mut m, 8);
        put_bytes(&mut m, 7, &g);
        m
    }

    #[test]
    fn expands_q8_columns_to_fp32_and_keeps_the_rest() {
        // [2, 3] with per-column scales 0.5, 1, 2.
        let q = tensor("w", &[2, 3], |t| {
            put_varint(t, 2 << 3);
            put_varint(t, TENSOR_INT8);
            let scales: Vec<u8> = [0.5f32, 1.0, 2.0]
                .iter()
                .flat_map(|s| s.to_le_bytes())
                .collect();
            put_bytes(t, 4, &scales);
            put_bytes(t, 9, &[2u8, (-3i8) as u8, 127, 0, 1, (-127i8) as u8]);
            put_bytes(t, 12, b"sgq8:1");
        });
        let plain = tensor("b", &[3], |t| {
            put_varint(t, 2 << 3);
            put_varint(t, TENSOR_FLOAT);
            put_bytes(t, 9, &[0; 12]);
        });
        let out = expand(&model(&[q, plain.clone()]))
            .unwrap()
            .expect("expanded");

        let top = fields(&out).unwrap();
        assert_eq!((top[0].num, top[0].varint), (1, 8));
        let graph = fields(top[1].data).unwrap();
        assert_eq!(graph[0].data, b"node-bytes-kept-as-is");
        let w = fields(graph[1].data).unwrap();
        let dims: Vec<u64> = w.iter().filter(|f| f.num == 1).map(|f| f.varint).collect();
        assert_eq!(dims, [2, 3]);
        assert!(w.iter().any(|f| f.num == 8 && f.data == b"w"));
        assert!(w.iter().any(|f| f.num == 2 && f.varint == TENSOR_FLOAT));
        assert!(!w.iter().any(|f| f.num == 12 || f.num == 4));
        let vals: Vec<f32> = w
            .iter()
            .find(|f| f.num == 9)
            .unwrap()
            .data
            .chunks_exact(4)
            .map(|c| f32::from_le_bytes([c[0], c[1], c[2], c[3]]))
            .collect();
        assert_eq!(vals, [1.0, -3.0, 254.0, 0.0, 1.0, -254.0]);
        assert_eq!(graph[2].data, plain.as_slice());
    }

    #[test]
    fn leaves_models_without_q8_alone() {
        let plain = tensor("b", &[3], |t| {
            put_varint(t, 2 << 3);
            put_varint(t, TENSOR_FLOAT);
        });
        assert!(expand(&model(&[plain])).unwrap().is_none());
    }

    #[test]
    fn rejects_scales_that_do_not_match_the_axis() {
        let q = tensor("w", &[2, 3], |t| {
            put_varint(t, 2 << 3);
            put_varint(t, TENSOR_INT8);
            put_bytes(t, 4, &1f32.to_le_bytes());
            put_bytes(t, 9, &[0; 6]);
            put_bytes(t, 12, b"sgq8:1");
        });
        assert!(expand(&model(&[q])).is_err());
    }
}
