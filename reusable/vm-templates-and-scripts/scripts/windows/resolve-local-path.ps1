param([string]$Remote)
# Look up the drive letter currently mapped to remote UNC path $Remote via Get-SmbMapping and print its
# LocalPath (e.g. 'Y:'). Get-SmbMapping enumerates BOTH CIM-managed and MPR-registered mappings, so
# legacy CIM-only mappings created by earlier builds still resolve here. Prints NOTHING when no such
# mapping exists OR the lookup throws (vm unmount is idempotent, so a not-mapped host is a no-op, not an
# error). Used by vm unmount to translate the remote-path-keyed contract back to the local drive letter
# that the MPR disconnect call requires. The remote path arrives as a positional parameter so the script
# body carries no environment-specific value.
$ErrorActionPreference = 'Stop'
try {
    Get-SmbMapping -RemotePath $Remote -ErrorAction Stop |
        Select-Object -First 1 -ExpandProperty LocalPath
} catch {
    # Not mapped — emit nothing.
}
