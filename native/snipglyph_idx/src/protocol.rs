//! Compact little-endian binary wire protocol shared 1:1 with Go
//! (`internal/filesearch/protocol.go`) over Named Pipe `\\.\pipe\SnipGlyphIdx_v1`.

use std::io::{self, Read, Write};

pub const PIPE_NAME: &str = r"\\.\pipe\SnipGlyphIdx_v1";

pub const HEADER_SIZE: usize = 16;
pub const MAX_REQ_BYTES: usize = 64 * 1024;
pub const MAX_RESP_BYTES: usize = 8 * 1024 * 1024;

pub const MSG_SEARCH_REQ: u16 = 0x0001;
pub const MSG_SEARCH_RESP: u16 = 0x0002;
pub const MSG_SEARCH_CANCEL: u16 = 0x0003;
pub const MSG_STATUS_REQ: u16 = 0x0004;
pub const MSG_STATUS_RESP: u16 = 0x0005;
pub const MSG_RESCAN_REQ: u16 = 0x0006;
pub const MSG_PING: u16 = 0x0007;
pub const MSG_PONG: u16 = 0x0008;
pub const MSG_ERROR: u16 = 0x00FF;

#[repr(u8)]
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum SyncState {
    Building = 0,
    CatchingUp = 1,
    InSync = 2,
    Degraded = 3,
}

impl SyncState {
    pub fn from_u8(v: u8) -> Self {
        match v {
            0 => Self::Building,
            1 => Self::CatchingUp,
            2 => Self::InSync,
            _ => Self::Degraded,
        }
    }
}

#[repr(u8)]
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum SortField {
    Relevance = 0,
    Name = 1,
    Path = 2,
    Size = 3,
    Mtime = 4,
}

