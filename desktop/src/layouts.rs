//! Keyboards that a Remote Desktop guest can have: which key makes which
//! character. The tables come from the X keyboard data (xkeyboard-config). Where
//! Windows differs, they follow Windows, or leave the character out.

pub struct Layout {
    /// The name in the settings.
    pub id: &'static str,
    pub label: &'static str,
    /// The number that Windows gives it.
    pub code: u32,
    /// Keys in a row: the scan code of the first one, and the characters that
    /// they make alone, with Shift and with AltGr. A space means none.
    rows: &'static [(u8, &'static str, &'static str, &'static str)],
    /// Characters that need Space after the key. The number is as in [`Stroke`].
    dead: &'static [(char, u8, u8)],
}

/// How to type one character.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub struct Stroke {
    pub key: u8,
    /// 0 is the key alone, 1 is with Shift and 2 is with AltGr.
    pub level: u8,
    /// It appears only after Space.
    pub dead: bool,
}

impl Layout {
    pub fn named(id: &str) -> Option<&'static Layout> {
        LAYOUTS.iter().find(|l| l.id == id)
    }

    /// `None` if this keyboard has no key for it.
    pub fn stroke(&self, c: char) -> Option<Stroke> {
        let stroke = |key, level, dead| Stroke { key, level, dead };
        if c == ' ' {
            return Some(stroke(0x39, 0, false));
        }
        // A key alone is better than one with Shift.
        for level in 0..3 {
            for (first, plain, shift, alt_gr) in self.rows {
                let row = [plain, shift, alt_gr][level as usize];
                if let Some(n) = row.chars().position(|k| k == c) {
                    return Some(stroke(first + n as u8, level, false));
                }
            }
        }
        let (_, key, level) = self.dead.iter().find(|d| d.0 == c)?;
        Some(stroke(*key, *level, true))
    }
}

