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
systemctl is-active --quiet hv-kvp-daemon.service

# Remove datasource/instance semaphores only after every provisioning command has finished.
# A seedless clone then has no cloud-init modules to replay, while systemd assigns it a fresh
# machine-id on first boot.
cloud-init clean --logs --machine-id
sync
