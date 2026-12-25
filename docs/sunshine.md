# Game streams with Sunshine (experimental)

`corral-sunshine` starts a game stream from a VM in
[Moonlight](https://moonlight-stream.org), and pairs the two without a PIN to
type. It is Experimental ([levels](enterprise-readiness.md)): it is tested with
a fake Sunshine server and a fake Moonlight, not yet with a GPU guest.

You need:

- a VM with a GPU in which [Sunshine](https://github.com/LizardByte/Sunshine)
  runs and has an admin account. Corral does not install it yet;
- Moonlight on your computer;
- a network path from your computer to the VM's Sunshine ports.

The plugin is not in the marketplace yet. Build it from a checkout:

```bash
go build -o "${XDG_DATA_HOME:-$HOME/.local/share}/corral/plugins/corral-sunshine" ./cmd/corral-sunshine
```

Get the fingerprint of Sunshine's certificate. Do this in the guest, for example
on its console, so that no one on the network can give you another one. The
file is `credentials/cacert.pem` in Sunshine's configuration folder:

```bash
openssl x509 -noout -fingerprint -sha256 -in ~/.config/sunshine/credentials/cacert.pem
```

Then, on your computer:

```bash
export CORRAL_SUNSHINE_USER=admin
export CORRAL_SUNSHINE_FINGERPRINT=AB:CD:...   # the value after "Fingerprint="
read -rs CORRAL_SUNSHINE_PASSWORD && export CORRAL_SUNSHINE_PASSWORD
corral sunshine stream <address of the VM>
```

The first time, Moonlight opens a pairing window. Do not type anything there:
Corral sends the PIN to Sunshine and closes the window. Then the stream of the
desktop starts.

## Pair only on a network you trust

Sunshine's list of waiting pairing requests does not say which one is from your
Moonlight, so Corral sends the PIN to the request that appears after it starts
Moonlight. Corral stops if it sees two new requests at once, but it cannot
detect another client whose request arrives before yours. Releases v2026.516
and older have no list, so there Corral cannot detect another client at all.

A client that does this on purpose gets the PIN step that was meant for you, and
could use the 4-digit PIN's small range to try to get itself paired with the VM.
If a pairing fails for no clear reason, check the paired clients in Sunshine's
web page. Corral gives every request it answers the name `Corral`, so the name
does not show that a client is yours: if in doubt, unpair all and pair again.
