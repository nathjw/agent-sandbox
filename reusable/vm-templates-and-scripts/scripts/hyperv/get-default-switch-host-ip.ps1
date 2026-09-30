# Discover the IPv4 address of the host vNIC that backs the Hyper-V Default Switch and echo it to
# stdout (the C# caller trims it and uses it as the gateway-peer / NAT host IP in the lockdown rules).
# This script takes NO parameters: the interface alias 'vEthernet (Default Switch)' is an INTRINSIC
# Hyper-V name (the host always names the Default Switch host vNIC exactly this), not an
# environment-specific value, so it is the one literal that legitimately stays hardcoded here.
# Select-Object -First 1 guards against a vNIC that reports multiple IPv4 addresses. A missing address
# means Hyper-V's Default Switch is unhealthy/absent, so we fail fast with a diagnostic rather than
# echoing an empty string the caller would have to second-guess.
$address = Get-NetIPAddress -InterfaceAlias 'vEthernet (Default Switch)' -AddressFamily IPv4 -ErrorAction SilentlyContinue |
    Select-Object -First 1 -ExpandProperty IPAddress
if (-not $address) {
    throw "No IPv4 address found on host vNIC 'vEthernet (Default Switch)'. Is Hyper-V's Default Switch healthy?"
}
$address
