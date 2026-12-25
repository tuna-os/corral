#!/bin/sh
# Sends a file to the guest of display/e2e/guest and copies text both ways,
# with FreeRDP through Corral. The VM runs already. The guest says what
# arrives on its serial console.
set -eu
evidence=${EVIDENCE:-evidence}
ns=corral-display
mkdir -p "$evidence"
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
until grep -q "RDP of agent" "$evidence/agent-listen.txt"; do kill -0 $listen; sleep 1; done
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
