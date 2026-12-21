# Nested sandboxes

A sandbox can itself be a host: `asb new --profile development --agent claude --nested` exposes hardware
virtualization to the guest (plus NIC MAC spoofing — nested frames cross two
virtual switches) and bakes the KVM/libvirt userspace into the template, so
`asb` runs inside the sandbox and creates sandboxes of its own. Useful for
developing and testing asb on the platform it targets.

Host prerequisites, which asb cannot set for you:

- **Hyper-V:** VT-x/EPT, Windows 10 / Server 2016+, VM config version ≥ 8.0, and
  the guest VM must be **off** for `Set-VMProcessor -VMName <vm>
  -ExposeVirtualizationExtensions $true`. Dynamic memory must be off (it is
  incompatible with nested virt) and the host VM's adapters need
  `Set-VMNetworkAdapter -MacAddressSpoofing On` so inner guests' MACs survive
  the outer switch.
- **libvirt:** `/dev/kvm` must exist and the host CPU must expose `vmx`/`svm`;
  nested guests inherit them via `host-passthrough`.

Verify inside the sandbox: `grep -cE 'vmx|svm' /proc/cpuinfo` > 0,
`ls -l /dev/kvm`, `command -v virsh qemu-img`, `sudo virsh -c qemu:///system uri`.

Nested egress chains automatically. A sandbox has no direct route out — its only
path is its gateway proxy — so a gateway created inside a sandbox forwards to the
sandbox's own upstream proxy (`cache_peer` + `never_direct`) and trusts its CA.
Detection reads `ASB_PARENT_PROXY`, then the host's proxy environment, then
`/etc/environment`; override with `ASB_PARENT_PROXY`,
`ASB_PARENT_PROXY_CA`, `ASB_PARENT_DNS`. Two consequences worth knowing:

- Policy is the **intersection** of both allowlists, so chaining can never widen
  what a sandbox reaches. A host the outer proxy blocks stays blocked.
- `asb build` inside a nested sandbox goes through that sandbox's gateway, so
  `cloud-images.ubuntu.com` must be allowed there too. Add it to your copy
  of the example profile before creating the outer sandbox. Inside the guest,
  run `asb config set` to select the inner sandbox configuration.

Nested builds are slow by nature — the inner template is a full cloud-init
install running two virtualization layers deep; budget ~25 minutes.

```bash
asb new --profile development --agent claude --nested --cpus 4 --memory 6G --disk 30G --workspace-disk 30G
```

Each new sandbox defaults to one fewer logical CPU than its immediate host
and half that host's RAM rounded down to whole GiB. Leave space for the
additional gateway when sizing the outer VM.

[Documentation index](README.md) · [Getting started](../README.md)
