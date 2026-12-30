//! A fake `libpcsclite`, in place of the functions of the real one.

use super::*;
use crate::scard::Cards;
use ironrdp::rdpdr::RdpdrBackend;
use ironrdp::rdpdr::pdu::efs::{DeviceControlRequest, DeviceIoRequest, MajorFunction, MinorFunction};
use ironrdp::rdpdr::pdu::esc::*;
use std::ffi::CStr;
use std::sync::{Mutex, MutexGuard};
use std::time::Instant;

const CONTEXT: Long = 0x0012_3456_789a;
const CARD: Long = -7;

/// What the fake library was told, and what it says.
#[derive(Default)]
struct Fake {
    told: Vec<String>,
    /// What every function returns.
    result: Long,
    /// The bytes of the next answer.
    answer: Vec<u8>,
    /// The length that it says the answer has, if not the true one.
    length: Option<Dword>,
    /// The protocol and the state of the card.
    protocol: Dword,
    state: Dword,
}

static FAKE: Mutex<Option<Fake>> = Mutex::new(None);
/// The fake is one for all tests, so they take turns.
static TURN: Mutex<()> = Mutex::new(());

fn fake<T>(f: impl FnOnce(&mut Fake) -> T) -> T {
    f(FAKE.lock().unwrap().as_mut().unwrap())
}

fn note(what: String) -> Long {
    fake(|f| {
        f.told.push(what);
        f.result
    })
}

fn told() -> Vec<String> {
    fake(|f| std::mem::take(&mut f.told))
}

/// Writes the answer of the fake where the caller has room for it.
///
/// # Safety
/// `out` must have room for `*length` bytes, or be null.
unsafe fn give(out: *mut u8, length: *mut Dword) {
    fake(|f| {
        // SAFETY: as the caller of this function says.
        unsafe {
            if !out.is_null() {
                let n = f.answer.len().min(*length as usize);
                std::ptr::copy_nonoverlapping(f.answer.as_ptr(), out, n);
            }
            *length = f.length.unwrap_or(f.answer.len() as Dword);
        }
    });
}

unsafe extern "C" fn establish(scope: Dword, _: *const c_void, _: *const c_void, out: *mut Long) -> Long {
    // SAFETY: the caller gives room for a context.
    unsafe { *out = CONTEXT };
    note(format!("establish {scope}"))
}

unsafe extern "C" fn release(context: Long) -> Long {
    note(format!("release {context}"))
}

unsafe extern "C" fn list_readers(_: Long, _: *const c_char, out: *mut c_char, length: *mut Dword) -> Long {
    // SAFETY: `out` is null or has room for `*length`.
    unsafe { give(out.cast(), length) };
    note("list".into())
}

unsafe extern "C" fn status_change(_: Long, timeout: Dword, states: *mut LiteReader, count: Dword) -> Long {
    // SAFETY: the caller gives `count` states, with names.
    let states = unsafe { std::slice::from_raw_parts_mut(states, count as usize) };
    for s in states {
        // SAFETY: a name that ends with a zero.
        let name = unsafe { CStr::from_ptr(s.name) }.to_string_lossy().into_owned();
        note(format!(
            "wait {timeout} {name} {} {}",
            s.current_state, s.atr_length
        ));
        fake(|f| {
            s.event_state = f.state;
            s.atr_length = f.length.unwrap_or(f.answer.len() as Dword);
            let n = f.answer.len().min(MAX_ATR);
            s.atr[..n].copy_from_slice(&f.answer[..n]);
        });
    }
    fake(|f| f.result)
}

unsafe extern "C" fn connect(
    context: Long,
    reader: *const c_char,
    share: Dword,
    protocols: Dword,
    card: *mut Long,
    protocol: *mut Dword,
) -> Long {
    // SAFETY: a name that ends with a zero, and room for both answers.
    let reader = unsafe {
        *card = CARD;
        *protocol = fake(|f| f.protocol);
        CStr::from_ptr(reader).to_string_lossy()
    };
    note(format!("connect {context} {reader} {share} {protocols}"))
}

