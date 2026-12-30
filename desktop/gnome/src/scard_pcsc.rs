//! The card service of this computer: pcsc-lite's `libpcsclite`, found when it
//! is needed, so this program builds and starts without it. Without the
//! library, or without `pcscd`, every call says that there is no service.
//!
//! pcsc-lite is not quite the PC/SC of Windows, which RDP speaks. The
//! differences are translated here. The values are those of its headers
//! `pcsclite.h`, `wintypes.h` and `reader.h`.
//!
//! Nothing here logs or stores what goes to or comes from a card.

// The library is C.
#![allow(unsafe_code)]

use crate::scard::{PcSc, Status};
use ironrdp::rdpdr::pdu::esc::{CardProtocol, CardState, CardStateFlags, ReaderState, ReturnCode};
use libloading::Library;
use std::ffi::{CString, c_char, c_long, c_uchar, c_ulong, c_void};
use std::ptr::{null, null_mut};
use std::sync::OnceLock;
use std::time::Duration;

/// `LONG` and `DWORD` are `long` and `unsigned long` on Linux, not the 32 bits
/// of Windows. A context and a card are a `LONG`.
type Long = c_long;
type Dword = c_ulong;

const SCOPE_SYSTEM: Dword = 2;
/// `MAX_ATR_SIZE`. RDP has room for 36 bytes.
const MAX_ATR: usize = 33;
/// `MAX_BUFFER_SIZE_EXTENDED`: the longest command, answer and control data.
const MAX_EXTENDED: usize = 65_548;
/// `MAX_BUFFER_SIZE`: the longest attribute. The library refuses more room.
const MAX_ATTRIBUTE: usize = 264;
/// Much more than the 16 readers of 128 bytes that pcsc-lite can have.
const MAX_NAMES: usize = 4096;
const MAX_NAME: usize = 256;
const MAX_READERS: usize = 32;

/// `SCARD_PROTOCOL_RAW`. That of RDP is another bit.
const RAW: Dword = 4;
const T0_AND_T1: Dword = 3;

/// Windows' `SCARD_CTL_CODE(f)`: the smart card device type, and `f` in the
/// 12 bits of the function.
const WINDOWS_CONTROL: u32 = 0x0031_0000;
const WINDOWS_FUNCTION: u32 = 0x0000_3ffc;
/// pcsc-lite's `SCARD_CTL_CODE(f)` adds `f` to this.
const LITE_CONTROL: u32 = 0x4200_0000;
/// `CM_IOCTL_GET_FEATURE_REQUEST`, as Windows numbers it.
const GET_FEATURES: u32 = WINDOWS_CONTROL | (3400 << 2);

/// `SCARD_READERSTATE`.
#[repr(C)]
struct LiteReader {
    name: *const c_char,
    user_data: *mut c_void,
    current_state: Dword,
    event_state: Dword,
    atr_length: Dword,
    atr: [c_uchar; MAX_ATR],
}

/// `SCARD_IO_REQUEST`.
#[repr(C)]
struct Pci {
    protocol: c_ulong,
    length: c_ulong,
}

macro_rules! functions {
    ($($field:ident = $symbol:literal: fn($($arg:ty),*);)*) => {
        /// The functions of the library. Tests put their own in.
        #[derive(Clone, Copy)]
        struct Api {
            $($field: unsafe extern "C" fn($($arg),*) -> Long,)*
        }

        impl Api {
            /// # Safety
            /// The library must be pcsc-lite's `libpcsclite.so.1`.
            unsafe fn new(lib: &Library) -> Option<Self> {
                // SAFETY: these are the types that `winscard.h` gives them.
                unsafe {
                    Some(Self {
                        $($field: *lib.get(concat!($symbol, "\0").as_bytes()).ok()?,)*
                    })
                }
            }
        }
    };
}

