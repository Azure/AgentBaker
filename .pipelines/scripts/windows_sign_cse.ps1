$ErrorActionPreference = 'Stop'

if ([string]::IsNullOrWhiteSpace($env:SYSTEM_ACCESSTOKEN)) {
    throw 'System.AccessToken is required to queue the signing pipeline.'
}
if ([string]::IsNullOrWhiteSpace($env:BUILD_SOURCEBRANCH) -or [string]::IsNullOrWhiteSpace($env:BUILD_SOURCEVERSION)) {
    throw 'AgentBaker source branch and commit are required to queue signing.'
}

$isReleaseBranch = $env:BUILD_SOURCEBRANCH -cmatch '\Arefs/heads/windows/v[0-9]{8}\z'
$isReleasePipeline = if ($env:IS_RELEASE_PIPELINE) { $env:IS_RELEASE_PIPELINE -eq 'True' } else { $isReleaseBranch }
$isTmeCandidate = $env:ENVIRONMENT -eq 'tme' -and $env:GENERATE_PUBLISHING_INFO -eq 'True'
$testReasons = @(
    if ($env:SIGNING_MODE -ne 'production') { 'SIGNING_MODE is not production.' }
    if ($env:DRY_RUN -ne 'False') { 'This is a dry run.' }
    if ($env:BUILD_REASON -eq 'PullRequest') { 'This is a pull request build.' }
)
if (-not $testReasons.Count -and $isReleasePipeline -and -not $isReleaseBranch -and $env:BUILD_SOURCEBRANCH -clike 'refs/heads/*') {
    throw 'Please use a branch with the format windows/vYYYYMMDD for a release pipeline.'
}
if (-not $isReleaseBranch -and $env:BUILD_SOURCEBRANCH -cne 'refs/heads/main') {
    $testReasons += 'The source ref is not main or windows/vYYYYMMDD (exactly eight digits).'
}

if ($testReasons.Count) {
    $signingPipelineId = 491023
    $mode = 'Test'
    $reason = $testReasons -join ' '
    $dryRun = $true
    $sigForProduction = $false
}
else {
    $signingPipelineId = 491013
    $mode = 'Prod'
    $reason = 'Production signing requested on main or windows/vYYYYMMDD for a non-PR, non-dry-run build.'
    # TME exports the VHD but needs the builder gallery image for E2E.
    $sigForProduction = $isReleasePipeline -and -not $isTmeCandidate
    $dryRun = -not ($sigForProduction -or $isTmeCandidate)
}

Write-Host "Selected $mode signing pipeline $signingPipelineId for $($env:BUILD_SOURCEBRANCH). $reason"
$headers = @{ Authorization = "Bearer $env:SYSTEM_ACCESSTOKEN" }
$runsUri = "$($env:SYSTEM_COLLECTIONURI)$($env:SYSTEM_TEAMPROJECTID)/_apis/pipelines/$signingPipelineId/runs"
$body = @{
    resources = @{
        repositories = @{
            agentbaker = @{
                refName = $env:BUILD_SOURCEBRANCH
                version = $env:BUILD_SOURCEVERSION
            }
        }
    }
    templateParameters = @{ cseFileName = $env:CSE_FILE_NAME }
} | ConvertTo-Json -Depth 5
$build = Invoke-RestMethod -Method Post -Uri "${runsUri}?api-version=7.1" -Headers $headers -ContentType 'application/json' -Body $body -TimeoutSec 60
if (-not $build.id) {
    throw 'Queueing the signing pipeline did not return a build ID.'
}
$buildId = $build.id
Write-Host "Signing pipeline run: $($build._links.web.href) (ID: $buildId)"
$signingRunUrl = "$($env:SYSTEM_COLLECTIONURI)$($env:SYSTEM_TEAMPROJECTID)/_build/results?buildId=$buildId"
$summaryPath = Join-Path $env:AGENT_TEMPDIRECTORY 'windows-powershell-signing.md'
@(
    "**Signing mode:** $mode"
    ''
    "**Reason:** $reason"
    ''
    "**Source:** ``$($env:BUILD_SOURCEBRANCH)``"
    ''
    "[PowerShell signing run $buildId (pipeline $signingPipelineId)]($signingRunUrl)"
) | Set-Content -LiteralPath $summaryPath -Encoding utf8 -ErrorAction Stop
Write-Host "##vso[task.addattachment type=Distributedtask.Core.Summary;name=Windows PowerShell signing;]$summaryPath"
while ($build.state -ne 'completed') {
    Write-Host "Signing pipeline run $buildId state: $($build.state)"
    Start-Sleep -Seconds 15
    $build = Invoke-RestMethod -Method Get -Uri "${runsUri}/${buildId}?api-version=7.1" -Headers $headers -TimeoutSec 60
}
if ($build.result -ne 'succeeded') {
    throw "Signing pipeline run $buildId finished with result: $($build.result)"
}
if ($build.resources.repositories.agentbaker.version -ne $env:BUILD_SOURCEVERSION) {
    throw "Signing pipeline run $buildId did not use AgentBaker commit $($env:BUILD_SOURCEVERSION)."
}
Write-Host "Signing pipeline run $buildId succeeded."
Write-Host "##vso[task.setvariable variable=SIGNING_PIPELINE_ID;isOutput=true]$signingPipelineId"
Write-Host "##vso[task.setvariable variable=SIGNING_BUILD_ID;isOutput=true]$buildId"
Write-Host "##vso[task.setvariable variable=DRY_RUN;isOutput=true]$dryRun"
Write-Host "##vso[task.setvariable variable=SIG_FOR_PRODUCTION;isOutput=true]$sigForProduction"