unsafe extern "C" fn reconnect(
    card: Long,
    share: Dword,
    protocols: Dword,
    how: Dword,
    protocol: *mut Dword,
) -> Long {
    // SAFETY: room for the protocol.
    unsafe { *protocol = fake(|f| f.protocol) };
    note(format!("reconnect {card} {share} {protocols} {how}"))
}

unsafe extern "C" fn disconnect(card: Long, disposition: Dword) -> Long {
    note(format!("disconnect {card} {disposition}"))
}

unsafe extern "C" fn begin(card: Long) -> Long {
    note(format!("begin {card}"))
}

unsafe extern "C" fn end(card: Long, disposition: Dword) -> Long {
    note(format!("end {card} {disposition}"))
}

unsafe extern "C" fn status(
    card: Long,
    name: *mut c_char,
    name_length: *mut Dword,
    state: *mut Dword,
    protocol: *mut Dword,
    atr: *mut c_uchar,
    atr_length: *mut Dword,
) -> Long {
    // SAFETY: the caller gives room for all of these, and says how much.
    unsafe {
        let reader = c"Reader";
        std::ptr::copy_nonoverlapping(reader.as_ptr(), name, reader.count_bytes() + 1);
        *name_length = reader.count_bytes() as Dword + 1;
        *state = fake(|f| f.state);
        *protocol = fake(|f| f.protocol);
        give(atr, atr_length);
    }
    note(format!("status {card}"))
}

unsafe extern "C" fn transmit(
    card: Long,
    pci: *const Pci,
    apdu: *const c_uchar,
    length: Dword,
    _: *mut Pci,
    out: *mut c_uchar,
    out_length: *mut Dword,
) -> Long {
    // SAFETY: the caller gives a PCI, a command and room for the answer.
    let (protocol, size) = unsafe {
        give(out, out_length);
        ((*pci).protocol, (*pci).length)
    };
    let _ = apdu;
    note(format!("transmit {card} {protocol} {size} {length}"))
}

unsafe extern "C" fn control(
    card: Long,
    code: Dword,
    _: *const c_void,
    length: Dword,
    out: *mut c_void,
    room: Dword,
    returned: *mut Dword,
) -> Long {
    let mut room = room;
    // SAFETY: `out` has room for `room` bytes.
    unsafe {
        give(out.cast(), &mut room);
        *returned = fake(|f| f.length.unwrap_or(f.answer.len() as Dword));
    }
    note(format!("control {card} {code:#x} {length}"))
}

unsafe extern "C" fn attribute(card: Long, id: Dword, out: *mut c_uchar, length: *mut Dword) -> Long {
    // SAFETY: `out` is null or has room for `*length`.
    let room = unsafe {
        let room = *length;
        give(out, length);
        room
    };
    note(format!("attribute {card} {id} {room}"))
}

const API: Api = Api {
    establish,
    release,
    list_readers,
    status_change,
    connect,
    reconnect,
    disconnect,
    begin,
    end,
    status,
    transmit,
    control,
    attribute,
};

fn start() -> (MutexGuard<'static, ()>, PcscLite) {
    let turn = TURN.lock().unwrap_or_else(|e| e.into_inner());
    *FAKE.lock().unwrap() = Some(Fake {
        protocol: 2,
        ..Fake::default()
    });
    (turn, PcscLite(Some(API)))
}

fn answers(bytes: &[u8]) {
    fake(|f| f.answer = bytes.to_vec());
}

fn says_length(length: usize) {
    fake(|f| f.length = Some(length as Dword));
}

fn returns(code: u32) {
    fake(|f| f.result = code as Long);
}

fn code(c: u32) -> Result<(), ReturnCode> {
    let (_turn, pcsc) = start();
    returns(c);
    pcsc.begin(1)
}