functions! {
    establish = "SCardEstablishContext": fn(Dword, *const c_void, *const c_void, *mut Long);
    release = "SCardReleaseContext": fn(Long);
    list_readers = "SCardListReaders": fn(Long, *const c_char, *mut c_char, *mut Dword);
    status_change = "SCardGetStatusChange": fn(Long, Dword, *mut LiteReader, Dword);
    connect = "SCardConnect": fn(Long, *const c_char, Dword, Dword, *mut Long, *mut Dword);
    reconnect = "SCardReconnect": fn(Long, Dword, Dword, Dword, *mut Dword);
    disconnect = "SCardDisconnect": fn(Long, Dword);
    begin = "SCardBeginTransaction": fn(Long);
    end = "SCardEndTransaction": fn(Long, Dword);
    status = "SCardStatus": fn(Long, *mut c_char, *mut Dword, *mut Dword, *mut Dword, *mut c_uchar, *mut Dword);
    transmit = "SCardTransmit": fn(Long, *const Pci, *const c_uchar, Dword, *mut Pci, *mut c_uchar, *mut Dword);
    control = "SCardControl": fn(Long, Dword, *const c_void, Dword, *mut c_void, Dword, *mut Dword);
    attribute = "SCardGetAttrib": fn(Long, Dword, *mut c_uchar, *mut Dword);
}

/// The library of this computer, loaded once and never unloaded.
fn system() -> Option<Api> {
    static API: OnceLock<Option<Api>> = OnceLock::new();
    *API.get_or_init(|| load("libpcsclite.so.1"))
}

fn load(name: &str) -> Option<Api> {
    // SAFETY: the system's own library, by its name and in the system's own
    // places. Loading it runs nothing but what every program with it runs.
    let lib = unsafe { Library::new(name) }.ok()?;
    // SAFETY: the name is that of pcsc-lite.
    let api = unsafe { Api::new(&lib) }?;
    // The functions must stay.
    std::mem::forget(lib);
    Some(api)
}

/// pcsc-lite, as the card service of [`crate::scard::Cards`].
pub struct PcscLite(Option<Api>);

impl PcscLite {
    pub fn new() -> Self {
        Self(system())
    }
}

impl PcscLite {
    fn api(&self) -> Result<&Api, ReturnCode> {
        self.0.as_ref().ok_or(ReturnCode::NoService)
    }
}

impl PcSc for PcscLite {
    fn establish(&self) -> Result<usize, ReturnCode> {
        let api = self.api()?;
        let mut context = 0;
        // SAFETY: the two reserved pointers are null, and there is room for the context.
        check(unsafe { (api.establish)(SCOPE_SYSTEM, null(), null(), &mut context) })?;
        Ok(context as usize)
    }

    fn release(&self, context: usize) {
        if let Ok(api) = self.api() {
            // SAFETY: it takes a number, and checks it.
            unsafe { (api.release)(context as Long) };
        }
    }

    fn list_readers(&self, context: usize) -> Result<Vec<String>, ReturnCode> {
        let api = self.api()?;
        let context = context as Long;
        let mut length = 0;
        // SAFETY: without a buffer it only writes the length.
        check(unsafe { (api.list_readers)(context, null(), null_mut(), &mut length) })?;
        let mut names = vec![0_u8; bounded(length, MAX_NAMES)?];
        // SAFETY: the buffer has the `length` bytes that the call is told of.
        check(unsafe { (api.list_readers)(context, null(), names.as_mut_ptr().cast(), &mut length) })?;
        names.truncate(bounded(length, names.len())?);
        Ok(names
            .split(|b| *b == 0)
            .take_while(|n| !n.is_empty())
            .map(|n| String::from_utf8_lossy(n).into_owned())
            .collect())
    }

