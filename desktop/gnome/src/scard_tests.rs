//! A fake card service with one reader and one card.

use super::*;
use ironrdp::rdpdr::pdu::efs::{DeviceIoRequest, MajorFunction, MinorFunction};
use std::sync::Mutex;

const READER: &str = "Fake Reader 00 00";
const ATR: [u8; 4] = [0x3b, 0x8f, 0x80, 0x01];

/// What the card service was told to do.
#[derive(Clone, Default)]
struct Fake(Arc<Mutex<Vec<String>>>);

impl Fake {
    fn note(&self, what: impl Into<String>) {
        self.0.lock().unwrap().push(what.into());
    }

    fn told(&self) -> Vec<String> {
        self.0.lock().unwrap().clone()
    }
}

impl PcSc for Fake {
    fn establish(&self) -> Result<usize, ReturnCode> {
        Ok(70)
    }
    fn release(&self, context: usize) {
        self.note(format!("release {context}"));
    }
    fn list_readers(&self, _: usize) -> Result<Vec<String>, ReturnCode> {
        Ok(vec![READER.into()])
    }
    fn status_change(&self, _: usize, timeout: Duration, _: &mut [ReaderState]) -> Result<(), ReturnCode> {
        // Nothing ever changes.
        std::thread::sleep(timeout);
        Err(ReturnCode::Timeout)
    }
    fn connect(
        &self,
        _: usize,
        reader: &str,
        _: u32,
        _: CardProtocol,
    ) -> Result<(usize, CardProtocol), ReturnCode> {
        if reader != READER {
            return Err(ReturnCode::UnknownReader);
        }
        Ok((80, CardProtocol::SCARD_PROTOCOL_T1))
    }
    fn reconnect(&self, _: usize, _: u32, p: CardProtocol, _: u32) -> Result<CardProtocol, ReturnCode> {
        Ok(p)
    }
    fn disconnect(&self, card: usize, disposition: u32) -> Result<(), ReturnCode> {
        self.note(format!("disconnect {card} {disposition}"));
        Ok(())
    }
    fn begin(&self, _: usize) -> Result<(), ReturnCode> {
        self.note("begin");
        Ok(())
    }
    fn end(&self, _: usize, _: u32) -> Result<(), ReturnCode> {
        self.note("end");
        Ok(())
    }
    fn status(&self, _: usize) -> Result<Status, ReturnCode> {
        Ok(Status {
            reader: READER.into(),
            state: CardState::SpecificMode,
            protocol: CardProtocol::SCARD_PROTOCOL_T1,
            atr: ATR.into(),
        })
    }
    fn transmit(&self, card: usize, _: CardProtocol, apdu: &[u8]) -> Result<Vec<u8>, ReturnCode> {
        self.note(format!("transmit {card} {}", apdu.len()));
        Ok(vec![0x90, 0x00])
    }
    fn control(&self, _: usize, _: u32, _: &[u8]) -> Result<Vec<u8>, ReturnCode> {
        Ok(Vec::new())
    }
    fn attribute(&self, _: usize, _: u32) -> Result<Vec<u8>, ReturnCode> {
        Ok(ATR.into())
    }
}

fn request(code: ScardIoCtlCode) -> Request {
    DeviceControlRequest {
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
    }
}

fn bytes(messages: Vec<SvcMessage>) -> Vec<Vec<u8>> {
    messages
        .iter()
        .map(|m| m.encode_unframed_pdu().unwrap())
        .collect()
}

fn expected(code: ScardIoCtlCode, output: impl rpce::Encode + 'static) -> Vec<Vec<u8>> {
    bytes(vec![message(done(request(code), output))])
}

/// Makes a call, and waits for its answer.
fn call(cards: &mut Cards<Fake>, code: ScardIoCtlCode, what: ScardCall) -> Vec<Vec<u8>> {
    let mut answers = cards.handle_scard_call(request(code), what).unwrap();
    let start = Instant::now();
    while answers.is_empty() {
        assert!(start.elapsed() < Duration::from_secs(5), "no answer to {code:?}");
        std::thread::sleep(Duration::from_millis(5));
        answers = cards.poll_deferred_messages().unwrap();
    }
    bytes(answers)
}

fn established() -> (Cards<Fake>, Fake) {
    let fake = Fake::default();
    let mut cards = Cards::new(fake.clone());
    let answer = call(
        &mut cards,
        ScardIoCtlCode::EstablishContext,
        ScardCall::EstablishContextCall(EstablishContextCall { scope: Scope::System }),
    );
    let context = ScardContext::new(1);
    assert_eq!(
        answer,
        expected(
            ScardIoCtlCode::EstablishContext,
            EstablishContextReturn::new(ReturnCode::Success, context)
        )
    );
    (cards, fake)
}

fn connect(cards: &mut Cards<Fake>) -> ScardHandle {
    let context = ScardContext::new(1);
    let answer = call(
        cards,
        ScardIoCtlCode::ConnectW,
        ScardCall::ConnectCall(ConnectCall {
            reader: READER.into(),
            common: ConnectCommon {
                context,
                share_mode: 2,
                preferred_protocols: CardProtocol::SCARD_PROTOCOL_TX,
            },
        }),
    );
    let handle = ScardHandle::new(context, 1);
    let connected = ConnectReturn::new(ReturnCode::Success, handle, CardProtocol::SCARD_PROTOCOL_T1);
    assert_eq!(answer, expected(ScardIoCtlCode::ConnectW, connected));
    handle
}

