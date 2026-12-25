#!/bin/sh
# Shares a folder of this computer with a guest that has the real
# spice-webdavd, through Corral. The guest says on its serial console what it
# finds. It needs the VM of vm.yaml.
set -eu
evidence=${EVIDENCE:-evidence}
ns=corral-display
mkdir -p "$evidence"
dir=$(mktemp -d)
share=
trap 'kill $share 2>/dev/null || true; rm -rf "$dir"' EXIT
corral display on folder --folder --printer # printer.sh goes on with this VM
kubectl patch vm folder -n $ns --type merge -p '{"spec":{"runStrategy":"Always"}}'
kubectl wait vmi/folder -n $ns --for=condition=Ready --timeout=5m

# Waits until the guest said a line this many times.
says() {
	end=$(($(date +%s) + $1))
	until kubectl logs -n $ns -l vm.kubevirt.io/name=folder -c guest-console-log --tail=-1 |
		tr -d '\r' >"$evidence/folder-console.txt" && [ "$(grep -cF -- "$3" "$evidence/folder-console.txt")" -ge "$2" ]; do
		[ "$(date +%s)" -lt $end ] || { echo "the guest did not say: $3" >&2; return 1; }
		sleep 2
	done
	echo "the guest says: $3"
}
says 300 1 GUEST-READY

echo "report one" >"$dir/note.txt"
head -c 30000000 /dev/urandom >"$dir/big.bin"
sum=$(sha256sum <"$dir/big.bin" | cut -d' ' -f1)
corral display share folder "$dir" 2>"$evidence/folder-share.txt" &
share=$!
says 60 1 "GUEST-FOLDER report one"
says 60 1 "GUEST-WRITES HTTP/1.1 403"
says 120 1 "GUEST-BIG $sum"
[ ! -e "$dir/guest.txt" ]
# A VM takes one folder at a time.
if corral display share folder "$dir" 2>"$evidence/folder-second.txt"; then exit 1; fi
grep -q "shares a folder or a printer with this VM already" "$evidence/folder-second.txt"

# The folder is gone with the command. Before it came, there was none either.
gone=$(grep -cF "GUEST-FOLDER (nothing)" "$evidence/folder-console.txt" || true)
kill -INT $share
wait $share
says 60 $((gone + 1)) "GUEST-FOLDER (nothing)"

echo "report two" >"$dir/note.txt"
corral display share folder "$dir" --write 2>"$evidence/folder-write.txt" &
share=$!
says 60 1 "GUEST-FOLDER report two"
says 60 1 "GUEST-WRITES HTTP/1.1 201"
[ "$(cat "$dir/guest.txt")" = "from the guest" ]
