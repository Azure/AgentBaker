
function SafeReplaceString {
    Param(
        [Parameter(Mandatory = $true)][string]
        $stringToReplace
    )

    # this is a security guard - ensure that only allow-listed variables can be replaced by removing all others.
    # We run in a sub-shell so clearing all other variables doesn't impact the shell running this code.
    $stringToReplace = &{
        Clear-Variable -Name * -Exclude buildNumber,versionNoBuild,version,CPU_ARCH,stringToReplace -ErrorAction SilentlyContinue
        $executionContext.InvokeCommand.ExpandString($stringToReplace)
    }

    return $stringToReplace
}

function GetWindowsDownloadPartForPackage {
    Param(
        [Parameter(Mandatory = $true)][Object]
        $package
    )

    $downloadUrls = $package.downloadURIs.windows
    if ($null -eq $downloadUrls) {
        return $package.downloadURIs.default.current
    }

    $part = $downloadUrls.default
    switch -Regex ($windowsSku) {
        "2019-containerd" {
            $part = $downloadUrls.ws2019
            break
        }
        "2022-containerd*" {
            $part = $downloadUrls.ws2022
            break
        }
        "2025*" {
            $part = $downloadUrls.ws2025
            break
        }
    }

    if ($null -eq $part) {
        return $downloadUrls.default
    }

    return $part
}

function ComponentsJsonHasAnyWindowsDownloadRequiresAzCopy {
    Param(
        [Parameter(Mandatory = $true)][AllowNull()][Object]
        $node
    )

    # Mirrors compute_msi_resource_strings' recursive `jq '.. | objects | select(has(
    # "windowsDownloadRequiresAzCopy")) | select(.windowsDownloadRequiresAzCopy == true)'`
    # predicate (produce-packer-settings-functions.sh), which decides whether the Packer build
    # VM gets a managed identity attached. That check scans the *entire* components.json
    # document - every package, every Windows SKU block (default/ws2019/ws2022/ws2025), not just
    # the one selected for the current $windowsSku - so this must do the same walk, otherwise
    # toggling the flag somewhere this workflow doesn't otherwise look at would change the
    # attached identity without showing up in this workflow's diff.
    if ($null -eq $node) {
        return $false
    }

    if ($node -is [PSCustomObject]) {
        $property = $node.PSObject.Properties["windowsDownloadRequiresAzCopy"]
        if ($null -ne $property -and $property.Value -eq $true) {
            return $true
        }

        foreach ($childProperty in $node.PSObject.Properties) {
            if (ComponentsJsonHasAnyWindowsDownloadRequiresAzCopy $childProperty.Value) {
                return $true
            }
        }

        return $false
    }

    if ($node -is [System.Collections.IEnumerable] -and $node -isnot [string]) {
        foreach ($item in $node) {
            if (ComponentsJsonHasAnyWindowsDownloadRequiresAzCopy $item) {
                return $true
            }
        }
    }

    return $false
}

function SetupVersionVariablesForSubstitution {
    Param(
        [Parameter(Mandatory = $true)][string]
        $versionString
    )

    # $version keeps the exact tag as given (e.g. Dalec-style "v1.37.0-45"), since some URLs
    # need the leading 'v' and/or the build number verbatim.
    $version = $versionString

    # $versionNoBuild and $buildNumber split on the *final* "-" only, so prerelease segments
    # containing their own hyphens (e.g. "1.2.3-rc1-45") are preserved in versionNoBuild.
    # A leading "v"/"V" is stripped from versionNoBuild because Dalec download paths use the
    # bare version (e.g. "1.37.0"), not the "v1.37.0" tag.
    $versionWithoutPrefix = $version -replace "^[vV]", ""
    $separatorIndex = $versionWithoutPrefix.LastIndexOf('-')
    if ($separatorIndex -ge 0) {
        $versionNoBuild = $versionWithoutPrefix.Substring(0, $separatorIndex)
        $buildNumber = $versionWithoutPrefix.Substring($separatorIndex + 1)
    } else {
        $versionNoBuild = $versionWithoutPrefix
        $buildNumber = ""
    }
}

