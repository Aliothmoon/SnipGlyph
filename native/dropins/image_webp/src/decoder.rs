use libwebp_sys as webp;
use std::ffi::{CStr, c_int};
use std::fmt;
use std::io::{self, BufRead, Seek};
use std::marker::PhantomData;
use std::mem::MaybeUninit;
use std::num::NonZeroU16;
use std::ptr::{self, NonNull};
use std::sync::Arc;

#[derive(Debug)]
#[non_exhaustive]
pub enum DecodingError {
    IoError(io::Error),
    /// libwebp rejected the bitstream; the text says at which step.
    Bitstream(&'static str),
    InvalidParameter(&'static str),
    ImageTooLarge,
    NoMoreFrames,
}

impl fmt::Display for DecodingError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::IoError(e) => write!(f, "IO error: {e}"),
            Self::Bitstream(step) => write!(f, "invalid WebP data ({step})"),
            Self::InvalidParameter(what) => write!(f, "invalid parameter: {what}"),
            Self::ImageTooLarge => f.write_str("image too large"),
            Self::NoMoreFrames => f.write_str("no more frames"),
        }
    }
}

impl std::error::Error for DecodingError {
    fn source(&self) -> Option<&(dyn std::error::Error + 'static)> {
        match self {
            Self::IoError(e) => Some(e),
            _ => None,
        }
    }
}

impl From<io::Error> for DecodingError {
    fn from(e: io::Error) -> Self {
        Self::IoError(e)
    }
}

#[derive(Copy, Clone, Debug, Eq, PartialEq)]
pub enum LoopCount {
    Forever,
    Times(NonZeroU16),
}

/// Decodes a still image to premultiplied BGRA, scaled to `size`.
pub fn decode_bgra(data: &[u8], size: (u32, u32)) -> Result<Vec<u8>, DecodingError> {
    let (width, height) = size;
    let stride = width.checked_mul(4).and_then(|s| c_int::try_from(s).ok()).ok_or(DecodingError::ImageTooLarge)?;
    let len = (stride as usize).checked_mul(height as usize).ok_or(DecodingError::ImageTooLarge)?;
    let mut out = vec![0u8; len];
    let mut config = MaybeUninit::<webp::WebPDecoderConfig>::zeroed();
    unsafe {
        if webp::WebPInitDecoderConfig(config.as_mut_ptr()) == 0 {
            return Err(DecodingError::Bitstream("decoder version"));
        }
        let config = config.assume_init_mut();
        if webp::WebPGetFeatures(data.as_ptr(), data.len(), &mut config.input) != webp::VP8_STATUS_OK {
            return Err(DecodingError::Bitstream("header"));
        }
        config.options.use_threads = 1;
        if (config.input.width as u32, config.input.height as u32) != size {
            config.options.use_scaling = 1;
            config.options.scaled_width = width as c_int;
            config.options.scaled_height = height as c_int;
        }
        config.output.colorspace = webp::MODE_bgrA;
        config.output.is_external_memory = 1;
        config.output.u.RGBA = webp::WebPRGBABuffer { rgba: out.as_mut_ptr(), stride, size: out.len() };
        if webp::WebPDecode(data.as_ptr(), data.len(), config) != webp::VP8_STATUS_OK {
            return Err(DecodingError::Bitstream("image"));
        }
    }
    Ok(out)
}

struct Demuxer(NonNull<webp::WebPDemuxer>);

impl Demuxer {
    fn new(data: &[u8]) -> Option<Self> {
        let raw = webp::WebPData { bytes: data.as_ptr(), size: data.len() };
        let dmux = unsafe { webp::WebPDemuxInternal(&raw, 0, ptr::null_mut(), webp::WEBP_DEMUX_ABI_VERSION) };
        NonNull::new(dmux).map(Self)
    }

    fn feature(&self, feature: webp::WebPFormatFeature) -> u32 {
        unsafe { webp::WebPDemuxGetI(self.0.as_ptr(), feature) }
    }

    fn chunk(&self, fourcc: &CStr) -> Option<Vec<u8>> {
        let mut it = MaybeUninit::<webp::WebPChunkIterator>::zeroed();
        unsafe {
            if webp::WebPDemuxGetChunk(self.0.as_ptr(), fourcc.as_ptr(), 1, it.as_mut_ptr()) == 0 {
                return None;
            }
            let chunk = it.assume_init_ref().chunk;
            let bytes = std::slice::from_raw_parts(chunk.bytes, chunk.size).to_vec();
            webp::WebPDemuxReleaseChunkIterator(it.as_mut_ptr());
            Some(bytes)
        }
    }
}

impl Drop for Demuxer {
    fn drop(&mut self) {
        unsafe { webp::WebPDemuxDelete(self.0.as_ptr()) };
    }
}

