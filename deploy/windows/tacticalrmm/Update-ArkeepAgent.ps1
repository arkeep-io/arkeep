<#
.SYNOPSIS
    Updates the Arkeep agent on Windows. Designed for Tactical RMM (SYSTEM account).

.DESCRIPTION
    The agent must already be installed with Install-ArkeepAgent.ps1.
    On a computer without Arkeep the script does nothing (exit 0), so it can target every computer.
    This script does not touch the config (server, secret, certificates).

    1. Compares the installed version with the target version.
    2. Does nothing if the agent is already up to date.
    3. Waits for a running backup to finish (up to -MaxWaitMinutes).
    4. Downloads the agent and verifies the SHA-256 hash (checksums.txt).
    5. Stops the agent, replaces the exe, starts the agent.
    6. Rolls back to the previous version if the new one does not start.

    The script contains ASCII characters only (Windows PowerShell 5.1 misreads UTF-8 without a BOM).

    Exit codes:
      0 = up to date, update succeeded, or Arkeep not installed (nothing to do)
      1 = error
      2 = update deferred (backup running)
      3 = new version failed, previous version back in service

.PARAMETER Version
    Target version: "latest" (default) or a release tag, e.g. v0.13.2.

.PARAMETER MaxWaitMinutes
    Maximum time to wait if a backup is running. Default: 10.
    The script timeout in Tactical RMM must be longer than this.

.PARAMETER Force
    Reinstalls even if the version is the same.
    Interrupts a running backup.

.EXAMPLE
    Tactical RMM > Script Arguments:
      -Version {{global.ARKEEP_AGENT_VERSION}}
#>
[CmdletBinding()]
param(
    [string]$Version = 'latest',
    [int]$MaxWaitMinutes = 10,
    [switch]$Force
)

$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

# ---------------------------------------------------------------- Constants
# Same paths as Install-ArkeepAgent.ps1.
$Repo       = 'arkeep-io/arkeep'
$Asset      = 'arkeep-agent_windows_amd64.zip'
$TaskName   = 'Arkeep Agent'
$InstallDir = Join-Path $env:ProgramFiles 'Arkeep'
$Exe        = Join-Path $InstallDir 'arkeep-agent.exe'
$Backup     = "$Exe.old"
$DataDir    = Join-Path $env:ProgramData 'Arkeep'
$StateDir   = Join-Path $DataDir 'state'
$LogDir     = Join-Path $DataDir 'logs'
$TmpDir     = Join-Path $DataDir 'tmp'

# ---------------------------------------------------------------- Functions
function Write-Step([string]$Message) { Write-Output "[Arkeep] $Message" }

function Stop-WithError([string]$Message, [int]$Code = 1) {
    Write-Output "[Arkeep] ERROR: $Message"
    exit $Code
}

function Get-InstalledVersion {
    if (-not (Test-Path -LiteralPath $Exe)) { return $null }
    try {
        $out = (& $Exe version 2>$null) -join ' '
        if ($out -match 'arkeep-agent\s+v?([0-9][^\s]*)') { return $Matches[1] }
    } catch { }
    return $null
}

function Get-AgentProcess {
    Get-Process -Name 'arkeep-agent' -ErrorAction SilentlyContinue |
        Where-Object { $_.Path -and ($_.Path -ieq $Exe) }
}

function Test-BackupRunning {
    $p = Get-Process -Name 'restic', 'rclone' -ErrorAction SilentlyContinue |
        Where-Object { $_.Path -and $_.Path.StartsWith($StateDir, [StringComparison]::OrdinalIgnoreCase) }
    return [bool]$p
}

# Stop-Agent disables the task so that the 5-minute watchdog
# does not restart the agent while the exe is being replaced.
function Stop-Agent {
    Disable-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue | Out-Null
    Stop-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue
    Get-AgentProcess | Stop-Process -Force -ErrorAction SilentlyContinue
    for ($i = 0; $i -lt 30 -and (Get-AgentProcess); $i++) { Start-Sleep -Seconds 1 }
    if (Get-AgentProcess) {
        Start-Agent
        Stop-WithError 'the agent does not stop. Update cancelled.'
    }
}

function Start-Agent {
    Enable-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue | Out-Null
    Start-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue
}

# Wait-AgentRunning waits for the agent to run, then checks that it is still
# running a few seconds later (catches an agent that crashes on start).
function Wait-AgentRunning([int]$Seconds = 20) {
    for ($i = 0; $i -lt $Seconds; $i++) {
        if (Get-AgentProcess) { break }
        Start-Sleep -Seconds 1
    }
    Start-Sleep -Seconds 10
    return [bool](Get-AgentProcess)
}

function Show-LogTail {
    $log = Join-Path $LogDir 'agent.log'
    if (Test-Path -LiteralPath $log) {
        Write-Step 'End of the agent log:'
        Get-Content -LiteralPath $log -Tail 20 | ForEach-Object { Write-Output "    $_" }
    }
}

# ---------------------------------------------------------------- Checks
$principal = New-Object Security.Principal.WindowsPrincipal([Security.Principal.WindowsIdentity]::GetCurrent())
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    Stop-WithError 'run the script as SYSTEM or as an administrator.'
}
if (-not (Test-Path -LiteralPath $Exe)) {
    Write-Step 'Arkeep is not installed on this computer. Nothing to do.'
    exit 0
}
if (-not (Get-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue)) {
    Stop-WithError "scheduled task '$TaskName' is missing. Run Install-ArkeepAgent.ps1 again."
}