pub const LAYOUTS: &[Layout] = &[
    Layout {
        id: "us",
        label: "English (US)",
        code: 0x409,
        rows: &[
            (0x29, "`", "~", ""),
            (0x02, "1234567890-=", "!@#$%^&*()_+", ""),
            (0x10, "qwertyuiop[]", "QWERTYUIOP{}", ""),
            (0x1e, "asdfghjkl;'", "ASDFGHJKL:\"", ""),
            (0x2b, "\\zxcvbnm,./", "|ZXCVBNM<>?", ""),
        ],
        dead: &[],
    },
    Layout {
        id: "gb",
        label: "English (UK)",
        code: 0x809,
        rows: &[
            (0x29, "`", "¬", ""),
            (0x02, "1234567890-=", "!\"£$%^&*()_+", "   €"),
            (0x10, "qwertyuiop[]", "QWERTYUIOP{}", ""),
            (0x1e, "asdfghjkl;'", "ASDFGHJKL:@", ""),
            (0x2b, "#zxcvbnm,./", "~ZXCVBNM<>?", ""),
            (0x56, "\\", "|", ""),
        ],
        dead: &[],
    },
    Layout {
        id: "de",
        label: "German",
        code: 0x407,
        rows: &[
            (0x29, " ", "°", ""),
            (0x02, "1234567890ß ", "!\"§$%&/()=? ", "      {[]}\\"),
            (0x10, "qwertzuiopü+", "QWERTZUIOPÜ*", "@ €        ~"),
            (0x1e, "asdfghjklöä", "ASDFGHJKLÖÄ", ""),
            (0x2b, "#yxcvbnm,.-", "'YXCVBNM;:_", ""),
            (0x56, "<", ">", "|"),
        ],
        dead: &[('^', 0x29, 0), ('`', 0x0d, 1)],
    },
    Layout {
        id: "ch",
        label: "Swiss German",
        code: 0x807,
        rows: &[
            (0x29, "§", "°", ""),
            (0x02, "1234567890' ", "+\"*ç%&/()=? ", " @#   | ]}"),
            (0x10, "qwertzuiopü ", "QWERTZUIOPè!", "@ €       []"),
            (0x1e, "asdfghjklöä", "ASDFGHJKLéà", "          {"),
            (0x2b, "$yxcvbnm,.-", "£YXCVBNM;:_", "}"),
            (0x56, "<", ">", "\\"),
        ],
        dead: &[('^', 0x0d, 0), ('`', 0x0d, 1), ('~', 0x0d, 2)],
    },
    Layout {
        id: "fr",
        label: "French",
        code: 0x40c,
        rows: &[
            (0x29, "²", " ", ""),
            (0x02, "&é\"'(-è_çà)=", "1234567890°+", "  #{[| \\ @]}"),
            (0x10, "azertyuiop $", "AZERTYUIOP £", "  €"),
            (0x1e, "qsdfghjklmù", "QSDFGHJKLM%", "@"),
            (0x2b, "*wxcvbn,;:!", "µWXCVBN?./§", ""),
            (0x56, "<", ">", "|"),
        ],
        dead: &[('^', 0x1a, 0)],
    },
    Layout {
        id: "be",
        label: "Belgian French",
        code: 0x80c,
        rows: &[
            (0x29, "²", "³", ""),
            (0x02, "&é\"'(§è!çà)-", "1234567890°_", "|@#     {}\\"),
            (0x10, "azertyuiop $", "AZERTYUIOP *", "@ €       []"),
            (0x1e, "qsdfghjklmù", "QSDFGHJKLM%", ""),
            (0x2b, "µwxcvbn,;:=", "£WXCVBN?./+", ""),
            (0x56, "<", ">", "\\"),
        ],
        dead: &[('^', 0x1a, 0), ('`', 0x2b, 2), ('~', 0x35, 2)],
    },
    Layout {
        id: "es",
        label: "Spanish",
        code: 0x40a,
        rows: &[
            (0x29, "º", "ª", "\\"),
            (0x02, "1234567890'¡", "!\"·$%&/()=?¿", "|@#   {[]}\\"),
            (0x10, "qwertyuiop +", "QWERTYUIOP *", "@ €       []"),
            (0x1e, "asdfghjklñ ", "ASDFGHJKLÑ ", "          {"),
            (0x2b, "çzxcvbnm,.-", "ÇZXCVBNM;:_", "}"),
            (0x56, "<", ">", "|"),
        ],
        dead: &[('^', 0x1a, 1), ('`', 0x1a, 0)],
    },
    Layout {
        id: "it",
        label: "Italian",
        code: 0x410,
        rows: &[
            (0x29, "\\", "|", ""),
            (0x02, "1234567890'ì", "!\"£$%&/()=?^", "       []"),
            (0x10, "qwertyuiopè+", "QWERTYUIOPé*", "@ €       []"),
            (0x1e, "asdfghjklòà", "ASDFGHJKLç°", "         @#"),
            (0x2b, "ùzxcvbnm,.-", "§ZXCVBNM;:_", ""),
            (0x56, "<", ">", ""),
        ],
        dead: &[],
    },
    Layout {
        id: "pt",
        label: "Portuguese",
        code: 0x816,
        rows: &[
            (0x29, "\\", "|", ""),
            (0x02, "1234567890'«", "!\"#$%&/()=?»", " @    {[]}"),
            (0x10, "qwertyuiop+ ", "QWERTYUIOP* ", "@ €"),
            (0x1e, "asdfghjklçº", "ASDFGHJKLÇª", ""),
            (0x2b, " zxcvbnm,.-", " ZXCVBNM;:_", ""),
            (0x56, "<", ">", ""),
        ],
        dead: &[('^', 0x2b, 1), ('`', 0x1b, 1), ('~', 0x2b, 0)],
    },
    Layout {
        id: "se",
        label: "Swedish and Finnish",
        code: 0x41d,
        rows: &[
            (0x29, "§", "½", ""),
            (0x02, "1234567890+ ", "!\"#¤%&/()=? ", " @ $€ {[]}\\"),
            (0x10, "qwertyuiopå ", "QWERTYUIOPÅ ", "  €"),
            (0x1e, "asdfghjklöä", "ASDFGHJKLÖÄ", ""),
            (0x2b, "'zxcvbnm,.-", "*ZXCVBNM;:_", ""),
            (0x56, "<", ">", "|"),
        ],
        dead: &[('^', 0x1b, 1), ('`', 0x0d, 1), ('~', 0x1b, 2)],
    },
    Layout {
        id: "no",
        label: "Norwegian",
        code: 0x414,
        rows: &[
            (0x29, "|", "§", ""),
            (0x02, "1234567890+\\", "!\"#¤%&/()=? ", " @ $  {[]}"),
            (0x10, "qwertyuiopå ", "QWERTYUIOPÅ ", "@ €"),
            (0x1e, "asdfghjkløæ", "ASDFGHJKLØÆ", ""),
            (0x2b, "'zxcvbnm,.-", "*ZXCVBNM;:_", ""),
            (0x56, "<", ">", ""),
        ],
        dead: &[('^', 0x1b, 1), ('`', 0x0d, 1), ('~', 0x1b, 2)],
    },
    Layout {
        id: "dk",
        label: "Danish",
        code: 0x406,
        rows: &[
            (0x29, "½", "§", ""),
            (0x02, "1234567890+ ", "!\"#¤%&/()=? ", " @ $  {[]} |"),
            (0x10, "qwertyuiopå ", "QWERTYUIOPÅ ", "@ €"),
            (0x1e, "asdfghjklæø", "ASDFGHJKLÆØ", ""),
            (0x2b, "'zxcvbnm,.-", "*ZXCVBNM;:_", ""),
            (0x56, "<", ">", "\\"),
        ],
        dead: &[('^', 0x1b, 1), ('`', 0x0d, 1), ('~', 0x1b, 2)],
    },
    Layout {
        id: "pl",
        label: "Polish",
        code: 0x415,
        rows: &[
            (0x29, "`", "~", ""),
            (0x02, "1234567890-=", "!@#$%^&*()_+", ""),
            (0x10, "qwertyuiop[]", "QWERTYUIOP{}", "  ę     ó"),
            (0x1e, "asdfghjkl;'", "ASDFGHJKL:\"", "ąś      ł"),
            (0x2b, "\\zxcvbnm,./", "|ZXCVBNM<>?", " żźć  ń"),
        ],
        dead: &[],
    },
];

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn no_two_characters_share_a_key() {
        for l in LAYOUTS {
            let mut seen = std::collections::HashMap::new();
            let all = l.rows.iter().flat_map(|r| [r.1, r.2, r.3]).flat_map(str::chars);
            for c in all.chain(l.dead.iter().map(|d| d.0)).filter(|c| *c != ' ') {
                let s = l.stroke(c).unwrap();
                if let Some(other) = seen.insert(s, c) {
                    assert_eq!(other, c, "{}: {s:?}", l.label);
                }
            }
            for c in ('a'..='z').chain('A'..='Z').chain('0'..='9') {
                assert!(l.stroke(c).is_some_and(|s| s.level < 2), "{}: {c}", l.label);
            }
        }
    }

    #[test]
    fn keys_are_where_people_expect_them() {
        let at = |id, c| {
            Layout::named(id)
                .unwrap()
                .stroke(c)
                .map(|s| (s.key, s.level, s.dead))
        };
        for (id, c, want) in [
            ("us", '@', (0x03, 1, false)),
            ("us", '~', (0x29, 1, false)),
            ("gb", '£', (0x04, 1, false)),
            ("gb", '\\', (0x56, 0, false)),
            ("de", 'z', (0x15, 0, false)),
            ("de", '@', (0x10, 2, false)),
            ("de", 'ß', (0x0c, 0, false)),
            ("de", '€', (0x12, 2, false)),
            ("de", '^', (0x29, 0, true)),
            ("ch", '|', (0x08, 2, false)),
            ("fr", 'a', (0x10, 0, false)),
            ("fr", '1', (0x02, 1, false)),
            ("be", '{', (0x0a, 2, false)),
            ("es", '^', (0x1a, 1, true)),
            ("se", '$', (0x05, 2, false)),
            ("pl", 'ł', (0x26, 2, false)),
        ] {
            assert_eq!(at(id, c), Some(want), "{id} {c}");
        }
        assert_eq!(at("us", 'ß'), None);
    }
}
