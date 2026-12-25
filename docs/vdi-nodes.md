# Desktop pools and nodes

Corral adds and removes no nodes, and it has no code for clouds. Two other
programs do that: [Cluster Autoscaler](https://github.com/kubernetes/autoscaler/tree/master/cluster-autoscaler)
and [Karpenter](https://karpenter.sh). They look at the pods. A pod that fits on no
node is a reason to add one, and a node with little on it is a reason to remove
it. A desktop runs in a pod, so both also work for desktops.

This page is about [pools of VMs](vdi.md) and [pools of containers](vdi-ct-pools.md).

> **Not tried yet with a real autoscaler.** CI has one fixed node. It checks the
> marks on a real pod, and that a desktop which does not fit says so. The
> [test by hand](#a-test-by-hand) is still to be done.

## What Corral does

### It marks the pod of a desktop

Without a mark, an autoscaler can move the pods of a node away to save a machine.
For a desktop, that ends the session of a person. So the pod of each desktop has
two annotations:

| Annotation | For |
|---|---|
| `cluster-autoscaler.kubernetes.io/safe-to-evict: "false"` | Cluster Autoscaler |
| `karpenter.sh/do-not-disrupt: "true"` | Karpenter |

- **For a VM**, they are in `spec.template.metadata.annotations`. KubeVirt copies
  them to the pod at each start. Corral writes them when it makes a member, and
  again at each claim and each start through the pool. Another value there gets
  replaced.
- **For a container**, they are on the pod itself.
- **A desktop that is off has no pod**, so nothing of it holds a node. A free
  desktop of a VM pool that is off costs no machine.
- **A free container runs**, so it has the marks and holds its node too. A pool of
  containers with free members keeps nodes.

**Desktops of an older release of Corral** get the marks at their next claim or
start in the pool. Corral restarts nobody for them. To protect one that runs now,
mark its pod by hand:

```bash
kubectl annotate pod -n corral-vms -l vm.kubevirt.io/name=devpool-1 \
  cluster-autoscaler.kubernetes.io/safe-to-evict=false karpenter.sh/do-not-disrupt=true
```

The marks work only for programs that read them. They do not stop `kubectl drain`,
a cloud that takes back a cheap machine, or a node that breaks.

### It says that a desktop waits

If a desktop fits on no node, the **Desktops** screen shows *waiting for a
machine*. An admin also sees the message of the scheduler, such as
`0/3 nodes are available: 3 Insufficient memory`. Other people do not, because
it can name nodes. In the API these are `waiting` and `waitReason`.

- The desktop starts by itself when there is room. The person keeps it, and does not
  need to press Start again.
- **Corral does not know whether a node will come.** Without an autoscaler, or
  at its maximum, the desktop waits until another one stops.
- The scheduler also says this for other causes, such as a disk that is in another
  zone. Then a new machine may not help, so read the message.
- KubeVirt keeps the first message. For the newest one, use
  `kubectl describe pod -n <namespace> -l vm.kubevirt.io/name=<desktop>`.

## What the cluster needs

### Room to grow

**On fixed hardware the cluster is the limit.** A pool with more desktops than fit
has desktops that wait, and nothing changes that. Make pools as large as the
nodes allow.

With an autoscaler, the maximum of its group of nodes is the limit. Set one, because it
is also the limit of the bill. A new machine takes minutes, and KubeVirt must start
on it before it can run a VM.

### Nodes that can run VMs

A node needs `/dev/kvm`. **Many cloud machines do not have it**: some clouds give it
only on machines without a hypervisor of their own, or after you turn on nested
virtualization. Use a group of nodes of a kind that has it. To see which nodes
do:

```bash
kubectl get nodes -o custom-columns='NODE:.metadata.name,KVM:.status.allocatable.devices\.kubevirt\.io/kvm'
```

**The autoscaler must know it before the node exists.** The pod of a VM asks for
things that only KubeVirt adds to a node, after the node started. An autoscaler that
does not expect them decides that a new node would not help, and adds none. To see
what your desktops ask for:

```bash
kubectl get pod -n corral-vms -l vm.kubevirt.io/name=devpool-1 -o jsonpath='{.items[0].spec.nodeSelector}{"\n"}{.items[0].spec.containers[?(@.name=="compute")].resources.requests}{"\n"}'
```

With KubeVirt v1.8.2 these are the label `kubevirt.io/schedulable=true`, a label for
the kind of processor and more for some VMs, and the resources
`devices.kubevirt.io/kvm`, `devices.kubevirt.io/tun` and `devices.kubevirt.io/vhost-net`.

- **Cluster Autoscaler** takes a node of the group as the model for the next one, so
  keep at least one node in the group. To start from zero nodes, describe a node to it. On
  AWS these are
  [tags of the group](https://github.com/kubernetes/autoscaler/blob/master/cluster-autoscaler/cloudprovider/aws/README.md),
  such as `k8s.io/cluster-autoscaler/node-template/label/kubevirt.io/schedulable` and
  `k8s.io/cluster-autoscaler/node-template/resources/devices.kubevirt.io/kvm`.
- **Karpenter** takes labels from `spec.template.metadata.labels` of the
  `NodePool`. Resources that it does not know go into a
  [`NodeOverlay`](https://karpenter.sh/docs/concepts/nodeoverlays/). That is an
  alpha function that you must turn on:

```yaml
apiVersion: karpenter.sh/v1alpha1
kind: NodeOverlay
metadata:
  name: kubevirt
spec:
  requirements:
    # The kinds of machine that can run VMs
    - {key: node.kubernetes.io/instance-type, operator: In, values: ["<type>"]}
  capacity:
    devices.kubevirt.io/kvm: "1000"
    devices.kubevirt.io/tun: "1000"
    devices.kubevirt.io/vhost-net: "1000"
```

### Storage that all nodes reach

A new node helps only if the disks of the desktop can be used there.

- **Storage on one node** (`local-path`, `hostPath`, a local LVM) ties a desktop to
  that node. It waits for a place there, and a new node does not help.
- **Disks of one zone**, as most clouds have them, need a new node in the same zone.
  Have a group of nodes in each zone, or all of them in one.
- **A [home disk](vdi.md#home-disks)** goes with its person to each desktop, so it needs
  storage that every node of the pool reaches.
- A node whose storage holds the only copy of a disk must not be removed. Keep such
  nodes out of the groups of the autoscaler.

### Whole graphics cards

A card that is passed through belongs to one desktop. Ten people at once need
ten cards. With vGPU, the profile says how many desktops share a card.

- `corral vdi pool create` counts the cards that the nodes have **now** and refuses a
  pool that is larger. So a pool cannot be made for cards of nodes that do not
  exist yet. Add the nodes first.
- The autoscaler must know the resource of the card too, as [above](#nodes-that-can-run-vms).

## Karpenter replaces old nodes anyway

The mark stops Karpenter when it wants to save machines. **It does not stop the
maximum age of a node.** `expireAfter` is 720 hours (30 days) if you do not set it.
What happens then depends on `terminationGracePeriod`:

| `terminationGracePeriod` | When the node is too old |
|---|---|
| Not set | The node takes no new pods. It stays until each desktop on it stops. One that never stops keeps the old node, and its bill, for ever |
| For example `12h` | The same, but when that time is over, Karpenter deletes the pods. **The desktops on the node stop, with people on them** |

With `terminationGracePeriod`, Karpenter also replaces a node with desktops when the
settings of the node pool or its image changed ("drift"). The mark does not
stop that either. And it never stops the repair of a broken node, a machine that the
cloud takes back, or `kubectl delete node`.

So use a node pool of its own for desktops, and choose:

```yaml
apiVersion: karpenter.sh/v1
kind: NodePool
metadata:
  name: desktops
spec:
  template:
    metadata:
      labels:
        kubevirt.io/schedulable: "true"
    spec:
      # Either: no maximum age. Replace the nodes yourself, when nobody works.
      expireAfter: Never
      # Or: a maximum age, and a time to finish that is longer than the longest
      # session (CORRAL_VDI_MAX_SESSION).
      # expireAfter: 720h
      # terminationGracePeriod: 12h
      # Then also requirements and nodeClassRef, as in each NodePool.
  disruption:
    consolidationPolicy: WhenEmpty
    consolidateAfter: 10m
  limits:
    cpu: "64"
```

A change of `expireAfter` does not reach the nodes that exist. It counts as drift, so
Karpenter replaces them, and those with desktops when it may.

`expireAfter: Never` means that nodes also get no new system by themselves. With
`CORRAL_VDI_MAX_SESSION=8h`, the broker ends each session after 8 hours,
so the old node is empty before Karpenter cuts anybody off.

These facts are from the Karpenter pages on
[disruption](https://karpenter.sh/docs/concepts/disruption/) and
[node pools](https://karpenter.sh/docs/concepts/nodepools/), and from the
[questions about Cluster Autoscaler](https://github.com/kubernetes/autoscaler/blob/master/cluster-autoscaler/FAQ.md),
read in December 2026.

## A test by hand

This needs a cluster with an autoscaler that works, and a group of nodes that can run VMs.
It costs money for a machine or two for about two hours. **Nobody ran it yet.** Write
the result into the table at the end.

**Prepare.** Set the group to at least 1 and at most 3 nodes. Make a pool of three
desktops, each so large that only one fits on a node: ask for a bit more than half of
its memory. Its storage must work on each node. Turn on the
[broker](vdi.md#self-service-broker) with `CORRAL_VDI_DISCONNECT_GRACE=0` and without a
maximum session, so that Corral ends no session in the test. Sign in as three people, A,
B and C, and as an admin.

1. **The marks.** A gets a desktop. Its pod must show `false` and `true`:

   ```bash
   kubectl get pods -n corral-vms -l kubevirt.io=virt-launcher -o custom-columns='POD:.metadata.name,NODE:.spec.nodeName,CA:.metadata.annotations.cluster-autoscaler\.kubernetes\.io/safe-to-evict,KARPENTER:.metadata.annotations.karpenter\.sh/do-not-disrupt'
   ```

2. **Waiting.** B gets a desktop. B sees *waiting for a machine*, and the admin also
   sees why. Note the time.
3. **A new node.** Look at `kubectl get nodes -w`. Cluster Autoscaler writes the event
   `TriggeredScaleUp` on the pod, and Karpenter makes a `nodeclaim`. If nothing comes
   within 5 minutes, look at `kubectl describe pod`: `NotTriggerScaleUp` most often
   means that the autoscaler [does not know the new node can run VMs](#nodes-that-can-run-vms).
   B's desktop must start without a click. Note the time again.
4. **A node with a person stays.** B's desktop must have another place to go to. So C
   gets a desktop too, which brings a third node. Keep that node, and then C releases
   the desktop:

   ```bash
   kubectl annotate node <node of C> \
     cluster-autoscaler.kubernetes.io/scale-down-disabled=true karpenter.sh/do-not-disrupt=true
   ```

   Now make the autoscaler keen. With Cluster Autoscaler, a node is a candidate when its use
   is below `--scale-down-utilization-threshold` (0.5 if not set), so set `0.9`. With
   Karpenter, set `consolidationPolicy: WhenEmptyOrUnderutilized` and
   `consolidateAfter: 1m`. Note the UIDs and wait 30 minutes:

   ```bash
   kubectl get vmi -n corral-vms -o custom-columns='NAME:.metadata.name,UID:.metadata.uid,NODE:.status.nodeName'
   ```

   UID and node of both desktops must be the same as before.
5. **It was the mark.** Without this step, the node could have stayed for another reason.
   Take the marks from B's pod, and wait again. Now the autoscaler should empty B's
   node, which stops the desktop:

   ```bash
   kubectl annotate pod -n corral-vms -l vm.kubevirt.io/name=<desktop of B> \
     cluster-autoscaler.kubernetes.io/safe-to-evict- karpenter.sh/do-not-disrupt-
   ```

6. **An empty node goes.** Take the annotations from the third node (the command
   of step 4, with `-` in place of `=true`). A and B release their desktops. Each node
   without a desktop must go: by default after about 10 minutes with Cluster Autoscaler, and after
   `consolidateAfter` with Karpenter.
7. **Only Karpenter: the maximum age.** Set `expireAfter: 30m` and
   `terminationGracePeriod: 15m`, and make a new node with a desktop on it. The node
   must take no new pods after 30 minutes. The desktop must stop at most 15 minutes later.
   This shows what the section above warns of.
8. **Clean up.** Delete the pool, set the values back, and look in the cloud that no
   machine stayed.

| Date | Corral, KubeVirt, autoscaler with versions | Cloud and kind of machine | Step 2 to 3: minutes until the desktop ran | Steps 4 to 7: as expected? |
|---|---|---|---|---|
| – | – | – | – | – |
