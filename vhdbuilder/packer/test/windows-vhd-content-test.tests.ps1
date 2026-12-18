BeforeAll {
    # windows-vhd-content-test.ps1 is a real test-runner script (dot-sources
    # windows-vhd-configuration.ps1, then unconditionally runs every Test-* function starting at
    # its "Starting Tests" marker), not a pure function library, so we strip both the dot-source
    # and that entire trailing invocation block before loading it - every function we need,
    # including Test-PrivatePackageSignature, is defined above that marker. We can't just wrap
    # Invoke-Expression in try/catch and let the invocation block run: several of those Test-*
    # functions call `exit` directly on a real failure (e.g. Test-PatchInstalled on a plain CI
    # runner that isn't an actual built VHD), and `exit` isn't a catchable exception - it would
    # kill the whole Pester process before Test-PrivatePackageSignature is even defined.
    $content = Get-Content "$PSScriptRoot\windows-vhd-content-test.ps1" -Raw
    $content = $content -replace [regex]::Escape(". c:\k\windows-vhd-configuration.ps1"), ""
    $content = $content -replace '(?s)Write-OutputWithTimestamp "Starting Tests".*', ""
    Invoke-Expression $content
}

Describe 'Assert-AksNodeControllerArtifact' {
    BeforeAll {
        if (-not (Get-Command Get-AuthenticodeSignature -ErrorAction SilentlyContinue)) {
            function Get-AuthenticodeSignature { [CmdletBinding()] param($LiteralPath) }
        }
        $binary = Join-Path $TestDrive 'aks-node-controller.exe'
        Set-Content $binary 'signed bytes'
        $digest = (Get-FileHash $binary -Algorithm SHA256).Hash
    }

    It 'accepts <Status> for signing pipeline <PipelineId>' -ForEach @(
        @{ PipelineId = '491013'; Status = 'Valid' }
        @{ PipelineId = '491023'; Status = 'NotTrusted' }
        @{ PipelineId = '491023'; Status = 'UnknownError' }
    ) {
        $script:signatureStatus = $Status
        Mock Get-AuthenticodeSignature { @{ Status = $script:signatureStatus; SignatureType = 'Authenticode'; SignerCertificate = $true } }
        Assert-AksNodeControllerArtifact $binary $digest $PipelineId
        Should -Invoke Get-AuthenticodeSignature -Times 1 -Exactly -ParameterFilter { $LiteralPath -eq $binary }
    }

    It 'rejects changed test bytes before checking the signature' {
        Mock Get-AuthenticodeSignature { throw 'Unexpected signature check' }
        { Assert-AksNodeControllerArtifact $binary ('0' * 64) '491023' } | Should -Throw '*SHA-256*'
        Should -Invoke Get-AuthenticodeSignature -Times 0 -Exactly
    }

    It 'rejects a catalog signature instead of an embedded signature' {
        Mock Get-AuthenticodeSignature { @{ Status = 'Valid'; SignatureType = 'Catalog'; SignerCertificate = $true } }
        { Assert-AksNodeControllerArtifact $binary $digest '491013' } | Should -Throw '*signature*'
    }

    It 'rejects <Status> for signing pipeline <PipelineId> even with a matching hash' -ForEach @(
        @{ PipelineId = '491013'; Status = 'NotTrusted' }
        @{ PipelineId = '491013'; Status = 'UnknownError' }
        @{ PipelineId = '491013'; Status = 'NotSigned' }
        @{ PipelineId = '491023'; Status = 'NotSigned' }
        @{ PipelineId = '491023'; Status = 'HashMismatch' }
    ) {
        $script:signatureStatus = $Status
        Mock Get-AuthenticodeSignature {
            @{ Status = $script:signatureStatus; SignatureType = 'Authenticode'; SignerCertificate = $script:signatureStatus -ne 'NotSigned' }
        }
        { Assert-AksNodeControllerArtifact $binary $digest $PipelineId } | Should -Throw '*signature*'
    }
}

