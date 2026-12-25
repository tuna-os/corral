#!/bin/sh
# Turns the display on for a VM, opens it with FreeRDP through Corral, types,
# and keeps the pictures. Then agent.sh, for a guest with an agent. Needs a
# cluster with the images of display/.
set -eu
evidence=${EVIDENCE:-evidence}
ns=corral-display
mkdir -p "$evidence"
kubectl apply -f "$(dirname "$0")/vm.yaml"
corral display on screen 2>"$evidence/on.txt" || { cat "$evidence/on.txt"; exit 1; }
cat "$evidence/on.txt"
# Corral could read which launcher the cluster uses.
if grep -q "cannot check" "$evidence/on.txt"; then exit 1; fi
corral display off screen
corral display on screen
sh "$(dirname "$0")/start.sh" screen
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

# Nobody hears the keys while the guest starts, so this tries again. Letters
# must come, and go when they are erased: a message of the guest does not do
# that. A cursor that blinks is 16 points.
convert -size 1280x900 xc:black "$EVIDENCE/0-black.png"
typed=no
end=$(($(date +%s) + 300))
while [ $typed = no ] && [ "$(date +%s)" -lt $end ]; do
	sleep 5
	kill -0 "$client"
	shot 1-connected
	[ "$(changed 0-black 1-connected)" -gt 1000 ] || continue
	# In the window: that of a text console is 720x400 only.
	xdotool mousemove 300 200 click 1 type --delay 100 "hello from rdp"
	sleep 2
	shot 2-typed
	xdotool key --delay 100 --repeat 14 BackSpace
	sleep 2
	shot 3-erased
	points=$(changed 1-connected 2-typed)
	left=$(changed 1-connected 3-erased)
	echo "changed points: $points, after erasing: $left"
	if [ "$points" -gt 200 ] && [ "$points" -lt 5000 ] && [ "$left" -lt 50 ]; then
		typed=yes
	fi
done
kill "$client"
[ $typed = yes ]
C
EVIDENCE=$evidence xvfb-run -a -s "-screen 0 1280x900x24" sh -eu "$evidence/client.sh"

# The display says how long ago the last key was, and no more. The sleep keeps
# the input of kubectl open until the answer is there.
pod=$(kubectl get pods -n $ns -l vm.kubevirt.io/name=screen --field-selector=status.phase=Running -o 'jsonpath={.items[0].metadata.name}')
idle() {
	sleep 10 | kubectl exec -i -n $ns "$pod" -c hook-sidecar-0 -- \
		corral-display connect --socket /var/run/kubevirt-hooks/display/idle.sock
}
sleep 15
before=$(idle)
echo "without input: $before"
echo "$before" | grep -Eqx 'idle-v1 [0-9]+'
[ "${before#* }" -ge 15000 ]
# A key starts the time anew.
cat >"$evidence/key.sh" <<'C'
xfreerdp3 /v:127.0.0.1:3390 /u:x /p:x /cert:ignore /size:1024x768 >"$EVIDENCE/idle-freerdp.txt" 2>&1 &
client=$!
trap 'kill $client 2>/dev/null || true' EXIT
sleep 10
xdotool mousemove 300 200 click 1 key shift
sleep 1
C
EVIDENCE=$evidence xvfb-run -a -s "-screen 0 1280x900x24" sh -eu "$evidence/key.sh"
after=$(idle)
echo "after a key: $after"
echo "$after" | grep -Eqx 'idle-v1 [0-9]+'
[ "${after#* }" -lt "${before#* }" ]

# Nobody allowed files for this VM.
if corral display send screen "$evidence/status.txt" 2>"$evidence/refused.txt"; then exit 1; fi
grep -q "does not take files" "$evidence/refused.txt"
kubectl patch vm screen -n $ns --type merge -p '{"spec":{"runStrategy":"Halted"}}'

corral display on agent --clipboard --files
sh "$(dirname "$0")/start.sh" agent
sh "$(dirname "$0")/agent.sh"
