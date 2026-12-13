#Requires -Version 7.2
<#
.SYNOPSIS
Builds openvmm.exe for the openvmm backend of Sandpit on Windows.

.DESCRIPTION
The script builds openvmm.exe from the OpenVMM source that
packaging/guest/VERSIONS pins. It does these steps:

  1. It reads OPENVMM_*, PROTOC_* and RUST_VERSION from VERSIONS.
  2. It downloads the OpenVMM tag archive and protoc, or uses the files
     that you give. It stops when a SHA-256 does not agree with VERSIONS.
  3. It extracts the source. It skips build_support\windows_cross, which
     holds symbolic links for a cross build on Linux.
  4. It installs the Rust toolchain RUST_VERSION and the target with rustup.
  5. It downloads the crates of Cargo.lock (cargo fetch --locked). Cargo
     checks each crate against its SHA-256 in Cargo.lock.
  6. It builds the openvmm package with --locked and --offline, with no
     default features and only the features of OPENVMM_FEATURES.
  7. It writes these files to OutDir:

       openvmm.exe                 The program.
       openvmm-LICENSE.txt         The MIT licence of OpenVMM.
       openvmm-third-party.txt     The licence files of the crates in
                                   openvmm.exe.
       openvmm-version.txt         The version, the commit and the features.
       SHA256SUMS                  The SHA-256 of each file in OutDir.

The script does not sign openvmm.exe. The release workflow signs it with
the other programs.

The script needs Windows 10 or 11, PowerShell 7.2 or later, rustup, and
the Visual Studio C++ build tools with the Windows SDK. For Arm64, it also
needs the MSVC Arm64 build tools. tar.exe of Windows extracts the archive.

.PARAMETER Arch
The Go name of the target architecture: amd64 (x86_64-pc-windows-msvc) or
arm64 (aarch64-pc-windows-msvc). An x64 host can build both.

.PARAMETER OutDir
The folder for the result. The script makes it when it does not exist.

.PARAMETER WorkDir
The build folder. Keep the path short, because the build makes deep
folders. The default is sandpit-openvmm in the temporary folder.

.PARAMETER DownloadDir
The folder for the downloads. A file in it with the pinned SHA-256 is used
again. The default is the downloads folder in WorkDir.

.PARAMETER Archive
An OpenVMM tag archive that you downloaded. Use it when the host cannot
download from github.com. It must have the SHA-256 of OPENVMM_SHA256.

.PARAMETER ProtocArchive
A protoc-<version>-win64.zip that you downloaded. It must have the
SHA-256 of PROTOC_WIN64_SHA256.

.PARAMETER Jobs
The number of parallel build jobs. 0 uses the default of cargo.

.EXAMPLE
pwsh -File packaging\windows\build-openvmm.ps1 -Arch amd64 -OutDir C:\out\openvmm-amd64

.EXAMPLE
pwsh -File packaging\windows\build-openvmm.ps1 -Arch arm64 -OutDir C:\out\openvmm-arm64 -WorkDir C:\b
#>
[CmdletBinding()]
param(
    [Parameter(Mandatory)]
    [ValidateSet('amd64', 'arm64')]
    [string] $Arch,

    [Parameter(Mandatory)]
    [string] $OutDir,

    [string] $WorkDir = (Join-Path ([System.IO.Path]::GetTempPath()) 'sandpit-openvmm'),

    [string] $DownloadDir = '',

    [string] $Archive = '',

    [string] $ProtocArchive = '',

    [ValidateRange(0, 256)]
    [int] $Jobs = 0
)

Set-StrictMode -Version 3.0
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

$Prog = 'build-openvmm.ps1'

function Write-Step([string] $Message) {
    Write-Host "${Prog}: $Message"
}

# Invoke-Native runs a program and stops the script when the exit code is
# not 0.
function Invoke-Native {
    param(
        [Parameter(Mandatory)] [string] $FilePath,
        [string[]] $ArgumentList = @()
    )
    & $FilePath @ArgumentList
    if ($LASTEXITCODE -ne 0) {
        throw "$FilePath $($ArgumentList -join ' ') failed with exit code $LASTEXITCODE"
    }
}

# Read-VersionFile reads VERSIONS. It accepts the same lines as load_versions
# in packaging/guest/common.sh: comments, empty lines, and KEY=VALUE with a
# safe key and value.
function Read-VersionFile([string] $Path) {
    if (-not (Test-Path -LiteralPath $Path -PathType Leaf)) {
        throw "$Path does not exist"
    }
    $values = @{}
    $n = 0
    foreach ($line in [System.IO.File]::ReadAllLines($Path)) {
        $n++
        if ($line -eq '' -or $line.StartsWith('#')) {
            continue
        }
        if ($line -cnotmatch '^([A-Z][A-Z0-9_]*)=([A-Za-z0-9._:/@+-]*)$') {
            throw "VERSIONS line $n is not a safe KEY=VALUE line"
        }
        $values[$Matches[1]] = $Matches[2]
    }
    return $values
}

