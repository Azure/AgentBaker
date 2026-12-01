$ErrorActionPreference = 'Stop'

function Get-WindowsPISBinaryHashes {
    param([string]$KubeDir = 'C:\k', [string]$ContainerdDir = "$env:ProgramFiles\containerd")

    $paths = @{
        'kubelet.exe' = Join-Path $KubeDir 'kubelet.exe'
        'kubectl.exe' = Join-Path $KubeDir 'kubectl.exe'
        'containerd.exe' = Join-Path $ContainerdDir 'containerd.exe'
        'containerd-shim-runhcs-v1.exe' = Join-Path $ContainerdDir 'containerd-shim-runhcs-v1.exe'
    }
    $hashes = @{}
    foreach ($name in $paths.Keys) {
        $hashes[$name] = (Get-FileHash -LiteralPath $paths[$name] -Algorithm SHA256 -ErrorAction Stop).Hash
    }
    return $hashes
}

function Assert-WindowsPISBinaryHashes {
    param([pscustomobject]$Expected, [hashtable]$Actual)

    foreach ($name in $Actual.Keys) {
        if ($Expected.$name -ne $Actual[$name]) {
            throw "PIS binary $name changed: expected SHA256 $($Expected.$name), got $($Actual[$name])"
        }
    }
}

function Get-WindowsPISCachedPackage {
    param([string]$Directory, [string]$Filter)

    $packages = @(Get-ChildItem -LiteralPath $Directory -Filter $Filter -File -ErrorAction Stop)
    if ($packages.Count -ne 1) {
        throw "Expected exactly one cached $Directory\$Filter; found $($packages.Count). Use a Windows VHD built with this branch's components.json."
    }
    return $packages[0].FullName
}

function Install-WindowsPISBinaries {
    param([string]$KubeletVersion, [string]$BaseKubeletVersion, [string]$ContainerdArchive)

    if (!(Test-Path 'C:\AzureData\base_prep.complete') -or (Test-Path 'C:\AzureData\provision.complete')) {
        throw 'PIS binary customization must run after BasePrep and before NodePrep'
    }
    if (Get-Process -Name kubelet -ErrorAction SilentlyContinue) {
        throw 'kubelet must not be running during the PIS bake'
    }
    $bakeLog = Get-Content 'C:\AzureData\CustomDataSetupScript.log' -Raw
    if (!$bakeLog.Contains('Installing containerd from cached DALEC packages')) {
        throw 'BasePrep must install the cached DALEC runtime before customer customization; use a Windows VHD built with this branch'
    }
    $baseVersion = & C:\k\kubelet.exe --version
    if ($LASTEXITCODE -ne 0 -or $baseVersion.Trim() -ne "Kubernetes v$BaseKubeletVersion") {
        throw "BasePrep installed unexpected kubelet: $baseVersion (expected $BaseKubeletVersion)"
    }
    $before = Get-WindowsPISBinaryHashes
    $kubernetes = Get-WindowsPISCachedPackage 'C:\akse-cache\win-k8s' "v$KubeletVersion-1int.zip"
    $containerd = Get-WindowsPISCachedPackage 'C:\akse-cache\containerd' $ContainerdArchive
    $staging = Join-Path $env:TEMP ("pis-binaries-" + [guid]::NewGuid().ToString('N'))
    $runtime = "$env:ProgramFiles\containerd"
    try {
        Expand-Archive -LiteralPath $kubernetes -DestinationPath "$staging\kubernetes"
        New-Item -ItemType Directory -Path "$staging\runtime" -Force | Out-Null
        & tar -xzf $containerd -C "$staging\runtime"
        if ($LASTEXITCODE -ne 0) { throw "Could not extract cached containerd package $containerd" }
        # Validate all required payloads before stopping the running daemon.
        $null = Get-WindowsPISBinaryHashes -KubeDir "$staging\kubernetes\k" -ContainerdDir "$staging\runtime\bin"
        Stop-Service containerd -ErrorAction Stop
        try {
            Copy-Item "$staging\kubernetes\k\kubelet.exe", "$staging\kubernetes\k\kubectl.exe" 'C:\k' -Force
            Copy-Item "$staging\runtime\bin\*.exe" $runtime -Force
        } finally {
            $service = Start-Service containerd -PassThru -ErrorAction Stop
            $service.WaitForStatus('Running', [TimeSpan]::FromSeconds(60))
        }
        $version = & C:\k\kubelet.exe --version
        if ($LASTEXITCODE -ne 0 -or $version.Trim() -ne "Kubernetes v$KubeletVersion") {
            throw "PIS customization installed unexpected kubelet: $version (expected $KubeletVersion)"
        }
        $containerdVersion = & "$runtime\containerd.exe" --version
        if ($LASTEXITCODE -ne 0) { throw 'Customized containerd could not report its version' }
        $after = Get-WindowsPISBinaryHashes
        foreach ($name in $before.Keys) {
            if ($before[$name] -eq $after[$name]) {
                throw "PIS customization did not change $name; the test requires different bake and customer binaries"
            }
        }
        $manifest = [ordered]@{
            BaseKubeletVersion = $baseVersion.Trim()
            KubeletVersion = $version.Trim()
            ContainerdVersion = $containerdVersion.Trim()
            ContainerdArchive = $ContainerdArchive
            Before = $before
            Hashes = $after
        } | ConvertTo-Json -Depth 4
        $manifest | Set-Content 'C:\AzureData\pis-binaries.json' -Encoding UTF8
        Write-Output $manifest
    } finally {
        if (Test-Path -LiteralPath $staging) {
            Remove-Item -LiteralPath $staging -Recurse -Force
        }
    }
}

function Test-WindowsPISBinaries {
    if (!(Test-Path 'C:\AzureData\provision.complete')) {
        throw 'NodePrep did not complete'
    }
    $log = Get-Content 'C:\AzureData\CustomDataSetupScript.log' -Raw
    if (!$log.Contains('Skipping basePrep - base_prep.complete file exists')) {
        throw 'The provisioned node did not report skipping BasePrep'
    }
    $manifest = Get-Content 'C:\AzureData\pis-binaries.json' -Raw | ConvertFrom-Json
    Assert-WindowsPISBinaryHashes -Expected $manifest.Hashes -Actual (Get-WindowsPISBinaryHashes)
    Write-Output ($manifest | ConvertTo-Json -Depth 4)
}
