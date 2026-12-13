# Self-signed Authenticode signing for desktop delivery (D-087); see docs/runtime/dev-desktop-release.md.
# Build creates a self-signed certificate if no transferred PFX/P12 exists.
# powershell -NoProfile -ExecutionPolicy Bypass -File scripts/desktop-dev-signing.ps1 Build -Arch x64
# powershell -NoProfile -ExecutionPolicy Bypass -File scripts/desktop-dev-signing.ps1 Build -Arch arm64
# powershell -NoProfile -ExecutionPolicy Bypass -File scripts/desktop-dev-signing.ps1 Build -Arch x64 -CopyToDir D:\OpenGent-x64
# No trust-store installation is performed. SmartScreen warnings remain expected.
[CmdletBinding()]
param(
    [ValidateSet('Init', 'Build')]
    [string]$Action = 'Build',
    [ValidateSet('x64', 'arm64')]
    [string]$Arch = 'x64',
    [switch]$AllowDirty,
    [string]$CopyToDir = ''
)

$ErrorActionPreference = 'Stop'
if ([Environment]::OSVersion.Platform -ne [PlatformID]::Win32NT) {
    throw 'This helper requires Windows; export existing materials with desktop-dev-signing.sh export-windows on macOS/Linux.'
}

$signingDir = $env:OPENGENT_DEV_SIGNING_DIR
if ([string]::IsNullOrWhiteSpace($signingDir)) {
    $signingDir = Join-Path ([Environment]::GetFolderPath('UserProfile')) '.opengent-dev-signing'
}
$signingDir = [IO.Path]::GetFullPath($signingDir)
$pfxPath = Join-Path $signingDir 'signing.pfx'
$p12Path = Join-Path $signingDir 'signing.p12'
$passwordPath = Join-Path $signingDir 'p12-password'
$certificatePath = Join-Path $signingDir 'signing.cer'

function Set-ExclusiveUserDacl {
    param(
        [Parameter(Mandatory = $true)][string]$TargetPath,
        [Parameter(Mandatory = $true)][Security.Principal.SecurityIdentifier]$Identity,
        [switch]$IsDirectory
    )
    # Read and write only AccessControlSections.Access (DACL). Windows PowerShell 5.1's Set-Acl
    # and ObjectSecurity.SetOwner touch Owner/SACL sections and fail with SeSecurityPrivilege
    # in non-elevated OpenSSH password sessions.
    $item = Get-Item -LiteralPath $TargetPath -Force
    $dacl = $item.GetAccessControl('Access')
    $rules = @($dacl.GetAccessRules($true, $true, [Security.Principal.SecurityIdentifier]))
    $alreadyExclusive = $dacl.AreAccessRulesProtected -and $rules.Count -eq 1 -and
        $rules[0].IdentityReference -eq $Identity -and
        $rules[0].AccessControlType -eq [Security.AccessControl.AccessControlType]::Allow -and
        (($rules[0].FileSystemRights -band [Security.AccessControl.FileSystemRights]::FullControl) -eq [Security.AccessControl.FileSystemRights]::FullControl)
    if ($IsDirectory) {
        $expectedInherit = [Security.AccessControl.InheritanceFlags]::ContainerInherit -bor [Security.AccessControl.InheritanceFlags]::ObjectInherit
        $alreadyExclusive = $alreadyExclusive -and (($rules[0].InheritanceFlags -band $expectedInherit) -eq $expectedInherit)
    }
    if ($alreadyExclusive) {
        return
    }

    $dacl.SetAccessRuleProtection($true, $false)
    foreach ($existingRule in @($dacl.GetAccessRules($true, $false, [Security.Principal.SecurityIdentifier]))) {
        $null = $dacl.RemoveAccessRuleSpecific($existingRule)
    }
    if ($IsDirectory) {
        $rule = New-Object Security.AccessControl.FileSystemAccessRule(
            $Identity, 'FullControl', 'ContainerInherit, ObjectInherit', 'None', 'Allow')
    } else {
        $rule = New-Object Security.AccessControl.FileSystemAccessRule(
            $Identity, 'FullControl', 'Allow')
    }
    $dacl.SetAccessRule($rule)
    $item.SetAccessControl($dacl)
}

