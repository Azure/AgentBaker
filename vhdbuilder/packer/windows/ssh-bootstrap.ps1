# Packer's azure-arm builder does not configure SSH on Windows. CustomScriptExtension runs this script
# (as user data) before Packer connects, so Packer can use SSH instead of WinRM.
$ErrorActionPreference = 'Stop'

# sysprep.ps1 removes OpenSSH Server again when the build adds it and INSTALL_OPEN_SSH_SERVER is False.
if (-not (Get-Service -Name sshd -ErrorAction SilentlyContinue)) {
    New-Item -ItemType File -Force -Path "$env:SystemRoot\Temp\packer-sshd-added.txt" | Out-Null
}
Add-WindowsCapability -Online -Name OpenSSH.Server~~~~0.0.1.0 | Out-Null
# Create the directory as Install-OpenSSH does before sshd starts. If sshd creates it, sshd applies its own
# protected ACL, so the image would get different ACLs than a WinRM-built image.
New-Item -ItemType Directory -Force -Path "$env:ProgramData\ssh" | Out-Null
# Automatic start keeps SSH available after the windows-restart provisioners. sysprep.ps1 restores the recorded
# startup type, which differs by base image (Windows Server 2025 has sshd Automatic).
(Get-Service -Name sshd).StartType.ToString() | Set-Content -Path "$env:SystemRoot\Temp\packer-sshd-starttype.txt"
# The OpenSSH.Server capability adds and enables the OpenSSH-Server-In-TCP firewall rule, so no rule is added here.
Set-Service -Name sshd -StartupType Automatic
Start-Service -Name sshd
