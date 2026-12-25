# Runs inside the desktop that scripts/e2e-desktop.sh tests, as root. It answers
# the test over a virtio port. It is not on the disk, which is exactly what Corral
# made: QEMU gives it to systemd as a credential.
#
# That way in is from Bootables (https://github.com/tuna-os/bootables,
# scripts/vmshot.py and vm-show.sh, Apache-2.0).
#
# In a cluster, KubeVirt gives it to the desktop on a disk, and it is started with
# the argument "console".
#
# It says CORRAL-READY first: what the test sends before that is lost. Then one
# command per line. Each answer ends with the line CORRAL-END.
port=/dev/virtio-ports/org.corral.probe
PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin
export PATH
uid=1000

uptime_s() { cut -d. -f1 /proc/uptime; }
began=$(uptime_s)
login() { getent passwd "$uid" | cut -d: -f1; }
as_user() {
  runuser -u "$(login)" -- env "XDG_RUNTIME_DIR=/run/user/$uid" "DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/$uid/bus" "$@" 2>&1
}
sessions() { loginctl list-sessions --no-legend | awk '{ print $1 }'; }
of_session() { loginctl show-session "$1" -p "$2" --value 2>/dev/null; }

# wait_user: until GNOME runs for the person for 30 seconds.
wait_user() {
  since=
  while [ $(($(uptime_s) - began)) -lt 480 ]; do
    if pgrep -u "$uid" -x gnome-shell >/dev/null; then
      since=${since:-$(uptime_s)}
      [ $(($(uptime_s) - since)) -lt 30 ] || return 0
    else
      since=
    fi
    sleep 3
  done
  echo "timeout no GNOME of user $uid"
}

# wait_nobody: long enough that a sign-in would have come.
wait_nobody() {
  while [ $(($(uptime_s) - began)) -lt 150 ]; do sleep 3; done
}

denials() {
  {
    cat /var/log/audit/audit.log 2>/dev/null
    journalctl -b --no-pager -o cat _TRANSPORT=audit 2>/dev/null
    journalctl -b -k --no-pager -o cat 2>/dev/null
  } | grep 'avc: *denied' | sed 's/.*avc: *denied/denied/' | sort | uniq -c | sort -rn | sed 's/^ */avc /'
}

report() {
  sed -n 's/^PRETTY_NAME=/os /p' /etc/os-release
  echo "versions $(rpm -q gdm gnome-shell systemd selinux-policy spice-vdagent spice-webdavd avahi gvfs gvfs-fuse 2>/dev/null | tr '\n' ' ')"
  echo "image-version $(cat /usr/share/corral-e2e-version 2>/dev/null || echo 1)"
  echo "probe $(id -Z 2>/dev/null)"
  echo "selinux $(getenforce 2>/dev/null || echo none)"
  for unit in corral-home corral-session systemd-user-sessions gdm; do
    echo "unit $unit $(systemctl show -p ActiveState --value "$unit") $(systemctl show -p Result --value "$unit")"
  done
  for id in $(sessions); do
    echo "session $(of_session "$id" Name) $(of_session "$id" Class) $(of_session "$id" Type) $(of_session "$id" Active) $(of_session "$id" Service)"
  done
  echo "account $(getent passwd "$uid" | cut -d: -f1,3,4,6)"
  getent passwd | awk -F: '$3 >= 1000 && $3 < 60000 { print "person " $1 }'
  name=$(login)
  if [ -n "$name" ]; then
    echo "groups $(id -G "$name")"
    echo "shadow $(LOGIN=$name awk -F: '$1 == ENVIRON["LOGIN"] { print substr($2, 1, 1) }' /etc/shadow)"
    echo "home $(stat -c '%u:%g %a %C' "$(readlink -f /home/person)")"
    echo "home-mount $(findmnt -no SOURCE,FSTYPE,OPTIONS --target "$(readlink -f /home/person)")"
    # Gnome-keyring and oo7 both have this service. A shut keyring asks for a password.
    echo "keyring $(as_user busctl --user get-property org.freedesktop.secrets /org/freedesktop/secrets/collection/login org.freedesktop.Secret.Collection Locked | head -n 1)"
    echo "keyring-key $(sha256sum "$(readlink -f /home)/.corral-keyring" 2>/dev/null | cut -c1-16)"
    if as_user sudo -n true >/dev/null; then echo "sudo yes"; else echo "sudo no"; fi
  fi
  echo "gdm-login $(grep -h '^AutomaticLogin=' /etc/gdm/custom.conf /etc/gdm3/custom.conf 2>/dev/null | cut -d= -f2)"
  if pgrep -u "$uid" -x gnome-shell >/dev/null; then echo "shell yes"; else echo "shell no"; fi
  # Its user is the greeter's own, or the person.
  if pgrep -f '/gnome-initial-setup' >/dev/null; then echo "first-setup yes"; else echo "first-setup no"; fi
  if [ -e /run/nologin ]; then echo "nologin yes"; else echo "nologin no"; fi
  echo "session-disk $(blkid -o export /dev/disk/by-id/virtio-corral-session 2>/dev/null | tr '\n' ' ')"
  denials
  systemctl --failed --no-legend --plain | awk '{ print "failed " $1 }'
}

