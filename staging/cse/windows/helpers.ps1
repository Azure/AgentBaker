# common helper functions

function Wait-ForServiceRemoval
{
    # Get-Service (and any other name-based lookup) fails once a service is merely marked for
    # deletion (1072, ERROR_SERVICE_MARKED_FOR_DELETE) -- not only once it is fully removed --
    # so it can't prove deletion is complete. Query sc.exe directly instead: keep waiting on 0
    # (still present) or 1072 (marked for deletion, still blocking a reinstall), and only report
    # success on 1060 (ERROR_SERVICE_DOES_NOT_EXIST), i.e. truly gone. Any other exit code is an
    # unexpected sc.exe failure (e.g. access denied) and shouldn't be silently retried away.
    param(
        [Parameter(Mandatory = $true)][string]$ServiceName
    )

    for ($attempt = 0; $attempt -lt 30; $attempt++) {
        sc.exe query "$ServiceName" | Out-Null
        if ($LASTEXITCODE -eq 1060) {
            return $true
        }
        if ($LASTEXITCODE -notin @(0, 1072)) {
            throw "sc.exe query failed unexpectedly for existing $ServiceName service (exit code $LASTEXITCODE)"
        }

        Start-Sleep -Seconds 1
    }

    sc.exe query "$ServiceName" | Out-Null
    if ($LASTEXITCODE -eq 1060) {
        return $true
    }
    if ($LASTEXITCODE -notin @(0, 1072)) {
        throw "sc.exe query failed unexpectedly for existing $ServiceName service (exit code $LASTEXITCODE)"
    }

    return $false
}

function Stop-ServiceAndWait
{
    # Requests a stop with sc.exe and waits until the service reports Stopped. A stop is only sent
    # while the service is Running or Paused; pending states (including StopPending) are waited out.
    # Startup type changes and deletion stay with the caller.
    param(
        [Parameter(Mandatory = $true)][string]$ServiceName,
        [Parameter(Mandatory = $true)][int]$TimeoutSeconds,
        # Status the caller has just read, to avoid querying the service again before the first stop.
        [string]$CurrentStatus,
        # Treat the service disappearing (deleted or marked for deletion by a concurrent removal) as stopped.
        [switch]$AllowMissing
    )

    # Expected sc.exe stop outcomes: 0 (queued), 1061 (mid-transition, retried once the service can
    # accept controls), 1062 (already inactive). 1060/1072 mean the service disappeared, which is only
    # benign when the caller allows it. Anything else (e.g. access denied) fails fast with its exit code
    # instead of burning the whole timeout and reporting a generic timeout.
    $expectedStopExitCodes = @(0, 1061, 1062)
    $getServiceErrorAction = 'Stop'
    if ($AllowMissing) {
        $expectedStopExitCodes += @(1060, 1072)
        $getServiceErrorAction = 'SilentlyContinue'
    }

    $status = $CurrentStatus
    if (-not $status) {
        $svc = Get-Service -Name $ServiceName -ErrorAction $getServiceErrorAction
        if ($null -eq $svc) {
            return
        }
        $status = $svc.Status
    }

    $stopRequested = $false
    $stopExitCode = $null
    $waitedSeconds = 0
    while ($true) {
        if ($status -eq 'Stopped') {
            return
        }

        $checkNow = $false
        if ($status -in @('Running', 'Paused') -and (-not $stopRequested -or $stopExitCode -eq 1061)) {
            sc.exe stop "$ServiceName" | Out-Null
            $stopExitCode = $LASTEXITCODE
            if ($stopExitCode -notin $expectedStopExitCodes) {
                throw "sc.exe stop failed for $ServiceName service (exit code $stopExitCode)"
            }
            $stopRequested = $true
            # An accepted stop may already be done; check before waiting.
            $checkNow = $stopExitCode -eq 0
        }

        if (-not $checkNow) {
            if ($waitedSeconds -ge $TimeoutSeconds) {
                break
            }
            Start-Sleep -Seconds 1
            $waitedSeconds++
        }

        $svc = Get-Service -Name $ServiceName -ErrorAction $getServiceErrorAction
        if ($null -eq $svc) {
            return
        }
        $status = $svc.Status
    }

    throw "Timed out waiting for $ServiceName service to stop (status: $status)"
}

function Remove-ServiceIfExists
{
    param(
        [Parameter(Mandatory = $true)][string]$ServiceName
    )

    $svc = Get-Service -Name $ServiceName -ErrorAction SilentlyContinue
    if ($null -eq $svc) {
        # Get-Service also returns nothing when the service is merely marked for deletion
        # (1072) from an earlier provisioning attempt, not only when it's truly absent. Probe
        # with sc.exe query and wait it out rather than assuming there's nothing to remove.
        if (Wait-ForServiceRemoval -ServiceName $ServiceName) {
            return
        }

        throw "Timed out waiting for existing $ServiceName service to be deleted"
    }

    $pendingStatuses = @('StartPending', 'ContinuePending', 'PausePending')
    for ($attempt = 0; $svc.Status -in $pendingStatuses -and $attempt -lt 30; $attempt++) {
        Start-Sleep -Seconds 1
        $svc = Get-Service -Name $ServiceName -ErrorAction SilentlyContinue
        if ($null -eq $svc) {
            # As above: null here could mean the service was deleted (by another provisioning
            # attempt racing with this one) and is now merely marked for deletion, not truly gone.
            if (Wait-ForServiceRemoval -ServiceName $ServiceName) {
                return
            }

            throw "Timed out waiting for existing $ServiceName service to be deleted"
        }
    }

    if ($svc.Status -in $pendingStatuses) {
        throw "Timed out waiting for existing $ServiceName service to leave the $($svc.Status) state"
    }

    if ($svc.Status -ne 'Stopped' -and $svc.Status -ne 'StopPending') {
        # A concurrent removal can delete the service under us (1060/1072); the delete below handles that.
        Stop-ServiceAndWait -ServiceName $ServiceName -TimeoutSeconds 60 -CurrentStatus $svc.Status -AllowMissing
    }

    sc.exe delete "$ServiceName"
    if ($LASTEXITCODE -notin @(0, 1060, 1072)) {
        throw "sc.exe failed to delete existing $ServiceName service (exit code $LASTEXITCODE)"
    }

    if (Wait-ForServiceRemoval -ServiceName $ServiceName) {
        return
    }

    throw "Timed out waiting for existing $ServiceName service to be deleted"
}

function Invoke-NssmExe
{
    # Thin wrapper around the path-qualified nssm.exe invocation so tests can Mock it;
    # Pester cannot intercept a call like `& "$KubeDir\nssm.exe"` directly since path-qualified
    # commands bypass function/command name resolution.
    param(
        [Parameter(Mandatory = $true)][string]$KubeDir,
        [Parameter(Mandatory = $true, ValueFromRemainingArguments = $true)][string[]]$NssmArguments
    )
    & "$KubeDir\nssm.exe" @NssmArguments
}

function Invoke-Nssm
{
    param(
        [Parameter(Mandatory = $true)][string]$KubeDir,
        [Parameter(Mandatory = $true, ValueFromRemainingArguments = $true)][string[]]$NssmArguments
    )
    Invoke-NssmExe -KubeDir $KubeDir -NssmArguments $NssmArguments | RemoveNulls
    if ($LASTEXITCODE -ne 0)
    {
        throw "nssm.exe $( $NssmArguments -join ' ' ) failed (exit code $LASTEXITCODE)"
    }
}