impl SortField {
    pub fn from_u8(v: u8) -> Self {
        match v {
            1 => Self::Name,
            2 => Self::Path,
            3 => Self::Size,
            4 => Self::Mtime,
            _ => Self::Relevance,
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct FrameHeader {
    pub len: u32,
    pub msg_type: u16,
    pub flags: u16,
    pub req_id: u64,
}

impl FrameHeader {
    pub fn encode(&self) -> [u8; HEADER_SIZE] {
        let mut buf = [0u8; HEADER_SIZE];
        buf[0..4].copy_from_slice(&self.len.to_le_bytes());
        buf[4..6].copy_from_slice(&self.msg_type.to_le_bytes());
        buf[6..8].copy_from_slice(&self.flags.to_le_bytes());
        buf[8..16].copy_from_slice(&self.req_id.to_le_bytes());
        buf
    }

    pub fn decode(buf: &[u8; HEADER_SIZE]) -> Self {
        Self {
            len: u32::from_le_bytes([buf[0], buf[1], buf[2], buf[3]]),
            msg_type: u16::from_le_bytes([buf[4], buf[5]]),
            flags: u16::from_le_bytes([buf[6], buf[7]]),
            req_id: u64::from_le_bytes([
                buf[8], buf[9], buf[10], buf[11], buf[12], buf[13], buf[14], buf[15],
            ]),
        }
    }
}

pub fn read_frame<R: Read>(r: &mut R, max_payload: usize) -> io::Result<(FrameHeader, Vec<u8>)> {
    let mut hbuf = [0u8; HEADER_SIZE];
    r.read_exact(&mut hbuf)?;
    let hdr = FrameHeader::decode(&hbuf);
    if hdr.len as usize > max_payload {
        return Err(io::Error::new(
            io::ErrorKind::InvalidData,
            format!("frame payload {} exceeds cap {}", hdr.len, max_payload),
        ));
    }
    let mut payload = vec![0u8; hdr.len as usize];
    if !payload.is_empty() {
        r.read_exact(&mut payload)?;
    }
    Ok((hdr, payload))
}

pub fn write_frame<W: Write>(
    w: &mut W,
    msg_type: u16,
    flags: u16,
    req_id: u64,
    payload: &[u8],
) -> io::Result<()> {
    let hdr = FrameHeader {
        len: payload.len() as u32,
        msg_type,
        flags,
        req_id,
    };
    let hbytes = hdr.encode();
    if payload.is_empty() {
        w.write_all(&hbytes)?;
    } else {
        let mut frame = Vec::with_capacity(hbytes.len() + payload.len());
        frame.extend_from_slice(&hbytes);
        frame.extend_from_slice(payload);
        w.write_all(&frame)?;
    }
    w.flush()
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SearchReq {
    pub query: String,
    pub sort_field: SortField,
    pub sort_asc: bool,
    pub offset: u32,
    pub limit: u32,
    pub volume_mask: u32, // bit 0 = 'A', bit 2 = 'C', 0 = all volumes
}

impl SearchReq {
    pub fn encode(&self) -> Vec<u8> {
        let qb = self.query.as_bytes();
        let mut out = Vec::with_capacity(18 + qb.len());
        out.push(self.sort_field as u8);
        out.push(u8::from(self.sort_asc));
        out.extend_from_slice(&self.offset.to_le_bytes());
        out.extend_from_slice(&self.limit.to_le_bytes());
        out.extend_from_slice(&self.volume_mask.to_le_bytes());
        out.extend_from_slice(&(qb.len() as u32).to_le_bytes());
        out.extend_from_slice(qb);
        out
    }

    pub fn decode(data: &[u8]) -> io::Result<Self> {
        if data.len() < 18 {
            return Err(io::Error::new(io::ErrorKind::InvalidData, "SearchReq truncated"));
        }
        let sort_field = SortField::from_u8(data[0]);
        let sort_asc = data[1] != 0;
        let offset = u32::from_le_bytes(data[2..6].try_into().unwrap());
        let limit = u32::from_le_bytes(data[6..10].try_into().unwrap()).min(2000);
        let volume_mask = u32::from_le_bytes(data[10..14].try_into().unwrap());
        let qlen = u32::from_le_bytes(data[14..18].try_into().unwrap()) as usize;
        if 18 + qlen > data.len() {
            return Err(io::Error::new(io::ErrorKind::InvalidData, "SearchReq query truncated"));
        }
        let query = String::from_utf8(data[18..18 + qlen].to_vec())
            .map_err(|e| io::Error::new(io::ErrorKind::InvalidData, e))?;
        Ok(Self {
            query,
            sort_field,
            sort_asc,
            offset,
            limit,
            volume_mask,
        })
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SearchHit {
    pub flags: u8, // bit0 = is_dir, bit1 = hidden, bit2 = system
    pub volume: u8,
    pub size: u64,
    pub mtime: u32,
    pub score: u32,
    pub name: String,
    pub dir_path: String,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SearchResp {
    pub total_hits: u32,
    pub sync_state: SyncState,
    pub elapsed_us: u32,
    pub items: Vec<SearchHit>,
}

impl SearchResp {
    pub fn encode(&self) -> Vec<u8> {
        let mut out = Vec::with_capacity(16 + self.items.len() * 64);
        out.extend_from_slice(&self.total_hits.to_le_bytes());
        out.push(self.sync_state as u8);
        out.extend_from_slice(&[0u8; 3]); // reserved
        out.extend_from_slice(&self.elapsed_us.to_le_bytes());
        out.extend_from_slice(&(self.items.len() as u32).to_le_bytes());
        for it in &self.items {
            let nb = it.name.as_bytes();
            let db = it.dir_path.as_bytes();
            out.push(it.flags);
            out.push(it.volume);
            out.extend_from_slice(&(nb.len().min(u16::MAX as usize) as u16).to_le_bytes());
            out.extend_from_slice(&(db.len().min(u16::MAX as usize) as u16).to_le_bytes());
            out.extend_from_slice(&[0u8; 2]);
            out.extend_from_slice(&it.size.to_le_bytes());
            out.extend_from_slice(&it.mtime.to_le_bytes());
            out.extend_from_slice(&it.score.to_le_bytes());
            out.extend_from_slice(&nb[..nb.len().min(u16::MAX as usize)]);
            out.extend_from_slice(&db[..db.len().min(u16::MAX as usize)]);
        }
        out
    }

    pub fn decode(data: &[u8]) -> io::Result<Self> {
        if data.len() < 16 {
            return Err(io::Error::new(io::ErrorKind::InvalidData, "SearchResp truncated"));
        }
        let total_hits = u32::from_le_bytes(data[0..4].try_into().unwrap());
        let sync_state = SyncState::from_u8(data[4]);
        let elapsed_us = u32::from_le_bytes(data[8..12].try_into().unwrap());
        let count = u32::from_le_bytes(data[12..16].try_into().unwrap()) as usize;
        let mut pos = 16;
        let mut items = Vec::with_capacity(count.min(4096));
        for _ in 0..count {
            if pos + 24 > data.len() {
                return Err(io::Error::new(io::ErrorKind::InvalidData, "SearchHit header truncated"));
            }
            let flags = data[pos];
            let volume = data[pos + 1];
            let nlen = u16::from_le_bytes([data[pos + 2], data[pos + 3]]) as usize;
            let dlen = u16::from_le_bytes([data[pos + 4], data[pos + 5]]) as usize;
            let size = u64::from_le_bytes(data[pos + 8..pos + 16].try_into().unwrap());
            let mtime = u32::from_le_bytes(data[pos + 16..pos + 20].try_into().unwrap());
            let score = u32::from_le_bytes(data[pos + 20..pos + 24].try_into().unwrap());
            pos += 24;
            if pos + nlen + dlen > data.len() {
                return Err(io::Error::new(io::ErrorKind::InvalidData, "SearchHit strings truncated"));
            }
            let name = String::from_utf8_lossy(&data[pos..pos + nlen]).into_owned();
            pos += nlen;
            let dir_path = String::from_utf8_lossy(&data[pos..pos + dlen]).into_owned();
            pos += dlen;
            items.push(SearchHit {
                flags,
                volume,
                size,
                mtime,
                score,
                name,
                dir_path,
            });
        }
        Ok(Self {
            total_hits,
            sync_state,
            elapsed_us,
            items,
        })
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct VolumeStatus {
    pub letter: u8,
    pub sync_state: SyncState,
    pub entries: u32,
    pub unique_names: u32,
    pub delta_count: u32,
    pub generation: u64,
    pub last_usn: i64,
    pub snap_bytes: u64,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct StatusResp {
    pub sync_state: SyncState,
    pub total_entries: u64,
    pub boot_ready_ms: u32,
    pub volumes: Vec<VolumeStatus>,
}

impl StatusResp {
    pub fn encode(&self) -> Vec<u8> {
        let mut out = Vec::with_capacity(20 + self.volumes.len() * 40);
        out.push(self.sync_state as u8);
        out.extend_from_slice(&[0u8; 3]);
        out.extend_from_slice(&self.boot_ready_ms.to_le_bytes());
        out.extend_from_slice(&self.total_entries.to_le_bytes());
        out.extend_from_slice(&(self.volumes.len() as u32).to_le_bytes());
        for v in &self.volumes {
            out.push(v.letter);
            out.push(v.sync_state as u8);
            out.extend_from_slice(&[0u8; 2]);
            out.extend_from_slice(&v.entries.to_le_bytes());
            out.extend_from_slice(&v.unique_names.to_le_bytes());
            out.extend_from_slice(&v.delta_count.to_le_bytes());
            out.extend_from_slice(&v.generation.to_le_bytes());
            out.extend_from_slice(&v.last_usn.to_le_bytes());
            out.extend_from_slice(&v.snap_bytes.to_le_bytes());
        }
        out
    }

    pub fn decode(data: &[u8]) -> io::Result<Self> {
        if data.len() < 20 {
            return Err(io::Error::new(io::ErrorKind::InvalidData, "StatusResp truncated"));
        }
        let sync_state = SyncState::from_u8(data[0]);
        let boot_ready_ms = u32::from_le_bytes(data[4..8].try_into().unwrap());
        let total_entries = u64::from_le_bytes(data[8..16].try_into().unwrap());
        let count = u32::from_le_bytes(data[16..20].try_into().unwrap()) as usize;
        let mut pos = 20;
        let mut volumes = Vec::with_capacity(count.min(64));
        for _ in 0..count {
            if pos + 40 > data.len() {
                return Err(io::Error::new(io::ErrorKind::InvalidData, "VolumeStatus truncated"));
            }
            volumes.push(VolumeStatus {
                letter: data[pos],
                sync_state: SyncState::from_u8(data[pos + 1]),
                entries: u32::from_le_bytes(data[pos + 4..pos + 8].try_into().unwrap()),
                unique_names: u32::from_le_bytes(data[pos + 8..pos + 12].try_into().unwrap()),
                delta_count: u32::from_le_bytes(data[pos + 12..pos + 16].try_into().unwrap()),
                generation: u64::from_le_bytes(data[pos + 16..pos + 24].try_into().unwrap()),
                last_usn: i64::from_le_bytes(data[pos + 24..pos + 32].try_into().unwrap()),
                snap_bytes: u64::from_le_bytes(data[pos + 32..pos + 40].try_into().unwrap()),
            });
            pos += 40;
        }
        Ok(Self {
            sync_state,
            total_entries,
            boot_ready_ms,
            volumes,
        })
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::io::Cursor;

    #[test]
    fn roundtrip_search_req_and_resp() {
        let req = SearchReq {
            query: "ext:rs;go kernel32".into(),
            sort_field: SortField::Mtime,
            sort_asc: false,
            offset: 10,
            limit: 100,
            volume_mask: 1 << 2,
        };
        let mut buf = Vec::new();
        write_frame(&mut buf, MSG_SEARCH_REQ, 0, 42, &req.encode()).unwrap();
        let (hdr, payload) = read_frame(&mut Cursor::new(&buf), MAX_REQ_BYTES).unwrap();
        assert_eq!(hdr.msg_type, MSG_SEARCH_REQ);
        assert_eq!(hdr.req_id, 42);
        assert_eq!(SearchReq::decode(&payload).unwrap(), req);

        let resp = SearchResp {
            total_hits: 321,
            sync_state: SyncState::InSync,
            elapsed_us: 640,
            items: vec![SearchHit {
                flags: 0,
                volume: b'F',
                size: 4096,
                mtime: 1_796_767_274,
                score: 900,
                name: "main.rs".into(),
                dir_path: r"F:\Project\Golang\SnipGlyph\native\snipglyph_idx\src".into(),
            }],
        };
        let mut rbuf = Vec::new();
        write_frame(&mut rbuf, MSG_SEARCH_RESP, 0, 42, &resp.encode()).unwrap();
        let (rhdr, rpay) = read_frame(&mut Cursor::new(&rbuf), MAX_RESP_BYTES).unwrap();
        assert_eq!(rhdr.msg_type, MSG_SEARCH_RESP);
        assert_eq!(SearchResp::decode(&rpay).unwrap(), resp);
    }

    #[test]
    fn roundtrip_status_resp() {
        let st = StatusResp {
            sync_state: SyncState::CatchingUp,
            total_entries: 4_000_000,
            boot_ready_ms: 42,
            volumes: vec![VolumeStatus {
                letter: b'C',
                sync_state: SyncState::InSync,
                entries: 1_200_000,
                unique_names: 350_000,
                delta_count: 17,
                generation: 5,
                last_usn: 987_654_321,
                snap_bytes: 64_000_000,
            }],
        };
        assert_eq!(StatusResp::decode(&st.encode()).unwrap(), st);
    }
}
