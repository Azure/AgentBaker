<#
    .SYNOPSIS
        verify the content of Windows image built
    .DESCRIPTION
        This script is used to verify the content of Windows image built
#>

param (
    $windowsSKU,
    $skipValidateReofferUpdate,
    $validatecontainerBaseImageFromUrl = $false,
    [string]$csePackageFileName = 'aks-windows-cse-scripts-current.zip',
    [string]$signingPipelineId
)

# On a rare occasion, these functions aren't imported properly. So let's pre-define them.
filter Timestamp { "$(Get-Date -Format o): $_" }
function Write-Log ($message) {
    $message | Timestamp | Tee-Object -FilePath $LogPath -Append | Write-Host
}


# We use parameters for test script so we set environment variables before importing c:\k\windows-vhd-configuration.ps1 to reuse it
$env:WindowsSKU = $windowsSKU

. c:\k\windows-vhd-configuration.ps1
. c:\k\containerd_helpers.ps1

function Write-ErrorWithTimestamp($Message) {
    $msg = $message | Timestamp
    Write-Error $msg
}

function Write-OutputWithTimestamp($Message) {
    $msg = $message | Timestamp
    Write-Output $msg
}

# $SkipSignatureCheckForBinaries is defined in windows-vhd-configuration.ps1 (dot-sourced above)
# so it is shared with windows-files-check.ps1's Test-ValidateSinglePackageSignature.

# We do not create static public IP for test VM but we need the public IP
# when we want to check some issues in infra. Let me use this solution to
# get it. We can create a static public IP when creating test VM if this
# does not work
$testVMPublicIPAddress = $( curl.exe -s -4 icanhazip.com )
Write-OutputWithTimestamp "Public IP address of the Test VM is $testVMPublicIPAddress"

function Start-Job-To-Expected-State {
    [CmdletBinding()]
    Param(
        [Parameter(Position = 0, Mandatory = $true)]
        [string]$JobName,

        [Parameter(Position = 1, Mandatory = $true)]
        [scriptblock]$ScriptBlock,

        [Parameter(Position = 2, Mandatory = $false)]
        [string]$ExpectedState = 'Running',

        [Parameter(Position = 3, Mandatory = $false)]
        [int]$MaxRetryCount = 10,

        [Parameter(Position = 4, Mandatory = $false)]
        [int]$DelaySecond = 10
    )

    Begin {
        $cnt = 0
    }

    Process {
        Write-OutputWithTimestamp "Starting Job $JobName"
        Start-Job -Name $JobName -ScriptBlock $ScriptBlock

        do {
            Start-Sleep $DelaySecond
            $job = (Get-Job -Name $JobName)
            if ($job -and ($job.State -Match $ExpectedState)) {
                return
            }
            $cnt++
        } while ($cnt -lt $MaxRetryCount)

        Write-ErrorWithTimestamp "Cannot start $JobName"
        exit 1
    }
}

function Log-VHDFreeSize {
    Write-Log "Get Disk info"
    $disksInfo = Get-CimInstance -ClassName Win32_LogicalDisk
    foreach ($disk in $disksInfo) {
        if ($disk.DeviceID -eq "C:") {
            if ($disk.FreeSpace -lt $global:lowestFreeSpace) {
                Write-Log "Disk C: Free space $( $disk.FreeSpace ) is less than $( $global:lowestFreeSpace )"
            }
            break
        }

        # the break above means we'll only print this where there is no error.
        Write-Log "Disk $( $disk.DeviceID ) has free space $( $disk.FreeSpace )"
    }
}

function DownloadFileWithRetry {
    param (
        $URL,
        $Dest,
        $retryCount = 5,
        $retryDelay = 0,
        [Switch]$redactUrl = $false
    )
    Write-OutputWithTimestamp "Downloading file $URL"
    curl.exe -s -f --retry $retryCount --retry-delay $retryDelay -L $URL -o $Dest
    $curlExitCode = $LASTEXITCODE
    if ($curlExitCode) {
        $logURL = $URL
        if ($redactUrl) {
            $logURL = $logURL.Split("?")[0]
        }
        Log-VHDFreeSize
        curl.exe --version
        if ("$curlExitCode" -eq "23") {
            throw "Curl exited with '$curlExitCode' while attemping to download '$logURL' to '$Dest'. This often means VHD out of space."
        }
        throw "Curl exited with '$curlExitCode' while attemping to download '$logURL' to '$Dest'"
    }
}

function Test-PowerShellScriptSignatures {
    param (
        [Parameter(Mandatory = $true)]
        [string]$PackagePath,
        [Parameter(Mandatory = $true)]
        [ValidateSet('491013', '491023')]
        [string]$SigningPipelineId,
        [string[]]$ScriptDirectories = @('c:\k', $global:aksToolsDir)
    )

    $ErrorActionPreference = 'Stop'
    if (-not (Test-Path -LiteralPath $PackagePath -PathType Leaf)) {
        throw "Missing cached CSE ZIP for PowerShell signature check: $PackagePath"
    }

    $extractDirectory = Join-Path ([IO.Path]::GetTempPath()) "aks-script-signatures-$([Guid]::NewGuid())"
    New-Item -ItemType Directory -Path $extractDirectory | Out-Null
    try {
        Expand-Archive -LiteralPath $PackagePath -DestinationPath $extractDirectory
        $scripts = @(Get-ChildItem -Path $extractDirectory -Recurse -File -Force -Include *.ps1, *.psm1)
        foreach ($extension in @('.ps1', '.psm1')) {
            if ($extension -notin $scripts.Extension) {
                throw "No $extension files found in cached CSE ZIP: $PackagePath"
            }
        }
        $scripts += Get-ChildItem -Path $ScriptDirectories -Recurse -File -Force -Include *.ps1, *.psm1

        foreach ($path in $scripts.FullName) {
            $signature = Get-AuthenticodeSignature -LiteralPath $path
            # Test signing certificates need not be trusted on the VHD.
            if (-not $signature.SignerCertificate) {
                throw "Missing Authenticode signature on PowerShell script: $path"
            }
            if ($SigningPipelineId -eq '491013' -and $signature.Status -ne 'Valid') {
                throw "Invalid production Authenticode signature on ${path}: $($signature.Status) - $($signature.StatusMessage)"
            }
        }
        if ($SigningPipelineId -eq '491013') {
            Write-OutputWithTimestamp "Validated production signatures on $($scripts.Count) PowerShell scripts and modules."
        }
        else {
            Write-OutputWithTimestamp "Signatures are present on $($scripts.Count) PowerShell scripts and modules; test signature validity was not checked."
        }
    }
    finally {
        Remove-Item -LiteralPath $extractDirectory -Recurse -Force
    }
}

