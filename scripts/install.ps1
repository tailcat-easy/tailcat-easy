<#
.SYNOPSIS
  Easy Tailcat one-line installer for Windows (PowerShell).

.DESCRIPTION
  Downloads the latest Easy Tailcat Windows release (EasyTailcat.exe + tailcat-easy.exe),
  verifies SHA256, installs to %LOCALAPPDATA%\EasyTailcat, adds to User PATH,
  and creates a Start Menu shortcut.

  Optional environment variables:
    EASY_TAILCAT_REPO         Repository base URL
    EASY_TAILCAT_VERSION      Release tag to install (default: latest)
    EASY_TAILCAT_TOKEN        API/access token for private repositories
    EASY_TAILCAT_DIR          Install directory
    EASY_TAILCAT_SKIP_VERIFY  Set to 1 to skip SHA256 verification (NOT recommended)

.EXAMPLE
  irm https://raw.githubusercontent.com/tailcat-easy/tailcat-easy/main/scripts/install.ps1 | iex
#>

$ErrorActionPreference = "Stop"
# The progress bar makes Invoke-WebRequest extremely slow on Windows PowerShell 5.1.
$ProgressPreference = "SilentlyContinue"

# Windows PowerShell 5.1 may default to TLS 1.0/1.1, which GitHub rejects.
try {
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
} catch {
    Write-Verbose "Could not enable TLS 1.2: $($_.Exception.Message)"
}

$RepoUrl    = if ($env:EASY_TAILCAT_REPO)    { $env:EASY_TAILCAT_REPO.TrimEnd('/') } else { "https://github.com/tailcat-easy/tailcat-easy" }
$Version    = if ($env:EASY_TAILCAT_VERSION) { $env:EASY_TAILCAT_VERSION }           else { "latest" }
$Token      = $env:EASY_TAILCAT_TOKEN
$InstallDir = if ($env:EASY_TAILCAT_DIR)     { $env:EASY_TAILCAT_DIR }               else { Join-Path $env:LOCALAPPDATA "EasyTailcat" }
$SkipVerify = ($env:EASY_TAILCAT_SKIP_VERIFY -eq "1")

