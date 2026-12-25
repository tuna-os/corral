#!/bin/sh
# Sends a file to the guest of display/e2e/guest, hears its tone and copies text
# both ways, with FreeRDP through Corral. The client of the desktop apps must
# play the tone too. The VM runs already. The guest says what arrives on its
# serial console.
set -eu
evidence=${EVIDENCE:-evidence}
ns=corral-display
here=$(cd "$(dirname "$0")" && pwd)
mkdir -p "$evidence"
# Built before anything connects, so the compiler does not take the time of a wait.
(cd "$here/../../desktop" && cargo test --locked --no-run) >"$evidence/app-build.txt" 2>&1 ||
	{ tail -40 "$evidence/app-build.txt"; exit 1; }
corral display status agent | tee "$evidence/agent-status.txt"
grep -q "Allowed: clipboard, files" "$evidence/agent-status.txt"

# Waits for a line of the guest.
says() {
	end=$(($(date +%s) + $1))
	until kubectl logs -n $ns -l vm.kubevirt.io/name=agent -c guest-console-log --tail=-1 |
		tr -d '\r' >"$evidence/agent-console.txt" && grep -qF -- "$2" "$evidence/agent-console.txt"; do
		[ "$(date +%s)" -lt $end ] || { echo "the guest did not say: $2" >&2; return 1; }
		sleep 2
	done
	echo "the guest says: $2"
}
says 300 GUEST-READY

head -c 3000000 /dev/urandom >"$evidence/sent file.bin"
sum=$(sha256sum <"$evidence/sent file.bin" | cut -d' ' -f1)
corral display send agent "$evidence/sent file.bin"
says 60 "GUEST-FILE $sum sent file.bin"
rm "$evidence/sent file.bin"

corral display listen agent --addr 127.0.0.1:3391 >"$evidence/agent-listen.txt" 2>&1 &
listen=$!
trap 'kill $listen 2>/dev/null || true' EXIT
# A sound server with no sound card: what the viewer plays there can be recorded.
pulseaudio -n --exit-idle-time=-1 --load="module-null-sink sink_name=heard" \
	--load=module-native-protocol-unix >"$evidence/pulseaudio.txt" 2>&1 &
pulse=$!
trap 'kill $listen $pulse 2>/dev/null || true' EXIT
until pactl info >/dev/null 2>&1; do kill -0 $pulse; sleep 1; done
until grep -q "RDP of agent" "$evidence/agent-listen.txt"; do kill -0 $listen; sleep 1; done
# hears FILE PID: waits until the recording FILE has the tone, while PID runs.
# Silence is zeros. Half a second of loud samples is the tone of the guest.
cat >"$evidence/hears.sh" <<'C'
hears() {
	end=$(($(date +%s) + 60))
	until [ "$(od -An -v -td2 "$1" |
		awk '{ for (i = 1; i <= NF; i++) if ($i > 1000 || $i < -1000) n++ } END { print n + 0 }')" -gt 44100 ]; do
		kill -0 "$2" || return 1
		[ "$(date +%s)" -lt $end ] || { echo "the sound of the guest did not come" >&2; return 1; }
		sleep 2
	done
}
C
# shellcheck source=/dev/null
. "$evidence/hears.sh"

# The tone first: the guest stops it at the first text on the clipboard.
cat >"$evidence/hear.sh" <<'C'
. "$EVIDENCE/hears.sh"
xfreerdp3 /v:127.0.0.1:3391 /u:x /p:x /cert:ignore /size:1024x768 /dynamic-resolution /t:guest-window /sound:sys:pulse >"$EVIDENCE/agent-freerdp-sound.txt" 2>&1 &
client=$!
parec -d heard.monitor --raw --format=s16le --rate=44100 --channels=2 >"$EVIDENCE/heard.raw" &
record=$!
trap 'kill $client $record 2>/dev/null || true' EXIT
sleep 10
hears "$EVIDENCE/heard.raw" $client
echo "the viewer hears the guest"
# Nothing of this client is left to play when the next recording starts.
kill $client $record
wait $client $record || true
C
EVIDENCE=$evidence xvfb-run -a sh -eu "$evidence/hear.sh"

# The same with the client of the desktop apps. It plays through ALSA, whose
# default device here is the sound server.
dir=$(mktemp -d)
app='' recording='' socket=''
trap 'kill $listen $pulse $app $recording $socket 2>/dev/null || true; rm -rf "$dir"' EXIT
printf '<confdir:alsa.conf>\npcm.!default { type pulse }\nctl.!default { type pulse }\n' >"$dir/alsa.conf"
socat "UNIX-LISTEN:$dir/rdp.sock,fork" TCP:127.0.0.1:3391 &
socket=$!
until [ -S "$dir/rdp.sock" ]; do kill -0 $socket; sleep 1; done
parec -d heard.monitor --raw --format=s16le --rate=44100 --channels=2 >"$evidence/heard-app.raw" &
recording=$!
(cd "$here/../../desktop" &&
	ALSA_CONFIG_PATH=$dir/alsa.conf DISPLAY_SOCKET=$dir/rdp.sock SOUND_STOP=$dir/stop \
		exec cargo test --locked real_sound -- --ignored --nocapture) >"$evidence/app-sound.txt" 2>&1 &
app=$!
hears "$evidence/heard-app.raw" $app || { tail -40 "$evidence/app-sound.txt"; exit 1; }
: >"$dir/stop"
wait $app || { tail -40 "$evidence/app-sound.txt"; exit 1; }
echo "the client of the apps plays the guest's sound"
kill $recording $socket
app='' recording='' socket=''

cat >"$evidence/copy.sh" <<'C'
xfreerdp3 /v:127.0.0.1:3391 /u:x /p:x /cert:ignore /size:1024x768 /dynamic-resolution /t:guest-window +clipboard >"$EVIDENCE/agent-freerdp.txt" 2>&1 &
client=$!
trap 'kill $client 2>/dev/null || true' EXIT
sleep 10
kill -0 $client
printf 'hello from the viewer: äö' | xclip -selection clipboard -i >/dev/null 2>&1
end=$(($(date +%s) + 60))
until [ "$(timeout 5 xclip -selection clipboard -o 2>/dev/null)" = "the guest has: hello from the viewer: äö" ]; do
	[ "$(date +%s)" -lt $end ] || { echo "the text of the guest did not come" >&2; exit 1; }
	sleep 2
done
echo "the viewer has the text of the guest"
# The guest shows a text console only, which cannot get larger than 1280x800.
for size in "1100 700" "900 600"; do
	# shellcheck disable=SC2086 # two words
	xdotool windowsize "$(xdotool search --name guest-window | tail -n 1)" $size
	sleep 8
done
C
EVIDENCE=$evidence xvfb-run -a sh -eu "$evidence/copy.sh"
says 10 "GUEST-CLIPBOARD hello from the viewer: äö"
says 10 "GUEST-SCREEN 1100x700"
says 10 "GUEST-SCREEN 900x600"