function Test-FilesToCacheOnVHD {
    $invalidFiles = @()
    $missingPaths = @()
    foreach ($dir in $map.Keys) {
        $fakeDir = $dir
        if ( $dir.StartsWith("c:\akse-cache\win-k8s")) {
            $dir = "c:\akse-cache\win-k8s\"
        }
        if (!(Test-Path $dir)) {
            Write-ErrorWithTimestamp "Directory $dir does not exist"
            $missingPaths = $missingPaths + $dir
            continue
        }

        foreach ($URL in $map[$fakeDir]) {
            $fileName = [IO.Path]::GetFileName($URL)
            $dest = [IO.Path]::Combine($dir, $fileName)

            if (![System.IO.File]::Exists($dest)) {
                Write-ErrorWithTimestamp "File $dest does not exist"
                $invalidFiles = $invalidFiles + $dest
                continue
            }

            if ($global:azCopyUrls -and $global:azCopyUrls.ContainsKey($URL)) {
                # This URL is only reachable via AzCopy with the build VM's managed identity - this
                # test VM isn't guaranteed to have that identity, so anonymous curl re-download for
                # hash comparison would fail here regardless of whether the cached file is correct.
                # Existence was already confirmed above; that's as far as we can validate here.
                Write-OutputWithTimestamp "Skipping remote hash comparison for $dest - source URL requires AzCopy/MSI auth"
                continue
            }

            $fileName = [IO.Path]::GetFileName($URL.Split("?")[0])
            $tmpDest = [IO.Path]::Combine([System.IO.Path]::GetTempPath(), $fileName)
            DownloadFileWithRetry -URL $URL -Dest $tmpDest -redactUrl
            $remoteFileHash = (Get-FileHash  -Algorithm SHA256 -Path $tmpDest).Hash.Trim()
            $localFileHash = (Get-FileHash  -Algorithm SHA256 -Path $dest).Hash.Trim()
            Remove-Item -Path $tmpDest

            # We have to ignore them since sizes on disk are same but the sizes are different. We are investigating this issue
            $excludeHashComparisionListInGlobal = @()
            if ($localFileHash -ne $remoteFileHash) {
                $isIgnore = $False
                foreach ($excludePackage in $excludeHashComparisionListInGlobal) {
                    if ( $URL.Contains($excludePackage)) {
                        $isIgnore = $true
                        break
                    }
                }
                if (-not $isIgnore) {
                    $logURL = $URL.Split("?")[0].Trim()
                    Write-ErrorWithTimestamp "$dest <--> $tmpDest : Local file hash is $localFileHash but remote file hash from $logURL is $remoteFileHash"
                    $invalidFiles = $invalidFiles + $dest
                    continue
                }
            }

            if ( $URL.StartsWith("https://acs-mirror.azureedge.net/")) {
                $mcURL = $URL.replace("https://acs-mirror.azureedge.net/", "https://kubernetesartifacts.blob.core.chinacloudapi.cn/")
                try {
                    # It's too slow to download the file from the China Cloud. So we only compare the file size.
                    $localFileSize = (Get-Item $dest).length
                    $remoteFileSize = (Invoke-WebRequest $mcURL -UseBasicParsing -Method Head).Headers.'Content-Length'
                    if ($localFileSize -ne $remoteFileSize) {
                        $isIgnore = $False
                        foreach ($excludePackage in $global:excludeHashComparisionListInAzureChinaCloud) {
                            if ( $mcURL.Contains($excludePackage)) {
                                $isIgnore = $true
                                break
                            }
                        }
                        if ($isIgnore) {
                            continue
                        }

                        Write-ErrorWithTimestamp "$mcURL is valid but the file size is different. Expect $localFileSize but remote file size in AzureChinaCloud is $remoteFileSize"
                        $invalidFiles = $mcURL
                        continue
                    }
                }
                catch {
                    Write-ErrorWithTimestamp "$mcURL is invalid"
                    $invalidFiles = $mcURL
                    continue
                }
            }
        }
    }
    if ($invalidFiles.count -gt 0 -Or $missingPaths.count -gt 0) {
        Write-ErrorWithTimestamp "cache files base paths $missingPaths or(and) cached files $invalidFiles are invalid"
        exit 1
    }

    $dir = "c:\akse-cache\private-packages"
    if (Test-Path $dir) {
        $mappingFile = "c:\akse-cache\private-packages\mapping.json"
        if (Test-Path $mappingFile) {
            $urls = @{ }
            (ConvertFrom-Json ((Get-Content $mappingFile -ErrorAction Stop) | Out-String)).psobject.properties | Foreach { $urls[$_.Value] = $False }
            $privatePackages = Get-ChildItem -Path $dir -File -Filter "*.zip"
            foreach ($privatePackage in $privatePackages) {
                $isFound = $False
                foreach ($url in $urls.Keys) {
                    if ( $url.Contains($privatePackage.Name)) {
                        $urls[$url] = $True
                        $isFound = $True
                        break
                    }
                }

                if (-not $isFound) {
                    Write-ErrorWithTimestamp "URL for $( $privatePackage.Name ) is not found in $mappingFile"
                    exit 1
                }
            }

            foreach ($url in $urls.Keys) {
                if (-not $urls[$url]) {
                    Write-ErrorWithTimestamp "URL for $url is not cached in $dir"
                    exit 1
                }
            }
        }
        else {
            Write-ErrorWithTimestamp "File $mappingFile does not exist but $dir exists"
            exit 1
        }
    }
}

