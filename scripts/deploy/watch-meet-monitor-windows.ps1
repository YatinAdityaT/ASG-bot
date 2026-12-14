[CmdletBinding()]
param(
    [string]$DeployRoot = (Join-Path $env:LOCALAPPDATA "ASGBotDeploy")
)

$ErrorActionPreference = "Stop"
Set-StrictMode -Version 2

. "$PSScriptRoot\deploy-lib.ps1"

$DeployRoot = [IO.Path]::GetFullPath($DeployRoot)
$taskName = "ASG Meet Monitor"
$task = Get-ScheduledTask -TaskName $taskName -ErrorAction SilentlyContinue
if ($null -eq $task) {
    Write-Output "Meet Monitor task is not installed."
    return
}

$action = @($task.Actions)[0]
if ($action.Arguments -notmatch '(?:^|\s)--use-fake-device-for-media-stream(?:\s|$)') {
    $safeArguments = if (
        $action.Arguments -match '(?:^|\s)--use-fake-ui-for-media-stream(?:\s|$)'
    ) {
        $action.Arguments.Replace(
            "--use-fake-ui-for-media-stream",
            "--use-fake-ui-for-media-stream --use-fake-device-for-media-stream"
        )
    } else {
        "--use-fake-device-for-media-stream $($action.Arguments)"
    }
    $actionParameters = @{
        Execute  = $action.Execute
        Argument = $safeArguments
    }
    if (-not [string]::IsNullOrWhiteSpace($action.WorkingDirectory)) {
        $actionParameters.WorkingDirectory = $action.WorkingDirectory
    }
    $safeAction = New-ScheduledTaskAction @actionParameters
    Set-ScheduledTask -TaskName $taskName -Action $safeAction | Out-Null
    $task = Get-ScheduledTask -TaskName $taskName
}

$configPath = Join-Path $DeployRoot "config.local.json"
if (-not (Test-Path -LiteralPath $configPath -PathType Leaf)) {
    throw "Bot configuration is missing: $configPath"
}
$config = Get-Content -LiteralPath $configPath -Raw | ConvertFrom-Json
$token = [string]$config.apiToken
$address = [string]$config.apiAddr
if ([string]::IsNullOrWhiteSpace($token) -or
    [string]::IsNullOrWhiteSpace($address)) {
    throw "Bot API address and token are required for Meet Monitor recovery"
}
$baseURL = $address.Trim().TrimEnd("/")
if ($baseURL -notmatch "^https?://") {
    $baseURL = "http://$baseURL"
}

$monitorOnline = $false
try {
    $status = Invoke-RestMethod `
        -Uri "$baseURL/v1/meet-status" `
        -Headers @{ Authorization = "Bearer $token" } `
        -TimeoutSec 10
    $monitorOnline = $status.monitorState -eq "online"
} catch {
    $monitorOnline = $false
}

$runtimeDirectory = Join-Path $DeployRoot "runtime"
New-Item -ItemType Directory -Path $runtimeDirectory -Force | Out-Null
$statePath = Join-Path $runtimeDirectory "meet-monitor-watchdog.json"
$state = [ordered]@{
    offlineSince = $null
    lastRestart  = $null
}
if (Test-Path -LiteralPath $statePath -PathType Leaf) {
    try {
        $stored = Get-Content -LiteralPath $statePath -Raw | ConvertFrom-Json
        $state.offlineSince = $stored.offlineSince
        $state.lastRestart = $stored.lastRestart
    } catch {
        $state.offlineSince = $null
        $state.lastRestart = $null
    }
}

$now = (Get-Date).ToUniversalTime()
if ($monitorOnline) {
    $state.offlineSince = $null
    $state | ConvertTo-Json | Set-Content -LiteralPath $statePath -Encoding UTF8
    Write-Output "Meet Monitor is online."
    return
}

if ([string]::IsNullOrWhiteSpace([string]$state.offlineSince)) {
    $state.offlineSince = $now.ToString("o")
}
$offlineSince = [DateTime]$state.offlineSince
$lastRestart = if ([string]::IsNullOrWhiteSpace([string]$state.lastRestart)) {
    $null
} else {
    [DateTime]$state.lastRestart
}
$decision = Get-MeetMonitorRecoveryDecision `
    -Now $now `
    -OfflineSince $offlineSince `
    -LastRestart $lastRestart

if ($decision -eq "restart") {
    if ($task.State -eq "Running") {
        Stop-ScheduledTask -TaskName $taskName
        Start-Sleep -Seconds 2
    }
    Start-ScheduledTask -TaskName $taskName
    $state.lastRestart = $now.ToString("o")
    Write-Output "Meet Monitor was offline and has been restarted."
} else {
    Write-Output "Meet Monitor is offline; recovery decision: $decision."
}
$state | ConvertTo-Json | Set-Content -LiteralPath $statePath -Encoding UTF8
