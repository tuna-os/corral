//! The machine's sound, in both directions. QEMU has none of its own: this
//! program plays it, and records when the guest does.

use ironrdp::rdpsnd::client::RdpsndClientHandler;
use ironrdp::rdpsnd::pdu::{AudioFormat, VolumePdu, WaveFormat};
use ironrdp_rdpeai::client::RdpeaiCaptureHandler;
use ironrdp_rdpsnd_native::capture::RdpeaiCaptureBackend;
use ironrdp_rdpsnd_native::cpal::RdpsndBackend;
use qemu_display::{AudioInHandler, AudioOutHandler, PCMInfo, Volume};
use std::borrow::Cow;
use std::collections::{HashMap, VecDeque};
use std::sync::mpsc::{Receiver, Sender, SyncSender, channel, sync_channel};
use std::sync::{Arc, Mutex, MutexGuard};
use std::time::{Duration, Instant};

/// A guest that is silent for this long gives the loudspeaker back.
const IDLE: Duration = Duration::from_secs(3);

/// How many pieces of sound can wait for a loudspeaker that opens. The rest is
/// lost, and not late.
const BEHIND: usize = 64;

/// What the guest did not take of the microphone's sound, in packets. More would
/// only be late.
const WAITING: usize = 20;

/// 16-bit samples are what QEMU has for the sound card that Corral adds.
fn format(info: &PCMInfo) -> Option<AudioFormat> {
    let known = info.bits == 16 && info.is_signed && !info.is_float && !info.be;
    let known = known && (1..=2).contains(&info.nchannels) && (8000..=192_000).contains(&info.freq);
    known.then(|| {
        let block = u16::from(info.nchannels) * 2;
        AudioFormat {
            format: WaveFormat::PCM,
            n_channels: info.nchannels.into(),
            n_samples_per_sec: info.freq,
            n_avg_bytes_per_sec: info.freq * u32::from(block),
            n_block_align: block,
            bits_per_sample: 16,
            data: None,
        }
    })
}

enum Play {
    Wave(AudioFormat, Vec<u8>),
    Volume(VolumePdu),
}

/// Plays on a thread of its own, because a device can take long to open.
fn play(rx: &Receiver<Play>) {
    let mut device = RdpsndBackend::new();
    let mut open = false;
    loop {
        let next = if open {
            rx.recv_timeout(IDLE).ok()
        } else {
            rx.recv().ok()
        };
        match next {
            Some(Play::Wave(format, data)) => {
                device.wave(&format, 0, Cow::Owned(data));
                open = true;
            }
            Some(Play::Volume(v)) => device.set_volume(v),
            None if open => {
                device.close();
                open = false;
            }
            None => return,
        }
    }
}

pub struct Player {
    streams: HashMap<u64, AudioFormat>,
    out: SyncSender<Play>,
}

impl Player {
    pub fn new() -> Self {
        let (out, rx) = sync_channel(BEHIND);
        std::thread::spawn(move || play(&rx));
        Self {
            streams: HashMap::new(),
            out,
        }
    }
}

fn volume(v: &Volume) -> VolumePdu {
    let side = |i: usize| match v.volume.get(i).or(v.volume.first()) {
        _ if v.mute => 0,
        Some(v) => u16::from(*v) * 257,
        None => u16::MAX,
    };
    VolumePdu {
        volume_left: side(0),
        volume_right: side(1),
    }
}

#[async_trait::async_trait]
impl AudioOutHandler for Player {
    async fn init(&mut self, id: u64, info: PCMInfo) {
        if let Some(f) = format(&info) {
            self.streams.insert(id, f);
        }
    }

    async fn fini(&mut self, id: u64) {
        self.streams.remove(&id);
    }

    async fn set_enabled(&mut self, _: u64, _: bool) {}

    async fn set_volume(&mut self, _: u64, v: Volume) {
        let _ = self.out.try_send(Play::Volume(volume(&v)));
    }

    async fn write(&mut self, id: u64, data: Vec<u8>) {
        if let Some(f) = self.streams.get(&id) {
            let _ = self.out.try_send(Play::Wave(f.clone(), data));
        }
    }
}

#[derive(Default)]
struct Heard {
    packets: VecDeque<Vec<u8>>,
    /// How much of the first packet is taken.
    taken: usize,
    /// When the microphone last said something, and the bytes in 10 milliseconds.
    clock: Option<(Instant, usize)>,
    /// How much silence went to the guest since then.
    given: usize,
    started: bool,
}

impl Heard {
    fn put(&mut self, packet: Vec<u8>) {
        if self.packets.len() >= WAITING {
            self.packets.pop_front();
            self.taken = 0;
        }
        self.packets.push_back(packet);
        self.started = true;
    }

