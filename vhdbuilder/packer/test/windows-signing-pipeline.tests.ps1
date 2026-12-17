BeforeAll {
    $script:queueScript = Join-Path $PSScriptRoot '../../../.pipelines/scripts/windows_sign_cse.ps1'
}

Describe 'Signing queue artifact outputs' {
    BeforeEach {
        $script:originalEnvironment = @{}
        $values = @{
            SYSTEM_ACCESSTOKEN = 'test-token'
            SYSTEM_COLLECTIONURI = 'https://example.invalid/'
            SYSTEM_TEAMPROJECTID = 'test-project'
            AGENT_TEMPDIRECTORY = $TestDrive
            BUILD_SOURCEVERSION = 'test-commit'
            BUILD_SOURCEBRANCH = 'refs/heads/windows/v20261110'
            BUILD_REASON = 'Manual'
            CSE_FILE_NAME = 'custom-cse.zip'
            SIGNING_MODE = 'production'
            IS_RELEASE_PIPELINE = $null
            DRY_RUN = 'False'
            ENVIRONMENT = 'test'
            GENERATE_PUBLISHING_INFO = 'False'
        }
        foreach ($name in $values.Keys) {
            $script:originalEnvironment[$name] = [Environment]::GetEnvironmentVariable($name)
            [Environment]::SetEnvironmentVariable($name, $values[$name])
        }
        Mock Invoke-RestMethod {
            [PSCustomObject]@{ id = 123; state = 'completed'; result = 'succeeded'; resources = @{ repositories = @{ agentbaker = @{ version = 'test-commit' } } }; _links = @{ web = @{ href = 'https://example.invalid/build/123' } } }
        }
    }

    AfterEach {
        foreach ($name in $script:originalEnvironment.Keys) {
            [Environment]::SetEnvironmentVariable($name, $script:originalEnvironment[$name])
        }
    }

    It 'queues <Mode> for a release branch and emits the matching build mode' -ForEach @(
        @{ Mode = 'production'; Expected = 491013; Explanation = 'Production signing requested' }
        @{ Mode = 'test'; Expected = 491023; Explanation = 'SIGNING_MODE is not production' }
        @{ Mode = ''; Expected = 491023; Explanation = 'SIGNING_MODE is not production' }
        @{ Mode = '$(SIGNING_MODE)'; Expected = 491023; Explanation = 'SIGNING_MODE is not production' }
    ) {
        $env:SIGNING_MODE = $Mode
        $output = & $script:queueScript 6>&1 | Out-String

        Should -Invoke Invoke-RestMethod -Times 1 -Exactly -ParameterFilter {
            $queuedBuild = $Body | ConvertFrom-Json
            $Method -eq 'Post' -and $Uri -eq "https://example.invalid/test-project/_apis/pipelines/$Expected/runs?api-version=7.1" -and
                $queuedBuild.resources.repositories.agentbaker.version -eq 'test-commit' -and
                $queuedBuild.resources.repositories.agentbaker.refName -eq $env:BUILD_SOURCEBRANCH -and
                $queuedBuild.resources.repositories.PSObject.Properties.Name -notcontains 'self' -and
                $queuedBuild.templateParameters.cseFileName -eq 'custom-cse.zip'
        }
        $output | Should -Match "variable=SIGNING_PIPELINE_ID;isOutput=true\]$Expected"
        $output | Should -Match 'variable=SIGNING_BUILD_ID;isOutput=true\]123'
        $output | Should -Match "variable=DRY_RUN;isOutput=true\]$($Expected -eq 491023)"
        $output | Should -Match "variable=SIG_FOR_PRODUCTION;isOutput=true\]$($Expected -eq 491013)"
        $summaryPath = Join-Path $TestDrive 'windows-powershell-signing.md'
        $summary = Get-Content -LiteralPath $summaryPath -Raw
        $summary | Should -Match "\[PowerShell signing run 123 \(pipeline $Expected\)\]\(https://example.invalid/test-project/_build/results\?buildId=123\)"
        $expectedMode = if ($Expected -eq 491013) { 'Prod' } else { 'Test' }
        $summary | Should -Match ([regex]::Escape("**Signing mode:** $expectedMode"))
        $summary | Should -Match ([regex]::Escape("**Reason:** $Explanation"))
        $summary | Should -Match ([regex]::Escape("**Source:** ``$($env:BUILD_SOURCEBRANCH)``"))
        $output | Should -Match ([regex]::Escape("##vso[task.addattachment type=Distributedtask.Core.Summary;name=Windows PowerShell signing;]$summaryPath"))
    }

    It 'uses test signing and disables TME publication for <_>' -ForEach @(
        'refs/heads/dev', 'refs/heads/feature', 'refs/pull/10206/merge', 'refs/tags/main',
        'refs/heads/Main', 'refs/heads/main/feature', 'refs/heads/windows/v20261110-extra'
    ) {
        $env:BUILD_SOURCEBRANCH = $_
        $env:ENVIRONMENT = 'tme'
        $env:GENERATE_PUBLISHING_INFO = 'True'

        $output = & $script:queueScript 6>&1 | Out-String

        Should -Invoke Invoke-RestMethod -Times 1 -Exactly -ParameterFilter {
            $Method -eq 'Post' -and $Uri -eq 'https://example.invalid/test-project/_apis/pipelines/491023/runs?api-version=7.1'
        }
        $output | Should -Match 'variable=SIGNING_PIPELINE_ID;isOutput=true\]491023'
        $output | Should -Match 'variable=DRY_RUN;isOutput=true\]True'
        $output | Should -Match 'variable=SIG_FOR_PRODUCTION;isOutput=true\]False'
        $summary = Get-Content -LiteralPath (Join-Path $TestDrive 'windows-powershell-signing.md') -Raw
        $summary | Should -Match ([regex]::Escape('**Signing mode:** Test'))
        $summary | Should -Match ([regex]::Escape('**Reason:** The source ref is not main or windows/vYYYYMMDD'))
    }

    It 'never publishes <Scenario> on <Branch>' -ForEach @(
        @{ Scenario = 'PR'; Branch = 'refs/heads/main'; Reason = 'PullRequest'; DryRun = 'False'; Signing = 'production' }
        @{ Scenario = 'PR'; Branch = 'refs/heads/windows/v20261110'; Reason = 'PullRequest'; DryRun = 'False'; Signing = 'production' }
        @{ Scenario = 'dry run'; Branch = 'refs/heads/main'; Reason = 'Manual'; DryRun = 'True'; Signing = 'production' }
        @{ Scenario = 'dry run'; Branch = 'refs/heads/windows/v20261110'; Reason = 'Manual'; DryRun = 'True'; Signing = 'production' }
        @{ Scenario = 'test build'; Branch = 'refs/heads/main'; Reason = 'Manual'; DryRun = 'False'; Signing = 'test' }
    ) {
        $env:BUILD_SOURCEBRANCH = $Branch
        $env:BUILD_REASON = $Reason
        $env:DRY_RUN = $DryRun
        $env:SIGNING_MODE = $Signing
        $env:ENVIRONMENT = 'tme'
        $env:GENERATE_PUBLISHING_INFO = 'True'

        $output = & $script:queueScript 6>&1 | Out-String
        $output | Should -Match 'variable=SIGNING_PIPELINE_ID;isOutput=true\]491023'
        $output | Should -Match 'variable=DRY_RUN;isOutput=true\]True'
        $output | Should -Match 'variable=SIG_FOR_PRODUCTION;isOutput=true\]False'
    }

    It 'retains the gallery image for <Branch> in <Environment> with publishing info <Publish>' -ForEach @(
        @{ Branch = 'refs/heads/main'; Environment = 'test'; Publish = 'False'; ExpectedDryRun = 'True' }
        @{ Branch = 'refs/heads/main'; Environment = 'tme'; Publish = 'False'; ExpectedDryRun = 'True' }
        @{ Branch = 'refs/heads/main'; Environment = 'tme'; Publish = 'true'; ExpectedDryRun = 'False' }
        @{ Branch = 'refs/heads/windows/v20261110'; Environment = 'tme'; Publish = 'True'; ExpectedDryRun = 'False' }
    ) {
        $env:BUILD_SOURCEBRANCH = $Branch
        $env:ENVIRONMENT = $Environment
        $env:GENERATE_PUBLISHING_INFO = $Publish

        $output = & $script:queueScript 6>&1 | Out-String
        $output | Should -Match 'variable=SIGNING_PIPELINE_ID;isOutput=true\]491013'
        $output | Should -Match "variable=DRY_RUN;isOutput=true\]$ExpectedDryRun"
        $output | Should -Match 'variable=SIG_FOR_PRODUCTION;isOutput=true\]False'
    }

    It 'rejects a forced release on main in <_> before queueing signing' -ForEach @('test', 'tme') {
        $env:BUILD_SOURCEBRANCH = 'refs/heads/main'
        $env:IS_RELEASE_PIPELINE = 'True'
        $env:ENVIRONMENT = $_
        $env:GENERATE_PUBLISHING_INFO = 'True'

        { & $script:queueScript } | Should -Throw '*windows/vYYYYMMDD*'
        Should -Invoke Invoke-RestMethod -Times 0 -Exactly
    }

    It 'explains all applicable reasons for selecting test signing' {
        $env:SIGNING_MODE = 'test'
        $env:DRY_RUN = 'True'
        $env:BUILD_REASON = 'PullRequest'
        $env:BUILD_SOURCEBRANCH = 'refs/pull/10206/merge'

        $null = & $script:queueScript 6>&1

        $summary = Get-Content -LiteralPath (Join-Path $TestDrive 'windows-powershell-signing.md') -Raw
        $summary | Should -Match ([regex]::Escape('**Signing mode:** Test'))
        $summary | Should -Match 'SIGNING_MODE is not production'
        $summary | Should -Match 'This is a dry run'
        $summary | Should -Match 'This is a pull request build'
        $summary | Should -Match 'The source ref is not main or windows/vYYYYMMDD'
    }

    It 'polls the selected pipeline until completion' {
        Mock Start-Sleep {}
        Mock Invoke-RestMethod {
            [PSCustomObject]@{ id = 123; state = 'inProgress' }
        } -ParameterFilter { $Method -eq 'Post' }
        Mock Invoke-RestMethod {
            $summaryPath = Join-Path $env:AGENT_TEMPDIRECTORY 'windows-powershell-signing.md'
            $summary = Get-Content -LiteralPath $summaryPath -Raw
            $summary | Should -Match 'buildId=123'
            $summary | Should -Match ([regex]::Escape('**Signing mode:** Prod'))
            $summary | Should -Match ([regex]::Escape('**Reason:** Production signing requested'))
            [PSCustomObject]@{ id = 123; state = 'completed'; result = 'succeeded'; resources = @{ repositories = @{ agentbaker = @{ version = 'test-commit' } } } }
        } -ParameterFilter { $Method -eq 'Get' }

        $output = & $script:queueScript 6>&1 | Out-String

        Should -Invoke Invoke-RestMethod -Times 1 -Exactly -ParameterFilter {
            $Method -eq 'Get' -and $Uri -eq 'https://example.invalid/test-project/_apis/pipelines/491013/runs/123?api-version=7.1'
        }
        $output | Should -Match 'variable=SIGNING_BUILD_ID;isOutput=true\]123'
    }

    It 'rejects a successful signing run with a different or missing AgentBaker commit' -ForEach @(
        @{ Version = 'wrong-commit' }
        @{ Version = $null }
    ) {
        Mock Invoke-RestMethod {
            [PSCustomObject]@{ id = 123; state = 'completed'; result = 'succeeded'; resources = @{ repositories = @{ agentbaker = @{ version = $Version } } } }
        }

        { & $script:queueScript } | Should -Throw '*did not use AgentBaker commit*'
    }

    It 'rejects a completed run with result <Result>' -ForEach @(
        @{ Result = 'failed' }
        @{ Result = 'canceled' }
    ) {
        Mock Invoke-RestMethod {
            [PSCustomObject]@{ id = 123; state = 'completed'; result = $Result }
        }

        { & $script:queueScript } | Should -Throw "*finished with result: $Result*"
        Get-Content -LiteralPath (Join-Path $TestDrive 'windows-powershell-signing.md') -Raw | Should -Match 'buildId=123'
    }

    It 'rejects a queue response without a run ID' {
        Mock Invoke-RestMethod { [PSCustomObject]@{} }

        { & $script:queueScript } | Should -Throw '*did not return a build ID*'
    }

    It 'does not queue signing when <Field> is missing' -ForEach @(
        @{ Field = 'BUILD_SOURCEBRANCH' }
        @{ Field = 'BUILD_SOURCEVERSION' }
    ) {
        [Environment]::SetEnvironmentVariable($Field, '')

        { & $script:queueScript } | Should -Throw '*source branch and commit are required*'
        Should -Invoke Invoke-RestMethod -Times 0 -Exactly
    }
}
