//! Unpacks the models build.py embeds: gzip around an ONNX file whose large
//! weights carry the doc_string "sgq:<axis>" and are stored as described on [`Packed`],
//! and the recogniser's dictionary, see [`characters`].

use std::borrow::Cow;

use libdeflater::Decompressor;

const TENSOR_FLOAT: u64 = 1;
const TENSOR_INT8: u64 = 3;
const TENSOR_INT16: u64 = 5;
const TENSOR_FLOAT16: u64 = 10;
const MARK: &[u8] = b"sgq:";

const MODEL_GRAPH: u64 = 7;
const GRAPH_INITIALIZER: u64 = 5;
const TENSOR_DIMS: u64 = 1;
const TENSOR_DATA_TYPE: u64 = 2;
const TENSOR_FLOAT_DATA: u64 = 4;
const TENSOR_RAW_DATA: u64 = 9;
const TENSOR_DOC_STRING: u64 = 12;

/// Inflates gzip data and returns anything else as it is.
pub fn gunzip(data: &[u8]) -> Result<Cow<'_, [u8]>, String> {
    if !data.starts_with(&[0x1F, 0x8B]) {
        return Ok(Cow::Borrowed(data));
    }
    let size = data.last_chunk().ok_or("truncated gzip data")?;
    let mut out = vec![0; u32::from_le_bytes(*size) as usize];
    let n = Decompressor::new()
        .gzip_decompress(data, &mut out)
        .map_err(|e| format!("inflate: {e}"))?;
    if n != out.len() {
        return Err(format!("inflated {n} bytes, expected {}", out.len()));
    }
    Ok(Cow::Owned(out))
}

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

/// Characters stored as zigzag varints of the difference between neighbouring code points.
pub fn characters(packed: &[u8]) -> Result<String, String> {
    let (mut chars, mut i, mut code) = (String::new(), 0, 0i64);
    while i < packed.len() {
        let v = read_varint(packed, &mut i)?;
        code = code.wrapping_add((v >> 1) as i64 ^ -((v & 1) as i64));
        let c = u32::try_from(code).ok().and_then(char::from_u32);
        chars.push(c.ok_or_else(|| format!("invalid code point {code}"))?);
    }
    Ok(chars)
}