# lock_screen asks for the lock as an idle desktop and a menu do.
lock_screen() {
  for key in disable-lock-screen disable-log-out disable-user-switching; do
    echo "$key $(as_user gsettings get org.gnome.desktop.lockdown "$key") $(as_user gsettings writable org.gnome.desktop.lockdown "$key")"
  done
  echo "lock-enabled $(as_user gsettings get org.gnome.desktop.screensaver lock-enabled)"
  for id in $(sessions); do
    if [ "$(of_session "$id" Class)" = user ]; then loginctl lock-session "$id"; fi
  done
  sleep 8
  echo "locked $(as_user gdbus call --session --dest org.gnome.ScreenSaver --object-path /org/gnome/ScreenSaver --method org.gnome.ScreenSaver.GetActive)"
}

journal() {
  journalctl -b --no-pager -o short-monotonic -u corral-session -u corral-home -u systemd-user-sessions -u gdm | tail -n 150
  echo "--- warnings"
  journalctl -b --no-pager -o short-monotonic -p warning | tail -n 150
}

# search WORD: in names and in files, but not on the program's own command line.
# The word must be in no file of the image: Homebrew, for one, has files about an "Alice".
search() {
  { grep -rIlwi -e "$1" /etc /var/lib/AccountsService /home/; find /etc /home/ /var/lib /var/spool -xdev -iname "*$1*"; } 2>/dev/null | sed 's/^/found /'
}
write_note() {
  # shellcheck disable=SC2016 # $1 is for the inner shell
  as_user sh -c 'printf "%s" "$1" >"$HOME/corral-note" && sync' sh "$1"
}
read_note() { echo "note $(cat /home/person/corral-note 2>/dev/null)"; }

# goa PATH METHOD ARGUMENT...: a call of Online Accounts in the session of the person.
goa() {
  path=$1 method=$2
  shift 2
  as_user gdbus call --session --timeout 30 --dest org.gnome.OnlineAccounts \
    --object-path "/org/gnome/OnlineAccounts/$path" --method "org.gnome.OnlineAccounts.$method" "$@"
}
# A mail account needs no server to be added. GNOME keeps the account in the home
# folder and its password in the keyring.
add_account() {
  echo "online-added $(goa Manager Manager.AddAccount imap_smtp corral@example.invalid corral@example.invalid \
    "{'imap-password': <'corral-mail-password'>}" \
    "{'Id': 'corral', 'Enabled': 'true', 'EmailAddress': 'corral@example.invalid', 'ImapHost': 'imap.example.invalid', 'SmtpHost': 'smtp.example.invalid'}")"
}
# Online Accounts shows its accounts a moment after it starts.
read_account() {
  tries=0
  until found=$(goa Accounts/corral PasswordBased.GetPassword imap-password); do
    tries=$((tries + 1))
    [ "$tries" -lt 10 ] || break
    sleep 3
  done
  echo "online $found"
}

# In a cluster nobody can ask: the test only reads the log of the serial console.
# The mark tells these lines from others there.
if [ "${1:-}" = console ]; then
  {
    wait_user
    report
    read_note
    if [ "$(login)" != alicetest ]; then search alicetest; fi
    write_note "the desktop of $(login)"
    echo "# journal"
    journal
    echo CORRAL-END
  } >/run/corral-answers 2>&1
  # Only now: the login prompt on this console hangs up who had it open before.
  sed 's/^/corral| /' /run/corral-answers >/dev/ttyS0
  exit
fi

while :; do
  # A redirection that fails would end the shell.
  if [ ! -c "$port" ]; then sleep 1; continue; fi
  exec 3<>"$port"
  echo CORRAL-READY >&3
  while IFS= read -r line <&3; do
    word=${line#* }
    case $line in
      "wait user") wait_user ;;
      "wait nobody") wait_nobody ;;
      report) report ;;
      lock) lock_screen ;;
      journal) journal ;;
      "write "*) write_note "$word" ;;
      read) read_note ;;
      "add account") add_account ;;
      "read account") read_account ;;
      "search "*) search "$word" ;;
      off) echo "off"; systemctl --no-block poweroff ;;
      *) echo "unknown $line" ;;
    esac >&3 2>&1
    echo CORRAL-END >&3
  done
  # A read ends at once while nobody is at the other end.
  exec 3>&-
  sleep 1
done
