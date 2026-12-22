$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

$NoInitRequested = $false
$ForceRequested = $false
$VersionArgument = ''
for ($installerIndex = 0; $installerIndex -lt $args.Count; $installerIndex++) {
    $installerArg = [string]$args[$installerIndex]
    if ($installerArg -ieq '-NoInit' -or $installerArg -ieq '--no-init') {
        $NoInitRequested = $true
    } elseif ($installerArg -ieq '-Force' -or $installerArg -ieq '--force') {
        $ForceRequested = $true
    } elseif ($installerArg -ieq '-Version' -or $installerArg -ieq '--version') {
        if ($installerIndex + 1 -ge $args.Count) {
            throw 'herdr-notice install: -Version requires a value'
        }
        $installerIndex++
        $VersionArgument = [string]$args[$installerIndex]
    } elseif ($installerArg -imatch '^--version=(.+)$') {
        $VersionArgument = $Matches[1]
    } else {
        throw "herdr-notice install: unknown argument: $installerArg"
    }
}

function Get-EnvValue {
    param([Parameter(Mandatory = $true)][string]$Name)
    $value = [Environment]::GetEnvironmentVariable($Name)
    if ($null -eq $value) {
        return ''
    }
    return $value
}

function Fail {
    param([Parameter(Mandatory = $true)][string]$Message)
    throw "herdr-notice install: $Message"
}

function Expand-DownloadUrl {
    param([Parameter(Mandatory = $true)][string]$Url)
    $versionValue = if ($version) { $version } else { 'latest' }
    return $Url.Replace('{os}', 'windows').Replace('{arch}', $arch).Replace('{version}', $versionValue).Replace('{ext}', '.exe')
}

function Invoke-Download {
    param(
        [Parameter(Mandatory = $true)][string]$Uri,
        [Parameter(Mandatory = $true)][string]$OutFile
    )
    if ($Uri -match '^file://') {
        $localPath = ([Uri]$Uri).LocalPath
        Copy-Item -LiteralPath $localPath -Destination $OutFile -Force
        return
    }
    if ($Uri -match '^https?://') {
        Invoke-WebRequest -UseBasicParsing -Uri $Uri -OutFile $OutFile | Out-Null
        return
    }
    if (Test-Path -LiteralPath $Uri -PathType Leaf) {
        Copy-Item -LiteralPath $Uri -Destination $OutFile -Force
        return
    }
    Fail "unsupported download URL: $Uri"
}

function Try-Download {
    param(
        [Parameter(Mandatory = $true)][string]$Uri,
        [Parameter(Mandatory = $true)][string]$OutFile
    )
    try {
        Invoke-Download -Uri $Uri -OutFile $OutFile
        return $true
    } catch {
        if (Test-Path -LiteralPath $OutFile) {
            Remove-Item -LiteralPath $OutFile -Force -ErrorAction SilentlyContinue
        }
        return $false
    }
}

function Resolve-GitHubRepoSlug {
    param([AllowEmptyString()][string]$Repo)

    if (-not $Repo) {
        return $null
    }
    if ($Repo -match '^[^/:]+/[^/]+$') {
        return $Repo.Trim('/')
    }
    if ($Repo -notmatch '^https?://github\.com/') {
        return $null
    }
    $tail = ($Repo -replace '^https?://github\.com/', '').Trim('/')
    if ($tail -match '^(?<slug>[^/]+/[^/]+)/releases(?:/|$)') {
        return $Matches['slug']
    }
    if ($tail -match '^(?<slug>[^/]+/[^/]+?)(?:\.git)?$') {
        return $Matches['slug']
    }
    return $null
}

function Get-ReleaseTagFromUrl {
    param([AllowEmptyString()][string]$Value)

    if (-not $Value) {
        return $null
    }
    $match = [regex]::Match($Value, '/releases/tag/([^/?#]+)')
    if (-not $match.Success) {
        return $null
    }
    $tag = $match.Groups[1].Value
    if ($tag -match '\s' -or $tag.Contains('/')) {
        return $null
    }
    return $tag
}