# ---------------------------------------------------------------- Target version
if ([string]::IsNullOrWhiteSpace($Version) -or $Version.Trim() -match '^\{\{.*\}\}$') { $Version = 'latest' }
$Version = $Version.Trim()

[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

if ($Version -eq 'latest') {
    try {
        $rel = Invoke-RestMethod -Uri "https://api.github.com/repos/$Repo/releases/latest" `
            -Headers @{ 'User-Agent' = 'arkeep-trmm-updater' } -UseBasicParsing
        $tag = $rel.tag_name
    } catch {
        Stop-WithError "cannot read the latest release from GitHub: $($_.Exception.Message)"
    }
} else {
    $tag = if ($Version.StartsWith('v')) { $Version } else { "v$Version" }
}
$target    = $tag.TrimStart('v')
$installed = Get-InstalledVersion
Write-Step "Installed version: $(if ($installed) { $installed } else { 'unknown' }) / target: $target"

if ($installed -eq $target -and -not $Force) {
    if (-not (Get-AgentProcess)) { Start-Agent; Write-Step 'Agent restarted.' }
    Write-Step 'Agent already up to date. Nothing to do.'
    exit 0
}

# ---------------------------------------------------------------- Backup running?
if (-not $Force) {
    $deadline = (Get-Date).AddMinutes([Math]::Max(0, $MaxWaitMinutes))
    while (Test-BackupRunning) {
        if ((Get-Date) -ge $deadline) {
            Write-Step "Backup still running after $MaxWaitMinutes min: update deferred."
            exit 2
        }
        Write-Step 'Backup running: waiting 30 s...'
        Start-Sleep -Seconds 30
    }
}

# ---------------------------------------------------------------- Download and verify
$work = Join-Path $TmpDir ([guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Force -Path $work | Out-Null
$zip  = Join-Path $work $Asset
$sums = Join-Path $work 'checksums.txt'
$base = "https://github.com/$Repo/releases/download/$tag"
try {
    Write-Step "Downloading $Asset ($tag)..."
    Invoke-WebRequest -Uri "$base/$Asset" -OutFile $zip -UseBasicParsing
    Invoke-WebRequest -Uri "$base/checksums.txt" -OutFile $sums -UseBasicParsing
} catch {
    Remove-Item -LiteralPath $work -Recurse -Force -ErrorAction SilentlyContinue
    Stop-WithError "download failed: $($_.Exception.Message)"
}

$line = Get-Content -LiteralPath $sums | Where-Object { $_ -match ('\s\*?' + [regex]::Escape($Asset) + '$') } | Select-Object -First 1
if (-not $line) { Stop-WithError "$Asset is not listed in checksums.txt." }
$expected = ($line -split '\s+')[0]
$actual   = (Get-FileHash -Algorithm SHA256 -LiteralPath $zip).Hash
if ($actual -ne $expected) { Stop-WithError "SHA-256 mismatch (expected $expected, got $actual)." }
Write-Step 'SHA-256 verified.'

Expand-Archive -LiteralPath $zip -DestinationPath (Join-Path $work 'x') -Force
$newExe = Get-ChildItem -LiteralPath (Join-Path $work 'x') -Recurse -Filter 'arkeep-agent.exe' | Select-Object -First 1
if (-not $newExe) { Stop-WithError 'arkeep-agent.exe not found in the archive.' }

# Last check right before stopping the agent (a backup may have started meanwhile).
if (-not $Force -and (Test-BackupRunning)) {
    Remove-Item -LiteralPath $work -Recurse -Force -ErrorAction SilentlyContinue
    Write-Step 'A backup just started: update deferred.'
    exit 2
}

# ---------------------------------------------------------------- Replace
Stop-Agent
try {
    Copy-Item -LiteralPath $Exe -Destination $Backup -Force
    Copy-Item -LiteralPath $newExe.FullName -Destination $Exe -Force
} catch {
    if (Test-Path -LiteralPath $Backup) { Copy-Item -LiteralPath $Backup -Destination $Exe -Force -ErrorAction SilentlyContinue }
    Start-Agent
    Stop-WithError "cannot replace the exe: $($_.Exception.Message)"
}
Start-Agent

# ---------------------------------------------------------------- Check and roll back
if (Wait-AgentRunning) {
    Remove-Item -LiteralPath $work -Recurse -Force -ErrorAction SilentlyContinue
    Remove-Item -LiteralPath $Backup -Force -ErrorAction SilentlyContinue
    Write-Step "Agent updated: $installed -> $(Get-InstalledVersion). It is running."
    exit 0
}

Write-Step "Version $target does not start."
Show-LogTail
Write-Step 'Rolling back to the previous version...'
Stop-Agent
Copy-Item -LiteralPath $Backup -Destination $Exe -Force
Start-Agent
if (Wait-AgentRunning) {
    Stop-WithError "version $target failed. Version $(Get-InstalledVersion) is back in service." 3
}
Show-LogTail
Stop-WithError 'new and previous versions both failed. Agent stopped: manual action needed.'