    /// What there is, and silence in place of a microphone that says nothing. A
    /// program in the guest fails when its time does not go on.
    fn read(&mut self, size: usize, now: Instant) -> Vec<u8> {
        let out = self.take(size);
        let Some((last, packet)) = &mut self.clock else {
            return out;
        };
        if !out.is_empty() {
            (*last, self.given) = (now, 0);
            return out;
        }
        let due = now.duration_since(*last).as_millis() as usize / 10 * *packet;
        // Linux waits only 100 milliseconds. A microphone that has started is late
        // now and then, and silence would be a gap in what it hears.
        let patience = if self.started { 8 * *packet } else { 0 };
        if due <= self.given + patience {
            return out;
        }
        let silence = (*packet).min(size);
        self.given += silence;
        vec![0; silence]
    }

    fn take(&mut self, size: usize) -> Vec<u8> {
        let mut out = Vec::with_capacity(size.min(1 << 16));
        while out.len() < size
            && let Some(first) = self.packets.front()
        {
            let end = first.len().min(self.taken + size - out.len());
            out.extend_from_slice(&first[self.taken..end]);
            self.taken = end;
            if end == first.len() {
                self.packets.pop_front();
                self.taken = 0;
            }
        }
        out
    }
}

/// Records only while a program in the guest does.
pub struct Microphone {
    streams: HashMap<u64, AudioFormat>,
    heard: Arc<Mutex<Heard>>,
    record: Sender<Option<AudioFormat>>,
}

fn lock(heard: &Mutex<Heard>) -> MutexGuard<'_, Heard> {
    heard.lock().unwrap_or_else(|e| e.into_inner())
}

impl Microphone {
    pub fn new() -> Self {
        let (record, rx) = channel::<Option<AudioFormat>>();
        let heard = Arc::<Mutex<Heard>>::default();
        let theirs = heard.clone();
        std::thread::spawn(move || {
            let mut device = RdpeaiCaptureBackend::new();
            for wanted in rx {
                device.close();
                *lock(&theirs) = Heard::default();
                if let Some(f) = wanted {
                    // 10 milliseconds.
                    let packet = f.n_samples_per_sec as usize / 100 * usize::from(f.n_block_align);
                    lock(&theirs).clock = Some((Instant::now(), packet));
                    let into = theirs.clone();
                    device.open(&f, &f, packet, Box::new(move |p| lock(&into).put(p)));
                }
            }
            device.close();
        });
        Self {
            streams: HashMap::new(),
            heard,
            record,
        }
    }
}

#[async_trait::async_trait]
impl AudioInHandler for Microphone {
    async fn init(&mut self, id: u64, info: PCMInfo) {
        if let Some(f) = format(&info) {
            self.streams.insert(id, f);
        }
    }

    async fn fini(&mut self, id: u64) {
        if self.streams.remove(&id).is_some() {
            let _ = self.record.send(None);
        }
    }

    async fn set_enabled(&mut self, id: u64, on: bool) {
        let wanted = self.streams.get(&id).filter(|_| on).cloned();
        let _ = self.record.send(wanted);
    }

    async fn set_volume(&mut self, _: u64, _: Volume) {}

    /// QEMU waits for this answer, so it never waits for the microphone.
    async fn read(&mut self, _: u64, size: u64) -> Vec<u8> {
        lock(&self.heard).read(usize::try_from(size).unwrap_or(0), Instant::now())
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn the_microphone_gives_what_it_has_and_forgets_what_is_late() {
        let mut h = Heard::default();
        assert!(h.take(4).is_empty());
        h.put(vec![1, 2, 3]);
        h.put(vec![4, 5, 6]);
        assert_eq!(
            (h.take(2), h.take(3), h.take(9)),
            (vec![1, 2], vec![3, 4, 5], vec![6])
        );
        (0..100).for_each(|i| h.put(vec![i]));
        assert_eq!(h.take(1000).len(), WAITING);
    }

    #[test]
    fn a_guest_without_a_microphone_records_silence_at_the_right_speed() {
        let start = Instant::now();
        let mut h = Heard {
            clock: Some((start, 4)),
            ..Heard::default()
        };
        assert!(h.read(100, start + Duration::from_millis(5)).is_empty());
        let second = start + Duration::from_secs(1);
        let all: usize = (0..1000).map(|_| h.read(100, second).len()).sum();
        assert_eq!(all, 100 * 4);
        h.put(vec![7; 8]);
        assert_eq!(h.read(100, second), [7; 8]);
        assert!(h.read(100, second + Duration::from_millis(80)).is_empty());
        assert!(!h.read(100, second + Duration::from_millis(90)).is_empty());
    }

    #[test]
    fn a_volume_without_channels_is_full_and_mute_is_silent() {
        let v = |mute, volume: &[u8]| {
            let v = super::volume(&Volume {
                mute,
                volume: volume.into(),
            });
            (v.volume_left, v.volume_right)
        };
        assert_eq!(v(false, &[]), (0xffff, 0xffff));
        assert_eq!(v(false, &[255, 0]), (0xffff, 0));
        assert_eq!(v(true, &[255, 255]), (0, 0));
    }
}
