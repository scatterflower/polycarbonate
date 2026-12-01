//! What the engine and every device backend (CoreAudio, WASAPI) agree on.

/// How samples are laid out in the buffers a device hands over to be filled. A mixable
/// stream is Float32; a device held exclusively usually switches to its
/// integer wire format ("integer mode"), which the IOProc then writes directly.
#[derive(Clone, Copy, Debug, PartialEq)]
#[repr(u32)]
pub enum SampleKind {
    F32 = 0,
    I16 = 1,
    I24Packed = 2,
    I24Low = 3,
    I24High = 4,
    I32 = 5,
}

impl SampleKind {
    pub fn from_u32(v: u32) -> SampleKind {
        match v {
            1 => Self::I16,
            2 => Self::I24Packed,
            3 => Self::I24Low,
            4 => Self::I24High,
            5 => Self::I32,
            _ => Self::F32,
        }
    }
    pub fn bytes(self) -> usize {
        match self {
            Self::I16 => 2,
            Self::I24Packed => 3,
            _ => 4,
        }
    }
    pub fn is_integer(self) -> bool {
        self != Self::F32
    }
    /// Bits of precision the format carries exactly.
    pub fn exact_bits(self) -> u32 {
        match self {
            Self::I16 => 16,
            Self::I32 => 32,
            _ => 24,
        }
    }
}

#[derive(Clone, Debug, serde::Serialize)]
pub struct DeviceInfo {
    pub uid: String,
    pub name: String,
    pub transport: String,
    pub channels: u32,
    pub rates: Vec<u32>,
    pub max_bits: u32,
    pub bit_depths: Vec<u32>, // integer wire depths the device offers
    pub is_default: bool,
}