function Resolve-LatestVersionFromRedirect {
    param([Parameter(Mandatory = $true)][string]$RepoSlug)

    $latestUrl = "https://github.com/$RepoSlug/releases/latest"
    $request = [System.Net.HttpWebRequest]::Create($latestUrl)
    $request.Method = 'GET'
    $request.AllowAutoRedirect = $false
    $request.UserAgent = 'herdr-notice-installer'
    $request.Accept = 'text/html,application/xhtml+xml'
    $request.Timeout = 20000
    $request.ReadWriteTimeout = 20000
    $response = $null
    try {
        try {
            $response = $request.GetResponse()
        } catch [System.Net.WebException] {
            if ($null -eq $_.Exception.Response) {
                return $null
            }
            $response = $_.Exception.Response
        }
        $tag = Get-ReleaseTagFromUrl -Value $response.Headers['Location']
        if ($tag) {
            return $tag
        }
        if ($null -ne $response.ResponseUri) {
            $tag = Get-ReleaseTagFromUrl -Value $response.ResponseUri.AbsoluteUri
            if ($tag) {
                return $tag
            }
        }
        return $null
    } catch {
        return $null
    } finally {
        if ($null -ne $response) {
            $response.Dispose()
        }
    }
}

function Resolve-LatestVersionFromApi {
    param([Parameter(Mandatory = $true)][string]$RepoSlug)

    $headers = @{
        Accept = 'application/vnd.github+json'
        'User-Agent' = 'herdr-notice-installer'
    }
    $token = Get-EnvValue 'GH_TOKEN'
    if (-not $token) {
        $token = Get-EnvValue 'GITHUB_TOKEN'
    }
    if ($token) {
        $headers['Authorization'] = "Bearer $token"
    }
    try {
        $release = Invoke-RestMethod -Uri "https://api.github.com/repos/$RepoSlug/releases/latest" -Headers $headers -Method Get
    } catch {
        return $null
    }
    $tag = [string]$release.tag_name
    if (-not $tag -or $tag -match '\s' -or $tag.Contains('/')) {
        return $null
    }
    return $tag
}

function Resolve-LatestVersion {
    param([Parameter(Mandatory = $true)][string]$RepoSlug)

    $tag = Resolve-LatestVersionFromRedirect -RepoSlug $RepoSlug
    if ($tag) {
        return $tag
    }
    return Resolve-LatestVersionFromApi -RepoSlug $RepoSlug
}

function Assert-Version {
    param([AllowEmptyString()][string]$Value)

    if ($Value -match '\s' -or $Value.Contains('/')) {
        Fail "invalid release version: $Value"
    }
}

function Normalize-Version {
    param([AllowEmptyString()][string]$Value)

    if (-not $Value) {
        return ''
    }
    if ($Value.StartsWith('v', [StringComparison]::OrdinalIgnoreCase)) {
        return $Value.Substring(1)
    }
    return $Value
}

function Get-InstalledVersion {
    param([Parameter(Mandatory = $true)][string]$Path)

    if (-not (Test-Path -LiteralPath $Path -PathType Leaf)) {
        return $null
    }
    try {
        $output = @(& $Path version 2>$null)
        if ($LASTEXITCODE -ne 0) {
            return $null
        }
    } catch {
        return $null
    }
    foreach ($line in $output) {
        $text = [string]$line
        if ($text -match '^version:\s*(\S+)') {
            return $Matches[1]
        }
    }
    return $null
}

function Get-FileSha256 {
    param([Parameter(Mandatory = $true)][string]$Path)
    return (Get-FileHash -LiteralPath $Path -Algorithm SHA256).Hash.ToLowerInvariant()
}

