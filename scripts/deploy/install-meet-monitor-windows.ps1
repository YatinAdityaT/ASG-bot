[CmdletBinding()]
param(
    [string]$DeployRoot = (Join-Path $env:LOCALAPPDATA "ASGBotDeploy"),
    [Parameter(Mandatory = $true)][string]$ProfileDirectory,
    [string]$MeetingCode = "",
    [string]$ChromePath = "",
    [switch]$NoStart
)

$ErrorActionPreference = "Stop"
Set-StrictMode -Version 2

$DeployRoot = [IO.Path]::GetFullPath($DeployRoot)
$configPath = Join-Path $DeployRoot "config.local.json"
$extensionPath = Join-Path $DeployRoot "meet-monitor"
$manifestPath = Join-Path $extensionPath "manifest.json"
$taskName = "ASG Meet Monitor"

if (-not (Test-Path -LiteralPath $manifestPath -PathType Leaf)) {
    throw "Meet Monitor extension is missing: $manifestPath"
}
if (-not (Test-Path -LiteralPath $configPath -PathType Leaf)) {
    throw "Bot configuration is missing: $configPath"
}
if ([string]::IsNullOrWhiteSpace($ProfileDirectory) -or
    $ProfileDirectory.IndexOfAny([IO.Path]::GetInvalidFileNameChars()) -ge 0) {
    throw "ProfileDirectory must be a Chrome profile directory name"
}

$config = Get-Content -LiteralPath $configPath -Raw | ConvertFrom-Json
if ([string]::IsNullOrWhiteSpace($MeetingCode)) {
    if ($null -ne $config.PSObject.Properties["meetCode"]) {
        $MeetingCode = [string]$config.meetCode
    }
}
$MeetingCode = $MeetingCode.Trim().ToLowerInvariant()
if ($MeetingCode -notmatch "^[a-z]{3}-[a-z]{4}-[a-z]{3}$") {
    throw "MeetingCode must look like abc-defg-hij"
}

if ([string]::IsNullOrWhiteSpace($ChromePath)) {
    $candidates = @(
        (Join-Path ${env:ProgramFiles(x86)} "Google\Chrome\Application\chrome.exe"),
        (Join-Path $env:ProgramFiles "Google\Chrome\Application\chrome.exe"),
        (Join-Path $env:LOCALAPPDATA "Google\Chrome\Application\chrome.exe")
    )
    $ChromePath = $candidates |
        Where-Object { Test-Path -LiteralPath $_ -PathType Leaf } |
        Select-Object -First 1
}
if ([string]::IsNullOrWhiteSpace($ChromePath) -or
    -not (Test-Path -LiteralPath $ChromePath -PathType Leaf)) {
    throw "Google Chrome was not found; pass -ChromePath explicitly"
}
$ChromePath = [IO.Path]::GetFullPath($ChromePath)

. "$PSScriptRoot\deploy-lib.ps1"
if (-not (Write-ExtensionLocalConfig `
    -ConfigPath $configPath `
    -DestinationPath (Join-Path $extensionPath "src\local-config.json"))) {
    throw "The bot API must be enabled and configured before installing Meet Monitor"
}

$arguments = @(
    "--profile-directory=`"$ProfileDirectory`""
    "--load-extension=`"$extensionPath`""
    "--disable-backgrounding-occluded-windows"
    "--disable-renderer-backgrounding"
    "--disable-background-timer-throttling"
    "--use-fake-ui-for-media-stream"
    "--use-fake-device-for-media-stream"
    "--test-type"
    "--autoplay-policy=no-user-gesture-required"
    "https://meet.google.com/$MeetingCode"
) -join " "

$action = New-ScheduledTaskAction `
    -Execute $ChromePath `
    -Argument $arguments `
    -WorkingDirectory (Split-Path -Parent $ChromePath)
$currentUser = [Security.Principal.WindowsIdentity]::GetCurrent().Name
$trigger = New-ScheduledTaskTrigger -AtLogOn -User $currentUser
$settings = New-ScheduledTaskSettingsSet `
    -AllowStartIfOnBatteries `
    -DontStopIfGoingOnBatteries `
    -StartWhenAvailable `
    -MultipleInstances IgnoreNew `
    -ExecutionTimeLimit ([TimeSpan]::Zero) `
    -RestartCount 999 `
    -RestartInterval (New-TimeSpan -Minutes 1)
$principal = New-ScheduledTaskPrincipal `
    -UserId $currentUser `
    -LogonType Interactive `
    -RunLevel Limited

Register-ScheduledTask `
    -TaskName $taskName `
    -Action $action `
    -Trigger $trigger `
    -Settings $settings `
    -Principal $principal `
    -Description "Runs the ASG Meet Monitor in its dedicated Chrome profile." `
    -Force | Out-Null

if (-not $NoStart) {
    Start-ScheduledTask -TaskName $taskName
}

Write-Output "Meet Monitor task installed."
Write-Output "Chrome profile: $ProfileDirectory"
Write-Output "Meeting: $MeetingCode"
