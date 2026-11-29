param (
    [Parameter(Mandatory = $true)]
    [string]$ArtifactDirectory,
    [Parameter(Mandatory = $true)]
    [string]$CsePackageFileName
)

function Test-WindowsPowerShellArtifactSignature {
    param (
        [Parameter(Mandatory = $true)]
        [string]$ArtifactDirectory,
        [Parameter(Mandatory = $true)]
        [string]$CsePackageFileName
    )

    if ($CsePackageFileName -match '[\\/]' -or
        -not $CsePackageFileName.EndsWith('.zip', [StringComparison]::OrdinalIgnoreCase)) {
        throw "Expected a CSE ZIP filename, got '$CsePackageFileName'."
    }

    $packagePath = Join-Path $ArtifactDirectory $CsePackageFileName
    if (-not (Test-Path -LiteralPath $packagePath -PathType Leaf)) {
        throw "Missing CSE ZIP for PowerShell signature validation: $packagePath"
    }
    $signedScriptsDirectory = Join-Path $ArtifactDirectory 'signed-powershell-scripts'
    if (-not (Test-Path -LiteralPath $signedScriptsDirectory -PathType Container)) {
        throw "Missing signed PowerShell scripts directory: $signedScriptsDirectory"
    }

    $extractDirectory = Join-Path ([IO.Path]::GetTempPath()) "aks-powershell-signatures-$([Guid]::NewGuid())"
    New-Item -ItemType Directory -Path $extractDirectory -ErrorAction Stop | Out-Null
    try {
        Expand-Archive -LiteralPath $packagePath -DestinationPath $extractDirectory -ErrorAction Stop
        $scriptPaths = @()
        foreach ($directory in @($signedScriptsDirectory, $extractDirectory)) {
            $scripts = @(Get-ChildItem -LiteralPath $directory -Recurse -File -ErrorAction Stop |
                Where-Object Extension -In @('.ps1', '.psm1'))
            foreach ($extension in @('.ps1', '.psm1')) {
                if (@($scripts | Where-Object Extension -EQ $extension).Count -eq 0) {
                    throw "No $extension files found in $directory."
                }
            }
            $scriptPaths += $scripts.FullName
        }

        $invalidFiles = @()
        foreach ($path in $scriptPaths) {
            $signature = Get-AuthenticodeSignature -LiteralPath $path -ErrorAction Stop
            if ($signature.Status -ne 'Valid') {
                $invalidFiles += "$path ($($signature.Status): $($signature.StatusMessage))"
            }
        }
        if ($invalidFiles.Count -ne 0) {
            throw "PowerShell signature validation failed: $($invalidFiles -join ', ')"
        }
        Write-Host "Validated signatures on $($scriptPaths.Count) downloaded PowerShell scripts and modules."
    }
    finally {
        Remove-Item -LiteralPath $extractDirectory -Recurse -Force -ErrorAction Stop
    }
}

Test-WindowsPowerShellArtifactSignature -ArtifactDirectory $ArtifactDirectory -CsePackageFileName $CsePackageFileName