/// Composites an animation's frames one after another onto a 32-bit canvas.
pub struct Animation {
    dec: NonNull<webp::WebPAnimDecoder>,
    /// The decoder's own canvas, set by the first `next_frame`.
    canvas: Option<NonNull<u8>>,
    info: webp::WebPAnimInfo,
    last_timestamp: c_int,
    /// Holds the bytes that `dec` points into.
    _data: Arc<[u8]>,
}

// The decoder has no thread affinity; it is only ever used through `&mut`.
unsafe impl Send for Animation {}

impl Animation {
    /// Opens an animation whose canvas is premultiplied BGRA.
    pub fn open_bgra(data: Arc<[u8]>) -> Result<Self, DecodingError> {
        Self::open(data, webp::MODE_bgrA)
    }

    fn open(data: Arc<[u8]>, mode: webp::WEBP_CSP_MODE) -> Result<Self, DecodingError> {
        let raw = webp::WebPData { bytes: data.as_ptr(), size: data.len() };
        let mut opts = MaybeUninit::<webp::WebPAnimDecoderOptions>::zeroed();
        let info = MaybeUninit::<webp::WebPAnimInfo>::zeroed();
        unsafe {
            if webp::WebPAnimDecoderOptionsInitInternal(opts.as_mut_ptr(), webp::WEBP_DEMUX_ABI_VERSION) == 0 {
                return Err(DecodingError::Bitstream("animation options"));
            }
            let opts = opts.assume_init_mut();
            opts.color_mode = mode;
            opts.use_threads = 1;
            let dec = webp::WebPAnimDecoderNewInternal(&raw, opts, webp::WEBP_DEMUX_ABI_VERSION);
            let dec = NonNull::new(dec).ok_or(DecodingError::Bitstream("animation"))?;
            let mut anim = Self { dec, canvas: None, info: info.assume_init(), last_timestamp: 0, _data: data };
            if webp::WebPAnimDecoderGetInfo(dec.as_ptr(), &mut anim.info) == 0 {
                return Err(DecodingError::Bitstream("animation info"));
            }
            Ok(anim)
        }
    }

    pub fn dimensions(&self) -> (u32, u32) {
        (self.info.canvas_width, self.info.canvas_height)
    }

    pub fn num_frames(&self) -> u32 {
        self.info.frame_count
    }

    /// Zero means forever.
    pub fn loop_count(&self) -> u32 {
        self.info.loop_count
    }

    /// Draws the next frame and returns its duration in milliseconds.
    pub fn next_frame(&mut self) -> Result<u32, DecodingError> {
        let mut canvas = ptr::null_mut();
        let mut timestamp = 0;
        unsafe {
            if webp::WebPAnimDecoderHasMoreFrames(self.dec.as_ptr()) == 0 {
                return Err(DecodingError::NoMoreFrames);
            }
            if webp::WebPAnimDecoderGetNext(self.dec.as_ptr(), &mut canvas, &mut timestamp) == 0 {
                return Err(DecodingError::Bitstream("animation frame"));
            }
        }
        self.canvas = NonNull::new(canvas);
        let duration = timestamp.saturating_sub(self.last_timestamp).max(0) as u32;
        self.last_timestamp = timestamp;
        Ok(duration)
    }

    /// The canvas as the last `next_frame` left it; empty before the first one.
    pub fn canvas(&self) -> &[u8] {
        match self.canvas {
            // SAFETY: libwebp allocates the canvas once and frees it with the decoder.
            Some(canvas) => unsafe {
                let len = self.info.canvas_width as usize * self.info.canvas_height as usize * 4;
                std::slice::from_raw_parts(canvas.as_ptr(), len)
            },
            None => &[],
        }
    }

    pub fn rewind(&mut self) {
        unsafe { webp::WebPAnimDecoderReset(self.dec.as_ptr()) };
        self.last_timestamp = 0;
    }
}

impl Drop for Animation {
    fn drop(&mut self) {
        unsafe { webp::WebPAnimDecoderDelete(self.dec.as_ptr()) };
    }
}

pub struct WebPDecoder<R> {
    data: Arc<[u8]>,
    anim: Option<Animation>,
    width: u32,
    height: u32,
    has_alpha: bool,
    animated: bool,
    num_frames: u32,
    loop_count: LoopCount,
    reader: PhantomData<fn() -> R>,
}

