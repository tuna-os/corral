#!/bin/bash
# `corral sunshine setup` and `stream` against a real KubeVirt VM
# (.github/workflows/sunshine-live.yml). The argument is corral-sunshine, built
# with CGO_ENABLED=0.
#
# It needs a kind cluster with KubeVirt as the current kubectl context, a static
# kubectl, virtctl, docker, jq, and sudo for a route to the pods.
#
# The VM gets only what a computer with a desktop has: a user with an SSH key and
# sudo, a user manager that runs, and a display (Xvfb). `setup` installs
# Sunshine and creates its account. There is no GPU.
set -euo pipefail
shopt -s inherit_errexit
# A failure inside wait_for, which hides output, must still reach the log.
exec 3>&1 4>&2

plugin=$(realpath "$1")
here=$(dirname "$(realpath "$0")")
# Fedora Cloud 44, the release of 2026-04-29 (tag 44-2604290212).
image=quay.io/containerdisks/fedora@sha256:1217dcc8c58dbc3ca08e0323929b86f609506121adb01d0fd892232f2c0544f6
# Sunshine's unit, in the package that setup installs.
unit=app-dev.lizardbyte.app.Sunshine.service
# In /tmp, so that no parent folder is one that Corral refuses for SSH files.
work=$(mktemp -d /tmp/sunshine-vm.XXXXXX)
export XDG_CONFIG_HOME="$work/config" XDG_CACHE_HOME="$work/cache"
mkdir "$XDG_CONFIG_HOME" "$XDG_CACHE_HOME"
address=
forward=

guest() {
	ssh -F /dev/null -i "$work/key" -o IdentitiesOnly=yes -o BatchMode=yes -o ConnectTimeout=10 \
		-o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR \
		"tester@$address" "$@"
}

journal() {
	guest "sudo -n journalctl --no-pager _SYSTEMD_USER_UNIT=$unit"
}

finish() {
	status=$?
	set +e
	exec >&3 2>&4
	if [ "$status" != 0 ] && [ -n "$address" ]; then
		echo "::group::Sunshine's journal in the guest"
		journal | tail -n 200 | cut -c1-300
		echo "::endgroup::"
		echo "::group::The guest"
		guest "cloud-init status --long; systemctl status xvfb.service --no-pager
			XDG_RUNTIME_DIR=/run/user/\$(id -u) systemctl --user status $unit --no-pager
			sudo -n tail -n 80 /var/log/cloud-init-output.log"
		echo "::endgroup::"
		echo "::group::Moonlight"
		tail -n 150 "$work/moonlight.log" | cut -c1-300
		echo "::endgroup::"
	fi
	[ -z "$forward" ] || kill "$forward"
	docker rm --force moonlight >/dev/null 2>&1
	rm -rf "$work"
	exit "$status"
}
trap finish EXIT

fail() {
	echo "FAILED: $*" >&4
	exit 1
}

# wait_for <seconds> <what> <command...>
wait_for() {
	local end=$((SECONDS + $1)) what=$2
	shift 2
	until "$@" >/dev/null 2>&1; do
		[ "$SECONDS" -lt "$end" ] || fail "no $what"
		sleep 5
	done
	echo "ok: $what"
}

ssh-keygen -q -t ed25519 -N '' -f "$work/key"
cat >"$work/userdata" <<CLOUD
#cloud-config
users:
  - name: tester
    shell: /bin/bash
    sudo: "ALL=(ALL) NOPASSWD:ALL"
    ssh_authorized_keys: ["$(cat "$work/key.pub")"]
write_files:
  # The user manager, and so Sunshine's service, gets this as a desktop would.
  - path: /etc/environment.d/90-display.conf
    content: "DISPLAY=:99\n"
  - path: /etc/systemd/system/xvfb.service
    content: |
      [Service]
      User=tester
      ExecStart=/usr/bin/Xvfb :99 -screen 0 1280x720x24
      Restart=on-failure
      [Install]
      WantedBy=multi-user.target
packages: [xorg-x11-server-Xvfb]
runcmd:
  - [systemctl, enable, --now, xvfb.service]
  - [loginctl, enable-linger, tester]
CLOUD

kubectl create namespace vms
kubectl -n vms create secret generic desk-userdata --from-file=userdata="$work/userdata"
# No graphics device: the only display is Xvfb, so Sunshine captures that one.
kubectl apply -n vms -f - <<VM
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata:
  name: desk
spec:
  runStrategy: Always
  template:
    metadata:
      labels:
        vm.kubevirt.io/name: desk
    spec:
      domain:
        cpu:
          cores: 4
        memory:
          guest: 4Gi
        devices:
          autoattachGraphicsDevice: false
          disks:
            - name: root
              disk: {bus: virtio}
            - name: cloudinit
              disk: {bus: virtio}
          interfaces:
            - name: default
              masquerade: {}
      networks:
        - name: default
          pod: {}
      volumes:
        - name: root
          containerDisk:
            image: $image
        - name: cloudinit
          cloudInitNoCloud:
            secretRef:
              name: desk-userdata
VM
kubectl -n vms wait vmi/desk --for=create --timeout=2m
kubectl -n vms wait vmi/desk --for=condition=Ready --timeout=10m
kubectl -n vms wait vmi/desk --for=jsonpath='{.status.phase}'=Running --timeout=2m

# The pod's address leads to the VM, every port of it. kind's node routes it.
node=$(docker inspect -f '{{.NetworkSettings.Networks.kind.IPAddress}}' kind-control-plane)
sudo ip route replace 10.244.0.0/16 via "$node"
address=$(kubectl -n vms get vmi desk -o jsonpath='{.status.interfaces[0].ipAddress}')

