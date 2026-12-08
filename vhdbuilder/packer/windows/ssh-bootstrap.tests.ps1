Describe 'ssh-bootstrap.ps1' {
    BeforeAll {
        $script:scriptPath = Join-Path $PSScriptRoot 'ssh-bootstrap.ps1'
        $script:stubs = @('Add-WindowsCapability', 'Get-Service', 'Set-Service', 'Start-Service')
        $script:createdStubs = @()
        foreach ($stub in $script:stubs) {
            if (-not (Get-Command $stub -ErrorAction SilentlyContinue)) {
                New-Item -Path "Function:\global:$stub" -Value { param([switch]$Online, $Name, $StartupType) } | Out-Null
                $script:createdStubs += $stub
            }
        }
    }

    AfterAll {
        foreach ($stub in $script:createdStubs) {
            $ExecutionContext.SessionState.InvokeProvider.Item.Remove("Function:\global:$stub", $false)
        }
    }

    BeforeEach {
        $script:originalProgramData = $env:ProgramData
        $env:ProgramData = Join-Path $TestDrive 'ProgramData'
        New-Item -ItemType Directory -Force -Path $env:ProgramData | Out-Null
        $script:originalSystemRoot = $env:SystemRoot
        $env:SystemRoot = Join-Path $TestDrive 'Windows'
        New-Item -ItemType Directory -Force -Path (Join-Path $env:SystemRoot 'Temp') | Out-Null
        $global:sshConfigDirExistedAtStart = $null

        Mock Add-WindowsCapability {}
        Mock Get-Service { [pscustomobject]@{ StartType = 'Manual' } }
        Mock Set-Service {}
        Mock Start-Service { $global:sshConfigDirExistedAtStart = Test-Path (Join-Path $env:ProgramData 'ssh') }
    }

    AfterEach {
        $env:ProgramData = $script:originalProgramData
        $env:SystemRoot = $script:originalSystemRoot
        Remove-Variable -Name sshConfigDirExistedAtStart -Scope Global -ErrorAction SilentlyContinue
        Remove-Item -Path (Join-Path $TestDrive '*') -Recurse -Force
    }

    It 'installs OpenSSH Server and starts sshd automatically' {
        & $script:scriptPath

        Should -Invoke Add-WindowsCapability -Times 1 -ParameterFilter { $Name -eq 'OpenSSH.Server~~~~0.0.1.0' }
        Should -Invoke Set-Service -Times 1 -ParameterFilter { $StartupType -eq 'Automatic' }
        Should -Invoke Start-Service -Times 1
    }

    It 'records the original sshd startup type for sysprep.ps1 to restore' {
        & $script:scriptPath

        Get-Content (Join-Path $env:SystemRoot 'Temp\packer-sshd-starttype.txt') | Should -Be 'Manual'
    }

    It 'marks sshd as added by the build only when the base image does not have it' {
        & $script:scriptPath
        Test-Path (Join-Path $env:SystemRoot 'Temp\packer-sshd-added.txt') | Should -BeFalse

        $global:getServiceCalls = 0
        Mock Get-Service { if ($global:getServiceCalls++ -gt 0) { [pscustomobject]@{ StartType = 'Manual' } } }
        & $script:scriptPath
        Remove-Variable -Name getServiceCalls -Scope Global
        Test-Path (Join-Path $env:SystemRoot 'Temp\packer-sshd-added.txt') | Should -BeTrue
    }

    It 'creates the sshd config directory before sshd starts, as Install-OpenSSH does' {
        & $script:scriptPath

        $global:sshConfigDirExistedAtStart | Should -BeTrue
    }
}
