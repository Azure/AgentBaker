BeforeAll {
    . "$PSScriptRoot\..\..\..\parts\windows\windowscsehelper.ps1"
    . "$PSScriptRoot\sshfunc.ps1"

    function Write-Log {}
    function Get-Service { [CmdletBinding()] param($Name) }
    function Set-Service { [CmdletBinding()] param($Name, $StartupType) }
    function sc.exe {}
    function Start-Service { [CmdletBinding()] param($Name) }
    function Restart-Service { [CmdletBinding()] param($Name) }
    function Get-WindowsCapability { [CmdletBinding()] param([switch]$Online) }
    function Add-WindowsCapability { [CmdletBinding()] param([switch]$Online, $Name) }
    function Get-NetFirewallRule { [CmdletBinding()] param($Name) }
    function icacls {}
}

Describe 'Install-OpenSSH' {
    BeforeEach {
        $script:sshActions = @()
        $script:icaclsCallCount = 0
        $script:sshdStatus = 'Running'
        Mock Start-Sleep
        Mock Logs-To-Event
        Mock Get-Service { [PSCustomObject]@{ Name = 'sshd'; Status = $script:sshdStatus } }
        Mock Set-Service { $script:sshActions += "Set:$StartupType" }
        Mock sc.exe {
            $args | Should -Be @('stop', 'sshd')
            $script:sshActions += 'Stop'
            $script:sshdStatus = 'Stopped'
            $global:LASTEXITCODE = 0
        }
        Mock Start-Service {
            $script:icaclsCallCount | Should -Be 4
            $script:sshActions += 'Start'
        }
        Mock Restart-Service { $script:sshActions += 'Restart' }
        Mock Get-WindowsCapability { [PSCustomObject]@{ Name = 'OpenSSH.Server~~~~0.0.1.0' } }
        Mock Add-WindowsCapability { $script:sshActions += 'Install' }
        Mock Test-Path { $true }
        Mock Clear-Content { $script:sshActions += 'ClearKeys' }
        Mock Add-Content { $script:sshActions += 'AddKey' }
        Mock New-Item { $script:sshActions += 'CreateSSHDirectory' }
        Mock Get-NetFirewallRule { [PSCustomObject]@{ Name = 'OpenSSH-Server-In-TCP' } }
        Mock icacls {
            $script:icaclsCallCount++
            $global:LASTEXITCODE = 0
        }
        Mock Set-ExitCode { throw "Set-ExitCode:${ExitCode}:${ErrorMessage}" }
    }

    It 'disables and stops the service, including on repeated calls' {
        Install-OpenSSH -Enabled $false
        Install-OpenSSH -Enabled $false

        $script:sshActions | Should -Be @('Set:Disabled', 'Stop', 'Set:Disabled')
        Assert-MockCalled Set-Service -Times 2 -Exactly -ParameterFilter { $Name -eq 'sshd' -and $StartupType -eq 'Disabled' }
        Assert-MockCalled sc.exe -Times 1 -Exactly
        Assert-MockCalled Add-WindowsCapability -Times 0 -Exactly
        Assert-MockCalled Clear-Content -Times 0 -Exactly
    }

    It 'waits through startup and retries a stop rejected during a transition' {
        $script:sshdStatus = 'StartPending'
        $script:stopAttempts = 0
        Mock Start-Sleep { $script:sshdStatus = 'Running' }
        Mock sc.exe {
            $script:sshdStatus | Should -Be 'Running'
            $script:stopAttempts++
            if ($script:stopAttempts -eq 1) {
                $global:LASTEXITCODE = 1061
                return
            }
            $script:sshdStatus = 'Stopped'
            $global:LASTEXITCODE = 0
        }

        Install-OpenSSH -Enabled $false

        $script:stopAttempts | Should -Be 2
        Assert-MockCalled Start-Sleep -Times 2 -Exactly
    }

    It 'handles a service that stopped between the status check and stop request' {
        Mock sc.exe {
            $script:sshdStatus = 'Stopped'
            $global:LASTEXITCODE = 1062
        }

        Install-OpenSSH -Enabled $false

        Assert-MockCalled sc.exe -Times 1 -Exactly
        $script:sshActions | Should -Be @('Set:Disabled')
    }

    It 'waits for an in-flight stop before replacing keys' {
        $script:sshdStatus = 'StopPending'
        Mock Start-Sleep {
            $script:sshActions | Should -Be @('Set:Disabled')
            $script:sshdStatus = 'Stopped'
        }

        Install-OpenSSH -SSHKeys @('ssh-rsa live-key')

        Assert-MockCalled sc.exe -Times 0 -Exactly
        Assert-MockCalled Start-Sleep -Times 1 -Exactly
        Assert-MockCalled Add-Content -Times 1 -Exactly
    }

    It 'does not proceed if an accepted stop never completes' {
        Mock sc.exe {
            $script:sshdStatus = 'StopPending'
            $global:LASTEXITCODE = 0
        }

        { Install-OpenSSH -SSHKeys @('ssh-rsa live-key') } | Should -Throw '*Timed out*sshd*StopPending*'
        Assert-MockCalled sc.exe -Times 1 -Exactly
        $script:sshActions | Should -Be @('Set:Disabled')
    }

    It 'fails immediately on a permanent stop error when Enabled is <Enabled>' -TestCases @(
        @{ Enabled = $true }
        @{ Enabled = $false }
    ) {
        param($Enabled)
        Mock sc.exe { $global:LASTEXITCODE = 5 }

        { Install-OpenSSH -Enabled $Enabled -SSHKeys @('ssh-rsa live-key') } | Should -Throw '*sshd*exit code 5*'
        Assert-MockCalled Start-Sleep -Times 0 -Exactly
        $script:sshActions | Should -Be @('Set:Disabled')
    }

    It 'does not install SSH or change unrelated services when disabled and absent' {
        Mock Get-Service { [PSCustomObject]@{ Name = 'kubelet' } }
        Install-OpenSSH -Enabled $false

        $script:sshActions | Should -HaveCount 0
        Assert-MockCalled Get-WindowsCapability -Times 0 -Exactly
    }

    It 're-enables a cached disabled service without reinstalling the capability' {
        Mock Get-Service { [PSCustomObject]@{ Name = 'sshd'; Status = 'Stopped'; StartType = 'Disabled' } }
        Install-OpenSSH -Enabled $true -SSHKeys @('ssh-rsa live-key')

        $script:sshActions | Should -Be @('Set:Disabled', 'ClearKeys', 'AddKey', 'Set:Automatic', 'Start', 'Restart')
        Assert-MockCalled Add-WindowsCapability -Times 0 -Exactly
        Assert-MockCalled Add-Content -Times 1 -Exactly -ParameterFilter {
            $LiteralPath -eq 'C:\ProgramData\ssh\administrators_authorized_keys' -and $Value -eq 'ssh-rsa live-key'
        }
    }

    It 'initializes the SSH directory and keys before starting a fresh installation' {
        Mock Get-Service {} -ParameterFilter { -not $Name }
        Mock Test-Path { $false }
        Install-OpenSSH -Enabled $true -SSHKeys @('ssh-rsa live-key')

        $script:sshActions | Should -Be @('Install', 'Set:Disabled', 'Stop', 'CreateSSHDirectory', 'AddKey', 'Set:Automatic', 'Start', 'Restart')
        Assert-MockCalled Add-WindowsCapability -Times 1 -Exactly -ParameterFilter {
            $Online -and $Name -eq 'OpenSSH.Server~~~~0.0.1.0' -and $ErrorAction -eq 'Stop'
        }
        Assert-MockCalled New-Item -Times 1 -Exactly -ParameterFilter {
            $Path -eq 'C:\ProgramData\ssh' -and $ItemType -eq 'Directory' -and $Force -and $ErrorAction -eq 'Stop'
        }
    }

    It 'replaces inherited keys on repeated calls without deleting the file' {
        $script:keysFile = Join-Path $TestDrive 'administrators_authorized_keys'
        [System.IO.File]::WriteAllText($script:keysFile, "ssh-rsa baked-key`n")
        Mock Clear-Content {
            [System.IO.File]::WriteAllText($script:keysFile, '')
        } -ParameterFilter { $LiteralPath -eq 'C:\ProgramData\ssh\administrators_authorized_keys' }
        Mock Add-Content {
            param($Value)
            [System.IO.File]::AppendAllText($script:keysFile, "$Value`n")
        } -ParameterFilter { $LiteralPath -eq 'C:\ProgramData\ssh\administrators_authorized_keys' }
        Mock Remove-Item { throw 'must preserve the existing file and ACL' }

        1..2 | ForEach-Object {
            $script:icaclsCallCount = 0
            Install-OpenSSH -Enabled $true -SSHKeys @('ssh-rsa live-key-1', 'ssh-rsa live-key-2')
            @(Get-Content -LiteralPath $script:keysFile) | Should -Be @('ssh-rsa live-key-1', 'ssh-rsa live-key-2')
        }
        Assert-MockCalled Clear-Content -Times 2 -Exactly -ParameterFilter {
            $LiteralPath -eq 'C:\ProgramData\ssh\administrators_authorized_keys' -and $Force -and $ErrorAction -eq 'Stop'
        }
    }

    It 'supports the old enabled-only caller' {
        Install-OpenSSH -SSHKeys @('ssh-rsa live-key')
        $script:icaclsCallCount | Should -Be 4
        Assert-MockCalled Start-Service -Times 1 -Exactly
    }

    It 'requires keys for the enabled-only caller' -TestCases @(
        @{ Keys = $null }
        @{ Keys = @() }
    ) {
        param($Keys)
        { Install-OpenSSH -SSHKeys $Keys } | Should -Throw '*SSH public keys are required*'
        $script:sshActions | Should -HaveCount 0
    }

    It 'fails when the capability is unavailable' {
        Mock Get-Service {}
        Mock Get-WindowsCapability {}
        { Install-OpenSSH -SSHKeys @('ssh-rsa live-key') } | Should -Throw '*OpenSSH is not available*'
        Assert-MockCalled Add-WindowsCapability -Times 0 -Exactly
    }

    It 'reports the OpenSSH exit code and the original error when installation fails' {
        Mock Get-Service {}
        Mock Add-WindowsCapability { throw 'Add-WindowsCapability failed. Error code = 0x800f0950' }
        { Install-OpenSSH -SSHKeys @('ssh-rsa live-key') } | Should -Throw "Set-ExitCode:$($global:WINDOWS_CSE_ERROR_OPENSSH_NOT_INSTALLED):*0x800f0950*"
        $script:sshActions | Should -HaveCount 0
    }

    It 'fails when the SSH firewall rule is absent' {
        Mock Get-NetFirewallRule {}
        { Install-OpenSSH -SSHKeys @('ssh-rsa live-key') } | Should -Throw "*firewall is not configured*"
    }

    It 'keeps a cached disabled service disabled when <CommandName> fails' -TestCases @(
        @{ CommandName = 'Test-Path' }
        @{ CommandName = 'New-Item' }
        @{ CommandName = 'Clear-Content' }
        @{ CommandName = 'Add-Content' }
    ) {
        param($CommandName)
        Mock Get-Service { [PSCustomObject]@{ Name = 'sshd'; Status = 'Stopped'; StartType = 'Disabled' } }
        if ($CommandName -eq 'New-Item') { Mock Test-Path { $false } }
        Mock $CommandName { Write-Error 'SSH key preparation failed' }

        { Install-OpenSSH -SSHKeys @('ssh-rsa live-key') } | Should -Throw '*SSH key preparation failed*'
        Assert-MockCalled Set-Service -Times 0 -Exactly -ParameterFilter { $StartupType -eq 'Automatic' }
        Assert-MockCalled Start-Service -Times 0 -Exactly
        Assert-MockCalled Restart-Service -Times 0 -Exactly
    }

    It 'leaves the service stopped and disabled when ACL operation <FailedCall> fails' -TestCases @(
        @{ FailedCall = 1 }
        @{ FailedCall = 2 }
        @{ FailedCall = 3 }
        @{ FailedCall = 4 }
    ) {
        param($FailedCall)
        Mock icacls {
            $script:icaclsCallCount++
            $global:LASTEXITCODE = if ($script:icaclsCallCount -eq $FailedCall) { 5 } else { 0 }
        }
        { Install-OpenSSH -SSHKeys @('ssh-rsa live-key') } | Should -Throw '*icacls failed*exit code 5*'
        $script:icaclsCallCount | Should -Be $FailedCall
        Assert-MockCalled Set-Service -Times 1 -Exactly -ParameterFilter { $StartupType -eq 'Disabled' }
        Assert-MockCalled sc.exe -Times 1 -Exactly
        Assert-MockCalled Set-Service -Times 0 -Exactly -ParameterFilter { $StartupType -eq 'Automatic' }
        Assert-MockCalled Start-Service -Times 0 -Exactly
        Assert-MockCalled Restart-Service -Times 0 -Exactly
    }

    It 'propagates non-terminating errors from <CommandName>' -TestCases @(
        @{ CommandName = 'Get-Service'; Enabled = $false; Absent = $false }
        @{ CommandName = 'Set-Service'; Enabled = $false; Absent = $false }
        @{ CommandName = 'Set-Service'; Enabled = $true; Absent = $false }
        @{ CommandName = 'Get-WindowsCapability'; Enabled = $true; Absent = $true }
        @{ CommandName = 'Add-WindowsCapability'; Enabled = $true; Absent = $true }
        @{ CommandName = 'Test-Path'; Enabled = $true; Absent = $false }
        @{ CommandName = 'Clear-Content'; Enabled = $true; Absent = $false }
        @{ CommandName = 'Add-Content'; Enabled = $true; Absent = $false }
        @{ CommandName = 'Start-Service'; Enabled = $true; Absent = $false }
        @{ CommandName = 'Restart-Service'; Enabled = $true; Absent = $false }
        @{ CommandName = 'Get-NetFirewallRule'; Enabled = $true; Absent = $false }
    ) {
        param($CommandName, $Enabled, $Absent)
        if ($Absent) { Mock Get-Service {} }
        Mock $CommandName { Write-Error 'SSH command failed' }
        { Install-OpenSSH -Enabled $Enabled -SSHKeys @('ssh-rsa live-key') } | Should -Throw '*SSH command failed*'
    }
}
