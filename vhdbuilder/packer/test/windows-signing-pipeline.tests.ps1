BeforeAll {
    $templatePath = Join-Path $PSScriptRoot '../../../.pipelines/templates/.build-and-test-windows-vhds-template.yaml'
    $template = Get-Content -LiteralPath $templatePath -Raw
    $build = [regex]::Match($template, '(?ms)^      - pwsh: \|\r?\n(?<script>.*?)(?=^        name: buildANC)')
    if (-not $build.Success) {
        throw 'Could not find the Windows ANC build task.'
    }
    $script:buildScript = $build.Groups['script'].Value -replace '(?m)^ {10}', ''
    $match = [regex]::Match($template, '(?ms)^          script: \|\r?\n(?<script>.*?)(?=^        env:)')
    if (-not $match.Success) {
        throw 'Could not find the signing queue task.'
    }
    $script:queueScript = $match.Groups['script'].Value -replace '(?m)^ {12}', ''
    $ast = [System.Management.Automation.Language.Parser]::ParseInput($script:queueScript, [ref]$null, [ref]$null)
    $function = $ast.Find({ param($node)
        $node -is [System.Management.Automation.Language.FunctionDefinitionAst] -and $node.Name -eq 'Get-WindowsSigningPipelineSelection'
    }, $true)
    if (-not $function) {
        throw 'Could not find the signing selection function.'
    }
    Invoke-Expression $function.Extent.Text
}

Describe 'Get-WindowsSigningPipelineSelection' {
    It 'selects the correct signing definition for <Scenario>' -ForEach @(
        @{ Scenario = 'release builds'; Expected = 491013; Inputs = @{ AllowProductionSigning = $true; SourceBranch = 'refs/heads/windows/v20261110'; BuildReason = 'Manual' } }
        @{ Scenario = 'PRs targeting a release branch'; Expected = 491023; Inputs = @{ AllowProductionSigning = $true; SourceBranch = 'refs/heads/windows/v20261110'; BuildReason = 'PullRequest' } }
        @{ Scenario = 'the PR entry point on a release branch'; Expected = 491023; Inputs = @{ SourceBranch = 'refs/heads/windows/v20261110'; BuildReason = 'Manual' } }
        @{ Scenario = 'dry-run releases'; Expected = 491023; Inputs = @{ AllowProductionSigning = $true; DryRun = $true; SourceBranch = 'refs/heads/windows/v20261110' } }
        @{ Scenario = 'feature-branch testing'; Expected = 491023; Inputs = @{ AllowProductionSigning = $true; SourceBranch = 'refs/heads/aatim-sign-ps1' } }
        @{ Scenario = 'main builds'; Expected = 491013; Inputs = @{ AllowProductionSigning = $true; SourceBranch = 'refs/heads/main'; BuildReason = 'Manual' } }
        @{ Scenario = 'PR builds of main'; Expected = 491023; Inputs = @{ AllowProductionSigning = $true; SourceBranch = 'refs/heads/main'; BuildReason = 'PullRequest' } }
        @{ Scenario = 'dry-run main builds'; Expected = 491023; Inputs = @{ AllowProductionSigning = $true; DryRun = $true; SourceBranch = 'refs/heads/main' } }
        @{ Scenario = 'dev builds'; Expected = 491023; Inputs = @{ AllowProductionSigning = $true; SourceBranch = 'refs/heads/dev' } }
        @{ Scenario = 'manual builds of PR refs'; Expected = 491023; Inputs = @{ AllowProductionSigning = $true; SourceBranch = 'refs/pull/10206/merge' } }
        @{ Scenario = 'main tags'; Expected = 491023; Inputs = @{ AllowProductionSigning = $true; SourceBranch = 'refs/tags/main' } }
        @{ Scenario = 'differently cased main branches'; Expected = 491023; Inputs = @{ AllowProductionSigning = $true; SourceBranch = 'refs/heads/Main' } }
        @{ Scenario = 'main-prefixed feature branches'; Expected = 491023; Inputs = @{ AllowProductionSigning = $true; SourceBranch = 'refs/heads/main/feature' } }
        @{ Scenario = 'malformed release branch names'; Expected = 491023; Inputs = @{ AllowProductionSigning = $true; SourceBranch = 'refs/heads/windows/v20261110-extra' } }
    ) {
        if ($Inputs.AllowProductionSigning) {
            $Inputs.SigForProduction = $true
        }
        (Get-WindowsSigningPipelineSelection @Inputs).PipelineId | Should -Be $Expected
    }

    It 'uses test signing for a test-mode release even when its branch qualifies for production' {
        (Get-WindowsSigningPipelineSelection -AllowProductionSigning $true -SigForProduction $false -SourceBranch 'refs/heads/windows/v20261110').PipelineId |
            Should -Be 491023
    }
}