#[cfg(test)]
pub fn pack_characters(chars: &str) -> Vec<u8> {
    let (mut out, mut code) = (Vec::new(), 0i64);
    for c in chars.chars() {
        let delta = c as i64 - code;
        put_varint(&mut out, (delta << 1 ^ delta >> 63) as u64);
        code = c as i64;
    }
    out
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
            1 | 2 | 5 => {
                let n = match wire {
                    1 => 8,
                    5 => 4,
                    _ => read_varint(buf, &mut i)? as usize,
                };
                data = buf[i..].get(..n).ok_or("truncated field")?;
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

/// Starts a length-delimited field of `len` bytes.
fn put_header(out: &mut Vec<u8>, num: u64, len: usize) {
    put_varint(out, num << 3 | 2);
    put_varint(out, len as u64);
}

fn delimited_len(num: u64, len: usize) -> usize {
    let varint_len = |v: u64| (70 - (v | 1).leading_zeros() as usize) / 7;
    varint_len(num << 3 | 2) + varint_len(len as u64) + len
}

/// A tensor stored to deflate well: INT8 or INT16 values to multiply by the
/// FP32 scale of their channel, ordered with the channel axis first, or
/// FLOAT16 values; two-byte types hold all low bytes, then all high bytes.
struct Packed<'a> {
    fields: Vec<Field<'a>>,
    dims: Vec<usize>,
    axis: usize,
    data_type: u64,
    data: &'a [u8],
    scales: Vec<f32>,
}

impl<'a> Packed<'a> {
    /// Returns None for a tensor without the mark.
    fn parse(tensor: &'a [u8]) -> Result<Option<Packed<'a>>, String> {
        let fields = fields(tensor)?;
        let Some(axis) = fields
            .iter()
            .find(|f| f.num == TENSOR_DOC_STRING)
            .and_then(|f| f.data.strip_prefix(MARK))
        else {
            return Ok(None);
        };
        let axis = std::str::from_utf8(axis)
            .ok()
            .and_then(|s| s.parse().ok())
            .ok_or("bad sgq axis")?;
        let mut p = Packed {
            fields: Vec::new(),
            dims: Vec::new(),
            axis,
            data_type: 0,
            data: &[],
            scales: Vec::new(),
        };
        for f in &fields {
            match (f.num, f.wire) {
                (TENSOR_DIMS, 0) => p.dims.push(f.varint as usize),
                (TENSOR_DIMS, 2) => {
                    let mut i = 0;
                    while i < f.data.len() {
                        p.dims.push(read_varint(f.data, &mut i)? as usize);
                    }
                }
                (TENSOR_DATA_TYPE, 0) => p.data_type = f.varint,
                (TENSOR_FLOAT_DATA, _) => p
                    .scales
                    .extend(f.data.as_chunks().0.iter().map(|&b| f32::from_le_bytes(b))),
                (TENSOR_RAW_DATA, 2) => p.data = f.data,
                _ => {}
            }
        }
        p.fields = fields;
        p.check()?;
        Ok(Some(p))
    }

    fn check(&self) -> Result<(), String> {
        let len: usize = self.dims.iter().product();
        let (width, scaled) = match self.data_type {
            TENSOR_INT8 => (1, true),
            TENSOR_INT16 => (2, true),
            TENSOR_FLOAT16 => (2, false),
            _ => (0, false),
        };
        let axis_ok = !scaled
            || (self.axis == 0 || (self.axis == 1 && self.dims.len() == 2))
                && self.dims.get(self.axis) == Some(&self.scales.len());
        if width == 0 || len == 0 || self.data.len() != len * width || !axis_ok {
            return Err(format!(
                "malformed sgq tensor: type {}, dims {:?}, axis {}, {} bytes, {} scales",
                self.data_type,
                self.dims,
                self.axis,
                self.data.len(),
                self.scales.len()
            ));
        }
        Ok(())
    }

    fn unpacked_type(&self) -> u64 {
        if self.data_type == TENSOR_FLOAT16 {
            TENSOR_FLOAT16
        } else {
            TENSOR_FLOAT
        }
    }

    fn unpacked_data_len(&self) -> usize {
        let width = if self.data_type == TENSOR_FLOAT16 { 2 } else { 4 };
        self.dims.iter().product::<usize>() * width
    }

    fn kept_fields(&self) -> impl Iterator<Item = &Field<'a>> {
        self.fields.iter().filter(|f| {
            !matches!(
                f.num,
                TENSOR_DATA_TYPE | TENSOR_FLOAT_DATA | TENSOR_RAW_DATA | TENSOR_DOC_STRING
            )
        })
    }

    fn unpacked_len(&self) -> usize {
        self.kept_fields().map(|f| f.raw.len()).sum::<usize>()
            + 2
            + delimited_len(TENSOR_RAW_DATA, self.unpacked_data_len())
    }

    fn unpack_into(&self, out: &mut Vec<u8>) {
        for f in self.kept_fields() {
            out.extend_from_slice(f.raw);
        }
        put_varint(out, TENSOR_DATA_TYPE << 3);
        put_varint(out, self.unpacked_type());
        put_header(out, TENSOR_RAW_DATA, self.unpacked_data_len());
        let start = out.len();
        out.resize(start + self.unpacked_data_len(), 0);
        let dst = &mut out[start..];
        let (low, high) = self.data.split_at(self.data.len() / 2);
        match self.data_type {
            TENSOR_INT8 => self.scale_into(dst, |i| f32::from(self.data[i] as i8)),
            TENSOR_INT16 => self.scale_into(dst, |i| {
                f32::from(i16::from_le_bytes([low[i], high[i]]))
            }),
            _ => {
                for ((d, &l), &h) in dst.as_chunks_mut().0.iter_mut().zip(low).zip(high) {
                    *d = [l, h];
                }
            }
        }
    }

    fn scale_into(&self, dst: &mut [u8], value: impl Fn(usize) -> f32) {
        let dst = dst.as_chunks_mut().0;
        let channels = self.scales.len();
        if self.axis == 0 {
            let inner = dst.len() / channels;
            for (c, (row, scale)) in dst.chunks_exact_mut(inner).zip(&self.scales).enumerate() {
                for (j, d) in row.iter_mut().enumerate() {
                    *d = (value(c * inner + j) * scale).to_le_bytes();
                }
            }
            return;
        }
        let rows = self.dims[0];
        for (k, row) in dst.chunks_exact_mut(channels).enumerate() {
            for (c, (d, scale)) in row.iter_mut().zip(&self.scales).enumerate() {
                *d = (value(c * rows + k) * scale).to_le_bytes();
            }
        }
    }
}

/// Returns the model with every packed tensor turned back into plain FP32 or
/// FP16, or None when it has none.
pub fn expand(model: &[u8]) -> Result<Option<Vec<u8>>, String> {
    let top = fields(model)?;
    let Some(graph) = top.iter().find(|f| f.num == MODEL_GRAPH && f.wire == 2) else {
        return Ok(None);
    };
    let items = fields(graph.data)?;
    let packed = items
        .iter()
        .map(|f| match (f.num, f.wire) {
            (GRAPH_INITIALIZER, 2) => Packed::parse(f.data),
            _ => Ok(None),
        })
        .collect::<Result<Vec<_>, _>>()?;
    if packed.iter().all(Option::is_none) {
        return Ok(None);
    }
    let graph_len = items
        .iter()
        .zip(&packed)
        .map(|(f, p)| match p {
            Some(p) => delimited_len(GRAPH_INITIALIZER, p.unpacked_len()),
            None => f.raw.len(),
        })
        .sum();
    let mut out = Vec::with_capacity(
        model.len() - graph.raw.len() + delimited_len(MODEL_GRAPH, graph_len),
    );
    for f in &top {
        if !std::ptr::eq(f, graph) {
            out.extend_from_slice(f.raw);
            continue;
        }
        put_header(&mut out, MODEL_GRAPH, graph_len);
        for (f, p) in items.iter().zip(&packed) {
            let Some(p) = p else {
                out.extend_from_slice(f.raw);
                continue;
            };
            put_header(&mut out, GRAPH_INITIALIZER, p.unpacked_len());
            p.unpack_into(&mut out);
        }
    }
    Ok(Some(out))
}

#[cfg(test)]
mod tests {
    use super::*;

    fn put_bytes(out: &mut Vec<u8>, num: u64, data: &[u8]) {
        put_header(out, num, data.len());
        out.extend_from_slice(data);
    }

    fn tensor(name: &str, dims: &[u64], data_type: u64, data: &[u8]) -> Vec<u8> {
        let mut t = Vec::new();
        for &d in dims {
            put_varint(&mut t, TENSOR_DIMS << 3);
            put_varint(&mut t, d);
        }
        put_varint(&mut t, TENSOR_DATA_TYPE << 3);
        put_varint(&mut t, data_type);
        put_bytes(&mut t, TENSOR_RAW_DATA, data);
        put_bytes(&mut t, 8, name.as_bytes());
        t
    }

    fn packed(mut t: Vec<u8>, axis: &str, scales: &[f32]) -> Vec<u8> {
        let scales: Vec<u8> = scales.iter().flat_map(|s| s.to_le_bytes()).collect();
        put_bytes(&mut t, TENSOR_FLOAT_DATA, &scales);
        put_bytes(&mut t, TENSOR_DOC_STRING, format!("sgq:{axis}").as_bytes());
        t
    }

    fn model(tensors: &[Vec<u8>]) -> Vec<u8> {
        let mut g = Vec::new();
        put_bytes(&mut g, 1, b"node-bytes-kept-as-is");
        for t in tensors {
            put_bytes(&mut g, GRAPH_INITIALIZER, t);
        }
        let mut m = Vec::new();
        put_varint(&mut m, 1 << 3); // ir_version
        put_varint(&mut m, 8);
        put_bytes(&mut m, MODEL_GRAPH, &g);
        put_varint(&mut m, 5 << 3); // model_version
        put_varint(&mut m, 1);
        m
    }

    /// Expands a model holding only `t` and returns the tensor's data type and data.
    fn expand_one(t: Vec<u8>) -> (u64, Vec<u8>) {
        let out = expand(&model(&[t])).unwrap().expect("expanded");
        assert_eq!(out.len(), out.capacity());
        let top = fields(&out).unwrap();
        let graph = fields(top[1].data).unwrap();
        let t = fields(graph[1].data).unwrap();
        assert!(!t.iter().any(|f| matches!(f.num, TENSOR_DOC_STRING | TENSOR_FLOAT_DATA)));
        let get = |num| t.iter().find(|f| f.num == num).unwrap();
        (get(TENSOR_DATA_TYPE).varint, get(TENSOR_RAW_DATA).data.to_vec())
    }

    fn floats(data: &[u8]) -> Vec<f32> {
        data.as_chunks().0.iter().map(|&b| f32::from_le_bytes(b)).collect()
    }

    #[test]
    fn transposes_and_scales_int8_columns() {
        // Columns (2, 0), (-3, 1) and (127, -127) of a [2, 3] matrix.
        let q = [2u8, 0, (-3i8) as u8, 1, 127, (-127i8) as u8];
        let t = packed(tensor("w", &[2, 3], TENSOR_INT8, &q), "1", &[0.5, 1.0, 2.0]);
        let (data_type, data) = expand_one(t);
        assert_eq!(data_type, TENSOR_FLOAT);
        assert_eq!(floats(&data), [1.0, -3.0, 254.0, 0.0, 1.0, -254.0]);
    }

    #[test]
    fn joins_and_scales_int16_planes() {
        // 1, -2, 300, -300 as low bytes, then high bytes.
        let q = [0x01, 0xFE, 0x2C, 0xD4, 0x00, 0xFF, 0x01, 0xFE];
        let t = packed(tensor("w", &[2, 2, 1, 1], TENSOR_INT16, &q), "0", &[2.0, 0.5]);
        let (data_type, data) = expand_one(t);
        assert_eq!(data_type, TENSOR_FLOAT);
        assert_eq!(floats(&data), [2.0, -4.0, 150.0, -150.0]);
    }

    #[test]
    fn joins_float16_planes() {
        let t = packed(tensor("w", &[3], TENSOR_FLOAT16, &[1, 2, 3, 4, 5, 6]), "0", &[]);
        assert_eq!(expand_one(t), (TENSOR_FLOAT16, vec![1, 4, 2, 5, 3, 6]));
    }

    #[test]
    fn keeps_everything_else() {
        let plain = tensor("b", &[3], TENSOR_FLOAT, &[0; 12]);
        assert!(expand(&model(std::slice::from_ref(&plain))).unwrap().is_none());

        let q = packed(tensor("w", &[1], TENSOR_INT8, &[1]), "0", &[1.0]);
        let out = expand(&model(&[plain.clone(), q])).unwrap().unwrap();
        let top = fields(&out).unwrap();
        assert_eq!((top[0].num, top[0].varint), (1, 8));
        assert_eq!((top[2].num, top[2].varint), (5, 1));
        let graph = fields(top[1].data).unwrap();
        assert_eq!(graph[0].data, b"node-bytes-kept-as-is");
        assert_eq!(graph[1].data, plain);
        let w = fields(graph[2].data).unwrap();
        assert!(w.iter().any(|f| f.num == 8 && f.data == b"w"));
    }

    #[test]
    fn rejects_malformed_tensors() {
        let q = |axis, scales: &[f32], data: &[u8]| {
            expand(&model(&[packed(tensor("w", &[2, 3], TENSOR_INT8, data), axis, scales)]))
        };
        assert!(q("1", &[1.0; 3], &[0; 6]).is_ok());
        assert!(q("1", &[1.0; 2], &[0; 6]).is_err());
        assert!(q("1", &[1.0; 3], &[0; 5]).is_err());
        assert!(q("2", &[1.0; 3], &[0; 6]).is_err());
        assert!(q("x", &[1.0; 3], &[0; 6]).is_err());
    }

    #[test]
    fn unpacks_characters() {
        let packed = [66, 2, 0xBC, 0xB7, 2, 2, 0xBF, 0xB7, 2];
        assert_eq!(characters(&packed).unwrap(), "!\"一丁!");
        assert_eq!(pack_characters("!\"一丁!"), packed);
        assert!(characters(&packed[..4]).is_err());
        assert!(characters(&[1]).is_err());
    }

    #[test]
    fn gunzips_only_gzip_data() {
        let text = b"dictionary\n".repeat(40);
        let mut c = libdeflater::Compressor::new(libdeflater::CompressionLvl::best());
        let mut gz = vec![0; c.gzip_compress_bound(text.len())];
        let n = c.gzip_compress(&text, &mut gz).unwrap();
        gz.truncate(n);
        assert_eq!(*gunzip(&gz).unwrap(), text[..]);
        assert_eq!(*gunzip(&text).unwrap(), text[..]);
        assert!(gunzip(&gz[..n - 1]).is_err());
    }
}
