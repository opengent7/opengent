# Self-signed Authenticode signing for desktop delivery (D-087); see docs/runtime/ops-desktop-release.md.
# Build creates a self-signed certificate if no transferred PFX/P12 exists.
# powershell -NoProfile -ExecutionPolicy Bypass -File scripts/desktop-dev-signing.ps1 Build -Arch x64
# powershell -NoProfile -ExecutionPolicy Bypass -File scripts/desktop-dev-signing.ps1 Build -Arch arm64
# No trust-store installation is performed. SmartScreen warnings remain expected.
[CmdletBinding()]
param(
    [ValidateSet('Init', 'Build')]
    [string]$Action = 'Build',
    [ValidateSet('x64', 'arm64')]
    [string]$Arch = 'x64'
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

function Protect-SigningDirectory {
    $null = New-Item -ItemType Directory -Path $signingDir -Force
    $identity = [Security.Principal.WindowsIdentity]::GetCurrent().User
    $acl = New-Object Security.AccessControl.DirectorySecurity
    $acl.SetOwner($identity)
    $acl.SetAccessRuleProtection($true, $false)
    $rule = New-Object Security.AccessControl.FileSystemAccessRule(
        $identity, 'FullControl', 'ContainerInherit, ObjectInherit', 'None', 'Allow')
    $acl.AddAccessRule($rule)
    Set-Acl -LiteralPath $signingDir -AclObject $acl
    # Transferred files can carry explicit ACL entries that directory inheritance
    # does not remove. Restrict those containers and passwords as well.
    foreach ($fileName in @('signing.pfx', 'signing.p12', 'p12-password', 'key.pem', 'keychain-password')) {
        $filePath = Join-Path $signingDir $fileName
        if (Test-Path -LiteralPath $filePath) {
            $fileAcl = New-Object Security.AccessControl.FileSecurity
            $fileAcl.SetOwner($identity)
            $fileAcl.SetAccessRuleProtection($true, $false)
            $fileAcl.AddAccessRule((New-Object Security.AccessControl.FileSystemAccessRule(
                $identity, 'FullControl', 'Allow')))
            Set-Acl -LiteralPath $filePath -AclObject $fileAcl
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
# Parse `node -v` instead of `node -p`: Windows PowerShell 5.1 strips inner double quotes from native arguments.
$nodeVersion = & node -v
if ($LASTEXITCODE -ne 0 -or ($nodeVersion.TrimStart('v') -split '\.')[0] -ne '24') { throw 'Use Node.js 24 before building.' }
Initialize-SigningMaterials
$password = [IO.File]::ReadAllText($passwordPath).Trim()
if ([string]::IsNullOrEmpty($password)) { throw 'The signing password is empty.' }

# Pass credentials to electron-builder through its environment, not pnpm arguments or stage files.
$values = @{
    CSC_LINK = $pfxPath
    CSC_KEY_PASSWORD = $password
    OPENGENT_REMOTE = '1'
    OPENGENT_WINDOWS_DEV_SIGNING = '1'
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
} finally {
    foreach ($key in $previous.Keys) {
        [Environment]::SetEnvironmentVariable($key, $previous[$key], 'Process')
    }
    $values.Clear()
    $password = $null
    Pop-Location
}
