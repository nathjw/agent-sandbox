param([string]$SwitchName)
# Reconcile-style presence check for the shared External vSwitch backing the `external` egress
# topology. UNLIKE reconcile-host-nat.ps1 (which actively repairs drift), this script does NOT
# recreate the switch when absent: the External switch is bound to a host PHYSICAL NIC chosen once at
# create time (an explicit --external-nic or an auto-detected physical adapter — see
# ensure-external-switch.ps1), and a warm path (vm run / vm start) has no NIC argument to safely
# recreate it with. A missing switch on a warm path means the sandbox's egress topology was never
# provisioned or the switch was removed out-of-band; the caller must surface a clear
# recreate-the-sandbox error rather than silently guessing a NIC.
$ErrorActionPreference = 'Stop'

if (-not (Get-VMSwitch -Name $SwitchName -ErrorAction SilentlyContinue)) {
    throw "External vSwitch '$SwitchName' is missing. Recreate the sandbox (vm new --recreate) to re-provision its egress topology."
}