function Protect-SigningDirectory {
    $null = New-Item -ItemType Directory -Path $signingDir -Force
    $identity = [Security.Principal.WindowsIdentity]::GetCurrent().User
    Set-ExclusiveUserDacl -TargetPath $signingDir -Identity $identity -IsDirectory
    # Transferred files can carry explicit ACL entries that directory inheritance
    # does not remove. Restrict those containers and passwords as well.
    foreach ($fileName in @('signing.pfx', 'signing.p12', 'p12-password', 'key.pem', 'keychain-password')) {
        $filePath = Join-Path $signingDir $fileName
        if (Test-Path -LiteralPath $filePath) {
            Set-ExclusiveUserDacl -TargetPath $filePath -Identity $identity
        }
    }
}

function Initialize-SigningMaterials {
    Protect-SigningDirectory
    # Never rotate an existing identity implicitly, including a partial initialization.
    if ((Test-Path -LiteralPath $pfxPath) -or (Test-Path -LiteralPath $p12Path)) {
        if (-not (Test-Path -LiteralPath $passwordPath)) {
            throw 'Existing signing material has no p12-password; restore the matching password.'
        }
        if (-not (Test-Path -LiteralPath $pfxPath)) {
            Copy-Item -LiteralPath $p12Path -Destination $pfxPath
        }
        return
    }
    if ((Test-Path -LiteralPath $passwordPath) -or (Test-Path -LiteralPath $certificatePath) -or
        (Test-Path -LiteralPath (Join-Path $signingDir 'cert.pem'))) {
        throw 'Partial signing material exists; restore it before initializing a new identity.'
    }
    $bytes = New-Object byte[] 32
    $random = [Security.Cryptography.RandomNumberGenerator]::Create()
    try { $random.GetBytes($bytes) } finally { $random.Dispose() }
    $password = [Convert]::ToBase64String($bytes)
    $securePassword = ConvertTo-SecureString -String $password -AsPlainText -Force
    $name = $env:OPENGENT_DEV_SIGNING_NAME
    if ([string]::IsNullOrWhiteSpace($name)) { $name = 'OpenGent Dev Signing' }
    $certificate = $null
    try {
        $certificate = New-SelfSignedCertificate -Type CodeSigningCert -Subject "CN=$name, O=OpenGent Development" `
            -CertStoreLocation 'Cert:\CurrentUser\My' -KeyAlgorithm RSA -KeyLength 3072 -HashAlgorithm SHA256 `
            -KeyExportPolicy Exportable -NotAfter (Get-Date).AddDays(825)
        # Persist the matching password before exporting: a later export failure
        # must not leave an existing PFX whose password cannot be recovered.
        [IO.File]::WriteAllText($passwordPath, $password, [Text.Encoding]::ASCII)
        $null = Export-PfxCertificate -Cert $certificate -FilePath $pfxPath -Password $securePassword
        $null = Export-Certificate -Cert $certificate -FilePath $certificatePath
        Write-Host "Initialized development signing material in $signingDir"
    } finally {
        # The PFX is the only persistent private-key container; do not keep a store copy.
        if ($null -ne $certificate) {
            Remove-Item -LiteralPath "Cert:\CurrentUser\My\$($certificate.Thumbprint)" -DeleteKey
        }
        $password = $null
        $securePassword = $null
    }
}

if ($Action -eq 'Init') {
    Initialize-SigningMaterials
    exit 0
}

$null = Get-Command node -ErrorAction Stop
$null = Get-Command pnpm -ErrorAction Stop
$null = Get-Command git -ErrorAction Stop
# Parse `node -v` instead of `node -p`: Windows PowerShell 5.1 strips inner double quotes from native arguments.
$nodeVersion = & node -v
if ($LASTEXITCODE -ne 0 -or ($nodeVersion.TrimStart('v') -split '\.')[0] -ne '26') { throw 'Use Node.js 26 before building.' }

function Test-ValidPython3 {
    param([string]$Candidate)
    if ([string]::IsNullOrWhiteSpace($Candidate)) { return $false }
    if ($Candidate -match '[\\/]Microsoft[\\/]WindowsApps[\\/]') { return $false }
    if (-not (Test-Path -LiteralPath $Candidate -PathType Leaf)) { return $false }
    $prevPref = $ErrorActionPreference
    try {
        $ErrorActionPreference = 'Continue'
        $null = & $Candidate -c 'import sys; raise SystemExit(0 if sys.version_info[0] >= 3 else 1)' 2>&1
        return ($LASTEXITCODE -eq 0)
    } catch {
        return $false
    } finally {
        $ErrorActionPreference = $prevPref
    }
}

