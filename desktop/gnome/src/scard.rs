//! The smart card channel of Remote Desktop ([MS-RDPESC]), answered with the
//! card service of this computer. See way B of `docs/rfc/0008-smart-cards.md`.
//!
//! The guest's calls can wait: for a card, a PIN pad or another program. So a
//! thread answers for each context, and the session takes the answers later.
//!
//! Nothing here logs or stores what goes to or comes from a card.

use ironrdp::core::AsAny;
use ironrdp::pdu::PduResult;
use ironrdp::pdu::utils::{CharacterSet, encoded_multistring_len};
use ironrdp::rdpdr::RdpdrBackend;
use ironrdp::rdpdr::pdu::RdpdrPdu;
use ironrdp::rdpdr::pdu::efs::{
    DeviceControlRequest, DeviceControlResponse, ServerDeviceAnnounceResponse, ServerDriveIoRequest,
};
use ironrdp::rdpdr::pdu::esc::*;
use ironrdp::svc::SvcMessage;
use std::collections::HashMap;
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, AtomicU64, AtomicUsize, Ordering};
use std::sync::mpsc::{Receiver, Sender, channel};
use std::time::{Duration, Instant};

/// A guest makes one context for each program that uses the card. This limits
/// the threads, and so the contexts of the card service.
const MOST_CONTEXTS: usize = 32;
/// The stack of the thread of one context.
const STACK: usize = 2 << 20;
/// The longest answers: of a command (an extended APDU), of a control call and
/// of an attribute. The last two are the limits of RDP.
const MOST_RECEIVED: u32 = 65_548;
const MOST_CONTROL: u32 = 66_560;
const MOST_ATTRIBUTE: u32 = 65_536;
const LONGEST_ATR: u32 = 36;
/// How long one wait in the card service lasts, so that Cancel and the end of
/// the sharing are not late.
const SLICE: Duration = Duration::from_millis(250);
/// The wait that never ends.
const INFINITE: u32 = u32::MAX;
const LEAVE_CARD: u32 = 0;
const RESET_CARD: u32 = 1;

/// The card service of this computer. The numbers of share modes and of
/// dispositions, and the flags of reader states, are those of RDP.
pub trait PcSc: Send + Sync + 'static {
    fn establish(&self) -> Result<usize, ReturnCode>;
    fn release(&self, context: usize);
    fn list_readers(&self, context: usize) -> Result<Vec<String>, ReturnCode>;
    /// Waits for a change, and writes what each reader has now.
    fn status_change(
        &self,
        context: usize,
        timeout: Duration,
        readers: &mut [ReaderState],
    ) -> Result<(), ReturnCode>;
    fn connect(
        &self,
        context: usize,
        reader: &str,
        share: u32,
        protocols: CardProtocol,
    ) -> Result<(usize, CardProtocol), ReturnCode>;
    fn reconnect(
        &self,
        card: usize,
        share: u32,
        protocols: CardProtocol,
        initialization: u32,
    ) -> Result<CardProtocol, ReturnCode>;
    fn disconnect(&self, card: usize, disposition: u32) -> Result<(), ReturnCode>;
    fn begin(&self, card: usize) -> Result<(), ReturnCode>;
    fn end(&self, card: usize, disposition: u32) -> Result<(), ReturnCode>;
    fn status(&self, card: usize) -> Result<Status, ReturnCode>;
    fn transmit(&self, card: usize, protocol: CardProtocol, apdu: &[u8]) -> Result<Vec<u8>, ReturnCode>;
    /// `code` is the number that Windows uses.
    fn control(&self, card: usize, code: u32, input: &[u8]) -> Result<Vec<u8>, ReturnCode>;
    fn attribute(&self, card: usize, id: u32) -> Result<Vec<u8>, ReturnCode>;
}

/// What a card that is connected says about itself.
pub struct Status {
    pub reader: String,
    pub state: CardState,
    pub protocol: CardProtocol,
    pub atr: Vec<u8>,
}

type Request = DeviceControlRequest<ScardIoCtlCode>;

