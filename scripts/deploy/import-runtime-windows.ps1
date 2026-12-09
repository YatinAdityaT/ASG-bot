[CmdletBinding()]
param(
    [Parameter(Mandatory = $true)][string]$BundlePath,
    [string]$DeployRoot = (Join-Path $env:LOCALAPPDATA "ASGBotDeploy"),
    [string]$RepositoryURL = "https://github.com/YatinAdityaT/ASG-bot.git",
    [string]$PassphraseFile,
    [switch]$Force,
    [switch]$SkipInstall
)

$ErrorActionPreference = "Stop"
Set-StrictMode -Version 2

function Find-OpenSSL {
    $command = Get-Command openssl.exe -ErrorAction SilentlyContinue
    if ($null -ne $command) {
        return $command.Source
    }
    $gitCommand = Get-Command git.exe -ErrorAction SilentlyContinue
    if ($null -ne $gitCommand) {
        $gitRoot = Split-Path -Parent (Split-Path -Parent $gitCommand.Source)
        foreach ($candidate in @(
            (Join-Path $gitRoot "usr\bin\openssl.exe"),
            (Join-Path $gitRoot "mingw64\bin\openssl.exe")
        )) {
            if (Test-Path -LiteralPath $candidate -PathType Leaf) {
                return $candidate
            }
        }
    }
    throw "OpenSSL was not found. Install Git for Windows or add openssl.exe to PATH."
}

function Set-JsonProperty {
    param(
        [Parameter(Mandatory = $true)][object]$Object,
        [Parameter(Mandatory = $true)][string]$Name,
        [AllowEmptyString()][string]$Value
    )
    if ($null -eq $Object.PSObject.Properties[$Name]) {
        $Object | Add-Member -NotePropertyName $Name -NotePropertyValue $Value
    } else {
        $Object.$Name = $Value
    }
}

foreach ($commandName in @("git.exe", "go.exe", "tar.exe", "powershell.exe")) {
    if ($null -eq (Get-Command $commandName -ErrorAction SilentlyContinue)) {
        throw "Required command is unavailable: $commandName"
    }
}

$BundlePath = [IO.Path]::GetFullPath($BundlePath)
$DeployRoot = [IO.Path]::GetFullPath($DeployRoot)
if (-not (Test-Path -LiteralPath $BundlePath -PathType Leaf)) {
    throw "Runtime bundle does not exist: $BundlePath"
}
$openssl = Find-OpenSSL

$temporaryRoot = Join-Path ([IO.Path]::GetTempPath()) (
    "asg-bot-import-" + [guid]::NewGuid().ToString("N")
)
$archivePath = Join-Path $temporaryRoot "bundle.tar.gz"
$extractRoot = Join-Path $temporaryRoot "bundle"
$passphrasePath = Join-Path $temporaryRoot "passphrase"
New-Item -ItemType Directory -Path $extractRoot -Force | Out-Null