function Get-UnsignedBinariesInDirectory {
    # Extracted so tests can Mock this instead of Get-ChildItem directly: -File/-Directory/-Hidden
    # are FileSystem-provider dynamic parameters, not part of Get-ChildItem's static parameter set,
    # and Pester's Mock proxy doesn't reliably replicate those - mocking Get-ChildItem -File
    # directly throws "A parameter cannot be found that matches parameter name 'File'".
    param (
        $Directory,
        $IncludeList
    )

    return (Get-ChildItem -Path $Directory -Recurse -File -Include $IncludeList |
            ForEach-Object { Get-AuthenticodeSignature $_.FullName } |
            Where-Object { $_.Status -ne "Valid" })
}

function Test-PrivatePackageSignature {
    # windows-files-check.ps1's Test-ValidateSinglePackageSignature cannot validate
    # windowsDownloadRequiresAzCopy-flagged packages: that script runs on a clean windows-latest
    # runner with no managed identity, so it never downloads them and skips them instead. This VHD
    # build VM, by contrast, has already downloaded them for real via AzCopy with its managed
    # identity - this is the first (and only) place their binary signatures can actually be
    # checked, so we do it here rather than leaving them completely unverified.
    if (-not $global:azCopyUrls -or $global:azCopyUrls.Count -eq 0) {
        Write-OutputWithTimestamp "No AzCopy-flagged (private) packages to validate signatures for."
        return
    }

    $installDir = "c:\PrivatePackageSignatureCheck"
    $invalidFiles = @()

    foreach ($dir in $map.Keys) {
        foreach ($URL in $map[$dir]) {
            if (-not $global:azCopyUrls.ContainsKey($URL)) {
                continue
            }

            $fileName = [IO.Path]::GetFileName($URL)
            $dest = [IO.Path]::Combine($dir, $fileName)

            if (![System.IO.File]::Exists($dest)) {
                Write-ErrorWithTimestamp "Private package $dest does not exist - cannot validate its signature"
                $invalidFiles += $dest
                continue
            }

            if (Test-Path $installDir) {
                Remove-Item -Path $installDir -Recurse -Force
            }
            New-Item -ItemType Directory $installDir -Force | Out-Null

            if ($fileName.EndsWith(".zip")) {
                try {
                    Expand-Archive -Path $dest -DestinationPath $installDir -Force -ErrorAction Stop
                }
                catch {
                    Write-ErrorWithTimestamp "Failed to expand archive ${dest}: $($_.Exception.Message)"
                    $invalidFiles += $dest
                    continue
                }
            }
            elseif ($fileName.EndsWith(".tar.gz")) {
                tar -xzf $dest -C $installDir
                if ($LASTEXITCODE -ne 0) {
                    Write-ErrorWithTimestamp "Failed to extract the '$dest' archive with tar. Exit code: $LASTEXITCODE"
                    $invalidFiles += $dest
                    continue
                }
            }
            else {
                Write-ErrorWithTimestamp "Unknown package suffix for private package $dest"
                $invalidFiles += $dest
                continue
            }

            $includeList = @("*.exe", "*.ps1", "*.psm1", "*.dll")
            $notSignedList = Get-UnsignedBinariesInDirectory -Directory $installDir -IncludeList $includeList

            $hasUnskippedUnsignedFile = $false
            foreach ($notSignedFile in $notSignedList) {
                $notSignedFileName = [IO.Path]::GetFileName($notSignedFile.Path)

                if (
                    $SkipSignatureCheckForBinaries.ContainsKey($dir) -and
                    $SkipSignatureCheckForBinaries[$dir] -contains $notSignedFileName -and
                    $notSignedFile.Status -eq "NotSigned"
                ) {
                    Write-OutputWithTimestamp "$notSignedFileName (from $dest) is in the ignore list. Ignoring signature validation failure"
                    continue
                }

                Write-ErrorWithTimestamp "Private package binary $($notSignedFile.Path) (from $dest) is not signed (status: $($notSignedFile.Status))"
                $hasUnskippedUnsignedFile = $true
            }

            if ($hasUnskippedUnsignedFile) {
                $invalidFiles += $dest
            }
        }
    }

    if ($invalidFiles.Count -ne 0) {
        Write-ErrorWithTimestamp "Private package signature validation failed for: $($invalidFiles -join ', ')"
        exit 1
    }

    Write-OutputWithTimestamp "All private (AzCopy) package signatures validated successfully."
}