function Get-Pinned([hashtable] $Versions, [string] $Key) {
    $v = $Versions[$Key]
    if ([string]::IsNullOrEmpty($v)) {
        throw "VERSIONS has no value for $Key"
    }
    return $v
}

function Get-Sha256([string] $Path) {
    return (Get-FileHash -LiteralPath $Path -Algorithm SHA256).Hash.ToLowerInvariant()
}

# Get-PinnedFile returns the path of a file with the SHA-256 Want in
# DownloadDir. It uses the file Given when it is not empty, else a file
# from an earlier run, else it downloads Url.
function Get-PinnedFile {
    param(
        [Parameter(Mandatory)] [string] $Url,
        [Parameter(Mandatory)] [string] $Want,
        [Parameter(Mandatory)] [string] $Name,
        [string] $Given = ''
    )
    if ($Want -cnotmatch '^[0-9a-f]{64}$') {
        throw "the pinned SHA-256 of $Name is not 64 lower-case hexadecimal digits"
    }
    if ($Given -ne '') {
        if (-not (Test-Path -LiteralPath $Given -PathType Leaf)) {
            throw "$Given does not exist"
        }
        if ((Get-Sha256 $Given) -ne $Want) {
            throw "${Given}: the SHA-256 does not agree with the pinned value"
        }
        Write-Step "use $Given"
        return (Resolve-Path -LiteralPath $Given).ProviderPath
    }
    $dest = Join-Path $DownloadDir $Name
    if ((Test-Path -LiteralPath $dest -PathType Leaf) -and (Get-Sha256 $dest) -eq $Want) {
        Write-Step "use $dest"
        return $dest
    }
    if (-not $Url.StartsWith('https://')) {
        throw "$Url is not an https URL"
    }
    $part = "$dest.part"
    Remove-Item -LiteralPath $part -Force -ErrorAction SilentlyContinue
    Write-Step "download $Url"
    try {
        Invoke-WebRequest -Uri $Url -OutFile $part -MaximumRetryCount 3 -RetryIntervalSec 5
    } catch {
        Remove-Item -LiteralPath $part -Force -ErrorAction SilentlyContinue
        throw "cannot download ${Url}: $($_.Exception.Message)"
    }
    if ((Get-Sha256 $part) -ne $Want) {
        Remove-Item -LiteralPath $part -Force
        throw "${Url}: the SHA-256 does not agree with the pinned value"
    }
    Move-Item -LiteralPath $part -Destination $dest -Force
    return $dest
}

# Write-ThirdPartyLicence writes the licence files of the crates that
# openvmm.exe contains. cargo tree gives the crates of the build, and cargo
# metadata gives the folder of each crate. The crates of the OpenVMM
# workspace have no source; the OpenVMM licence covers them.
function Write-ThirdPartyLicence {
    param(
        [Parameter(Mandatory)] [string] $Cargo,
        [Parameter(Mandatory)] [string[]] $TreeArgs,
        [Parameter(Mandatory)] [string[]] $MetadataArgs,
        [Parameter(Mandatory)] [string] $Path
    )
    $lines = & $Cargo @TreeArgs
    if ($LASTEXITCODE -ne 0) {
        throw "cargo tree failed with exit code $LASTEXITCODE"
    }
    $want = [System.Collections.Generic.HashSet[string]]::new()
    foreach ($line in $lines) {
        if ($line -match '^(\S+) v(\S+)') {
            [void] $want.Add("$($Matches[1]) $($Matches[2])")
        }
    }
    if ($want.Count -eq 0) {
        throw 'cargo tree listed no crates'
    }
    $json = (& $Cargo @MetadataArgs) -join "`n"
    if ($LASTEXITCODE -ne 0) {
        throw "cargo metadata failed with exit code $LASTEXITCODE"
    }
    $meta = $json | ConvertFrom-Json
    $packages = @($meta.packages |
            Where-Object { $null -ne $_.source -and $want.Contains("$($_.name) $($_.version)") } |
            Sort-Object -Property name, version -Unique)

    $sb = [System.Text.StringBuilder]::new()
    [void] $sb.AppendLine('The licences of the Rust crates in openvmm.exe')
    [void] $sb.AppendLine('')
    [void] $sb.AppendLine('openvmm.exe of Sandpit contains these crates. The licence of OpenVMM itself')
    [void] $sb.AppendLine('is in openvmm-LICENSE.txt.')
    foreach ($p in $packages) {
        $dir = Split-Path -Parent $p.manifest_path
        $files = @(Get-ChildItem -LiteralPath $dir -File |
                Where-Object { $_.Name -match '^(LICEN[CS]E|COPYING|COPYRIGHT|NOTICE)' } |
                Sort-Object -Property Name)
        $licence = if ($p.license) { $p.license } else { 'not given' }
        [void] $sb.AppendLine('')
        [void] $sb.AppendLine(('=' * 78))
        [void] $sb.AppendLine("$($p.name) $($p.version)")
        [void] $sb.AppendLine("Licence: $licence")
        [void] $sb.AppendLine("Source: $($p.source)")
        [void] $sb.AppendLine(('=' * 78))
        if ($files.Count -eq 0 -and $p.license_file) {
            $extra = Join-Path $dir $p.license_file
            if (Test-Path -LiteralPath $extra -PathType Leaf) {
                $files = @(Get-Item -LiteralPath $extra)
            }
        }
        if ($files.Count -eq 0) {
            [void] $sb.AppendLine('The crate source has no licence file. The licence above applies.')
            continue
        }
        foreach ($f in $files) {
            [void] $sb.AppendLine('')
            [void] $sb.AppendLine("--- $($f.Name)")
            [void] $sb.AppendLine(([System.IO.File]::ReadAllText($f.FullName)).TrimEnd())
        }
    }
    [System.IO.File]::WriteAllText($Path, $sb.ToString(), [System.Text.UTF8Encoding]::new($false))
    Write-Step "wrote the licences of $($packages.Count) crates to $Path"
}

