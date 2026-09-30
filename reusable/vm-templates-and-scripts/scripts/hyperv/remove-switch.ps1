param([string]$Name)
# Idempotently remove the Hyper-V vSwitch named $Name. Used by the remove flow to tear down the
# per-sandbox Internal vSwitch. -Force suppresses the confirmation prompt; the existence guard makes
# a remove on an already-absent switch a no-op so teardown stays re-runnable. The switch name arrives
# as a positional parameter so the script body carries no environment-specific value.
if (Get-VMSwitch -Name $Name -ErrorAction SilentlyContinue) {
    Remove-VMSwitch -Name $Name -Force
}