#[test]
fn contexts_and_cards_keep_their_long_numbers() {
    let (_turn, pcsc) = start();
    let context = pcsc.establish().unwrap();
    let (card, protocol) = pcsc
        .connect(context, "Reader", 2, CardProtocol::SCARD_PROTOCOL_TX)
        .unwrap();
    assert_eq!(protocol, CardProtocol::SCARD_PROTOCOL_T1);
    pcsc.begin(card).unwrap();
    pcsc.end(card, 1).unwrap();
    pcsc.disconnect(card, 2).unwrap();
    pcsc.release(context);
    assert_eq!(
        told(),
        [
            "establish 2".to_string(),
            format!("connect {CONTEXT} Reader 2 3"),
            format!("begin {CARD}"),
            format!("end {CARD} 1"),
            format!("disconnect {CARD} 2"),
            format!("release {CONTEXT}"),
        ]
    );
}

#[test]
fn the_structures_are_those_of_linux() {
    if cfg!(target_pointer_width = "64") {
        assert_eq!(size_of::<Dword>(), 8);
        assert_eq!(std::mem::offset_of!(LiteReader, atr), 40);
        assert_eq!(size_of::<LiteReader>(), 80);
    }
}

#[test]
fn raw_has_another_bit_and_default_is_not_one() {
    let (_turn, pcsc) = start();
    fake(|f| f.protocol = 4);
    for (rdp, lite) in [
        (CardProtocol::SCARD_PROTOCOL_UNDEFINED, 0),
        (CardProtocol::SCARD_PROTOCOL_T0, 1),
        (CardProtocol::SCARD_PROTOCOL_RAW, 4),
        (CardProtocol::SCARD_PROTOCOL_DEFAULT, 3),
        (
            CardProtocol::SCARD_PROTOCOL_DEFAULT | CardProtocol::SCARD_PROTOCOL_T1,
            2,
        ),
    ] {
        let protocol = pcsc.reconnect(1, 2, rdp, 1).unwrap();
        assert_eq!(protocol, CardProtocol::SCARD_PROTOCOL_RAW);
        assert_eq!(told(), [format!("reconnect 1 2 {lite} 1")]);
    }
}

#[test]
fn the_state_bits_of_a_card_become_one_value() {
    let (_turn, pcsc) = start();
    answers(&[0x3b, 0]);
    for (bits, state) in [
        (0x01, CardState::Unknown),
        (0x02, CardState::Absent),
        (0x04, CardState::Present),
        (0x0c, CardState::Swallowed),
        (0x14, CardState::Powered),
        (0x34, CardState::Negotiable),
        // The library counts events in the upper half.
        (0x0005_0054, CardState::SpecificMode),
    ] {
        fake(|f| f.state = bits);
        let status = pcsc.status(1).unwrap();
        assert_eq!(status.state, state, "{bits:#x}");
        assert_eq!(status.reader, "Reader");
        assert_eq!(status.atr, [0x3b, 0]);
        assert_eq!(status.protocol, CardProtocol::SCARD_PROTOCOL_T1);
    }
}

#[test]
fn control_codes_are_numbered_as_pcsc_lite_does() {
    let (_turn, pcsc) = start();
    // SCARD_CTL_CODE(3400) and (3500) of Windows, and a code of another device.
    for (windows, lite) in [
        (0x0031_3520, "0x42000d48"),
        (0x0031_36b0, "0x42000dac"),
        (0x4233_0006, "0x42330006"),
    ] {
        pcsc.control(1, windows, &[0; 3]).unwrap();
        assert_eq!(told(), [format!("control 1 {lite} 3")]);
    }
}

#[test]
fn the_codes_of_the_features_can_be_sent_again() {
    let (_turn, pcsc) = start();
    // A PIN pad feature of the CCID driver, and its escape command.
    answers(&[0x06, 4, 0x42, 0x33, 0, 0x06, 0x13, 4, 0x42, 0, 0, 0x01]);
    let features = pcsc.control(1, GET_FEATURES, &[]).unwrap();
    // The first does not fit in a code of Windows, and passes as it is.
    assert_eq!(
        features,
        [0x06, 4, 0x42, 0x33, 0, 0x06, 0x13, 4, 0, 0x31, 0, 0x04]
    );
    told();
    answers(&[]);
    for value in features.chunks(6) {
        pcsc.control(1, u32::from_be_bytes(value[2..].try_into().unwrap()), &[])
            .unwrap();
    }
    assert_eq!(told(), ["control 1 0x42330006 0", "control 1 0x42000001 0"]);
    // A list that is cut off is left as it is.
    answers(&[0x06, 4, 0x42, 0]);
    assert_eq!(pcsc.control(1, GET_FEATURES, &[]).unwrap(), [0x06, 4, 0x42, 0]);
}

