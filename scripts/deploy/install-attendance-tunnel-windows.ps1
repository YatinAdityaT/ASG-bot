[CmdletBinding()]
param(
    [string]$TokenPath = (
        Join-Path $env:LOCALAPPDATA `
            "ASGBotDeploy\runtime\private\attendance-tunnel.token"
    )
)

$ErrorActionPreference = "Stop"
Set-StrictMode -Version 2

$principal = New-Object Security.Principal.WindowsPrincipal(
    [Security.Principal.WindowsIdentity]::GetCurrent()
)
if (-not $principal.IsInRole(
    [Security.Principal.WindowsBuiltInRole]::Administrator
)) {
    throw "Run this script from an elevated PowerShell window."
}
$cloudflared = Get-Command cloudflared.exe -ErrorAction SilentlyContinue
if ($null -eq $cloudflared) {
    throw "cloudflared.exe is not available on PATH."
}
$TokenPath = [IO.Path]::GetFullPath($TokenPath)
if (-not (Test-Path -LiteralPath $TokenPath -PathType Leaf)) {
    throw "Attendance tunnel token does not exist: $TokenPath"
}
$token = (Get-Content -LiteralPath $TokenPath -Raw).Trim()
if ([string]::IsNullOrWhiteSpace($token)) {
    throw "Attendance tunnel token is empty."
}

$service = Get-Service -Name "cloudflared" -ErrorAction SilentlyContinue
if ($null -ne $service) {
    Write-Output "The cloudflared Windows service is already installed."
    if ($service.Status -ne "Running") {
        Start-Service -Name "cloudflared"
        Write-Output "The existing cloudflared service was started."
    }
    exit 0
}

try {
    & $cloudflared.Source service install $token
    if ($LASTEXITCODE -ne 0) {
        throw "cloudflared service install exited with code $LASTEXITCODE."
    }
} finally {
    $token = $null
}

$service = Get-Service -Name "cloudflared" -ErrorAction Stop
if ($service.Status -ne "Running") {
    Start-Service -Name "cloudflared"
}
Write-Output "Attendance tunnel service installed and started."