Describe 'Windows ANC build and signing' {
    BeforeEach {
        $script:originalEnvironment = @{}
        $values = @{
            SYSTEM_ACCESSTOKEN = 'test-token'
            SYSTEM_COLLECTIONURI = 'https://example.invalid/'
            SYSTEM_TEAMPROJECTID = 'test-project'
            AGENT_TEMPDIRECTORY = $TestDrive
            BUILD_BUILDID = '456'
            BUILD_SOURCEVERSION = 'test-commit'
            BUILD_SOURCEBRANCH = 'refs/heads/windows/v20261110'
            BUILD_REASON = 'Manual'
            CSE_FILE_NAME = 'custom-cse.zip'
            CUSTOM_BUILD_DATE = ''
            USE_RELEASE_DATE = 'True'
            RELEASE_DATE = '261110'
            ALLOW_PRODUCTION_SIGNING = 'True'
            SIG_FOR_PRODUCTION = 'True'
            DRY_RUN = 'False'
            ENVIRONMENT = 'test'
            GENERATE_PUBLISHING_INFO = 'False'
        }
        foreach ($name in $values.Keys) {
            $script:originalEnvironment[$name] = [Environment]::GetEnvironmentVariable($name)
            [Environment]::SetEnvironmentVariable($name, $values[$name])
        }
        Mock Invoke-RestMethod {
            $script:queuedBuild = $Body | ConvertFrom-Json
            [PSCustomObject]@{ id = 123; state = 'completed'; result = 'succeeded'; resources = @{ repositories = @{ agentbaker = @{ version = 'test-commit' } } }; _links = @{ web = @{ href = 'https://example.invalid/build/123' } } }
        }
    }

    AfterEach {
        foreach ($name in $script:originalEnvironment.Keys) {
            [Environment]::SetEnvironmentVariable($name, $script:originalEnvironment[$name])
        }
    }

    It 'queues <Mode> and emits matching definition/run IDs with the original commit and ZIP name' -ForEach @(
        @{ Mode = 'production'; Reason = 'Manual'; Production = 'True'; DryRun = 'False'; Expected = 491013; Explanation = 'This entrypoint allows production signing, SIG_FOR_PRODUCTION is true, this is not a dry run or pull request build, and the source branch is main or windows/vYYYYMMDD.' }
        @{ Mode = 'lowercase production variable'; Reason = 'Manual'; Production = 'true'; DryRun = 'False'; Expected = 491013; Explanation = 'This entrypoint allows production signing' }
        @{ Mode = 'test-mode release'; Reason = 'Manual'; Production = 'False'; DryRun = 'False'; Expected = 491023; Explanation = 'SIG_FOR_PRODUCTION is not true' }
        @{ Mode = 'missing production variable'; Reason = 'Manual'; Production = ''; DryRun = 'False'; Expected = 491023; Explanation = 'SIG_FOR_PRODUCTION is not true' }
        @{ Mode = 'unresolved production variable'; Reason = 'Manual'; Production = '$(SIG_FOR_PRODUCTION)'; DryRun = 'False'; Expected = 491023; Explanation = 'SIG_FOR_PRODUCTION is not true' }
        @{ Mode = 'explicit dry run'; Reason = 'Manual'; Production = 'True'; DryRun = 'True'; Expected = 491023; Explanation = 'This is a dry run.' }
        @{ Mode = 'PR'; Reason = 'PullRequest'; Production = 'True'; DryRun = 'False'; Expected = 491023; Explanation = 'This is a pull request build.' }
    ) {
        $env:BUILD_REASON = $Reason
        $env:SIG_FOR_PRODUCTION = $Production
        $env:DRY_RUN = $DryRun
        $output = Invoke-Expression $script:queueScript 6>&1 | Out-String

        Should -Invoke Invoke-RestMethod -Times 1 -Exactly -ParameterFilter {
            $Method -eq 'Post' -and $Uri -eq "https://example.invalid/test-project/_apis/pipelines/$Expected/runs?api-version=7.1"
        }
        $script:queuedBuild.resources.repositories.agentbaker.version | Should -Be 'test-commit'
        $script:queuedBuild.resources.repositories.agentbaker.refName | Should -Be $env:BUILD_SOURCEBRANCH
        $script:queuedBuild.resources.repositories.PSObject.Properties.Name | Should -Not -Contain 'self'
        $script:queuedBuild.templateParameters.cseFileName | Should -Be 'custom-cse.zip'
        $script:queuedBuild.templateParameters.ancBuildId | Should -Be '456'
        $output | Should -Match "variable=SIGNING_PIPELINE_ID;isOutput=true\]$Expected"
        $output | Should -Match 'variable=SIGNING_BUILD_ID;isOutput=true\]123'
        $summaryPath = Join-Path $TestDrive 'windows-powershell-signing.md'
        $summary = Get-Content -LiteralPath $summaryPath -Raw
        $summary | Should -Match "\[PowerShell signing run 123 \(pipeline $Expected\)\]\(https://example.invalid/test-project/_build/results\?buildId=123\)"
        $expectedMode = if ($Expected -eq 491013) { 'Prod' } else { 'Test' }
        $summary | Should -Match ([regex]::Escape("**Signing mode:** $expectedMode"))
        $summary | Should -Match ([regex]::Escape("**Reason:** $Explanation"))
        $summary | Should -Match ([regex]::Escape("**Source:** ``$($env:BUILD_SOURCEBRANCH)``"))
        $output | Should -Match ([regex]::Escape("##vso[task.addattachment type=Distributedtask.Core.Summary;name=Windows PowerShell signing;]$summaryPath"))
    }

    It 'uses the same <Source> date for ANC and all VHDs' -ForEach @(
        @{ Source = 'release'; Custom = ''; UseRelease = 'True'; Date = '261110'; Version = '202611.10.0' }
        @{ Source = 'custom'; Custom = '270102'; UseRelease = 'False'; Date = '270102'; Version = '202701.02.0' }
    ) {
        $env:USE_RELEASE_DATE = $UseRelease
        $env:CUSTOM_BUILD_DATE = $Custom
        function make { "make $args"; $script:LASTEXITCODE = 0 }
        function go { '{"Settings":[{"Key":"microsoft_systemcrypto","Value":"1"}]}' }
        $output = Invoke-Expression $script:buildScript 6>&1 | Out-String
        $output | Should -Match ([regex]::Escape("make -f packer.mk build-windows-aks-node-controller IMAGE_VERSION=$Version"))
        $output | Should -Match "variable=BUILD_DATE;isOutput=true\]$Date"
    }

    It 'stops before publication if the compiler fails' {
        function make { $script:LASTEXITCODE = 7 }
        { Invoke-Expression $script:buildScript } | Should -Throw '*build failed with exit code 7*'
    }

    It 'rejects a Windows binary without Microsoft Go system crypto' {
        function make { $script:LASTEXITCODE = 0 }
        function go { '{"Settings":[{"Key":"GOOS","Value":"windows"}]}' }
        { Invoke-Expression $script:buildScript } | Should -Throw '*Microsoft Go system crypto*'
    }

    It 'rejects an invalid build date before queueing signing' {
        $env:RELEASE_DATE = '20261110'
        { Invoke-Expression $script:buildScript } | Should -Throw '*YYMMDD*'
    }

    It 'does not queue a scripts-only signing run when the build ID is missing' {
        $env:BUILD_BUILDID = ''
        { Invoke-Expression $script:queueScript } | Should -Throw '*build ID is required*'
        Should -Invoke Invoke-RestMethod -Times 0 -Exactly
    }

    It 'uses test signing for dev even when TME publishing is enabled' {
        $env:BUILD_SOURCEBRANCH = 'refs/heads/dev'
        $env:ENVIRONMENT = 'tme'
        $env:GENERATE_PUBLISHING_INFO = 'True'

        $output = Invoke-Expression $script:queueScript 6>&1 | Out-String

        Should -Invoke Invoke-RestMethod -Times 1 -Exactly -ParameterFilter {
            $Method -eq 'Post' -and $Uri -eq 'https://example.invalid/test-project/_apis/pipelines/491023/runs?api-version=7.1'
        }
        $output | Should -Match 'variable=SIGNING_PIPELINE_ID;isOutput=true\]491023'
        $summary = Get-Content -LiteralPath (Join-Path $TestDrive 'windows-powershell-signing.md') -Raw
        $summary | Should -Match ([regex]::Escape('**Signing mode:** Test'))
        $summary | Should -Match ([regex]::Escape('**Reason:** The source ref is not main or windows/vYYYYMMDD'))
    }

    It 'explains all applicable reasons for selecting test signing' {
        $env:ALLOW_PRODUCTION_SIGNING = 'False'
        $env:SIG_FOR_PRODUCTION = 'False'
        $env:DRY_RUN = 'True'
        $env:BUILD_REASON = 'PullRequest'
        $env:BUILD_SOURCEBRANCH = 'refs/pull/10206/merge'

        $null = Invoke-Expression $script:queueScript 6>&1

        $summary = Get-Content -LiteralPath (Join-Path $TestDrive 'windows-powershell-signing.md') -Raw
        $summary | Should -Match ([regex]::Escape('**Signing mode:** Test'))
        $summary | Should -Match 'This entrypoint does not allow production signing'
        $summary | Should -Match 'SIG_FOR_PRODUCTION is not true'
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
            $summary | Should -Match ([regex]::Escape('**Reason:** This entrypoint allows production signing'))
            [PSCustomObject]@{ id = 123; state = 'completed'; result = 'succeeded'; resources = @{ repositories = @{ agentbaker = @{ version = 'test-commit' } } } }
        } -ParameterFilter { $Method -eq 'Get' }

        $output = Invoke-Expression $script:queueScript 6>&1 | Out-String

        Should -Invoke Invoke-RestMethod -Times 1 -Exactly -ParameterFilter {
            $Method -eq 'Get' -and $Uri -eq 'https://example.invalid/test-project/_apis/pipelines/491013/runs/123?api-version=7.1'
        }
        $output | Should -Match 'variable=SIGNING_BUILD_ID;isOutput=true\]123'
    }

    It 'rejects a successful signing run with a different or missing AgentBaker commit' -ForEach @(
        @{ Version = 'wrong-commit' }
        @{ Version = $null }
    ) {
        $script:returnedVersion = $Version
        Mock Invoke-RestMethod {
            [PSCustomObject]@{ id = 123; state = 'completed'; result = 'succeeded'; resources = @{ repositories = @{ agentbaker = @{ version = $script:returnedVersion } } } }
        }

        { Invoke-Expression $script:queueScript } | Should -Throw '*did not use AgentBaker commit*'
    }

    It 'rejects a completed run with result <Result>' -ForEach @(
        @{ Result = 'failed' }
        @{ Result = 'canceled' }
    ) {
        $script:returnedResult = $Result
        Mock Invoke-RestMethod {
            [PSCustomObject]@{ id = 123; state = 'completed'; result = $script:returnedResult }
        }

        { Invoke-Expression $script:queueScript } | Should -Throw "*finished with result: $Result*"
        Get-Content -LiteralPath (Join-Path $TestDrive 'windows-powershell-signing.md') -Raw | Should -Match 'buildId=123'
    }

    It 'rejects a queue response without a run ID' {
        Mock Invoke-RestMethod { [PSCustomObject]@{} }

        { Invoke-Expression $script:queueScript } | Should -Throw '*did not return a build ID*'
    }

    It 'does not queue signing when <Field> is missing' -ForEach @(
        @{ Field = 'BUILD_SOURCEBRANCH' }
        @{ Field = 'BUILD_SOURCEVERSION' }
    ) {
        [Environment]::SetEnvironmentVariable($Field, '')

        { Invoke-Expression $script:queueScript } | Should -Throw '*source branch and commit are required*'
        Should -Invoke Invoke-RestMethod -Times 0 -Exactly
    }
}
