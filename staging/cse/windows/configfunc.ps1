. $PSScriptRoot\helpers.ps1

# Set the service telemetry GUID. This is used with Windows Analytics https://docs.microsoft.com/en-us/sccm/core/clients/manage/monitor-windows-analytics
function Set-TelemetrySetting
{
    Param(
        [Parameter(Mandatory=$true)][string]
        $WindowsTelemetryGUID
    )
    Logs-To-Event -TaskName "AKS.WindowsCSE.SetTelemetrySetting" -TaskMessage "Start to apply telemetry data setting. WindowsTelemetryGUID: $global:WindowsTelemetryGUID"
    Set-ItemProperty -Path "HKLM:\Software\Microsoft\Windows\CurrentVersion\Policies\DataCollection" -Name "CommercialId" -Value $WindowsTelemetryGUID -Force
}

# Resize the system partition to the max available size. Azure can resize a managed disk, but the VM still needs to extend the partition boundary
# This approach was recommended by the Windows Storage team to avoid performance delay when calling Get-PartitionSupportedSize
function Resize-OSDrive
{
    Logs-To-Event -TaskName "AKS.WindowsCSE.ResizeOSDrive" -TaskMessage "Start to resize os drive if possible"
    try {
        $osDrive = ((Get-WmiObject Win32_OperatingSystem -ErrorAction Stop).SystemDrive).TrimEnd(":")

        # Ensure the OS volume needs to be expanded, diskpart will fail if the partition is already expanded
        $osDisk = Get-Partition -DriveLetter $osDrive | Get-Disk
        if ($osDisk.Size - $osDisk.AllocatedSize -gt 1GB)
        {
            Write-Log "Expanding the OS volume"
            # Create a diskpart script (text file) that will select the OS volume, extend it and exit.
            $diskpartScriptPath = [String]::Format("{0}\\diskpart_extendOSVol.script", $env:temp)
            [String]::Format("select volume {0}`nextend`nexit", $osDrive) | Out-File -Encoding "UTF8" $diskpartScriptPath
            $diskpartOutput = & diskpart.exe /s $diskpartScriptPath 2>&1
            $diskpartExitCode = $LASTEXITCODE
            Write-Log "diskpart.exe returned exit code $diskpartExitCode. Output: $diskpartOutput"
            Remove-Item -Path $diskpartScriptPath -Force

            if ($diskpartExitCode -ne 0)
            {
                # DiskPart also fails if something else, such as the VHD's startup task, expanded the volume after the check above.
                # Continue only if the same disk is at least as large as before, the OS partition reaches its end within
                # the 1GB tolerance above, and the filesystem fills that partition.
                $isExpanded = $false
                try {
                    Update-HostStorageCache -ErrorAction Stop
                    $newPartition = Get-Partition -DriveLetter $osDrive -ErrorAction Stop
                    $newDisk = $newPartition | Get-Disk -ErrorAction Stop
                    $newVolume = Get-Volume -DriveLetter $osDrive -ErrorAction Stop
                    $recheckResult = "Disk size: $($newDisk.Size), allocated: $($newDisk.AllocatedSize), partition offset: $($newPartition.Offset), partition size: $($newPartition.Size), filesystem size: $($newVolume.Size), allocation unit: $($newVolume.AllocationUnitSize)"

                    # PowerShell treats a missing value as 0 in arithmetic, so require every value explicitly.
                    $knownSizes = $newDisk.Size, $newDisk.AllocatedSize, $newPartition.Offset, $newPartition.Size, $newVolume.Size, $newVolume.AllocationUnitSize | Where-Object { $_ -gt 0 }
                    $sizeAfterPartition = $newDisk.Size - ($newPartition.Offset + $newPartition.Size)
                    # NTFS uses whole allocation units and leaves the last sector for its backup boot sector,
                    # so it ends at most one allocation unit before its partition.
                    $sizeAfterFilesystem = $newPartition.Size - $newVolume.Size
                    $isExpanded = $knownSizes.Count -eq 6 -and
                        $newDisk.UniqueId -and $newDisk.UniqueId -eq $osDisk.UniqueId -and
                        $newDisk.Size -ge $osDisk.Size -and
                        $newDisk.Size - $newDisk.AllocatedSize -le 1GB -and
                        $sizeAfterPartition -ge 0 -and $sizeAfterPartition -le 1GB -and
                        $sizeAfterFilesystem -ge 0 -and $sizeAfterFilesystem -le $newVolume.AllocationUnitSize
                } catch {
                    $recheckResult = "Failed to recheck the OS volume: $_"
                }

                # The CSE status keeps fewer than 200 characters of the error, so skip the DiskPart banner.
                $diskpartError = ($diskpartOutput | Where-Object { "$_".Trim() } | Select-Object -Last 3) -join " "
                $resizeResult = "diskpart.exe (exit code $diskpartExitCode): $diskpartError $recheckResult"
                if ($isExpanded) {
                    Logs-To-Event -TaskName "AKS.WindowsCSE.ResizeOSDrive" -TaskMessage "The OS volume is already expanded. Ignored failure of $resizeResult"
                } else {
                    Set-ExitCode -ExitCode $global:WINDOWS_CSE_ERROR_RESIZE_OS_DRIVE -ErrorMessage "Exhausted retries for $resizeResult"
                }
            }
        } else {
            Write-Log "No need to expand the OS volume due to ScheduledTask executed before CSE."
        }
    } catch {
        Set-ExitCode -ExitCode $global:WINDOWS_CSE_ERROR_RESIZE_OS_DRIVE -ErrorMessage "Failed to resize os drive. Error: $_"
    }
}

# https://docs.microsoft.com/en-us/powershell/module/storage/new-partition
function Initialize-DataDisks
{
    Logs-To-Event -TaskName "AKS.WindowsCSE.InitializeDataDisks" -TaskMessage "Start to initialize data disks"
    Get-Disk | Where-Object PartitionStyle -eq 'raw' | Initialize-Disk -PartitionStyle MBR -PassThru | New-Partition -UseMaximumSize -AssignDriveLetter | Format-Volume -FileSystem NTFS -Force
}

# Set the Internet Explorer to use the latest rendering mode on all sites
# https://docs.microsoft.com/en-us/windows-hardware/customize/desktop/unattend/microsoft-windows-ie-internetexplorer-intranetcompatibilitymode
# (This only affects installations with UI)
function Set-Explorer
{
    Logs-To-Event -TaskName "AKS.WindowsCSE.SetExplorer" -TaskMessage "Start to disable Internet Explorer compat mode and set homepage"

    New-Item -Path HKLM:"\\SOFTWARE\\Policies\\Microsoft\\Internet Explorer"
    New-Item -Path HKLM:"\\SOFTWARE\\Policies\\Microsoft\\Internet Explorer\\BrowserEmulation"
    New-ItemProperty -Path HKLM:"\\SOFTWARE\\Policies\\Microsoft\\Internet Explorer\\BrowserEmulation" -Name IntranetCompatibilityMode -Value 0 -Type DWord
    New-Item -Path HKLM:"\\SOFTWARE\\Policies\\Microsoft\\Internet Explorer\\Main"
    New-ItemProperty -Path HKLM:"\\SOFTWARE\\Policies\\Microsoft\\Internet Explorer\\Main" -Name "Start Page" -Type String -Value http://bing.com
}

# Deprecated no-op: nodes keep the pagefile configuration Azure sets at provisioning.
# The old 8096 MB setting only took effect after a reboot, which CSE does not do on most nodes.
# Kept because older CSE templates still call it and use the CSE package cached on newer VHDs.
# The event shows when those callers are gone and the function can be deleted.
function Adjust-PageFileSize()
{
    Logs-To-Event -TaskName "AKS.WindowsCSE.AdjustPageFileSize" -TaskMessage "Skip adjusting pagefile size: deprecated"
}