function Test-PatchInstalled {
    foreach ($sku in $windowsSettingsJson.WindowsBaseVersions.PSObject.Properties) {
        foreach ($patch in $sku.Value.patches_to_apply) {
            if ($patch.id -isnot [string] -or $patch.id -cnotmatch '^KB[0-9]+\z') {
                throw "Invalid Windows patch ID in image settings"
            }
            if ($patch.PSObject.Properties['sha256'] -or $patch.url -match '^https?://[^/]+\.blob\.' -or
                ($patch.windowsDownloadRequiresAzCopy -and $patch.url)) {
                throw "Private Windows patch metadata was not removed before image capture"
            }
        }
    }
    if (Get-ChildItem 'C:\Users\*\AppData\Local\Temp\aks-patch-*.msu', 'C:\Windows\Temp\aks-patch-*.msu' -ErrorAction SilentlyContinue) {
        throw "Temporary Windows patch files remain on the image"
    }
    $hotfix = Get-HotFix
    $currenHotfixes = @()
    foreach ($hotfixID in $hotfix.HotFixID) {
        $currenHotfixes += $hotfixID
    }

    $lostPatched = @($patchIDs | Where-Object { $currenHotfixes -notcontains $_ })
    if ($lostPatched.count -ne 0) {
        Write-ErrorWithTimestamp "$lostPatched is(are) not installed"
        exit 1
    }
    else {
        Write-OutputWithTimestamp "$lostPatched is(are) installed"
    }
}

# A running job only means containerd.exe was launched. Its pipe can take much longer to appear on the first
# boot of a new VHD, so wait until ctr can connect.
function Wait-ContainerdReady {
    Param(
        [int]$TimeoutSeconds = 120,
        [int]$DelaySeconds = 5
    )

    $stopwatch = [Diagnostics.Stopwatch]::StartNew()
    while ($true) {
        $probe = Test-ContainerdReady
        if ($probe.Ready) {
            return
        }

        $job = Get-Job -Name containerd
        if ($job.State -ne 'Running' -or $stopwatch.Elapsed.TotalSeconds -ge $TimeoutSeconds) {
            throw "containerd was not ready after $([int]$stopwatch.Elapsed.TotalSeconds) seconds. Job state: $($job.State). Last probe: $($probe.Output). Job output: $(Receive-ContainerdJobOutput -Job $job)"
        }
        Start-Sleep -Seconds $DelaySeconds
    }
}

function Test-ImagesPulled {
    Write-Output "Test-ImagesPulled."
    $targetImagesToPull = $imagesToPull

    Start-Job-To-Expected-State -JobName containerd -ScriptBlock { containerd.exe }
    Wait-ContainerdReady
    # NOTE:
    # 1. listing images with -q set is expected to return only image names/references, but in practise
    #    we got additional digest info. The following command works as a workaround to return only image names instad.
    #    https://github.com/containerd/containerd/blob/master/cmd/ctr/commands/images/images.go#L89
    # 2. As select-string with nomatch pattern returns additional line breaks, qurying MatchInfo's Line property keeps
    #    only image reference as a workaround
    $pulledImages = (ctr.exe -n k8s.io image ls -q | Select-String -notmatch "sha256:.*" | % { $_.Line })

    # Example logic of setting the value of $validatecontainerBaseImageFromUrl:
    # caller fucntion vhdbuilder/packer/test/run-test.sh get the value from env set from pipeline
    # .pipelines/templates/.builder-release-template-windows.yaml and pass it to this function.
    if ($validatecontainerBaseImageFromUrl -eq $true) {
        Write-OutputWithTimestamp "validate container base image cached to be sync with the images from URLs"
        # Find items to remove
        $targetImagesToPull = $targetImagesToPull | Where-Object {
            $_ -notmatch '^mcr\.microsoft\.com/windows/(nanoserver|servercore):[^/]+$'
        }
        # Find items to add
        switch -Wildcard ($windowsSKU.ToLower()) {
            "*2019*" {
                $targetImagesToPull += "mcr.microsoft.com/windows/nanoserver:1809"
                $targetImagesToPull += "mcr.microsoft.com/windows/servercore:ltsc2019"
            }
            "*2022*" {
                $targetImagesToPull += "mcr.microsoft.com/windows/nanoserver:ltsc2022"
                $targetImagesToPull += "mcr.microsoft.com/windows/servercore:ltsc2022"
            }
            "*23h2*" {
                $targetImagesToPull += "mcr.microsoft.com/windows/nanoserver:ltsc2022"
                $targetImagesToPull += "mcr.microsoft.com/windows/servercore:ltsc2022"
            }
            "*2025*" {
                $targetImagesToPull += "mcr.microsoft.com/windows/nanoserver:ltsc2022"
                $targetImagesToPull += "mcr.microsoft.com/windows/servercore:ltsc2022"
                $targetImagesToPull += "mcr.microsoft.com/windows/nanoserver:ltsc2025"
                $targetImagesToPull += "mcr.microsoft.com/windows/servercore:ltsc2025"
            }
            default {
                Write-OutputWithTimestamp "No additional images to pull for SKU: $windowsSKU"
                exit 1
            }
        }
    }

    $result = (Compare-Object $targetImagesToPull $pulledImages)
    if ($result) {
        Write-ErrorWithTimestamp "images to pull do not equal images cached $( ($result).InputObject ) ."
        exit 1
    }
    else {
        Write-OutputWithTimestamp "images to pull do equal images cached."
    }
}

function Validate-WindowsFixInFeatureManagement {
    Param(
        [Parameter(Mandatory = $true)][string]
        $Name,
        [Parameter(Mandatory = $false)][string]
        $Value = "1"
    )

    $result = (Get-ItemProperty -Path "HKLM:\SYSTEM\CurrentControlSet\Policies\Microsoft\FeatureManagement\Overrides" -Name $Name)
    if ($result.$Name -ne $Value) {
        Write-ErrorWithTimestamp "The registry for $Name in FeatureManagement\Overrides is not added"
        exit 1
    }
    else {
        Write-OutputWithTimestamp "The registry for $Name in FeatureManagement\Overrides was added"
    }
}

