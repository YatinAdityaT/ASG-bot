$ErrorActionPreference = "Stop"

function Assert-Equal {
    param(
        [Parameter(Mandatory = $true)]$Actual,
        [Parameter(Mandatory = $true)]$Expected,
        [Parameter(Mandatory = $true)][string]$Label
    )
    if ($Actual -ne $Expected) {
        throw "$Label`: got '$Actual', want '$Expected'"
    }
}

. "$PSScriptRoot\deploy-lib.ps1"

Assert-Equal (Get-UpdateDecision -Deployed "abc" -Remote "abc") "current" "same commit"
Assert-Equal (Get-UpdateDecision -Deployed "abc" -Remote "def") "update" "changed commit"
Assert-Equal (Get-UpdateDecision -Deployed "" -Remote "def") "bootstrap" "first deployment"
Assert-Equal `
    (Get-DesiredRuntimeMode -ActiveBotTarget "windows" -ActiveMonitorTarget "windows") `
    "bot" `
    "Windows bot and monitor"
Assert-Equal `
    (Get-DesiredRuntimeMode -ActiveBotTarget "termux" -ActiveMonitorTarget "windows") `
    "monitor-relay" `
    "Windows monitor relay"
Assert-Equal `
    (Get-DesiredRuntimeMode -ActiveBotTarget "termux" -ActiveMonitorTarget "termux") `
    "inactive" `
    "fully inactive Windows runtime"

$invalidSplitFailed = $false
try {
    Get-DesiredRuntimeMode -ActiveBotTarget "windows" -ActiveMonitorTarget "termux"
} catch {
    $invalidSplitFailed = $true
}
Assert-Equal $invalidSplitFailed $true "Termux monitor requires Termux bot"

$now = [DateTime]"2026-12-14T10:00:00Z"
Assert-Equal `
    (Get-MeetMonitorRecoveryDecision -Now $now -OfflineSince $null -LastRestart $null) `
    "observe" `
    "first offline observation"
Assert-Equal `
    (Get-MeetMonitorRecoveryDecision `
        -Now $now `
        -OfflineSince $now.AddMinutes(-2) `
        -LastRestart $null) `
    "wait" `
    "offline grace period"
Assert-Equal `
    (Get-MeetMonitorRecoveryDecision `
        -Now $now `
        -OfflineSince $now.AddMinutes(-4) `
        -LastRestart $now.AddMinutes(-5)) `
    "cooldown" `
    "restart cooldown"
Assert-Equal `
    (Get-MeetMonitorRecoveryDecision `
        -Now $now `
        -OfflineSince $now.AddMinutes(-4) `
        -LastRestart $now.AddMinutes(-11)) `
    "restart" `
    "sustained offline recovery"

$emptyRemoteFailed = $false
try {
    Get-UpdateDecision -Deployed "abc" -Remote ""
} catch {
    $emptyRemoteFailed = $true
}
Assert-Equal $emptyRemoteFailed $true "empty remote rejection"

$hiddenLauncher = Join-Path $PSScriptRoot "run-hidden.vbs"
$hiddenMarker = Join-Path ([IO.Path]::GetTempPath()) "asg-hidden-launcher-$PID.txt"
Remove-Item -LiteralPath $hiddenMarker -Force -ErrorAction SilentlyContinue
& cscript.exe //B //NoLogo $hiddenLauncher `
    -NoProfile `
    -Command "Set-Content -LiteralPath '$hiddenMarker' -Value hidden"
for ($attempt = 0; $attempt -lt 50 -and -not (Test-Path -LiteralPath $hiddenMarker); $attempt++) {
    Start-Sleep -Milliseconds 100
}
Assert-Equal (Test-Path -LiteralPath $hiddenMarker) $true "hidden launcher completion"
Assert-Equal (Get-Content -LiteralPath $hiddenMarker -Raw).Trim() "hidden" "hidden launcher output"
Remove-Item -LiteralPath $hiddenMarker -Force

$installerSource = Get-Content `
    -LiteralPath (Join-Path $PSScriptRoot "install-auto-deploy.ps1") `
    -Raw
$windowlessTaskActions = [regex]::Matches(
    $installerSource,
    'New-ScheduledTaskAction -Execute "wscript\.exe"'
).Count
Assert-Equal $windowlessTaskActions 2 "windowless scheduled task actions"

$traySource = Get-Content -LiteralPath (Join-Path $PSScriptRoot "tray-status.ps1") -Raw
Assert-Equal `
    ($traySource -match 'Start-Process -FilePath "wscript\.exe"') `
    $true `
    "windowless tray update action"

$meetInstallerSource = Get-Content `
    -LiteralPath (Join-Path $PSScriptRoot "install-meet-monitor-windows.ps1") `
    -Raw
Assert-Equal `
    ($meetInstallerSource -match 'New-ScheduledTaskTrigger -AtLogOn') `
    $true `
    "Meet Monitor starts at logon"
Assert-Equal `
    ($meetInstallerSource -match '-RestartCount 999') `
    $true `
    "Meet Monitor task restarts after failure"
Assert-Equal `
    ($meetInstallerSource -match '--load-extension=') `
    $true `
    "Meet Monitor task loads managed extension"
Assert-Equal `
    ($meetInstallerSource -match '--use-fake-ui-for-media-stream') `
    $true `
    "Meet Monitor task can clear the media permission prompt"
Assert-Equal `
    ($meetInstallerSource -match '--use-fake-device-for-media-stream') `
    $true `
    "Meet Monitor task cannot capture physical camera or microphone input"
Assert-Equal `
    ($meetInstallerSource -match '--test-type') `
    $true `
    "Meet Monitor task suppresses Chrome's test-flag warning"
Assert-Equal `
    ($meetInstallerSource -match '--enable-logging|--v=1') `
    $false `
    "Meet Monitor task avoids unbounded verbose diagnostics"

$watchdogSource = Get-Content `
    -LiteralPath (Join-Path $PSScriptRoot "watch-meet-monitor-windows.ps1") `
    -Raw
Assert-Equal `
    ($watchdogSource -match 'Get-MeetMonitorRecoveryDecision') `
    $true `
    "Meet Monitor watchdog uses bounded recovery decisions"
Assert-Equal `
    ($watchdogSource -match '--use-fake-device-for-media-stream') `
    $true `
    "Meet Monitor watchdog patches unsafe existing tasks"
Assert-Equal `
    ($watchdogSource -match '--test-type') `
    $true `
    "Meet Monitor watchdog keeps the test-flag warning suppressed"

$autoDeploySource = Get-Content `
    -LiteralPath (Join-Path $PSScriptRoot "auto-deploy.ps1") `
    -Raw
Assert-Equal `
    ($autoDeploySource -match 'watch-meet-monitor-windows\.ps1') `
    $true `
    "Windows auto-deploy checks Meet Monitor health"

Write-Output "deploy-lib tests passed"