    fn status_change(
        &self,
        context: usize,
        timeout: Duration,
        readers: &mut [ReaderState],
    ) -> Result<(), ReturnCode> {
        let api = self.api()?;
        if readers.len() > MAX_READERS {
            return Err(ReturnCode::InvalidValue);
        }
        let names = readers
            .iter()
            .map(|r| name(&r.reader))
            .collect::<Result<Vec<_>, _>>()?;
        let mut states: Vec<_> = readers
            .iter()
            .zip(&names)
            .map(|(r, name)| {
                let common = &r.common;
                let mut atr = [0; MAX_ATR];
                atr.copy_from_slice(&common.atr[..MAX_ATR]);
                LiteReader {
                    name: name.as_ptr(),
                    user_data: null_mut(),
                    current_state: Dword::from(common.current_state.bits()),
                    event_state: Dword::from(common.event_state.bits()),
                    atr_length: Dword::from(common.atr_length).min(MAX_ATR as Dword),
                    atr,
                }
            })
            .collect();
        // The longest number of milliseconds is "for ever".
        let timeout = timeout.as_millis().min(u128::from(u32::MAX - 1)) as Dword;
        // SAFETY: that many states, whose names live until the call ends.
        let result = check(unsafe {
            (api.status_change)(
                context as Long,
                timeout,
                states.as_mut_ptr(),
                states.len() as Dword,
            )
        });
        // A wait that timed out has said what the readers have, too.
        if matches!(result, Ok(()) | Err(ReturnCode::Timeout)) {
            for (reader, state) in readers.iter_mut().zip(&states) {
                let length = bounded(state.atr_length, MAX_ATR)?;
                let common = &mut reader.common;
                // The same bits, and the count of events in the upper half.
                common.event_state = CardStateFlags::from_bits_retain(state.event_state as u32);
                common.atr_length = length as u32;
                common.atr = [0; 36];
                common.atr[..length].copy_from_slice(&state.atr[..length]);
            }
        }
        result
    }

    fn connect(
        &self,
        context: usize,
        reader: &str,
        share: u32,
        protocols: CardProtocol,
    ) -> Result<(usize, CardProtocol), ReturnCode> {
        let api = self.api()?;
        let reader = name(reader)?;
        let (mut card, mut protocol) = (0, 0);
        // SAFETY: a name that ends with a zero, and room for both answers.
        check(unsafe {
            (api.connect)(
                context as Long,
                reader.as_ptr(),
                Dword::from(share),
                lite_protocols(&protocols),
                &mut card,
                &mut protocol,
            )
        })?;
        Ok((card as usize, rdp_protocol(protocol)))
    }

    fn reconnect(
        &self,
        card: usize,
        share: u32,
        protocols: CardProtocol,
        initialization: u32,
    ) -> Result<CardProtocol, ReturnCode> {
        let api = self.api()?;
        let mut protocol = 0;
        // SAFETY: there is room for the protocol.
        check(unsafe {
            (api.reconnect)(
                card as Long,
                Dword::from(share),
                lite_protocols(&protocols),
                Dword::from(initialization),
                &mut protocol,
            )
        })?;
        Ok(rdp_protocol(protocol))
    }

    fn disconnect(&self, card: usize, disposition: u32) -> Result<(), ReturnCode> {
        let api = self.api()?;
        // SAFETY: it takes numbers, and checks them.
        check(unsafe { (api.disconnect)(card as Long, Dword::from(disposition)) })
    }

    fn begin(&self, card: usize) -> Result<(), ReturnCode> {
        let api = self.api()?;
        // SAFETY: it takes a number, and checks it.
        check(unsafe { (api.begin)(card as Long) })
    }

    fn end(&self, card: usize, disposition: u32) -> Result<(), ReturnCode> {
        let api = self.api()?;
        // SAFETY: it takes numbers, and checks them.
        check(unsafe { (api.end)(card as Long, Dword::from(disposition)) })
    }

    fn status(&self, card: usize) -> Result<Status, ReturnCode> {
        let api = self.api()?;
        let mut reader = [0_u8; MAX_NAME];
        let mut atr = [0; MAX_ATR];
        let (mut reader_length, mut atr_length) = (MAX_NAME as Dword, MAX_ATR as Dword);
        let (mut state, mut protocol) = (0, 0);
        // SAFETY: each buffer has the length that the call is told of.
        check(unsafe {
            (api.status)(
                card as Long,
                reader.as_mut_ptr().cast(),
                &mut reader_length,
                &mut state,
                &mut protocol,
                atr.as_mut_ptr(),
                &mut atr_length,
            )
        })?;
        let reader = &reader[..bounded(reader_length, MAX_NAME)?];
        let reader = reader.split(|b| *b == 0).next().unwrap_or_default();
        Ok(Status {
            reader: String::from_utf8_lossy(reader).into_owned(),
            state: card_state(state),
            protocol: rdp_protocol(protocol),
            atr: atr[..bounded(atr_length, MAX_ATR)?].to_vec(),
        })
    }