function Validate-WindowsFixInHnsState {
    Param(
        [Parameter(Mandatory = $true)][string]
        $Name,
        [Parameter(Mandatory = $false)][string]
        $Value = "1"
    )

    $result = (Get-ItemProperty -Path "HKLM:\SYSTEM\CurrentControlSet\Services\hns\State" -Name $Name)
    if ($result.$Name -ne $Value) {
        Write-ErrorWithTimestamp "The registry for $Name in hns\State is not added"
        exit 1
    }
    else {
        Write-OutputWithTimestamp "The registry for $Name in hns\State was added"
    }
}

function Validate-WindowsFixInVfpExtParameters {
    Param(
        [Parameter(Mandatory = $true)][string]
        $Name,
        [Parameter(Mandatory = $false)][string]
        $Value = "1"
    )

    $result = (Get-ItemProperty -Path "HKLM:\SYSTEM\CurrentControlSet\Services\VfpExt\Parameters" -Name $Name)
    if ($result.$Name -ne $Value) {
        Write-ErrorWithTimestamp "The registry for $Name in VfpExt\Parameters is not added"
        exit 1
    }
    else {
        Write-OutputWithTimestamp "The registry for $Name in VfpExt\Parameters was added"
    }
}

function Validate-WindowsFixInPath {
    Param(
        [Parameter(Mandatory = $true)][string]
        $Path,
        [Parameter(Mandatory = $true)][string]
        $Name,
        [Parameter(Mandatory = $false)][string]
        $Value = "1"
    )

    $result = (Get-ItemProperty -Path $Path -Name $Name)
    if ($result.$Name -ne $Value) {
        Write-ErrorWithTimestamp "The registry for $Name in $Path is not added"
        exit 1
    }
    else {
        Write-OutputWithTimestamp "The registry for $Name in $Path was added"
    }
}