function Assert-Sha256 {
    param(
        [Parameter(Mandatory = $true)][string]$Path,
        [Parameter(Mandatory = $true)][string]$Expected
    )
    if ($Expected -notmatch '^[0-9A-Fa-f]{64}$') {
        Fail "invalid SHA-256 value for $(Split-Path -Leaf $Path)"
    }
    $actual = Get-FileSha256 -Path $Path
    if ($actual -ne $Expected.ToLowerInvariant()) {
        Fail "SHA-256 mismatch for $(Split-Path -Leaf $Path) (expected $($Expected.ToLowerInvariant()), got $actual)"
    }
}

function Find-Checksum {
    param(
        [Parameter(Mandatory = $true)][string]$ChecksumPath,
        [Parameter(Mandatory = $true)][string]$AssetName
    )
    $lines = @(Get-Content -LiteralPath $ChecksumPath | Where-Object { $_.Trim() -ne '' })
    foreach ($line in $lines) {
        if ($line -match '^\s*([0-9A-Fa-f]{64})\s+\*?(.+?)\s*$') {
            if ($Matches[2] -ieq $AssetName) {
                return $Matches[1].ToLowerInvariant()
            }
        }
    }
    if ($lines.Count -eq 1 -and $lines[0].Trim() -match '^[0-9A-Fa-f]{64}$') {
        return $lines[0].Trim().ToLowerInvariant()
    }
    return $null
}