function ReplaceVarsInUrl {
    Param(
        [Parameter(Mandatory = $true)][string]
        $versionString,
        [Parameter(Mandatory = $true)][string]
        $stringToReplace
    )
    . SetupVersionVariablesForSubstitution($versionString)
    return SafeReplaceString($stringToReplace)
}

function GetComponentsFromComponentsJson {
    Param(
        [Parameter(Mandatory = $true)][Object]
        $componentsJsonContent
    )


    $output = New-Object System.Collections.ArrayList

    foreach ($containerImage in $componentsJsonContent.ContainerImages) {
        $versions = $containerImage.windowsVersions
        if ($null -eq $versions) {
            $versions = $containerImage.multiArchVersionsV2
        }

        $downloadUrl = $containerImage.windowsDownloadUrl
        if ($null -eq $downloadUrl) {
            $downloadUrl = $containerImage.downloadUrl
        }

        foreach ($windowsVersion in $versions) {
            $skuMatch = $windowsVersion.windowsSkuMatch
            if ($null -eq $skuMatch -or $null -eq $windowsSku -or $windowsSku -Like $skuMatch) {
                $url = ReplaceVarsInUrl -versionString $windowsVersion.latestVersion -stringToReplace $downloadUrl
                $url = $url.replace("*", $windowsVersion.latestVersion)
                $output += $url

                if (-not [string]::IsNullOrEmpty($windowsVersion.previousLatestVersion)) {
                    $url = ReplaceVarsInUrl -versionString $windowsVersion.previousLatestVersion -stringToReplace $downloadUrl
                    $url = $url.replace("*", $windowsVersion.previousLatestVersion)
                    $output += $url
                }
            }
        }
    }

    return $output
}

function GetPackagesFromComponentsJson {

    Param(
        [Parameter(Mandatory = $true)][Object]
        $componentsJsonContent
    )
    $output = @{ }

    foreach ($package in $componentsJsonContent.Packages) {
        $downloadLocation = $package.windowsDownloadLocation
        if ($null -eq $downloadLocation -or $downloadLocation -eq "") {
            continue
        }

        $thisList = $output[$downloadLocation]
        if ($null -eq $thisList) {
            $thisList = New-Object System.Collections.ArrayList
        }

        $part = GetWindowsDownloadPartForPackage $package
        $downloadUrl = $part.windowsDownloadUrl
        $items = $part.versionsV2

        # no specific windows download url means fall back to regular windows spots.
        if ($null -eq $downloadUrl -or $downloadUrl -eq "") {
            $downloadUrl = $part.downloadUrl
        }

        foreach ($windowsVersion in $items) {
            $url = ReplaceVarsInUrl -versionString $windowsVersion.latestVersion -stringToReplace $downloadUrl
            $thisList += $url

            if (-not [string]::IsNullOrEmpty($windowsVersion.previousLatestVersion)) {
                $url = ReplaceVarsInUrl -versionString $windowsVersion.previousLatestVersion -stringToReplace $downloadUrl
                $thisList += $url
            }
        }

        if ($thisList.Length -gt 0) {
            $output[$downloadLocation] = $thisList
        }
    }

    return $output
}