function Resolve-BuildPython {
    # Non-interactive SSH sessions often omit NuGet or per-user Python installs from PATH,
    # or resolve to the Microsoft Store WindowsApps alias stub, causing node-gyp to fail mid-build.
    $candidates = New-Object System.Collections.Generic.List[string]
    if (-not [string]::IsNullOrWhiteSpace($env:PYTHON)) {
        $candidates.Add($env:PYTHON)
    }
    foreach ($cmdName in @('python', 'python3')) {
        $cmd = Get-Command $cmdName -ErrorAction SilentlyContinue
        if ($null -ne $cmd -and -not [string]::IsNullOrWhiteSpace($cmd.Source)) {
            $candidates.Add($cmd.Source)
        }
    }
    $userHome = [Environment]::GetFolderPath('UserProfile')
    $probePatterns = @(
        (Join-Path $userHome 'tools\Python*\tools\python.exe'),
        'C:\tools\Python*\tools\python.exe',
        'C:\Python3*\python.exe'
    )
    if (-not [string]::IsNullOrWhiteSpace($env:LOCALAPPDATA)) {
        $probePatterns += (Join-Path $env:LOCALAPPDATA 'Programs\Python\Python3*\python.exe')
    }
    if (-not [string]::IsNullOrWhiteSpace($env:ProgramFiles)) {
        $probePatterns += (Join-Path $env:ProgramFiles 'Python3*\python.exe')
    }
    foreach ($pattern in $probePatterns) {
        $matched = @(Get-ChildItem -Path $pattern -File -ErrorAction SilentlyContinue |
            Sort-Object -Property FullName -Descending)
        foreach ($m in $matched) {
            $candidates.Add($m.FullName)
        }
    }
    foreach ($candidate in $candidates) {
        if (Test-ValidPython3 -Candidate $candidate) {
            return [IO.Path]::GetFullPath($candidate)
        }
    }
    throw 'Python 3 executable not found (checked PYTHON, PATH, tools\Python*\tools\python.exe, and standard installs). Install Python 3 or set PYTHON before building.'
}

$resolvedPython = Resolve-BuildPython
$resolvedPythonDir = Split-Path -Parent $resolvedPython

function Invoke-GitCapture {
    param([Parameter(Mandatory = $true)][string[]]$GitArgs)
    $prevPref = $ErrorActionPreference
    try {
        # Windows PowerShell 5.1 turns native stderr output into a terminating NativeCommandError when
        # $ErrorActionPreference is 'Stop' and 2> is redirected; temporarily use 'Continue' and check $LASTEXITCODE.
        $ErrorActionPreference = 'Continue'
        $out = & git @GitArgs 2>&1
        $code = $LASTEXITCODE
        $stdoutLines = @()
        $stderrLines = @()
        if ($null -ne $out) {
            foreach ($item in @($out)) {
                if ($item -is [System.Management.Automation.ErrorRecord]) {
                    $stderrLines += $item.ToString()
                } else {
                    $stdoutLines += $item.ToString()
                }
            }
        }
        return [pscustomobject]@{
            ExitCode  = $code
            Text      = ($stdoutLines -join "`n").Trim()
            ErrorText = ($stderrLines -join "`n").Trim()
            Lines     = $stdoutLines
        }
    } finally {
        $ErrorActionPreference = $prevPref
    }
}

