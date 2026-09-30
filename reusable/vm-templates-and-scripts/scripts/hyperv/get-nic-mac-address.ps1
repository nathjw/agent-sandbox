param([string]$VmName, [string]$SwitchName)
# Echo the MAC address of the SINGLE NIC on VM $VmName that is attached to vSwitch $SwitchName.
# The Where-Object/Select-Object filter scopes to the one NIC on the named switch (ignoring any other
# NICs the VM carries); when none match, an empty string is written instead so the C# caller can map
# stdout to null. Both values arrive as positional parameters so the script body carries no
# environment-specific value.
$nic = Get-VMNetworkAdapter -VMName $VmName | Where-Object { $_.SwitchName -eq $SwitchName } | Select-Object -First 1
if ($nic) { $nic.MacAddress } else { '' }
