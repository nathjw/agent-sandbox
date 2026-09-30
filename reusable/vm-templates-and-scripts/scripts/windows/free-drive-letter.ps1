param([char]$Highest, [char]$Lowest)
# Scan drive letters DESCENDING from $Highest to $Lowest and print the FIRST free one (in 'X:' form)
# then stop. A letter is "free" when no '<letter>:\' path exists. Prints NOTHING when every letter in
# the range is already taken (the C# caller maps that empty stdout to a "free a letter or pass --drive"
# error). Both bounds arrive as positional parameters so the script body carries no environment-specific
# value.
for ($c = [int][char]$Highest; $c -ge [int][char]$Lowest; $c--) {
    $letter = [char]$c
    if (-not (Test-Path -LiteralPath ($letter + ':\'))) {
        Write-Output ($letter + ':')
        break
    }
}
