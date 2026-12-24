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
use std::sync::mpsc::{Receiver, Sender, channel};
use std::sync::{Arc, Mutex, MutexGuard};
use std::time::Duration;

/// A guest that is silent for this long gives the loudspeaker back.
const IDLE: Duration = Duration::from_secs(3);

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
    out: Sender<Play>,
}

impl Player {
    pub fn new() -> Self {
        let (out, rx) = channel();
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
        let _ = self.out.send(Play::Volume(volume(&v)));
    }

    async fn write(&mut self, id: u64, data: Vec<u8>) {
        if let Some(f) = self.streams.get(&id) {
            let _ = self.out.send(Play::Wave(f.clone(), data));
        }
    }
}

#[derive(Default)]
struct Heard {
    packets: VecDeque<Vec<u8>>,
    /// How much of the first packet is taken.
    taken: usize,
}

impl Heard {
    fn put(&mut self, packet: Vec<u8>) {
        if self.packets.len() >= WAITING {
            self.packets.pop_front();
            self.taken = 0;
        }
        self.packets.push_back(packet);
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
                    // 10 milliseconds. Without a microphone the guest hears nothing.
                    let packet = f.n_samples_per_sec as usize / 100 * usize::from(f.n_block_align);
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
        lock(&self.heard).take(usize::try_from(size).unwrap_or(0))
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
