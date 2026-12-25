#!/bin/sh
# Gives a guest a printer of this computer, through Corral and the real
# spice-webdavd. It needs CUPS here, and the VM that folder.sh started.
#
# The queue has a job of somebody else, and it is stopped, so the page of the guest
# stays in it.
set -eu
evidence=${EVIDENCE:-evidence}
ns=corral-display
mkdir -p "$evidence"
share=
trap 'kill $share 2>/dev/null || true' EXIT

says() {
	end=$(($(date +%s) + $1))
	until kubectl logs -n $ns -l vm.kubevirt.io/name=folder -c guest-console-log --tail=-1 |
		tr -d '\r' >"$evidence/printer-console.txt" && grep -qF -- "$2" "$evidence/printer-console.txt"; do
		[ "$(date +%s)" -lt $end ] || { echo "the guest did not say: $2" >&2; return 1; }
		sleep 2
	done
	echo "the guest says: $2"
}

# A queue of text for a printer that is not there.
sudo lpadmin -p hall -E -v socket://127.0.0.1:9 -m drv:///sample.drv/generic.ppd
sudo cupsdisable hall
echo "a secret of Carol" >"$evidence/carol.txt"
lp -U carol -d hall -t carol-secret "$evidence/carol.txt" | grep -q "hall-1 "

corral display printer folder ipp://localhost/printers/hall 2>"$evidence/printer-share.txt" &
share=$!
says 120 GUEST-PRINTED
grep GUEST- "$evidence/printer-console.txt" | tail -n 12
grep -q "GUEST-PRINTS .*PASS" "$evidence/printer-console.txt"
grep -q "GUEST-JOB .*= letter" "$evidence/printer-console.txt"
if grep -qi carol "$evidence/printer-console.txt"; then
	echo "the guest sees the job of somebody else" >&2
	exit 1
fi
grep -q "GUEST-CANCELS .*client-error-not-found" "$evidence/printer-console.txt"

# Both jobs are in the queue, and the page is what the guest sent. CUPS shows the
# owner of a job only to that person and to root.
sudo lpstat -o hall | tee "$evidence/printer-queue.txt"
grep -q "^hall-1 .*carol" "$evidence/printer-queue.txt"
grep -q "^hall-2 .*corral-guest" "$evidence/printer-queue.txt"
sudo grep -qx "a letter from the guest" /var/spool/cups/d00002-001