function Adjust-DynamicPortRange()
{
    Logs-To-Event -TaskName "AKS.WindowsCSE.AdjustDynamicPortRange" -TaskMessage "Start to adjust dynamic port range"

    # Kube-proxy reserves 63 ports per service which limits clusters with Windows nodes
    # to ~225 services if default port reservations are used.
    # https://docs.microsoft.com/en-us/virtualization/windowscontainers/kubernetes/common-problems#load-balancers-are-plumbed-inconsistently-across-the-cluster-nodes
    # Kube-proxy load balancing should be set to DSR mode when it releases with future versions of the OS
    #
    # The fix which reduces dynamic port usage is still needed for DSR mode
    # Update the range to avoid that it conflicts with NodePort range (30000 - 32767)
    if ($global:EnableIncreaseDynamicPortRange) {
        # UDP port 65330 is excluded in vhdbuilder/packer/windows/configure-windows-vhd.ps1 since it may fail when it is set in provisioning nodes
        Invoke-Executable -Executable "netsh.exe" -ArgList @("int", "ipv4", "set", "dynamicportrange", "tcp", "16385", "49151") -ExitCode $global:WINDOWS_CSE_ERROR_SET_TCP_DYNAMIC_PORT_RANGE
        Invoke-Executable -Executable "netsh.exe" -ArgList @("int", "ipv4", "add", "excludedportrange", "tcp", "30000", "2768") -ExitCode $global:WINDOWS_CSE_ERROR_SET_TCP_EXCLUDE_PORT_RANGE
        Invoke-Executable -Executable "netsh.exe" -ArgList @("int", "ipv4", "set", "dynamicportrange", "udp", "16385", "49151") -ExitCode $global:WINDOWS_CSE_ERROR_SET_UDP_DYNAMIC_PORT_RANGE
        Invoke-Executable -Executable "netsh.exe" -ArgList @("int", "ipv4", "add", "excludedportrange", "udp", "30000", "2768") -ExitCode $global:WINDOWS_CSE_ERROR_SET_UDP_EXCLUDE_PORT_RANGE
    } else {
        Invoke-Executable -Executable "netsh.exe" -ArgList @("int", "ipv4", "set", "dynamicportrange", "tcp", "33000", "32536") -ExitCode $global:WINDOWS_CSE_ERROR_SET_TCP_DYNAMIC_PORT_RANGE
    }
}

# TODO: should this be in this PR?
# Service start actions. These should be split up later and included in each install step
function Update-ServiceFailureActions
{
    Logs-To-Event -TaskName "AKS.WindowsCSE.UpdateServiceFailureActions" -TaskMessage "Start to update service failure actions"

    sc.exe failure "kubelet" actions= restart/60000/restart/60000/restart/60000 reset= 900
    if ($LASTEXITCODE -ne 0) { throw "sc.exe failed to set failure actions for kubelet (exit code $LASTEXITCODE)" }
    sc.exe failure "kubeproxy" actions= restart/60000/restart/60000/restart/60000 reset= 900
    if ($LASTEXITCODE -ne 0) { throw "sc.exe failed to set failure actions for kubeproxy (exit code $LASTEXITCODE)" }
    sc.exe failure "containerd" actions= restart/60000/restart/60000/restart/60000 reset= 900
    if ($LASTEXITCODE -ne 0) { throw "sc.exe failed to set failure actions for containerd (exit code $LASTEXITCODE)" }
}

