//! The parts of `image-webp`'s API that `image`, `resvg` and SnipGlyph use, backed by libwebp.

mod decoder;
mod encoder;

pub use decoder::{Animation, DecodingError, LoopCount, WebPDecoder, decode_bgra};
pub use encoder::{ColorType, EncodingError, WebPEncoder};
