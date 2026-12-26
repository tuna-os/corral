# shellcheck shell=sh
# The guest's part of TestSharedFolderInAlmaLinux (sharedfolder_guest_test.go).
# It says what it finds on the serial port.
url=http://localhost:9843

say() { echo "CORRAL-ALMA $*" >/dev/ttyS0; }
check() { # NAME COMMAND...
	name=$1
	shift
	if "$@"; then say "PASS $name"; else say "FAIL $name"; fi
}
get() { curl -sf -m 20 "$url/$1"; }
status() { curl -s -m 20 -o /dev/null -w '%{http_code}' "$@"; }
# until_true SECONDS COMMAND...
until_true() {
	end=$(($(date +%s) + $1))
	shift
	until "$@"; do
		[ "$(date +%s)" -lt "$end" ] || return 1
		sleep 1
	done
}
no_webdavd() { ! PATH="$PATH:/usr/sbin" command -v spice-webdavd; }
has() { [ "$(get "$1")" = "$2" ]; }
gone() { ! get note.txt >/dev/null; }
# The service has no [Install] section, so only the udev rule can start it.
service() {
	systemctl is-active -q corral-shared-folder.service &&
		[ "$(systemctl is-enabled corral-shared-folder.service)" = static ]
}
denials() {
	{
		journalctl -b -k -o cat
		ausearch -m avc,user_avc -ts boot 2>/dev/null
	} | grep -E 'avc: +denied' | grep -E 'corral|shared-folder|python|vport|virtio|unconfined_service_t'
}
allowed() { ! denials >/dev/ttyS0; }
big() { [ "$(get big.bin | sha256sum | cut -d' ' -f1)" = "$(get big.sha256)" ]; }
list() { curl -sf -m 20 -X PROPFIND -H 'Depth: 1' "$url/" | grep -q note.txt; }

check no-spice-webdavd no_webdavd
check enforcing [ "$(getenforce)" = Enforcing ]
check service until_true 120 service
check read until_true 120 has note.txt "report one"
check list list
check read-big big
check read-only-put [ "$(status -X PUT --data-binary 'from the guest' "$url/guest.txt")" = 403 ]
say "AT write"

check read-again until_true 120 has note2.txt "report two"
check write [ "$(status -X PUT --data-binary 'from the guest' "$url/written.txt")" = 201 ]
say "AT close"

check gone until_true 120 gone
check selinux allowed
journalctl -b -o cat -u corral-shared-folder.service | tail -n 30 >/dev/ttyS0
say DONE