    fn transmit(&self, card: usize, protocol: CardProtocol, apdu: &[u8]) -> Result<Vec<u8>, ReturnCode> {
        let api = self.api()?;
        let protocol = match lite_protocols(&protocol) {
            p @ (1 | 2 | RAW) => p,
            _ => return Err(ReturnCode::ProtoMismatch),
        };
        if apdu.len() > MAX_EXTENDED {
            return Err(ReturnCode::InvalidParameter);
        }
        // The library's own `g_rgSCardT0Pci` and the others hold just this.
        let pci = Pci {
            protocol,
            length: size_of::<Pci>() as c_ulong,
        };
        let mut answer = vec![0; MAX_EXTENDED];
        let mut length = MAX_EXTENDED as Dword;
        // SAFETY: the command and the room for the answer have these lengths.
        check(unsafe {
            (api.transmit)(
                card as Long,
                &pci,
                apdu.as_ptr(),
                apdu.len() as Dword,
                null_mut(),
                answer.as_mut_ptr(),
                &mut length,
            )
        })?;
        answer.truncate(bounded(length, MAX_EXTENDED)?);
        Ok(answer)
    }

    fn control(&self, card: usize, code: u32, input: &[u8]) -> Result<Vec<u8>, ReturnCode> {
        let api = self.api()?;
        if input.len() > MAX_EXTENDED {
            return Err(ReturnCode::InvalidParameter);
        }
        let mut output = vec![0_u8; MAX_EXTENDED];
        let mut length = 0;
        // SAFETY: the input and the room for the output have these lengths.
        check(unsafe {
            (api.control)(
                card as Long,
                Dword::from(lite_control(code)),
                input.as_ptr().cast(),
                input.len() as Dword,
                output.as_mut_ptr().cast(),
                MAX_EXTENDED as Dword,
                &mut length,
            )
        })?;
        output.truncate(bounded(length, MAX_EXTENDED)?);
        if code == GET_FEATURES {
            windows_features(&mut output);
        }
        Ok(output)
    }

    fn attribute(&self, card: usize, id: u32) -> Result<Vec<u8>, ReturnCode> {
        let api = self.api()?;
        // The numbers of the attributes are the same.
        let mut attribute = vec![0; MAX_ATTRIBUTE];
        let mut length = MAX_ATTRIBUTE as Dword;
        // SAFETY: the buffer has the length that the call is told of.
        check(unsafe {
            (api.attribute)(card as Long, Dword::from(id), attribute.as_mut_ptr(), &mut length)
        })?;
        attribute.truncate(bounded(length, MAX_ATTRIBUTE)?);
        Ok(attribute)
    }
}

/// The error numbers are those of Windows, but for one: pcsc-lite's
/// "unsupported feature" has the number of "unexpected".
fn check(result: Long) -> Result<(), ReturnCode> {
    use ReturnCode::*;
    // A `LONG` of 64 bits holds the 32 bits of the number.
    let number = result as u32;
    if number == u32::from(Success) {
        return Ok(());
    }
    if number == u32::from(Unexpected) {
        return Err(UnsupportedFeature);
    }
    let known = [
        InternalError,
        Cancelled,
        InvalidHandle,
        InvalidParameter,
        InvalidTarget,
        NoMemory,
        WaitedTooLong,
        InsufficientBuffer,
        UnknownReader,
        Timeout,
        SharingViolation,
        NoSmartcard,
        UnknownCard,
        CantDispose,
        ProtoMismatch,
        NotReady,
        InvalidValue,
        SystemCancelled,
        CommError,
        UnknownError,
        InvalidAtr,
        NotTransacted,
        ReaderUnavailable,
        Shutdown,
        PciTooSmall,
        ReaderUnsupported,
        DuplicateReader,
        CardUnsupported,
        NoService,
        ServiceStopped,
        IccInstallation,
        IccCreateorder,
        UnsupportedFeature,
        DirNotFound,
        FileNotFound,
        NoDir,
        NoFile,
        NoAccess,
        WriteTooMany,
        BadSeek,
        InvalidChv,
        UnknownResMsg,
        NoSuchCertificate,
        CertificateUnavailable,
        NoReadersAvailable,
        CommDataLost,
        NoKeyContainer,
        ServerTooBusy,
        UnsupportedCard,
        UnresponsiveCard,
        UnpoweredCard,
        ResetCard,
        RemovedCard,
        SecurityViolation,
        WrongChv,
        ChvBlocked,
        Eof,
        CancelledByUser,
        CardNotAuthenticated,
    ];
    Err(known
        .into_iter()
        .find(|&k| u32::from(k) == number)
        .unwrap_or(UnknownError))
}