function GetAzCopyDownloadUrlsFromComponentsJson {
    Param(
        [Parameter(Mandatory = $true)][Object]
        $componentsJsonContent
    )

    # Returns a set (hashtable keyed by URL) of resolved download URLs that must be fetched with
    # AzCopy (managed-identity authenticated) rather than the default unauthenticated curl download.
    # A package/part opts in by setting "windowsDownloadRequiresAzCopy": true alongside its
    # "windowsDownloadURL" in components.json - this is used for private blob storage
    # locations that public curl access can't reach.
    $output = @{ }

    foreach ($package in $componentsJsonContent.Packages) {
        $downloadLocation = $package.windowsDownloadLocation
        if ($null -eq $downloadLocation -or $downloadLocation -eq "") {
            continue
        }

        $part = GetWindowsDownloadPartForPackage $package
        if ($null -eq $part -or $part.windowsDownloadRequiresAzCopy -ne $true) {
            continue
        }

        $downloadUrl = $part.windowsDownloadUrl

        # no specific windows download url means fall back to regular windows spots, matching
        # GetPackagesFromComponentsJson's URL resolution.
        if ($null -eq $downloadUrl -or $downloadUrl -eq "") {
            $downloadUrl = $part.downloadUrl
        }

        if ($null -eq $downloadUrl -or $downloadUrl -eq "") {
            continue
        }

        foreach ($windowsVersion in $part.versionsV2) {
            $url = ReplaceVarsInUrl -versionString $windowsVersion.latestVersion -stringToReplace $downloadUrl
            if ($url.Contains("?")) {
                # This download path is MSI-only (the build VM's managed identity authenticates via
                # azcopy login --login-type=MSI): a query string almost always means a SAS token,
                # which isn't supported here and must not be embedded in components.json. Reject it
                # up front rather than silently accepting a URL shape this path can't use safely.
                throw "windowsDownloadRequiresAzCopy is set for a package whose resolved Windows download URL contains a query string ('$($url.Split('?')[0])?...'): this path is MSI-only and does not support SAS or other query-string credentials in components.json."
            }
            $output[$url] = $true

            if (-not [string]::IsNullOrEmpty($windowsVersion.previousLatestVersion)) {
                $url = ReplaceVarsInUrl -versionString $windowsVersion.previousLatestVersion -stringToReplace $downloadUrl
                if ($url.Contains("?")) {
                    throw "windowsDownloadRequiresAzCopy is set for a package whose resolved Windows download URL contains a query string ('$($url.Split('?')[0])?...'): this path is MSI-only and does not support SAS or other query-string credentials in components.json."
                }
                $output[$url] = $true
            }
        }
    }

    return $output
}

function GetWindowsPackageVersionFromComponentsJson {
    Param(
        [Parameter(Mandatory = $true)][Object]
        $componentsJsonContent,

        [Parameter(Mandatory = $true)][String]
        $packageName
    )

    foreach ($package in $componentsJsonContent.Packages) {
        if ($package.name -ne $packageName) {
            continue
        }

        $part = GetWindowsDownloadPartForPackage $package
        if ($null -eq $part -or $null -eq $part.versionsV2 -or $part.versionsV2.Count -eq 0) {
            throw "Could not find Windows versions for package '$packageName' in components.json"
        }

        $latestVersion = $part.versionsV2[0].latestVersion
        if ([string]::IsNullOrEmpty($latestVersion) -or $latestVersion -eq "<SKIP>") {
            throw "Could not find a valid Windows version for package '$packageName' in components.json"
        }

        return $latestVersion
    }

    throw "Could not find package '$packageName' in components.json"
}

function GetWindowsExporterPackageUrlFromComponentsJson {
    Param(
        [Parameter(Mandatory = $true)][Object]
        $componentsJsonContent
    )

    # The VHD bakes exactly one windows-exporter version; the CSE has no version
    # selection. Validate the active version, then resolve its URL with the same
    # logic used to download packages into the VHD cache.
    $packageName = "windows-exporter"
    $null = GetWindowsPackageVersionFromComponentsJson $componentsJsonContent $packageName

    $exporterPackages = @($componentsJsonContent.Packages | Where-Object { $_.name -eq $packageName })
    if ($exporterPackages.Count -ne 1) {
        throw "Expected exactly one '$packageName' package in components.json, found $($exporterPackages.Count)"
    }

    $downloadLocation = $exporterPackages[0].windowsDownloadLocation
    if ([string]::IsNullOrEmpty($downloadLocation)) {
        throw "Package '$packageName' in components.json has no windowsDownloadLocation"
    }

    $part = GetWindowsDownloadPartForPackage $exporterPackages[0]
    if ([string]::IsNullOrEmpty($part.windowsDownloadUrl) -and [string]::IsNullOrEmpty($part.downloadUrl)) {
        throw "Package '$packageName' in components.json has no Windows download URL"
    }

    $packageMap = GetPackagesFromComponentsJson ([PSCustomObject]@{ Packages = $exporterPackages })
    $urls = @($packageMap[$downloadLocation] | Where-Object { -not [string]::IsNullOrEmpty($_) })
    if ($urls.Count -ne 1) {
        throw "Expected exactly one '$packageName' package URL for VHD baking, found $($urls.Count)"
    }

    return $urls[0]
}

