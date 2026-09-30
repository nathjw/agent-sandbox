param([string]$VmName, [string]$SwitchName)
# Add a NEW NIC to VM $VmName connected to vSwitch $SwitchName. This deliberately uses
# Add-VMNetworkAdapter (not Connect-VMNetworkAdapter): Add- creates a fresh adapter on every call,
# whereas Connect- only re-attaches an existing one. There is intentionally NO idempotency guard —
# the orchestrator calls this once when it needs the VM to gain a NIC on the named switch. Both
# values arrive as positional parameters so the script body carries no environment-specific value.
Add-VMNetworkAdapter -VMName $VmName -SwitchName $SwitchName