function Test-RegistryAdded {
    if ($skipValidateReofferUpdate -eq $true) {
        Write-OutputWithTimestamp "Skip validating ReofferUpdate"
    }
    else {
        # Check whether the registry ReofferUpdate is added. ReofferUpdate indicates that the OS is not updated to the latest version.
        $result = (Get-ItemProperty -Path "HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion\Update\TargetingInfo\Installed\Server.OS.amd64" -Name ReofferUpdate -ErrorAction Ignore)
        if ($result -and $result.ReofferUpdate -eq 1) {
            Write-ErrorWithTimestamp "The registry ReofferUpdate is added. The value is 1."
            exit 1
        }
        Write-OutputWithTimestamp "The registry for ReofferUpdate is \"$result\" ."
    }

    foreach ($key in $global:keysToSet) {
        $keyPath = $key.Path
        $keyName = $key.Name
        $keyValue = $key.Value
        $keyType = $key.Type
        $keyComment = $key.Comment
        $keyOperation = $key.Operation

        if ($keyOperation -eq "bor") {
            $result = Get-ItemProperty -Path $keyPath -Name $keyName
            $actual = ($result.$keyName -band $keyValue)
            if ( $actual -ne $keyValue) {
                Write-ErrorWithTimestamp "The registry for $keyName was incorrect. Actual: $result expected: $keyvalue after band: $actual"
                exit 1
            }
            else {
                Write-OutputWithTimestamp "The registry for the two HNS fixes was added"
            }
        }
        else {
            Validate-WindowsFixInPath -Path $keyPath -Name $keyName -Value $keyValue
        }
    }

    if ($env:WindowsSKU -Like '2019*') {
        $result = (Get-ItemProperty -Path "HKLM:\SYSTEM\CurrentControlSet\Services\hns\State" -Name HNSControlFlag)
        if (($result.HNSControlFlag -band 0x10) -ne 0x10) {
            Write-ErrorWithTimestamp "The registry for the two HNS fixes is not added"
            exit 1
        }
        else {
            Write-OutputWithTimestamp "The registry for the two HNS fixes was added"
        }


        Validate-WindowsFixInPath -Path "HKLM:\SYSTEM\CurrentControlSet\Services\wcifs" -Name WcifsSOPCountDisabled -Value 0
        Validate-WindowsFixInHnsState -Name HnsPolicyUpdateChange
        Validate-WindowsFixInHnsState -Name HnsNatAllowRuleUpdateChange
        Validate-WindowsFixInFeatureManagement -Name 3105872524
        Validate-WindowsFixInVfpExtParameters -Name VfpEvenPodDistributionIsEnabled
        Validate-WindowsFixInFeatureManagement -Name 3230913164
        Validate-WindowsFixInVfpExtParameters -Name VfpNotReuseTcpOneWayFlowIsEnabled
        Validate-WindowsFixInHnsState -Name CleanupReservedPorts
        Validate-WindowsFixInFeatureManagement -Name 652313229
        Validate-WindowsFixInFeatureManagement -Name 2059235981
        Validate-WindowsFixInFeatureManagement -Name 3767762061
        Validate-WindowsFixInFeatureManagement -Name 1102009996

        Validate-WindowsFixInFeatureManagement -Name 2290715789
        Validate-WindowsFixInFeatureManagement -Name 3152880268

        Validate-WindowsFixInFeatureManagement -Name 1605443213

        # https://msrc.microsoft.com/update-guide/vulnerability/CVE-2013-3900
        Validate-WindowsFixInPath -Path "HKLM:\Software\Microsoft\Cryptography\Wintrust\Config" -Name EnableCertPaddingCheck -Value 1
        Validate-WindowsFixInPath -Path "HKLM:\Software\Wow6432Node\Microsoft\Cryptography\Wintrust\Config" -Name EnableCertPaddingCheck -Value 1
    }

    # These are all historical from when we migrated from hard coded values in scripts to using a config file. Seemed sensible to leave them here to check the
    # values from the config file are all being set as per pre-use of the config file.
    Validate-WindowsFixInHnsState -Name EnableCompartmentNamespace

    if ($env:WindowsSKU -Like '2022*') {
        Validate-WindowsFixInFeatureManagement -Name 2629306509
        Validate-WindowsFixInHnsState -Name HnsPolicyUpdateChange
        Validate-WindowsFixInHnsState -Name HnsNatAllowRuleUpdateChange
        Validate-WindowsFixInFeatureManagement -Name 3508525708
        Validate-WindowsFixInHnsState -Name HnsAclUpdateChange
        Validate-WindowsFixInHnsState -Name HnsNpmRefresh
        Validate-WindowsFixInFeatureManagement -Name 1995963020
        Validate-WindowsFixInFeatureManagement -Name 189519500
        Validate-WindowsFixInVfpExtParameters -Name VfpEvenPodDistributionIsEnabled
        Validate-WindowsFixInFeatureManagement -Name 3398685324
        Validate-WindowsFixInHnsState -Name HnsNodeToClusterIpv6
        Validate-WindowsFixInHnsState -Name HNSNpmIpsetLimitChange
        Validate-WindowsFixInHnsState -Name HNSLbNatDupRuleChange
        Validate-WindowsFixInVfpExtParameters -Name VfpIpv6DipsPrintingIsEnabled
        Validate-WindowsFixInHnsState -Name HNSUpdatePolicyForEndpointChange
        Validate-WindowsFixInHnsState -Name HNSFixExtensionUponRehydration
        Validate-WindowsFixInFeatureManagement -Name 87798413
        Validate-WindowsFixInFeatureManagement -Name 4289201804
        Validate-WindowsFixInFeatureManagement -Name 1355135117
        Validate-WindowsFixInHnsState -Name RemoveSourcePortPreservationForRest
        Validate-WindowsFixInFeatureManagement -Name 2214038156
        Validate-WindowsFixInFeatureManagement -Name 1673770637
        Validate-WindowsFixInVfpExtParameters -Name VfpNotReuseTcpOneWayFlowIsEnabled
        Validate-WindowsFixInHnsState -Name FwPerfImprovementChange
        Validate-WindowsFixInHnsState -Name CleanupReservedPorts
        Validate-WindowsFixInFeatureManagement -Name 527922829
        Validate-WindowsFixInPath -Path "HKLM:\SYSTEM\CurrentControlSet\Control\Windows Containers" -Name DeltaHivePolicy -Value 2
        Validate-WindowsFixInFeatureManagement -Name 2193453709
        Validate-WindowsFixInFeatureManagement -Name 3331554445
        Validate-WindowsFixInFeatureManagement -Name 1327590028
        Validate-WindowsFixInFeatureManagement -Name 1114842764
        Validate-WindowsFixInHnsState -Name HnsPreallocatePortRange
        Validate-WindowsFixInFeatureManagement -Name 4154935436
        Validate-WindowsFixInFeatureManagement -Name 124082829

        Validate-WindowsFixInFeatureManagement -Name 3744292492
        Validate-WindowsFixInFeatureManagement -Name 3838270605
        Validate-WindowsFixInFeatureManagement -Name 851795084
        Validate-WindowsFixInFeatureManagement -Name 26691724
        Validate-WindowsFixInFeatureManagement -Name 3834988172
        Validate-WindowsFixInFeatureManagement -Name 1535854221
        Validate-WindowsFixInFeatureManagement -Name 3632636556
        Validate-WindowsFixInFeatureManagement -Name 1552261773
        Validate-WindowsFixInFeatureManagement -Name 4186914956
        Validate-WindowsFixInFeatureManagement -Name 3173070476
        Validate-WindowsFixInFeatureManagement -Name 3958450316

        Validate-WindowsFixInFeatureManagement -Name 2540111500
        Validate-WindowsFixInFeatureManagement -Name 50261647
        Validate-WindowsFixInFeatureManagement -Name 1475968140

        Validate-WindowsFixInFeatureManagement -Name 747051149

        Validate-WindowsFixInFeatureManagement -Name 260097166

        Validate-WindowsFixInFeatureManagement -Name 4288867982

        # 2024-11B
        Validate-WindowsFixInFeatureManagement -Name 1825620622
        Validate-WindowsFixInFeatureManagement -Name 684111502
        Validate-WindowsFixInFeatureManagement -Name 1455863438

        # https://msrc.microsoft.com/update-guide/vulnerability/CVE-2013-3900
        Validate-WindowsFixInPath -Path "HKLM:\Software\Microsoft\Cryptography\Wintrust\Config" -Name EnableCertPaddingCheck -Value 1
        Validate-WindowsFixInPath -Path "HKLM:\Software\Wow6432Node\Microsoft\Cryptography\Wintrust\Config" -Name EnableCertPaddingCheck -Value 1
    }

    if ($env:WindowsSKU -Like '23H2*') {
        Validate-WindowsFixInHnsState -Name PortExclusionChange -Value 0

        Validate-WindowsFixInFeatureManagement -Name 1800977551

        # 2024-11B
        Validate-WindowsFixInFeatureManagement -Name 3197800078
        Validate-WindowsFixInFeatureManagement -Name 340036751
        Validate-WindowsFixInFeatureManagement -Name 2020509326
    }
}

function Test-DefenderSignature {
    $mpPreference = Get-MpPreference
    if (-not ($mpPreference -and ($mpPreference.SignatureFallbackOrder -eq "MicrosoftUpdateServer|MMPC") -and [string]::IsNullOrEmpty($mpPreference.SignatureDefinitionUpdateFileSharesSources))) {
        Write-ErrorWithTimestamp "The Windows Defender has wrong Signature. SignatureFallbackOrder: $( $mpPreference.SignatureFallbackOrder ). SignatureDefinitionUpdateFileSharesSources: $( $mpPreference.SignatureDefinitionUpdateFileSharesSources )"
        exit 1
    }
    else {
        Write-OutputWithTimestamp "The Windows Defender has correct Signature"
    }
}

