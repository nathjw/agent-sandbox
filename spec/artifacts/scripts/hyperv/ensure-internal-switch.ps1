param([string]$Name)
# Idempotently ensure a Hyper-V Internal vSwitch named $Name exists. Internal switches give the
# sandbox/gateway VMs a host-only segment (no external uplink) that the extended-ACL rule sets then
# lock down. Re-running is a no-op when the switch is already present, so this is safe to call on
# every create / attach / heal flow. The switch name arrives as a positional parameter so the script
# body carries no environment-specific value.
if (-not (Get-VMSwitch -Name $Name -ErrorAction SilentlyContinue)) {
    New-VMSwitch -Name $Name -SwitchType Internal | Out-Null
}
