//! The first page: which server, and a token if it needs one.

use crate::api::{is_exposed, normalize_server};
use crate::state::State;
use rune::{El, Tx, col, el, text};
use rune_kit::{Button, ButtonVariant, Callout, Checkbox, Field, Kit, TextInput};

pub fn view(s: &State, k: &Kit) -> El {
    let c = &s.connect;
    let send = |s: &mut State, _: &mut Tx| s.sign_in();
    let exposed = normalize_server(&c.server.text).is_ok_and(|b| is_exposed(&b));
    let mut form = col()
        .w(400.0)
        .gap(16.0)
        .child(text("Connect to Corral").font(k.ty.body_medium).color(k.c.text_base).role("heading"))
        .child(
            text("On this computer, run “corral web” and use the address below. For another computer, enter its address.")
                .font(k.ty.small)
                .color(k.c.text_muted)
                .wrap(),
        )
        .child(
            Field::new()
                .label("Server")
                .control(
                    TextInput::new(&c.server)
                        .label("Server")
                        .width(None)
                        .on_edit(|s: &mut State| &mut s.connect.server)
                        .on_submit(send)
                        .build(k)
                        .key("server"),
                )
                .build(k),
        )
        .child(
            Field::new()
                .label("Token, if the server asks for one")
                .control(
                    TextInput::new(&c.token)
                        .label("Token")
                        .width(None)
                        .secure()
                        .placeholder("Leave empty to use the saved one")
                        .on_edit(|s: &mut State| &mut s.connect.token)
                        .on_submit(send)
                        .build(k)
                        .key("token"),
                )
                .build(k),
        )
        .child(
            Checkbox::new(c.remember)
                .label("Keep the token in this computer's credential store")
                .on_toggle(|s: &mut State| s.connect.remember = !s.connect.remember)
                .build(k)
                .key("remember"),
        )
        .child(
            Checkbox::new(s.config.auto_connect)
                .label("Connect to this server when the client starts")
                .on_toggle(|s: &mut State| s.config.auto_connect = !s.config.auto_connect)
                .build(k)
                .key("auto-connect"),
        );
    if exposed {
        form = form.child(
            Callout::warning()
                .title("This connection is not encrypted")
                .description("Other people on the network can read the token and everything you type in a console. Use https:// if the server has it.")
                .build(k),
        );
    }
    if let Some(e) = &c.error {
        form = form.child(
            Callout::danger()
                .title("Cannot connect")
                .description(e.clone())
                .build(k)
                .key("connect-error"),
        );
    }
    form = form.child(
        Button::new(if c.busy { "Connecting…" } else { "Connect" })
            .variant(ButtonVariant::Submit)
            .disabled(c.busy)
            .on_press(send)
            .build(k)
            .key("connect"),
    );
    el().w_full().h_full().center().child(form)
}