function Test-ExcludeUDPSourcePort {
    # Checking whether the UDP source port 65330 is excluded
    $result = $( netsh int ipv4 show excludedportrange udp | findstr.exe 65330 )
    if (-not $result) {
        Write-ErrorWithTimestamp "The UDP source port 65330 is not excluded."
        exit 1
    }
    else {
        Write-OutputWithTimestamp "The UDP source port 65330 is excluded."
    }
}

function Test-WindowsDefenderPlatformUpdate {
    $currentDefenderProductVersion = (Get-MpComputerStatus).AMProductVersion
    $doc = New-Object xml
    $doc.Load("$global:defenderUpdateInfoUrl")
    $latestDefenderProductVersion = $doc.versions.platform

    if ($latestDefenderProductVersion -gt $currentDefenderProductVersion) {
        Write-ErrorWithTimestamp "Update failed. Current MPVersion: $currentDefenderProductVersion, Expected Version: $latestDefenderProductVersion"
        exit 1
    }
    else {
        Write-OutputWithTimestamp "Defender update succeeded."
    }
}

function Test-WindowsExporterOnVHD {
    # The Install-WindowsExporterOnVHD step in configure-windows-vhd.ps1 must have:
    #   1. Extracted windows-exporter.exe into C:\k\windows-exporter
    #   2. Placed windows-exporter-config.yml alongside it
    #   3. Created the VHD assets marker and extension skip marker
    # The service is registered by CSE BasePrep (staging/cse/windows/windowsexporterfunc.ps1),
    # which does not run during the VHD build, so the service must not exist on the VHD itself.
    $exporterDir = "C:\k\windows-exporter"
    $expected = @(
        (Join-Path $exporterDir "windows-exporter.exe"),
        (Join-Path $exporterDir "windows-exporter-config.yml"),
        (Join-Path $exporterDir "windows-exporter-assets.complete"),
        "C:\k\skip_vhd_windows_exporter"
    )

    $missing = @()
    foreach ($path in $expected)
    {
        if (-not (Test-Path -Path $path))
        {
            $missing += $path
        }
        else
        {
            Write-OutputWithTimestamp "windows-exporter asset present: $path"
        }
    }

    if ($missing.Count -gt 0)
    {
        Write-ErrorWithTimestamp "Missing windows-exporter VHD assets: $($missing -join ', ')"
        exit 1
    }

    $exporterBinary = Join-Path $exporterDir "windows-exporter.exe"
    $versionOutput = (& $exporterBinary --version 2>&1) -join "`n"
    if ($LASTEXITCODE -ne 0 -or $versionOutput -notmatch '(?i)windows[_-]exporter.*version')
    {
        Write-ErrorWithTimestamp "windows-exporter binary version check failed (exit code $LASTEXITCODE): $versionOutput"
        exit 1
    }
    Write-OutputWithTimestamp "windows-exporter binary is executable: $versionOutput"

    $svc = Get-Service "aks-windows-exporter" -ErrorAction SilentlyContinue
    if ($svc)
    {
        Write-ErrorWithTimestamp "Service aks-windows-exporter should not be registered on the VHD (CSE registers it at provisioning); found state: $($svc.Status)"
        exit 1
    }
}

function Test-ExpandVolumeTask {
    $osDrive = ((Get-WmiObject Win32_OperatingSystem -ErrorAction Stop).SystemDrive).TrimEnd(":")
    $osDisk = Get-Partition -DriveLetter $osDrive | Get-Disk
    $osDiskSize = $osDisk.Size
    $osDiskAllocatedSize = $osDisk.AllocatedSize
    if ($osDiskSize -ne $osDiskAllocatedSize) {
        Write-ErrorWithTimestamp "The OS disk size $osDiskSize is not equal to the allocated size $osDiskAllocatedSize"
        exit 1
    }
    else {
        Write-OutputWithTimestamp "The OS disk size $osDiskSize is equal to the allocated size"
    }
}

function Test-SSHDConfig {
    # user must be the name in `TEST_VM_ADMIN_USERNAME="azureuser"` in vhdbuilder/packer/test/run-test.sh
    $result = $( sshd -T -C user=azureuser )
    if ($result -Match 'chacha20-poly1305@openssh.com') {
        Write-ErrorWithTimestamp "C:\programdata\ssh\sshd_config is not updated for CVE-2023-48795"
        exit 1
    }
    else {
        Write-OutputWithTimestamp "C:\programdata\ssh\sshd_config is updated for CVE-2023-48795"
    }

    if ($result -Match '.*-etm@openssh.com') {
        Write-ErrorWithTimestamp "C:\programdata\ssh\sshd_config is not updated for CVE-2023-48795"
        exit 1
    }
    else {
        Write-OutputWithTimestamp "C:\programdata\ssh\sshd_config is updated for CVE-2023-48795"
    }

    $ConfigPath = "C:\programdata\ssh\sshd_config"
    $sshdConfig = Get-Content $ConfigPath
    if ($sshdConfig.Contains("#LoginGraceTime") -or (-not $sshdConfig.Contains("LoginGraceTime 0"))) {
        Write-ErrorWithTimestamp "C:\programdata\ssh\sshd_config is not updated for CVE-2006-5051"
        exit 1
    }
    else {
        Write-OutputWithTimestamp "C:\programdata\ssh\sshd_config is updated for CVE-2006-5051"
    }
}


