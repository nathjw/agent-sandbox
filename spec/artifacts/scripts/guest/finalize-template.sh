#!/usr/bin/env bash
# finalize-template.sh
#
# Run ONCE over SSH after `cloud-init status --wait` has completed successfully and before
# gracefully stopping a template VM. This makes the resulting VHDX safe for seedless,
# differencing clones without racing cloud-final or applying netplan across the SSH channel.
set -euo pipefail

if [ "$(id -u)" -ne 0 ]; then
  echo "ERROR: finalize-template.sh must run as root" >&2
  exit 2
fi

# cloud-init rendered this from the template VM's MAC before write_files disabled future
# network rendering. Clones have different MACs and must use the baked name-based mgmt file.
rm -f /etc/netplan/50-cloud-init.yaml

if [ ! -f /etc/netplan/01-asb-gateway.yaml ] && [ ! -f /etc/netplan/01-asb-sandbox.yaml ]; then
  echo "ERROR: clone-stable ASB management netplan is missing" >&2
  exit 1
fi

# Validate the next boot's configuration, but do not apply it now: netplan apply can replace
# the management DHCP lease and tear down the SSH control channel mid-command.
netplan generate

# Guest-agent assertion (P4 of the hypervisor-abstraction plan): the agent is
# PROVIDER-SPECIFIC — the Hyper-V guest needs hv-kvp-daemon (its KVP channel is
# how the CLI discovers guest IPs host-side), a libvirt guest needs
# qemu-guest-agent. The builder passes the package as argv[1]
# (virt.Provider.GuestAgentPackage()); an ABSENT arg keeps the historical
# (Hyper-V) semantics for manual/legacy runs, and an EXPLICIT empty arg skips
# the assertion entirely ("" = the provider needs no guest agent).
AGENT_PACKAGE="hv-kvp-daemon"
if [ $# -ge 1 ]; then
  AGENT_PACKAGE="$1"
fi
if [ -n "$AGENT_PACKAGE" ]; then
  systemctl is-active --quiet "$AGENT_PACKAGE.service"
fi

# Remove datasource/instance semaphores only after every provisioning command has finished.
# A seedless clone then has no cloud-init modules to replay, while systemd assigns it a fresh
# machine-id on first boot.
cloud-init clean --logs --machine-id
sync
