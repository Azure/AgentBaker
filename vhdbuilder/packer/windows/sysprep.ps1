# Stop and remove Azure Agents to enable use in Azure Stack
# If deploying an Azure VM the agents will be re-added to the VMs at deployment time
$serviceName = 'WindowsAzureGuestAgent'
$gotService = Get-Service -Name $serviceName -ErrorAction Ignore
if ($gotService.Status -eq 'Running'){
    echo "$serviceName is still running, trying to stop now."
    Stop-Service WindowsAzureGuestAgent
}
Stop-Service RdAgent
& sc.exe delete WindowsAzureGuestAgent
& sc.exe delete RdAgent

# Remove the WindowsAzureGuestAgent registry key for sysprep
# This removes AzureGuestAgent from participating in sysprep
# There was an update that is missing VMAgentDisabler.dll
$path = "Registry::HKEY_LOCAL_MACHINE\SOFTWARE\Microsoft\Windows\CurrentVersion\Setup\SysPrepExternal\Generalize"
$generalizeKey = Get-Item -Path $path
$generalizeProperties = $generalizeKey | Select-Object -ExpandProperty property
$values = $generalizeProperties | ForEach-Object {
    New-Object psobject -Property @{"Name"=$_;
    "Value" = (Get-ItemProperty -Path $path -Name $_).$_}
}

$values | ForEach-Object {
    $item = $_;
    if( $item.Value.Contains("VMAgentDisabler.dll")) {
            Write-HOST "Removing " $item.Name - $item.Value;
            Remove-ItemProperty -Path $path -Name $item.Name;
    }
}

# Remove the CustomScriptExtension that ran ssh-bootstrap.ps1. Nodes also use CustomScriptExtension,
# so its handler state must not be in the image.
Remove-Item -Path 'C:\Packages\Plugins\Microsoft.Compute.CustomScriptExtension' -Recurse -Force -ErrorAction Stop
Remove-Item -Path 'HKLM:\SOFTWARE\Microsoft\Windows Azure\HandlerState\Microsoft.Compute.CustomScriptExtension*' -Recurse -Force -ErrorAction Stop

# The image must not contain Azure extensions. The guest agent is stopped above, so this is the state at capture.
if ($env:SKIP_EXTENSION_CHECK -ne 'True' -and (Test-Path 'C:\Packages\Plugins')) {
    $extensions = @((Get-ChildItem 'C:\Packages\Plugins').Name)
    if ($extensions.Count -gt 0) {
        Write-Output "Azure extensions are not expected: $($extensions -join ', ')"
        exit 1
    }
}

# Restore the sshd startup type that ssh-bootstrap.ps1 recorded before it set Automatic for the build.
# Packer stays connected through sshd until it deallocates the VM.
$sshdStartTypePath = "$env:SystemRoot\Temp\packer-sshd-starttype.txt"
Set-Service -Name sshd -StartupType (Get-Content -Path $sshdStartTypePath -ErrorAction Stop) -ErrorAction Stop
Remove-Item -Path $sshdStartTypePath -Force -ErrorAction Stop
$sshdAddedPath = "$env:SystemRoot\Temp\packer-sshd-added.txt"
$removeSshd = $env:INSTALL_OPEN_SSH_SERVER -eq 'False' -and (Test-Path $sshdAddedPath)
Remove-Item -Path $sshdAddedPath -Force -ErrorAction Ignore

# Images do not keep a WinRM listener.
Remove-Item -Path WSMan:\Localhost\listener\listener* -Recurse

# run Sysprep
if( Test-Path $Env:SystemRoot\\system32\\Sysprep\\unattend.xml ) {  Remove-Item $Env:SystemRoot\\system32\\Sysprep\\unattend.xml -Force }
& $env:SystemRoot\\System32\\Sysprep\\Sysprep.exe /oobe /generalize /mode:vm /quiet /quit

# when done clean up
while($true) { $imageState = Get-ItemProperty HKLM:\\SOFTWARE\\Microsoft\\Windows\\CurrentVersion\\Setup\\State | Select ImageState; if($imageState.ImageState -ne 'IMAGE_STATE_GENERALIZE_RESEAL_TO_OOBE') { Write-Host $imageState.ImageState; Start-Sleep -s 10  } else { break } }
Get-ChildItem c:\\WindowsAzure -Force | Sort-Object -Property FullName -Descending | ForEach-Object { try { Remove-Item -Path $_.FullName -Force -Recurse -ErrorAction SilentlyContinue; } catch { } }

# With INSTALL_OPEN_SSH_SERVER=False, remove the OpenSSH Server that ssh-bootstrap.ps1 added for the build. Packer's
# session runs through sshd, so a task removes it after this provisioner returns. Packer then uses only Azure APIs.
# The shell-local provisioner after this one in windows-vhd-builder-sig.json waits for the task before capture.
if ($removeSshd) {
    $removeSshdScript = {
        # Let Packer finish this provisioner and delete its uploaded scripts.
        Start-Sleep -Seconds 30
        # Packer's session processes keep sshd.exe in use, which would delay the removal until a reboot.
        Stop-Service -Name sshd -Force
        Get-Process -Name sshd -ErrorAction SilentlyContinue | Stop-Process -Force
        Remove-WindowsCapability -Online -Name OpenSSH.Server~~~~0.0.1.0 | Out-Null
        Remove-Item -Path "$env:ProgramData\ssh" -Recurse -Force
        Get-NetFirewallRule -Name OpenSSH-Server-In-TCP -ErrorAction SilentlyContinue | Remove-NetFirewallRule
        Unregister-ScheduledTask -TaskName 'aks-remove-sshd' -Confirm:$false
    }
    $encodedRemoveSshdScript = [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($removeSshdScript.ToString()))
    $removeSshdAction = New-ScheduledTaskAction -Execute 'powershell.exe' -Argument "-NoProfile -NonInteractive -ExecutionPolicy Bypass -EncodedCommand $encodedRemoveSshdScript"
    Register-ScheduledTask -TaskName 'aks-remove-sshd' -Action $removeSshdAction -User 'NT AUTHORITY\SYSTEM' -RunLevel Highest -Force | Out-Null
    Start-ScheduledTask -TaskName 'aks-remove-sshd'
}
