//! A fake card service with one reader and one card.

use super::*;
use ironrdp::rdpdr::pdu::efs::{DeviceIoRequest, MajorFunction, MinorFunction};
use std::sync::Mutex;

const READER: &str = "Fake Reader 00 00";
const ATR: [u8; 4] = [0x3b, 0x8f, 0x80, 0x01];

/// What the card service was told to do, and how it is to behave.
#[derive(Clone, Default)]
struct Fake(Arc<Mutex<Vec<String>>>, Arc<Behaviour>);

#[derive(Default)]
struct Behaviour {
    /// `begin` does not come back while this is set.
    busy: AtomicBool,
    /// `disconnect` fails while this is set.
    stuck: AtomicBool,
}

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
        self.note("establish");
        Ok(70)
    }
    fn release(&self, context: usize) {
        self.note(format!("release {context}"));
    }
    fn list_readers(&self, _: usize) -> Result<Vec<String>, ReturnCode> {
        Ok(vec![READER.into()])
    }
    fn status_change(
        &self,
        _: usize,
        timeout: Duration,
        readers: &mut [ReaderState],
    ) -> Result<(), ReturnCode> {
        // The card is there, and nothing ever changes.
        for r in readers {
            r.common.event_state = CardStateFlags::SCARD_STATE_PRESENT;
            r.common.atr_length = 4;
            r.common.atr[..4].copy_from_slice(&ATR);
        }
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
        self.note("connect");
        if reader != READER {
            return Err(ReturnCode::UnknownReader);
        }
        Ok((80, CardProtocol::SCARD_PROTOCOL_T1))
    }
    fn reconnect(&self, card: usize, _: u32, _: CardProtocol, how: u32) -> Result<CardProtocol, ReturnCode> {
        self.note(format!("reconnect {card} {how}"));
        Ok(CardProtocol::SCARD_PROTOCOL_T0)
    }
    fn disconnect(&self, card: usize, disposition: u32) -> Result<(), ReturnCode> {
        self.note(format!("disconnect {card} {disposition}"));
        if self.1.stuck.load(Ordering::Acquire) {
            return Err(ReturnCode::InvalidValue);
        }
        Ok(())
    }
    fn begin(&self, _: usize) -> Result<(), ReturnCode> {
        self.note("begin");
        while self.1.busy.load(Ordering::Acquire) {
            std::thread::sleep(Duration::from_millis(5));
        }
        Ok(())
    }
    fn end(&self, _: usize, disposition: u32) -> Result<(), ReturnCode> {
        self.note(format!("end {disposition}"));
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
    fn control(&self, card: usize, code: u32, input: &[u8]) -> Result<Vec<u8>, ReturnCode> {
        self.note(format!("control {card} {code} {}", input.len()));
        Ok(ATR.into())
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
    fake.0.lock().unwrap().clear();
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
    assert_eq!(cards.pcsc.told().last().map(String::as_str), Some("connect"));
    cards.pcsc.0.lock().unwrap().pop();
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
    let want = TransmitReturn::recv_probe(ReturnCode::InsufficientBuffer, None, 2);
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

/// Makes a call whose answer the guest has no room for.
fn too_small(cards: &mut Cards<Fake>, code: ScardIoCtlCode, what: ScardCall) {
    let mut req = request(code);
    req.output_buffer_length = 8;
    let answers = cards.handle_scard_call(req.clone(), what).unwrap();
    // STATUS_BUFFER_TOO_SMALL and no output.
    let want = message(complete_call(req, Box::new(LongReturn::new(ReturnCode::Success))));
    assert_eq!(bytes(answers), bytes(vec![want]), "{code:?}");
}

/// The answers that come in a while.
fn later(cards: &mut Cards<Fake>, how_many: usize) -> Vec<Vec<u8>> {
    let start = Instant::now();
    let mut answers = Vec::new();
    while answers.len() < how_many {
        assert!(
            start.elapsed() < Duration::from_secs(5),
            "{} answers",
            answers.len()
        );
        std::thread::sleep(Duration::from_millis(5));
        answers.extend(bytes(cards.poll_deferred_messages().unwrap()));
    }
    answers
}

fn until(what: impl Fn() -> bool) {
    let start = Instant::now();
    while !what() {
        assert!(start.elapsed() < Duration::from_secs(5), "it does not happen");
        std::thread::sleep(Duration::from_millis(5));
    }
}

fn establish() -> ScardCall {
    ScardCall::EstablishContextCall(EstablishContextCall { scope: Scope::System })
}

fn of_card(handle: ScardHandle, disposition: u32) -> ScardCall {
    ScardCall::HCardAndDispositionCall(HCardAndDispositionCall { handle, disposition })
}

fn reconnect(handle: ScardHandle) -> ScardCall {
    ScardCall::ReconnectCall(ReconnectCall {
        handle,
        share_mode: 2,
        preferred_protocols: CardProtocol::SCARD_PROTOCOL_TX,
        initialization: 1,
    })
}

fn control(handle: ScardHandle, out_buffer_is_null: bool, out_buffer_size: u32) -> ScardCall {
    ScardCall::ControlCall(ControlCall {
        handle,
        control_code: 7,
        in_buffer: vec![1, 2],
        out_buffer_is_null,
        out_buffer_size,
    })
}

fn list(readers_is_null: bool, readers_size: u32) -> ScardCall {
    ScardCall::ListReadersCall(ListReadersCall {
        context: ScardContext::new(1),
        groups_ptr_length: 0,
        groups_length: 0,
        groups_ptr: 0,
        groups: Vec::new(),
        readers_is_null,
        readers_size,
    })
}

fn long_answer(code: ScardIoCtlCode, result: ReturnCode) -> Vec<Vec<u8>> {
    expected(code, LongReturn::new(result))
}

#[test]
fn a_context_says_whether_it_is_valid_even_during_a_wait() {
    let (mut cards, _) = established();
    cards
        .handle_scard_call(request(ScardIoCtlCode::GetStatusChangeW), wait_forever())
        .unwrap();
    let code = ScardIoCtlCode::IsValidContext;
    assert_eq!(
        call(&mut cards, code, of_context()),
        long_answer(code, ReturnCode::Success)
    );
    let other = ScardCall::ContextCall(ContextCall {
        context: ScardContext::new(9),
    });
    assert_eq!(
        call(&mut cards, code, other),
        long_answer(code, ReturnCode::InvalidHandle)
    );
}

#[test]
fn the_release_of_the_started_event_does_nothing_and_succeeds() {
    let (mut cards, _) = established();
    let code = ScardIoCtlCode::ReleaseTartedEvent;
    assert_eq!(
        call(&mut cards, code, ScardCall::Unsupported),
        long_answer(code, ReturnCode::Success)
    );
}

#[test]
fn a_channel_that_starts_again_gets_no_old_answer() {
    let (mut cards, fake) = established();
    cards
        .handle_scard_call(request(ScardIoCtlCode::GetStatusChangeW), wait_forever())
        .unwrap();
    cards.reset().unwrap();
    until(|| fake.told() == ["release 70"]);
    assert!(cards.poll_deferred_messages().unwrap().is_empty());
}

#[test]
fn a_card_is_found_by_its_atr() {
    let (mut cards, _) = established();
    let code = ScardIoCtlCode::LocateCardsByAtrW;
    let present = CardStateFlags::SCARD_STATE_PRESENT;
    let matched = present | CardStateFlags::SCARD_STATE_ATRMATCH;
    let mut atr = [0; 36];
    atr[..4].copy_from_slice(&ATR);
    let mut mask = [0; 36];
    mask[..4].fill(0xff);
    let mut other = atr;
    other[1] = 0x11;
    let mut loose = mask;
    loose[1] = 0;
    for (atr_of_mask, mask, event_state) in [
        (atr, mask, matched),
        (other, loose, matched),
        (other, mask, present),
    ] {
        let common = ReaderStateCommonCall {
            current_state: present,
            event_state: CardStateFlags::empty(),
            atr_length: 0,
            atr: [0; 36],
        };
        let what = ScardCall::LocateCardsByAtrCall(LocateCardsByAtrCall {
            context: ScardContext::new(1),
            atr_masks_ptr_length: 0,
            atr_masks_ptr: 0,
            atr_masks_length: 0,
            states_ptr_length: 0,
            states_ptr: 0,
            states_length: 0,
            atr_masks: vec![LocateCardsAtrMask {
                atr_length: 4,
                atr: atr_of_mask,
                mask,
            }],
            states: vec![ReaderState {
                reader: READER.into(),
                common: common.clone(),
            }],
        });
        let found = ReaderStateCommonCall {
            event_state,
            atr_length: 4,
            atr,
            ..common
        };
        let want = GetStatusChangeReturn::new(ReturnCode::Success, vec![found]);
        assert_eq!(call(&mut cards, code, what), expected(code, want));
    }
}

#[test]
fn the_reader_list_fits_the_room_of_the_guest() {
    let (mut cards, _) = established();
    let code = ScardIoCtlCode::ListReadersW;
    let names = vec![READER.to_string()];
    let chars = count(READER.len()) + 2;
    let probe = |r| ListReadersReturn::probe(r, chars * 2, CharacterSet::Unicode);
    for (what, result) in [
        (list(true, 0), ReturnCode::Success),
        (list(false, 0), ReturnCode::Success),
        (list(false, chars - 1), ReturnCode::InsufficientBuffer),
    ] {
        assert_eq!(call(&mut cards, code, what), expected(code, probe(result)));
    }
    let want = ListReadersReturn::new(ReturnCode::Success, names, CharacterSet::Unicode);
    assert_eq!(call(&mut cards, code, list(false, chars)), expected(code, want));
}

#[test]
fn the_name_in_a_status_fits_the_room_of_the_guest() {
    let (mut cards, _) = established();
    let handle = connect(&mut cards);
    let code = ScardIoCtlCode::StatusA;
    let chars = count(READER.len()) + 2;
    let mut atr = [0; 32];
    atr[..4].copy_from_slice(&ATR);
    for (reader_length, result) in [
        (0, ReturnCode::Success),
        (chars - 1, ReturnCode::InsufficientBuffer),
    ] {
        let what = ScardCall::StatusCall(StatusCall {
            handle,
            reader_names_is_null: false,
            reader_length,
            atr_length: 32,
        });
        let want = StatusReturn::names_probe(
            result,
            chars,
            CardState::SpecificMode,
            CardProtocol::SCARD_PROTOCOL_T1,
            atr,
            4,
            CharacterSet::Ansi,
        );
        assert_eq!(call(&mut cards, code, what), expected(code, want));
    }
}

#[test]
fn state_control_and_attributes_say_how_much_room_they_need() {
    let (mut cards, _) = established();
    let handle = connect(&mut cards);
    let (state, t1) = (CardState::SpecificMode, CardProtocol::SCARD_PROTOCOL_T1);
    let short = ReturnCode::InsufficientBuffer;
    let ok = ReturnCode::Success;

    let code = ScardIoCtlCode::State;
    let what = |atr_length| {
        ScardCall::StateCall(StateCall {
            handle,
            atr_is_null: false,
            atr_length,
        })
    };
    let want = StateReturn::new(ok, state, t1.clone(), ATR.into());
    assert_eq!(call(&mut cards, code, what(36)), expected(code, want));
    let want = StateReturn::atr_probe(short, state, t1.clone(), 4);
    assert_eq!(call(&mut cards, code, what(3)), expected(code, want));
    let want = StateReturn::atr_probe(ok, state, t1, 4);
    assert_eq!(call(&mut cards, code, what(0)), expected(code, want));

    let code = ScardIoCtlCode::Control;
    let want = ControlReturn::new(ok, ATR.into());
    assert_eq!(
        call(&mut cards, code, control(handle, false, 64)),
        expected(code, want)
    );
    let want = ControlReturn::out_probe(short, 4);
    assert_eq!(
        call(&mut cards, code, control(handle, false, 3)),
        expected(code, want)
    );
    let want = ControlReturn::out_probe(ok, 4);
    assert_eq!(
        call(&mut cards, code, control(handle, true, 0)),
        expected(code, want)
    );

    let code = ScardIoCtlCode::GetAttrib;
    let what = |attr_length| {
        ScardCall::GetAttribCall(GetAttribCall {
            handle,
            attr_id: 1,
            attr_is_null: false,
            attr_length,
        })
    };
    let want = GetAttribReturn::new(ok, ATR.into());
    assert_eq!(call(&mut cards, code, what(u32::MAX)), expected(code, want));
    let want = GetAttribReturn::attr_probe(short, 4);
    assert_eq!(call(&mut cards, code, what(3)), expected(code, want));
}

#[test]
fn a_transaction_and_a_new_connection_reach_the_card() {
    let (mut cards, fake) = established();
    let handle = connect(&mut cards);
    for (code, disposition) in [
        (ScardIoCtlCode::BeginTransaction, 0),
        (ScardIoCtlCode::EndTransaction, 2),
    ] {
        let answer = call(&mut cards, code, of_card(handle, disposition));
        assert_eq!(answer, long_answer(code, ReturnCode::Success));
    }
    let code = ScardIoCtlCode::Reconnect;
    let want = ReconnectReturn::new(ReturnCode::Success, CardProtocol::SCARD_PROTOCOL_T0);
    assert_eq!(call(&mut cards, code, reconnect(handle)), expected(code, want));
    assert_eq!(fake.told(), ["begin", "end 2", "reconnect 80 1"]);
}

#[test]
fn a_card_that_did_not_disconnect_is_still_known() {
    let (mut cards, fake) = established();
    let handle = connect(&mut cards);
    let code = ScardIoCtlCode::Disconnect;
    fake.1.stuck.store(true, Ordering::Release);
    let answer = call(&mut cards, code, of_card(handle, 0));
    assert_eq!(answer, long_answer(code, ReturnCode::InvalidValue));
    fake.1.stuck.store(false, Ordering::Release);
    let answer = call(&mut cards, code, of_card(handle, 0));
    assert_eq!(answer, long_answer(code, ReturnCode::Success));
}

#[test]
fn a_call_whose_answer_does_not_fit_changes_nothing() {
    let fake = Fake::default();
    let mut cards = Cards::new(fake.clone());
    too_small(&mut cards, ScardIoCtlCode::EstablishContext, establish());
    assert!(fake.told().is_empty());

    let (mut cards, fake) = established();
    let connect_call = ScardCall::ConnectCall(ConnectCall {
        reader: READER.into(),
        common: ConnectCommon {
            context: ScardContext::new(1),
            share_mode: 1,
            preferred_protocols: CardProtocol::SCARD_PROTOCOL_TX,
        },
    });
    too_small(&mut cards, ScardIoCtlCode::ConnectW, connect_call);
    let handle = connect(&mut cards);
    too_small(&mut cards, ScardIoCtlCode::Transmit, transmit(handle, 258));
    too_small(&mut cards, ScardIoCtlCode::Control, control(handle, false, 64));
    too_small(&mut cards, ScardIoCtlCode::Reconnect, reconnect(handle));
    for code in [
        ScardIoCtlCode::BeginTransaction,
        ScardIoCtlCode::EndTransaction,
        ScardIoCtlCode::Disconnect,
    ] {
        too_small(&mut cards, code, of_card(handle, 0));
    }
    too_small(&mut cards, ScardIoCtlCode::ReleaseContext, of_context());
    // The context and the card are still there, and the card got nothing.
    let answer = call(&mut cards, ScardIoCtlCode::Transmit, transmit(handle, 258));
    let want = TransmitReturn::new(ReturnCode::Success, None, vec![0x90, 0x00]);
    assert_eq!(answer, expected(ScardIoCtlCode::Transmit, want));
    assert_eq!(fake.told(), ["transmit 80 4"]);
}

#[test]
fn a_command_with_no_room_for_its_answer_does_not_reach_the_card() {
    let (mut cards, fake) = established();
    let handle = connect(&mut cards);
    let mut what = transmit(handle, 0);
    if let ScardCall::TransmitCall(c) = &mut what {
        c.recv_buffer_is_null = true;
    }
    let answer = call(&mut cards, ScardIoCtlCode::Transmit, what);
    let want = TransmitReturn::recv_probe(ReturnCode::InvalidParameter, None, 0);
    assert_eq!(answer, expected(ScardIoCtlCode::Transmit, want));
    assert!(fake.told().is_empty());
}

#[test]
fn a_released_context_reaches_the_card_no_more() {
    let (mut cards, fake) = established();
    let handle = connect(&mut cards);
    fake.1.busy.store(true, Ordering::Release);
    let begin = ScardIoCtlCode::BeginTransaction;
    cards
        .handle_scard_call(request(begin), of_card(handle, 0))
        .unwrap();
    until(|| fake.told() == ["begin"]);
    cards
        .handle_scard_call(request(ScardIoCtlCode::Transmit), transmit(handle, 258))
        .unwrap();
    cards
        .handle_scard_call(request(ScardIoCtlCode::ReleaseContext), of_context())
        .unwrap();
    fake.1.busy.store(false, Ordering::Release);
    let answers = later(&mut cards, 2);
    let want = TransmitReturn::recv_probe(ReturnCode::InvalidHandle, None, 0);
    assert_eq!(answers[1..], expected(ScardIoCtlCode::Transmit, want));
    until(|| fake.told().len() == 3);
    assert_eq!(fake.told(), ["begin", "disconnect 80 1", "release 70"]);
}

#[test]
fn a_context_counts_until_its_thread_has_ended() {
    let fake = Fake::default();
    fake.1.busy.store(true, Ordering::Release);
    let mut cards = Cards::new(fake.clone());
    let code = ScardIoCtlCode::EstablishContext;
    for id in 1..=count(MOST_CONTEXTS) {
        call(&mut cards, code, establish());
        let context = ScardContext::new(id);
        let what = ScardCall::ConnectCall(ConnectCall {
            reader: READER.into(),
            common: ConnectCommon {
                context,
                share_mode: 2,
                preferred_protocols: CardProtocol::SCARD_PROTOCOL_TX,
            },
        });
        call(&mut cards, ScardIoCtlCode::ConnectW, what);
        // The thread of this context now waits for the card.
        let begin = of_card(ScardHandle::new(context, 1), 0);
        cards
            .handle_scard_call(request(ScardIoCtlCode::BeginTransaction), begin)
            .unwrap();
        until(|| fake.told().iter().filter(|t| *t == "begin").count() == id as usize);
        let release = ScardCall::ContextCall(ContextCall { context });
        call(&mut cards, ScardIoCtlCode::ReleaseContext, release);
    }
    let want = EstablishContextReturn::new(ReturnCode::NoMemory, ScardContext::empty());
    assert_eq!(call(&mut cards, code, establish()), expected(code, want));
    fake.1.busy.store(false, Ordering::Release);
    // The places are free again when the threads have ended.
    let released = || fake.told().iter().filter(|t| t.starts_with("release")).count();
    until(|| released() == MOST_CONTEXTS);
    until(|| cards.threads.load(Ordering::Acquire) == 0);
    cards.poll_deferred_messages().unwrap();
    let context = ScardContext::new(count(MOST_CONTEXTS) + 1);
    let want = EstablishContextReturn::new(ReturnCode::Success, context);
    assert_eq!(call(&mut cards, code, establish()), expected(code, want));
}

#[test]
fn a_context_with_no_thread_is_released() {
    let fake = Fake::default();
    let mut cards = Cards::new(fake.clone());
    // No system gives a stack of this size.
    cards.stack = 1 << 60;
    let code = ScardIoCtlCode::EstablishContext;
    let want = EstablishContextReturn::new(ReturnCode::NoMemory, ScardContext::empty());
    assert_eq!(call(&mut cards, code, establish()), expected(code, want));
    assert_eq!(fake.told(), ["establish", "release 70"]);
    assert_eq!(cards.threads.load(Ordering::Acquire), 0);
}
