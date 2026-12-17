<#
.SYNOPSIS
  Install gemini-web2api-go as a Windows Scheduled Task that starts at boot.
.DESCRIPTION
  Requires an elevated PowerShell session. The Go binary is not a native
  Windows service, so Task Scheduler is used for startup and restart-on-failure.
#>
param(
  [string]$Name = "gemini-web2api",
  [string]$Binary = "$PSScriptRoot\..\gemini-web2api-go.exe",
  [string]$Config = "$env:LOCALAPPDATA\gemini-web2api\config.json",
  [string]$DataDir = "$env:LOCALAPPDATA\gemini-web2api",
  [int]$Port = 0,
  [switch]$Uninstall,
  [switch]$Status,
  [switch]$DryRun
)
$ErrorActionPreference = "Stop"
$taskPath = "\"
$fullName = "$taskPath$Name"

if ($Status) {
  Get-ScheduledTask -TaskName $Name -ErrorAction SilentlyContinue | Format-List TaskName, State, Actions, Triggers
  exit 0
}
if ($Uninstall) {
  Unregister-ScheduledTask -TaskName $Name -Confirm:$false -ErrorAction SilentlyContinue
  Write-Host "removed scheduled task $Name"
  exit 0
}

$binaryFull = [System.IO.Path]::GetFullPath($Binary)
$configFull = [System.IO.Path]::GetFullPath($Config)
$dataFull = [System.IO.Path]::GetFullPath($DataDir)
if (-not (Test-Path $configFull) -and -not $DryRun) {
  New-Item -ItemType Directory -Force -Path (Split-Path $configFull), $dataFull | Out-Null
  $example = Join-Path $PSScriptRoot "..\config.example.json"
  if (Test-Path $example) {
    Copy-Item $example $configFull
  } else {
    @{ port = 8083; host = "127.0.0.1"; db_path = (Join-Path $dataFull "gemini.db"); admin_enabled = $true; admin_token = "" } |
      ConvertTo-Json | Set-Content -Encoding UTF8 $configFull
  }
  Write-Host "created $configFull (set admin_token before exposing the panel)"
}

$argList = @("--config", "`"$configFull`"")
if ($Port -gt 0) { $argList += @("--port", "$Port") }
$arguments = $argList -join " "
if ($DryRun) {
  Write-Host "Binary: $binaryFull"
  Write-Host "Arguments: $arguments"
  Write-Host "DataDir: $dataFull"
  Write-Host "Task: $Name (AtStartup, SYSTEM, restart on failure)"
  exit 0
}
if (-not (Test-Path $binaryFull)) { throw "binary not found: $binaryFull" }

$action = New-ScheduledTaskAction -Execute $binaryFull -Argument $arguments -WorkingDirectory $dataFull
$trigger = New-ScheduledTaskTrigger -AtStartup
$settings = New-ScheduledTaskSettingsSet `
  -RestartCount 3 -RestartInterval (New-TimeSpan -Minutes 1) `
  -ExecutionTimeLimit (New-TimeSpan -Days 0) -MultipleInstances IgnoreNew
Register-ScheduledTask -TaskName $Name -TaskPath $taskPath -Action $action -Trigger $trigger `
  -User "SYSTEM" -RunLevel Highest -Settings $settings -Force | Out-Null
Start-ScheduledTask -TaskName $Name -TaskPath $taskPath
Write-Host "installed scheduled task $Name (running as SYSTEM at startup)"
