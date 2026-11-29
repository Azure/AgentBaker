BeforeAll {
    $templatePath = Join-Path $PSScriptRoot '../../../.pipelines/templates/.build-and-test-windows-vhds-template.yaml'
    $template = Get-Content -LiteralPath $templatePath -Raw
    $match = [regex]::Match($template, '(?ms)^          script: \|\r?\n(?<script>.*?)(?=^        env:)')
    if (-not $match.Success) {
        throw 'Could not find the signing queue task.'
    }
    $script:queueScript = $match.Groups['script'].Value -replace '(?m)^ {12}', ''
    $ast = [System.Management.Automation.Language.Parser]::ParseInput($script:queueScript, [ref]$null, [ref]$null)
    $function = $ast.Find({ param($node)
        $node -is [System.Management.Automation.Language.FunctionDefinitionAst] -and $node.Name -eq 'Get-WindowsSigningPipelineId'
    }, $true)
    if (-not $function) {
        throw 'Could not find the signing selection function.'
    }
    Invoke-Expression $function.Extent.Text
}

Describe 'Get-WindowsSigningPipelineId' {
    It 'selects the correct signing definition for <Scenario>' -ForEach @(
        @{ Scenario = 'release builds'; Expected = 491013; Inputs = @{ AllowProductionSigning = $true; SourceBranch = 'refs/heads/windows/v20261110'; BuildReason = 'Manual' } }
        @{ Scenario = 'PRs targeting a release branch'; Expected = 491023; Inputs = @{ AllowProductionSigning = $true; SourceBranch = 'refs/heads/windows/v20261110'; BuildReason = 'PullRequest' } }
        @{ Scenario = 'the PR entry point on a release branch'; Expected = 491023; Inputs = @{ SourceBranch = 'refs/heads/windows/v20261110'; BuildReason = 'Manual' } }
        @{ Scenario = 'dry-run releases'; Expected = 491023; Inputs = @{ AllowProductionSigning = $true; DryRun = $true; SourceBranch = 'refs/heads/windows/v20261110' } }
        @{ Scenario = 'feature-branch testing'; Expected = 491023; Inputs = @{ AllowProductionSigning = $true; SourceBranch = 'refs/heads/aatim-sign-ps1' } }
        @{ Scenario = 'TME release candidates'; Expected = 491013; Inputs = @{ AllowProductionSigning = $true; SourceBranch = 'refs/heads/dev'; Environment = 'tme'; GeneratePublishingInfo = $true } }
        @{ Scenario = 'TME testing without publishing info'; Expected = 491023; Inputs = @{ AllowProductionSigning = $true; SourceBranch = 'refs/heads/dev'; Environment = 'tme' } }
        @{ Scenario = 'publishing flags outside TME'; Expected = 491023; Inputs = @{ AllowProductionSigning = $true; SourceBranch = 'refs/heads/dev'; Environment = 'test'; GeneratePublishingInfo = $true } }
        @{ Scenario = 'manual builds of PR refs'; Expected = 491023; Inputs = @{ AllowProductionSigning = $true; SourceBranch = 'refs/pull/10206/merge'; Environment = 'tme'; GeneratePublishingInfo = $true } }
        @{ Scenario = 'malformed release branch names'; Expected = 491023; Inputs = @{ AllowProductionSigning = $true; SourceBranch = 'refs/heads/windows/v20261110-extra' } }
    ) {
        if ($Inputs.AllowProductionSigning) {
            $Inputs.SigForProduction = $true
        }
        Get-WindowsSigningPipelineId @Inputs | Should -Be $Expected
    }

    It 'uses test signing for a test-mode release even when its branch and publishing flags qualify for production' {
        Get-WindowsSigningPipelineId -AllowProductionSigning $true -SigForProduction $false -SourceBranch 'refs/heads/windows/v20261110' -Environment 'tme' -GeneratePublishingInfo $true |
            Should -Be 491023
    }
}

Describe 'Signing queue artifact outputs' {
    BeforeEach {
        $script:originalEnvironment = @{}
        $values = @{
            SYSTEM_ACCESSTOKEN = 'test-token'
            SYSTEM_COLLECTIONURI = 'https://example.invalid/'
            SYSTEM_TEAMPROJECTID = 'test-project'
            BUILD_SOURCEVERSION = 'test-commit'
            BUILD_SOURCEBRANCH = 'refs/heads/windows/v20261110'
            BUILD_REASON = 'Manual'
            CSE_FILE_NAME = 'custom-cse.zip'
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
            [PSCustomObject]@{ id = 123; status = 'completed'; result = 'succeeded'; _links = @{ web = @{ href = 'https://example.invalid/build/123' } } }
        }
    }

    AfterEach {
        foreach ($name in $script:originalEnvironment.Keys) {
            [Environment]::SetEnvironmentVariable($name, $script:originalEnvironment[$name])
        }
    }

    It 'queues <Mode> and emits matching definition/run IDs with the original commit and ZIP name' -ForEach @(
        @{ Mode = 'production'; Reason = 'Manual'; Production = 'True'; Expected = 491013 }
        @{ Mode = 'test-mode release'; Reason = 'Manual'; Production = 'False'; Expected = 491023 }
        @{ Mode = 'PR'; Reason = 'PullRequest'; Production = 'True'; Expected = 491023 }
    ) {
        $env:BUILD_REASON = $Reason
        $env:SIG_FOR_PRODUCTION = $Production
        $output = Invoke-Expression $script:queueScript 6>&1 | Out-String

        $script:queuedBuild.definition.id | Should -Be $Expected
        $script:queuedBuild.sourceVersion | Should -Be 'test-commit'
        $script:queuedBuild.templateParameters.cseFileName | Should -Be 'custom-cse.zip'
        $output | Should -Match "variable=SIGNING_PIPELINE_ID;isOutput=true\]$Expected"
        $output | Should -Match 'variable=SIGNING_BUILD_ID;isOutput=true\]123'
    }
}