function GetOCIArtifactsFromComponentsJson {

    Param(
        [Parameter(Mandatory = $true)][Object]
        $componentsJsonContent
    )
    $output = @{ }

    foreach ($ociArtifact in $componentsJsonContent.OCIArtifacts) {
        $registry = $ociArtifact.registry
        $downloadLocation = $ociArtifact.windowsDownloadLocation
        if ($null -eq $downloadLocation -or $downloadLocation -eq "") {
            continue
        }

        $thisList = $output[$downloadLocation]
        if ($null -eq $thisList) {
            $thisList = New-Object System.Collections.ArrayList
        }

        $versions = $ociArtifact.windowsVersions
        if ($null -eq $versions) {
            continue
        }

        foreach ($windowsVersion in $versions) {
            $skuMatch = $windowsVersion.windowsSkuMatch
            if ([string]::IsNullOrEmpty($skuMatch) -or $windowsSku -Like $skuMatch) {
                $artifactName = ReplaceVarsInUrl -versionString $windowsVersion.latestVersion -stringToReplace $registry
                $artifactName = $artifactName.replace("*", $windowsVersion.latestVersion)
                $thisList += $artifactName
            }

            if (-not [string]::IsNullOrEmpty($windowsVersion.previousLatestVersion)) {
                $artifactName = ReplaceVarsInUrl -versionString $windowsVersion.previousLatestVersion -stringToReplace $registry
                $artifactName = $artifactName.replace("*", $windowsVersion.previousLatestVersion)
                $thisList += $artifactName
            }
        }

        if ($thisList.Length -gt 0) {
            $output[$downloadLocation] = $thisList
        }
    }

    return $output
}

