<#
.SYNOPSIS
    Installs, updates or uninstalls the Arkeep agent on Windows.
    Designed for Tactical RMM (runs as SYSTEM).

.DESCRIPTION
    1. Downloads the Windows agent from GitHub releases (pinned version or "latest").
    2. Verifies the SHA-256 hash against checksums.txt from the same release.
    3. Installs the exe in C:\Program Files\Arkeep.
    4. Keeps config, certificates and logs in C:\ProgramData\Arkeep.
       Only SYSTEM and Administrators can access that folder.
    5. Runs the agent as SYSTEM from a scheduled task named "Arkeep Agent":
       - at boot;
       - every 5 minutes as a watchdog (restarts the agent if it stopped).
    6. Does not replace the agent while a backup is running (unless -Force).
    7. Rolls back to the previous version if the new agent does not start.

    The agent is not a native Windows service: the scheduled task stands in for one.
    The same script handles both first install and update.
    The script contains ASCII characters only: Windows PowerShell 5.1 misreads
    UTF-8 files without a BOM.

    Exit codes: 0 = OK, 1 = error, 2 = update deferred (backup running).

.PARAMETER ServerAddr
    gRPC address of the Arkeep server (host:port), e.g. arkeep.example.com:9090.
    Required on first install.

.PARAMETER ServerHttpAddr
    HTTP(S) URL of the server used for enrollment, e.g. https://arkeep.example.com.
    Required when the server is behind a reverse proxy.
    Empty = http://<host>:8080.

.PARAMETER AgentSecret
    Shared agent secret (same value as ARKEEP_AGENT_SECRET on the server).
    Prefer the ARKEEP_AGENT_SECRET environment variable (it does not show up in the script history).

.PARAMETER Version
    Version to install: "latest" (default) or a release tag, e.g. v0.13.2.

.PARAMETER AgentHostname
    Name shown in Arkeep. Empty = computer name.

.PARAMETER LogLevel
    Agent log level (ARKEEP_LOG_LEVEL). Default: info.

.PARAMETER Force
    Reinstalls even if the installed version is already the target version.
    Updates even if a backup is running (the backup is interrupted).

.PARAMETER Uninstall
    Stops and removes the agent. Keeps config and certificates.

.PARAMETER Purge
    With -Uninstall: also deletes C:\ProgramData\Arkeep (config, certificates, logs).

.EXAMPLE
    Tactical RMM > Script Arguments:
      -ServerAddr {{global.ARKEEP_SERVER_ADDR}} -ServerHttpAddr {{global.ARKEEP_SERVER_HTTP_ADDR}} -Version {{global.ARKEEP_AGENT_VERSION}}
    Tactical RMM > Environment vars:
      ARKEEP_AGENT_SECRET={{global.ARKEEP_AGENT_SECRET}}

.EXAMPLE
    Uninstall: -Uninstall
#>
[CmdletBinding()]
param(
    [string]$ServerAddr,
    [string]$ServerHttpAddr,
    [string]$AgentSecret,
    [string]$Version = 'latest',
    [string]$AgentHostname,
    [string]$LogLevel = 'info',
    [switch]$Force,
    [switch]$Uninstall,
    [switch]$Purge
)

$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'   # Invoke-WebRequest is very slow with the progress bar.

# ---------------------------------------------------------------- Constants
$Repo       = 'arkeep-io/arkeep'
$Asset      = 'arkeep-agent_windows_amd64.zip'
$TaskName   = 'Arkeep Agent'
$InstallDir = Join-Path $env:ProgramFiles 'Arkeep'
$Exe        = Join-Path $InstallDir 'arkeep-agent.exe'
$DataDir    = Join-Path $env:ProgramData 'Arkeep'
$StateDir   = Join-Path $DataDir 'state'
$LogDir     = Join-Path $DataDir 'logs'
$TmpDir     = Join-Path $DataDir 'tmp'
$EnvFile    = Join-Path $DataDir 'agent.env'
$Launcher   = Join-Path $DataDir 'run-agent.ps1'

# ---------------------------------------------------------------- Functions
function Write-Step([string]$Message) { Write-Output "[Arkeep] $Message" }

function Stop-WithError([string]$Message) {
    Write-Output "[Arkeep] ERROR: $Message"
    exit 1
}