impl<R: BufRead + Seek> WebPDecoder<R> {
    pub fn new(mut r: R) -> Result<Self, DecodingError> {
        let mut data = Vec::new();
        r.read_to_end(&mut data)?;
        let data: Arc<[u8]> = data.into();

        let mut features = MaybeUninit::<webp::WebPBitstreamFeatures>::zeroed();
        let features = unsafe {
            if webp::WebPGetFeatures(data.as_ptr(), data.len(), features.as_mut_ptr()) != webp::VP8_STATUS_OK {
                return Err(DecodingError::Bitstream("header"));
            }
            features.assume_init()
        };
        let animated = features.has_animation != 0;
        let (num_frames, loop_count) = if animated {
            let dmux = Demuxer::new(&data).ok_or(DecodingError::Bitstream("animation container"))?;
            let loops = NonZeroU16::new(dmux.feature(webp::WEBP_FF_LOOP_COUNT) as u16);
            (dmux.feature(webp::WEBP_FF_FRAME_COUNT), loops.map_or(LoopCount::Forever, LoopCount::Times))
        } else {
            (0, LoopCount::Times(NonZeroU16::MIN))
        };
        Ok(Self {
            data,
            anim: None,
            width: features.width as u32,
            height: features.height as u32,
            has_alpha: features.has_alpha != 0,
            animated,
            num_frames,
            loop_count,
            reader: PhantomData,
        })
    }

    pub fn dimensions(&self) -> (u32, u32) {
        (self.width, self.height)
    }

    /// Whether pixels are written as RGBA; opaque images are written as RGB.
    pub fn has_alpha(&self) -> bool {
        self.has_alpha
    }

    pub fn is_animated(&self) -> bool {
        self.animated
    }

    /// Zero for still images.
    pub fn num_frames(&self) -> u32 {
        self.num_frames
    }

    pub fn loop_count(&self) -> LoopCount {
        self.loop_count
    }

    /// Always fails: disposed areas stay transparent, as they are without a background color.
    pub fn set_background_color(&mut self, _color: [u8; 4]) -> Result<(), DecodingError> {
        Err(DecodingError::InvalidParameter("background color is not supported"))
    }

    pub fn icc_profile(&mut self) -> Result<Option<Vec<u8>>, DecodingError> {
        Ok(self.metadata(c"ICCP"))
    }

    pub fn exif_metadata(&mut self) -> Result<Option<Vec<u8>>, DecodingError> {
        Ok(self.metadata(c"EXIF"))
    }

    pub fn xmp_metadata(&mut self) -> Result<Option<Vec<u8>>, DecodingError> {
        Ok(self.metadata(c"XMP "))
    }

    fn metadata(&self, fourcc: &CStr) -> Option<Vec<u8>> {
        Demuxer::new(&self.data)?.chunk(fourcc)
    }

    pub fn output_buffer_size(&self) -> Option<usize> {
        let bytes_per_pixel = if self.has_alpha { 4 } else { 3 };
        (self.width as usize).checked_mul(self.height as usize)?.checked_mul(bytes_per_pixel)
    }

    /// Decodes the image, or an animation's first frame, into a buffer of `output_buffer_size()`.
    pub fn read_image(&mut self, buf: &mut [u8]) -> Result<(), DecodingError> {
        if Some(buf.len()) != self.output_buffer_size() {
            return Err(DecodingError::ImageTooLarge);
        }
        if self.animated {
            let mut first = Animation::open(self.data.clone(), webp::MODE_RGBA)?;
            first.next_frame()?;
            return self.copy_canvas(&first, buf);
        }
        let (src, len) = (self.data.as_ptr(), self.data.len());
        let out = unsafe {
            if self.has_alpha {
                webp::WebPDecodeRGBAInto(src, len, buf.as_mut_ptr(), buf.len(), (self.width * 4) as c_int)
            } else {
                webp::WebPDecodeRGBInto(src, len, buf.as_mut_ptr(), buf.len(), (self.width * 3) as c_int)
            }
        };
        if out.is_null() { Err(DecodingError::Bitstream("image")) } else { Ok(()) }
    }

    /// Writes the canvas after the next frame and returns that frame's duration in milliseconds.
    ///
    /// # Panics
    /// If the image is not animated.
    pub fn read_frame(&mut self, buf: &mut [u8]) -> Result<u32, DecodingError> {
        assert!(self.animated);
        if Some(buf.len()) != self.output_buffer_size() {
            return Err(DecodingError::ImageTooLarge);
        }
        let mut anim = match self.anim.take() {
            Some(anim) => anim,
            None => Animation::open(self.data.clone(), webp::MODE_RGBA)?,
        };
        let duration = anim.next_frame();
        if duration.is_ok() {
            self.copy_canvas(&anim, buf)?;
        }
        self.anim = Some(anim);
        duration
    }

    pub fn reset_animation(&mut self) {
        if let Some(anim) = &mut self.anim {
            anim.rewind();
        }
    }

    fn copy_canvas(&self, anim: &Animation, buf: &mut [u8]) -> Result<(), DecodingError> {
        let canvas = anim.canvas();
        if canvas.len() != self.width as usize * self.height as usize * 4 {
            return Err(DecodingError::Bitstream("animation canvas"));
        }
        if self.has_alpha {
            buf.copy_from_slice(canvas);
            return Ok(());
        }
        for (dst, src) in buf.chunks_exact_mut(3).zip(canvas.chunks_exact(4)) {
            dst.copy_from_slice(&src[..3]);
        }
        Ok(())
    }
}