Describe 'Test-PowerShellScriptSignatures' {
    BeforeAll {
        if (-not (Get-Command Get-AuthenticodeSignature -ErrorAction SilentlyContinue)) {
            function Get-AuthenticodeSignature { param($LiteralPath) throw 'Expected a mock' }
        }
    }

    BeforeEach {
        $root = Join-Path $TestDrive (New-Guid)
        New-Item -ItemType File -Force -Path "$root/k/expand-volume.ps1", "$root/k/components.json",
            "$root/aks-tools/nested/new-tool.psm1", "$root/cse/helper.ps1", "$root/cse/helper.psm1" | Out-Null
        $signatureParams = @{
            ScriptDirectories = @("$root/k", "$root/aks-tools")
            PackagePath = "$root/custom-cse.zip"
            SigningPipelineId = '491023'
        }
        Compress-Archive -Path "$root/cse/*" -DestinationPath $signatureParams.PackagePath

        Mock Write-OutputWithTimestamp {}
        Mock Get-AuthenticodeSignature {
            [PSCustomObject]@{ SignerCertificate = $true; Status = 'Valid' }
        }
    }

    It 'checks baked scripts and both CSE script types without requiring validity (<Status>)' -ForEach @(
        @{ Status = 'Valid' }
        @{ Status = 'NotTrusted' }
        @{ Status = 'HashMismatch' }
    ) {
        $script:signatureStatus = $Status
        Mock Get-AuthenticodeSignature {
            [PSCustomObject]@{ SignerCertificate = $true; Status = $script:signatureStatus }
        }

        Test-PowerShellScriptSignatures @signatureParams

        Should -Invoke Get-AuthenticodeSignature -Times 4 -Exactly
        Should -Invoke Get-AuthenticodeSignature -Times 1 -Exactly -ParameterFilter { $LiteralPath.EndsWith('expand-volume.ps1') }
        Should -Invoke Get-AuthenticodeSignature -Times 1 -Exactly -ParameterFilter { $LiteralPath.EndsWith('new-tool.psm1') }
        Should -Invoke Get-AuthenticodeSignature -Times 1 -Exactly -ParameterFilter { $LiteralPath.EndsWith('helper.psm1') }
    }

    It 'rejects unsigned <File>' -ForEach @(
        @{ File = 'helper.ps1' }
        @{ File = 'helper.psm1' }
        @{ File = 'new-tool.psm1' }
    ) {
        $script:unsignedFile = $File
        Mock Get-AuthenticodeSignature {
            $script:unsignedPath = $LiteralPath
            [PSCustomObject]@{ SignerCertificate = $null; Status = 'NotSigned' }
        } -ParameterFilter { $LiteralPath.EndsWith($script:unsignedFile) }

        { Test-PowerShellScriptSignatures @signatureParams } | Should -Throw "*Missing Authenticode signature*$File"
        if ($File -like 'helper.*') {
            Test-Path -LiteralPath (Split-Path $script:unsignedPath) | Should -BeFalse
        }
    }

    It 'checks the startup copy if it has not deleted itself yet' {
        Copy-Item "$root/k/expand-volume.ps1" "$root/aks-tools"

        Test-PowerShellScriptSignatures @signatureParams

        Should -Invoke Get-AuthenticodeSignature -Times 2 -Exactly -ParameterFilter { $LiteralPath.EndsWith('expand-volume.ps1') }
    }

    It 'fails if a script directory cannot be read' {
        $signatureParams.ScriptDirectories += Join-Path $TestDrive 'missing-directory'

        { Test-PowerShellScriptSignatures @signatureParams } | Should -Throw '*missing-directory*'
    }

    It 'rejects a missing cached CSE ZIP' {
        Remove-Item -LiteralPath $signatureParams.PackagePath

        { Test-PowerShellScriptSignatures @signatureParams } |
            Should -Throw '*Missing cached CSE ZIP*custom-cse.zip'
    }

    It 'rejects a cached CSE ZIP without PowerShell modules' {
        Compress-Archive -LiteralPath "$root/cse/helper.ps1" -DestinationPath $signatureParams.PackagePath -Force

        { Test-PowerShellScriptSignatures @signatureParams } |
            Should -Throw '*No .psm1 files found in cached CSE ZIP*'
    }

    It 'propagates signature inspection errors' {
        Mock Get-AuthenticodeSignature { throw 'Signature inspection failed' }

        { Test-PowerShellScriptSignatures @signatureParams } |
            Should -Throw '*Signature inspection failed*'
    }

    It 'requires valid production signatures on every baked and CSE script' {
        $signatureParams.SigningPipelineId = '491013'
        Test-PowerShellScriptSignatures @signatureParams

        Should -Invoke Get-AuthenticodeSignature -Times 4 -Exactly
        Should -Invoke Write-OutputWithTimestamp -Times 1 -Exactly -ParameterFilter { $Message -like 'Validated production signatures*' }
    }

    It 'rejects production signature status <Status> on <File>' -ForEach @(
        @{ Status = 'NotTrusted'; File = 'expand-volume.ps1' }
        @{ Status = 'HashMismatch'; File = 'helper.psm1' }
        @{ Status = 'UnknownError'; File = 'helper.ps1' }
    ) {
        $script:invalidStatus = $Status
        $script:invalidFile = $File
        Mock Get-AuthenticodeSignature {
            [PSCustomObject]@{ SignerCertificate = $true; Status = $script:invalidStatus; StatusMessage = 'Invalid signature' }
        } -ParameterFilter { $LiteralPath.EndsWith($script:invalidFile) }

        $signatureParams.SigningPipelineId = '491013'
        { Test-PowerShellScriptSignatures @signatureParams } |
            Should -Throw "*Invalid production Authenticode signature*$File*${Status}*"
    }

    It 'rejects missing or unknown signing pipeline IDs rather than falling back to presence-only checks' -ForEach @(
        @{ PipelineId = '' }
        @{ PipelineId = 'unknown' }
    ) {
        $signatureParams.SigningPipelineId = $PipelineId
        { Test-PowerShellScriptSignatures @signatureParams } |
            Should -Throw '*SigningPipelineId*'
        Should -Invoke Get-AuthenticodeSignature -Times 0 -Exactly
    }
}

