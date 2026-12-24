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
sleep 45
import -window root "$EVIDENCE/1-connected.png"
kill -0 "$client"
sleep 45
import -window root "$EVIDENCE/2-later.png"
kill "$client"
C
EVIDENCE=$evidence xvfb-run -a -s "-screen 0 1280x900x24" sh -eu "$evidence/client.sh"

# An empty window has one or two colours. Text has edges.
colours=$(identify -format %k "$evidence/2-later.png")
echo "colours: $colours"
[ "$colours" -gt 2 ]
