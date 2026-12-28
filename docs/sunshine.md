# Game streams with Sunshine (experimental)

`corral-sunshine` sets up [Sunshine](https://github.com/LizardByte/Sunshine) in
a VM, and starts a game stream from it in
[Moonlight](https://moonlight-stream.org), with no PIN to type. It is
Experimental ([levels](enterprise-readiness.md)): **nothing has run against a
GPU.** See [what is tested](#what-is-tested).

You need:

- a VM with a GPU and a desktop;
- Moonlight on your computer;
- a network path from your computer to the VM's Sunshine ports. Corral does not
  open ports, in the cluster or in the guest's firewall.

Install the plugin from the built-in marketplace (Linux only):

```bash
corral plugin install sunshine
```

## Set up the guest

```bash
corral sunshine setup <vm> --user <user> --identity ~/.ssh/id_ed25519
corral sunshine stream <address of the VM> --vm <vm>
```

`--namespace` and `--context` select the VM, for both commands.

Setup works only on a KubeVirt VM with package-based Fedora. It refuses other
guests, image-based (ostree or bootc) ones included, before it changes anything.
You need `ssh` and `virtctl` on your computer, and in the guest:

- SSH with a key, as the user of the desktop, not as root;
- `sudo` without a password, if Sunshine is not installed yet.

Setup:

1. installs `Sunshine` from LizardByte's signed `lizardbyte/stable` COPR, if it
   is not installed. A new Fedora release may have no stable build yet;
2. creates the admin account `corral` with a random password, if Sunshine has
   no account. It leaves an existing account alone, unless you give
   `--reset-account`;
3. enables and starts the Sunshine user service, and restarts it after it
   created an account. If no certificate appears, log in to the desktop of the
   guest and run setup again. It fails if Sunshine does not stay running;
4. reads the SHA-256 fingerprint of Sunshine's certificate over the SSH
   connection;
5. saves the account and the fingerprint for this VM in a file in `sunshine/`
   under Corral's configuration folder (`~/.config/corral`). Only you can read
   the file (mode 0600), and the password is in it as plain text.

You can run it again. If the guest shows no GPU, setup warns and continues.

If a run stops while it creates the account (the connection drops, you press
Ctrl-C, or Sunshine cannot save it), the guest may or may not have the new
password. If it has an account, the next run then asks for `--reset-account`.
Ctrl-C closes the SSH connection, but a step that already runs in the guest may
still finish.

The SSH connection pins the guest's host key the first time it sees it
(trust-on-first-use), as `corral cp` does. The fingerprint is only as good as
that first connection.

The password goes to the guest on standard input. But `sunshine --creds` takes
it only as an argument, so for that moment other users and processes in the
guest can see it in the process list.

## Start from the TUI

After `setup`, open the VM in `corral tui` and choose **Game stream (Moonlight,
experimental)**. The TUI closes and runs `stream` for that VM. You type no PIN.

The menu offers it only for a KubeVirt VM of your own (not from a peer) that is
running, has an IP address, and has settings that `setup` saved on this
computer, with the `sunshine` plugin already installed. The TUI installs
nothing.

Corral streams from the IP address it discovered for the VM. Your computer needs
a network path to that address. A pod network address usually has none from
outside the cluster: then run `corral sunshine stream <address> --vm <vm>` with
an address that you can reach.

The web UI has no button, because a browser cannot start Moonlight.

## Settings by hand

The variables below win over the saved settings. Use them for an account that
setup did not create, or for a Sunshine that you set up yourself. Without
`--vm`, `stream` uses only the variables.

Get the fingerprint in the guest, for example on its console, so that no one on
the network can give you another one:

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

## What is tested

Unit tests use a fake guest, a fake Sunshine server and a fake Moonlight.

The [Sunshine live](../.github/workflows/sunshine-live.yml) check runs when this
feature changes. It has two jobs, both with the real Sunshine from the
`lizardbyte/stable` COPR, a real Moonlight (the official AppImage, pinned by
SHA-256), a virtual X display and software encoding.

The first job runs in a Fedora container. It checks that:

- setup's probe and account scripts work: the account is saved, a second one
  replaces it, and an account that Sunshine cannot save is reported;
- the fingerprint that setup reads is the one `stream` accepts;
- `corral-sunshine stream` pairs Moonlight with no PIN typed, and
  `moonlight list` then works;
- the stream of the desktop starts a session in Sunshine.

The [Sunshine GPU](../.github/workflows/sunshine-gpu.yml) workflow, run by hand,
runs the same pairing and stream test in the first job's container on the GPU
runners, with the VA-API hardware encoder instead of software. NVENC is not
covered. For the streamed session only, the test also fails when Sunshine's log
does not show that encoder picked. Nothing has been confirmed on a GPU yet.

The second job boots a Fedora 44 cloud VM in a KubeVirt cluster. The VM has a
user with an SSH key, `sudo` and lingering, and Xvfb as its display. The job
checks that:

- `setup` over SSH installs Sunshine, creates its account and leaves the systemd
  user service active;
- only the owner can read the settings file, the saved fingerprint is that of
  the certificate that the VM serves, and the saved account signs in to
  Sunshine's API;
- a second `setup` succeeds and keeps the same account;
- `stream --vm`, from a Moonlight outside the VM, pairs with no PIN typed and
  starts a session.

It does not check:

- a GPU or hardware encoding;
- the Wayland or KMS capture of a real desktop, or the start of the service when
  a desktop session starts;
- the picture, the sound or the input of a stream;
- a real network: the cluster is on the same computer as Moonlight.
