#!/bin/sh
# Turns the display on for a VM, opens it with FreeRDP through Corral, types,
# and keeps two pictures. Needs a cluster with the images of display/.
set -eu
evidence=${EVIDENCE:-evidence}
ns=corral-display
mkdir -p "$evidence"
kubectl apply -f "$(dirname "$0")/vm.yaml"
corral display on screen --image localhost/corral-display:test
corral display off screen
corral display on screen --image localhost/corral-display:test
kubectl patch vm screen -n $ns --type merge -p '{"spec":{"runStrategy":"Always"}}'
kubectl wait vmi/screen -n $ns --for=condition=Ready --timeout=5m ||
	kubectl wait vmi/screen -n $ns --for=condition=Ready --timeout=2m
corral display status screen | tee "$evidence/status.txt"
grep -q "runs with the integrated display" "$evidence/status.txt"

corral display listen screen --addr 127.0.0.1:3390 >"$evidence/listen.txt" 2>&1 &
listen=$!
trap 'kill $listen 2>/dev/null || true' EXIT
until grep -q "RDP of screen" "$evidence/listen.txt"; do sleep 1; done

# The certificate is new at each start, and the way to it is Corral's own.
cat >"$evidence/client.sh" <<'C'
xfreerdp3 /v:127.0.0.1:3390 /u:x /p:x /cert:ignore /size:1024x768 >"$EVIDENCE/freerdp.txt" 2>&1 &
client=$!
shot() { import -window root "$EVIDENCE/$1.png"; }
# The points that differ between two pictures.
changed() { compare -metric AE "$EVIDENCE/$1.png" "$EVIDENCE/$2.png" null: 2>&1 | cut -d' ' -f1; }

# The guest starts. It waits for a name when there is text and it stays the
# same for 15 seconds. A cursor that blinks is 16 points.
convert -size 1280x900 xc:black "$EVIDENCE/0-black.png"
still=0
for _ in $(seq 60); do
	shot 1-before
	sleep 5
	kill -0 "$client"
	shot 1-connected
	if [ "$(changed 0-black 1-connected)" -gt 1000 ] && [ "$(changed 1-before 1-connected)" -lt 50 ]; then
		still=$((still + 1))
	else
		still=0
	fi
	[ $still -lt 3 ] || break
done
xdotool mousemove 500 400 click 1 type --delay 100 "hello from rdp"
sleep 5
shot 2-typed
kill "$client"
# The letters are on the screen, and nothing else is new.
points=$(changed 1-connected 2-typed)
echo "changed points: $points"
[ "$points" -gt 200 ] && [ "$points" -lt 5000 ]
C
EVIDENCE=$evidence xvfb-run -a -s "-screen 0 1280x900x24" sh -eu "$evidence/client.sh"
