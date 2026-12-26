#!/bin/sh
# Opens both monitors of a VM with two FreeRDP clients through Corral, each on
# an X server of its own. The guest of display/e2e/guest says on its serial
# console which outputs it has and what is typed. It needs the VM of agent.sh
# to run, which has no second monitor.
set -eu
evidence=${EVIDENCE:-evidence}
ns=corral-display
mkdir -p "$evidence"

# A VM that was not turned on with a second monitor says so.
if timeout 60 corral display listen agent --monitor 2 --addr 127.0.0.1:3394 2>"$evidence/monitors-refused.txt"; then exit 1; fi
grep -q "has no second monitor" "$evidence/monitors-refused.txt"

pids=
# Kept also when something fails: the pictures and what the display said.
end_all() {
	for d in 91 92; do
		import -display ":$d" -window root "$evidence/monitors-screen-$d.png" 2>/dev/null || true
	done
	kubectl logs -n $ns -l vm.kubevirt.io/name=monitors -c hook-sidecar-0 --tail=-1 \
		>"$evidence/monitors-sidecar.txt" 2>&1 || true
	# shellcheck disable=SC2086 # one word for each
	kill $pids 2>/dev/null || true
	kubectl patch vm monitors -n $ns --type merge -p '{"spec":{"runStrategy":"Halted"}}' || true
}
trap end_all EXIT

corral display on monitors --second-monitor
sh "$(dirname "$0")/start.sh" monitors

console() {
	kubectl logs -n $ns -l vm.kubevirt.io/name=monitors -c guest-console-log --tail=-1 |
		tr -d '\r' >"$evidence/monitors-console.txt"
}
# Waits until the command after the seconds succeeds.
until_() {
	end=$(($(date +%s) + $1))
	shift
	until "$@"; do
		[ "$(date +%s)" -lt $end ] || { echo "this did not happen: $*" >&2; return 1; }
		sleep 2
	done
}
says() { console && grep -qF -- "$1" "$evidence/monitors-console.txt"; }
# The last thing that the guest said about an output is this.
output() {
	console &&
		[ "$(grep "^GUEST-MONITOR $1 " "$evidence/monitors-console.txt" | tail -n 1)" = "GUEST-MONITOR $1 $2" ]
}
off() {
	console &&
		grep "^GUEST-MONITOR Virtual-2 " "$evidence/monitors-console.txt" | tail -n 1 | grep -q " disconnected"
}
until_ 300 says GUEST-READY
until_ 30 off

for n in 1 2; do
	corral display listen monitors --monitor $n --addr "127.0.0.1:339$((n + 3))" >"$evidence/monitors-listen-$n.txt" 2>&1 &
	pids="$pids $!"
	until_ 30 grep -q "RDP of monitors" "$evidence/monitors-listen-$n.txt"
	Xvfb ":9$n" -screen 0 1400x1000x24 >"$evidence/monitors-xvfb-$n.txt" 2>&1 &
	pids="$pids $!"
	until_ 30 env DISPLAY=":9$n" xdotool getmouselocation
done

window() { DISPLAY=":9$1" xdotool search --name "monitor-$1" | tail -n 1; }
# The size of the window of a client, as WIDTHxHEIGHT.
size() {
	DISPLAY=":9$1" xdotool getwindowgeometry "$(window "$1")" | sed -n 's/^ *Geometry: //p'
}
has_size() { [ "$(size "$1")" = "$2" ]; }
# Starts the client of a monitor at a size.
view() {
	DISPLAY=":9$1" xfreerdp3 "/v:127.0.0.1:339$(($1 + 3))" /u:x /p:x /cert:ignore "/size:$2" \
		/dynamic-resolution "/t:monitor-$1" >"$evidence/monitors-freerdp-$1.txt" 2>&1 &
	client=$!
	pids="$pids $client"
}

view 1 1024x768
first=$client
sleep 15
kill -0 $first
before=$(size 1)
console
mode=$(grep "^GUEST-MONITOR Virtual-1 " "$evidence/monitors-console.txt" | tail -n 1)
echo "the first viewer has $before, and the guest says: $mode"

view 2 900x600
second=$client
until_ 60 output Virtual-2 "connected 900x600"
until_ 30 has_size 2 900x600

# Keys of the second viewer reach the guest, and its console shows them.
# The pointer gives the window the keys, as there is no window manager.
DISPLAY=:92 xdotool mousemove 300 200 type --delay 100 "hello two"
sleep 5
import -display :92 -window "$(window 2)" "$evidence/monitors-second.png"
convert -size 900x600 xc:black "$evidence/monitors-black.png"
points=$(compare -metric AE "$evidence/monitors-black.png" "$evidence/monitors-second.png" null: 2>&1 | cut -d' ' -f1) || true
echo "points of the second picture that are not black: $points"
[ "$points" -gt 200 ]
DISPLAY=:92 xdotool key Return
until_ 60 says "GUEST-KEYS hello two"

# A new size of the second window goes to the second output only.
DISPLAY=:92 xdotool windowsize "$(window 2)" 1100 700
until_ 60 output Virtual-2 "connected 1100x700"

# The first viewer stayed, and nothing of its monitor changed.
kill -0 $first
[ "$(size 1)" = "$before" ]
[ "$(grep "^GUEST-MONITOR Virtual-1 " "$evidence/monitors-console.txt" | tail -n 1)" = "$mode" ]
import -display :91 -window "$(window 1)" "$evidence/monitors-first.png"

# The guest loses the second monitor when its viewer leaves.
kill $second
until_ 60 off
kill -0 $first
echo "both monitors of one VM work"