function Add-SystemPathEntry
{
    Param(
        [Parameter(Mandatory = $true)][string]
        $Directory
    )
    # update the path variable if it doesn't have the needed paths
    $path = [Environment]::GetEnvironmentVariable("Path", [EnvironmentVariableTarget]::Machine)
    $updated = $false
    if(-not ($path -match $Directory.Replace("\","\\")+"(;|$)"))
    {
        $path += ";"+$Directory
        $updated = $true
    }
    if($updated)
    {
        Write-Log "Updating path, added $Directory"
        [Environment]::SetEnvironmentVariable("Path", $path, [EnvironmentVariableTarget]::Machine)
        $env:Path = [System.Environment]::GetEnvironmentVariable("Path","Machine") + ";" + [System.Environment]::GetEnvironmentVariable("Path","User")
    }
}

function Enable-FIPSMode
{
    Param(
        [Parameter(Mandatory = $true)][bool]
        $FipsEnabled
    )

    Logs-To-Event -TaskName "AKS.WindowsCSE.EnableFIPSMode" -TaskMessage "Start to enable FIPS mode: $FipsEnabled."
    if ( $FipsEnabled ) {
        Write-Log "Set the registry to enable fips-mode"
        Set-ItemProperty -Path "HKLM:\System\CurrentControlSet\Control\Lsa\FipsAlgorithmPolicy" -Name "Enabled" -Value 1 -Type DWORD -Force
    }
    else
    {
        Write-Log "Leave FipsAlgorithmPolicy as it is."
    }
}

function Enable-Privilege {
    param($Privilege)
    $Definition = @'
  using System;
  using System.Runtime.InteropServices;
  public class AdjPriv {
    [DllImport("advapi32.dll", ExactSpelling = true, SetLastError = true)]
    internal static extern bool AdjustTokenPrivileges(IntPtr htok, bool disall,
      ref TokPriv1Luid newst, int len, IntPtr prev, IntPtr rele);
    [DllImport("advapi32.dll", ExactSpelling = true, SetLastError = true)]
    internal static extern bool OpenProcessToken(IntPtr h, int acc, ref IntPtr phtok);
    [DllImport("advapi32.dll", SetLastError = true)]
    internal static extern bool LookupPrivilegeValue(string host, string name,
      ref long pluid);
    [StructLayout(LayoutKind.Sequential, Pack = 1)]
    internal struct TokPriv1Luid {
      public int Count;
      public long Luid;
      public int Attr;
    }
    internal const int SE_PRIVILEGE_ENABLED = 0x00000002;
    internal const int TOKEN_QUERY = 0x00000008;
    internal const int TOKEN_ADJUST_PRIVILEGES = 0x00000020;
    public static bool EnablePrivilege(long processHandle, string privilege) {
      bool retVal;
      TokPriv1Luid tp;
      IntPtr hproc = new IntPtr(processHandle);
      IntPtr htok = IntPtr.Zero;
      retVal = OpenProcessToken(hproc, TOKEN_ADJUST_PRIVILEGES | TOKEN_QUERY,
        ref htok);
      tp.Count = 1;
      tp.Luid = 0;
      tp.Attr = SE_PRIVILEGE_ENABLED;
      retVal = LookupPrivilegeValue(null, privilege, ref tp.Luid);
      retVal = AdjustTokenPrivileges(htok, false, ref tp, 0, IntPtr.Zero,
        IntPtr.Zero);
      return retVal;
    }
  }
'@
    $ProcessHandle = (Get-Process -id $pid).Handle
    $type = Add-Type $definition -PassThru
    $type[0]::EnablePrivilege($processHandle, $Privilege)
}

function Test-GmsaPluginRegistry {
    try {
        $interfacePath = "HKLM:\SOFTWARE\Classes\Interface\{6ECDA518-2010-4437-8BC3-46E752B7B172}"
        $proxyStubPath = "$interfacePath\ProxyStubClsid32"
        $appIdPath = "HKLM:\SOFTWARE\Classes\AppID\{557110E1-88BC-4583-8281-6AAC6F708584}"
        $classPath = "HKLM:\SOFTWARE\Classes\CLSID\{CCC2A336-D7F3-4818-A213-272B7924213E}"
        $inprocServerPath = "$classPath\InprocServer32"
        $ccgClassPath = "HKLM:\SYSTEM\CurrentControlSet\Control\CCG\COMClasses\{CCC2A336-D7F3-4818-A213-272B7924213E}"
        $expectedPluginPath = [Io.path]::Combine($env:SystemRoot, "System32", "CCGAKVPlugin.dll")
        $expectedPermissionHex = "01000480440000005400000000000000140000000200300002000000000014000B000000010100000000000512000000000014000B00000001010000000000050B0000000102000000000005200000002002000001020000000000052000000020020000"
        $accessPermission = Get-ItemPropertyValue -Path $appIdPath -Name "AccessPermission"
        $launchPermission = Get-ItemPropertyValue -Path $appIdPath -Name "LaunchPermission"
        $accessPermissionHex = [BitConverter]::ToString([byte[]]$accessPermission).Replace("-", "")
        $launchPermissionHex = [BitConverter]::ToString([byte[]]$launchPermission).Replace("-", "")

        return (Test-Path $interfacePath) `
            -and (Get-ItemPropertyValue -Path $interfacePath -Name "(default)") -eq "ICcgDomainAuthCredentials" `
            -and (Test-Path $proxyStubPath) `
            -and (Get-ItemPropertyValue -Path $proxyStubPath -Name "(default)") -eq "{A6FF50C0-56C0-71CA-5732-BED303A59628}" `
            -and (Test-Path $appIdPath) `
            -and $accessPermissionHex -eq $expectedPermissionHex `
            -and $launchPermissionHex -eq $expectedPermissionHex `
            -and (Get-ItemPropertyValue -Path $appIdPath -Name "DllSurrogate") -eq "" `
            -and (Test-Path $classPath) `
            -and (Get-ItemPropertyValue -Path $classPath -Name "AppID") -eq "{557110E1-88BC-4583-8281-6AAC6F708584}" `
            -and (Test-Path $inprocServerPath) `
            -and (Get-ItemPropertyValue -Path $inprocServerPath -Name "(default)") -eq $expectedPluginPath `
            -and (Get-ItemPropertyValue -Path $inprocServerPath -Name "ThreadingModel") -eq "Both" `
            -and (Test-Path -Path $expectedPluginPath -PathType Leaf) `
            -and (Test-Path $ccgClassPath) `
            -and (Get-ItemPropertyValue -Path $ccgClassPath -Name "(default)") -eq ""
    } catch {
        Write-Log "Failed to validate GMSA plugin registry values: $_"
        return $false
    }
}

function Set-GmsaPluginRegistryKeyPermission {
    Param(
        [Parameter(Mandatory=$true)]
        [String] $RegistryKeyPath
    )

    $owner = [System.Security.Principal.NTAccount]"BUILTIN\Administrators"
    $key = $null

    try {
        $key = [Microsoft.Win32.Registry]::LocalMachine.OpenSubKey(
            $RegistryKeyPath,
            [Microsoft.Win32.RegistryKeyPermissionCheck]::ReadWriteSubTree,
            [System.Security.AccessControl.RegistryRights]::TakeOwnership)
        if ($null -eq $key) {
            Write-Log "GMSA plugin registry key '$RegistryKeyPath' does not exist; reg.exe will create it"
            return
        }

        $acl = $key.GetAccessControl()
        $acl.SetOwner($owner)
        $key.SetAccessControl($acl)
        $key.Dispose()
        $key = $null

        $key = [Microsoft.Win32.Registry]::LocalMachine.OpenSubKey(
            $RegistryKeyPath,
            [Microsoft.Win32.RegistryKeyPermissionCheck]::ReadWriteSubTree,
            [System.Security.AccessControl.RegistryRights]::ChangePermissions)
        $acl = $key.GetAccessControl()
        $rule = New-Object System.Security.AccessControl.RegistryAccessRule(
            $owner,
            [System.Security.AccessControl.RegistryRights]::FullControl,
            [System.Security.AccessControl.InheritanceFlags]::ContainerInherit,
            [System.Security.AccessControl.PropagationFlags]::None,
            [System.Security.AccessControl.AccessControlType]::Allow)
        $acl.SetAccessRule($rule)
        $key.SetAccessControl($acl)
    } finally {
        if ($null -ne $key) {
            $key.Dispose()
        }
    }
}

function Repair-GmsaPluginRegistryPermissions {
    $registryKeyPaths = @(
        "SOFTWARE\Classes\Interface\{6ECDA518-2010-4437-8BC3-46E752B7B172}",
        "SOFTWARE\Classes\AppID\{557110E1-88BC-4583-8281-6AAC6F708584}",
        "SOFTWARE\Classes\CLSID\{CCC2A336-D7F3-4818-A213-272B7924213E}",
        "SYSTEM\CurrentControlSet\Control\CCG\COMClasses"
    )

    $repairFailures = @()
    foreach ($registryKeyPath in $registryKeyPaths) {
        try {
            Set-GmsaPluginRegistryKeyPermission -RegistryKeyPath $registryKeyPath
        } catch {
            $repairFailure = "${registryKeyPath}: $_"
            Write-Log "Failed to repair GMSA plugin registry key permissions for '$registryKeyPath': $_"
            $repairFailures += $repairFailure
        }
    }

    return $repairFailures
}

function Import-GmsaPluginRegistry {
    Param(
        [Parameter(Mandatory=$true)]
        [String] $RegistryFilePath
    )

    Write-Log "Setting the appropriate GMSA plugin registry values"
    $registryImportOutput = & reg.exe import $RegistryFilePath 2>&1
    $registryImportExitCode = $LASTEXITCODE

    if (Test-GmsaPluginRegistry) {
        if ($registryImportExitCode -ne 0) {
            Write-Log "reg.exe import returned exit code $registryImportExitCode, but the GMSA plugin registry values are valid. Output: $registryImportOutput"
        }
        return
    }

    Write-Log "reg.exe import did not produce a valid GMSA plugin registration; repairing plugin registry permissions before retry"
    try {
        $repairFailures = @(Repair-GmsaPluginRegistryPermissions)
    } catch {
        $repairFailures = @("Unexpected permission repair failure: $_")
        Write-Log $repairFailures[0]
    }

    $retryImportOutput = & reg.exe import $RegistryFilePath 2>&1
    $retryImportExitCode = $LASTEXITCODE
    if (Test-GmsaPluginRegistry) {
        if ($retryImportExitCode -ne 0) {
            Write-Log "reg.exe import retry returned exit code $retryImportExitCode, but the GMSA plugin registry values are valid. Output: $retryImportOutput"
        }
        return
    }

    $repairFailureMessage = if ($repairFailures.Count -gt 0) {
        " Permission repair failures: $($repairFailures -join '; ')."
    } else {
        ""
    }
    Set-ExitCode `
        -ExitCode $global:WINDOWS_CSE_ERROR_GMSA_SET_REGISTRY_VALUES `
        -ErrorMessage "Failed to validate GMSA plugin registration after reg.exe import '$RegistryFilePath' returned exit code $registryImportExitCode and retry returned exit code $retryImportExitCode. Initial output: $registryImportOutput. Retry output: $retryImportOutput.$repairFailureMessage"
}

function Install-GmsaPlugin {
    Param(
        [Parameter(Mandatory=$true)]
        [String] $GmsaPackageUrl
    )
    Logs-To-Event -TaskName "AKS.WindowsCSE.InstallGmsaPlugin" -TaskMessage "Start to install Windows gmsa package. WindowsGmsaPackageUrl: $global:WindowsGmsaPackageUrl"

    $tempInstallPackageFoler = [Io.path]::Combine($env:TEMP, "CCGAKVPlugin")
    $tempPluginZipFile = [Io.path]::Combine($ENV:TEMP, "gmsa.zip")

    Write-Log "Getting the GMSA plugin package"
    DownloadFileOverHttp -Url $GmsaPackageUrl -DestinationPath $tempPluginZipFile -ExitCode $global:WINDOWS_CSE_ERROR_DOWNLOAD_GMSA_PACKAGE
    AKS-Expand-Archive -Path $tempPluginZipFile -DestinationPath $tempInstallPackageFoler
    Remove-Item -Path $tempPluginZipFile -Force

    # Copy the plugin DLL file.
    Write-Log "Installing the GMSA plugin"
    Copy-Item -Force -Path "$tempInstallPackageFoler\CCGAKVPlugin.dll" -Destination "${env:SystemRoot}\System32\"

    # Enable the PowerShell privilege to set the registry permissions.
    Write-Log "Enabling the PowerShell privilege"
    $enablePrivilegeResponse=$false
    for($i = 0; $i -lt 10; $i++) {
        Write-Log "Retry $i : Trying to enable the PowerShell privilege"
        $enablePrivilegeResponse = Enable-Privilege -Privilege "SeTakeOwnershipPrivilege"
        if ($enablePrivilegeResponse) {
            break
        }
        Start-Sleep 1
    }
    if(!$enablePrivilegeResponse) {
        Set-ExitCode -ExitCode $global:WINDOWS_CSE_ERROR_GMSA_ENABLE_POWERSHELL_PRIVILEGE -ErrorMessage "Failed to enable the PowerShell privilege."
    }

    # Set the registry permissions.
    Write-Log "Setting GMSA plugin registry permissions"
    try {
        Set-GmsaPluginRegistryKeyPermission -RegistryKeyPath "SYSTEM\CurrentControlSet\Control\CCG\COMClasses"
    } catch {
        Set-ExitCode -ExitCode $global:WINDOWS_CSE_ERROR_GMSA_SET_REGISTRY_PERMISSION -ErrorMessage "Failed to set GMSA plugin registry permissions. $_"
    }

    Import-GmsaPluginRegistry -RegistryFilePath "$tempInstallPackageFoler\registerplugin.reg"

    # Enable the logging manifest.
    Write-Log "Importing the CCGEvents manifest file"
    wevtutil.exe im "$tempInstallPackageFoler\CCGEvents.man"
    if ($LASTEXITCODE) {
        Set-ExitCode -ExitCode $global:WINDOWS_CSE_ERROR_GMSA_IMPORT_CCGEVENTS -ErrorMessage "Failed to import the CCGEvents.man manifest file. $LASTEXITCODE"
    }

    # Enable the CCGAKVPlugin logging manifest.
    # Introduced since v1.1.3
    if (Test-Path -Path "$tempInstallPackageFoler\CCGAKVPluginEvents.man" -PathType Leaf) {
        Write-Log "Importing the CCGAKVPluginEvents manifest file"
        wevtutil.exe im "$tempInstallPackageFoler\CCGAKVPluginEvents.man"
        if ($LASTEXITCODE) {
            Set-ExitCode -ExitCode $global:WINDOWS_CSE_ERROR_GMSA_IMPORT_CCGAKVPPLUGINEVENTS -ErrorMessage "Failed to import the CCGAKVPluginEvents.man manifest file. $LASTEXITCODE"
        }
    } else {
        Write-Log "CCGAKVPluginEvents.man does not exist in the package"
    }

    Write-Log "Removing $tempInstallPackageFoler"
    Remove-Item -Path $tempInstallPackageFoler -Force -Recurse

    Write-Log "Successfully installed the GMSA plugin"
}

function Config-CredentialProvider {
    Param(
        [Parameter(Mandatory=$true)][string]
        $KubeDir,
        [Parameter(Mandatory=$true)][string]
        $CredentialProviderConfPath,
        [Parameter(Mandatory = $false)][string]
        $CustomCloudContainerRegistryDNSSuffix
    )

    Write-Log "Configuring kubelet credential provider"
    $azureConfigFile = [io.path]::Combine("$KubeDir", "azure.json")

    $credentialProviderConfig = @"
apiVersion: kubelet.config.k8s.io/v1
kind: CredentialProviderConfig
providers:
  - name: acr-credential-provider
    matchImages:
      - "*.azurecr.io"
      - "*.azurecr.cn"
      - "*.azurecr.de"
      - "*.azurecr.us"
      - "*.*.geo.azurecr.io"
      - "*.*.geo.azurecr.cn"
      - "*.*.geo.azurecr.de"
      - "*.*.geo.azurecr.us"
    defaultCacheDuration: "10m"
    apiVersion: credentialprovider.kubelet.k8s.io/v1
    args:
      - $azureConfigFile
"@

    if (![string]::IsNullOrEmpty($CustomCloudContainerRegistryDNSSuffix)) {
        $credentialProviderConfig = @"
apiVersion: kubelet.config.k8s.io/v1
kind: CredentialProviderConfig
providers:
  - name: acr-credential-provider
    matchImages:
      - "*.azurecr.io"
      - "*.azurecr.cn"
      - "*.azurecr.de"
      - "*.azurecr.us"
      - "*.*.geo.azurecr.io"
      - "*.*.geo.azurecr.cn"
      - "*.*.geo.azurecr.de"
      - "*.*.geo.azurecr.us"
      - "*$CustomCloudContainerRegistryDNSSuffix"
    defaultCacheDuration: "10m"
    apiVersion: credentialprovider.kubelet.k8s.io/v1
    args:
      - $azureConfigFile
"@
    }
    $credentialProviderConfig | Out-File -encoding ASCII -filepath "$CredentialProviderConfPATH"
}

function Validate-CredentialProviderConfigFlags {
    function get-KubeletFlagValue {
        Param(
            [Parameter(Mandatory=$true)][string]
            $KubeletConfigArg
        )
        $splitResult=($KubeletConfigArg -split "=")
        if ($splitResult.Length -ne 2 -or [string]::IsNullOrEmpty($splitResult[1])){
            Set-ExitCode -ExitCode $global:WINDOWS_CSE_ERROR_CREDENTIAL_PROVIDER_CONFIG -ErrorMessage "Failed to get kubelet flag value from flag $KubeletConfigArg"
        }
        return $splitResult[1]
    }
    ForEach ($kubeletConfigArg in $global:KubeletConfigArgs){
        if ($kubeletConfigArg -like "--image-credential-provider-config=*") {
            $global:credentialProviderConfigPath=get-KubeletFlagValue -KubeletConfigArg $kubeletConfigArg
        }
        if ($kubeletConfigArg -like "--image-credential-provider-bin-dir=*") {
            $global:credentialProviderBinDir=get-KubeletFlagValue -KubeletConfigArg $kubeletConfigArg
        }
    }

    # Both flags should be set to enable out of tree credential provider or not set at the same time to disable it.
    if ([string]::IsNullOrEmpty($credentialProviderConfigPath) -xor [string]::IsNullOrEmpty($credentialProviderBinDir)) {
        Set-ExitCode -ExitCode $global:WINDOWS_CSE_ERROR_CREDENTIAL_PROVIDER_CONFIG -ErrorMessage "Not all credential provider flags are configured: --image-credential-provider-config=$credentialProviderConfigPath, --image-credential-provider-bin-dir=$credentialProviderBinDir"
    }
}

# Returns $null for malformed or incompatible package versions so resolvers can skip them.
function ConvertTo-DalecCredentialProviderVersion {
    Param(
        [Parameter(Mandatory=$true)][AllowNull()][AllowEmptyString()][string]$PackageVersion,
        [Parameter(Mandatory=$true)][version]$KubeVersion
    )
    $match = [regex]::Match($PackageVersion, '\A(?<version>(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*))-(?<revision>0|[1-9][0-9]*)\z')
    # A four-part System.Version compares patch and package revision numerically.
    $candidateVersion = $null
    if (-not $match.Success -or
        -not [version]::TryParse("$($match.Groups['version'].Value).$($match.Groups['revision'].Value)", [ref]$candidateVersion) -or
        $candidateVersion.Major -ne $KubeVersion.Major -or $candidateVersion.Minor -ne $KubeVersion.Minor) {
        return $null
    }
    return $candidateVersion
}

function Resolve-DalecCredentialProviderPackage {
    <#
    .SYNOPSIS
    Selects a cached Dalec credential provider ZIP for k8s >= 1.33, consulting
    baked metadata for a download only when no matching archive is cached.
    Matches the Kubernetes major/minor and selects the highest patch, then package revision.
    Returns $null when neither source applies; cache access errors throw.
    #>
    Param(
        [Parameter(Mandatory=$true)][string]$KubeBinariesVersion
    )

    $kubeVersion = $null
    if (-not [version]::TryParse($KubeBinariesVersion.TrimStart('v'), [ref]$kubeVersion)) {
        Write-Log "Invalid Kubernetes version '$KubeBinariesVersion'; cannot select a cached Dalec credential provider, falling back to RP URL"
        return $null
    }
    if ($kubeVersion -lt [version]"1.33.0") {
        Write-Log "Kubernetes $KubeBinariesVersion is below the Dalec credential provider gate; using RP URL"
        return $null
    }

    # PROCESSOR_ARCHITEW6432 identifies the native architecture in a 32-bit process.
    $architecture = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
    if ($architecture -ne 'AMD64') {
        Write-Log "No supported cached Dalec credential provider architecture for '$architecture'; falling back to RP URL"
        return $null
    }
    $files = @()
    if ([string]::IsNullOrEmpty($global:CacheDir)) {
        Write-Log "Dalec credential provider cache root is not configured; checking baked metadata"
    } else {
        $cacheDir = Join-Path $global:CacheDir 'azure-acr-credential-provider'
        try {
            if (Test-Path -LiteralPath $cacheDir -PathType Container -ErrorAction Stop) {
                $files = Get-ChildItem -LiteralPath $cacheDir -File -ErrorAction Stop
            } else {
                Write-Log "Dalec credential provider cache directory '$cacheDir' is missing; checking baked metadata"
            }
        } catch {
            throw "Failed to inspect Dalec credential provider cache '$cacheDir': $_"
        }
    }

    $selectedFile = $null
    $selectedVersion = $null
    $selectedPackageVersion = $null
    foreach ($file in $files) {
        $match = [regex]::Match($file.Name, '\Aazure-acr-credential-provider_(?<packageVersion>.+)_amd64\.zip\z')
        if ($file.PSIsContainer -or -not $match.Success) {
            continue
        }
        $candidateVersion = ConvertTo-DalecCredentialProviderVersion -PackageVersion $match.Groups['packageVersion'].Value -KubeVersion $kubeVersion
        if ($null -eq $candidateVersion) {
            continue
        }
        if ($null -eq $selectedVersion -or $candidateVersion -gt $selectedVersion) {
            $selectedVersion = $candidateVersion
            $selectedFile = $file.FullName
            $selectedPackageVersion = $match.Groups['packageVersion'].Value
        }
    }
    if ($null -eq $selectedFile) {
        Write-Log "No cached Dalec credential provider for Kubernetes $($kubeVersion.Major).$($kubeVersion.Minor) on $architecture; checking baked metadata"
        return Resolve-DalecCredentialProviderPackageFromMetadata -KubeVersion $kubeVersion
    }
    Write-Log "Selected cached Dalec credential provider v$selectedPackageVersion from '$selectedFile'"
    return @{
        Version = $selectedPackageVersion
        CachedFile = $selectedFile
    }
}

# Called only after cache discovery misses, so cached packages do not depend on metadata.
function Resolve-DalecCredentialProviderPackageFromMetadata {
    Param(
        [Parameter(Mandatory=$true)][version]$KubeVersion
    )
    $metadataPath = 'c:\k\components.json'
    if (-not (Test-Path -LiteralPath $metadataPath -PathType Leaf -ErrorAction Stop)) {
        Write-Log "Dalec credential provider metadata not found at '$metadataPath'; falling back to RP URL"
        return $null
    }
    $content = Get-Content -LiteralPath $metadataPath -ErrorAction Stop | Out-String
    try {
        $metadata = $content | ConvertFrom-Json -ErrorAction Stop
    } catch [System.ArgumentException] {
        Write-Log "Invalid Dalec credential provider metadata in '$metadataPath'; falling back to RP URL. Error: $_"
        return $null
    }
    # On older VHDs the canonical name refers to tarballs, not Dalec ZIPs.
    $package = $metadata.Packages | Where-Object {
        $_.name -eq 'azure-acr-credential-provider' -and
        $_.downloadURIs.windows.default.downloadURL -like '*_amd64.zip'
    } | Select-Object -First 1
    if ($null -eq $package.downloadURIs.windows.default) {
        $package = $metadata.Packages | Where-Object { $_.name -eq 'azure-acr-credential-provider-pmc' } | Select-Object -First 1
    }
    if ($null -eq $package.downloadURIs.windows.default) {
        $package = $metadata.Packages | Where-Object { $_.name -eq 'windows credential provider dalec' } | Select-Object -First 1
    }
    $windowsPackage = $package.downloadURIs.windows.default
    $selectedVersion = $null
    $selectedPackageVersion = $null
    foreach ($entry in $windowsPackage.versionsV2) {
        $candidateVersion = ConvertTo-DalecCredentialProviderVersion -PackageVersion ([string]$entry.latestVersion) -KubeVersion $KubeVersion
        if ($null -eq $candidateVersion) {
            continue
        }
        if ($null -eq $selectedVersion -or $candidateVersion -gt $selectedVersion) {
            $selectedVersion = $candidateVersion
            $selectedPackageVersion = $entry.latestVersion
        }
    }
    if ($null -eq $selectedVersion -or $windowsPackage.downloadURL -isnot [string] -or [string]::IsNullOrEmpty($windowsPackage.downloadURL)) {
        Write-Log "No Dalec credential provider download in baked metadata for Kubernetes $($KubeVersion.Major).$($KubeVersion.Minor); falling back to RP URL"
        return $null
    }
    # Substitute the supported template tokens literally; never evaluate metadata as PowerShell.
    $resolvedUrl = $windowsPackage.downloadURL.Replace('${version}', $selectedPackageVersion)
    $resolvedUrl = $resolvedUrl.Replace('$($version.Split(''-'')[0])', $selectedPackageVersion.Split('-')[0])
    $uri = $null
    if ($resolvedUrl.Contains('$') -or -not [uri]::TryCreate($resolvedUrl, [UriKind]::Absolute, [ref]$uri) -or
        $uri.Scheme -ne 'https' -or
        [IO.Path]::GetFileName($uri.AbsolutePath) -cne "azure-acr-credential-provider_${selectedPackageVersion}_amd64.zip") {
        Write-Log "Invalid Dalec credential provider download URL in baked metadata; falling back to RP URL"
        return $null
    }
    Write-Log "Selected Dalec credential provider v$selectedPackageVersion from baked metadata for download"
    return @{
        Version = $selectedPackageVersion
        CachedFile = $null
        Url = $uri.AbsoluteUri
    }
}

# Invoke-RestMethod -TimeoutSec on Windows PowerShell only bounds receiving response headers; a
# stalled body can still block for ReadWriteTimeout (300s) per read. TimeoutSec > 0 bounds the whole
# attempt (connect, headers and body) by waiting on async operations against one deadline and aborting
# the request when it passes. TimeoutSec = 0 keeps the synchronous .NET defaults used by Invoke-RestMethod.
function Save-DalecCredentialProviderHttpResponse {
    Param(
        [Parameter(Mandatory=$true)][ValidateNotNullOrEmpty()][string]$Url,
        [Parameter(Mandatory=$true)][ValidateNotNullOrEmpty()][string]$DestinationPath,
        [Parameter(Mandatory=$true)][ValidateRange(0, 2147483)][int]$TimeoutSec
    )
    $path = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($DestinationPath)
    $timeoutMs = [long]$TimeoutSec * 1000
    $timer = [System.Diagnostics.Stopwatch]::StartNew()
    $request = [System.Net.WebRequest]::Create($Url)
    $request.Method = 'GET'
    $waitForTask = {
        param($Task)
        $remainingMs = $timeoutMs - $timer.ElapsedMilliseconds
        # WaitAny does not throw for faulted tasks; GetResult then surfaces the original exception.
        if ($remainingMs -le 0 -or [System.Threading.Tasks.Task]::WaitAny(@($Task), [int]$remainingMs) -lt 0) {
            $request.Abort()
            throw [System.TimeoutException]::new("Download of '$Url' exceeded $TimeoutSec seconds.")
        }
        return $Task.GetAwaiter().GetResult()
    }
    $response = $null
    $source = $null
    $target = $null
    try {
        $response = if ($timeoutMs -gt 0) { & $waitForTask $request.GetResponseAsync() } else { $request.GetResponse() }
        $source = $response.GetResponseStream()
        $target = [System.IO.File]::Create($path)
        $buffer = New-Object byte[] 81920
        $totalBytes = [long]0
        while ($true) {
            $read = if ($timeoutMs -gt 0) {
                & $waitForTask $source.ReadAsync($buffer, 0, $buffer.Length)
            } else {
                $source.Read($buffer, 0, $buffer.Length)
            }
            if ($read -le 0) {
                break
            }
            $target.Write($buffer, 0, $read)
            $totalBytes += $read
        }
        if ($response.ContentLength -ge 0 -and $totalBytes -ne $response.ContentLength) {
            throw "Download of '$Url' was truncated: received $totalBytes of $($response.ContentLength) bytes."
        }
    } catch {
        if ($null -ne $target) {
            $target.Dispose()
            $target = $null
            Remove-Item -LiteralPath $path -Force -ErrorAction SilentlyContinue
        }
        throw
    } finally {
        if ($null -ne $target) { $target.Dispose() }
        if ($null -ne $source) { $source.Dispose() }
        if ($null -ne $response) { $response.Dispose() }
    }
}

# Throws rather than exiting so the caller can fall back to the RP cache/URL.
# Defaults match DownloadFileOverHttp; pass a smaller budget only when a fallback exists.
function Get-DalecCredentialProviderPackage {
    Param(
        [Parameter(Mandatory=$true)][ValidateNotNullOrEmpty()][string]$Url,
        [Parameter(Mandatory=$true)][ValidateNotNullOrEmpty()][string]$DestinationPath,
        [Parameter(Mandatory=$false)][ValidateRange(1, 100)][int]$Retries = 5,
        [Parameter(Mandatory=$false)][ValidateRange(0, 3600)][int]$RetryDelaySeconds = 10,
        [Parameter(Mandatory=$false)][ValidateRange(0, 3600)][int]$TimeoutSec = 0
    )
    # Match the shared downloader for Windows PowerShell's .NET Framework HTTP stack.
    $secureProtocols = @()
    $insecureProtocols = @([System.Net.SecurityProtocolType]::SystemDefault, [System.Net.SecurityProtocolType]::Ssl3)
    foreach ($protocol in [System.Enum]::GetValues([System.Net.SecurityProtocolType])) {
        if ($insecureProtocols -notcontains $protocol) {
            $secureProtocols += $protocol
        }
    }
    [System.Net.ServicePointManager]::SecurityProtocol = $secureProtocols

    $mappedUrl = Update-BaseUrl -InitialUrl $Url
    Write-Log "Downloading dalec credential provider $Url -> $mappedUrl to $DestinationPath (attempts: $Retries, per-attempt timeout: $(if ($TimeoutSec -gt 0) { "$TimeoutSec s" } else { 'default' }), retry delay: $RetryDelaySeconds s)"
    $downloadTimer = [System.Diagnostics.Stopwatch]::StartNew()
    try {
        $arglist = @{ Url = $mappedUrl; DestinationPath = $DestinationPath; TimeoutSec = $TimeoutSec }
        Retry-Command -Command "Save-DalecCredentialProviderHttpResponse" -Args $arglist -Retries $Retries -RetryDelaySeconds $RetryDelaySeconds
    } finally {
        $downloadTimer.Stop()
        Write-Log "Dalec credential provider download elapsed time: $($downloadTimer.ElapsedMilliseconds) ms ($mappedUrl)"
    }

    if ($null -ne $global:AppInsightsClient) {
        $evt = New-Object "Microsoft.ApplicationInsights.DataContracts.EventTelemetry"
        $evt.Name = "FileDownload"
        $evt.Properties["FileName"] = [IO.Path]::GetFileName(([uri]$mappedUrl).AbsolutePath)
        $evt.Metrics["DurationMs"] = $downloadTimer.ElapsedMilliseconds
        $global:AppInsightsClient.TrackEvent($evt)
    }
}

# Throws on extraction failure so installation can fall back to the RP URL.
function Expand-DalecCredentialProviderPackage {
    Param(
        [Parameter(Mandatory=$true)][ValidateNotNullOrEmpty()][string]$Path,
        [Parameter(Mandatory=$true)][ValidateNotNullOrEmpty()][string]$DestinationPath
    )
    Expand-Archive -Path $Path -DestinationPath $DestinationPath -Force -ErrorAction Stop
}

function Install-CredentialProvider {
    Param(
        [Parameter(Mandatory=$true)][string]
        $KubeDir,
        [Parameter(Mandatory = $false)][string]
        $CustomCloudContainerRegistryDNSSuffix
    )
    try {
        # Out of tree credential provider is turned on as a must after 1.30, and is optional in 1.29, for cluster < 1.29, it's not enabled.
        # And only when it's enabled, the credential provider flags are set.
        $global:credentialProviderConfigPath = ""
        $global:credentialProviderBinDir = ""
        Validate-CredentialProviderConfigFlags
        if ([string]::IsNullOrEmpty($global:credentialProviderConfigPath) -and [string]::IsNullOrEmpty($global:credentialProviderBinDir)) {
            Write-Log "Out of tree credential provider is not enabled"
            return
        }

        Logs-To-Event -TaskName "AKS.WindowsCSE.Install-CredentialProvider" -TaskMessage "Start to install out of tree credential provider"

        Write-Log "Create credential provider configuration file"
        Config-CredentialProvider -KubeDir $KubeDir -CredentialProviderConfPath $global:credentialProviderConfigPath -CustomCloudContainerRegistryDNSSuffix $CustomCloudContainerRegistryDNSSuffix

        Write-Log "Preparing credential provider installation in $global:credentialProviderBinDir"
        $tempDir = New-TemporaryDirectory
        if ([string]::IsNullOrEmpty($global:BootstrapProfileContainerRegistryServer)) {
            # Only select Dalec when the RP URL is empty or matches a stock legacy URL.
            # If the caller provided a custom/hotfix URL, honor it as-is.
            $credentialProviderUri = $null
            $isCredentialProviderUri = $false
            if (-not [string]::IsNullOrEmpty($global:CredentialProviderURL)) {
                $isCredentialProviderUri = [Uri]::TryCreate(
                    [string]$global:CredentialProviderURL,
                    [UriKind]::Absolute,
                    [ref]$credentialProviderUri
                )
            }
            $stockLegacyHosts = @(
                'packages.aks.azure.com',
                'packages.aks.azure.us',
                'acs-mirror.azureedge.net'
            )
            $allowDalecSelection = [string]::IsNullOrEmpty($global:CredentialProviderURL) -or
                ($isCredentialProviderUri -and
                    $credentialProviderUri.Host -in $stockLegacyHosts -and
                    $credentialProviderUri.AbsolutePath -match '/cloud-provider-azure/v\d+\.\d+\.\d+/binaries/azure-acr-credential-provider-windows-amd64-v\d+\.\d+\.\d+\.tar\.gz$')
            $dalecPackage = if ($allowDalecSelection) {
                Resolve-DalecCredentialProviderPackage -KubeBinariesVersion $global:KubeBinariesVersion
            } else { $null }

            $useLegacyPackage = $null -eq $dalecPackage
            if (-not $useLegacyPackage) {
                Write-Log "Using dalec credential provider v$($dalecPackage.Version)"
                try {
                    if ($dalecPackage.CachedFile) {
                        Write-Log "Using cached dalec package: $($dalecPackage.CachedFile)"
                        $credentialproviderbinaryPackage = $dalecPackage.CachedFile
                    } else {
                        $credentialproviderbinaryPackage = "$tempDir\credentialprovider.zip"
                        $dalecUri = [UriBuilder]::new($dalecPackage.Url)
                        if ($isCredentialProviderUri) {
                            $dalecUri.Host = $credentialProviderUri.Host
                        }
                        $downloadBudget = if ([string]::IsNullOrEmpty($global:CredentialProviderURL)) {
                            # No RP fallback: a failed download fails provisioning, so keep the shared downloader's budget.
                            @{ Retries = 5; RetryDelaySeconds = 10; TimeoutSec = 0 }
                        } else {
                            # RP fallback exists: cap the Dalec attempt at two 15-second tries before falling back.
                            @{ Retries = 2; RetryDelaySeconds = 1; TimeoutSec = 15 }
                        }
                        Get-DalecCredentialProviderPackage -Url $dalecUri.Uri.AbsoluteUri -DestinationPath $credentialproviderbinaryPackage @downloadBudget
                    }
                    Expand-DalecCredentialProviderPackage -Path $credentialproviderbinaryPackage -DestinationPath $tempDir
                    if (-not (Test-Path -LiteralPath "$tempDir\azure-acr-credential-provider.exe" -PathType Leaf -ErrorAction Stop)) {
                        throw "Dalec credential provider archive '$credentialproviderbinaryPackage' does not contain azure-acr-credential-provider.exe."
                    }
                } catch {
                    if ([string]::IsNullOrEmpty($global:CredentialProviderURL)) {
                        throw
                    }
                    Write-Log "Failed to install dalec credential provider, falling back to RP URL. Error: $_"
                    $useLegacyPackage = $true
                }
            }
            if ($useLegacyPackage) {
                # If neither Dalec source works, the shared helper checks the RP cache before downloading.
                if ([string]::IsNullOrEmpty($global:CredentialProviderURL)) {
                    throw "No credential provider source: CredentialProviderURL is empty and neither a cached Dalec package nor a matching download in baked metadata is available for Kubernetes $global:KubeBinariesVersion on this node."
                }
                $credentialproviderbinaryPackage = "$tempDir\credentialprovider.tar.gz"
                DownloadFileOverHttp -Url $global:CredentialProviderURL -DestinationPath $credentialproviderbinaryPackage -ExitCode $global:WINDOWS_CSE_ERROR_DOWNLOAD_CREDEDNTIAL_PROVIDER
                tar -xzf $credentialproviderbinaryPackage -C $tempDir
                if ($LASTEXITCODE -ne 0) {
                    throw "Failed to extract the '$credentialproviderbinaryPackage' archive."
                }
            }
        } else {
            # network isolated cluster
            # download azure acr credential provider binaries via oras if BootstrapProfileContainerRegistryServer is set
            if (-not (Get-Command 'DownloadFileWithOras' -ErrorAction SilentlyContinue)) {
                Set-ExitCode -ExitCode $global:WINDOWS_CSE_ERROR_ORAS_PULL_CREDENTIAL_PROVIDER -ErrorMessage "DownloadFileWithOras function is not available. networkisolatedclusterfunc.ps1 may not be sourced."
            }
            $credentialproviderbinaryPackage = "$tempDir\credentialprovider.zip"
            # Handle both URL styles:
            # 1) .../azure-acr-credential-provider/1.34.0/windows/... for dalec url, e.g. https://packages.aks.azure.com/dalec-packages/azure-acr-credential-provider/1.34.0/windows/amd64/azure-acr-credential-provider_1.34.0-1_amd64.zip
            # 2) .../cloud-provider-azure/v1.34.0/binaries/... for legacy binaries url, e.g. https://packages.aks.azure.com/cloud-provider-azure/v1.34.0/binaries/azure-acr-credential-provider-linux-amd64-v1.34.0.tar.gz
            # If version is missing in URL, fall back to KubeBinariesVersion.
            $packageVersion = ([regex]::Match($global:CredentialProviderURL, '/v?(\d+(?:\.\d+)+)(?=/)')).Groups[1].Value
            if ([string]::IsNullOrEmpty($packageVersion)) {
                $packageVersion = ([regex]::Match($global:CredentialProviderURL, '(?:^|[._-])v?(\d+(?:\.\d+)+)(?:$|[._-])')).Groups[1].Value
            }
            if ([string]::IsNullOrEmpty($packageVersion)) {
                Write-Warning "Unexpected CredentialProviderURL format, version is not found in URL. CredentialProviderURL: $global:CredentialProviderURL. Fall back to KubeBinariesVersion: $global:KubeBinariesVersion"
                $packageVersion = $global:KubeBinariesVersion
                $packageVersion = $packageVersion.TrimStart('v')
            }
            Logs-To-Event -TaskName "AKS.WindowsCSE.DownloadCredentialProviderBinariesWithOras" -TaskMessage "Start to download azure acr credential provider binaries with oras. KubeBinariesVersion: $global:KubeBinariesVersion, BootstrapProfileContainerRegistryServer: $global:BootstrapProfileContainerRegistryServer"
            $orasReference = "$($global:BootstrapProfileContainerRegistryServer)/aks/packages/kubernetes/azure-acr-credential-provider:v$($packageVersion)"
            try {
                Retry-Command -Command "DownloadFileWithOras" -Args @{Reference = $orasReference; DestinationPath = $credentialproviderbinaryPackage } -Retries 5 -RetryDelaySeconds 10
            }
            catch {
                del $tempDir -Recurse -Force -ErrorAction SilentlyContinue
                Set-ExitCode -ExitCode $global:WINDOWS_CSE_ERROR_ORAS_PULL_CREDENTIAL_PROVIDER -ErrorMessage "Exhausted retries for oras pull $orasReference. Error: $_"
            }
            AKS-Expand-Archive -Path $credentialproviderbinaryPackage -DestinationPath $tempDir
        }

        Create-Directory -FullPath $global:credentialProviderBinDir
        Copy-Item "$tempDir\azure-acr-credential-provider.exe" "$global:credentialProviderBinDir\acr-credential-provider.exe" -ErrorAction Stop
        # acr-credential-provider.exe cannot be found by kubelet through provider name before the fix https://github.com/kubernetes/kubernetes/pull/120291
        # so we copy the exe file to acr-credential-provider to make all 1.29 release work.
        Copy-Item "$global:credentialProviderBinDir\acr-credential-provider.exe" "$global:credentialProviderBinDir\acr-credential-provider" -ErrorAction Stop
        del $tempDir -Recurse
    } catch {
        Set-ExitCode -ExitCode $global:WINDOWS_CSE_ERROR_INSTALL_CREDENTIAL_PROVIDER -ErrorMessage "Error installing credential provider. Error: $_"
    }
}

function New-CsiProxyService {
    Param(
        [Parameter(Mandatory = $true)][string]
        $CsiProxyPackageUrl,
        [Parameter(Mandatory = $true)][string]
        $KubeDir
    )

    Logs-To-Event -TaskName "AKS.WindowsCSE.StartCsiProxyService" -TaskMessage "Start Csi proxy service. CsiProxyUrl: $global:CsiProxyUrl"

    $tempdir = New-TemporaryDirectory
    $binaryPackage = "$tempdir\csiproxy.tar"

    DownloadFileOverHttp -Url $CsiProxyPackageUrl -DestinationPath $binaryPackage -ExitCode $global:WINDOWS_CSE_ERROR_DOWNLOAD_CSI_PROXY_PACKAGE

    tar -xzf $binaryPackage -C $tempdir
    if ($LASTEXITCODE -ne 0) {
        throw "Failed to extract the '$binaryPackage' archive."
    }

    $stagedCsiProxyPath = "$KubeDir\csi-proxy.exe.new"
    $csiProxyPath = "$KubeDir\csi-proxy.exe"
    Copy-Item -Force -ErrorAction Stop -Path "$tempdir\bin\csi-proxy.exe" -Destination $stagedCsiProxyPath

    Remove-ServiceIfExists -ServiceName "csi-proxy"

    Move-Item -Force -ErrorAction Stop -Path $stagedCsiProxyPath -Destination $csiProxyPath
    del $tempdir -Recurse

    Invoke-Nssm -KubeDir $KubeDir install csi-proxy $csiProxyPath
    Invoke-Nssm -KubeDir $KubeDir set csi-proxy AppDirectory "$KubeDir"
    Invoke-Nssm -KubeDir $KubeDir set csi-proxy AppRestartDelay 5000
    Invoke-Nssm -KubeDir $KubeDir set csi-proxy Description csi-proxy
    Invoke-Nssm -KubeDir $KubeDir set csi-proxy Start SERVICE_DEMAND_START
    Invoke-Nssm -KubeDir $KubeDir set csi-proxy ObjectName LocalSystem
    Invoke-Nssm -KubeDir $KubeDir set csi-proxy Type SERVICE_WIN32_OWN_PROCESS
    Invoke-Nssm -KubeDir $KubeDir set csi-proxy AppThrottle 1500
    Invoke-Nssm -KubeDir $KubeDir set csi-proxy AppStdout "$KubeDir\csi-proxy.log"
    Invoke-Nssm -KubeDir $KubeDir set csi-proxy AppStderr "$KubeDir\csi-proxy.err.log"
    Invoke-Nssm -KubeDir $KubeDir set csi-proxy AppStdoutCreationDisposition 4
    Invoke-Nssm -KubeDir $KubeDir set csi-proxy AppStderrCreationDisposition 4
    Invoke-Nssm -KubeDir $KubeDir set csi-proxy AppRotateFiles 1
    Invoke-Nssm -KubeDir $KubeDir set csi-proxy AppRotateOnline 1
    Invoke-Nssm -KubeDir $KubeDir set csi-proxy AppRotateSeconds 86400
    Invoke-Nssm -KubeDir $KubeDir set csi-proxy AppRotateBytes 10485760
}

function New-HostsConfigService {
    Logs-To-Event -TaskName "AKS.WindowsCSE.StartHostConfigService" -TaskMessage "Start hosts config agent"

    $HostsConfigParameters = [io.path]::Combine($KubeDir, "hostsconfigagent.ps1")

    Remove-ServiceIfExists -ServiceName "hosts-config-agent"

    Invoke-Nssm -KubeDir $KubeDir install hosts-config-agent C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe
    Invoke-Nssm -KubeDir $KubeDir set hosts-config-agent AppDirectory "$KubeDir"
    Invoke-Nssm -KubeDir $KubeDir set hosts-config-agent AppParameters $HostsConfigParameters
    Invoke-Nssm -KubeDir $KubeDir set hosts-config-agent AppRestartDelay 5000
    Invoke-Nssm -KubeDir $KubeDir set hosts-config-agent Description hosts-config-agent
    Invoke-Nssm -KubeDir $KubeDir set hosts-config-agent Start SERVICE_DEMAND_START
    Invoke-Nssm -KubeDir $KubeDir set hosts-config-agent ObjectName LocalSystem
    Invoke-Nssm -KubeDir $KubeDir set hosts-config-agent Type SERVICE_WIN32_OWN_PROCESS
    Invoke-Nssm -KubeDir $KubeDir set hosts-config-agent AppThrottle 1500
    Invoke-Nssm -KubeDir $KubeDir set hosts-config-agent AppStdout "$KubeDir\hosts-config-agent.log"
    Invoke-Nssm -KubeDir $KubeDir set hosts-config-agent AppStderr "$KubeDir\hosts-config-agent.err.log"
    Invoke-Nssm -KubeDir $KubeDir set hosts-config-agent AppStdoutCreationDisposition 4
    Invoke-Nssm -KubeDir $KubeDir set hosts-config-agent AppStderrCreationDisposition 4
    Invoke-Nssm -KubeDir $KubeDir set hosts-config-agent AppRotateFiles 1
    Invoke-Nssm -KubeDir $KubeDir set hosts-config-agent AppRotateOnline 1
    Invoke-Nssm -KubeDir $KubeDir set hosts-config-agent AppRotateSeconds 86400
    Invoke-Nssm -KubeDir $KubeDir set hosts-config-agent AppRotateBytes 10485760
}

function Register-LogCollectorScriptTask {
    Param(
        [Parameter(Mandatory = $true)][int]
        $IntervalInMinutes
    )
    Write-Log "Creating a scheduled task to run loggenerator.ps1"

    $action = New-ScheduledTaskAction -Execute "powershell.exe" -Argument "-File `"c:\k\loggenerator.ps1`""
    $principal = New-ScheduledTaskPrincipal -UserId SYSTEM -LogonType ServiceAccount -RunLevel Highest
    $trigger = New-JobTrigger -Once -At (Get-Date).Date -RepeatIndefinitely -RepetitionInterval (New-TimeSpan -Minutes $IntervalInMinutes)
    $definition = New-ScheduledTask -Action $action -Principal $principal -Trigger $trigger -Description "aks-log-generator-task"
    Register-ScheduledTask -TaskName "aks-log-generator-task" -InputObject $definition
}

function Enable-GuestVMLogs {
    Param(
        [Parameter(Mandatory = $true)][int]
        $IntervalInMinutes
    )
    Logs-To-Event -TaskName "AKS.WindowsCSE.EnableGuestVMLogs" -TaskMessage "Start to enable Guest VM Logs. LogGeneratorIntervalInMinutes: $LogGeneratorIntervalInMinutes"

    if ($IntervalInMinutes -le 0) {
        Write-Log "Do not add AKS logs in GuestVMLogs"
        return
    }

    Register-LogCollectorScriptTask -IntervalInMinutes $IntervalInMinutes
}

function Upload-GuestVMLogs {
    Param(
        [Parameter(Mandatory = $true)][int]
        $ExitCode
    )

    try {
        if ($ExitCode -ne 0) {
            # We do not reuse aks-log-generator-task or loggenerator.ps1 since neither may exist
            Write-Log "Start to upload guestvmlogs when failing in node provisioning"

            $aksLogFolder="C:\WindowsAzure\Logs\aks"
            $tempWorkFoler = [Io.path]::Combine($env:TEMP, "guestvmlogs")

            Write-Log "Creating $aksLogFolder"
            # The folder "C:\WindowsAzure\Logs" may not exist
            New-Item -ItemType Directory -Force -Path $aksLogFolder > $null

            Write-Log "Creating SymbolicLink for C:\AzureData\CustomDataSetupScript.log in $aksLogFolder"
            New-Item -ItemType SymbolicLink -Path (Join-Path $aksLogFolder "CustomDataSetupScript.log") -Target "C:\AzureData\CustomDataSetupScript.log" > $null

            # Create a work folder
            Write-Log "Creating $tempWorkFoler"
            Create-Directory -FullPath $tempWorkFoler
            cd $tempWorkFoler

            # Generate logs
            Write-Log "Generating guestvmlogs"
            Invoke-Expression(Get-Childitem -Path "C:\WindowsAzure\" -Filter "CollectGuestLogs.exe" -Recurse | sort LastAccessTime -desc | select -first 1).FullName

            # Get the output
            $logFile=(Get-Childitem -Path $tempWorkFoler  -Filter "*.zip").FullName

            # Upload logs
            Write-Log "Start to uploading $logFile"
            C:\AzureData\windows\sendlogs.ps1 -Path $logFile
        } elseif (Get-ScheduledTask -TaskName 'aks-log-generator-task' -ErrorAction Ignore) {
            Write-Log "Start the scheduled task aks-log-generator-task to upload the CSE log immediately"
            # Upload the full node logs if it succeeds and it is enabled
            Start-ScheduledTask -TaskName 'aks-log-generator-task'
        }
    } catch {
        # This should not impact the node provisioning result
        Write-Log "Failed to upload CustomDataSetupScript.log. $_"
    }
}

# Retag-ImagesForAzureChinaCloud add tags for images for AzureChinaCloud to
# use cached images instead of pulling them from MCR
# This must be run after installing containerd but before New-InfraContainer
function Retag-ImagesForAzureChinaCloud {
    param(
        [Parameter(Mandatory=$true)][string]
        $TargetEnvironment
    )

    Logs-To-Event -TaskName "AKS.WindowsCSE.RetagImagesForAzureChinaCloud" -TaskMessage "Start to retag images for Azure China Cloud"

    $isExist=$false
    $imageList=$(ctr.exe -n k8s.io image ls | select -Skip 1)
    foreach ($imageInfo in $imageList) {
        $splitResult=($imageInfo -split '\s+')
        $image=$splitResult[0]
        # TODO(fseldow): remove azk8s when mcr.azk8s.cn is fully deprecated
        if ($image -like 'mcr.azk8s.cn*' -or $image -like 'mcr.azure.cn*') {
            $isExist=$true
            break
        }
    }

    if ($TargetEnvironment -ne "AzureChinaCloud") {
        if ($isExist) {
            Write-Log "Clear existing tags for AzureChinaCloud in $TargetEnvironment"
            foreach ($imageInfo in $imageList) {
                $splitResult=($imageInfo -split '\s+')
                $image=$splitResult[0]
                if (($image -like 'mcr.azk8s.cn*' -or $image -like 'mcr.azure.cn*') -and (-not $image.Contains("@sha256:"))) {
                    ctr.exe -n k8s.io image delete $image
                }
            }
        }
        Write-Log "Not retagging images for $TargetEnvironment"
        return
    }

    # Skip if we have already retagged the images in building VHDs
    if ($isExist) {
        Write-Log "Skip because images have already been retagged for AzureChinaCloud"
        return
    }

    Write-Log "Retagging images for AzureChinaCloud"
    foreach ($imageInfo in $imageList) {
        $splitResult=($imageInfo -split '\s+')
        $image=$splitResult[0]
        if ($image -like 'mcr.microsoft.com*' -and (-not $image.Contains("@sha256:"))) {
            Write-Log "Retagging image $image for AzureChinaCloud"
            $retagImageUrl=$image.replace('mcr.microsoft.com', 'mcr.azure.cn')
            ctr.exe -n k8s.io image tag $image $retagImageUrl

            # TODO(fseldow): remove azk8s when mcr.azk8s.cn is fully deprecated
            $retagImageLegacyUrl=$image.replace('mcr.microsoft.com', 'mcr.azk8s.cn')
            ctr.exe -n k8s.io image tag $image $retagImageLegacyUrl
        }
    }
}