# Clean-Value returns $null for an empty value or an unresolved Tactical RMM variable ({{...}}).
function Clean-Value([string]$Value) {
    if ([string]::IsNullOrWhiteSpace($Value)) { return $null }
    $v = $Value.Trim()
    if ($v -match '^\{\{.*\}\}$') { return $null }
    return $v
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

# Test-BackupRunning: restic or rclone started by the agent (extracted into the state dir).
function Test-BackupRunning {
    $p = Get-Process -Name 'restic', 'rclone' -ErrorAction SilentlyContinue |
        Where-Object { $_.Path -and $_.Path.StartsWith($StateDir, [StringComparison]::OrdinalIgnoreCase) }
    return [bool]$p
}

# Stop-Agent also disables the task, so that the 5-minute watchdog
# does not restart the agent while the exe is being replaced.
function Stop-Agent {
    if (Get-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue) {
        Disable-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue | Out-Null
        Stop-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue
    }
    Get-AgentProcess | Stop-Process -Force -ErrorAction SilentlyContinue
    for ($i = 0; $i -lt 30 -and (Get-AgentProcess); $i++) { Start-Sleep -Seconds 1 }
    if (Get-AgentProcess) { Stop-WithError 'the agent does not stop.' }
}

# Protect-Directory: only SYSTEM (S-1-5-18) and Administrators (S-1-5-32-544) have access.
# SIDs avoid localized account names (e.g. "Systeme", "Administrateurs").
function Protect-Directory([string]$Path) {
    New-Item -ItemType Directory -Force -Path $Path | Out-Null
    # Set rights on the folder only: files and subfolders inherit them.
    # With /T, the (OI)(CI) flags do not apply to files and icacls left them with an empty DACL.
    & icacls.exe $Path /inheritance:r /grant:r '*S-1-5-18:(OI)(CI)F' '*S-1-5-32-544:(OI)(CI)F' /C /Q | Out-Null
    if ($LASTEXITCODE -ne 0) { Stop-WithError "cannot protect $Path (icacls exit code $LASTEXITCODE)." }
    # Reset the content to inherited rights (this also repairs an earlier install).
    if (Get-ChildItem -LiteralPath $Path -Force -ErrorAction SilentlyContinue) {
        & icacls.exe (Join-Path $Path '*') /reset /T /C /Q | Out-Null
        if ($LASTEXITCODE -ne 0) { Stop-WithError "cannot reset rights under $Path (icacls exit code $LASTEXITCODE)." }
    }
}

function Read-EnvFile {
    $map = [ordered]@{}
    if (Test-Path -LiteralPath $EnvFile) {
        foreach ($line in Get-Content -LiteralPath $EnvFile) {
            $l = $line.Trim()
            if ($l -eq '' -or $l.StartsWith('#')) { continue }
            $i = $l.IndexOf('=')
            if ($i -gt 0) { $map[$l.Substring(0, $i).Trim()] = $l.Substring($i + 1) }
        }
    }
    return $map
}

function Get-TaskXml {
    $cmd = [System.Security.SecurityElement]::Escape($Launcher)
    @"
<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.4" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo>
    <Description>Arkeep backup agent. Installed by Install-ArkeepAgent.ps1 (Tactical RMM).</Description>
  </RegistrationInfo>
  <Triggers>
    <BootTrigger><Enabled>true</Enabled></BootTrigger>
    <TimeTrigger>
      <Repetition><Interval>PT5M</Interval><StopAtDurationEnd>false</StopAtDurationEnd></Repetition>
      <StartBoundary>2026-01-01T00:00:00</StartBoundary>
      <Enabled>true</Enabled>
    </TimeTrigger>
  </Triggers>
  <Principals>
    <Principal id="Author">
      <UserId>S-1-5-18</UserId>
      <RunLevel>HighestAvailable</RunLevel>
    </Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <AllowHardTerminate>true</AllowHardTerminate>
    <StartWhenAvailable>true</StartWhenAvailable>
    <RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable>
    <IdleSettings><StopOnIdleEnd>false</StopOnIdleEnd><RestartOnIdle>false</RestartOnIdle></IdleSettings>
    <AllowStartOnDemand>true</AllowStartOnDemand>
    <Enabled>true</Enabled>
    <Hidden>false</Hidden>
    <RunOnlyIfIdle>false</RunOnlyIfIdle>
    <WakeToRun>false</WakeToRun>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <Priority>7</Priority>
    <RestartOnFailure><Interval>PT1M</Interval><Count>999</Count></RestartOnFailure>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>powershell.exe</Command>
      <Arguments>-NoProfile -NonInteractive -ExecutionPolicy Bypass -WindowStyle Hidden -File "$cmd"</Arguments>
    </Exec>
  </Actions>
</Task>
"@
}

# Script run by the scheduled task. It loads agent.env, then starts the agent.
$LauncherTemplate = @'
# run-agent.ps1 - started by the "Arkeep Agent" scheduled task (SYSTEM account).
# Generated by Install-ArkeepAgent.ps1. Do not edit: it is rewritten on every update.
$ErrorActionPreference = 'Stop'
$exe     = '__EXE__'
$envFile = '__ENVFILE__'
$logDir  = '__LOGDIR__'

# Single instance of the agent.
if (Get-Process -Name 'arkeep-agent' -ErrorAction SilentlyContinue | Where-Object { $_.Path -ieq $exe }) { exit 0 }

foreach ($line in Get-Content -LiteralPath $envFile) {
    $l = $line.Trim()
    if ($l -eq '' -or $l.StartsWith('#')) { continue }
    $i = $l.IndexOf('=')
    if ($i -gt 0) { [Environment]::SetEnvironmentVariable($l.Substring(0, $i).Trim(), $l.Substring($i + 1), 'Process') }
}

New-Item -ItemType Directory -Force -Path $logDir | Out-Null
$log = Join-Path $logDir 'agent.log'
$out = Join-Path $logDir 'agent.stdout.log'
# Keep the log of the previous run in agent.log.1.
if (Test-Path -LiteralPath $log) { Move-Item -LiteralPath $log -Destination "$log.1" -Force }

$p = Start-Process -FilePath $exe -NoNewWindow -Wait -PassThru -RedirectStandardError $log -RedirectStandardOutput $out
exit $p.ExitCode
'@

# ---------------------------------------------------------------- Checks
$principal = New-Object Security.Principal.WindowsPrincipal([Security.Principal.WindowsIdentity]::GetCurrent())
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    Stop-WithError 'run the script as SYSTEM or as an administrator.'
}

