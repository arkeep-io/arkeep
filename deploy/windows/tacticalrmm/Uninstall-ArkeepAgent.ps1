<#
.SYNOPSIS
    Uninstalls the Arkeep agent on Windows. Designed for Tactical RMM (SYSTEM account).

.DESCRIPTION
    Undoes what Install-ArkeepAgent.ps1 does:
    1. Waits for a running backup to finish (up to -MaxWaitMinutes).
    2. Stops the agent (and the restic / rclone processes it started).
    3. Removes the "Arkeep Agent" scheduled task.
    4. Deletes C:\Program Files\Arkeep.
    5. Deletes C:\ProgramData\Arkeep: config, secret, certificates, cache, logs.
       With -KeepData, this folder is kept (reinstall without a new enrollment).
    6. Checks that nothing is left behind.

    The script does not touch backups already sent to destinations,
    nor restored files.
    It does not delete the agent in the Arkeep console: do that by hand.

    The script contains ASCII characters only (Windows PowerShell 5.1 misreads UTF-8 without a BOM).

    Exit codes:
      0 = agent uninstalled (or not present)
      1 = error, something is left behind
      2 = uninstall deferred (backup running)

.PARAMETER KeepData
    Keeps C:\ProgramData\Arkeep (config, secret, certificates, logs).
    By default everything is deleted, so the agent secret does not stay on the computer.

.PARAMETER MaxWaitMinutes
    Maximum time to wait if a backup is running. Default: 10.

.PARAMETER Force
    Does not wait: interrupts a running backup.

.EXAMPLE
    Tactical RMM > Script Arguments: (none)
    To keep the config: -KeepData
#>
[CmdletBinding()]
param(
    [switch]$KeepData,
    [int]$MaxWaitMinutes = 10,
    [switch]$Force
)

$ErrorActionPreference = 'Stop'

# ---------------------------------------------------------------- Constants
# Same paths as Install-ArkeepAgent.ps1.
$TaskName   = 'Arkeep Agent'
$InstallDir = Join-Path $env:ProgramFiles 'Arkeep'
$Exe        = Join-Path $InstallDir 'arkeep-agent.exe'
$DataDir    = Join-Path $env:ProgramData 'Arkeep'
$StateDir   = Join-Path $DataDir 'state'

# ---------------------------------------------------------------- Functions
function Write-Step([string]$Message) { Write-Output "[Arkeep] $Message" }

function Stop-WithError([string]$Message, [int]$Code = 1) {
    Write-Output "[Arkeep] ERROR: $Message"
    exit $Code
}

function Get-AgentProcess {
    Get-Process -Name 'arkeep-agent' -ErrorAction SilentlyContinue |
        Where-Object { $_.Path -and ($_.Path -ieq $Exe) }
}

# Get-ChildProcess: restic and rclone extracted into the agent state dir.
function Get-ChildProcess {
    Get-Process -Name 'restic', 'rclone' -ErrorAction SilentlyContinue |
        Where-Object { $_.Path -and $_.Path.StartsWith($StateDir, [StringComparison]::OrdinalIgnoreCase) }
}

# Remove-WithRetry: an exe that was just stopped can stay locked for a few seconds.
function Remove-WithRetry([string]$Path) {
    if (-not (Test-Path -LiteralPath $Path)) { return $true }
    for ($i = 0; $i -lt 10; $i++) {
        try {
            Remove-Item -LiteralPath $Path -Recurse -Force -ErrorAction Stop
            return $true
        } catch {
            Start-Sleep -Seconds 2
        }
    }
    return -not (Test-Path -LiteralPath $Path)
}

# ---------------------------------------------------------------- Checks
$principal = New-Object Security.Principal.WindowsPrincipal([Security.Principal.WindowsIdentity]::GetCurrent())
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    Stop-WithError 'run the script as SYSTEM or as an administrator.'
}

$task = Get-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue
$hasExe  = Test-Path -LiteralPath $InstallDir
$hasData = Test-Path -LiteralPath $DataDir

if (-not $task -and -not $hasExe -and -not $hasData -and -not (Get-AgentProcess)) {
    Write-Step 'Arkeep agent not present. Nothing to uninstall.'
    exit 0
}

# ---------------------------------------------------------------- Backup running?
if (-not $Force) {
    $deadline = (Get-Date).AddMinutes([Math]::Max(0, $MaxWaitMinutes))
    while (Get-ChildProcess) {
        if ((Get-Date) -ge $deadline) {
            Write-Step "Backup still running after $MaxWaitMinutes min: uninstall deferred."
            Write-Step 'Run again later, or use -Force to interrupt the backup.'
            exit 2
        }
        Write-Step 'Backup running: waiting 30 s...'
        Start-Sleep -Seconds 30
    }
}

# ---------------------------------------------------------------- Stop
Write-Step 'Stopping the agent...'
if ($task) {
    Disable-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue | Out-Null
    Stop-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue
}
Get-AgentProcess | Stop-Process -Force -ErrorAction SilentlyContinue
Get-ChildProcess | Stop-Process -Force -ErrorAction SilentlyContinue
for ($i = 0; $i -lt 30 -and ((Get-AgentProcess) -or (Get-ChildProcess)); $i++) { Start-Sleep -Seconds 1 }
if ((Get-AgentProcess) -or (Get-ChildProcess)) { Stop-WithError 'the agent does not stop.' }

# ---------------------------------------------------------------- Remove
if ($task) {
    Unregister-ScheduledTask -TaskName $TaskName -Confirm:$false
    Write-Step "Scheduled task '$TaskName' removed."
}

if ($hasExe) {
    if (Remove-WithRetry $InstallDir) { Write-Step "$InstallDir deleted." }
}

if ($hasData) {
    if ($KeepData) {
        Write-Step "$DataDir kept (-KeepData): config, secret, certificates and logs stay on the computer."
    } else {
        # Reset inherited rights on the whole content: an earlier version of the install
        # script left files with no rights at all, which could not be deleted.
        & icacls.exe $DataDir /reset /T /C /Q | Out-Null
        if (Remove-WithRetry $DataDir) { Write-Step "$DataDir deleted (config, secret, certificates, cache, logs)." }
    }
}

# ---------------------------------------------------------------- Verify
$left = @()
if (Get-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue) { $left += "task '$TaskName'" }
if (Test-Path -LiteralPath $InstallDir) { $left += $InstallDir }
if (-not $KeepData -and (Test-Path -LiteralPath $DataDir)) { $left += $DataDir }
if (Get-AgentProcess) { $left += 'arkeep-agent process' }

if ($left.Count -gt 0) {
    Stop-WithError ('uninstall incomplete. Left behind: ' + ($left -join ', '))
}

Write-Step 'Arkeep agent uninstalled.'
Write-Step "To do: delete the agent $env:COMPUTERNAME in the Arkeep console."
exit 0