Describe 'Test-PrivatePackageSignature' {
    BeforeEach {
        Mock Write-ErrorWithTimestamp {}
        Mock Write-OutputWithTimestamp {}
        $script:realTempDir = $null
        # Normally set by windows-vhd-configuration.ps1 (dot-source stripped above for tests).
        # Left empty by default; tests that need an allowlisted binary set it explicitly, keyed
        # by the (per-test, dynamically generated) cache directory.
        $global:SkipSignatureCheckForBinaries = @{}
    }

    AfterEach {
        if ($script:realTempDir)
        {
            # Raw .NET call, not the Remove-Item cmdlet (which may be mocked above), for cleanup.
            try { [System.IO.Directory]::Delete($script:realTempDir, $true) } catch { }
        }
    }

    It 'returns immediately without attempting any validation when there are no AzCopy-flagged packages' {
        Mock Expand-Archive {}
        $global:azCopyUrls = @{ }
        $map = @{ "c:\akse-cache\" = @("https://acs-mirror.azureedge.net/public-package.zip") }

        { Test-PrivatePackageSignature } | Should -Not -Throw

        Should -Invoke Expand-Archive -Times 0
    }

    It 'only attempts validation for URLs present in the AzCopy set, skipping public ones in the same directory' {
        # Real files first, before mocking Test-Path/New-Item/Remove-Item below - once mocked, only
        # calls those mocks explicitly handle are allowed through, so our own setup must run first.
        $script:realTempDir = Join-Path ([System.IO.Path]::GetTempPath()) "pester-vhd-content-test-$(New-Guid)"
        New-Item -ItemType Directory -Path $script:realTempDir -Force | Out-Null
        Set-Content -Path (Join-Path $script:realTempDir "private-package.zip") -Value "placeholder"
        Set-Content -Path (Join-Path $script:realTempDir "public-package.zip") -Value "placeholder"

        $map = @{
            $script:realTempDir = @(
                "https://privatestorageaccount.blob.core.windows.net/c/private-package.zip",
                "https://acs-mirror.azureedge.net/public-package.zip"
            )
        }
        $global:azCopyUrls = @{ "https://privatestorageaccount.blob.core.windows.net/c/private-package.zip" = $true }

        # $installDir ("c:\PrivatePackageSignatureCheck") is a hardcoded Windows path - mock every
        # operation against it so this doesn't depend on a real c: drive existing.
        Mock Test-Path {}
        Mock Remove-Item {}
        Mock New-Item {}
        Mock Expand-Archive {}
        Mock Get-UnsignedBinariesInDirectory { @() }

        Test-PrivatePackageSignature

        Should -Invoke Expand-Archive -Times 1 -ParameterFilter { $Path -like "*private-package.zip" }
        Should -Invoke Expand-Archive -Times 0 -ParameterFilter { $Path -like "*public-package.zip" }
    }

    It 'completes without exiting and without logging any errors when all extracted binaries are validly signed' {
        $script:realTempDir = Join-Path ([System.IO.Path]::GetTempPath()) "pester-vhd-content-test-$(New-Guid)"
        New-Item -ItemType Directory -Path $script:realTempDir -Force | Out-Null
        Set-Content -Path (Join-Path $script:realTempDir "private-package.zip") -Value "placeholder"

        $map = @{
            $script:realTempDir = @("https://privatestorageaccount.blob.core.windows.net/c/private-package.zip")
        }
        $global:azCopyUrls = @{ "https://privatestorageaccount.blob.core.windows.net/c/private-package.zip" = $true }

        Mock Test-Path {}
        Mock Remove-Item {}
        Mock New-Item {}
        Mock Expand-Archive {}
        Mock Get-UnsignedBinariesInDirectory { @() } # empty = nothing unsigned = no invalid files

        Test-PrivatePackageSignature

        Should -Invoke Expand-Archive -Times 1
        Should -Invoke Write-ErrorWithTimestamp -Times 0
    }

    It 'does not report the package as invalid when the only unsigned binary is an allowlisted one (e.g. win-bridge.exe)' {
        $script:realTempDir = Join-Path ([System.IO.Path]::GetTempPath()) "pester-vhd-content-test-$(New-Guid)"
        New-Item -ItemType Directory -Path $script:realTempDir -Force | Out-Null
        Set-Content -Path (Join-Path $script:realTempDir "private-package.zip") -Value "placeholder"

        $map = @{
            $script:realTempDir = @("https://privatestorageaccount.blob.core.windows.net/c/private-package.zip")
        }
        $global:azCopyUrls = @{ "https://privatestorageaccount.blob.core.windows.net/c/private-package.zip" = $true }
        $global:SkipSignatureCheckForBinaries = @{ $script:realTempDir = @("win-bridge.exe") }

        Mock Test-Path {}
        Mock Remove-Item {}
        Mock New-Item {}
        Mock Expand-Archive {}
        Mock Get-UnsignedBinariesInDirectory { @( [PSCustomObject]@{ Path = "win-bridge.exe"; Status = "NotSigned" } ) }

        { Test-PrivatePackageSignature } | Should -Not -Throw

        Should -Invoke Write-ErrorWithTimestamp -Times 0
        Should -Invoke Write-OutputWithTimestamp -Times 1 -ParameterFilter { $Message -like "win-bridge.exe*ignore list*" }
    }

    It 'still fails an allowlisted filename when its unsigned status is not NotSigned (e.g. HashMismatch/tampered)' {
        $script:realTempDir = Join-Path ([System.IO.Path]::GetTempPath()) "pester-vhd-content-test-$(New-Guid)"
        New-Item -ItemType Directory -Path $script:realTempDir -Force | Out-Null
        Set-Content -Path (Join-Path $script:realTempDir "private-package.zip") -Value "placeholder"

        $map = @{
            $script:realTempDir = @("https://privatestorageaccount.blob.core.windows.net/c/private-package.zip")
        }
        $global:azCopyUrls = @{ "https://privatestorageaccount.blob.core.windows.net/c/private-package.zip" = $true }

        # Test-PrivatePackageSignature calls `exit 1` once it detects an invalid file - run in a
        # child pwsh process, same as the other exit-triggering test below.
        $childScript = @"
`$content = Get-Content '$PSScriptRoot\windows-vhd-content-test.ps1' -Raw
`$content = `$content -replace [regex]::Escape('. c:\k\windows-vhd-configuration.ps1'), ''
`$content = `$content -replace '(?s)Write-OutputWithTimestamp "Starting Tests".*', ''
Invoke-Expression `$content
function Write-ErrorWithTimestamp(`$m) { Write-Host `$m }
function Write-OutputWithTimestamp(`$m) { Write-Host `$m }
function Test-Path { param(`$Path) `$true }
function New-Item { param(`$ItemType, `$Path, [switch]`$Force) }
function Remove-Item { param(`$Path, [switch]`$Recurse, [switch]`$Force) }
function Expand-Archive { param(`$Path, `$DestinationPath, [switch]`$Force, `$ErrorAction) }
function Get-UnsignedBinariesInDirectory { param(`$Directory, `$IncludeList) @( [PSCustomObject]@{ Path = 'win-bridge.exe'; Status = 'HashMismatch' } ) }
`$global:azCopyUrls = @{ 'https://privatestorageaccount.blob.core.windows.net/c/private-package.zip' = `$true }
`$global:SkipSignatureCheckForBinaries = @{ '$($script:realTempDir)' = @('win-bridge.exe') }
`$map = @{ '$($script:realTempDir)' = @('https://privatestorageaccount.blob.core.windows.net/c/private-package.zip') }
Test-PrivatePackageSignature
"@
        $result = & pwsh -NoProfile -Command $childScript 2>&1
        $LASTEXITCODE | Should -Be 1
        ($result -join "`n") | Should -Match "not signed"
    }

    It 'still fails an unsigned allowlisted filename found in a different (non-allowlisted) directory' {
        $script:realTempDir = Join-Path ([System.IO.Path]::GetTempPath()) "pester-vhd-content-test-$(New-Guid)"
        New-Item -ItemType Directory -Path $script:realTempDir -Force | Out-Null
        Set-Content -Path (Join-Path $script:realTempDir "private-package.zip") -Value "placeholder"

        $map = @{
            $script:realTempDir = @("https://privatestorageaccount.blob.core.windows.net/c/private-package.zip")
        }
        $global:azCopyUrls = @{ "https://privatestorageaccount.blob.core.windows.net/c/private-package.zip" = $true }
        # Allowlist entry exists, but for a different directory than the one being validated - it
        # must not apply here, otherwise any private package could bypass validation just by
        # shipping a same-named binary.
        $global:SkipSignatureCheckForBinaries = @{ "c:\akse-cache\win-k8s\" = @("win-bridge.exe") }

        # Test-PrivatePackageSignature calls `exit 1` once it detects an invalid file - run in a
        # child pwsh process, same as the other exit-triggering tests.
        $childScript = @"
`$content = Get-Content '$PSScriptRoot\windows-vhd-content-test.ps1' -Raw
`$content = `$content -replace [regex]::Escape('. c:\k\windows-vhd-configuration.ps1'), ''
`$content = `$content -replace '(?s)Write-OutputWithTimestamp "Starting Tests".*', ''
Invoke-Expression `$content
function Write-ErrorWithTimestamp(`$m) { Write-Host `$m }
function Write-OutputWithTimestamp(`$m) { Write-Host `$m }
function Test-Path { param(`$Path) `$true }
function New-Item { param(`$ItemType, `$Path, [switch]`$Force) }
function Remove-Item { param(`$Path, [switch]`$Recurse, [switch]`$Force) }
function Expand-Archive { param(`$Path, `$DestinationPath, [switch]`$Force, `$ErrorAction) }
function Get-UnsignedBinariesInDirectory { param(`$Directory, `$IncludeList) @( [PSCustomObject]@{ Path = 'win-bridge.exe'; Status = 'NotSigned' } ) }
`$global:azCopyUrls = @{ 'https://privatestorageaccount.blob.core.windows.net/c/private-package.zip' = `$true }
`$global:SkipSignatureCheckForBinaries = @{ 'c:\akse-cache\win-k8s\' = @('win-bridge.exe') }
`$map = @{ '$($script:realTempDir)' = @('https://privatestorageaccount.blob.core.windows.net/c/private-package.zip') }
Test-PrivatePackageSignature
"@
        $result = & pwsh -NoProfile -Command $childScript 2>&1
        $LASTEXITCODE | Should -Be 1
        ($result -join "`n") | Should -Match "not signed"
    }

    It 'reports the package as invalid (via Write-ErrorWithTimestamp) when an extracted binary is not signed' {
        $script:realTempDir = Join-Path ([System.IO.Path]::GetTempPath()) "pester-vhd-content-test-$(New-Guid)"
        New-Item -ItemType Directory -Path $script:realTempDir -Force | Out-Null
        Set-Content -Path (Join-Path $script:realTempDir "private-package.zip") -Value "placeholder"

        $map = @{
            $script:realTempDir = @("https://privatestorageaccount.blob.core.windows.net/c/private-package.zip")
        }
        $global:azCopyUrls = @{ "https://privatestorageaccount.blob.core.windows.net/c/private-package.zip" = $true }

        # Test-PrivatePackageSignature calls `exit 1` once it detects an invalid file, which would
        # terminate this whole Pester process rather than just failing an assertion - run the real
        # function in a child pwsh process instead, so only that process exits, and assert on its
        # exit code and output.
        $childScript = @"
`$content = Get-Content '$PSScriptRoot\windows-vhd-content-test.ps1' -Raw
`$content = `$content -replace [regex]::Escape('. c:\k\windows-vhd-configuration.ps1'), ''
`$content = `$content -replace '(?s)Write-OutputWithTimestamp "Starting Tests".*', ''
Invoke-Expression `$content
function Write-ErrorWithTimestamp(`$m) { Write-Host `$m }
function Write-OutputWithTimestamp(`$m) { Write-Host `$m }
function Test-Path { param(`$Path) `$true }
function New-Item { param(`$ItemType, `$Path, [switch]`$Force) }
function Remove-Item { param(`$Path, [switch]`$Recurse, [switch]`$Force) }
function Expand-Archive { param(`$Path, `$DestinationPath, [switch]`$Force, `$ErrorAction) }
function Get-UnsignedBinariesInDirectory { param(`$Directory, `$IncludeList) @( [PSCustomObject]@{ Path = 'tool.exe'; Status = 'NotSigned' } ) }
`$global:azCopyUrls = @{ 'https://privatestorageaccount.blob.core.windows.net/c/private-package.zip' = `$true }
`$global:SkipSignatureCheckForBinaries = @{ '$($script:realTempDir)' = @('win-bridge.exe') }
`$map = @{ '$($script:realTempDir)' = @('https://privatestorageaccount.blob.core.windows.net/c/private-package.zip') }
Test-PrivatePackageSignature
"@
        $result = & pwsh -NoProfile -Command $childScript 2>&1
        $LASTEXITCODE | Should -Be 1
        ($result -join "`n") | Should -Match "not signed"
    }
}
