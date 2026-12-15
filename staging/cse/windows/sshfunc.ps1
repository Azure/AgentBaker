function Disable-OpenSSHServer {
    Set-Service -Name sshd -StartupType Disabled -ErrorAction Stop

    # During boot the service may change state between Get-Service and the stop request.
    $stopRequested = $false
    for ($attempt = 0; $attempt -lt 30; $attempt++) {
        $status = (Get-Service -Name sshd -ErrorAction Stop).Status
        if ($status -eq 'Stopped') {
            return
        }
        if (-not $stopRequested -and $status -in @('Running', 'Paused')) {
            sc.exe stop sshd | Out-Null
            $stopExitCode = $LASTEXITCODE
            # 1061: cannot accept control yet. 1062: already inactive. Verify both on the next read.
            if ($stopExitCode -notin @(0, 1061, 1062)) {
                throw "sc.exe stop sshd failed (exit code $stopExitCode)"
            }
            if ($stopExitCode -eq 0) {
                $stopRequested = $true
                continue
            }
        }
        Start-Sleep -Seconds 1
    }

    $status = (Get-Service -Name sshd -ErrorAction Stop).Status
    if ($status -ne 'Stopped') {
        throw "Timed out waiting for sshd to stop (status: $status)"
    }
}

function Install-OpenSSH {
    [CmdletBinding()]
    Param(
        [string[]]
        $SSHKeys,
        [bool]
        $Enabled = $true
    )

    $sshdService = Get-Service -ErrorAction Stop | Where-Object { $_.Name -eq 'sshd' }
    if (-not $Enabled) {
        if ($sshdService) {
            Write-Log "Stopping and disabling OpenSSH Server"
            Disable-OpenSSHServer
        }
        else {
            Write-Log "OpenSSH Server is not installed; SSH access is disabled"
        }
        return
    }

    if (-not $SSHKeys) {
        throw "SSH public keys are required when SSH access is enabled"
    }

    Logs-To-Event -TaskName "AKS.WindowsCSE.InstallOpenSSH" -TaskMessage "Start to install OpenSSH"
    if (-not $sshdService) {
        Write-Log "Installing OpenSSH"
        $isAvailable = Get-WindowsCapability -Online -ErrorAction Stop | Where-Object { $_.Name -like 'OpenSSH*' }
        if (-not $isAvailable) {
            Set-ExitCode -ExitCode $global:WINDOWS_CSE_ERROR_OPENSSH_NOT_INSTALLED -ErrorMessage "OpenSSH is not available on this machine"
        }
        Add-WindowsCapability -Online -Name OpenSSH.Server~~~~0.0.1.0 -ErrorAction Stop
    }
    else {
        Write-Log "OpenSSH Server service detected - skipping online install..."
    }

    # Do not expose inherited keys while applying the live policy.
    Disable-OpenSSHServer

    $adminpath = 'C:\ProgramData\ssh'
    $adminfile = 'administrators_authorized_keys'
    $authorizedKeysPath = "$adminpath\$adminfile"
    if (-not (Test-Path -LiteralPath $adminpath -ErrorAction Stop)) {
        New-Item -Path $adminpath -ItemType Directory -Force -ErrorAction Stop | Out-Null
    }
    if (Test-Path -LiteralPath $authorizedKeysPath -ErrorAction Stop) {
        Clear-Content -LiteralPath $authorizedKeysPath -Force -ErrorAction Stop
    }
    $SSHKeys | ForEach-Object {
        Add-Content -LiteralPath $authorizedKeysPath -Value $_ -ErrorAction Stop
    }

    Write-Log "Setting required permissions..."
    icacls $authorizedKeysPath /remove "NT AUTHORITY\Authenticated Users"
    if ($LASTEXITCODE -ne 0) { throw "icacls failed to remove Authenticated Users permissions from $authorizedKeysPath (exit code $LASTEXITCODE)" }
    icacls $authorizedKeysPath /inheritance:r
    if ($LASTEXITCODE -ne 0) { throw "icacls failed to set inheritance on $authorizedKeysPath (exit code $LASTEXITCODE)" }
    icacls $authorizedKeysPath /grant SYSTEM:`(F`)
    if ($LASTEXITCODE -ne 0) { throw "icacls failed to grant SYSTEM permissions on $authorizedKeysPath (exit code $LASTEXITCODE)" }
    icacls $authorizedKeysPath /grant BUILTIN\Administrators:`(F`)
    if ($LASTEXITCODE -ne 0) { throw "icacls failed to grant Administrators permissions on $authorizedKeysPath (exit code $LASTEXITCODE)" }

    Set-Service -Name sshd -StartupType Automatic -ErrorAction Stop
    Start-Service -Name sshd -ErrorAction Stop
    Restart-Service -Name sshd -ErrorAction Stop

    $firewall = Get-NetFirewallRule -Name *ssh* -ErrorAction Stop
    if (-not $firewall) {
        Set-ExitCode -ExitCode $global:WINDOWS_CSE_ERROR_OPENSSH_FIREWALL_NOT_CONFIGURED -ErrorMessage "OpenSSH's firewall is not configured properly"
    }
    Write-Log "OpenSSH installed and configured successfully"
}