struct Job {
    req: Request,
    call: ScardCall,
    /// The number of Cancel calls before this one.
    cancels: u64,
}

struct Context {
    jobs: Sender<Job>,
    cancels: Arc<AtomicU64>,
    /// Set when the context must reach the card no more.
    ended: Arc<AtomicBool>,
}

/// One thread that runs, of the most that there can be.
struct Place(Arc<AtomicUsize>);

impl Drop for Place {
    fn drop(&mut self) {
        self.0.fetch_sub(1, Ordering::AcqRel);
    }
}

/// The smart card device of one session. Dropping it ends all use of the card.
pub struct Cards<P: PcSc> {
    pcsc: Arc<P>,
    contexts: HashMap<u32, Context>,
    last: u32,
    /// The threads that run. A released context has one until its last call ends.
    threads: Arc<AtomicUsize>,
    stack: usize,
    answers: Sender<DeviceControlResponse>,
    ready: Receiver<DeviceControlResponse>,
}

impl<P: PcSc> Cards<P> {
    pub fn new(pcsc: P) -> Self {
        let (answers, ready) = channel();
        Self {
            pcsc: Arc::new(pcsc),
            contexts: HashMap::new(),
            last: 0,
            threads: Arc::default(),
            stack: STACK,
            answers,
            ready,
        }
    }

    /// Ends every context. Each thread then resets its cards, so that they
    /// forget the PIN, and releases its context.
    fn end(&mut self) {
        for (_, context) in self.contexts.drain() {
            context.ended.store(true, Ordering::Release);
        }
    }

    fn establish(&mut self) -> Result<u32, ReturnCode> {
        // Only this thread adds, so the number cannot grow after the check.
        if self.threads.load(Ordering::Acquire) >= MOST_CONTEXTS {
            return Err(ReturnCode::NoMemory);
        }
        let native = self.pcsc.establish()?;
        self.last += 1;
        let id = self.last;
        let (jobs, todo) = channel();
        let cancels = Arc::new(AtomicU64::new(0));
        let ended = Arc::new(AtomicBool::new(false));
        self.threads.fetch_add(1, Ordering::AcqRel);
        let worker = Worker {
            pcsc: self.pcsc.clone(),
            context: native,
            id,
            cards: HashMap::new(),
            last: 0,
            cancels: cancels.clone(),
            ended: ended.clone(),
            _place: Place(self.threads.clone()),
        };
        let answers = self.answers.clone();
        let spawned = std::thread::Builder::new()
            .name("smart card".into())
            .stack_size(self.stack)
            .spawn(move || worker.run(todo, answers));
        if spawned.is_err() {
            self.pcsc.release(native);
            return Err(ReturnCode::NoMemory);
        }
        self.contexts.insert(id, Context { jobs, cancels, ended });
        Ok(id)
    }