if (-not $IsWindows) {
    throw 'build-openvmm.ps1 builds openvmm.exe on Windows only'
}

$versionsFile = Join-Path $PSScriptRoot '..\guest\VERSIONS'
$v = Read-VersionFile $versionsFile
$ovmmVersion = Get-Pinned $v 'OPENVMM_VERSION'
$ovmmRepo = Get-Pinned $v 'OPENVMM_REPO'
$ovmmTag = Get-Pinned $v 'OPENVMM_TAG'
$ovmmCommit = Get-Pinned $v 'OPENVMM_COMMIT'
$ovmmSha = Get-Pinned $v 'OPENVMM_SHA256'
$ovmmFeatures = (Get-Pinned $v 'OPENVMM_FEATURES') -split '\+'
$protocVersion = Get-Pinned $v 'PROTOC_VERSION'
$protocSha = Get-Pinned $v 'PROTOC_WIN64_SHA256'
$rustVersion = Get-Pinned $v 'RUST_VERSION'

foreach ($f in $ovmmFeatures) {
    if ($f -cnotmatch '^[a-z0-9_]+$') {
        throw "OPENVMM_FEATURES has the bad feature name '$f'"
    }
}
if ($ovmmRepo -cnotmatch '^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$') {
    throw 'OPENVMM_REPO is not OWNER/NAME'
}

$triple = @{ amd64 = 'x86_64-pc-windows-msvc'; arm64 = 'aarch64-pc-windows-msvc' }[$Arch]

$WorkDir = [System.IO.Path]::GetFullPath($WorkDir)
$OutDir = [System.IO.Path]::GetFullPath($OutDir)
if ($DownloadDir -eq '') {
    $DownloadDir = Join-Path $WorkDir 'downloads'
}
$DownloadDir = [System.IO.Path]::GetFullPath($DownloadDir)
foreach ($d in @($WorkDir, $DownloadDir, $OutDir)) {
    [void] (New-Item -ItemType Directory -Force -Path $d)
}

# The sources.
$archivePath = Get-PinnedFile -Name "openvmm-$ovmmTag.tar.gz" -Want $ovmmSha -Given $Archive `
    -Url "https://github.com/$ovmmRepo/archive/refs/tags/$ovmmTag.tar.gz"
$protocZip = Get-PinnedFile -Name "protoc-$protocVersion-win64.zip" -Want $protocSha -Given $ProtocArchive `
    -Url "https://github.com/protocolbuffers/protobuf/releases/download/v$protocVersion/protoc-$protocVersion-win64.zip"

# Extract the OpenVMM source. tar.exe of Windows (bsdtar) reads .tar.gz. A
# tar.exe of Git for Windows in PATH reads "C:" as a remote host, so the
# script names the program of Windows.
$srcRoot = Join-Path $WorkDir 'src'
if (Test-Path -LiteralPath $srcRoot) {
    Remove-Item -LiteralPath $srcRoot -Recurse -Force
}
[void] (New-Item -ItemType Directory -Path $srcRoot)
$tar = Join-Path $env:SystemRoot 'System32\tar.exe'
Write-Step "extract $archivePath"
Invoke-Native $tar @('-xzf', $archivePath, '-C', $srcRoot, '--exclude', '*/build_support/windows_cross/*')
$top = @(Get-ChildItem -LiteralPath $srcRoot -Directory)
if ($top.Count -ne 1) {
    throw "the OpenVMM archive must have one top folder; it has $($top.Count)"
}
$src = $top[0].FullName
if (-not (Test-Path -LiteralPath (Join-Path $src 'Cargo.lock') -PathType Leaf)) {
    throw 'the OpenVMM archive has no Cargo.lock'
}

