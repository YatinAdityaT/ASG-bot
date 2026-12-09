[CmdletBinding()]
param(
    [Parameter(Mandatory = $true)]
    [ValidateSet("windows", "termux")]
    [string]$HostName,
    [string]$RepositoryRoot
)

$ErrorActionPreference = "Stop"
Set-StrictMode -Version 2

if ([string]::IsNullOrWhiteSpace($RepositoryRoot)) {
    $RepositoryRoot = (& git.exe -C $PSScriptRoot rev-parse --show-toplevel |
        Out-String).Trim()
    if ($LASTEXITCODE -ne 0) {
        throw "Could not locate the repository root."
    }
}
$RepositoryRoot = [IO.Path]::GetFullPath($RepositoryRoot)
if (-not (Test-Path -LiteralPath (
    Join-Path $RepositoryRoot ".git"
) -PathType Container)) {
    throw "RepositoryRoot is not a Git checkout: $RepositoryRoot"
}

$changes = (& git.exe -C $RepositoryRoot status --porcelain |
    Out-String).Trim()
if (-not [string]::IsNullOrWhiteSpace($changes)) {
    throw "The checkout has local changes. Commit or remove them before switching hosts."
}

& git.exe -C $RepositoryRoot pull --ff-only origin master
if ($LASTEXITCODE -ne 0) {
    throw "Could not fast-forward to origin/master."
}

$botTarget = Join-Path $RepositoryRoot "scripts\deploy\active-bot-target.txt"
$monitorTarget = Join-Path `
    $RepositoryRoot `
    "scripts\deploy\active-meet-monitor-target.txt"
$currentBot = (Get-Content -LiteralPath $botTarget -Raw).Trim()
$currentMonitor = (Get-Content -LiteralPath $monitorTarget -Raw).Trim()
if ($currentBot -eq $HostName -and $currentMonitor -eq $HostName) {
    Write-Output "Bot and Meet monitor already target $HostName."
    exit 0
}

[IO.File]::WriteAllText(
    $botTarget,
    "$HostName`n",
    [Text.UTF8Encoding]::new($false)
)
[IO.File]::WriteAllText(
    $monitorTarget,
    "$HostName`n",
    [Text.UTF8Encoding]::new($false)
)

& git.exe -C $RepositoryRoot add `
    "scripts/deploy/active-bot-target.txt" `
    "scripts/deploy/active-meet-monitor-target.txt"
if ($LASTEXITCODE -ne 0) {
    throw "Could not stage active-host files."
}
& git.exe -C $RepositoryRoot commit -m "ops: switch active host to $HostName"
if ($LASTEXITCODE -ne 0) {
    throw "Could not commit the active-host switch."
}
& git.exe -C $RepositoryRoot push origin HEAD:master
if ($LASTEXITCODE -ne 0) {
    throw "Could not push the active-host switch."
}

Write-Output (
    "Active bot and Meet monitor switched to $HostName. " +
    "Both deployers will apply the change on their next poll."
)