    /// The answer, if it needs no thread.
    fn answer(&mut self, req: Request, call: ScardCall) -> Option<DeviceControlResponse> {
        let code = req.io_control_code;
        // The server makes a call again when its answer does not fit, so such a
        // call must have had no effect.
        if let Some(output) = largest(&call)
            && output.size() > req.output_buffer_length as usize
        {
            return Some(complete_call(req, output));
        }
        let context = match &call {
            ScardCall::AccessStartedEventCall(_) => return Some(long(req, ReturnCode::Success)),
            ScardCall::EstablishContextCall(_) => {
                return Some(match self.establish() {
                    Ok(id) => done(
                        req,
                        EstablishContextReturn::new(ReturnCode::Success, ScardContext::new(id)),
                    ),
                    Err(e) => call.error_response(req, e),
                });
            }
            // Corral keeps no cache of what is on a card.
            ScardCall::ReadCacheCall(_) => {
                return Some(call.error_response(req, ReturnCode::CacheItemNotFound));
            }
            ScardCall::WriteCacheCall(_) => return Some(long(req, ReturnCode::Success)),
            ScardCall::ContextCall(c) => c.context,
            ScardCall::ListReadersCall(c) => c.context,
            ScardCall::GetStatusChangeCall(c) => c.context,
            ScardCall::LocateCardsByAtrCall(c) => c.context,
            ScardCall::ConnectCall(c) => c.common.context,
            ScardCall::GetDeviceTypeIdCall(c) => c.context,
            ScardCall::ReconnectCall(c) => c.handle.context(),
            ScardCall::HCardAndDispositionCall(c) => c.handle.context(),
            ScardCall::TransmitCall(c) => c.handle.context(),
            ScardCall::StatusCall(c) => c.handle.context(),
            ScardCall::StateCall(c) => c.handle.context(),
            ScardCall::ControlCall(c) => c.handle.context(),
            ScardCall::GetAttribCall(c) => c.handle.context(),
            // There is no started event here, so there is nothing to release.
            _ if code == ScardIoCtlCode::ReleaseTartedEvent => return Some(long(req, ReturnCode::Success)),
            _ => return Some(call.error_response(req, ReturnCode::UnsupportedFeature)),
        };
        let id = context.value();
        let Some(found) = self.contexts.get(&id) else {
            return Some(call.error_response(req, ReturnCode::InvalidHandle));
        };
        // These cannot wait behind a call that waits.
        if code == ScardIoCtlCode::IsValidContext {
            return Some(long(req, ReturnCode::Success));
        }
        if code == ScardIoCtlCode::Cancel {
            found.cancels.fetch_add(1, Ordering::AcqRel);
            return Some(long(req, ReturnCode::Success));
        }
        if code == ScardIoCtlCode::ReleaseContext {
            found.ended.store(true, Ordering::Release);
            self.contexts.remove(&id);
            return Some(long(req, ReturnCode::Success));
        }
        let cancels = found.cancels.load(Ordering::Acquire);
        // The thread is there for as long as its sender is.
        let _ = found.jobs.send(Job { req, call, cancels });
        None
    }
}

impl<P: PcSc> Drop for Cards<P> {
    fn drop(&mut self) {
        self.end();
    }
}

struct Worker<P: PcSc> {
    pcsc: Arc<P>,
    context: usize,
    id: u32,
    cards: HashMap<u32, (usize, CardProtocol)>,
    last: u32,
    cancels: Arc<AtomicU64>,
    ended: Arc<AtomicBool>,
    _place: Place,
}

impl<P: PcSc> Worker<P> {
    fn run(mut self, jobs: Receiver<Job>, answers: Sender<DeviceControlResponse>) {
        for Job { req, call, cancels } in jobs {
            let answer = if self.ended.load(Ordering::Acquire) {
                call.error_response(req, ReturnCode::InvalidHandle)
            } else {
                self.answer(req, call, cancels)
            };
            // Nobody waits for it after the session.
            let _ = answers.send(answer);
        }
        for (card, _) in self.cards.values() {
            let _ = self.pcsc.disconnect(*card, RESET_CARD);
        }
        self.pcsc.release(self.context);
    }

    fn card(&self, handle: ScardHandle) -> Result<(usize, CardProtocol), ReturnCode> {
        self.cards
            .get(&handle.value())
            .cloned()
            .ok_or(ReturnCode::InvalidHandle)
    }

    fn answer(&mut self, req: Request, call: ScardCall, cancels: u64) -> DeviceControlResponse {
        match self.try_answer(&req, &call, cancels) {
            Ok(output) => complete_call(req, output),
            Err(e) => call.error_response(req, e),
        }
    }