$repoRoot = [IO.Path]::GetFullPath((Join-Path $PSScriptRoot '..'))
$t3Dir = [IO.Path]::GetFullPath((Join-Path $repoRoot 't3code'))
if (-not (Test-Path -LiteralPath $t3Dir)) {
    throw "t3code directory at $t3Dir does not exist."
}
$topRes = Invoke-GitCapture -GitArgs @('-C', $t3Dir, 'rev-parse', '--show-toplevel')
if ($topRes.ExitCode -ne 0 -or [string]::IsNullOrWhiteSpace($topRes.Text)) {
    throw "t3code directory at $t3Dir is not a valid git checkout: $($topRes.Text)"
}
$normalizedTop = [IO.Path]::GetFullPath($topRes.Text).TrimEnd('\', '/')
$normalizedT3Dir = $t3Dir.TrimEnd('\', '/')
if (-not [string]::Equals($normalizedTop, $normalizedT3Dir, [StringComparison]::OrdinalIgnoreCase)) {
    throw "t3code submodule is not initialized (expected worktree at $normalizedT3Dir, got $normalizedTop)."
}
$shaRes = Invoke-GitCapture -GitArgs @('-C', $t3Dir, 'rev-parse', 'HEAD^{commit}')
if ($shaRes.ExitCode -ne 0 -or [string]::IsNullOrWhiteSpace($shaRes.Text)) {
    throw "Cannot resolve t3code HEAD commit: $($shaRes.Text)"
}
$t3Sha = $shaRes.Text
$mainRes = Invoke-GitCapture -GitArgs @('-C', $repoRoot, 'rev-parse', 'HEAD^{commit}')
$mainSha = if ($mainRes.ExitCode -eq 0 -and -not [string]::IsNullOrWhiteSpace($mainRes.Text)) { $mainRes.Text } else { 'standalone-t3code' }
$statusRes = Invoke-GitCapture -GitArgs @('-C', $t3Dir, 'status', '--porcelain')
if ($statusRes.ExitCode -ne 0) {
    throw "Failed to inspect t3code git status: $($statusRes.Text)"
}
$isDirty = -not [string]::IsNullOrWhiteSpace($statusRes.Text)

if (-not $AllowDirty) {
    if ($isDirty) {
        throw "t3code working tree has uncommitted changes:`n$($statusRes.Text)`nCommit and push to opengent7/t3code main first, or pass -AllowDirty for local debugging only."
    }
    $fetchRes = Invoke-GitCapture -GitArgs @('-C', $t3Dir, 'fetch', '-q', 'origin', 'main')
    if ($fetchRes.ExitCode -ne 0) {
        throw "Failed to fetch origin/main in t3code ($($fetchRes.ErrorText)). Verify network/remote access, or pass -AllowDirty for local debugging only."
    }
    $ancRes = Invoke-GitCapture -GitArgs @('-C', $t3Dir, 'merge-base', '--is-ancestor', $t3Sha, 'FETCH_HEAD')
    if ($ancRes.ExitCode -ne 0) {
        throw "t3code HEAD ($t3Sha) is not pushed to origin/main. Push first, or pass -AllowDirty for local debugging only."
    }
} else {
    Write-Warning "Building with -AllowDirty: package must NOT be distributed as an official release (t3code=$t3Sha, dirty=$isDirty)."
}
Write-Host "==> Packaging OpenGent Windows ($Arch): t3code=$t3Sha dirty=$isDirty opengent=$mainSha python=$resolvedPython"

Initialize-SigningMaterials
$password = [IO.File]::ReadAllText($passwordPath).Trim()
if ([string]::IsNullOrEmpty($password)) { throw 'The signing password is empty.' }

$currentPath = [Environment]::GetEnvironmentVariable('PATH', 'Process')
$augmentedPath = if ([string]::IsNullOrWhiteSpace($currentPath)) {
    $resolvedPythonDir
} else {
    "$resolvedPythonDir;$currentPath"
}

# Always build into a brand-new empty temporary output directory so stale installers
# from prior runs or other architectures in a caller-supplied T3CODE_DESKTOP_OUTPUT_DIR can never leak in.
$callerOutputDir = [Environment]::GetEnvironmentVariable('T3CODE_DESKTOP_OUTPUT_DIR', 'Process')
$runOutputDir = Join-Path ([IO.Path]::GetTempPath()) ("opengent-desktop-win-$Arch-" + [Guid]::NewGuid().ToString('N'))
$null = New-Item -ItemType Directory -Path $runOutputDir -Force

# Pass credentials and resolved toolchain paths to electron-builder through process environment.
$values = @{
    CSC_LINK = $pfxPath
    CSC_KEY_PASSWORD = $password
    OPENGENT_REMOTE = '1'
    OPENGENT_WINDOWS_DEV_SIGNING = '1'
    T3CODE_DESKTOP_OUTPUT_DIR = $runOutputDir
    PYTHON = $resolvedPython
    PATH = $augmentedPath
    # electron-builder gives these Windows-specific overrides precedence over CSC_*.
    WIN_CSC_LINK = $null
    WIN_CSC_KEY_PASSWORD = $null
}
$previous = @{}
foreach ($key in $values.Keys) {
    $previous[$key] = [Environment]::GetEnvironmentVariable($key, 'Process')
}
Push-Location (Join-Path $PSScriptRoot '../t3code')
try {
    foreach ($key in $values.Keys) {
        [Environment]::SetEnvironmentVariable($key, $values[$key], 'Process')
    }
    & pnpm "dist:desktop:win:$Arch" --signed
    if ($LASTEXITCODE -ne 0) { throw "Windows $Arch packaging failed (exit $LASTEXITCODE)." }
    if (-not (Test-Path -LiteralPath $runOutputDir)) {
        throw "Expected isolated build output directory $runOutputDir does not exist."
    }

    $installers = @(
        Get-ChildItem -Path $runOutputDir -File -ErrorAction SilentlyContinue |
            Where-Object { $_.Extension -in @('.exe', '.msi') }
    )
    if ($installers.Count -eq 0) {
        throw "No Windows $Arch installer (.exe/.msi) was produced in $runOutputDir."
    }
    $archPattern = "(?i)(^|[^a-z0-9])$([Regex]::Escape($Arch))([^a-z0-9]|$)"
    $nonMatchingInstallers = @($installers | Where-Object { $_.Name -notmatch $archPattern })
    if ($nonMatchingInstallers.Count -gt 0) {
        throw "Produced installers in $runOutputDir do not match target architecture ${Arch}: $($nonMatchingInstallers.Name -join ', ')"
    }

    $sourceStamp = @(
        "t3code_commit=$t3Sha$(if ($isDirty) { '-dirty' } else { '' })"
        "opengent_commit=$mainSha"
        "arch=$Arch"
        "allow_dirty=$($AllowDirty.IsPresent)"
        "built_at=$([DateTime]::UtcNow.ToString('o'))"
    ) -join "`n"
    [IO.File]::WriteAllText((Join-Path $runOutputDir "SOURCE-$Arch.txt"), "$sourceStamp`n", [Text.Encoding]::ASCII)
    [IO.File]::WriteAllText((Join-Path $runOutputDir 'SOURCE.txt'), "$sourceStamp`n", [Text.Encoding]::ASCII)

    $artifactPatterns = @('*.exe', '*.msi', '*.blockmap', 'latest*.yml', 'beta*.yml', 'builder-debug.yml', 'SOURCE*.txt')
    $destDirs = @()
    if (-not [string]::IsNullOrWhiteSpace($callerOutputDir)) {
        $destDirs += [IO.Path]::GetFullPath($callerOutputDir)
    }
    if (-not [string]::IsNullOrWhiteSpace($CopyToDir)) {
        $resolvedCopy = [IO.Path]::GetFullPath($CopyToDir)
        if ($destDirs -notcontains $resolvedCopy) {
            $destDirs += $resolvedCopy
        }
    }
    if ($destDirs.Count -eq 0) {
        $destDirs += (Join-Path $t3Dir 'release')
    }
    foreach ($destDir in $destDirs) {
        $null = New-Item -ItemType Directory -Path $destDir -Force
        $copiedInstallers = 0
        $copiedTotal = 0
        foreach ($pattern in $artifactPatterns) {
            foreach ($srcFile in @(Get-ChildItem -Path (Join-Path $runOutputDir $pattern) -File -ErrorAction SilentlyContinue)) {
                $dstPath = Join-Path $destDir $srcFile.Name
                Copy-Item -LiteralPath $srcFile.FullName -Destination $dstPath -Force
                $dstItem = Get-Item -LiteralPath $dstPath -ErrorAction Stop
                if ($dstItem.Length -ne $srcFile.Length) {
                    throw "Artifact size mismatch after copying $($srcFile.Name) to $destDir (expected $($srcFile.Length), got $($dstItem.Length))."
                }
                if ($srcFile.Extension -in @('.exe', '.msi')) {
                    $copiedInstallers++
                }
                $copiedTotal++
            }
        }
        if ($copiedInstallers -eq 0) {
            throw "No Windows $Arch installer (.exe/.msi) was copied from $runOutputDir to $destDir."
        }
        Write-Host "==> Copied $copiedTotal fresh release artifacts ($copiedInstallers installer(s)) to $destDir"
    }
    Write-Host "==> Finished OpenGent Windows ($Arch): t3code=$t3Sha$(if ($isDirty) { '-dirty' } else { '' }) opengent=$mainSha"
} finally {
    foreach ($key in $previous.Keys) {
        [Environment]::SetEnvironmentVariable($key, $previous[$key], 'Process')
    }
    $values.Clear()
    $password = $null
    Pop-Location
    if (Test-Path -LiteralPath $runOutputDir) {
        Remove-Item -LiteralPath $runOutputDir -Recurse -Force -ErrorAction SilentlyContinue
    }
}
