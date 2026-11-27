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

Describe 'Test-WindowsPowerShellSignature' {
    BeforeAll {
        function global:Get-AuthenticodeSignature {
            [CmdletBinding()]
            param([string]$LiteralPath)
        }
    }

    AfterAll {
        $ExecutionContext.SessionState.InvokeProvider.Item.Remove('Function:\Get-AuthenticodeSignature', $false)
    }

    BeforeEach {
        $script:extractDirectory = $null
        Mock Write-OutputWithTimestamp {}
        Mock Test-Path { $true } -ParameterFilter { $LiteralPath -like 'C:\*' }
        Mock Expand-Archive {
            $script:extractDirectory = $DestinationPath
            $debugDirectory = Join-Path $DestinationPath 'debug'
            New-Item -ItemType Directory -Path $debugDirectory | Out-Null
            Set-Content -LiteralPath (Join-Path $DestinationPath 'provision.ps1') -Value '# script'
            Set-Content -LiteralPath (Join-Path $debugDirectory 'helper.psm1') -Value '# module'
        }
        Mock Get-AuthenticodeSignature {
            [PSCustomObject]@{ Path = $LiteralPath; Status = 'Valid'; StatusMessage = 'Valid signature' }
        }
    }

    AfterEach {
        if ($script:extractDirectory) {
            Test-Path -LiteralPath $script:extractDirectory | Should -BeFalse
        }
    }

    It 'validates retained scripts and nested CSE modules from the configured ZIP' {
        Test-WindowsPowerShellSignature -CsePackageFileName 'custom-signed-cse.zip'

        Should -Invoke Expand-Archive -Times 1 -Exactly -ParameterFilter {
            $LiteralPath -eq 'C:\akse-cache\custom-signed-cse.zip' -and $ErrorAction -eq 'Stop'
        }
        Should -Invoke Get-AuthenticodeSignature -Times 6 -Exactly
        Should -Invoke Get-AuthenticodeSignature -Times 1 -Exactly -ParameterFilter { $LiteralPath -eq 'C:\k\expand-volume.ps1' }
        Should -Invoke Get-AuthenticodeSignature -Times 1 -Exactly -ParameterFilter { $LiteralPath -like '*helper.psm1' }
    }

    It 'rejects a CSE module with signature status <Status>' -ForEach @(
        @{ Status = 'NotSigned' }
        @{ Status = 'HashMismatch' }
        @{ Status = 'NotTrusted' }
        @{ Status = 'UnknownError' }
    ) {
        $script:invalidStatus = $Status
        Mock Get-AuthenticodeSignature {
            $signatureStatus = if ($LiteralPath -like '*.psm1') { $script:invalidStatus } else { 'Valid' }
            [PSCustomObject]@{ Path = $LiteralPath; Status = $signatureStatus; StatusMessage = 'Signature error' }
        }

        { Test-WindowsPowerShellSignature -CsePackageFileName 'custom-signed-cse.zip' } | Should -Throw "*$Status*"
    }

    It 'rejects a tampered retained Packer script' {
        Mock Get-AuthenticodeSignature {
            [PSCustomObject]@{ Path = $LiteralPath; Status = 'HashMismatch'; StatusMessage = 'Script changed' }
        } -ParameterFilter { $LiteralPath -eq 'C:\k\windows-vhd-configuration.ps1' }

        { Test-WindowsPowerShellSignature -CsePackageFileName 'custom-signed-cse.zip' } |
            Should -Throw '*windows-vhd-configuration.ps1*HashMismatch*'
    }

    It 'fails when required file <Path> is missing' -ForEach @(
        @{ Path = 'C:\k\expand-volume.ps1' }
        @{ Path = 'C:\akse-cache\custom-signed-cse.zip' }
    ) {
        $script:missingPath = $Path
        Mock Test-Path { $false } -ParameterFilter { $LiteralPath -eq $script:missingPath }

        { Test-WindowsPowerShellSignature -CsePackageFileName 'custom-signed-cse.zip' } | Should -Throw '*Missing file*'

        Should -Invoke Expand-Archive -Times 0 -Exactly
    }

    It 'rejects a CSE ZIP with no <Extension> payload' -ForEach @(
        @{ Extension = '.ps1' }
        @{ Extension = '.psm1' }
    ) {
        $script:missingExtension = $Extension
        Mock Expand-Archive {
            $script:extractDirectory = $DestinationPath
            $otherFile = if ($script:missingExtension -eq '.ps1') { 'helper.psm1' } else { 'provision.ps1' }
            Set-Content -LiteralPath (Join-Path $DestinationPath $otherFile) -Value '# script'
        }

        { Test-WindowsPowerShellSignature -CsePackageFileName 'custom-signed-cse.zip' } | Should -Throw "*No $Extension files*"
    }

    It 'fails on an unreadable archive and cleans up the extraction directory' {
        Mock Expand-Archive {
            $script:extractDirectory = $DestinationPath
            throw 'Invalid ZIP archive'
        }

        { Test-WindowsPowerShellSignature -CsePackageFileName 'custom-signed-cse.zip' } | Should -Throw '*Invalid ZIP archive*'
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