    fn try_answer(
        &mut self,
        req: &Request,
        call: &ScardCall,
        cancels: u64,
    ) -> Result<Box<dyn rpce::Encode>, ReturnCode> {
        let code = req.io_control_code;
        let ok = ReturnCode::Success;
        Ok(match call {
            ScardCall::ListReadersCall(c) => {
                let charset = if code == ScardIoCtlCode::ListReadersA {
                    CharacterSet::Ansi
                } else {
                    CharacterSet::Unicode
                };
                let readers = self.pcsc.list_readers(self.context)?;
                let (bytes, probe) = names_room(&readers, charset, c.readers_is_null, c.readers_size);
                match probe {
                    Some(result) => Box::new(ListReadersReturn::probe(result, bytes, charset)),
                    None => Box::new(ListReadersReturn::new(ok, readers, charset)),
                }
            }
            ScardCall::GetStatusChangeCall(c) => {
                let mut readers = c.states.clone();
                let result = self.wait(c.timeout, cancels, &mut readers);
                // A wait that timed out still says what the readers have.
                let result = match result {
                    Ok(()) => ok,
                    Err(ReturnCode::Timeout) => ReturnCode::Timeout,
                    Err(e) => return Err(e),
                };
                Box::new(GetStatusChangeReturn::new(result, commons(readers)))
            }
            ScardCall::LocateCardsByAtrCall(c) => {
                let mut readers = c.states.clone();
                // A time out says that nothing changed, and still what is there.
                match self
                    .pcsc
                    .status_change(self.context, Duration::ZERO, &mut readers)
                {
                    Ok(()) | Err(ReturnCode::Timeout) => {}
                    Err(e) => return Err(e),
                }
                for r in &mut readers {
                    let common = &mut r.common;
                    let has = c.atr_masks.iter().any(|m| {
                        let len = (m.atr_length as usize).min(m.atr.len());
                        common.atr_length == m.atr_length
                            && (0..len).all(|i| common.atr[i] & m.mask[i] == m.atr[i] & m.mask[i])
                    });
                    if has && common.event_state.contains(CardStateFlags::SCARD_STATE_PRESENT) {
                        common.event_state |= CardStateFlags::SCARD_STATE_ATRMATCH;
                    }
                }
                Box::new(GetStatusChangeReturn::new(ok, commons(readers)))
            }
            ScardCall::ConnectCall(c) => {
                let common = &c.common;
                let (card, protocol) = self.pcsc.connect(
                    self.context,
                    &c.reader,
                    common.share_mode,
                    common.preferred_protocols.clone(),
                )?;
                self.last += 1;
                self.cards.insert(self.last, (card, protocol.clone()));
                let handle = ScardHandle::new(ScardContext::new(self.id), self.last);
                Box::new(ConnectReturn::new(ok, handle, protocol))
            }
            ScardCall::ReconnectCall(c) => {
                let (card, _) = self.card(c.handle)?;
                let protocol = self.pcsc.reconnect(
                    card,
                    c.share_mode,
                    c.preferred_protocols.clone(),
                    c.initialization,
                )?;
                self.cards.insert(c.handle.value(), (card, protocol.clone()));
                Box::new(ReconnectReturn::new(ok, protocol))
            }
            ScardCall::HCardAndDispositionCall(c) => {
                let (card, _) = self.card(c.handle)?;
                match code {
                    ScardIoCtlCode::BeginTransaction => self.pcsc.begin(card)?,
                    ScardIoCtlCode::EndTransaction => self.pcsc.end(card, c.disposition)?,
                    _ => {
                        self.pcsc.disconnect(card, c.disposition)?;
                        self.cards.remove(&c.handle.value());
                    }
                }
                Box::new(LongReturn::new(ok))
            }
            ScardCall::TransmitCall(c) => {
                let (card, protocol) = self.card(c.handle)?;
                // The card cannot say the length of an answer without doing the
                // command, and a command must not run only for that.
                if c.recv_buffer_is_null {
                    return Err(ReturnCode::InvalidParameter);
                }
                let answer = self.pcsc.transmit(card, protocol, &c.send_buffer)?;
                let len = count(answer.len());
                if len > c.recv_length.min(MOST_RECEIVED) {
                    Box::new(TransmitReturn::recv_probe(
                        ReturnCode::InsufficientBuffer,
                        None,
                        len,
                    ))
                } else {
                    Box::new(TransmitReturn::new(ok, None, answer))
                }
            }
            ScardCall::StatusCall(c) => {
                let (card, _) = self.card(c.handle)?;
                let status = self.pcsc.status(card)?;
                let charset = if code == ScardIoCtlCode::StatusA {
                    CharacterSet::Ansi
                } else {
                    CharacterSet::Unicode
                };
                let mut atr = [0; 32];
                let len = status.atr.len().min(atr.len());
                atr[..len].copy_from_slice(&status.atr[..len]);
                let names = vec![status.reader];
                let (state, protocol) = (status.state, status.protocol);
                let (bytes, probe) = names_room(&names, charset, c.reader_names_is_null, c.reader_length);
                match probe {
                    Some(result) => Box::new(StatusReturn::names_probe(
                        result,
                        bytes,
                        state,
                        protocol,
                        atr,
                        count(len),
                        charset,
                    )),
                    None => Box::new(StatusReturn::new(
                        ok,
                        names,
                        state,
                        protocol,
                        atr,
                        count(len),
                        charset,
                    )),
                }
            }
            ScardCall::StateCall(c) => {
                let (card, _) = self.card(c.handle)?;
                let status = self.pcsc.status(card)?;
                let len = count(status.atr.len());
                let probe =
                    |result| StateReturn::atr_probe(result, status.state, status.protocol.clone(), len);
                if c.atr_is_null || c.atr_length == 0 {
                    Box::new(probe(ok))
                } else if len > c.atr_length.min(LONGEST_ATR) {
                    Box::new(probe(ReturnCode::InsufficientBuffer))
                } else {
                    Box::new(StateReturn::new(ok, status.state, status.protocol, status.atr))
                }
            }
            ScardCall::ControlCall(c) => {
                let (card, _) = self.card(c.handle)?;
                let out = self.pcsc.control(card, c.control_code, &c.in_buffer)?;
                let len = count(out.len());
                if c.out_buffer_is_null {
                    Box::new(ControlReturn::out_probe(ok, len))
                } else if len > c.out_buffer_size.min(MOST_CONTROL) {
                    Box::new(ControlReturn::out_probe(ReturnCode::InsufficientBuffer, len))
                } else {
                    Box::new(ControlReturn::new(ok, out))
                }
            }
            ScardCall::GetAttribCall(c) => {
                let (card, _) = self.card(c.handle)?;
                let attr = self.pcsc.attribute(card, c.attr_id)?;
                let len = count(attr.len());
                if c.attr_is_null {
                    Box::new(GetAttribReturn::attr_probe(ok, len))
                } else if len > c.attr_length.min(MOST_ATTRIBUTE) {
                    Box::new(GetAttribReturn::attr_probe(ReturnCode::InsufficientBuffer, len))
                } else {
                    Box::new(GetAttribReturn::new(ok, attr))
                }
            }
            // SCARD_READER_TYPE_USB.
            ScardCall::GetDeviceTypeIdCall(_) => Box::new(GetDeviceTypeIdReturn::new(ok, 0x20)),
            _ => return Err(ReturnCode::UnsupportedFeature),
        })
    }

