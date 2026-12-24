//! Accepts and drops JPEG reconstruction data, so that files carrying it still decode to pixels.

#[derive(Debug)]
pub enum Error {
    InvalidData,
    ReconstructionUnavailable,
    ReconstructionDataIncomplete,
    FrameDataIncomplete,
}

impl std::fmt::Display for Error {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("JPEG reconstruction is not supported")
    }
}

impl std::error::Error for Error {}

pub type Result<T> = std::result::Result<T, Error>;

#[derive(Debug)]
pub struct JpegBitstreamData {
    header: JpegBitstreamHeader,
}

impl JpegBitstreamData {
    pub fn try_parse(_data: &[u8]) -> Result<Option<Self>> {
        Ok(Some(Self { header: JpegBitstreamHeader }))
    }

    pub fn feed_bytes(&mut self, _data: &[u8]) -> Result<()> {
        Ok(())
    }

    pub fn finalize(&mut self) -> Result<()> {
        Ok(())
    }

    pub fn header(&self) -> &JpegBitstreamHeader {
        &self.header
    }

    pub fn reconstruct<F, P>(
        &self,
        _frame: &F,
        _icc_profile: &[u8],
        _exif: &[u8],
        _xmp: &[u8],
        _pool: &P,
    ) -> Result<JpegBitstreamReconstructor> {
        Err(Error::ReconstructionUnavailable)
    }
}

#[derive(Debug)]
pub struct JpegBitstreamHeader;

impl JpegBitstreamHeader {
    pub fn expected_icc_len(&self) -> usize {
        0
    }

    pub fn expected_exif_len(&self) -> usize {
        0
    }

    pub fn expected_xmp_len(&self) -> usize {
        0
    }
}

pub enum JpegBitstreamReconstructor {}

impl JpegBitstreamReconstructor {
    pub fn write(self, _writer: impl std::io::Write) -> Result<()> {
        match self {}
    }
}
