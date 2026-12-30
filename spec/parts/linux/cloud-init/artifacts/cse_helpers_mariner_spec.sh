#!/bin/bash

Describe 'Mariner and OSGuard cache retry scope'
    Include "./parts/linux/cloud-init/artifacts/azlosguard/cse_helpers_osguard.sh"
    Include "./parts/linux/cloud-init/artifacts/mariner/cse_helpers_mariner.sh"
    Include "./parts/linux/cloud-init/artifacts/mariner/cse_install_mariner.sh"
    Include "./parts/linux/cloud-init/artifacts/cse_config_gpu.sh"

    # Keep the helper's fixed /tmp output path isolated from other test runs.
    tee() {
        command tee "${SHELLSPEC_TMPBASE}/makecache.out"
    }
    cat() {
        case "$1" in
            /tmp/dnf-makecache.out|/tmp/tdnf-makecache.out)
                command cat "${SHELLSPEC_TMPBASE}/makecache.out" ;;
            *) command cat "$@" ;;
        esac
    }
    sleep() { :; }
    tdnf() { dnf "$@"; }

    refresh_with_caller_variables() {
        local retries=3
        local i=2
        local dnf_makecache_output=caller-output
        local tdnf_makecache_output=caller-output
        local status=0
        "$1" || status=$?
        echo "caller: retries=$retries i=$i dnf=$dnf_makecache_output tdnf=$tdnf_makecache_output"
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

    Describe 'cache refresh variable scope'
        Parameters
            dnf_makecache dnf
            tdnf_makecache tdnf
        End

        It 'preserves caller variables when metadata refresh succeeds'
            dnf() { echo "Metadata cache created."; }

            When call refresh_with_caller_variables "$1"

            The status should be success
            The output should include "Executed $2 makecache -y 1 times"
            The output should include "caller: retries=3 i=2 dnf=caller-output tdnf=caller-output"
        End

        It 'preserves caller variables when metadata refresh exhausts its retries'
            dnf() { echo "Error: Failed to download metadata"; return 1; }

            When call refresh_with_caller_variables "$1"

            The status should equal 1
            The output should include "Error: Failed to download metadata"
            The output should include "caller: retries=3 i=2 dnf=caller-output tdnf=caller-output"
            The output should not include "Executed $2 makecache"
        End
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

    Describe 'package retries with failing metadata refreshes'
        setup_package_retries() {
            package_calls="${SHELLSPEC_TMPBASE}/package-calls"
            cache_calls="${SHELLSPEC_TMPBASE}/cache-calls"
            sleep_calls="${SHELLSPEC_TMPBASE}/sleep-calls"
            : > "$package_calls"
            : > "$cache_calls"
            : > "$sleep_calls"
            successful_attempt=0
        }
        BeforeEach 'setup_package_retries'

        sleep() { echo "$1" >> "$sleep_calls"; }
        dnf() {
            if [ "$1" = "makecache" ]; then
                echo refresh >> "$cache_calls"
                echo "Error: Failed to download metadata"
                return 1
            fi
            echo "$1" >> "$package_calls"
            [ "$(wc -l < "$package_calls")" -eq "$successful_attempt" ]
        }

        run_package_retries() {
            local operation=$1
            local attempts=$2
            local wait_sleep=$3
            local attempt_timeout=$4
            local args=("$attempts" "$wait_sleep" "$attempt_timeout")
            local status=0
            case "$operation" in
                dnf_install) args+=(kubelet) ;;
                dnf_install_amd_ama_core_package) args=(1.5.0 "${args[@]}") ;;
                *) args+=("${SHELLSPEC_TMPBASE}/downloads" kubelet) ;;
            esac

            export -f dnf tdnf tee cat sleep
            export package_calls cache_calls sleep_calls successful_attempt SHELLSPEC_TMPBASE
            # A separate shell keeps errexit active despite the status capture below.
            bash -e -c '
                . ./parts/linux/cloud-init/artifacts/azlosguard/cse_helpers_osguard.sh >/dev/null
                . ./parts/linux/cloud-init/artifacts/mariner/cse_helpers_mariner.sh >/dev/null
                . ./parts/linux/cloud-init/artifacts/cse_config_gpu.sh
                "$@"
            ' package-retries "$operation" "${args[@]}" \
                >"${SHELLSPEC_TMPBASE}/package-output" || status=$?
            echo "package attempts: $(wc -l < "$package_calls" | tr -d ' ')"
            echo "cache attempts: $(wc -l < "$cache_calls" | tr -d ' ')"
            awk '{total += $1} END {print "retry sleep seconds: " total+0}' "$sleep_calls"
            return "$status"
        }

        Describe 'exhausted package retries'
            Parameters
                dnf_install 30 1 600 29
                dnf_download 30 1 600 29
                dnf_install 120 5 25 595
                dnf_download 120 5 25 595
                tdnf_download 30 1 600 29
                tdnf_download 120 5 25 595
                dnf_install_amd_ama_core_package 30 1 600 29
            End

            It 'exhausts the package retry budget under errexit without nested cache waits'
                When call run_package_retries "$1" "$2" "$3" "$4"

                The status should equal 1
                The output line 1 should equal "package attempts: $2"
                The output line 2 should equal "cache attempts: $(($2 - 1))"
                The output line 3 should equal "retry sleep seconds: $5"
                The error should include "Warning:"
            End
        End

        Describe 'package recovery after metadata failures'
            Parameters
                dnf_install
                dnf_download
                tdnf_download
                dnf_install_amd_ama_core_package
            End

            It 'can succeed on the last configured package attempt under errexit'
                successful_attempt=3

                When call run_package_retries "$1" 3 1 600

                The status should be success
                The output line 1 should equal "package attempts: 3"
                The output line 2 should equal "cache attempts: 2"
                The output line 3 should equal "retry sleep seconds: 2"
                The error should include "Warning:"
            End
        End
    End
End

Describe 'cse_helpers_mariner.sh'
    Include "./parts/linux/cloud-init/artifacts/mariner/cse_helpers_mariner.sh"

    Describe 'dnf_download'
        download_dir="$PWD/spec/tmp/dnf-download"

        cleanup() {
            rm -rf "$download_dir"
        }
        AfterEach 'cleanup'

        dnf() {
            echo "dnf $*"
        }
        dnf_makecache() {
            echo "dnf_makecache"
        }
        sleep() {
            return 0
        }

        It 'passes --downloaddir to dnf download on Azure Linux 3'
            OS_VERSION="3.0"
            When call dnf_download 3 1 600 "$download_dir" kubelet-1.37.0-1.azl3
            The line 1 of output should equal "dnf download --resolve --downloaddir=$download_dir kubelet-1.37.0-1.azl3"
            The output should not include "--destdir"
            The status should be success
        End

        It 'passes --destdir to dnf download on Azure Linux 4, whose dnf5 rejects --downloaddir'
            OS_VERSION="4.0"
            When call dnf_download 3 1 600 "$download_dir" kubelet-1.37.0-25.azl4
            The line 1 of output should equal "dnf download --resolve --destdir=$download_dir kubelet-1.37.0-25.azl4"
            The output should not include "--downloaddir"
            The status should be success
        End

        It 'refreshes the cache between attempts and fails after the last one'
            OS_VERSION="4.0"
            dnf() {
                echo "dnf $*"
                return 2
            }
            When call dnf_download 3 1 600 "$download_dir" kubelet-1.37.0-25.azl4
            The status should be failure
            The lines of output should equal 5
            The line 2 of output should equal "dnf_makecache"
        End
    End
End