# Detect Windows architecture
$ArchRaw = $null
try {
    $ArchRaw = [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString().ToLowerInvariant()
} catch {
    $ArchRaw = $null
}
if (-not $ArchRaw) {
    # Older .NET Framework builds lack RuntimeInformation; fall back to env vars.
    $ArchRaw = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
    $ArchRaw = "$ArchRaw".ToLowerInvariant()
}
switch ($ArchRaw) {
    "x64"   { $Arch = "amd64" }
    "amd64" { $Arch = "amd64" }
    "arm64" { $Arch = "arm64" }
    default { throw "Unsupported Windows architecture: $ArchRaw" }
}

$Uri = [System.Uri]$RepoUrl
$HostPart = "$($Uri.Scheme)://$($Uri.Authority)"
$RepoPath = $Uri.AbsolutePath.Trim('/')
$HostLower = $Uri.Host.ToLowerInvariant()
$IsGitHub = ($HostLower -eq "github.com") -or $HostLower.EndsWith(".github.com")

$Headers = @{}
if ($Token) {
    if ($IsGitHub) {
        $Headers["Authorization"] = "Bearer $Token"
        $Headers["Accept"] = "application/vnd.github+json"
    } else {
        $Headers["Authorization"] = "token $Token"
    }
}

$Release = $null
$Tag = $null
if ($IsGitHub -and -not $Token) {
    if ($Version -eq "latest") {
        Write-Host "Resolving latest Easy Tailcat release..." -ForegroundColor Cyan
        try {
            $Req = [System.Net.HttpWebRequest]::Create("$RepoUrl/releases/latest")
            $Req.AllowAutoRedirect = $false
            $Req.Method = "HEAD"
            $Req.UserAgent = "EasyTailcat-Installer"
            $Resp = $Req.GetResponse()
            try {
                $Loc = $Resp.Headers["Location"]
                if ($Loc -and $Loc -match '/releases/tag/([^/?#]+)') {
                    $Tag = $Matches[1]
                }
            } finally {
                $Resp.Close()
            }
        } catch {
            $Tag = $null
        }
    } else {
        $Tag = $Version
    }
}

if (-not $Tag) {
    if ($IsGitHub) {
        $ApiUrl = if ($Version -eq "latest") { "https://api.github.com/repos/$RepoPath/releases/latest" } else { "https://api.github.com/repos/$RepoPath/releases/tags/$Version" }
    } else {
        $ApiUrl = if ($Version -eq "latest") { "$HostPart/api/v1/repos/$RepoPath/releases/latest" } else { "$HostPart/api/v1/repos/$RepoPath/releases/tags/$Version" }
    }

    Write-Host "Fetching Easy Tailcat release ($Version)..." -ForegroundColor Cyan
    $Release = Invoke-RestMethod -UseBasicParsing -Uri $ApiUrl -Headers $Headers
    $Tag = $Release.tag_name
    if (-not $Tag) { throw "Failed to resolve release tag from $ApiUrl" }
}

$ArchiveName = "tailcat-easy-$Tag-windows-$Arch.zip"
$SumsName    = "SHA256SUMS.txt"

# Download a release asset. Private GitHub repos do not serve /releases/download/
# URLs to API tokens, so with a token on GitHub the asset is fetched via the REST API.
function Get-ReleaseAsset {
    param(
        [Parameter(Mandatory = $true)][string]$Name,
        [Parameter(Mandatory = $true)][string]$OutFile
    )
    if ($IsGitHub -and $Token) {
        $Asset = @($Release.assets) | Where-Object { $_.name -eq $Name } | Select-Object -First 1
        if (-not $Asset -or -not $Asset.url) { throw "Asset $Name not found in release $Tag" }
        # Resolve the 302 redirect manually so Windows PowerShell 5.1 does not
        # forward the GitHub Authorization header to the pre-signed blob host.
        $Req = [System.Net.HttpWebRequest]::Create($Asset.url)
        $Req.AllowAutoRedirect = $false
        $Req.Method = "GET"
        $Req.Accept = "application/octet-stream"
        $Req.UserAgent = "EasyTailcat-Installer"
        $Req.Headers["Authorization"] = "Bearer $Token"
        $DownloadUrl = $null
        $Resp = $Req.GetResponse()
        try {
            $StatusCode = [int]$Resp.StatusCode
            $RedirectUrl = $Resp.Headers["Location"]
            if ($StatusCode -ge 300 -and $StatusCode -lt 400 -and $RedirectUrl) {
                $DownloadUrl = (New-Object System.Uri -ArgumentList ([System.Uri]$Asset.url), $RedirectUrl).AbsoluteUri
            } else {
                $InStream = $Resp.GetResponseStream()
                $OutStream = [System.IO.File]::Create($OutFile)
                try {
                    $InStream.CopyTo($OutStream)
                } finally {
                    $OutStream.Dispose()
                    $InStream.Dispose()
                }
            }
        } finally {
            $Resp.Close()
        }
        if ($DownloadUrl) {
            Invoke-WebRequest -UseBasicParsing -Uri $DownloadUrl -OutFile $OutFile
        }
    } else {
        Invoke-WebRequest -UseBasicParsing -Uri "$RepoUrl/releases/download/$Tag/$Name" -Headers $Headers -OutFile $OutFile
    }
}

function Stop-Unverified([string]$Reason) {
    throw "$Reason -- refusing to install an unverified binary (set EASY_TAILCAT_SKIP_VERIFY=1 to bypass at your own risk)"
}

$TmpDir = Join-Path ([System.IO.Path]::GetTempPath()) ("easy-tailcat-" + [System.Guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Path $TmpDir | Out-Null

try {
    $ZipPath = Join-Path $TmpDir $ArchiveName
    Write-Host "Downloading $ArchiveName..." -ForegroundColor Cyan
    Get-ReleaseAsset -Name $ArchiveName -OutFile $ZipPath

    # Verify SHA256 (fail closed unless explicitly skipped)
    if ($SkipVerify) {
        Write-Warning "EASY_TAILCAT_SKIP_VERIFY=1: skipping SHA256 verification of $ArchiveName. The download is NOT verified."
    } else {
        $SumsPath = Join-Path $TmpDir $SumsName
        try {
            Get-ReleaseAsset -Name $SumsName -OutFile $SumsPath
        } catch {
            Stop-Unverified "Could not download $SumsName for release ${Tag}: $($_.Exception.Message)"
        }

        $Expected = $null
        foreach ($Line in (Get-Content -Path $SumsPath)) {
            $Parts = $Line.Trim() -split '\s+', 2
            if ($Parts.Count -eq 2 -and $Parts[1].TrimStart('*') -eq $ArchiveName) {
                $Expected = $Parts[0].ToLowerInvariant()
                break
            }
        }
        if (-not $Expected) { Stop-Unverified "No checksum entry for $ArchiveName in $SumsName" }

        $Actual = (Get-FileHash -Path $ZipPath -Algorithm SHA256).Hash.ToLowerInvariant()
        if ($Actual -ne $Expected) {
            throw "SHA256 mismatch for ${ArchiveName}: expected $Expected, got $Actual"
        }
        Write-Host "SHA256 verified." -ForegroundColor Green
    }

    $ExtractRoot = Join-Path $TmpDir "extract"
    Expand-Archive -Path $ZipPath -DestinationPath $ExtractRoot -Force
    $StageDir = Join-Path $ExtractRoot "tailcat-easy-$Tag-windows-$Arch"

    New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null

    # Stop running EasyTailcat / tailcat-easy binaries before replacing so Windows
    # file locks do not fail the upgrade.
    $WasGuiRunning = $false
    $RunningProcs = @(Get-Process -Name "EasyTailcat", "tailcat-easy" -ErrorAction SilentlyContinue)
    if ($RunningProcs.Count -gt 0) {
        Write-Host "Stopping running Easy Tailcat process(es) before upgrade..." -ForegroundColor Yellow
        foreach ($Proc in $RunningProcs) {
            if ($Proc.ProcessName -ieq "EasyTailcat") { $WasGuiRunning = $true }
            try { $null = $Proc.CloseMainWindow() } catch {}
        }
        Start-Sleep -Milliseconds 800
        foreach ($Proc in $RunningProcs) {
            if (-not $Proc.HasExited) {
                try { Stop-Process -Id $Proc.Id -Force -ErrorAction SilentlyContinue } catch {}
            }
        }
        Start-Sleep -Milliseconds 500
    }

    Copy-Item -Path (Join-Path $StageDir "EasyTailcat.exe") -Destination (Join-Path $InstallDir "EasyTailcat.exe") -Force
    Copy-Item -Path (Join-Path $StageDir "tailcat-easy.exe") -Destination (Join-Path $InstallDir "tailcat-easy.exe") -Force

    # Add InstallDir to User PATH cleanly
    $UserPath = [Environment]::GetEnvironmentVariable("Path", "User")
    $Entries = @()
    if ($UserPath) { $Entries = $UserPath -split ';' | Where-Object { $_ -ne "" } }
    if ($Entries -notcontains $InstallDir) {
        $NewPath = (@($Entries) + $InstallDir) -join ';'
        [Environment]::SetEnvironmentVariable("Path", $NewPath, "User")
        $env:Path = "$InstallDir;$env:Path"
    }

    # Create Start Menu shortcut
    try {
        $StartMenuDir = Join-Path $env:APPDATA "Microsoft\Windows\Start Menu\Programs"
        $ShortcutPath = Join-Path $StartMenuDir "Easy Tailcat.lnk"
        $WshShell = New-Object -ComObject WScript.Shell
        $Shortcut = $WshShell.CreateShortcut($ShortcutPath)
        $Shortcut.TargetPath = Join-Path $InstallDir "EasyTailcat.exe"
        $Shortcut.WorkingDirectory = $InstallDir
        $Shortcut.Description = "Easy Tailcat"
        $Shortcut.Save()
    } catch {
        # Shortcut creation is best-effort
        Write-Warning "Could not create Start Menu shortcut: $($_.Exception.Message)"
    }

    if ($WasGuiRunning) {
        try {
            Start-Process -FilePath (Join-Path $InstallDir "EasyTailcat.exe") -ArgumentList "--minimized"
            Write-Host "Relaunched EasyTailcat.exe in background." -ForegroundColor Cyan
        } catch {
            Write-Warning "Could not relaunch EasyTailcat.exe automatically: $($_.Exception.Message)"
        }
    }

    Write-Host ""
    Write-Host "Easy Tailcat $Tag installed to $InstallDir" -ForegroundColor Green
    Write-Host "  - GUI: EasyTailcat.exe (added to Start Menu)"
    Write-Host "  - CLI: tailcat-easy.exe (added to User PATH)"
    Write-Host ""
    Write-Host "Quick Start:"
    Write-Host "  Launch GUI:    Start-Process `"$InstallDir\EasyTailcat.exe`""
    Write-Host "  AI MCP server: tailcat-easy mcp"
} finally {
    Remove-Item -Path $TmpDir -Recurse -Force -ErrorAction SilentlyContinue
}
