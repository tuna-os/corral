//! Colours that come from one accent colour, dark or light enough to read.

/// Surfaces that text can sit on. The least helpful one of each theme.
const DARK: u32 = 0x2a2a2a;
const LIGHT: u32 = 0xefefef;

pub struct Accent {
    /// Buttons and other filled things.
    pub fill: u32,
    /// Text on `fill`.
    pub on_fill: u32,
    /// Links, focus rings and lines in charts.
    pub text: u32,
}

fn parts(c: u32) -> [f32; 3] {
    [16, 8, 0].map(|s| ((c >> s) & 0xff) as f32 / 255.0)
}

/// The luminance of WCAG 2.
fn luminance(c: u32) -> f32 {
    let [r, g, b] = parts(c).map(|v| {
        if v <= 0.04045 {
            v / 12.92
        } else {
            ((v + 0.055) / 1.055).powf(2.4)
        }
    });
    0.2126 * r + 0.7152 * g + 0.0722 * b
}

pub fn contrast(a: u32, b: u32) -> f32 {
    let (a, b) = (luminance(a) + 0.05, luminance(b) + 0.05);
    a.max(b) / a.min(b)
}

fn mix(c: u32, to: u32, part: f32) -> u32 {
    let (a, b) = (parts(c), parts(to));
    (0..3).fold(0, |n, i| {
        (n << 8) | ((a[i] + (b[i] - a[i]) * part) * 255.0).round() as u32
    })
}

/// Moves a colour towards another one until it stands out enough.
fn until(c: u32, to: u32, against: u32, want: f32) -> u32 {
    (0..=50)
        .map(|i| mix(c, to, i as f32 / 50.0))
        .find(|c| contrast(*c, against) >= want)
        .unwrap_or(to)
}

pub fn derive(accent: u32, dark: bool) -> Accent {
    if dark {
        let fill = until(accent, 0xffffff, DARK, 3.0);
        let ink = mix(fill, 0x000000, 0.9);
        Accent {
            fill,
            on_fill: if contrast(ink, fill) >= contrast(0xffffff, fill) {
                ink
            } else {
                0xffffff
            },
            text: until(accent, 0xffffff, DARK, 5.0),
        }
    } else {
        let fill = until(accent, 0x000000, 0xffffff, 4.6);
        Accent {
            fill,
            on_fill: 0xffffff,
            text: until(accent, 0x000000, LIGHT, 5.0),
        }
    }
}

pub const PRESETS: [(&str, &str); 6] = [
    ("Orange", "#f0883e"),
    ("Blue", "#3b82f6"),
    ("Green", "#22c55e"),
    ("Purple", "#a855f7"),
    ("Red", "#ef4444"),
    ("Amber", "#f59e0b"),
];

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn any_accent_gives_text_that_a_person_can_read() {
        assert!((contrast(0, 0xffffff) - 21.0).abs() < 0.01);
        let presets = PRESETS.iter().filter_map(|p| crate::config::colour(p.1));
        for c in presets.chain([0x000000, 0xffffff, 0x0000ff, 0xffff00, 0x808080]) {
            for (dark, surface) in [(true, DARK), (false, LIGHT)] {
                let a = derive(c, dark);
                assert!(
                    contrast(a.on_fill, a.fill) >= 4.5,
                    "{c:06x} dark={dark}: a button"
                );
                assert!(contrast(a.text, surface) >= 4.5, "{c:06x} dark={dark}: a link");
                assert!(
                    contrast(a.fill, surface) >= 3.0,
                    "{c:06x} dark={dark}: the shape of a button"
                );
            }
        }
    }
}