fn transmit(handle: ScardHandle, recv_length: u32) -> ScardCall {
    ScardCall::TransmitCall(TransmitCall {
        handle,
        send_pci: SCardIORequest {
            protocol: CardProtocol::SCARD_PROTOCOL_T1,
            extra_bytes_length: 0,
            extra_bytes: Vec::new(),
        },
        send_length: 4,
        send_buffer: vec![0x00, 0xa4, 0x04, 0x00],
        recv_pci: None,
        recv_buffer_is_null: false,
        recv_length,
    })
}

fn wait_forever() -> ScardCall {
    ScardCall::GetStatusChangeCall(GetStatusChangeCall {
        context: ScardContext::new(1),
        timeout: INFINITE,
        states_ptr_length: 0,
        states_ptr: 0,
        states_length: 0,
        states: Vec::new(),
    })
}

fn of_context() -> ScardCall {
    ScardCall::ContextCall(ContextCall {
        context: ScardContext::new(1),
    })
}

#[test]
fn a_command_reaches_the_card_and_its_answer_reaches_the_guest() {
    let (mut cards, fake) = established();
    let handle = connect(&mut cards);
    let answer = call(&mut cards, ScardIoCtlCode::Transmit, transmit(handle, 258));
    let want = TransmitReturn::new(ReturnCode::Success, None, vec![0x90, 0x00]);
    assert_eq!(answer, expected(ScardIoCtlCode::Transmit, want));
    assert_eq!(fake.told(), ["transmit 80 4"]);
}

#[test]
fn an_answer_that_is_too_long_for_the_guest_is_an_error() {
    let (mut cards, _) = established();
    let handle = connect(&mut cards);
    let answer = call(&mut cards, ScardIoCtlCode::Transmit, transmit(handle, 1));
    let want = TransmitReturn::recv_probe(ReturnCode::InsufficientBuffer, None, 0);
    assert_eq!(answer, expected(ScardIoCtlCode::Transmit, want));
}

#[test]
fn readers_and_the_card_say_their_names() {
    let (mut cards, _) = established();
    let list = ScardCall::ListReadersCall(ListReadersCall {
        context: ScardContext::new(1),
        groups_ptr_length: 0,
        groups_length: 0,
        groups_ptr: 0,
        groups: Vec::new(),
        readers_is_null: false,
        readers_size: u32::MAX,
    });
    let answer = call(&mut cards, ScardIoCtlCode::ListReadersW, list);
    let want = ListReadersReturn::new(ReturnCode::Success, vec![READER.into()], CharacterSet::Unicode);
    assert_eq!(answer, expected(ScardIoCtlCode::ListReadersW, want));

    let handle = connect(&mut cards);
    let status = ScardCall::StatusCall(StatusCall {
        handle,
        reader_names_is_null: false,
        reader_length: u32::MAX,
        atr_length: 32,
    });
    let answer = call(&mut cards, ScardIoCtlCode::StatusW, status);
    let mut atr = [0; 32];
    atr[..4].copy_from_slice(&ATR);
    let want = StatusReturn::new(
        ReturnCode::Success,
        vec![READER.into()],
        CardState::SpecificMode,
        CardProtocol::SCARD_PROTOCOL_T1,
        atr,
        4,
        CharacterSet::Unicode,
    );
    assert_eq!(answer, expected(ScardIoCtlCode::StatusW, want));
}

#[test]
fn a_wait_does_not_stop_the_session_and_cancel_ends_it() {
    let (mut cards, _) = established();
    let now = cards
        .handle_scard_call(request(ScardIoCtlCode::GetStatusChangeW), wait_forever())
        .unwrap();
    assert!(now.is_empty());
    let mut answers = bytes(
        cards
            .handle_scard_call(request(ScardIoCtlCode::Cancel), of_context())
            .unwrap(),
    );
    assert_eq!(
        answers,
        expected(ScardIoCtlCode::Cancel, LongReturn::new(ReturnCode::Success))
    );
    let start = Instant::now();
    answers = Vec::new();
    while answers.is_empty() {
        assert!(start.elapsed() < Duration::from_secs(5), "the wait goes on");
        std::thread::sleep(Duration::from_millis(5));
        answers = bytes(cards.poll_deferred_messages().unwrap());
    }
    let want = GetStatusChangeReturn::new(ReturnCode::Cancelled, Vec::new());
    assert_eq!(answers, expected(ScardIoCtlCode::GetStatusChangeW, want));
}

#[test]
fn the_end_resets_the_card_and_releases_the_context_even_during_a_wait() {
    let (mut cards, fake) = established();
    connect(&mut cards);
    cards
        .handle_scard_call(request(ScardIoCtlCode::GetStatusChangeW), wait_forever())
        .unwrap();
    drop(cards);
    let start = Instant::now();
    while fake.told().len() < 2 {
        assert!(start.elapsed() < Duration::from_secs(5), "the card stays in use");
        std::thread::sleep(Duration::from_millis(5));
    }
    assert_eq!(fake.told(), ["disconnect 80 1", "release 70"]);
}

#[test]
fn a_handle_that_was_never_given_reaches_no_card() {
    let (mut cards, fake) = established();
    let forged = ScardHandle::new(ScardContext::new(1), 5);
    let answer = call(&mut cards, ScardIoCtlCode::Transmit, transmit(forged, 258));
    let want = TransmitReturn::recv_probe(ReturnCode::InvalidHandle, None, 0);
    assert_eq!(answer, expected(ScardIoCtlCode::Transmit, want));
    assert!(fake.told().is_empty());
}