function Expand-LocalArchive {
    param(
        [Parameter(Mandatory = $true)][string]$Archive,
        [Parameter(Mandatory = $true)][string]$Destination
    )
    try {
        Add-Type -AssemblyName System.IO.Compression.FileSystem -ErrorAction Stop
    } catch {
    }
    $zip = [IO.Compression.ZipFile]::OpenRead($Archive)
    try {
        foreach ($entry in $zip.Entries) {
            $entryName = $entry.FullName.Replace('\', '/')
            if ($entryName.StartsWith('/') -or $entryName -match '(^|/)\.\.(/|$)') {
                Fail "archive contains unsafe path: $($entry.FullName)"
            }
        }
    } finally {
        $zip.Dispose()
    }
    Expand-Archive -LiteralPath $Archive -DestinationPath $Destination -Force
}

function Find-ExpectedBinary {
    param(
        [Parameter(Mandatory = $true)][string]$Root,
        [Parameter(Mandatory = $true)][string]$Architecture
    )
    $names = @('herdr-notice.exe', "herdr-notice-windows-${Architecture}.exe")
    $found = Get-ChildItem -LiteralPath $Root -Recurse -File -ErrorAction Stop |
        Where-Object { $names -contains $_.Name } |
        Select-Object -First 1
    if ($null -eq $found) {
        return $null
    }
    return $found.FullName
}

function Test-SamePath {
    param(
        [AllowEmptyString()][string]$Left,
        [AllowEmptyString()][string]$Right
    )
    if (-not $Left -or -not $Right) {
        return $false
    }
    $leftExpanded = [Environment]::ExpandEnvironmentVariables($Left)
    $rightExpanded = [Environment]::ExpandEnvironmentVariables($Right)
    return [string]::Equals(
        $leftExpanded.TrimEnd([char]'\'),
        $rightExpanded.TrimEnd([char]'\'),
        [StringComparison]::OrdinalIgnoreCase
    )
}

function Update-UserPath {
    param([Parameter(Mandatory = $true)][string]$Directory)

    $changed = $false
    $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
    $entries = @()
    if ($userPath) {
        $entries = @($userPath.Split([char]';') | ForEach-Object { $_.Trim() } | Where-Object { $_ -ne '' })
    }
    $filtered = @()
    $found = $false
    foreach ($entry in $entries) {
        if (Test-SamePath -Left $entry -Right $Directory) {
            if (-not $found) {
                $filtered += $Directory
                $found = $true
            }
        } else {
            $filtered += $entry
        }
    }
    if (-not $found) {
        $filtered += $Directory
    }
    $newUserPath = $filtered -join ';'
    if ($newUserPath -ne $userPath) {
        [Environment]::SetEnvironmentVariable('Path', $newUserPath, 'User')
        $changed = $true
    }

    $processPath = $env:Path
    $processEntries = @()
    if ($processPath) {
        $processEntries = @($processPath.Split([char]';') | ForEach-Object { $_.Trim() } | Where-Object { $_ -ne '' })
    }
    $processFiltered = @()
    $processFound = $false
    foreach ($entry in $processEntries) {
        if (Test-SamePath -Left $entry -Right $Directory) {
            if (-not $processFound) {
                $processFiltered += $Directory
                $processFound = $true
            }
        } else {
            $processFiltered += $entry
        }
    }
    if (-not $processFound) {
        $processFiltered += $Directory
    }
    $env:Path = $processFiltered -join ';'
    return $changed
}

function Send-EnvironmentChange {
    try {
        if (-not ('Win32.NativeMethods' -as [type])) {
            Add-Type -Namespace Win32 -Name NativeMethods -MemberDefinition @'
[DllImport("user32.dll", SetLastError = true, CharSet = CharSet.Auto)]
public static extern IntPtr SendMessageTimeout(
    IntPtr hWnd,
    uint Msg,
    UIntPtr wParam,
    string lParam,
    uint fuFlags,
    uint uTimeout,
    out UIntPtr lpdwResult);
'@
        }
        $result = [UIntPtr]::Zero
        [Win32.NativeMethods]::SendMessageTimeout(
            [IntPtr]0xffff,
            0x001A,
            [UIntPtr]::Zero,
            'Environment',
            2,
            5000,
            [ref]$result
        ) | Out-Null
    } catch {
        # Broadcasting is best-effort; new terminals will still read the user PATH.
    }
}

try {
    [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12
} catch {
}

$arch = ''
try {
    $arch = [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString()
} catch {
}
if (-not $arch) {
    $arch = Get-EnvValue 'PROCESSOR_ARCHITECTURE'
}
if ($arch -ieq 'x86') {
    $arch = Get-EnvValue 'PROCESSOR_ARCHITEW6432'
}
switch -Regex ($arch) {
    '^(X64|AMD64)$' {
        $arch = 'amd64'
    }
    '^Arm64$' {
        $arch = 'arm64'
    }
    default {
        Fail "unsupported architecture: $arch"
    }
}

$localAppData = [Environment]::GetFolderPath('LocalApplicationData')
if (-not $localAppData) {
    $localAppData = Get-EnvValue 'LOCALAPPDATA'
}
if (-not $localAppData) {
    Fail 'LOCALAPPDATA is not available'
}
$installDir = Join-Path $localAppData 'herdr-notice'
$installPath = Join-Path $installDir 'herdr-notice.exe'

$repo = Get-EnvValue 'HERDR_NOTICE_REPO'
if (-not $repo) {
    $repo = 'ahjsrhj/herdr-notice'
}
$version = Get-EnvValue 'HERDR_NOTICE_VERSION'
if ($VersionArgument) {
    $version = $VersionArgument
}
$customUrl = Get-EnvValue 'HERDR_NOTICE_DOWNLOAD_URL'
$localBin = Get-EnvValue 'HERDR_NOTICE_LOCAL_BIN'
$expectedSha = Get-EnvValue 'HERDR_NOTICE_SHA256'
$checksumUrl = Get-EnvValue 'HERDR_NOTICE_CHECKSUM_URL'
$requireChecksum = Get-EnvValue 'HERDR_NOTICE_REQUIRE_CHECKSUM'
$noInitEnv = Get-EnvValue 'HERDR_NOTICE_NO_INIT'
$skipInit = $NoInitRequested -or ($noInitEnv -match '^(1|true|yes|on)$')
$forceEnv = Get-EnvValue 'HERDR_NOTICE_FORCE'
$force = $ForceRequested -or ($forceEnv -match '^(1|true|yes|on)$')

$configPath = ''
$hadConfig = $false
$configOverride = Get-EnvValue 'HERDR_NOTICE_CONFIG'
if ($configOverride) {
    $configPath = $configOverride
    $hadConfig = Test-Path -LiteralPath $configPath -PathType Leaf
} else {
    $appData = Get-EnvValue 'APPDATA'
    if (-not $appData) {
        $appData = [Environment]::GetFolderPath('ApplicationData')
    }
    if ($appData) {
        $configPath = Join-Path $appData 'herdr-notice\config.toml'
        $hadConfig = Test-Path -LiteralPath $configPath -PathType Leaf
    }
    if (-not $hadConfig) {
        $userProfile = Get-EnvValue 'USERPROFILE'
        if (-not $userProfile) {
            $userProfile = [Environment]::GetFolderPath('UserProfile')
        }
        if ($userProfile) {
            $compatConfig = Join-Path $userProfile '.config\herdr-notice\config.toml'
            if (Test-Path -LiteralPath $compatConfig -PathType Leaf) {
                $configPath = $compatConfig
                $hadConfig = $true
            }
        }
    }
}

$tempRoot = [IO.Path]::GetTempPath()
$tempDir = Join-Path $tempRoot ('herdr-notice-install-' + [Guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $tempDir -Force | Out-Null
$stagedPath = $null

try {
    $localMode = $false
    $remoteManaged = $false
    $releaseBase = ''
    $customBase = ''
    $sourceFile = $null
    $assetName = $null
    $downloadUrl = $null
    $targetVersion = ''
    $resolvedLatest = $false
    $installedVersion = $null

    if ($localBin) {
        $localMode = $true
        if (-not (Test-Path -LiteralPath $localBin -PathType Leaf)) {
            Fail "local binary or archive not found: $localBin"
        }
        $sourceFile = (Resolve-Path -LiteralPath $localBin).Path
        $assetName = Split-Path -Leaf $sourceFile
        if ($version -and $version -ne 'latest') {
            Assert-Version -Value $version
            $targetVersion = $version
        }
    } elseif ($customUrl) {
        Assert-Version -Value $version
        $downloadUrl = Expand-DownloadUrl -Url $customUrl
        $urlPath = ($downloadUrl -split '\?')[0]
        $lastSlash = $urlPath.LastIndexOf('/')
        if ($lastSlash -ge 0) {
            $assetName = $urlPath.Substring($lastSlash + 1)
        } else {
            $assetName = $urlPath
        }
        if (-not $assetName) {
            $assetName = 'herdr-notice-windows-' + $arch + '.exe'
        }
        $sourceFile = Join-Path $tempDir $assetName
        if ($downloadUrl -match '^https?://') {
            $lastSlash = $urlPath.LastIndexOf('/')
            if ($lastSlash -gt 0) {
                $customBase = $urlPath.Substring(0, $lastSlash)
            }
        }
        if ($version -and $version -ne 'latest') {
            $targetVersion = $version
        }
    } else {
        $remoteManaged = $true
        $repoSlug = Resolve-GitHubRepoSlug -Repo $repo
        if ($repoSlug) {
            if (-not $version -or $version -eq 'latest') {
                $version = Resolve-LatestVersion -RepoSlug $repoSlug
                if ($version) {
                    Assert-Version -Value $version
                    $targetVersion = $version
                    $resolvedLatest = $true
                    $releaseBase = "https://github.com/$repoSlug/releases/download/$version"
                } else {
                    $releaseBase = "https://github.com/$repoSlug/releases/latest/download"
                    Write-Warning "could not resolve the latest release tag for $repoSlug; downloading directly from $releaseBase"
                }
            } else {
                Assert-Version -Value $version
                $targetVersion = $version
                $releaseBase = "https://github.com/$repoSlug/releases/download/$version"
            }
        } elseif ($repo -match '^https?://') {
            if ($version -and $version -ne 'latest') {
                Assert-Version -Value $version
                $targetVersion = $version
                $releaseBase = $repo.TrimEnd([char]'/') + '/' + $version
            } else {
                $releaseBase = $repo.TrimEnd([char]'/')
            }
        } else {
            Fail "invalid repository or release base URL: $repo"
        }
    }

    if ($targetVersion -and (Test-Path -LiteralPath $installPath -PathType Leaf)) {
        $installedVersion = Get-InstalledVersion -Path $installPath
        if (-not $force -and $installedVersion -and
            ((Normalize-Version -Value $installedVersion) -ieq (Normalize-Version -Value $targetVersion))) {
            if ($resolvedLatest) {
                Write-Host "herdr-notice $targetVersion is already the latest version at $installPath; skipping download"
            } else {
                Write-Host "herdr-notice $targetVersion is already installed at $installPath; skipping download"
            }
            return
        }
    }
    if ($force -and $targetVersion) {
        Write-Host "force reinstalling herdr-notice $targetVersion"
    } elseif ($installedVersion -and $targetVersion) {
        Write-Host "updating herdr-notice from $installedVersion to $targetVersion"
    }

    if ($localMode) {
    } elseif ($customUrl) {
        Invoke-Download -Uri $downloadUrl -OutFile $sourceFile
    } else {
        foreach ($candidate in @("herdr-notice-windows-${arch}.exe", "herdr-notice-windows-${arch}.zip")) {
            $candidateUrl = $releaseBase.TrimEnd([char]'/') + '/' + $candidate
            $candidatePath = Join-Path $tempDir $candidate
            if (Try-Download -Uri $candidateUrl -OutFile $candidatePath) {
                $assetName = $candidate
                $sourceFile = $candidatePath
                $downloadUrl = $candidateUrl
                break
            }
        }
        if (-not $sourceFile) {
            Fail "failed to download herdr-notice for windows/$arch from $releaseBase"
        }
    }

    $checksumFile = Join-Path $tempDir 'checksums.txt'
    $haveChecksumFile = $false
    if (-not $expectedSha) {
        if ($checksumUrl) {
            Invoke-Download -Uri $checksumUrl -OutFile $checksumFile
            $haveChecksumFile = $true
        } elseif (-not $localMode) {
            foreach ($base in @($releaseBase, $customBase)) {
                if (-not $base) {
                    continue
                }
                foreach ($checksumName in @('checksums.txt', 'SHA256SUMS')) {
                    if (Try-Download -Uri ($base.TrimEnd([char]'/') + '/' + $checksumName) -OutFile $checksumFile) {
                        $haveChecksumFile = $true
                        break
                    }
                }
                if ($haveChecksumFile) {
                    break
                }
            }
            if (-not $haveChecksumFile -and $customUrl -and $downloadUrl) {
                if (Try-Download -Uri ($downloadUrl + '.sha256') -OutFile $checksumFile) {
                    $haveChecksumFile = $true
                }
            }
        }
    }
    if (-not $expectedSha -and $haveChecksumFile) {
        $expectedSha = Find-Checksum -ChecksumPath $checksumFile -AssetName $assetName
    }
    if ($expectedSha) {
        Assert-Sha256 -Path $sourceFile -Expected $expectedSha
    } else {
        if ($requireChecksum -match '^(1|true|yes)$') {
            Fail "checksum not found for $assetName"
        }
        if ($remoteManaged) {
            Fail "checksum not found for $assetName"
        }
        if (-not $localMode) {
            Write-Warning "checksum not available for $assetName; skipping verification"
        }
    }

    $binaryPath = $sourceFile
    if ($sourceFile -match '\.zip$') {
        $extractDir = Join-Path $tempDir 'extract'
        New-Item -ItemType Directory -Path $extractDir -Force | Out-Null
        Expand-LocalArchive -Archive $sourceFile -Destination $extractDir
        $binaryPath = Find-ExpectedBinary -Root $extractDir -Architecture $arch
        if (-not $binaryPath) {
            Fail 'archive does not contain an expected herdr-notice.exe'
        }
    }

    $taskWasRunning = $false
    $processWasRunning = $false
    if (Test-Path -LiteralPath $installPath -PathType Leaf) {
        try {
            $task = Get-ScheduledTask -TaskName 'herdr-notice' -ErrorAction Stop
            if ($task.State.ToString() -eq 'Running') {
                $taskWasRunning = $true
            }
        } catch {
        }
        try {
            $process = Get-CimInstance Win32_Process -Filter "Name='herdr-notice.exe'" -ErrorAction Stop |
                Where-Object {
                    $_.ExecutablePath -and
                    ($_.ExecutablePath -ieq $installPath) -and
                    ($_.CommandLine -match '(^|\s)run(\s|$)')
                } |
                Select-Object -First 1
            if ($null -ne $process) {
                $processWasRunning = $true
            }
        } catch {
        }
        if ($taskWasRunning -or $processWasRunning) {
            try {
                & $installPath service stop *> $null
            } catch {
            }
            try {
                & schtasks.exe /End /TN 'herdr-notice' *> $null
            } catch {
            }
            try {
                Get-CimInstance Win32_Process -Filter "Name='herdr-notice.exe'" -ErrorAction SilentlyContinue |
                    Where-Object {
                        $_.ExecutablePath -and
                        ($_.ExecutablePath -ieq $installPath) -and
                        ($_.CommandLine -match '(^|\s)run(\s|$)')
                    } |
                    ForEach-Object {
                        Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue
                    }
            } catch {
            }
        }
    }

    New-Item -ItemType Directory -Path $installDir -Force | Out-Null
    $stagedPath = Join-Path $installDir ('.herdr-notice.' + [Guid]::NewGuid().ToString('N') + '.tmp.exe')
    Copy-Item -LiteralPath $binaryPath -Destination $stagedPath -Force
    Move-Item -LiteralPath $stagedPath -Destination $installPath -Force
    $stagedPath = $null

    if ($taskWasRunning) {
        try {
            & $installPath service start
            if ($LASTEXITCODE -ne 0) {
                Write-Warning "installed herdr-notice but failed to restart the service; run '$installPath service start'"
            }
        } catch {
            Write-Warning "installed herdr-notice but failed to restart the service; run '$installPath service start'"
        }
    } elseif ($processWasRunning) {
        Write-Warning "installed the update and stopped the running foreground daemon; restart it with `"$installPath`" run"
    }

    $pathChanged = Update-UserPath -Directory $installDir
    if ($pathChanged) {
        Send-EnvironmentChange
    }
    if ($targetVersion) {
        Write-Host "installed herdr-notice $targetVersion to $installPath"
    } else {
        $installedVersion = Get-InstalledVersion -Path $installPath
        if ($installedVersion) {
            Write-Host "installed herdr-notice $installedVersion to $installPath"
        } else {
            Write-Host "installed herdr-notice to $installPath"
        }
    }
    if ($pathChanged) {
        Write-Host 'added the install directory to the user PATH; open a new terminal to pick it up'
    }

    if ($hadConfig) {
        Write-Host "existing configuration preserved: $configPath"
        return
    }

    if ($skipInit) {
        Write-Host "skipped initialization. Run manually: `"$installPath`" init"
        return
    }

    $canPrompt = [Environment]::UserInteractive
    try {
        if ([Console]::IsInputRedirected -or [Console]::IsOutputRedirected) {
            $canPrompt = $false
        }
    } catch {
    }
    if (-not $canPrompt) {
        Write-Host 'no interactive console available; skipped initialization'
        Write-Host "run manually: `"$installPath`" init"
        return
    }

    & $installPath init
    if ($LASTEXITCODE -ne 0) {
        Fail "init failed with exit code $LASTEXITCODE"
    }
} finally {
    if ($stagedPath -and (Test-Path -LiteralPath $stagedPath)) {
        Remove-Item -LiteralPath $stagedPath -Force -ErrorAction SilentlyContinue
    }
    if (Test-Path -LiteralPath $tempDir) {
        Remove-Item -LiteralPath $tempDir -Recurse -Force -ErrorAction SilentlyContinue
    }
}
