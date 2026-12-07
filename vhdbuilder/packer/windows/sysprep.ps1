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

# ssh-bootstrap.ps1 sets sshd to Automatic for the build. A WinRM-built image keeps the OpenSSH.Server default (Manual)
# because Install-OpenSSH does not change the startup type. Packer stays connected through sshd until it deallocates the VM.
$sshdStartupType = if ($env:INSTALL_OPEN_SSH_SERVER -eq 'False') { 'Disabled' } else { 'Manual' }
Set-Service -Name sshd -StartupType $sshdStartupType -ErrorAction Stop
Remove-Item -Path "$env:SystemRoot\Temp\packer-ssh-bootstrap.ps1" -Force -ErrorAction Stop

# Images do not keep a WinRM listener.
Remove-Item -Path WSMan:\Localhost\listener\listener* -Recurse

# run Sysprep
if( Test-Path $Env:SystemRoot\\system32\\Sysprep\\unattend.xml ) {  Remove-Item $Env:SystemRoot\\system32\\Sysprep\\unattend.xml -Force }
& $env:SystemRoot\\System32\\Sysprep\\Sysprep.exe /oobe /generalize /mode:vm /quiet /quit

# when done clean up
while($true) { $imageState = Get-ItemProperty HKLM:\\SOFTWARE\\Microsoft\\Windows\\CurrentVersion\\Setup\\State | Select ImageState; if($imageState.ImageState -ne 'IMAGE_STATE_GENERALIZE_RESEAL_TO_OOBE') { Write-Host $imageState.ImageState; Start-Sleep -s 10  } else { break } }
Get-ChildItem c:\\WindowsAzure -Force | Sort-Object -Property FullName -Descending | ForEach-Object { try { Remove-Item -Path $_.FullName -Force -Recurse -ErrorAction SilentlyContinue; } catch { } }
