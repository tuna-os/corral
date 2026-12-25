#!/bin/sh
# Asks the display of a VM how many seconds ago somebody last used it, the way
# Corral does. Prints the number, and fails for any other answer.
set -eu
ns=corral-display
of() { kubectl get pods -n $ns -l "vm.kubevirt.io/name=$1" --field-selector=status.phase=Running -o "jsonpath={.items[0].metadata.$2}"; }
pod=$(of "$1" name)
container=$(of "$1" 'annotations.corral\.dev/display')
# "connect" ends when its input does, so the input stays open for longer than an
# answer takes.
answer=$(sleep 8 | kubectl exec -i -n $ns "$pod" -c "$container" -- \
	corral-display connect --socket /var/run/kubevirt-hooks/display/idle.sock)
# One line, and nothing about what somebody typed.
echo "$answer" | grep -Ex 'idle [0-9]+' >/dev/null || { echo "not an answer: $answer" >&2; exit 1; }
echo "${answer#idle }"
