#!/bin/bash

Describe 'Mariner dnf_makecache retry scope'
    Include "./parts/linux/cloud-init/artifacts/mariner/cse_helpers_mariner.sh"
    Include "./parts/linux/cloud-init/artifacts/mariner/cse_install_mariner.sh"

    # Keep the helper's fixed /tmp output path isolated from other test runs.
    tee() {
        command tee "${SHELLSPEC_TMPBASE}/dnf-makecache.out"
    }
    cat() {
        if [ "$1" = "/tmp/dnf-makecache.out" ]; then
            command cat "${SHELLSPEC_TMPBASE}/dnf-makecache.out"
        else
            command cat "$@"
        fi
    }
    sleep() { :; }

    refresh_with_caller_variables() {
        local retries=3
        local i=2
        local dnf_makecache_output=caller-output
        local status=0
        dnf_makecache || status=$?
        echo "caller: retries=$retries i=$i output=$dnf_makecache_output"
        return "$status"
    }

    query_with_refresh_summary() {
        local status=0
        getLatestRPMPackageVersion kubelet 1.34.7 2 0 \
            2>"${SHELLSPEC_TMPBASE}/query.err" || status=$?
        command cat "${SHELLSPEC_TMPBASE}/query.err" >&2
        echo "metadata cleanups: $(grep -c '^clean metadata$' "${SHELLSPEC_TMPBASE}/query.err")"
        return "$status"
    }

    It 'preserves caller variables when metadata refresh succeeds'
        dnf() { echo "Metadata cache created."; }

        When call refresh_with_caller_variables

        The status should be success
        The output should include "Executed dnf makecache -y 1 times"
        The output should include "caller: retries=3 i=2 output=caller-output"
    End

    It 'preserves caller variables when metadata refresh exhausts its retries'
        dnf() { echo "Error: Failed to download metadata"; return 1; }

        When call refresh_with_caller_variables

        The status should equal 1
        The output should include "Error: Failed to download metadata"
        The output should include "caller: retries=3 i=2 output=caller-output"
        The output should not include "Executed dnf makecache"
    End

    It 'keeps package-query attempts and the final-attempt guard independent of cache retries'
        dnf() {
            if [ "$1" = "clean" ]; then
                echo "clean metadata"
                return 0
            fi
            echo "Error: Failed to download metadata"
            return 1
        }

        When call query_with_refresh_summary

        The status should equal 1
        The output should equal "metadata cleanups: 1"
        The error should include "Attempt 1/2:"
        The error should include "Attempt 2/2:"
        The error should not include "Attempt 2/10:"
        The error should include "Warning: dnf_makecache failed"
    End
End