$arch = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
if ($arch -ne 'AMD64') { Stop-WithError "architecture $arch is not supported (the Windows agent is published for amd64 only)." }

# ---------------------------------------------------------------- Uninstall
if ($Uninstall) {
    Write-Step 'Uninstalling...'
    Stop-Agent
    if (Get-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue) {
        Unregister-ScheduledTask -TaskName $TaskName -Confirm:$false
    }
    if (Test-Path -LiteralPath $InstallDir) { Remove-Item -LiteralPath $InstallDir -Recurse -Force }
    if ($Purge -and (Test-Path -LiteralPath $DataDir)) { Remove-Item -LiteralPath $DataDir -Recurse -Force }
    Write-Step 'Agent removed.'
    if (-not $Purge) { Write-Step "Config and certificates kept in $DataDir (add -Purge to delete them)." }
    Write-Step 'Remember to also delete the agent in the Arkeep console.'
    exit 0
}

# ---------------------------------------------------------------- Configuration
$ServerAddr     = Clean-Value $ServerAddr
$ServerHttpAddr = Clean-Value $ServerHttpAddr
$AgentHostname  = Clean-Value $AgentHostname
$AgentSecret    = Clean-Value $AgentSecret
if (-not $AgentSecret) { $AgentSecret = Clean-Value $env:ARKEEP_AGENT_SECRET }
$Version        = Clean-Value $Version
if (-not $Version) { $Version = 'latest' }

Protect-Directory $DataDir
New-Item -ItemType Directory -Force -Path $StateDir, $LogDir, $TmpDir | Out-Null

$envMap = Read-EnvFile
$before = ($envMap.GetEnumerator() | ForEach-Object { "$($_.Key)=$($_.Value)" }) -join "`n"

if ($ServerAddr)     { $envMap['ARKEEP_SERVER_ADDR'] = $ServerAddr }
if ($ServerHttpAddr) { $envMap['ARKEEP_SERVER_HTTP_ADDR'] = $ServerHttpAddr }
if ($AgentSecret)    { $envMap['ARKEEP_AGENT_SECRET'] = $AgentSecret }
if ($AgentHostname)  { $envMap['ARKEEP_AGENT_HOSTNAME'] = $AgentHostname }
$envMap['ARKEEP_STATE_DIR'] = $StateDir
$envMap['ARKEEP_LOG_LEVEL'] = $LogLevel

if (-not $envMap['ARKEEP_SERVER_ADDR'])  { Stop-WithError 'ServerAddr is missing (first install).' }
if (-not $envMap['ARKEEP_AGENT_SECRET']) { Stop-WithError 'secret is missing: set ARKEEP_AGENT_SECRET or -AgentSecret.' }
if ($envMap['ARKEEP_SERVER_ADDR'] -notmatch '^[^\s:/]+:\d+$') {
    Stop-WithError "ServerAddr must look like host:port (got: $($envMap['ARKEEP_SERVER_ADDR']))."
}

$after = ($envMap.GetEnumerator() | ForEach-Object { "$($_.Key)=$($_.Value)" }) -join "`n"
$configChanged = ($after -ne $before)