wait_for 600 "SSH in the guest" guest true
# Exit code 2 is "done, with warnings".
guest 'cloud-init status --wait || [ $? = 2 ]'
# shellcheck disable=SC2016 # the guest's shell expands these
guest 'set -e
	export XDG_RUNTIME_DIR=/run/user/$(id -u)
	systemctl is-active --quiet xvfb.service
	systemctl --user show-environment | grep -qx DISPLAY=:99
	if rpm -q Sunshine; then exit 1; fi
	[ ! -e ~/.config/sunshine ]' || fail "the guest is not as the test needs it"

run_setup() {
	timeout 900 "$plugin" setup desk --namespace vms --user tester --identity "$work/key"
}

# check_setup checks what one run of setup must leave behind.
check_setup() {
	guest "XDG_RUNTIME_DIR=/run/user/\$(id -u) systemctl --user is-active $unit" || fail "the service is not active"

	local files=("$XDG_CONFIG_HOME"/corral/sunshine/*.json)
	[ "${#files[@]}" = 1 ] && [ -f "${files[0]}" ] || fail "no settings file"
	settings=${files[0]}
	[ "$(stat -c %a "$settings")" = 600 ] || fail "others can read the settings file"

	virtctl port-forward -n vms vmi/desk 47990:47990 >"$work/forward.log" 2>&1 &
	forward=$!
	wait_for 60 "Sunshine's API through virtctl" curl -sk --max-time 5 -o /dev/null https://127.0.0.1:47990/
	local served saved code
	served=$(openssl s_client -connect 127.0.0.1:47990 </dev/null 2>/dev/null |
		openssl x509 -noout -fingerprint -sha256 | cut -d= -f2 | tr -d : | tr A-F a-f)
	saved=$(jq -r .fingerprint "$settings" | tr -d : | tr A-F a-f)
	[ -n "$served" ] && [ "$served" = "$saved" ] || fail "saved fingerprint $saved, served $served"
	# The password goes to curl on standard input, so that nothing shows it.
	code=$(jq -r '"user = \"\(.user):\(.password)\""' "$settings" |
		curl -sk --max-time 30 -K - -o /dev/null -w '%{http_code}' https://127.0.0.1:47990/api/apps)
	[ "$code" = 200 ] || fail "the saved account does not sign in: HTTP $code"
	code=$(curl -sk --max-time 30 -u corral:wrong -o /dev/null -w '%{http_code}' https://127.0.0.1:47990/api/apps)
	[ "$code" = 401 ] || fail "a wrong password gets HTTP $code"
	kill "$forward"
	wait "$forward" || true
	forward=
	echo "ok: setup left a running service, the settings and an account that signs in"
}

# What tells one saved account from another, in the guest and here.
account() {
	guest 'grep -E "\"(username|salt|password)\"" ~/.config/sunshine/sunshine_state.json' | sha256sum
	jq -c '[.user, .password]' "$settings" | sha256sum
}

run_setup
check_setup
first=$(account)
run_setup
check_setup
[ "$(account)" = "$first" ] || fail "the second setup did not keep the account"
echo "ok: a second setup keeps the account"

# Moonlight runs in a Fedora container on this computer's network, with the
# settings that setup saved.
cp "$plugin" "$work/corral-sunshine"
kubectl config view --minify --raw --flatten >"$work/kubeconfig"
docker run --detach --name moonlight --network host \
	-v "$work:/work" \
	-v "$here/sunshine-moonlight.sh:/sunshine-moonlight.sh:ro" \
	-v "$(command -v kubectl):/usr/local/bin/kubectl:ro" \
	registry.fedoraproject.org/fedora:44 sleep infinity
docker exec moonlight bash /sunshine-moonlight.sh
docker exec moonlight useradd --non-unique --uid "$(id -u)" --create-home client
docker exec moonlight install -d -m 1777 /tmp/.X11-unix
docker exec --detach --user client moonlight Xvfb :99 -screen 0 1280x720x24
wait_for 30 "display for Moonlight" docker exec moonlight test -S /tmp/.X11-unix/X99

client() {
	docker exec --user client \
		--env HOME=/home/client --env DISPLAY=:99 \
		--env XDG_CONFIG_HOME=/work/config --env KUBECONFIG=/work/kubeconfig \
		moonlight "$@"
}
moonlight=/opt/moonlight/squashfs-root/AppRun

if client timeout 60 "$moonlight" list "$address" >/dev/null 2>&1; then
	fail "Moonlight is paired before the test paired it"
fi
# No standard input: nobody types a PIN.
client /work/corral-sunshine stream --moonlight "$moonlight" --vm desk --namespace vms "$address" \
	>"$work/moonlight.log" 2>&1 &
stream=$!

started() {
	kill -0 "$stream" 2>/dev/null || fail "stream ended"
	local log
	log=$(journal) &&
		grep -q "New streaming session started" <<<"$log" &&
		grep -q "CLIENT CONNECTED" <<<"$log"
}
wait_for 180 "stream session in Sunshine's journal" started
grep -q "you do not need to type the PIN" "$work/moonlight.log" || fail "stream did not pair"
apps=$(client timeout 60 "$moonlight" list "$address" 2>&1) || fail "moonlight list: $apps"
grep -q Desktop <<<"$apps" || fail "moonlight list shows no Desktop: $apps"
echo "ok: stream paired with no PIN and shows the desktop"
