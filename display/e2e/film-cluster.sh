#!/bin/sh
# The film of film.sh in a VM of a cluster, seen by the client of the desktop
# apps through Corral. The test compares the pictures with the exact ones, and
# says how many came as H.264. After run.sh, which makes the VM.
set -eu
evidence=${EVIDENCE:-evidence}
ns=corral-display
here=$(cd "$(dirname "$0")" && pwd)
mkdir -p "$evidence"
corral display on film
kubectl patch vm film -n $ns --type merge -p '{"spec":{"runStrategy":"Always"}}'
kubectl wait vmi/film -n $ns --for=condition=Ready --timeout=5m
dir=$(mktemp -d)
corral display listen film --addr 127.0.0.1:3392 >"$evidence/film-listen.txt" 2>&1 &
listen=$!
socat "UNIX-LISTEN:$dir/rdp.sock,fork" TCP:127.0.0.1:3392 &
socket=$!
trap 'kill $listen $socket 2>/dev/null || true; rm -rf "$dir"' EXIT
until grep -q "RDP of film" "$evidence/film-listen.txt" && [ -S "$dir/rdp.sock" ]; do kill -0 $listen; sleep 1; done
(cd "$here/../../desktop" &&
	DISPLAY_SOCKET=$dir/rdp.sock DISPLAY_H264=1 cargo test --locked real_film -- --ignored --nocapture) >"$evidence/film.txt" 2>&1 ||
	{ tail -40 "$evidence/film.txt"; exit 1; }
grep "of them H.264" "$evidence/film.txt"
kubectl patch vm film -n $ns --type merge -p '{"spec":{"runStrategy":"Halted"}}'