# Verify .NET is not installed at all on the VHD (dotnet command should not be available)
function Test-DotnetNotInstalled {
    if ($windowsSKU -like "*23H2*") {
        Write-OutputWithTimestamp "Skipping Test-DotnetNotInstalled for deprecated SKU: $windowsSKU"
        return
    }
    $dotnetCmd = Get-Command dotnet -ErrorAction SilentlyContinue
    if ($dotnetCmd) {
        Write-ErrorWithTimestamp ".NET is installed at $($dotnetCmd.Source) but should not be present on the VHD"
        exit 1
    }
    Write-OutputWithTimestamp ".NET is not installed on the VHD"
}

# Test-ValidateImageBinarySignature create a not-running container from the image to validate the signature of the binaries in the image
function Test-ValidateImageBinarySignature {
    # imageBinaryNotSigned is used to record binaries in image that are not signed
    $imageBinaryNotSigned = @{}

    # We skip the signature validation of following images so far to unblock the test.
    $skipImageMapForSignature = @(
        "containernetworking/azure-cns", # azure-cns.exe
        "containernetworking/azure-npm", # npm.exe
        "containernetworking/azure-cni" # dropgz.exe or dropgz
    )

    # TODO: remove when crictl.exe can find the default config file
    $crictlPath = (Get-Command crictl.exe -ErrorAction SilentlyContinue).Path
    $configPath = Join-Path (Split-Path -Parent $crictlPath) "crictl.yaml"

    $images = crictl -c $configPath images -o json | ConvertFrom-Json
    foreach ($image in $images.images) {
        $imageTag = $image.repoTags[0]
        $skipImageMatch = $skipImageMapForSignature | Where-Object { $imageTag -match $_ }
        if ($skipImageMatch) {
            Write-Host "Skip validating image: $imageTag"
            continue
        }
        $imageName = ($imageTag -split "/")[-1] -split ":" | Select-Object -First 1
        Write-Host "Validating binary signature for : $imageTag"
        $containerName = $imageName
        # create a not-running container from the image to validate the signature
        ctr -n k8s.io container create --snapshotter windows $imageTag $containerName 2>$null
        #  get mounted path of the container’s root filesystem.
        $snapshotMount = ctr -n  k8s.io snapshot mounts c:\ $containerName 2>$null

        $regex = '\[([^\]]+)\]'
        $matches = [regex]::Match($snapshotMount, $regex)
        if ($matches.Success) {
            $listContent = $matches.Groups[1].Value  # Extract matched content inside brackets
            $snapshotPaths = $listContent -split '","' | ForEach-Object { $_ -replace '^"|"$', '' }
            $snapshotPathsWithFiles = $snapshotPaths | ForEach-Object { "$_\\Files" }
            # normally the binary files under C:\, but we can treat them differently if there are exceptions
            $snapshotPathsWithFiles | ForEach-Object {
                $notSignedList = @()
                Get-ChildItem -Path $_ -Filter "*.exe" | ForEach-object {
                    $attributes = $_.Attributes
                    # Skip processing for reparse points, which could be symlinks or junctions
                    if ($attributes -band [System.IO.FileAttributes]::ReparsePoint) {
                        Write-Host "Skipping reparse point: $_"
                        continue
                    }
                    $notSignedList += Get-AuthenticodeSignature $_.FullName | Where-Object { $_.status -ne "Valid" }
                }
                if ($notSignedList.Count -ne 0) {
                    $fileNameNotSignedList = $notSignedList | ForEach-Object { [IO.Path]::GetFileName($_.Path) }
                    $imageBinaryNotSigned[$imageTag] = $fileNameNotSignedList
                }
            }
        }
        else {
            Write-Output "Failed to extract snapshot mount path from the container created from $imageTag"
        }
        # remove the container
        ctr -n k8s.io container delete $containerName 2>$null
    }

    if ($imageBinaryNotSigned.Count -ne 0) {
        $imageBinaryNotSigned = (echo $imageBinaryNotSigned | ConvertTo-Json -Compress)
        Write-Error "Binaries in images not signed are: $imageBinaryNotSigned"
        exit 1
    }
}


Write-OutputWithTimestamp "Starting Tests"

Write-OutputWithTimestamp "Test: PowerShellScriptSignatures"
Test-PowerShellScriptSignatures -PackagePath (Join-Path $global:cacheDir $csePackageFileName) -SigningPipelineId $signingPipelineId

Write-OutputWithTimestamp "Test: FilesToCacheOnVHD"
Test-FilesToCacheOnVHD

Write-OutputWithTimestamp "Test: PatchInstalled"
Test-PatchInstalled

Write-OutputWithTimestamp "Test: ImagesPulled"
Test-ImagesPulled

Write-OutputWithTimestamp "Test: RegistryAdded"
Test-RegistryAdded

Write-OutputWithTimestamp "Test: DefenderSignature"
Test-DefenderSignature

Write-OutputWithTimestamp "Test: ExcludeUDPSourcePort"
Test-ExcludeUDPSourcePort

Write-OutputWithTimestamp "Test: WindowsDefenderPlatformUpdate"
Test-WindowsDefenderPlatformUpdate

Write-OutputWithTimestamp "Test: WindowsExporterOnVHD"
Test-WindowsExporterOnVHD

Write-OutputWithTimestamp "Test: ExpandVolumeTask"
Test-ExpandVolumeTask

Write-OutputWithTimestamp "Test: DotnetNotInstalled"
Test-DotnetNotInstalled

Write-OutputWithTimestamp "Test: ValidateImageBinarySignature"
Test-ValidateImageBinarySignature

Write-OutputWithTimestamp "Test: PrivatePackageSignature"
Test-PrivatePackageSignature