#[test]
fn error_numbers_are_those_of_windows() {
    assert_eq!(code(0), Ok(()));
    assert_eq!(code(0x8010_0009), Err(ReturnCode::UnknownReader));
    assert_eq!(code(0x8010_0069), Err(ReturnCode::RemovedCard));
    // pcsc-lite gives "unsupported feature" the number of "unexpected".
    assert_eq!(code(0x8010_001f), Err(ReturnCode::UnsupportedFeature));
    assert_eq!(code(0x8010_0099), Err(ReturnCode::UnknownError));
    assert_eq!(code(5), Err(ReturnCode::UnknownError));
}

#[test]
fn without_the_library_or_the_service_there_is_no_service() {
    assert!(load("libpcsclite-that-is-not-there.so.1").is_none());
    let without = PcscLite(None);
    assert_eq!(without.establish(), Err(ReturnCode::NoService));
    assert_eq!(without.list_readers(1), Err(ReturnCode::NoService));
    assert_eq!(without.disconnect(1, 0), Err(ReturnCode::NoService));
    without.release(1);
    let (_turn, pcsc) = start();
    returns(0x8010_001d);
    assert_eq!(pcsc.establish(), Err(ReturnCode::NoService));
}

#[test]
fn the_names_of_the_readers_are_split() {
    let (_turn, pcsc) = start();
    answers(b"One 00\0Two 01\0\0");
    assert_eq!(pcsc.list_readers(1).unwrap(), ["One 00", "Two 01"]);
    answers(b"\0");
    assert!(pcsc.list_readers(1).unwrap().is_empty());
}

#[test]
fn a_length_that_is_too_long_is_an_error() {
    let (_turn, pcsc) = start();
    let t1 = || CardProtocol::SCARD_PROTOCOL_T1;
    answers(&[0x90, 0]);
    says_length(1 << 30);
    assert_eq!(pcsc.list_readers(1), Err(ReturnCode::InternalError));
    assert_eq!(pcsc.status(1).map(|_| ()), Err(ReturnCode::InternalError));
    assert_eq!(pcsc.transmit(1, t1(), &[0; 4]), Err(ReturnCode::InternalError));
    assert_eq!(pcsc.control(1, 1, &[]), Err(ReturnCode::InternalError));
    assert_eq!(pcsc.attribute(1, 1), Err(ReturnCode::InternalError));
    let mut readers = [reader("Reader")];
    assert_eq!(
        pcsc.status_change(1, Duration::ZERO, &mut readers),
        Err(ReturnCode::InternalError)
    );
}

#[test]
fn a_short_answer_is_only_as_long_as_it_says() {
    let (_turn, pcsc) = start();
    answers(&[1, 2, 3, 4]);
    says_length(2);
    assert_eq!(pcsc.attribute(1, 0x0009_0303).unwrap(), [1, 2]);
    assert_eq!(told(), [format!("attribute 1 {} 264", 0x0009_0303)]);
    assert_eq!(pcsc.control(1, 1, &[]).unwrap(), [1, 2]);
    assert_eq!(
        pcsc.transmit(1, CardProtocol::SCARD_PROTOCOL_T0, &[0; 4])
            .unwrap(),
        [1, 2]
    );
    says_length(0);
    assert!(pcsc.list_readers(1).unwrap().is_empty());
}

