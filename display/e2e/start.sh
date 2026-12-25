#!/bin/sh
# Starts a VM of the tests and waits until it runs. KubeVirt makes the instance a
# moment after the VM changed, and "kubectl wait" fails for one that is not there.
set -eu
ns=corral-display
kubectl patch vm "$1" -n $ns --type merge -p '{"spec":{"runStrategy":"Always"}}'
kubectl wait "vmi/$1" -n $ns --for=create --timeout=1m
kubectl wait "vmi/$1" -n $ns --for=condition=Ready --timeout=7m
