BeforeAll {
    $path = Join-Path $PSScriptRoot 'windows-powershell-artifact-test.ps1'
    $ast = [System.Management.Automation.Language.Parser]::ParseFile($path, [ref]$null, [ref]$null)
    $function = $ast.Find({ param($node)
        $node -is [System.Management.Automation.Language.FunctionDefinitionAst] -and
        $node.Name -eq 'Test-WindowsPowerShellArtifactSignature'
    }, $true)
    Invoke-Expression $function.Extent.Text
    $script:newItemCommand = Get-Command New-Item
    $script:addedSignatureCommand = -not (Get-Command Get-AuthenticodeSignature -ErrorAction SilentlyContinue)
    if ($script:addedSignatureCommand) {
        function global:Get-AuthenticodeSignature {
            [CmdletBinding()]
            param([string]$LiteralPath)
        }
    }
}

AfterAll {
    if ($script:addedSignatureCommand) {
        $ExecutionContext.SessionState.InvokeProvider.Item.Remove('Function:\Get-AuthenticodeSignature', $false)
    }
}

Describe 'Test-WindowsPowerShellArtifactSignature' {
    BeforeEach {
        $script:artifactDirectory = Join-Path $TestDrive "downloaded-artifact-$([Guid]::NewGuid())"
        $script:signedScriptsDirectory = Join-Path $script:artifactDirectory 'signed-powershell-scripts'
        $packerDirectory = Join-Path $script:signedScriptsDirectory 'vhdbuilder/packer/windows'
        $moduleDirectory = Join-Path $script:signedScriptsDirectory 'staging/cse/windows/debug'
        $script:cseDirectory = Join-Path $TestDrive "cse-source-$([Guid]::NewGuid())"
        New-Item -ItemType Directory -Path $packerDirectory, $moduleDirectory, "$script:cseDirectory/debug" | Out-Null
        $script:packerPath = Join-Path $packerDirectory 'setup[1].ps1'
        $script:modulePath = Join-Path $moduleDirectory 'helper.psm1'
        Set-Content -LiteralPath $script:packerPath -Value '# Packer script'
        Set-Content -LiteralPath $script:modulePath -Value '# published module'
        Set-Content -LiteralPath "$script:cseDirectory/provision.ps1" -Value '# CSE script'
        Set-Content -LiteralPath "$script:cseDirectory/debug/helper.psm1" -Value '# CSE module'
        Set-Content -LiteralPath "$script:cseDirectory/README" -Value 'Not a PowerShell file'
        $script:packageName = 'custom signed cse.zip'
        $script:packagePath = Join-Path $script:artifactDirectory $script:packageName
        Compress-Archive -Path "$script:cseDirectory/*" -DestinationPath $script:packagePath

        $script:extractDirectory = $null
        Mock New-Item {
            $script:extractDirectory = $Path
            & $script:newItemCommand -ItemType $ItemType -Path $Path -ErrorAction Stop
        } -ParameterFilter { $Path -like '*aks-powershell-signatures-*' }
        Mock Get-AuthenticodeSignature {
            [PSCustomObject]@{ Status = 'Valid'; StatusMessage = 'Valid signature' }
        }
    }

    AfterEach {
        if ($script:extractDirectory) {
            Test-Path -LiteralPath $script:extractDirectory | Should -BeFalse
        }
    }

    It 'validates downloaded Packer scripts and modules plus the actual ZIP contents' {
        Test-WindowsPowerShellArtifactSignature -ArtifactDirectory $script:artifactDirectory -CsePackageFileName $script:packageName

        Should -Invoke Get-AuthenticodeSignature -Times 4 -Exactly
        Should -Invoke Get-AuthenticodeSignature -Times 1 -Exactly -ParameterFilter {
            $LiteralPath -eq $script:packerPath -and $ErrorAction -eq 'Stop'
        }
        Should -Invoke Get-AuthenticodeSignature -Times 1 -Exactly -ParameterFilter {
            $LiteralPath -eq (Join-Path $script:extractDirectory 'provision.ps1')
        }
        Should -Invoke Get-AuthenticodeSignature -Times 1 -Exactly -ParameterFilter {
            $LiteralPath -eq (Join-Path $script:extractDirectory 'debug/helper.psm1')
        }
    }

    It 'rejects a ZIP script with status <Status> even when published copies are valid' -ForEach @(
        @{ Status = 'NotSigned' }
        @{ Status = 'HashMismatch' }
        @{ Status = 'NotTrusted' }
        @{ Status = 'UnknownError' }
    ) {
        $script:invalidStatus = $Status
        Mock Get-AuthenticodeSignature {
            [PSCustomObject]@{ Status = $script:invalidStatus; StatusMessage = 'Signature error' }
        } -ParameterFilter { $LiteralPath -like '*provision.ps1' }

        { Test-WindowsPowerShellArtifactSignature -ArtifactDirectory $script:artifactDirectory -CsePackageFileName $script:packageName } |
            Should -Throw "*provision.ps1*$Status*"
    }

    It 'rejects an invalid individually published module even when the ZIP is valid' {
        Mock Get-AuthenticodeSignature {
            [PSCustomObject]@{ Status = 'HashMismatch'; StatusMessage = 'Module changed' }
        } -ParameterFilter { $LiteralPath -eq $script:modulePath }

        { Test-WindowsPowerShellArtifactSignature -ArtifactDirectory $script:artifactDirectory -CsePackageFileName $script:packageName } |
            Should -Throw '*helper.psm1*HashMismatch*'
    }

    It 'rejects a missing <Payload>' -ForEach @(
        @{ Payload = 'ZIP' }
        @{ Payload = 'signed scripts directory' }
    ) {
        $path = if ($Payload -eq 'ZIP') { $script:packagePath } else { $script:signedScriptsDirectory }
        Remove-Item -LiteralPath $path -Recurse -Force

        { Test-WindowsPowerShellArtifactSignature -ArtifactDirectory $script:artifactDirectory -CsePackageFileName $script:packageName } |
            Should -Throw '*Missing*'
        Should -Invoke Get-AuthenticodeSignature -Times 0 -Exactly
    }

    It 'rejects missing <Extension> files in the <Payload>' -ForEach @(
        @{ Payload = 'ZIP'; Extension = '.ps1' }
        @{ Payload = 'ZIP'; Extension = '.psm1' }
        @{ Payload = 'published scripts'; Extension = '.ps1' }
        @{ Payload = 'published scripts'; Extension = '.psm1' }
    ) {
        $directory = if ($Payload -eq 'ZIP') { $script:cseDirectory } else { $script:signedScriptsDirectory }
        Get-ChildItem -LiteralPath $directory -Recurse -File |
            Where-Object Extension -EQ $Extension |
            Remove-Item -Force
        if ($Payload -eq 'ZIP') {
            Compress-Archive -Path "$script:cseDirectory/*" -DestinationPath $script:packagePath -Force
        }

        { Test-WindowsPowerShellArtifactSignature -ArtifactDirectory $script:artifactDirectory -CsePackageFileName $script:packageName } |
            Should -Throw "*No $Extension files*"
    }

    It 'rejects invalid package name <Name>' -ForEach @(
        @{ Name = '../escape.zip' }
        @{ Name = 'nested\escape.zip' }
        @{ Name = 'payload.ps1' }
    ) {
        { Test-WindowsPowerShellArtifactSignature -ArtifactDirectory $script:artifactDirectory -CsePackageFileName $Name } |
            Should -Throw '*Expected a CSE ZIP filename*'
        Should -Invoke Get-AuthenticodeSignature -Times 0 -Exactly
    }

    It 'fails on an unreadable archive and removes only its extraction directory' {
        Mock Expand-Archive { throw 'Invalid ZIP archive' }

        { Test-WindowsPowerShellArtifactSignature -ArtifactDirectory $script:artifactDirectory -CsePackageFileName $script:packageName } |
            Should -Throw '*Invalid ZIP archive*'
        Test-Path -LiteralPath $script:packagePath | Should -BeTrue
    }

    It 'propagates signature inspection errors and cleans up the extraction directory' {
        Mock Get-AuthenticodeSignature { throw 'Cannot inspect signature' }

        { Test-WindowsPowerShellArtifactSignature -ArtifactDirectory $script:artifactDirectory -CsePackageFileName $script:packageName } |
            Should -Throw '*Cannot inspect signature*'
    }
}