    /// GetStatusChange, in slices that Cancel and the end can stop.
    fn wait(&self, timeout: u32, cancels: u64, readers: &mut [ReaderState]) -> Result<(), ReturnCode> {
        let limit = (timeout != INFINITE).then(|| Instant::now() + Duration::from_millis(timeout.into()));
        loop {
            if self.ended.load(Ordering::Acquire) || self.cancels.load(Ordering::Acquire) != cancels {
                return Err(ReturnCode::Cancelled);
            }
            let left = limit.map(|l| l.saturating_duration_since(Instant::now()));
            let slice = left.map_or(SLICE, |l| l.min(SLICE));
            match self.pcsc.status_change(self.context, slice, readers) {
                Err(ReturnCode::Timeout) if left.is_none_or(|l| l > slice) => {}
                other => return other,
            }
        }
    }
}

fn commons(readers: Vec<ReaderState>) -> Vec<ReaderStateCommonCall> {
    readers.into_iter().map(|r| r.common).collect()
}

fn count(len: usize) -> u32 {
    u32::try_from(len).unwrap_or(u32::MAX)
}

/// The length of a list of names in bytes, and what to answer without the list
/// when the guest does not take it. The guest counts its room in characters:
/// the largest number is "any", and none asks for the length.
fn names_room(names: &[String], charset: CharacterSet, null: bool, room: u32) -> (u32, Option<ReturnCode>) {
    let bytes = count(encoded_multistring_len(names, charset));
    let characters = if charset == CharacterSet::Unicode {
        bytes / 2
    } else {
        bytes
    };
    let probe = if null || room == 0 {
        Some(ReturnCode::Success)
    } else {
        (room < characters).then_some(ReturnCode::InsufficientBuffer)
    };
    (bytes, probe)
}

