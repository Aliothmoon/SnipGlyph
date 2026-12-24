use std::io::{Result, Write};

/// Accepts compressed data and writes nothing to the inner writer.
pub struct DecompressorWriter<W> {
    inner: W,
}

impl<W: Write> DecompressorWriter<W> {
    pub fn new(inner: W, _buffer_size: usize) -> Self {
        Self { inner }
    }

    pub fn get_ref(&self) -> &W {
        &self.inner
    }

    pub fn close(&mut self) -> Result<()> {
        Ok(())
    }

    pub fn into_inner(self) -> std::result::Result<W, W> {
        Ok(self.inner)
    }
}

impl<W: Write> Write for DecompressorWriter<W> {
    fn write(&mut self, data: &[u8]) -> Result<usize> {
        Ok(data.len())
    }

    fn flush(&mut self) -> Result<()> {
        Ok(())
    }
}