function GetDefaultContainerdComponentPackagesFromComponentsJson {
    Param(
        [Parameter(Mandatory = $true)][Object]
        $componentsJsonContent
    )

    # Returns the hcsshim, moby-containerd and kubernetes-cri-tools Dalec package URLs, in that order, using the
    # first listed version of each. These are the packages CSE installs from the cache on the built VHD.
    $packages = GetPackagesFromComponentsJson($componentsJsonContent)
    $urls = @()
    foreach ($name in @("hcsshim", "moby-containerd", "kubernetes-cri-tools")) {
        $packageUrls = @($packages["c:\akse-cache\containerd-packages\$name\"] | Where-Object { -not [string]::IsNullOrEmpty($_) })
        if ($packageUrls.Count -eq 0) {
            throw "components.json has no Windows $name Dalec package"
        }
        $urls += $packageUrls[0]
    }
    return $urls
}


function GetRegKeysToApply {
    Param(
        [Parameter(Mandatory = $true)][Object]
        $windowsSettingsContent
    )
    $output = New-Object System.Collections.ArrayList

    foreach ($key in $windowsSettingsContent.WindowsRegistryKeys) {
        if ($windowsSku -Like $key.WindowsSkuMatch) {
            $output += $key
        }
    }

    return $output;
}

function GetKeyMapForReleaseNotes {
    Param(
        [Parameter(Mandatory = $true)][Object]
        $windowsSettingsContent
    )

    $output = @{ }

    foreach ($key in $windowsSettingsContent.WindowsRegistryKeys) {
        if ($windowsSku -Like $key.WindowsSkuMatch) {
            $path = $key.Path
            $name = $key.Name
            if ($null -eq $output[$path]) {
                $output[$path] = New-Object System.Collections.ArrayList
            }
            $output[$path] += $name
        }
    }

    return $output;
}

function LogReleaseNotesForWindowsRegistryKeys {
    Param(
        [Parameter(Mandatory = $true)][Object]
        $windowsSettingsContent
    )


    $logLines = New-Object System.Collections.ArrayList
    $releaseNotesToSet = GetKeyMapForReleaseNotes $windowsSettingsContent

    foreach ($key in $releaseNotesToSet.Keys) {
        $logLines += ("`t{0}" -f $key)
        $names = $releaseNotesToSet[$key]
        foreach ($name in $names) {
            # Set error action to stop so that if the key or name doesn't exist we get notified - as this indicates an issue
            # with setting the field
            try {
                $value = (Get-ItemProperty -Path $key -Name $name -ErrorAction Stop).$name
                Write-Host "Found registry key value for $key\$name : $value"
                $logLines += ("`t`t{0} : {1}" -f $name, $value)
            } catch {
                throw "Failed to get registry key value for $key\$name. $_"
            }
        }
    }

    return $logLines
}

function GetPatchInfo {
    Param(
        [Parameter(Mandatory = $true)][Object]
        $windowsSku,

        [Parameter(Mandatory = $true)][Object]
        $windowsSettingsContent
    )

    $output = New-Object System.Collections.ArrayList

    $baseVersionBlock = $windowsSettingsContent.WindowsBaseVersions."$windowsSku";

    if ($null -eq $baseVersionBlock) {
        return $output
    }

    $patchData = $baseVersionBlock.patches_to_apply

    # I'd much rather have two functions here - one to return the ids and one to return the urls. But annoyingly
    # powershell converts an array of strings of size 1 into a string. Which is super dumb. And means we can't trust
    # the return value of the function to be an array. It's OK for some of the functions above as they'll always be
    # returning lots of items. But there is usually only one patch to apply.
    return $patchData
}

function GetWindowsBaseVersion {
    Param(
        [Parameter(Mandatory = $true)][String]
        $windowsSku,

        [Parameter(Mandatory = $true)][Object]
        $windowsSettingsContent
    )


    $baseVersionBlock = $windowsSettingsContent.WindowsBaseVersions."$windowsSku";

    if ($null -eq $baseVersionBlock) {
        return ""
    }

    return $baseVersionBlock.base_image_version
}


function GetWindowsBaseVersions {
    Param(
        [Parameter(Mandatory = $true)][Object]
        $windowsSettingsContent
    )

    return $windowsSettingsContent.WindowsBaseVersions.PSObject.Properties.Name
}

function GetDefenderUpdateUrl {
    Param(
        [Parameter(Mandatory = $true)][Object]
        $windowsSettingsContent
    )

    return $windowsSettingsContent.WindowsDefenderInfo.DefenderUpdateUrl
}


function GetDefenderUpdateInfoUrl {
    Param(
        [Parameter(Mandatory = $true)][Object]
        $windowsSettingsContent
    )

    return $windowsSettingsContent.WindowsDefenderInfo.DefenderUpdateInfoUrl
}

function GetAllCachedThings {
    Param(
        [Parameter(Mandatory = $true)][Object]
        $componentsJsonContent,
        [Parameter(Mandatory = $true)][Object]
        $windowsSettingsContent
    )

    $items = GetComponentsFromComponentsJson $componentsJsonContent
    $packages = GetPackagesFromComponentsJson $componentsJsonContent
    $ociArtifacts = GetOCIArtifactsFromComponentsJson $componentsJsonContent
    $regKeys = GetRegKeysToApply $windowsSettingsContent
    $baseVersion =  GetWindowsBaseVersion -windowsSku $windowsSku -windowsSettingsContent $windowsSettingsContent
    $baseVersionBlock = $windowsSettingsContent.WindowsBaseVersions."$windowsSku"

    # GetAllCachedThings backs vhdbuilder/scripts/windows/generate_cached_stuff_list.ps1, which the
    # check-windows-packages-change.yml workflow runs on every PR and posts as a public GitHub PR
    # comment. Calling this here keeps the validation side effect - a windowsDownloadRequiresAzCopy
    # package with a query-string/SAS URL still fails this workflow loudly - and also makes changes
    # to the managed-identity AzCopy path visible in the generated diff output.
    $azCopyDownloadUrls = GetAzCopyDownloadUrlsFromComponentsJson $componentsJsonContent
    foreach ($url in ($azCopyDownloadUrls.Keys | Sort-Object)) {
        $items += "AzCopy required: $url"
    }

    # Always emitted (not just when true) so a transition in either direction shows up as a diff.
    # This mirrors compute_msi_resource_strings' whole-document scan, which isn't scoped to the
    # current $windowsSku, unlike the "AzCopy required" URLs above.
    $items += "Windows VHD build managed identity required (windowsDownloadRequiresAzCopy present anywhere in components.json): $(ComponentsJsonHasAnyWindowsDownloadRequiresAzCopy $componentsJsonContent)"

    $items += "Windows ${windowsSku} base version: ${baseVersion}"
    if ($null -ne $baseVersionBlock) {
        $items += "Windows ${windowsSku} base image sku: $($baseVersionBlock.base_image_sku)"
        $items += "Windows ${windowsSku} os disk size: $($baseVersionBlock.os_disk_size)"

        if (-not [string]::IsNullOrEmpty($baseVersionBlock.base_image_publisher)) {
            $items += "Windows ${windowsSku} base image publisher: $($baseVersionBlock.base_image_publisher)"
        }
        if (-not [string]::IsNullOrEmpty($baseVersionBlock.base_image_offer)) {
            $items += "Windows ${windowsSku} base image offer: $($baseVersionBlock.base_image_offer)"
        }
    }

    $patchInfo = GetPatchInfo -windowsSku $windowsSku -windowsSettingsContent $windowsSettingsContent
    if ($null -ne $patchInfo -and $patchInfo.Count -gt 0) {
        foreach ($patch in $patchInfo) {
            if ($patch.windowsDownloadRequiresAzCopy) {
                $items += "Windows ${windowsSku} patch: managed identity download"
                continue
            }
            $items += "Windows ${windowsSku} patch: $($patch.id) $($patch.url)"
        }
    }

    foreach ($packageName in $packages.keys) {
        foreach ($package in $packages[$packageName]) {
            $items += $packageName + ": " + $package
        }
    }

    foreach ($package in $componentsJsonContent.Packages) {
        $downloadLocation = $package.windowsDownloadLocation
        if ([string]::IsNullOrEmpty($downloadLocation)) {
            continue
        }

        $part = GetWindowsDownloadPartForPackage $package
        if ($null -eq $part -or $null -eq $part.versionsV2 -or $part.versionsV2.Count -eq 0) {
            continue
        }

        $downloadUrl = $part.windowsDownloadUrl
        if ([string]::IsNullOrEmpty($downloadUrl)) {
            $downloadUrl = $part.downloadUrl
        }
        if ([string]::IsNullOrEmpty($downloadUrl)) {
            continue
        }

        $latestVersion = $part.versionsV2[0].latestVersion
        $defaultPackageUrl = ReplaceVarsInUrl -versionString $latestVersion -stringToReplace $downloadUrl
        $packageIdentifier = if ([string]::IsNullOrEmpty($package.name)) { $downloadLocation } else { $package.name }
        $items += "Windows ${windowsSku} package ${packageIdentifier} default: ${defaultPackageUrl}"
    }

    foreach ($ociArtifactName in $ociArtifacts.keys) {
        foreach ($ociArtifact in $ociArtifacts[$ociArtifactName]) {
            $items += $ociArtifactName + ": " + $ociArtifact
        }
    }

    foreach ($regKey in $regKeys) {
        $items += $regKey.Path + "\" + $regKey.Name + "=" + $regKey.Value
    }

    return ($items | Sort-Object -Unique )
}