try {
    $temporaryPassphrase = [string]::IsNullOrWhiteSpace($PassphraseFile)
    if ($temporaryPassphrase) {
        $securePassphrase = Read-Host "Bundle passphrase" -AsSecureString
        $pointer = [Runtime.InteropServices.Marshal]::SecureStringToBSTR(
            $securePassphrase
        )
        try {
            $plainPassphrase = [Runtime.InteropServices.Marshal]::PtrToStringBSTR(
                $pointer
            )
            if ([string]::IsNullOrEmpty($plainPassphrase)) {
                throw "Bundle passphrase cannot be empty."
            }
            [IO.File]::WriteAllText(
                $passphrasePath,
                $plainPassphrase + [Environment]::NewLine,
                [Text.UTF8Encoding]::new($false)
            )
        } finally {
            if ($pointer -ne [IntPtr]::Zero) {
                [Runtime.InteropServices.Marshal]::ZeroFreeBSTR($pointer)
            }
            $plainPassphrase = $null
        }
    } else {
        $passphrasePath = [IO.Path]::GetFullPath($PassphraseFile)
        if (-not (Test-Path -LiteralPath $passphrasePath -PathType Leaf) -or
            (Get-Item -LiteralPath $passphrasePath).Length -eq 0) {
            throw "Passphrase file is missing or empty: $passphrasePath"
        }
    }

    & $openssl enc -d -aes-256-cbc -pbkdf2 -iter 200000 `
        -in $BundlePath `
        -out $archivePath `
        -pass "file:$passphrasePath"
    if ($LASTEXITCODE -ne 0) {
        throw "Could not decrypt the runtime bundle. Check the passphrase."
    }
    if ($temporaryPassphrase) {
        Remove-Item -LiteralPath $passphrasePath -Force
    }

    $entries = @(& tar.exe -tzf $archivePath)
    if ($LASTEXITCODE -ne 0 -or $entries.Count -eq 0) {
        throw "The decrypted runtime bundle is not a readable tar archive."
    }
    $allowedNames = @(
        "SHA256SUMS",
        "attendance-tunnel.token",
        "calendar-credentials.json",
        "config.local.json",
        "metadata.json",
        "whatsmeow.db"
    )
    foreach ($entry in $entries) {
        $normalized = ([string]$entry).Replace("\", "/").TrimStart("./")
        if ([string]::IsNullOrWhiteSpace($normalized)) {
            continue
        }
        if ($normalized.Contains("/") -or $normalized -notin $allowedNames) {
            throw "Runtime bundle contains an unexpected path: $entry"
        }
    }
    & tar.exe -xzf $archivePath -C $extractRoot
    if ($LASTEXITCODE -ne 0) {
        throw "Could not extract the runtime bundle."
    }

    foreach ($requiredName in @(
        "SHA256SUMS",
        "config.local.json",
        "metadata.json",
        "whatsmeow.db"
    )) {
        if (-not (Test-Path -LiteralPath (
            Join-Path $extractRoot $requiredName
        ) -PathType Leaf)) {
            throw "Runtime bundle is missing $requiredName."
        }
    }

    $checksumsPath = Join-Path $extractRoot "SHA256SUMS"
    foreach ($line in Get-Content -LiteralPath $checksumsPath) {
        if ($line -notmatch "^([0-9a-fA-F]{64})\s+\*?(.+)$") {
            throw "Runtime bundle contains an invalid checksum line."
        }
        $expectedHash = $Matches[1].ToUpperInvariant()
        $name = $Matches[2].Replace("\", "/").TrimStart("./")
        if ($name -eq "SHA256SUMS" -or
            $name.Contains("/") -or
            $name -notin $allowedNames) {
            throw "Runtime bundle checksum references an invalid path: $name"
        }
        $filePath = Join-Path $extractRoot $name
        if (-not (Test-Path -LiteralPath $filePath -PathType Leaf)) {
            throw "Runtime bundle checksum target is missing: $name"
        }
        $actualHash = (Get-FileHash -LiteralPath $filePath -Algorithm SHA256).Hash
        if ($actualHash -ne $expectedHash) {
            throw "Runtime bundle checksum failed for $name."
        }
    }

    $metadata = Get-Content `
        -LiteralPath (Join-Path $extractRoot "metadata.json") `
        -Raw | ConvertFrom-Json
    if ([int]$metadata.version -ne 1) {
        throw "Unsupported runtime bundle version: $($metadata.version)"
    }

    if (-not (Test-Path -LiteralPath $DeployRoot)) {
        & git.exe clone --branch master --single-branch $RepositoryURL $DeployRoot
        if ($LASTEXITCODE -ne 0) {
            throw "Could not clone the deployment repository."
        }
    } elseif (-not (Test-Path -LiteralPath (
        Join-Path $DeployRoot ".git"
    ) -PathType Container)) {
        throw "DeployRoot exists but is not a Git checkout: $DeployRoot"
    }

    $privateRoot = Join-Path $DeployRoot "runtime\private"
    $destinationDB = Join-Path $privateRoot "whatsmeow.db"
    $destinationConfig = Join-Path $DeployRoot "config.local.json"
    $destinationCalendar = Join-Path $privateRoot "calendar-credentials.json"
    $destinationTunnel = Join-Path $privateRoot "attendance-tunnel.token"

    $existing = @(
        @(
            $destinationDB,
            $destinationConfig,
            $destinationCalendar,
            $destinationTunnel
        ) | Where-Object { Test-Path -LiteralPath $_ }
    )
    if ($existing.Count -gt 0 -and -not $Force) {
        throw (
            "Existing runtime data would be replaced. Re-run with -Force " +
            "after verifying the target bot is stopped: " +
            ($existing -join ", ")
        )
    }
    if ($existing.Count -gt 0) {
        $backupRoot = Join-Path $DeployRoot (
            "runtime\port-backup-" + (Get-Date -Format "yyyyMMdd-HHmmss")
        )
        New-Item -ItemType Directory -Path $backupRoot -Force | Out-Null
        foreach ($path in $existing) {
            Copy-Item -LiteralPath $path -Destination $backupRoot -Force
        }
        Write-Output "Previous runtime files backed up to: $backupRoot"
    }

    New-Item -ItemType Directory -Path $privateRoot -Force | Out-Null
    Copy-Item `
        -LiteralPath (Join-Path $extractRoot "whatsmeow.db") `
        -Destination $destinationDB `
        -Force

    $config = Get-Content `
        -LiteralPath (Join-Path $extractRoot "config.local.json") `
        -Raw | ConvertFrom-Json
    Set-JsonProperty -Object $config -Name "dbPath" -Value $destinationDB
    if (Test-Path -LiteralPath (
        Join-Path $extractRoot "calendar-credentials.json"
    )) {
        Copy-Item `
            -LiteralPath (Join-Path $extractRoot "calendar-credentials.json") `
            -Destination $destinationCalendar `
            -Force
        Set-JsonProperty `
            -Object $config `
            -Name "accountabilityCalendarCredentialsFile" `
            -Value $destinationCalendar
    } elseif ($null -ne $config.PSObject.Properties[
        "accountabilityCalendarCredentialsFile"
    ]) {
        $config.accountabilityCalendarCredentialsFile = ""
    }
    $configJson = $config | ConvertTo-Json -Depth 20
    [IO.File]::WriteAllText(
        $destinationConfig,
        $configJson + [Environment]::NewLine,
        [Text.UTF8Encoding]::new($false)
    )

    if (Test-Path -LiteralPath (
        Join-Path $extractRoot "attendance-tunnel.token"
    )) {
        Copy-Item `
            -LiteralPath (Join-Path $extractRoot "attendance-tunnel.token") `
            -Destination $destinationTunnel `
            -Force
    }

    if (-not $SkipInstall) {
        $installer = Join-Path $DeployRoot "scripts\deploy\install-auto-deploy.ps1"
        & powershell.exe -NoProfile -ExecutionPolicy Bypass `
            -File $installer `
            -DeployRoot $DeployRoot `
            -RepositoryURL $RepositoryURL `
            -ConfigPath $destinationConfig
        if ($LASTEXITCODE -ne 0) {
            throw "Windows auto-deploy installation failed."
        }
    }

    Write-Output ""
    Write-Output "Phone runtime imported successfully."
    Write-Output "Database: $destinationDB"
    Write-Output "Config: $destinationConfig"
    if ($metadata.sourcePausedForCutover -ne $true) {
        Write-Warning (
            "This was a backup export, not a cutover export. The phone may " +
            "still be active; do not switch the target until it is paused."
        )
    }
    Write-Output (
        "When ready, switch both tracked targets to windows with: " +
        ".\scripts\deploy\switch-active-host.ps1 -HostName windows"
    )
    if (Test-Path -LiteralPath $destinationTunnel) {
        Write-Output (
            "Attendance tunnel token preserved at: $destinationTunnel"
        )
        Write-Output (
            "From elevated PowerShell, install its service with: " +
            ".\scripts\deploy\install-attendance-tunnel-windows.ps1"
        )
    }
    Write-Output (
        "After cutover, update apiAllowedOrigins if the laptop extension ID " +
        "differs from the phone extension ID."
    )
} finally {
    if (Test-Path -LiteralPath $temporaryRoot) {
        Remove-Item -LiteralPath $temporaryRoot -Recurse -Force
    }
}