#[test]
fn what_is_too_long_to_send_does_not_reach_the_library() {
    let (_turn, pcsc) = start();
    let long = vec![0; MAX_EXTENDED + 1];
    assert_eq!(
        pcsc.transmit(1, CardProtocol::SCARD_PROTOCOL_T1, &long),
        Err(ReturnCode::InvalidParameter)
    );
    assert_eq!(pcsc.control(1, 1, &long), Err(ReturnCode::InvalidParameter));
    assert_eq!(
        pcsc.transmit(1, CardProtocol::SCARD_PROTOCOL_UNDEFINED, &[0; 4]),
        Err(ReturnCode::ProtoMismatch)
    );
    assert_eq!(
        pcsc.connect(1, "a\0b", 2, CardProtocol::SCARD_PROTOCOL_T1),
        Err(ReturnCode::UnknownReader)
    );
    assert!(told().is_empty());
}

fn reader(name: &str) -> ReaderState {
    ReaderState {
        reader: name.into(),
        common: ReaderStateCommonCall {
            current_state: CardStateFlags::SCARD_STATE_EMPTY,
            event_state: CardStateFlags::SCARD_STATE_UNAWARE,
            atr_length: 0,
            atr: [0; 36],
        },
    }
}

#[test]
fn a_wait_says_what_the_readers_have_even_when_it_times_out() {
    let (_turn, pcsc) = start();
    answers(&[0x3b, 0x8f]);
    fake(|f| f.state = 0x0002_0022);
    returns(0x8010_000a);
    let mut readers = [reader("Reader")];
    assert_eq!(
        pcsc.status_change(1, Duration::from_millis(250), &mut readers),
        Err(ReturnCode::Timeout)
    );
    let common = &readers[0].common;
    assert_eq!(common.event_state.bits(), 0x0002_0022);
    assert_eq!(common.atr_length, 2);
    assert_eq!(common.atr[..3], [0x3b, 0x8f, 0]);
    assert_eq!(told(), ["wait 250 Reader 16 0"]);
}

#[test]
fn a_command_goes_through_the_channel_to_the_library_and_back() {
    let (_turn, pcsc) = start();
    let mut cards = Cards::new(pcsc);
    let request = |code| DeviceControlRequest {
        header: DeviceIoRequest {
            device_id: 1,
            file_id: 0,
            completion_id: 9,
            major_function: MajorFunction::DeviceControl,
            minor_function: MinorFunction::from(0),
        },
        output_buffer_length: 2048,
        input_buffer_length: 0,
        io_control_code: code,
    };
    let mut call = |code, what| {
        let mut out = cards.handle_scard_call(request(code), what).unwrap();
        let start = Instant::now();
        while out.is_empty() {
            assert!(start.elapsed() < Duration::from_secs(5), "no answer to {code:?}");
            std::thread::sleep(Duration::from_millis(5));
            out = cards.poll_deferred_messages().unwrap();
        }
        out[0].encode_unframed_pdu().unwrap()
    };
    call(
        ScardIoCtlCode::EstablishContext,
        ScardCall::EstablishContextCall(EstablishContextCall { scope: Scope::System }),
    );
    let context = ScardContext::new(1);
    call(
        ScardIoCtlCode::ConnectW,
        ScardCall::ConnectCall(ConnectCall {
            reader: "Reader".into(),
            common: ConnectCommon {
                context,
                share_mode: 2,
                preferred_protocols: CardProtocol::SCARD_PROTOCOL_TX,
            },
        }),
    );
    answers(&[0x61, 0x0b, 0x90, 0x00]);
    let answer = call(
        ScardIoCtlCode::Transmit,
        ScardCall::TransmitCall(TransmitCall {
            handle: ScardHandle::new(context, 1),
            send_pci: SCardIORequest {
                protocol: CardProtocol::SCARD_PROTOCOL_T1,
                extra_bytes_length: 0,
                extra_bytes: Vec::new(),
            },
            send_length: 5,
            send_buffer: vec![0, 0xa4, 4, 0, 0],
            recv_pci: None,
            recv_buffer_is_null: false,
            recv_length: 258,
        }),
    );
    assert!(answer.windows(4).any(|w| w == [0x61, 0x0b, 0x90, 0x00]));
    assert!(told().contains(&format!("transmit {CARD} 2 {} 5", size_of::<Pci>())));
}
