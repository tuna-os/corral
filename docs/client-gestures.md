# Client gestures: what people expect from a VM frontend

**Status:** Proposal. No client follows all of it yet. See [Conformance](#conformance).
**Applies to:** the web dashboard, the experimental Rune client, and the
native clients in [#884](https://github.com/tuna-os/corral/issues/884).

A person who opens Corral has already used Proxmox, virt-manager, VMware or a
remote desktop app. This page says what their hands expect, so that every
Corral client answers in the same way. "Gesture" covers pointer, keyboard,
trackpad and touch.

Each rule has an ID, so a test or a review can name it. **Must** is required
for a client to conform. **Should** allows a documented exception.

## Principles

1. **The guest owns the input while its console has focus.** The client keeps
   back a short, fixed list of chords, and shows that list.
2. **There is always a way out.** A console never traps the keyboard.
3. **A gesture is a shortcut, never the only way.** Each one has a menu item
   or a button that does the same.
4. **Opening is free, and stopping is not.** No gesture stops, moves or
   deletes a guest without a step where the person can see what will happen.
5. **The platform wins on its own ground.** Window, tab and text gestures
   follow the platform. The rules below cover what is specific to VMs.

## Fleet: lists, tree and topology

| ID | Gesture | Result |
|----|---------|--------|
| F1 | Click a guest | **Must** select it and show its details. |
| F2 | Double-click a guest | **Must** open its console: graphical if it has one, otherwise the terminal. |
| F3 | Double-click a stopped guest or a template | **Must not** start it. Show the console page with a Start button. For a template, show the details. |
| F4 | Right-click a guest | **Must** open its action menu without changing the selection. |
| F5 | Right-click inside a multiple selection | **Must** open a menu for the whole selection, with the count in it. |
| F6 | `Ctrl`-click (`Cmd` on macOS), `Shift`-click | **Must** add one guest, or a range, to the selection in a list. |
| F7 | Long-press a guest (touch) | **Must** open the action menu. The menu has a Select item that starts multiple selection. |
| F8 | Middle-click a guest | **Should** open it in a new tab or window, where the client has them. |
| F9 | Arrow keys, `Home`, `End` | **Must** move between rows. `Enter` opens, and `Space` toggles the selection. |
| F10 | `Shift`+`F10` or the Menu key | **Must** open the action menu for the focused row. |
| F11 | `Delete` | **Should** open the delete dialog. It **must not** delete by itself. |
| F12 | `/` and `Ctrl`+`K` (`Cmd`+`K`) | **Must** focus the filter, and open the command palette. |

### Drag and drop

| ID | Drag | Result on drop |
|----|------|----------------|
| D1 | Guest to a node | **Must** open the migrate dialog with that node chosen. |
| D2 | Guest to a pool | **Must** move it at once. No guest is touched, and a second drag undoes it. |
| D3 | Guest to another backend | **Must** ask the server for a plan and show it. The guest stops for this move. |
| D4 | Several selected guests to one target | **Should** act on all of them, with one dialog. |
| D5 | Disk or ISO file to the page that lists disks | **Should** open the upload dialog with the file chosen. |
| D6 | Any drag | **Must** mark valid targets, give the reason on an invalid one, and cancel on `Esc`. |
| D7 | Any drag | **Must** have a menu item that does the same. |

## Power and removal

| ID | Rule |
|----|------|
| P1 | Start, resume and take snapshot **must** run at once. |
| P2 | Stop, restart, restore snapshot and host power-off **must** ask once, and the question names the guest. Restore and host power-off also say what is lost or stopped. |
| P3 | Delete **must** ask the person to type the guest's name. |
| P4 | A dialog that can destroy something **must not** have its destructive button focused when it opens. |
| P5 | An action on several guests **must** ask once with the count, and then name each guest that failed. |
| P6 | A single-letter shortcut **must** follow the same rules as the button. |

## Graphical console

### Focus and capture

| ID | Rule |
|----|------|
| C1 | A click in the console **must** give it focus. The same click also goes to the guest. |
| C2 | With an absolute pointer, which is what VNC sends, the pointer **must** leave the console freely. Only a relative pointer needs a capture. |
| C3 | While the console has focus, every key and chord **must** go to the guest, except the [reserved chords](#reserved-chords) and those the operating system does not give up. |
| C4 | The console **must** show that it has focus, and show how to release it. |
| C5 | When the console loses focus, the client **must** send a release for each key and button it still holds. Otherwise the guest keeps a stuck `Alt` after `Alt`+`Tab`. |
| C6 | A drag that starts in the console and ends outside it **must** still send the button release. |
| C7 | A disconnect **must** keep the last frame or a message in place, with a Reconnect button. |

### Reserved chords

| ID | Chord | macOS | Action |
|----|-------|-------|--------|
| R1 | Left `Ctrl`+left `Alt`, pressed and released alone | `Control`+`Option` | Release the keyboard and pointer |
| R2 | `Ctrl`+`Alt`+`Enter` | `Control`+`Command`+`F` | Enter or leave full screen |
| R3 | `Ctrl`+`Alt`+`End` | the same | Send `Ctrl`+`Alt`+`Del` |

- **R4.** Release **must** happen when the keys come up, and only if no other
  key was pressed. Then `Ctrl`+`Alt`+`F2` still reaches the guest.
- **R5.** `AltGr` **must not** release. Windows reports it as left `Ctrl` plus
  *right* `Alt`, so people who type `@` with it would lose the console.
- **R6.** The list **must** stay this short. Each chord on it is one that the
  guest cannot receive.
- **R7.** A Send keys menu **must** offer `Ctrl`+`Alt`+`Del`,
  `Ctrl`+`Alt`+`F1` to `F7`, `PrtSc`, and each reserved chord.
- **R8.** A client **should** let the person change R1.

### Pointer, wheel and zoom

| ID | Gesture | Result |
|----|---------|--------|
| Z1 | Wheel, or two-finger scroll on a trackpad | **Must** scroll in the guest, on both axes. |
| Z2 | `Ctrl`+wheel | **Must** go to the guest, where it zooms the application. |
| Z3 | Pinch, on a trackpad or on touch | **Must** zoom the client's view and send nothing to the guest. |
| Z4 | Drag while zoomed in | Goes to the guest. The view **must** pan when the pointer nears an edge, or with the touch gesture T5. |
| Z5 | Window resize | **Must** fit the screen to the window by default. 1:1 and Resize the guest are options. |

### Full screen

| ID | Rule |
|----|------|
| S1 | `Esc` **must** go to the guest. It is a key that guests need, for example in vim or in a firmware menu. |
| S2 | On entry, the client **must** show how to leave, for a few seconds. |
| S3 | The pointer at the top edge **must** reveal a bar with Leave, Send keys and the guest's name. |

### Clipboard

| ID | Rule |
|----|------|
| K1 | Paste as text **must** be a visible control. It types the clipboard into the guest. |
| K2 | The client **must not** send the clipboard to a guest unless the person asks. A guest can be hostile, and a clipboard often holds a password. |
| K3 | A file dropped on a console **must** be refused with a message, because Corral has no path to deliver it. |

## Terminal

| ID | Gesture | Result |
|----|---------|--------|
| X1 | Drag, double-click, triple-click | **Must** select text, a word, a line. |
| X2 | `Ctrl`+`C` | **Must** go to the guest as an interrupt, even with text selected. |
| X3 | `Ctrl`+`Shift`+`C` and `V` (`Cmd`+`C` and `V`) | **Must** copy and paste. |
| X4 | Middle-click on Linux | **Should** paste the primary selection. |
| X5 | Wheel | **Must** scroll the history, or go to a full-screen program that asks for the mouse. |
| X6 | Paste of more than one line | **Should** ask first, unless the guest turned on bracketed paste. Each line would run as a command. |
| X7 | `Ctrl`+`Shift`+`+` and `-` | **Should** change the text size. |

R1 to R8 apply here too.

## Several consoles at once

| ID | Rule |
|----|------|
| M1 | Click **must** give one tile the focus. Only that tile receives keys, and it is clearly marked. |
| M2 | Double-click on a tile's title **must** open that console alone. |
| M3 | The wheel over a tile without focus **must** scroll the page, not the guest. |

## Touch

Two modes, because each one fails at a job the other does well. A finger is
too wide for a desktop's small targets on a phone. Moving a cursor across a
tablet is slow.

| ID | Gesture | Direct mode | Trackpad mode |
|----|---------|-------------|---------------|
| T1 | Tap | Left click at that point | Left click at the cursor |
| T2 | Two-finger tap | Right click | Right click |
| T3 | Three-finger tap | Middle click | Middle click |
| T4 | One-finger drag | Drag with the left button | Move the cursor |
| T5 | Two-finger drag | Scroll in the guest | Scroll in the guest |
| T6 | Long-press | Right click | Hold the left button, to drag |
| T7 | Pinch | Zoom the view | Zoom the view |
| T8 | Three-finger drag | Pan the zoomed view | Pan the zoomed view |

- **T9.** Direct mode **must** be the default on tablets, and trackpad mode on
  phones. The switch is on the console bar, and the client remembers it.
- **T10.** A button **must** open the on-screen keyboard. Opening it must not
  cover the text cursor in the guest.
- **T11.** A key bar **must** offer `Esc`, `Tab`, `Ctrl`, `Alt`, the arrows and
  the function keys. A tap on a modifier holds it for the next key.
- **T12.** The client **must** leave the system's edge swipes alone.

## Access without gestures

These follow from [WCAG 2.2](https://www.w3.org/TR/WCAG22/):

| ID | Rule | Criterion |
|----|------|-----------|
| A1 | The way out of a console **must** be told to a screen reader when the console takes focus. | 2.1.2 No Keyboard Trap |
| A2 | Single-letter shortcuts **must** have an off switch. | 2.1.4 Character Key Shortcuts |
| A3 | Each multi-finger gesture **must** have a control that one finger can use. | 2.5.1 Pointer Gestures |
| A4 | An action **must** happen on release, so that moving away cancels it. | 2.5.2 Pointer Cancellation |
| A5 | Each drag **must** have a way to do it without dragging (D7). | 2.5.7 Dragging Movements |

A person without permission to change guests sees the same gestures for looking
around. Those that change something are absent, and do not fail after the fact.

## Platform differences

| Client | Difference |
|--------|------------|
| Web | The browser keeps some chords, such as `Ctrl`+`W`. In full screen, the Keyboard Lock API gives `Esc` and most of those to the page, in browsers that have it. In others, S1 cannot be met, so the client must say so. Most browsers report a trackpad pinch as `Ctrl`+wheel, so Z2 and Z3 look the same there: the web client may treat both as a zoom of the view. |
| GNOME | A Wayland client asks the compositor to pass on system shortcuts, and the person can refuse. |
| macOS | `Command` stays with the client. An option **should** send it to the guest as `Ctrl` or Super. |
| Windows | `Ctrl`+`Alt`+`Del` never reaches a client, so R3 and R7 are the only ways to send it. |

## Where the sources disagree

These are decisions, not facts about the field. Change them here first.

| Question | Practice | Decision |
|----------|----------|----------|
| Long-press on touch | noVNC: right click. UTM: hold the left button. | Both, one in each mode (T6). |
| Two-finger drag | noVNC: scroll. UTM: pan the view. | Scroll (T5). It matches a trackpad, and pan has T8. |
| Pinch | noVNC: `Ctrl`+wheel to the guest. UTM: zoom the view. | Zoom the view (Z3). `Ctrl`+wheel has no use on touch, and small text does. |
| Release chord | virt-viewer and VMware: `Ctrl`+`Alt`. Hyper-V: `Ctrl`+`Alt`+`Left`. VirtualBox: right `Ctrl`. | `Ctrl`+`Alt` (R1). Two tools share it, and many laptops have no right `Ctrl`. |
| Send `Ctrl`+`Alt`+`Del` | Hyper-V: `Ctrl`+`Alt`+`End`. VMware: `Ctrl`+`Alt`+`Insert`. VirtualBox: Host+`Del`. | `Ctrl`+`Alt`+`End` (R3). |

## Evidence

"Source" means that we read the code. "Secondary" means a search summary of
the vendor's documentation, because we could not open the page itself. Check a
secondary row before you rely on it.

| Interface | Evidence |
|-----------|----------|
| [noVNC](https://github.com/novnc/noVNC/blob/master/core/rfb.js) | **Source.** `_handleGesture` in `rfb.js`, and `gesturehandler.js`. A long-press takes 1 second. The build that Corral ships does the same for a long-press and a pinch. |
| [UTM](https://github.com/utmapp/UTM) | **Source.** `VMDisplayMetalViewController+Touch.m`, and the defaults in `Settings.bundle`. Each gesture can be changed. |
| [Proxmox VE](https://github.com/proxmox/pve-manager) | **Source.** `ResourceTree.js`: a double-click opens the console, except for a template. A right-click does not change the selection. AGPL: we take the decision and no code. |
| [virt-viewer](https://gitlab.com/virt-viewer/virt-viewer) | **Source** for the actions that can have a hotkey (its manual page). **Secondary** for the default `Ctrl`+`Alt`, and for release when the keys come up ([bug 1007877](https://bugzilla.redhat.com/show_bug.cgi?id=1007877)). |
| [VMware Workstation](https://docs.vmware.com/en/VMware-Workstation-Pro/17/com.vmware.ws.using.doc/GUID-6BEDAD0F-A1FC-4F85-8C62-27835C14356A.html) | **Secondary.** |
| [Hyper-V](https://learn.microsoft.com/en-us/windows-server/virtualization/hyper-v/virtual-machine-connection) | **Secondary.** |
| [VirtualBox](https://docs.oracle.com/en/virtualization/virtualbox/7.2/user/working-with-vms.html) | **Secondary.** |
| [Windows App](https://learn.microsoft.com/en-us/windows-app/input-keyboard-mouse-touch-pen) and [Screens](https://help.edovia.com/en/screens-5/features/cursor-control-modes-and-other-gestures) | **Secondary.** Both have the two touch modes or the pinch and two-finger tap above. |

The rules on `AltGr`, stuck keys, Keyboard Lock, Wayland and the default touch
mode for each device rest on general knowledge. No source above states them.

## Conformance

### Web dashboard

`scripts/ui-smoke.mjs` checks the rules marked with a star, in Chromium. For
the touch rules it sends touch events at the size of a phone and of a tablet,
and reads what goes to the guest. Nobody has tried them on a real device, or in
Safari or Firefox. The rest was read from the code. Rules not listed here are
not checked yet.

| Rule | Web dashboard |
|------|---------------|
| F1, F2\*, F3\*, F4\*, F5\*, F6\*, F9\*, F10, F11\*, F12\* | Present. |
| F7 | Present, with a Select item in the menu. |
| F8\* | Present, and in the menu as Open in a new tab. |
| D1, D2, D3, D6, D7 | Present. |
| D4\* | Present for nodes and pools. A backend takes one guest at a time, because each move has its own plan to read. |
| D5 | Present. A file dropped on the image library opens the upload dialog. |
| P1, P2\*, P3\*, P4\*, P5\*, P6\* | Present. |
| C4, C7, A1 | Present. The bar above the console says who has the keyboard and how to let go. |
| R1\*, R2\*, R3 to R7 | Present. |
| R8\* | Present, in Settings. The choices are left `Ctrl`+left `Alt`, right `Ctrl`, and left `Ctrl`+`Alt`+`Shift`. |
| Z2\*, Z3\*, Z4 | Present. A pinch is told from `Ctrl`+wheel by whether the key is down. |
| S1 | Present in browsers with Keyboard Lock. In others `Esc` leaves full screen, and the hint says so. |
| S2\*, S3 | Present. |
| K1, K2, K3 | Present. |
| X2, X3, X6, X7 | Present. |
| A2\* | Present, in Settings. |
| T1 to T5\*, T6, T7 to T11\*, A3\* | Present. A bar below the console has the keys and the one-finger controls. |
| M1 | A multiview tile takes no touch gestures of its own. Open the console for those. |

### Rune client

The experimental client in [`desktop/`](../desktop/README.md) was written from
this page. Tests cover the rules with a star. They send clicks, keys and
touches through the toolkit. The rest was tried by hand on Linux with a mouse
and a keyboard, or read from the code. Nobody has tried it on a touch screen.
These rules are open, or new:

| Rule | Rune client |
|------|-------------|
| F7\* | Present, with a Select item in the menu. |
| F8 | Present. The guest opens in its own window. |
| Z3\*, T1\* to T8\* | Present. |
| T9 | **Differs.** Direct mode is the default everywhere, because the client does not run on phones. |
| T10 | **Missing.** Rune has no call for the on-screen keyboard on a desktop. |
| T11\* | Present. The bar shows after the first touch, or always. |
| D2, D5, K3 | In the code, but not tried. |
| R8\* | Present, with the same choices as the web dashboard. |
| M1 | **Differs.** A tile only shows its guest. Open the console to type. |
| A1 | In the code, but not tried with a screen reader. |
