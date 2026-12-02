#!/bin/bash
# shellcheck disable=SC2286,SC2288,SC2317,SC2329

Describe 'ensure-no-dup.sh'
    SCRIPT="./parts/linux/cloud-init/artifacts/ensure-no-dup.sh"

    setup() {
        TEST_DIR=$(mktemp -d)
        CHAIN="${TEST_DIR}/chain"
        OUTPUT="${TEST_DIR}/output"
        CALLS="${TEST_DIR}/calls"
        CNI='{"plugins":[{"type":"bridge","bridge":"cbr0","promiscMode":true,"ipam":{"ranges":[[{"subnet":"10.244.0.0/24"}]]}}]}'
        CNI_EXISTS=true
        BRIDGE_EXISTS=true
        IP_READY=true
        FAIL_COMMAND=""
        printf '%s\n' '-p ARP -j ACCEPT' > "$OUTPUT"
        : > "$CALLS"
    }

    cleanup() {
        command rm -f "$CHAIN" "$OUTPUT" "$CALLS"
        rmdir "$TEST_DIR"
    }

    BeforeEach 'setup'
    AfterEach 'cleanup'

    function [ {
        case "$*" in
            "! -f /etc/cni/net.d/10-containerd-net.conflist ]")
                test "$CNI_EXISTS" != true ;;
            "! -f /sys/class/net/cbr0/address ]")
                test "$BRIDGE_EXISTS" != true ;;
            *) command [ "$@" ;;
        esac
    }

    jq() {
        if [ "$#" -eq 3 ] && [ "$3" = /etc/cni/net.d/10-containerd-net.conflist ]; then
            printf '%s\n' "$CNI" | command jq "$1" "$2"
        else
            command jq "$@"
        fi
    }

    cat() {
        if [ "$*" = /sys/class/net/cbr0/address ]; then
            echo '02:00:00:00:00:01'
        else
            command cat "$@"
        fi
    }

    ip() {
        if [ "$IP_READY" = true ]; then
            echo '    inet 10.244.0.1/24 scope global cbr0'
        fi
    }

    ebtables() {
        printf '%s\n' "$*" >> "$CALLS"
        if [ "$*" = "$FAIL_COMMAND" ]; then
            echo "injected ebtables failure: $*" >&2
            return 42
        fi
        case "$3 $4" in
            '-L AKS-DEDUP-PROMISC')
                [ -f "$CHAIN" ] || return 1
                printf 'Bridge table: filter\n\nBridge chain: AKS-DEDUP-PROMISC\n'
                sed 's/$/ /' "$CHAIN"
                ;;
            '-L OUTPUT')
                printf 'Bridge table: filter\n\nBridge chain: OUTPUT\n'
                sed 's/$/ /' "$OUTPUT"
                ;;
            '-N AKS-DEDUP-PROMISC')
                [ ! -f "$CHAIN" ] || return 1
                : > "$CHAIN"
                ;;
            '-F AKS-DEDUP-PROMISC')
                [ -f "$CHAIN" ] || return 1
                : > "$CHAIN"
                ;;
            '-A AKS-DEDUP-PROMISC')
                [ -f "$CHAIN" ] || return 1
                shift 4
                printf '%s\n' "$*" >> "$CHAIN"
                ;;
            '-A OUTPUT')
                shift 4
                printf '%s\n' "$*" >> "$OUTPUT"
                ;;
            *)
                echo "unexpected ebtables command: $*" >&2
                return 99
                ;;
        esac
    }

    run_script() {
        export CHAIN OUTPUT CALLS CNI="$CNI" CNI_EXISTS BRIDGE_EXISTS IP_READY FAIL_COMMAND
        export -f '[' jq cat ip ebtables
        bash "$SCRIPT"
    }

    run_twice() {
        run_script || return
        run_script || return
        printf 'rebuilds=%s\n' "$(grep -c -- '-F AKS-DEDUP-PROMISC' "$CALLS")"
    }

    expected_rules() {
        printf '%s\n' \
            '-p IPv4 -s 02:00:00:00:00:01 -o veth+ --ip-src 10.244.0.1 -j ACCEPT' \
            '-p IPv4 -s 02:00:00:00:00:01 -o veth+ --ip-src 10.244.0.0/24 -j DROP'
    }

    Describe 'IPv4 IPAM selection'
        Parameters
            '{"ranges":[[{"subnet":"10.244.0.0/24"}]]}'
            '{"subnet":"10.244.0.0/24"}'
            '{"ranges":[],"subnet":"10.244.0.0/24"}'
            '{"ranges":[[{"subnet":"fd00::/64"}],[{"subnet":"10.244.0.0/24"}]]}'
            '{"ranges":[[{"subnet":"10.244.0.0/24"}],[{"subnet":"fd00::/64"}]],"subnet":null}'
        End

        It 'installs ordered IPv4 rules and preserves unrelated OUTPUT rules'
            CNI=$(printf '%s\n' "$CNI" | command jq --argjson ipam "$1" '.plugins[0].ipam = $ipam')
            When run run_script
            The status should be success
            The output should include 'outputting AKS-DEDUP-PROMISC rules:'
            The contents of file "$CHAIN" should equal "$(expected_rules)"
            The contents of file "$OUTPUT" should equal "$(printf '%s\n' '-p ARP -j ACCEPT' '-j AKS-DEDUP-PROMISC')"
        End
    End

    It 'repairs a partial chain without duplicating its OUTPUT jump'
        expected_rules | head -n 1 > "$CHAIN"
        printf '%s\n' '-j AKS-DEDUP-PROMISC' >> "$OUTPUT"
        When run run_script
        The status should be success
        The output should include 'outputting AKS-DEDUP-PROMISC rules:'
        The contents of file "$CHAIN" should equal "$(expected_rules)"
        The contents of file "$OUTPUT" should equal "$(printf '%s\n' '-p ARP -j ACCEPT' '-j AKS-DEDUP-PROMISC')"
    End

    It 'repairs incorrectly ordered rules'
        expected_rules | tac > "$CHAIN"
        When run run_script
        The status should be success
        The output should include 'outputting AKS-DEDUP-PROMISC rules:'
        The contents of file "$CHAIN" should equal "$(expected_rules)"
    End

    It 'does not rebuild correct rules or duplicate jumps on repeated execution'
        When run run_twice
        The status should be success
        The output should include 'rebuilds=1'
        The contents of file "$CHAIN" should equal "$(expected_rules)"
        The contents of file "$OUTPUT" should equal "$(printf '%s\n' '-p ARP -j ACCEPT' '-j AKS-DEDUP-PROMISC')"
    End

    It 'does not duplicate an early OUTPUT hook in a large ruleset'
        expected_rules > "$CHAIN"
        {
            printf '%s\n' '-j AKS-DEDUP-PROMISC'
            awk 'BEGIN { for (i = 0; i < 5000; i++) print "-p ARP -j ACCEPT" }'
        } > "$OUTPUT"
        When run run_script
        The status should be success
        The output should include 'outputting AKS-DEDUP-PROMISC rules:'
        The contents of file "$CALLS" should not include '-t filter -A OUTPUT'
    End

    Describe 'missing IPv4 subnet'
        Parameters
            '{}'
            '{"subnet":null}'
            '{"ranges":[[{"subnet":"fd00::/64"}]]}'
            '{"ranges":[[{"subnet":"not-a-subnet"}]]}'
            '{"ranges":[[{"subnet":"10.244.0.0/33"}]]}'
            '{"ranges":[[{"subnet":"999.244.0.0/24"}]]}'
        End

        It 'fails before changing existing rules'
            CNI=$(printf '%s\n' "$CNI" | command jq --argjson ipam "$1" '.plugins[0].ipam = $ipam')
            expected_rules > "$CHAIN"
            When run run_script
            The status should equal 1
            The output should include "could not determine this node's IPv4 pod ipam subnet range"
            The contents of file "$CALLS" should equal ''
            The contents of file "$CHAIN" should equal "$(expected_rules)"
        End
    End

    It 'rejects a missing bridge name before changing rules'
        CNI='{"plugins":[{"type":"bridge","promiscMode":true}]}'
        When run run_script
        The status should equal 1
        The output should include 'could not determine the CNI bridge'
        The contents of file "$CALLS" should equal ''
    End

    Describe 'invalid CNI JSON'
        run_with_diagnostics() {
            run_script 2>&1
        }

        Parameters
            ''
            '{'
            '{bad'
        End

        It 'reports invalid CNI JSON before changing rules'
            CNI="$1"
            When run run_with_diagnostics
            The status should equal 1
            The output should include 'could not determine the CNI bridge'
            The contents of file "$CALLS" should equal ''
        End
    End

    It 'retries when the CNI configuration is not ready'
        CNI_EXISTS=false
        When run run_script
        The status should equal 1
        The output should include 'cni config not up yet'
        The contents of file "$CALLS" should equal ''
    End

    It 'retries when the bridge is not ready'
        BRIDGE_EXISTS=false
        When run run_script
        The status should equal 1
        The output should include 'bridge cbr0 not up yet'
        The contents of file "$CALLS" should equal ''
    End

    It 'retries when the bridge has no IPv4 address'
        IP_READY=false
        When run run_script
        The status should equal 1
        The output should include 'bridge cbr0 does not have an ipv4 address'
        The contents of file "$CALLS" should equal ''
    End

    It 'leaves non-promiscuous bridges alone'
        CNI=$(printf '%s\n' "$CNI" | command jq '.plugins[0].promiscMode = false')
        When run run_script
        The status should be success
        The output should include 'not in promiscuous mode'
        The contents of file "$CALLS" should equal ''
    End

    Describe 'command failures'
        Parameters
            '-t filter -N AKS-DEDUP-PROMISC'
            '-t filter -F AKS-DEDUP-PROMISC'
            '-t filter -A AKS-DEDUP-PROMISC -p IPv4 -s 02:00:00:00:00:01 -o veth+ --ip-src 10.244.0.1 -j ACCEPT'
            '-t filter -A AKS-DEDUP-PROMISC -p IPv4 -s 02:00:00:00:00:01 -o veth+ --ip-src 10.244.0.0/24 -j DROP'
            '-t filter -L OUTPUT --Lmac2'
            '-t filter -A OUTPUT -j AKS-DEDUP-PROMISC'
        End

        It 'propagates the failure instead of reporting success'
            FAIL_COMMAND="$1"
            When run run_script
            The status should equal 42
            The error should include 'injected ebtables failure'
            The output should not include 'outputting AKS-DEDUP-PROMISC rules:'
        End
    End
End