/// A length that the library says, which must fit in the room that there was.
fn bounded(length: Dword, most: usize) -> Result<usize, ReturnCode> {
    usize::try_from(length)
        .ok()
        .filter(|&l| l <= most)
        .ok_or(ReturnCode::InternalError)
}

fn name(reader: &str) -> Result<CString, ReturnCode> {
    CString::new(reader).map_err(|_| ReturnCode::UnknownReader)
}

fn lite_protocols(protocols: &CardProtocol) -> Dword {
    let mut lite = Dword::from(protocols.bits()) & T0_AND_T1;
    if protocols.contains(CardProtocol::SCARD_PROTOCOL_RAW) {
        lite |= RAW;
    }
    // "The default parameters", which pcsc-lite cannot be asked for. Alone, it
    // is any protocol.
    if lite == 0 && protocols.contains(CardProtocol::SCARD_PROTOCOL_DEFAULT) {
        lite = T0_AND_T1;
    }
    lite
}

fn rdp_protocol(lite: Dword) -> CardProtocol {
    let mut protocol = CardProtocol::from_bits_retain((lite & T0_AND_T1) as u32);
    if lite & RAW != 0 {
        protocol |= CardProtocol::SCARD_PROTOCOL_RAW;
    }
    protocol
}

/// pcsc-lite has a bit for each thing that is true of a card, and Windows says
/// the one that is furthest on.
fn card_state(bits: Dword) -> CardState {
    [
        (0x40, CardState::SpecificMode),
        (0x20, CardState::Negotiable),
        (0x10, CardState::Powered),
        (0x08, CardState::Swallowed),
        (0x04, CardState::Present),
        (0x02, CardState::Absent),
    ]
    .into_iter()
    .find(|(bit, _)| bits & bit != 0)
    .map_or(CardState::Unknown, |(_, state)| state)
}

/// A code of Windows' smart card device, as pcsc-lite numbers it. Any other
/// code is one that a driver gave, and stays.
fn lite_control(code: u32) -> u32 {
    if code & !WINDOWS_FUNCTION == WINDOWS_CONTROL {
        LITE_CONTROL + ((code & WINDOWS_FUNCTION) >> 2)
    } else {
        code
    }
}

/// The answer to [`GET_FEATURES`] is a list of a tag, a length and, in big
/// endian, the code of a feature. A code that Windows can number gets that
/// number, which [`lite_control`] turns back. The others, as those of PIN pads
/// in the CCID driver, have too large a function and stay.
fn windows_features(list: &mut [u8]) {
    let mut rest = list;
    while let [_, length, after @ ..] = rest {
        let length = usize::from(*length);
        let Some((value, next)) = after.split_at_mut_checked(length) else {
            return;
        };
        if let Ok(code) = <&mut [u8; 4]>::try_from(value) {
            let function = u32::from_be_bytes(*code).wrapping_sub(LITE_CONTROL);
            if function <= WINDOWS_FUNCTION >> 2 {
                *code = (WINDOWS_CONTROL | (function << 2)).to_be_bytes();
            }
        }
        rest = next;
    }
}

#[cfg(test)]
#[path = "scard_pcsc_tests.rs"]
mod tests;
