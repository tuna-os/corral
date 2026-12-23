//! Dialogs as data: a title, some text, fields and what to do. One view draws
//! them all, so every question looks and behaves the same.

use crate::state::State;
use rune::TextEdit;
use std::collections::BTreeMap;
use std::rc::Rc;

pub type Values = BTreeMap<&'static str, String>;
pub type Submit = Rc<dyn Fn(&mut State, &Values) -> Result<(), String>>;

pub enum Input {
    Text(TextEdit),
    /// Text that the screen does not show, such as a password.
    Secret(TextEdit),
    Area(TextEdit),
    Choice {
        options: Vec<(String, String)>,
        at: String,
    },
    Toggle(bool),
}

pub struct Field {
    pub key: &'static str,
    pub label: String,
    pub hint: String,
    pub input: Input,
    /// Shown only while another field has one of these values.
    pub when: Option<(&'static str, &'static [&'static str])>,
    pub required: bool,
}

pub struct Form {
    /// Tells an answer to an old dialog from an answer to this one.
    pub id: u64,
    pub title: String,
    pub text: Vec<String>,
    pub fields: Vec<Field>,
    pub submit: String,
    pub danger: bool,
    /// Text that a person must type before the button works.
    pub confirm: Option<(String, TextEdit)>,
    pub error: Option<String>,
    pub busy: bool,
    pub run: Submit,
}

impl Field {
    fn new(key: &'static str, label: &str, input: Input) -> Self {
        Self {
            key,
            label: label.into(),
            hint: String::new(),
            input,
            when: None,
            required: false,
        }
    }

    pub fn text(key: &'static str, label: &str, value: &str) -> Self {
        Self::new(key, label, Input::Text(TextEdit::new(value)))
    }

    pub fn secret(key: &'static str, label: &str) -> Self {
        Self::new(key, label, Input::Secret(TextEdit::new("")))
    }

    pub fn area(key: &'static str, label: &str) -> Self {
        Self::new(key, label, Input::Area(TextEdit::new("")))
    }

    pub fn toggle(key: &'static str, label: &str, on: bool) -> Self {
        Self::new(key, label, Input::Toggle(on))
    }

    /// The first option is the starting value unless `at` names another one.
    pub fn choice<K: Into<String>, L: Into<String>>(
        key: &'static str,
        label: &str,
        options: impl IntoIterator<Item = (K, L)>,
        at: &str,
    ) -> Self {
        let options: Vec<(String, String)> = options.into_iter().map(|(k, l)| (k.into(), l.into())).collect();
        let known = options.iter().any(|(k, _)| k == at);
        let at = if known {
            at.into()
        } else {
            options.first().map(|o| o.0.clone()).unwrap_or_default()
        };
        Self::new(key, label, Input::Choice { options, at })
    }

    pub fn hint(mut self, hint: &str) -> Self {
        self.hint = hint.into();
        self
    }

    pub fn when(mut self, key: &'static str, values: &'static [&'static str]) -> Self {
        self.when = Some((key, values));
        self
    }

    pub fn required(mut self) -> Self {
        self.required = true;
        self
    }

    pub fn value(&self) -> String {
        match &self.input {
            Input::Text(e) => e.text.trim().to_string(),
            Input::Area(e) | Input::Secret(e) => e.text.to_string(),
            Input::Choice { at, .. } => at.clone(),
            Input::Toggle(on) => on.to_string(),
        }
    }
}

impl Form {
    pub fn new(
        title: impl Into<String>,
        submit: &str,
        run: impl Fn(&mut State, &Values) -> Result<(), String> + 'static,
    ) -> Self {
        Self {
            id: 0,
            title: title.into(),
            text: Vec::new(),
            fields: Vec::new(),
            submit: submit.into(),
            danger: false,
            confirm: None,
            error: None,
            busy: false,
            run: Rc::new(run),
        }
    }

    pub fn text(mut self, text: impl Into<String>) -> Self {
        self.text.push(text.into());
        self
    }

    pub fn field(mut self, field: Field) -> Self {
        self.fields.push(field);
        self
    }

    pub fn danger(mut self) -> Self {
        self.danger = true;
        self
    }

    pub fn confirm(mut self, word: impl Into<String>) -> Self {
        self.confirm = Some((word.into(), TextEdit::new("")));
        self.danger()
    }

    pub fn shows(&self, field: &Field) -> bool {
        field.when.is_none_or(|(key, values)| {
            self.fields
                .iter()
                .find(|f| f.key == key)
                .is_some_and(|f| self.shows(f) && values.contains(&f.value().as_str()))
        })
    }

    /// The values of the fields that show. Hidden fields are left out.
    pub fn values(&self) -> Values {
        self.fields
            .iter()
            .filter(|f| self.shows(f))
            .map(|f| (f.key, f.value()))
            .collect()
    }

    pub fn confirmed(&self) -> bool {
        self.confirm
            .as_ref()
            .is_none_or(|(want, typed)| typed.text.trim() == want)
    }

    /// The first required field that is empty.
    pub fn missing(&self) -> Option<&str> {
        self.fields
            .iter()
            .find(|f| f.required && self.shows(f) && f.value().is_empty())
            .map(|f| f.label.as_str())
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn hidden_fields_are_not_required_and_not_sent() {
        let mut f = Form::new("t", "Go", |_, _| Ok(()))
            .field(Field::choice("source", "Source", [("a", "A"), ("b", "B")], ""))
            .field(Field::text("url", "URL", "").when("source", &["b"]).required());
        assert_eq!(f.missing(), None);
        assert!(!f.values().contains_key("url"));
        f.fields[0].input = Input::Choice {
            options: vec![],
            at: "b".into(),
        };
        assert_eq!(f.missing(), Some("URL"));
    }

    #[test]
    fn a_delete_waits_for_the_name() {
        let mut f = Form::new("t", "Delete", |_, _| Ok(())).confirm("web");
        assert!(f.danger && !f.confirmed());
        f.confirm.as_mut().unwrap().1 = TextEdit::new(" web ");
        assert!(f.confirmed());
    }
}