# ---------------------------------------------------------------- Target version
[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

if ($Version -eq 'latest') {
    try {
        $rel = Invoke-RestMethod -Uri "https://api.github.com/repos/$Repo/releases/latest" `
            -Headers @{ 'User-Agent' = 'arkeep-trmm-installer' } -UseBasicParsing
        $tag = $rel.tag_name
    } catch {
        Stop-WithError "cannot read the latest release from GitHub: $($_.Exception.Message)"
    }
} else {
    $tag = if ($Version.StartsWith('v')) { $Version } else { "v$Version" }
}
$target    = $tag.TrimStart('v')
$installed = Get-InstalledVersion
$task      = Get-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue
$taskOk    = [bool]$task -and ($task.State -ne 'Disabled')
Write-Step "Installed version: $(if ($installed) { $installed } else { 'none' }) / target: $target"

$needBinary = $Force -or ($installed -ne $target)

if (-not $needBinary -and -not $configChanged -and $taskOk) {
    if (-not (Get-AgentProcess)) { Start-ScheduledTask -TaskName $TaskName; Write-Step 'Agent restarted.' }
    Write-Step 'Agent already up to date. Nothing to do.'
    exit 0
}

if ($installed -and (Test-BackupRunning) -and -not $Force) {
    Write-Step 'Backup running: update deferred. Run again later or use -Force.'
    exit 2
}

# ---------------------------------------------------------------- Download and verify
$newExe = $null
if ($needBinary) {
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
}

# ---------------------------------------------------------------- Install
Stop-Agent

$backup = "$Exe.old"
try {
    New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null
    if ($newExe) {
        if (Test-Path -LiteralPath $Exe) { Copy-Item -LiteralPath $Exe -Destination $backup -Force }
        Copy-Item -LiteralPath $newExe.FullName -Destination $Exe -Force
    }

    # agent.env holds the secret. The folder is already limited to SYSTEM and Administrators.
    $header = @(
        '# Arkeep agent config. Generated by Install-ArkeepAgent.ps1.',
        '# Each ARKEEP_*=value line becomes an environment variable of the agent.'
    )
    $body = $envMap.GetEnumerator() | ForEach-Object { "$($_.Key)=$($_.Value)" }
    Set-Content -LiteralPath $EnvFile -Value ($header + $body) -Encoding ASCII

    $launcherText = $LauncherTemplate.Replace('__EXE__', $Exe).Replace('__ENVFILE__', $EnvFile).Replace('__LOGDIR__', $LogDir)
    Set-Content -LiteralPath $Launcher -Value $launcherText -Encoding ASCII

    # Apply the rights again to the files just created.
    Protect-Directory $DataDir

    Register-ScheduledTask -TaskName $TaskName -Xml (Get-TaskXml) -Force | Out-Null
    Start-ScheduledTask -TaskName $TaskName
} catch {
    # Do not leave the agent stopped: restart whatever was in place.
    if (Get-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue) {
        Enable-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue | Out-Null
        Start-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue
    }
    Stop-WithError "install interrupted: $($_.Exception.Message)"
}

# ---------------------------------------------------------------- Start check
# First start: antivirus software may scan the exe (about 140 MB) for a while.
for ($i = 0; $i -lt 60 -and -not (Get-AgentProcess); $i++) { Start-Sleep -Seconds 1 }
Start-Sleep -Seconds 5
if (Get-AgentProcess) {
    if (Test-Path -LiteralPath $TmpDir) { Get-ChildItem -LiteralPath $TmpDir | Remove-Item -Recurse -Force -ErrorAction SilentlyContinue }
    if (Test-Path -LiteralPath $backup) { Remove-Item -LiteralPath $backup -Force }
    Write-Step "Agent $(Get-InstalledVersion) installed and running."
    Write-Step "Logs: $LogDir\agent.log"
    Write-Step 'On a first install: check that the agent shows up in the Arkeep console.'
    exit 0
}

Write-Step 'The agent is not running after 60 seconds. End of the log:'
$log = Join-Path $LogDir 'agent.log'
if (Test-Path -LiteralPath $log) { Get-Content -LiteralPath $log -Tail 20 | ForEach-Object { Write-Output "    $_" } }

if ($newExe -and (Test-Path -LiteralPath $backup)) {
    Write-Step 'Rolling back to the previous version...'
    Stop-Agent
    Copy-Item -LiteralPath $backup -Destination $Exe -Force
    Enable-ScheduledTask -TaskName $TaskName | Out-Null
    Start-ScheduledTask -TaskName $TaskName
    Start-Sleep -Seconds 10
    if (Get-AgentProcess) { Stop-WithError "new version $target failed. Version $(Get-InstalledVersion) is back in service." }
    Stop-WithError 'new version failed and the previous version failed too.'
}
Stop-WithError "the agent does not start. See the log above and the '$TaskName' scheduled task."
