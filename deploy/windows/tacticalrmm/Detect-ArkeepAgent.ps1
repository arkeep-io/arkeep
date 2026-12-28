# Detect-ArkeepAgent.ps1 - detects the Arkeep agent for a Tactical RMM custom field.
# The last output line is written to the field:
#   "Arkeep 0.13.2"            agent installed and running
#   "Arkeep 0.13.2 (stopped)"  agent installed but stopped
#   "No"                       agent not installed
# Read-only. Always exits 0. ASCII only.

$exe = Join-Path $env:ProgramFiles 'Arkeep\arkeep-agent.exe'

if (-not (Test-Path -LiteralPath $exe)) {
    Write-Output 'No'
    exit 0
}

$version = 'unknown'
try {
    $out = (& $exe version 2>$null) -join ' '
    if ($out -match 'arkeep-agent\s+v?([0-9][^\s]*)') { $version = $Matches[1] }
} catch { }

$running = Get-Process -Name 'arkeep-agent' -ErrorAction SilentlyContinue |
    Where-Object { $_.Path -and ($_.Path -ieq $exe) }

if ($running) {
    Write-Output "Arkeep $version"
} else {
    Write-Output "Arkeep $version (stopped)"
}
exit 0
