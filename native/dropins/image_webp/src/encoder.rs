use libwebp_sys as webp;
use std::ffi::c_int;
use std::fmt;
use std::io::{self, Write};
use std::ptr;

#[derive(Copy, Clone, Debug, PartialEq, Eq)]
pub enum ColorType {
    L8,
    La8,
    Rgb8,
    Rgba8,
}

#[derive(Debug)]
#[non_exhaustive]
pub enum EncodingError {
    IoError(io::Error),
    InvalidDimensions,
}

impl fmt::Display for EncodingError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::IoError(e) => write!(f, "IO error: {e}"),
            Self::InvalidDimensions => f.write_str("invalid dimensions"),
        }
    }
}

impl std::error::Error for EncodingError {}

impl From<io::Error> for EncodingError {
    fn from(e: io::Error) -> Self {
        Self::IoError(e)
    }
}

/// Lossless encoder; metadata is accepted and dropped.
pub struct WebPEncoder<W> {
    writer: W,
}

impl<W: Write> WebPEncoder<W> {
    pub fn new(writer: W) -> Self {
        Self { writer }
    }

    pub fn set_icc_profile(&mut self, _icc_profile: Vec<u8>) {}

    pub fn set_exif_metadata(&mut self, _exif_metadata: Vec<u8>) {}

    pub fn encode(mut self, data: &[u8], width: u32, height: u32, color: ColorType) -> Result<(), EncodingError> {
        let rgba: Vec<u8> = match color {
            ColorType::L8 => data.iter().flat_map(|&l| [l, l, l, 255]).collect(),
            ColorType::La8 => data.chunks_exact(2).flat_map(|p| [p[0], p[0], p[0], p[1]]).collect(),
            ColorType::Rgb8 => data.chunks_exact(3).flat_map(|p| [p[0], p[1], p[2], 255]).collect(),
            ColorType::Rgba8 => data.to_vec(),
        };
        if rgba.len() as u64 != u64::from(width) * u64::from(height) * 4 {
            return Err(EncodingError::InvalidDimensions);
        }
        let mut out = ptr::null_mut();
        let encoded = unsafe {
            let len = webp::WebPEncodeLosslessRGBA(
                rgba.as_ptr(),
                width as c_int,
                height as c_int,
                (width * 4) as c_int,
                &mut out,
            );
            if len == 0 {
                return Err(EncodingError::InvalidDimensions);
            }
            let bytes = std::slice::from_raw_parts(out, len).to_vec();
            webp::WebPFree(out.cast());
            bytes
        };
        self.writer.write_all(&encoded)?;
        Ok(())
    }
}
