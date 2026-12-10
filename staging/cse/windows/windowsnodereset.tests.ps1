BeforeAll {
    # Load functions without running the host's startup cleanup or changing services.
    $ast = [System.Management.Automation.Language.Parser]::ParseFile(
        (Join-Path $PSScriptRoot 'provisioningscripts/windowsnodereset.ps1'), [ref]$null, [ref]$null)
    # Keep the original file/line extents so Pester credits execution to the source.
    [System.Management.Automation.Language.StatementAst[]]$functions = @($ast.EndBlock.Statements | Where-Object {
        $_ -is [System.Management.Automation.Language.FunctionDefinitionAst]
    } | ForEach-Object { $_.Copy() })
    $functionBlock = [System.Management.Automation.Language.StatementBlockAst]::new($ast.Extent, $functions, $null)
    $functionScript = [System.Management.Automation.Language.ScriptBlockAst]::new($ast.Extent, $null, $functionBlock, $false)
    . $functionScript.GetScriptBlock()

    function Get-NetIPAddress {
        [CmdletBinding()]
        param($IPAddress, $AddressFamily)
    }
    function Get-HnsNetwork {
        [CmdletBinding()]
        param($Version)
    }
}

Describe 'Wait-NodeNetworkReady' {
    BeforeEach {
        $script:addressChecks = 0
        $script:originalLogPath = $global:LogPath
        $global:LogPath = Join-Path $TestDrive 'windowsnodereset.log'
        Mock Write-Host {}
        Mock Start-Sleep {}
        Mock Get-NetIPAddress {
            [PSCustomObject]@{ IPAddress = '192.0.2.4'; AddressState = 'Preferred' }
        }
        Mock Get-HnsNetwork {}
    }

    AfterEach {
        $global:LogPath = $script:originalLogPath
    }

    It 'does not delay a node whose expected IPv4 address is already Preferred' {
        Wait-NodeNetworkReady -NetworkPlugin azure -IsDualStackEnabled $false `
            -KubeletConfigArgs @('--other-flag=true', '--node-ip=192.0.2.4')

        Should -Invoke Get-NetIPAddress -Times 1 -Exactly -ParameterFilter {
            $IPAddress -eq '192.0.2.4' -and $AddressFamily -eq 'IPv4'
        }
        Should -Invoke Start-Sleep -Times 0
    }

    It 'waits through missing and tentative addresses before accepting the expected IPv4 address' {
        Mock Get-NetIPAddress {
            $script:addressChecks++
            if ($script:addressChecks -eq 1) { return }
            if ($script:addressChecks -eq 2) {
                return [PSCustomObject]@{ IPAddress = '192.0.2.4'; AddressState = 'Tentative' }
            }
            [PSCustomObject]@{ IPAddress = '192.0.2.4'; AddressState = 'Preferred' }
        }

        Wait-NodeNetworkReady -NetworkPlugin azure -IsDualStackEnabled $false `
            -KubeletConfigArgs '--node-ip=192.0.2.4' -MaxWaitTimeSeconds 2

        Should -Invoke Get-NetIPAddress -Times 3 -Exactly
        Should -Invoke Start-Sleep -Times 2 -Exactly -ParameterFilter { $Seconds -eq 1 }
        Should -Invoke Write-Host -Times 0 -ParameterFilter { $Object -like '*Timed out*' }
    }

    It 'warns and returns after the bounded wait when IPv4 never becomes ready' {
        Mock Get-NetIPAddress {}

        { Wait-NodeNetworkReady -NetworkPlugin azure -IsDualStackEnabled $false `
            -KubeletConfigArgs '--node-ip=192.0.2.4' -MaxWaitTimeSeconds 2 } | Should -Not -Throw

        Should -Invoke Get-NetIPAddress -Times 3 -Exactly
        Should -Invoke Start-Sleep -Times 2 -Exactly
        Should -Invoke Write-Host -Times 1 -Exactly -ParameterFilter {
            $Object -like '*Timed out*after 2 seconds*Continuing node reset*'
        }
    }

    It 'limits the default polling budget to 120 one-second waits' {
        Mock Get-NetIPAddress {}

        Wait-NodeNetworkReady -NetworkPlugin azure -IsDualStackEnabled $false `
            -KubeletConfigArgs '--node-ip=192.0.2.4'

        Should -Invoke Get-NetIPAddress -Times 121 -Exactly
        Should -Invoke Start-Sleep -Times 120 -Exactly -ParameterFilter { $Seconds -eq 1 }
        Should -Invoke Write-Host -Times 1 -Exactly -ParameterFilter {
            $Object -like '*Timed out*after 120 seconds*Continuing node reset*'
        }
    }

    It 'checks readiness and HNS once without sleeping when the wait budget is zero' {
        Mock Get-NetIPAddress {}

        Wait-NodeNetworkReady -NetworkPlugin azure -IsDualStackEnabled $false `
            -KubeletConfigArgs '--node-ip=192.0.2.4' -MaxWaitTimeSeconds 0

        Should -Invoke Get-NetIPAddress -Times 1 -Exactly
        Should -Invoke Start-Sleep -Times 0
        Should -Invoke Get-HnsNetwork -Times 1 -Exactly
        Should -Invoke Write-Host -Times 1 -Exactly -ParameterFilter {
            $Object -like '*Timed out*after 0 seconds*Continuing node reset*'
        }
    }

    It 'uses the first persisted address in a comma-separated node-ip argument' {
        Wait-NodeNetworkReady -NetworkPlugin azure -IsDualStackEnabled $false `
            -KubeletConfigArgs '--node-ip=192.0.2.4,2001:db8::4'

        Should -Invoke Get-NetIPAddress -Times 1 -Exactly -ParameterFilter {
            $IPAddress -eq '192.0.2.4' -and $AddressFamily -eq 'IPv4'
        }
        Should -Invoke Start-Sleep -Times 0
    }

    It 'leaves <Plugin> dual-stack=<DualStack> startup behavior unchanged' -ForEach @(
        @{ Plugin = 'kubenet'; DualStack = $false }
        @{ Plugin = 'azure'; DualStack = $true }
        @{ Plugin = 'kubenet'; DualStack = $true }
    ) {
        Wait-NodeNetworkReady -NetworkPlugin $Plugin -IsDualStackEnabled $DualStack `
            -KubeletConfigArgs '--node-ip=192.0.2.4'

        Should -Invoke Get-NetIPAddress -Times 0
        Should -Invoke Get-HnsNetwork -Times 0
        Should -Invoke Start-Sleep -Times 0
    }

    It 'warns and skips configurations without a usable persisted IPv4 address: <NodeArgs>' -ForEach @(
        @{ NodeArgs = $null }
        @{ NodeArgs = @('--other-flag=true') }
        @{ NodeArgs = @('--node-ip=') }
        @{ NodeArgs = @('--node-ip=not-an-address') }
        @{ NodeArgs = @('--node-ip=2001:db8::4') }
        @{ NodeArgs = @('--node-ip=169.254.1.4') }
    ) {
        Wait-NodeNetworkReady -NetworkPlugin azure -IsDualStackEnabled $false -KubeletConfigArgs $NodeArgs

        Should -Invoke Get-NetIPAddress -Times 0
        Should -Invoke Start-Sleep -Times 0
        Should -Invoke Write-Host -Times 1 -Exactly -ParameterFilter {
            $Object -like '*Warning: No valid persisted node IPv4*'
        }
    }

    It 'reports retained APIPA management state only on the Azure CNI networks' {
        Mock Get-HnsNetwork {
            @(
                [PSCustomObject]@{ Name = 'ext'; ManagementIP = '169.254.1.4' }
                [PSCustomObject]@{ Name = 'azure'; ManagementIP = '169.254.1.5' }
                [PSCustomObject]@{ Name = 'other'; ManagementIP = '169.254.1.6' }
                [PSCustomObject]@{ Name = 'azure'; ManagementIP = '192.0.2.4' }
            )
        }

        Wait-NodeNetworkReady -NetworkPlugin azure -IsDualStackEnabled $false `
            -KubeletConfigArgs '--node-ip=192.0.2.4'

        Should -Invoke Write-Host -Times 2 -Exactly -ParameterFilter {
            $Object -like '*Warning: HNS network * retains APIPA*'
        }
        Should -Invoke Write-Host -Times 0 -ParameterFilter { $Object -like '*network other*' }
        Should -Invoke Get-HnsNetwork -Times 1 -Exactly -ParameterFilter { $Version -eq 1 }
    }

    It 'logs an HNS inspection failure without failing node reset' {
        Mock Get-HnsNetwork { throw 'HNS query unavailable' }

        { Wait-NodeNetworkReady -NetworkPlugin azure -IsDualStackEnabled $false `
            -KubeletConfigArgs '--node-ip=192.0.2.4' } | Should -Not -Throw

        Should -Invoke Write-Host -Times 1 -Exactly -ParameterFilter {
            $Object -like '*Failed to inspect HNS IPv4*HNS query unavailable*Continuing node reset*'
        }
    }
}