/// The largest answer that a call which changes something can get.
fn largest(call: &ScardCall) -> Option<Box<dyn rpce::Encode>> {
    let ok = ReturnCode::Success;
    let undefined = CardProtocol::SCARD_PROTOCOL_UNDEFINED;
    let context = ScardContext::new(0);
    let zeros = |room: u32, most: u32| vec![0; room.min(most) as usize];
    Some(match call {
        ScardCall::EstablishContextCall(_) => Box::new(EstablishContextReturn::new(ok, context)),
        ScardCall::ConnectCall(_) => {
            Box::new(ConnectReturn::new(ok, ScardHandle::new(context, 0), undefined))
        }
        ScardCall::ReconnectCall(_) => Box::new(ReconnectReturn::new(ok, undefined)),
        // Cancel and ReleaseContext, the transactions and Disconnect.
        ScardCall::ContextCall(_) | ScardCall::HCardAndDispositionCall(_) => Box::new(LongReturn::new(ok)),
        ScardCall::TransmitCall(c) if !c.recv_buffer_is_null => {
            Box::new(TransmitReturn::new(ok, None, zeros(c.recv_length, MOST_RECEIVED)))
        }
        ScardCall::ControlCall(c) if c.out_buffer_is_null => Box::new(ControlReturn::out_probe(ok, 0)),
        ScardCall::ControlCall(c) => Box::new(ControlReturn::new(ok, zeros(c.out_buffer_size, MOST_CONTROL))),
        _ => return None,
    })
}

fn done(req: Request, output: impl rpce::Encode + 'static) -> DeviceControlResponse {
    complete_call(req, Box::new(output))
}

fn long(req: Request, code: ReturnCode) -> DeviceControlResponse {
    done(req, LongReturn::new(code))
}

fn message(response: DeviceControlResponse) -> SvcMessage {
    SvcMessage::from(RdpdrPdu::DeviceControlResponse(response))
}

impl<P: PcSc> std::fmt::Debug for Cards<P> {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("Cards")
    }
}

impl<P: PcSc> AsAny for Cards<P> {
    fn as_any(&self) -> &dyn std::any::Any {
        self
    }

    fn as_any_mut(&mut self) -> &mut dyn std::any::Any {
        self
    }
}

impl<P: PcSc> RdpdrBackend for Cards<P> {
    fn handle_scard_call(&mut self, req: Request, call: ScardCall) -> PduResult<Vec<SvcMessage>> {
        Ok(self.answer(req, call).map(message).into_iter().collect())
    }

    fn poll_deferred_messages(&mut self) -> PduResult<Vec<SvcMessage>> {
        Ok(self.ready.try_iter().map(message).collect())
    }

    /// The server starts the channel again.
    fn reset(&mut self) -> PduResult<()> {
        self.end();
        // The calls that still run answer into the old channel, which is closed.
        (self.answers, self.ready) = channel();
        Ok(())
    }

    fn handle_server_device_announce_response(&mut self, _: ServerDeviceAnnounceResponse) -> PduResult<()> {
        Ok(())
    }

    fn handle_drive_io_request(&mut self, _: ServerDriveIoRequest) -> PduResult<Vec<SvcMessage>> {
        Err(ironrdp::pdu::pdu_other_err!("this device is a smart card reader"))
    }
}

#[cfg(test)]
#[path = "scard_tests.rs"]
mod tests;