# protoc. prost-build reads PROTOC and PROTOC_INCLUDE. A value in the
# environment has priority over the [env] table of .cargo\config.toml in
# the OpenVMM source, which names a protoc of "cargo xflowey
# restore-packages".
$protocDir = Join-Path $WorkDir 'protoc'
if (Test-Path -LiteralPath $protocDir) {
    Remove-Item -LiteralPath $protocDir -Recurse -Force
}
Expand-Archive -LiteralPath $protocZip -DestinationPath $protocDir
$protoc = Join-Path $protocDir 'bin\protoc.exe'
if (-not (Test-Path -LiteralPath $protoc -PathType Leaf)) {
    throw "$protocZip has no bin\protoc.exe"
}
$env:PROTOC = $protoc
$env:PROTOC_INCLUDE = Join-Path $protocDir 'include'

# The Rust toolchain.
$rustup = (Get-Command rustup -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1)
if ($null -eq $rustup) {
    throw 'rustup is not installed; install Rust from https://rustup.rs'
}
Write-Step "install Rust $rustVersion for $triple"
Invoke-Native $rustup.Source @('toolchain', 'install', $rustVersion, '--profile', 'minimal', '--target', $triple)
$cargo = (Get-Command cargo -CommandType Application | Select-Object -First 1).Source
$toolchain = "+$rustVersion"

# Build outside the source folder. Cargo puts the downloads in CARGO_HOME,
# as usual.
$env:CARGO_TARGET_DIR = Join-Path $WorkDir 'target'
$featureList = $ovmmFeatures -join ','
$features = @('--no-default-features', '--features', $featureList)

Push-Location -LiteralPath $src
try {
    # Fetch for all platforms: the build scripts and procedural macros run
    # on the host, which can be another platform than the target.
    Write-Step 'download the crates of Cargo.lock'
    Invoke-Native $cargo @($toolchain, 'fetch', '--locked')

    $buildArgs = @($toolchain, 'build', '--release', '--locked', '--offline', '-p', 'openvmm', '--target', $triple) + $features
    if ($Jobs -gt 0) {
        $buildArgs += @('-j', "$Jobs")
    }
    Write-Step "build openvmm $ovmmVersion ($ovmmCommit) for $triple with the features $featureList"
    Invoke-Native $cargo $buildArgs

    $exe = Join-Path $env:CARGO_TARGET_DIR "$triple\release\openvmm.exe"
    if (-not (Test-Path -LiteralPath $exe -PathType Leaf)) {
        throw "the build made no $exe"
    }
    Copy-Item -LiteralPath $exe -Destination (Join-Path $OutDir 'openvmm.exe') -Force
    Copy-Item -LiteralPath (Join-Path $src 'LICENSE') -Destination (Join-Path $OutDir 'openvmm-LICENSE.txt') -Force

    $treeArgs = @($toolchain, 'tree', '--locked', '--offline', '-p', 'openvmm', '--target', $triple,
        '-e', 'normal', '--prefix', 'none', '--format', '{p}') + $features
    $metadataArgs = @($toolchain, 'metadata', '--locked', '--offline', '--format-version', '1',
        '--filter-platform', $triple)
    Write-ThirdPartyLicence -Cargo $cargo -TreeArgs $treeArgs -MetadataArgs $metadataArgs `
        -Path (Join-Path $OutDir 'openvmm-third-party.txt')
} finally {
    Pop-Location
}

$info = @(
    "OpenVMM $ovmmVersion"
    "Repository: https://github.com/$ovmmRepo"
    "Tag: $ovmmTag"
    "Commit: $ovmmCommit"
    "Target: $triple"
    "Features: $featureList (no default features)"
    "Rust: $rustVersion"
    "protoc: $protocVersion"
)
[System.IO.File]::WriteAllLines((Join-Path $OutDir 'openvmm-version.txt'), [string[]] $info)

# SHA256SUMS in the format of sha256sum: the hash, two spaces, the name.
$sums = Get-ChildItem -LiteralPath $OutDir -File |
    Where-Object { $_.Name -ne 'SHA256SUMS' } |
    Sort-Object -Property Name |
    ForEach-Object { "$(Get-Sha256 $_.FullName)  $($_.Name)" }
[System.IO.File]::WriteAllLines((Join-Path $OutDir 'SHA256SUMS'), [string[]] $sums)

Write-Step "openvmm.exe for $Arch is in $OutDir"
