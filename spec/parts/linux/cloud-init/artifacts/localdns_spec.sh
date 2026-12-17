#!/bin/bash

lsb_release() {
    echo "mock lsb_release"
}

# localdns.sh sources the limit functions from next to itself on a node; here, from the repo.
LOCALDNS_LIMITS_SCRIPT=./parts/linux/cloud-init/artifacts/localdns-limits.sh

# A running localdns.slice on the CSE limits of the e2e node config (2008 millicores, 128 MB), with
# systemctl standing in for the calls localdns-limits.sh makes.
use_fake_localdns_slice() {
    Include ./spec/parts/linux/cloud-init/artifacts/localdns_limits_fakes.sh
    setup_fake_localdns_slice "$1" "200.8%" "128M"
    systemctl() {
        fake_localdns_systemctl "$@"
    }
}

Describe 'localdns.sh'

# This section tests - verify_localdns_corefile, verify_localdns_slicefile, verify_localdns_binary, replace_azurednsip_in_corefile.
# These functions are defined in parts/linux/cloud-init/artifacts/localdns.sh file.
#------------------------------------------------------------------------------------------------------------------------------------
    Describe 'verify_localdns_files'
        check_file_permissions() {
            local file=$1
            local expected_perms=$2
            local actual_perms=$(stat -c '%a' "$file" 2>/dev/null)
            [ "$actual_perms" = "$expected_perms" ]
        }

        setup() {
            Include "./parts/linux/cloud-init/artifacts/localdns.sh"

            TEST_DIR="/tmp/localdnstest"
            LOCALDNS_SCRIPT_PATH="${TEST_DIR}/opt/azure/containers/localdns"
            LOCALDNS_CORE_FILE="${LOCALDNS_SCRIPT_PATH}/localdns.corefile"
            LIVEPATCHED_LOCALDNS_CORE_FILE="${LOCALDNS_SCRIPT_PATH}/livepatched.localdns.corefile"
            UPDATED_LOCALDNS_CORE_FILE="${LOCALDNS_SCRIPT_PATH}/updated.localdns.corefile"
            LOCALDNS_VNET_DNS_FORWARD_SERVERS_FILE="${TEST_DIR}/run/localdns/vnet-dns-forward-servers"
            LOCALDNS_LPS_REJECTED_MARKER="${TEST_DIR}/run/localdns/lps-corefile-rejected"
            LOCALDNS_EVENTS_DIR="${TEST_DIR}/events"
            # No kubelet kubeconfig yet, i.e. a bootstrap start.
            KUBECONFIG="${TEST_DIR}/var/lib/kubelet/kubeconfig"
            mkdir -p "$LOCALDNS_SCRIPT_PATH"
            # CSE opted this node's agent pool into live patching.
            LOCALDNS_ENVIRONMENT_FILE="${TEST_DIR}/etc/localdns/environment"
            mkdir -p "$(dirname "${LOCALDNS_ENVIRONMENT_FILE}")"
            echo "SHOULD_ENABLE_LOCALDNS_LIVE_PATCHING=true" > "${LOCALDNS_ENVIRONMENT_FILE}"
            # Use production-realistic corefile format with brace syntax
            cat > "$LOCALDNS_CORE_FILE" <<'EOF'
.:5353 {
    forward . 168.63.129.16 {
        except health-check.localdns.local
    }
}
EOF
            cat > "$UPDATED_LOCALDNS_CORE_FILE" <<'EOF'
.:5353 {
    forward . 168.63.129.16 {
        except health-check.localdns.local
    }
}
EOF

            LOCALDNS_SLICE_PATH="${TEST_DIR}/etc/systemd/system"
            LOCALDNS_SLICE_FILE="${LOCALDNS_SLICE_PATH}/localdns.slice"
            mkdir -p "$LOCALDNS_SLICE_PATH"
            echo "localdns slice file" >> "$LOCALDNS_SLICE_FILE"

            COREDNS_BINARY_PATH="${TEST_DIR}/opt/azure/containers/localdns/binary/coredns"
            mkdir -p "$(dirname "$COREDNS_BINARY_PATH")"
    cat <<EOF > "$COREDNS_BINARY_PATH"
#!/bin/bash
if [[ "\$1" == "--version" ]]; then
    echo "mock v1.12.0  linux/amd64"
    exit 0
fi
EOF
            chmod +x "$COREDNS_BINARY_PATH"
            RESOLV_CONF="${TEST_DIR}/run/systemd/resolve/resolv.conf"
            mkdir -p "$(dirname "$RESOLV_CONF")"
cat <<EOF > "$RESOLV_CONF"
nameserver 10.0.0.1
nameserver 10.0.0.2
nameserver 10.0.0.3
nameserver 10.0.0.4
EOF

        }
        cleanup() {
            rm -rf "$LOCALDNS_SCRIPT_PATH"
            rm -rf "$LOCALDNS_SLICE_PATH"
            rm -rf "$COREDNS_BINARY_PATH"
            rm -rf "$RESOLV_CONF"
            rm -rf "${TEST_DIR}/run" "${TEST_DIR}/var" "${TEST_DIR}/blocker" "$LOCALDNS_EVENTS_DIR"
        }
        BeforeEach 'setup'
        AfterEach 'cleanup'
        #------------------------ regenerate_localdns_corefile ---------------------------------------------
        It 'should regenerate corefile successfully when LOCALDNS_COREFILE_BASE is set'
            rm -f "$LOCALDNS_CORE_FILE"
            LOCALDNS_COREFILE_BASE=$(echo ".:5353 {
    forward . 168.63.129.16
}" | base64)
            When run regenerate_localdns_corefile
            The status should be success
            The stdout should include "Regenerating localdns corefile at $LOCALDNS_CORE_FILE"
            The stdout should include "Successfully regenerated localdns corefile."
            The stderr should include "Using LOCALDNS_COREFILE_BASE"
            The path "$LOCALDNS_CORE_FILE" should be file
        End

        It 'should fail to regenerate when no corefile variants are available'
            rm -f "$LOCALDNS_CORE_FILE"
            unset LOCALDNS_COREFILE_BASE
            unset LOCALDNS_COREFILE_WITH_HOSTS
            When run regenerate_localdns_corefile
            The status should be failure
            The stdout should include "No corefile selected. Cannot regenerate corefile."
            The stderr should include "No corefile variants available in environment."
        End

        It 'should set correct permissions on regenerated corefile'
            rm -f "$LOCALDNS_CORE_FILE"
            LOCALDNS_COREFILE_BASE=$(echo ".:5353 {
    forward . 168.63.129.16
}" | base64)
            When run regenerate_localdns_corefile
            The status should be success
            The stdout should include "Successfully regenerated localdns corefile."
            The stderr should include "Using LOCALDNS_COREFILE_BASE"
            The path "$LOCALDNS_CORE_FILE" should be file
        End

        #------------------------ verify_localdns_corefile -------------------------------------------------
        It 'should return success if localdns corefile exists and is not empty'
            When run verify_localdns_corefile
            The status should be success
        End

        It 'should succeed without regeneration if corefile exists and is not empty'
            echo ".:5353 {
    forward . 168.63.129.16
}" > "$LOCALDNS_CORE_FILE"
            When run verify_localdns_corefile
            The status should be success
        End

        It 'should regenerate and succeed if corefile is missing and LOCALDNS_COREFILE_BASE is set'
            rm -f "$LOCALDNS_CORE_FILE"
            LOCALDNS_COREFILE_BASE=$(echo ".:5353 {
    forward . 168.63.129.16
}" | base64)
            When run verify_localdns_corefile
            The status should be success
            The stdout should include "Attempting to regenerate localdns corefile..."
            The stdout should include "Localdns corefile regenerated successfully."
            The stderr should include "Using LOCALDNS_COREFILE_BASE"
        End

        It 'should return failure if localdns corefile does not exist and regeneration fails'
            rm -f "$LOCALDNS_CORE_FILE"
            unset LOCALDNS_COREFILE_BASE
            unset LOCALDNS_COREFILE_WITH_HOSTS
            When run verify_localdns_corefile
            The status should be failure
            The stdout should include "Localdns corefile either does not exist or is empty at $LOCALDNS_CORE_FILE."
            The stdout should include "Attempting to regenerate localdns corefile..."
            The stdout should include "No corefile selected. Cannot regenerate corefile."
            The stderr should include "No corefile variants available in environment."
        End

        It 'should return failure if localdns corefile is empty and regeneration fails'
            > "$LOCALDNS_CORE_FILE"
            When run verify_localdns_corefile
            The status should be failure
            The stdout should include "Localdns corefile either does not exist or is empty at $LOCALDNS_CORE_FILE."
            The stdout should include "Attempting to regenerate localdns corefile..."
            The stderr should include "No corefile variants available in environment."
        End

        It 'should return failure if LOCALDNS_CORE_FILE is unset'
            unset LOCALDNS_CORE_FILE
            When run verify_localdns_corefile
            The status should be failure
            The stdout should include "LOCALDNS_CORE_FILE is not set or is empty."
        End

        #------------------------ verify_localdns_slicefile ------------------------------------------------
        It 'should return success if localdns slicefile exists and is not empty'
            When run verify_localdns_slicefile
            The status should be success
        End

        It 'should return failure if localdns slicefile does not exist'
            rm -f "$LOCALDNS_SLICE_FILE"
            When run verify_localdns_slicefile
            The status should be failure
            The stdout should include "Localdns slice file does not exist at $LOCALDNS_SLICE_FILE."
        End

        It 'should return failure if localdns slicefile is empty'
            > "$LOCALDNS_SLICE_FILE"
            When run verify_localdns_slicefile
            The status should be failure
            The stdout should include "Localdns slice file does not exist at $LOCALDNS_SLICE_FILE."
        End

        It 'should return failure if LOCALDNS_SLICE_FILE is unset'
            unset LOCALDNS_SLICE_FILE
            When run verify_localdns_slicefile
            The status should be failure
            The stdout should include "LOCALDNS_SLICE_FILE is not set or is empty."
        End

        #------------------------- verify_localdns_binary -----------------------------------------------------
        It 'should return success if coredns binary exists and is executable'
            When run verify_localdns_binary
            The status should be success
        End

        It 'should return failure if coredns binary does not exist'
            rm -f "$COREDNS_BINARY_PATH"
            When run verify_localdns_binary
            The status should be failure
            The stdout should include "Coredns binary either doesn't exist or isn't executable at $COREDNS_BINARY_PATH."
        End

        It 'should return failure if coredns binary is not executable'
            chmod -x "$COREDNS_BINARY_PATH"
            When run verify_localdns_binary
            The status should be failure
            The stdout should include "Coredns binary either doesn't exist or isn't executable at $COREDNS_BINARY_PATH."
        End

        It 'should return failure if coredns --version command fails'
            echo '#!/bin/bash' > "$COREDNS_BINARY_PATH"
            echo 'exit 1' >> "$COREDNS_BINARY_PATH"
            chmod +x "$COREDNS_BINARY_PATH"
            When run verify_localdns_binary
            The status should be failure
            The stdout should include "Failed to execute '--version'."
        End

        #------------------------- replace_azurednsip_in_corefile -----------------------------------------------
        It 'should replace 168.63.129.16 with UpstreamDNSIP if it is not same as AzureDNSIP'
            When run replace_azurednsip_in_corefile
            The status should be success
            The file "${UPDATED_LOCALDNS_CORE_FILE}" should be exist
            The contents of file "${UPDATED_LOCALDNS_CORE_FILE}" should include "forward . 10.0.0.1 10.0.0.2 10.0.0.3 10.0.0.4"
            The stdout should include "Found upstream VNET DNS servers: 10.0.0.1 10.0.0.2 10.0.0.3 10.0.0.4"
            The stdout should include "Replacing Azure DNS IP 168.63.129.16 with upstream VNET DNS servers 10.0.0.1 10.0.0.2 10.0.0.3 10.0.0.4"
            The stdout should include "Successfully updated ${UPDATED_LOCALDNS_CORE_FILE}"
            # Ensure brace is NOT captured as an IP in the prom file
            The contents of file "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" should not include 'ip="{"'
        End

        It 'should create forward_ips.prom file when corefile is updated'
            When run replace_azurednsip_in_corefile
            The status should be success
            The file "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" should be exist
            The stdout should include "Successfully exported forward IPs to ${LOCALDNS_SCRIPT_PATH}/forward_ips.prom"
            # Ensure brace is NOT captured as an IP in the prom file
            The contents of file "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" should not include 'ip="{"'
        End

        It 'should export VnetDNS forward IP to prom file with correct format'
            # Setup corefile with health-check block + VnetDNS block (matches production layout).
            # The health-check block has bind 169.254.10.10/11 but no forward directive —
            # the parser must not produce false positives from it.
            cat > "$LOCALDNS_CORE_FILE" <<EOF
health-check.localdns.local:53 {
    bind 169.254.10.10 169.254.10.11
    whoami
}
.:53 {
    bind 169.254.10.10
    forward . 168.63.129.16 {
        except health-check.localdns.local
    }
}
EOF
            When run replace_azurednsip_in_corefile
            The status should be success
            The file "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" should be exist
            The contents of file "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" should include "localdns_vnetdns_forward_info"
            # Verify complete metric format with both IP and status labels
            The contents of file "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" should include 'localdns_vnetdns_forward_info{ip="10.0.0.1",block=".:53",status="ok"} 1'
            # Ensure brace is NOT captured as an IP
            The contents of file "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" should not include 'ip="{"'
            The stdout should include "Successfully exported forward IPs to ${LOCALDNS_SCRIPT_PATH}/forward_ips.prom"
        End

        It 'should export KubeDNS forward IP to prom file with correct format'
            # Setup corefile with health-check + VnetDNS + KubeDNS blocks (matches production layout)
            cat > "$LOCALDNS_CORE_FILE" <<EOF
health-check.localdns.local:53 {
    bind 169.254.10.10 169.254.10.11
    whoami
}
.:53 {
    bind 169.254.10.10
    forward . 168.63.129.16 {
        except health-check.localdns.local
    }
}
.:53 {
    bind 169.254.10.11
    forward . 168.63.129.16 {
        except health-check.localdns.local
    }
}
EOF
            When run replace_azurednsip_in_corefile
            The status should be success
            The file "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" should be exist
            The contents of file "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" should include "localdns_vnetdns_forward_info"
            The contents of file "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" should include "localdns_kubedns_forward_info"
            # Verify complete metric format with both IP and status labels
            The contents of file "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" should include 'localdns_vnetdns_forward_info{ip="10.0.0.1",block=".:53",status="ok"} 1'
            The contents of file "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" should include 'localdns_kubedns_forward_info{ip="10.0.0.1",block=".:53",status="ok"} 1'
            # Ensure brace is NOT captured as an IP
            The contents of file "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" should not include 'ip="{"'
            The stdout should include "Successfully exported forward IPs to ${LOCALDNS_SCRIPT_PATH}/forward_ips.prom"
        End

        It 'should export multiple VnetDNS forward IPs to prom file'
            # Setup corefile with health-check + VnetDNS block with multiple forward IPs
            cat > "$LOCALDNS_CORE_FILE" <<EOF
health-check.localdns.local:53 {
    bind 169.254.10.10 169.254.10.11
    whoami
}
.:53 {
    bind 169.254.10.10
    forward . 168.63.129.16 {
        except health-check.localdns.local
    }
}
EOF
            When run replace_azurednsip_in_corefile
            The status should be success
            The file "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" should be exist
            # Verify all 4 IPs are exported as separate metric lines
            The contents of file "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" should include 'localdns_vnetdns_forward_info{ip="10.0.0.1",block=".:53",status="ok"} 1'
            The contents of file "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" should include 'localdns_vnetdns_forward_info{ip="10.0.0.2",block=".:53",status="ok"} 1'
            The contents of file "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" should include 'localdns_vnetdns_forward_info{ip="10.0.0.3",block=".:53",status="ok"} 1'
            The contents of file "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" should include 'localdns_vnetdns_forward_info{ip="10.0.0.4",block=".:53",status="ok"} 1'
            # Ensure brace is NOT captured as an IP
            The contents of file "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" should not include 'ip="{"'
            The stdout should include "Successfully exported forward IPs to ${LOCALDNS_SCRIPT_PATH}/forward_ips.prom"
        End

        It 'should export multiple KubeDNS forward IPs to prom file'
            # Setup corefile with health-check + VnetDNS + KubeDNS blocks with multiple forward IPs
            cat > "$LOCALDNS_CORE_FILE" <<EOF
health-check.localdns.local:53 {
    bind 169.254.10.10 169.254.10.11
    whoami
}
.:53 {
    bind 169.254.10.10
    forward . 168.63.129.16 {
        except health-check.localdns.local
    }
}
.:53 {
    bind 169.254.10.11
    forward . 168.63.129.16 {
        except health-check.localdns.local
    }
}
EOF
            When run replace_azurednsip_in_corefile
            The status should be success
            The file "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" should be exist
            # Verify all 4 IPs are exported for both VnetDNS and KubeDNS
            The contents of file "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" should include 'localdns_vnetdns_forward_info{ip="10.0.0.1",block=".:53",status="ok"} 1'
            The contents of file "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" should include 'localdns_vnetdns_forward_info{ip="10.0.0.2",block=".:53",status="ok"} 1'
            The contents of file "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" should include 'localdns_vnetdns_forward_info{ip="10.0.0.3",block=".:53",status="ok"} 1'
            The contents of file "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" should include 'localdns_vnetdns_forward_info{ip="10.0.0.4",block=".:53",status="ok"} 1'
            The contents of file "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" should include 'localdns_kubedns_forward_info{ip="10.0.0.1",block=".:53",status="ok"} 1'
            The contents of file "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" should include 'localdns_kubedns_forward_info{ip="10.0.0.2",block=".:53",status="ok"} 1'
            The contents of file "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" should include 'localdns_kubedns_forward_info{ip="10.0.0.3",block=".:53",status="ok"} 1'
            The contents of file "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" should include 'localdns_kubedns_forward_info{ip="10.0.0.4",block=".:53",status="ok"} 1'
            # Ensure brace is NOT captured as an IP
            The contents of file "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" should not include 'ip="{"'
            The stdout should include "Successfully exported forward IPs to ${LOCALDNS_SCRIPT_PATH}/forward_ips.prom"
        End

        It 'should export missing status when no forward IPs are configured'
            # Setup corefile with health-check block but no forward directive in VnetDNS/KubeDNS blocks
            cat > "$LOCALDNS_CORE_FILE" <<EOF
health-check.localdns.local:53 {
    bind 169.254.10.10 169.254.10.11
    whoami
}
.:53 {
    bind 169.254.10.10
    # No forward directive here
}
.:53 {
    bind 169.254.10.11
    # No forward directive here
}
EOF
            When run replace_azurednsip_in_corefile
            The status should be success
            The file "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" should be exist
            # Verify status="missing" when no forward IPs are found
            The contents of file "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" should include 'localdns_vnetdns_forward_info{ip="unknown",block="none",status="missing"} 0'
            The contents of file "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" should include 'localdns_kubedns_forward_info{ip="unknown",block="none",status="missing"} 0'
            The stdout should include "Successfully exported forward IPs to ${LOCALDNS_SCRIPT_PATH}/forward_ips.prom"
        End

        It 'should fetch LocalDNS LPS config through aks-node-controller when binary exists'
            use_fake_localdns_slice "${TEST_DIR}/slice"
            AKS_NODE_CONTROLLER_BINARY="${TEST_DIR}/aks-node-controller"
            cat > "${AKS_NODE_CONTROLLER_BINARY}" <<'EOF'
#!/bin/bash
echo "anc args: $*"
echo "version: v2"
echo "rendered"
exit 0
EOF
            chmod +x "${AKS_NODE_CONTROLLER_BINARY}"

            When run refresh_localdns_corefile_from_lps
            The status should be success
            The output should include "anc args: localdns fetch-config --output ${LIVEPATCHED_LOCALDNS_CORE_FILE}"
            The output should include "LocalDNS LPS config fetch outcome: anc args: localdns fetch-config --output ${LIVEPATCHED_LOCALDNS_CORE_FILE}"
            The output should include "rendered"
        End

        It 'should skip LocalDNS LPS config fetch when aks-node-controller binary is missing'
            AKS_NODE_CONTROLLER_BINARY="${TEST_DIR}/missing-aks-node-controller"
            When run refresh_localdns_corefile_from_lps
            The status should be success
            The output should include "AKS node controller binary not found at ${AKS_NODE_CONTROLLER_BINARY}; skipping LocalDNS LPS config fetch."
        End

        It 'should set correct permissions on forward_ips.prom file'
            When run replace_azurednsip_in_corefile
            The status should be success
            The path "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" should be file
            The stdout should include "Successfully exported forward IPs to ${LOCALDNS_SCRIPT_PATH}/forward_ips.prom"
            Assert check_file_permissions "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" "644"
        End

        It 'should fail if resolv.conf not found'
            rm -f "$RESOLV_CONF"
            When run replace_azurednsip_in_corefile
            The status should be failure
            The stdout should include ""$RESOLV_CONF" not found."
        End

        It 'uses the upstream DNS that returns on the last retry after the startup check passed'
            sleep_calls=0
            sleep() {
                [ "$1" = 0.25 ] || return 1
                sleep_calls=$((sleep_calls + 1))
                if [ "$sleep_calls" -eq 12 ]; then
                    printf 'nameserver 10.0.0.5\n' > "$RESOLV_CONF"
                fi
            }
            render_after_reload() {
                printf 'nameserver 168.63.129.16\n' > "$RESOLV_CONF"
                wait_for_localdns_removed_from_resolv_conf 5 || return 1
                : > "$RESOLV_CONF"
                replace_azurednsip_in_corefile || return 1
                echo "retries=$sleep_calls"
            }
            When call render_after_reload
            The status should be success
            The stdout should include 'retries=12'
            The contents of file "${UPDATED_LOCALDNS_CORE_FILE}" should include 'forward . 10.0.0.5'
            The path "$LOCALDNS_EVENTS_DIR" should not be exist
        End

        It 'reports one startup failure after exhausting retries for an empty resolv.conf'
            : > "$RESOLV_CONF"
            sleep_calls=0
            sleep() { sleep_calls=$((sleep_calls + 1)); }
            read_retry_result() {
                local status=0
                replace_azurednsip_in_corefile || status=$?
                echo "retries=$sleep_calls"
                jq -sr '"startup_events=\(length)", .[].TaskName' "$LOCALDNS_EVENTS_DIR"/*.json
                return "$status"
            }
            When call read_retry_result
            The status should equal 1
            The stdout should include 'retries=12'
            The stdout should include 'startup_events=1'
            The stdout should include 'AKS.Runtime.localDNS.startup.Failed'
            The file "${UPDATED_LOCALDNS_CORE_FILE}" should be exist
            The stdout should include "No Upstream VNET DNS servers found in "$RESOLV_CONF"."
            The contents of file "${UPDATED_LOCALDNS_CORE_FILE}" should include "forward . 168.63.129.16"
        End

        It 'should not replace 168.63.129.16 with UpstreamDNSIP if it is ""'
cat <<EOF > "$RESOLV_CONF"
nameserver ""
EOF
            When run replace_azurednsip_in_corefile
            The status should be failure
            The file "${UPDATED_LOCALDNS_CORE_FILE}" should be exist
            The stdout should include "No Upstream VNET DNS servers found in "$RESOLV_CONF"."
            The contents of file "${UPDATED_LOCALDNS_CORE_FILE}" should include "forward . 168.63.129.16"
        End

        It 'should not replace 168.63.129.16 with UpstreamDNSIP if it is blank'
cat <<EOF > "$RESOLV_CONF"
nameserver
EOF
            When run replace_azurednsip_in_corefile
            The status should be failure
            The file "${UPDATED_LOCALDNS_CORE_FILE}" should be exist
            The stdout should include "No Upstream VNET DNS servers found in "$RESOLV_CONF"."
            The contents of file "${UPDATED_LOCALDNS_CORE_FILE}" should include "forward . 168.63.129.16"
        End

        It 'should not replace 168.63.129.16 with UpstreamDNSIP if it is same as AzureDNSIP'
cat <<EOF > "$RESOLV_CONF"
nameserver 168.63.129.16
EOF
            When run replace_azurednsip_in_corefile
            The status should be success
            The file "${UPDATED_LOCALDNS_CORE_FILE}" should be exist
            The contents of file "${UPDATED_LOCALDNS_CORE_FILE}" should include "forward . 168.63.129.16"
            The stdout should include "Found upstream VNET DNS servers: 168.63.129.16"
            The stdout should include "Skipping DNS IP replacement. Upstream VNET DNS servers (168.63.129.16) match either Azure DNS IP (168.63.129.16) or localdns node listener IP (169.254.10.10)"
        End

        It 'should not replace 168.63.129.16 with UpstreamDNSIP if it is same as localdns node listener IP'
cat <<EOF > "$RESOLV_CONF"
nameserver 169.254.10.10
EOF
            When run replace_azurednsip_in_corefile
            The status should be success
            The file "${UPDATED_LOCALDNS_CORE_FILE}" should be exist
            The contents of file "${UPDATED_LOCALDNS_CORE_FILE}" should include "forward . 168.63.129.16"
            The stdout should include "Skipping DNS IP replacement. Upstream VNET DNS servers (169.254.10.10) match either Azure DNS IP (168.63.129.16) or localdns node listener IP (169.254.10.10)"
        End

        It 'should return failure if AZURE_DNS_IP is unset'
            unset AZURE_DNS_IP
            When run replace_azurednsip_in_corefile
            The status should be failure
            The stdout should include "AZURE_DNS_IP is not set or is empty."
        End

        #------------------------- VNet DNS forward servers record ---------------------------------------------
        It 'should record the substituted VNet DNS servers for the live-patching handler'
            When run replace_azurednsip_in_corefile
            The status should be success
            The stdout should include "Recorded VNet DNS forward servers at ${LOCALDNS_VNET_DNS_FORWARD_SERVERS_FILE}: 10.0.0.1 10.0.0.2 10.0.0.3 10.0.0.4"
            The contents of file "${LOCALDNS_VNET_DNS_FORWARD_SERVERS_FILE}" should equal "10.0.0.1 10.0.0.2 10.0.0.3 10.0.0.4"
            Assert check_file_permissions "${LOCALDNS_VNET_DNS_FORWARD_SERVERS_FILE}" "644"
        End

        It 'should record 168.63.129.16 when the VNet uses Azure DNS'
cat <<EOF > "$RESOLV_CONF"
nameserver 168.63.129.16
EOF
            When run replace_azurednsip_in_corefile
            The status should be success
            The stdout should include "Skipping DNS IP replacement."
            The contents of file "${LOCALDNS_VNET_DNS_FORWARD_SERVERS_FILE}" should equal "168.63.129.16"
        End

        It 'should record 168.63.129.16 when resolv.conf still lists the localdns listener'
cat <<EOF > "$RESOLV_CONF"
nameserver 169.254.10.10
EOF
            When run replace_azurednsip_in_corefile
            The status should be success
            The stdout should include "Skipping DNS IP replacement."
            The contents of file "${LOCALDNS_VNET_DNS_FORWARD_SERVERS_FILE}" should equal "168.63.129.16"
        End

        It 'should drop a stale record when the substitution fails'
            mkdir -p "$(dirname "${LOCALDNS_VNET_DNS_FORWARD_SERVERS_FILE}")"
            echo "10.9.9.9" > "${LOCALDNS_VNET_DNS_FORWARD_SERVERS_FILE}"
cat <<EOF > "$RESOLV_CONF"
invalid
EOF
            When run replace_azurednsip_in_corefile
            The status should be failure
            The stdout should include "No Upstream VNET DNS servers found"
            The path "${LOCALDNS_VNET_DNS_FORWARD_SERVERS_FILE}" should not be exist
        End

        It 'should still succeed when the record cannot be written'
            # A regular file where the record directory should be makes mkdir -p fail.
            echo "not a directory" > "${TEST_DIR}/blocker"
            LOCALDNS_VNET_DNS_FORWARD_SERVERS_FILE="${TEST_DIR}/blocker/vnet-dns-forward-servers"
            When run replace_azurednsip_in_corefile
            The status should be success
            The stdout should include "WARNING: Failed to record VNet DNS forward servers"
            The stderr should be present
            The contents of file "${UPDATED_LOCALDNS_CORE_FILE}" should include "forward . 10.0.0.1 10.0.0.2 10.0.0.3 10.0.0.4"
        End

        #------------------------- refresh_localdns_corefile_from_lps bootstrap gating --------------------------
        It 'should skip the LPS fetch once the kubelet kubeconfig exists'
            AKS_NODE_CONTROLLER_BINARY="${TEST_DIR}/aks-node-controller"
            cat > "${AKS_NODE_CONTROLLER_BINARY}" <<'EOF'
#!/bin/bash
echo "anc args: $*"
echo "notFound"
EOF
            chmod +x "${AKS_NODE_CONTROLLER_BINARY}"
            mkdir -p "$(dirname "${KUBECONFIG}")"
            touch "${KUBECONFIG}"
            echo "livepatched" > "${LIVEPATCHED_LOCALDNS_CORE_FILE}"
            When run refresh_localdns_corefile_from_lps
            The status should be success
            The output should include "Kubelet kubeconfig ${KUBECONFIG} exists, so this is not a bootstrap start; skipping LocalDNS LPS config fetch."
            The output should not include "anc args"
            The contents of file "${LIVEPATCHED_LOCALDNS_CORE_FILE}" should equal "livepatched"
        End
    End

# This section tests - localdns_source_corefile, discard_livepatched_localdns_corefile and the
# live-patched corefile lifecycle in refresh_localdns_corefile_from_lps.
# These functions are defined in parts/linux/cloud-init/artifacts/localdns.sh file.
#------------------------------------------------------------------------------------------------------------------------------------
    Describe 'livepatched_corefile_lifecycle'
        setup() {
            Include "./parts/linux/cloud-init/artifacts/localdns.sh"

            TEST_DIR="/tmp/localdnslpstest"
            LOCALDNS_SCRIPT_PATH="${TEST_DIR}/opt/azure/containers/localdns"
            LOCALDNS_CORE_FILE="${LOCALDNS_SCRIPT_PATH}/localdns.corefile"
            LIVEPATCHED_LOCALDNS_CORE_FILE="${LOCALDNS_SCRIPT_PATH}/livepatched.localdns.corefile"
            AKS_NODE_CONTROLLER_BINARY="${TEST_DIR}/aks-node-controller"
            LOCALDNS_LPS_REJECTED_MARKER="${TEST_DIR}/run/localdns/lps-corefile-rejected"
            LOCALDNS_EVENTS_DIR="${TEST_DIR}/events"
            # No kubelet kubeconfig yet, i.e. a bootstrap start, where the LPS fetch runs.
            KUBECONFIG="${TEST_DIR}/var/lib/kubelet/kubeconfig"
            mkdir -p "$LOCALDNS_SCRIPT_PATH"
            # CSE opted this node's agent pool into live patching.
            LOCALDNS_ENVIRONMENT_FILE="${TEST_DIR}/etc/localdns/environment"
            mkdir -p "$(dirname "${LOCALDNS_ENVIRONMENT_FILE}")"
            echo "SHOULD_ENABLE_LOCALDNS_LIVE_PATCHING=true" > "${LOCALDNS_ENVIRONMENT_FILE}"

            # The baked corefile is rewritten from live CustomData on every startup by
            # regenerate_localdns_corefile, so it always reflects the node's current desired config.
            echo "baked-current-config" > "$LOCALDNS_CORE_FILE"
            use_fake_localdns_slice "${TEST_DIR}/slice"
        }

        # Simulate a node that was live patched on an earlier boot: both the live-patched corefile
        # and its version sidecar survive reboots because nothing else ever removes them.
        write_stale_livepatched_corefile() {
            echo "livepatched-from-earlier-boot" > "$LIVEPATCHED_LOCALDNS_CORE_FILE"
            echo "v1" > "${LIVEPATCHED_LOCALDNS_CORE_FILE}.version"
        }

        # Stub aks-node-controller so localdns fetch-config prints the given lines, the last being the
        # outcome, matching the real command's fail-open contract (always exit 0).
        stub_aks_node_controller() {
            printf '#!/bin/bash\n' > "${AKS_NODE_CONTROLLER_BINARY}"
            printf 'echo "%s"\n' "$@" >> "${AKS_NODE_CONTROLLER_BINARY}"
            printf 'exit 0\n' >> "${AKS_NODE_CONTROLLER_BINARY}"
            chmod +x "${AKS_NODE_CONTROLLER_BINARY}"
        }

        # The guest agent events written so far, one "TaskName|EventLevel|Message" line each.
        lps_events() {
            if [ -d "${LOCALDNS_EVENTS_DIR}" ]; then
                cat "${LOCALDNS_EVENTS_DIR}"/*.json | jq -r '"\(.TaskName)|\(.EventLevel)|\(.Message)"'
            fi
        }

        cleanup() {
            rm -rf "$TEST_DIR"
        }
        BeforeEach 'setup'
        AfterEach 'cleanup'

        #------------------------ localdns_source_corefile ---------------------------------------------
        It 'should select the baked corefile when no livepatched corefile exists'
            When call localdns_source_corefile
            The status should be success
            The output should equal "${LOCALDNS_CORE_FILE}"
        End

        It 'should select the livepatched corefile when it has content'
            write_stale_livepatched_corefile
            When call localdns_source_corefile
            The status should be success
            The output should equal "${LIVEPATCHED_LOCALDNS_CORE_FILE}"
        End

        It 'should select the baked corefile when the livepatched corefile is empty'
            : > "$LIVEPATCHED_LOCALDNS_CORE_FILE"
            When call localdns_source_corefile
            The status should be success
            The output should equal "${LOCALDNS_CORE_FILE}"
        End

        #------------------------ discard_livepatched_localdns_corefile ---------------------------------
        It 'should remove the livepatched corefile and its version sidecar'
            write_stale_livepatched_corefile
            When call discard_livepatched_localdns_corefile "test reason"
            The status should be success
            The output should include "Discarded live-patched localdns corefile (test reason)"
            The path "${LIVEPATCHED_LOCALDNS_CORE_FILE}" should not be exist
            The path "${LIVEPATCHED_LOCALDNS_CORE_FILE}.version" should not be exist
        End

        It 'should be a silent no-op when there is nothing to discard'
            When call discard_livepatched_localdns_corefile "test reason"
            The status should be success
            The output should equal ""
        End

        It 'should remove a stranded version sidecar with no corefile'
            echo "v1" > "${LIVEPATCHED_LOCALDNS_CORE_FILE}.version"
            When call discard_livepatched_localdns_corefile "test reason"
            The status should be success
            The output should include "Discarded live-patched localdns corefile (test reason)"
            The path "${LIVEPATCHED_LOCALDNS_CORE_FILE}.version" should not be exist
        End

        #------------------------ refresh_localdns_corefile_from_lps live patching opt-in ---------------
        It 'should not fetch from LPS when live patching is not enabled for the agent pool'
            echo "SHOULD_ENABLE_LOCALDNS_LIVE_PATCHING=false" > "${LOCALDNS_ENVIRONMENT_FILE}"
            stub_aks_node_controller "anc called" "rendered"
            When call refresh_localdns_corefile_from_lps
            The status should be success
            The output should include "LocalDNS live patching is not enabled for this node's agent pool; skipping LocalDNS LPS config fetch and serving the baked corefile."
            The output should not include "anc called"
            The path "${LIVEPATCHED_LOCALDNS_CORE_FILE}" should not be exist
        End

        It 'should treat an environment file without the flag as not enabled'
            echo "SHOULD_ENABLE_HOSTS_PLUGIN=false" > "${LOCALDNS_ENVIRONMENT_FILE}"
            stub_aks_node_controller "anc called" "rendered"
            When call refresh_localdns_corefile_from_lps
            The status should be success
            The output should include "LocalDNS live patching is not enabled for this node's agent pool"
            The output should not include "anc called"
        End

        It 'should treat a missing environment file as not enabled'
            rm -f "${LOCALDNS_ENVIRONMENT_FILE}"
            stub_aks_node_controller "anc called" "rendered"
            When call refresh_localdns_corefile_from_lps
            The status should be success
            The output should include "LocalDNS live patching is not enabled for this node's agent pool"
            The output should not include "anc called"
        End

        It 'should discard a livepatched corefile and serve the baked one when live patching is not enabled'
            echo "SHOULD_ENABLE_LOCALDNS_LIVE_PATCHING=false" > "${LOCALDNS_ENVIRONMENT_FILE}"
            write_stale_livepatched_corefile
            stub_aks_node_controller "anc called" "rendered"
            When call refresh_localdns_corefile_from_lps
            The status should be success
            The output should include "Discarded live-patched localdns corefile (LocalDNS live patching not enabled)"
            The output should not include "anc called"
            The path "${LIVEPATCHED_LOCALDNS_CORE_FILE}" should not be exist
            The path "${LIVEPATCHED_LOCALDNS_CORE_FILE}.version" should not be exist
        End

        #------------------------ refresh_localdns_corefile_from_lps lifecycle --------------------------
        It 'should discard a stale livepatched corefile when LPS reports notFound'
            write_stale_livepatched_corefile
            stub_aks_node_controller "notFound"
            When call refresh_localdns_corefile_from_lps
            The status should be success
            The output should include "LPS has no corefile for this node."
            The output should include "falling back to ${LOCALDNS_CORE_FILE}"
            The path "${LIVEPATCHED_LOCALDNS_CORE_FILE}" should not be exist
            The path "${LIVEPATCHED_LOCALDNS_CORE_FILE}.version" should not be exist
        End

        It 'should discard a stale livepatched corefile when LPS reports noCorefileData'
            write_stale_livepatched_corefile
            stub_aks_node_controller "noCorefileData"
            When call refresh_localdns_corefile_from_lps
            The status should be success
            The output should include "LPS has no corefile for this node."
            The path "${LIVEPATCHED_LOCALDNS_CORE_FILE}" should not be exist
        End

        It 'should serve the baked corefile again after LPS reports notFound'
            write_stale_livepatched_corefile
            stub_aks_node_controller "notFound"
            refresh_localdns_corefile_from_lps > /dev/null
            When call localdns_source_corefile
            The status should be success
            The output should equal "${LOCALDNS_CORE_FILE}"
        End

        It 'should keep the livepatched corefile when the fetch itself failed'
            write_stale_livepatched_corefile
            stub_aks_node_controller "failed"
            When call refresh_localdns_corefile_from_lps
            The status should be success
            The output should include "continuing with existing corefile."
            The path "${LIVEPATCHED_LOCALDNS_CORE_FILE}" should be exist
            The path "${LIVEPATCHED_LOCALDNS_CORE_FILE}.version" should be exist
        End

        It 'should keep the livepatched corefile on an unrecognized outcome'
            write_stale_livepatched_corefile
            stub_aks_node_controller "someNewOutcome"
            When call refresh_localdns_corefile_from_lps
            The status should be success
            The output should include "Unexpected LocalDNS LPS config fetch outcome"
            The path "${LIVEPATCHED_LOCALDNS_CORE_FILE}" should be exist
        End

        It 'should keep the livepatched corefile and apply its limits when LPS reports rendered'
            write_stale_livepatched_corefile
            stub_aks_node_controller "version: v2" "cpuQuota: 300.0%" "memoryMax: 512M" "rendered"
            When call refresh_localdns_corefile_from_lps
            The status should be success
            The output should include "LocalDNS LPS config fetch outcome: version: v2"
            The output should include "systemctl set-property localdns.slice CPUQuota=300%"
            The output should include "systemctl set-property localdns.slice MemoryMax=536870912"
            The output should not include "Discarded live-patched localdns corefile"
            The path "${LIVEPATCHED_LOCALDNS_CORE_FILE}" should be exist
            The contents of file "${LOCALDNS_LIMITS_CGROUP_DIR}/cpu.max" should equal "300000 100000"
            The contents of file "${LOCALDNS_LIMITS_CGROUP_DIR}/memory.max" should equal "536870912"
            The variable LOCALDNS_PENDING_COREFILE_VERSION should equal "v2"
        End

        It 'should apply the limits when LPS reports alreadyCurrent'
            write_stale_livepatched_corefile
            stub_aks_node_controller "version: v1" "cpuQuota: 300.0%" "alreadyCurrent"
            When call refresh_localdns_corefile_from_lps
            The status should be success
            The output should include "systemctl set-property localdns.slice CPUQuota=300%"
            The output should include "memory limit 128M is already in effect"
            The variable LOCALDNS_PENDING_COREFILE_VERSION should equal "v1"
        End

        It 'should leave the version for commit_localdns_corefile_version to write'
            stub_aks_node_controller "version: v2" "rendered"
            refresh_localdns_corefile_from_lps > /dev/null
            When call commit_localdns_corefile_version
            The status should be success
            The output should include "Committed LocalDNS corefileVersion v2."
            The contents of file "${LIVEPATCHED_LOCALDNS_CORE_FILE}.version" should equal "v2"
        End

        It 'should use the baked limits for limits the payload leaves out'
            write_stale_livepatched_corefile
            fake_localdns_apply_live "CPUQuota=400%"
            stub_aks_node_controller "version: v2" "rendered"
            When call refresh_localdns_corefile_from_lps
            The status should be success
            The output should include "systemctl set-property localdns.slice CPUQuota=200.8%"
            The contents of file "${LOCALDNS_LIMITS_CGROUP_DIR}/cpu.max" should equal "200800 100000"
            The variable LOCALDNS_PENDING_COREFILE_VERSION should equal "v2"
        End

        It 'should fall back to the baked corefile and the previous limits when a limit fails'
            write_stale_livepatched_corefile
            stub_aks_node_controller "version: v2" "cpuQuota: 300.0%" "memoryMax: 512M" "rendered"
            FAKE_SET_PROPERTY_FAIL=MemoryMax
            When call refresh_localdns_corefile_from_lps
            The status should be success
            The output should include "WARNING: live patching the memory limit failed"
            The output should include "Reverted the localdns.slice limits to cpu 200.8%, memory 128M."
            The output should include "limits of corefileVersion v2 could not be applied"
            The contents of file "${LOCALDNS_LIMITS_CGROUP_DIR}/cpu.max" should equal "200800 100000"
            The path "${LIVEPATCHED_LOCALDNS_CORE_FILE}" should not be exist
            The path "${LIVEPATCHED_LOCALDNS_CORE_FILE}.version" should not be exist
            The variable LOCALDNS_PENDING_COREFILE_VERSION should equal ""
        End

        It 'should remove the saved limits when they cannot be reverted either'
            write_stale_livepatched_corefile
            stub_aks_node_controller "version: v2" "cpuQuota: 300.0%" "memoryMax: 512M" "rendered"
            FAKE_SET_PROPERTY_FAIL_FROM=2
            When call refresh_localdns_corefile_from_lps
            The status should be success
            The output should include "WARNING: Reverting the localdns.slice limits also failed; in effect: cpu 300%, memory 128M; saved: removed, baked applies after a reboot"
            The path "${LOCALDNS_LIMITS_SAVED_DIR}/50-CPUQuota.conf" should not be exist
            The path "${LIVEPATCHED_LOCALDNS_CORE_FILE}" should not be exist
            The variable LOCALDNS_PENDING_COREFILE_VERSION should equal ""
        End

        It 'should reset the limits to the baked ones when LPS revokes the patch'
            write_stale_livepatched_corefile
            fake_localdns_apply_live "CPUQuota=400%"
            fake_localdns_save "CPUQuota=400%"
            stub_aks_node_controller "noCorefileData"
            When call refresh_localdns_corefile_from_lps
            The status should be success
            The output should include "LPS has no corefile for this node."
            The output should include "systemctl set-property localdns.slice CPUQuota=200.8%"
            The contents of file "${LOCALDNS_LIMITS_CGROUP_DIR}/cpu.max" should equal "200800 100000"
            The variable LOCALDNS_PENDING_COREFILE_VERSION should equal ""
        End

        It 'should not fetch when the limits preflight fails'
            write_stale_livepatched_corefile
            stub_aks_node_controller "version: v2" "rendered"
            FAKE_SYSTEMCTL_DOWN=true
            When call refresh_localdns_corefile_from_lps
            The status should be success
            The output should include "LocalDNS limits preflight failed: systemctl did not respond"
            The output should not include "LocalDNS LPS config fetch outcome"
            The contents of file "${LIVEPATCHED_LOCALDNS_CORE_FILE}" should equal "livepatched-from-earlier-boot"
            The variable LOCALDNS_PENDING_COREFILE_VERSION should equal ""
        End

        It 'should not write a version on a start that fetched nothing'
            write_stale_livepatched_corefile
            When call commit_localdns_corefile_version
            The status should be success
            The output should equal ""
            The contents of file "${LIVEPATCHED_LOCALDNS_CORE_FILE}.version" should equal "v1"
        End

        It "should treat an older binary's applied outcome as unexpected and commit nothing"
            write_stale_livepatched_corefile
            stub_aks_node_controller "applied"
            When call refresh_localdns_corefile_from_lps
            The status should be success
            The output should include "Unexpected LocalDNS LPS config fetch outcome"
            The variable LOCALDNS_PENDING_COREFILE_VERSION should equal ""
        End

        It 'should discard an unverifiable livepatched corefile when the binary is missing'
            write_stale_livepatched_corefile
            AKS_NODE_CONTROLLER_BINARY="${TEST_DIR}/missing-aks-node-controller"
            When call refresh_localdns_corefile_from_lps
            The status should be success
            The output should include "skipping LocalDNS LPS config fetch."
            The output should include "aks-node-controller binary unavailable"
            The path "${LIVEPATCHED_LOCALDNS_CORE_FILE}" should not be exist
            The path "${LIVEPATCHED_LOCALDNS_CORE_FILE}.version" should not be exist
        End

        #------------------------ bootstrap events ----------------------------------------------------
        It 'should report a committed LPS patch as Succeeded'
            stub_aks_node_controller "version: v2" "rendered"
            refresh_localdns_corefile_from_lps > /dev/null
            commit_localdns_corefile_version > /dev/null
            When call lps_events
            The output should equal 'AKS.LivePatching.localDNS.Succeeded|Informational|path=bootstrap corefileVersion=v2'
        End

        It 'should report limits that could not be applied as Failed'
            stub_aks_node_controller "version: v2" "cpuQuota: 300.0%" "memoryMax: 512M" "rendered"
            FAKE_SET_PROPERTY_FAIL=MemoryMax
            refresh_localdns_corefile_from_lps > /dev/null 2>&1
            When call lps_events
            The output should start with 'AKS.LivePatching.localDNS.Failed|Error|path=bootstrap corefileVersion=v2; live patching the memory limit failed'
            The output should end with 'limits reverted to cpu 200.8%, memory 128M; serving the baked corefile'
        End

        It 'should report a revoked patch'
            write_stale_livepatched_corefile
            stub_aks_node_controller "notFound"
            refresh_localdns_corefile_from_lps > /dev/null
            When call lps_events
            The output should equal 'AKS.LivePatching.localDNS.Revoked|Informational|path=bootstrap corefileVersion=v1 revoked (LPS outcome notFound); serving the baked corefile'
        End

        It 'should report nothing when LPS has no config and there was no patch'
            stub_aks_node_controller "noCorefileData"
            refresh_localdns_corefile_from_lps > /dev/null
            When call lps_events
            The output should equal ''
        End

        It 'should report a patch CoreDNS did not come up on as Failed'
            stub_aks_node_controller "version: v2" "rendered"
            refresh_localdns_corefile_from_lps > /dev/null
            abandon_lps_localdns_patch "did not become ready" > /dev/null
            When call lps_events
            The output should equal 'AKS.LivePatching.localDNS.Failed|Error|path=bootstrap corefileVersion=v2; CoreDNS did not become ready on it; the next start serves the baked corefile and limits'
        End

        It 'should still commit when the event cannot be written'
            stub_aks_node_controller "version: v2" "rendered"
            refresh_localdns_corefile_from_lps > /dev/null
            echo "not a directory" > "${TEST_DIR}/events-blocker"
            LOCALDNS_EVENTS_DIR="${TEST_DIR}/events-blocker/events"
            When call commit_localdns_corefile_version
            The status should be success
            The output should include 'Committed LocalDNS corefileVersion v2.'
            The output should include "WARNING: Failed to write the localDNS Succeeded event to ${TEST_DIR}/events-blocker/events."
            The stderr should be present
            The contents of file "${LIVEPATCHED_LOCALDNS_CORE_FILE}.version" should equal 'v2'
        End

        #------------------------ abandon_lps_localdns_patch ------------------------------------------
        It 'should undo the LPS patch and leave the marker when CoreDNS does not come up on it'
            stub_aks_node_controller "version: v2" "cpuQuota: 300.0%" "memoryMax: 512M" "rendered"
            refresh_localdns_corefile_from_lps > /dev/null
            When call abandon_lps_localdns_patch "did not become ready"
            The status should be success
            The output should include "CoreDNS did not become ready on LPS corefileVersion v2; the next start serves the baked corefile and limits."
            The output should include "systemctl set-property localdns.slice CPUQuota=200.8%"
            The path "${LIVEPATCHED_LOCALDNS_CORE_FILE}" should not be exist
            The contents of file "${LOCALDNS_LIMITS_CGROUP_DIR}/cpu.max" should equal "200800 100000"
            The contents of file "${LOCALDNS_LIMITS_CGROUP_DIR}/memory.max" should equal "134217728"
            The contents of file "${LOCALDNS_LPS_REJECTED_MARKER}" should equal "v2"
            The variable LOCALDNS_PENDING_COREFILE_VERSION should equal ""
        End

        It 'should leave nothing for commit_localdns_corefile_version once the patch is abandoned'
            stub_aks_node_controller "version: v2" "rendered"
            refresh_localdns_corefile_from_lps > /dev/null
            abandon_lps_localdns_patch "did not start" > /dev/null
            When call commit_localdns_corefile_version
            The status should be success
            The output should equal ""
            The path "${LIVEPATCHED_LOCALDNS_CORE_FILE}.version" should not be exist
        End

        It 'should change nothing when this start applied no LPS patch'
            write_stale_livepatched_corefile
            When call abandon_lps_localdns_patch "did not start"
            The status should be success
            The output should equal ""
            The contents of file "${LIVEPATCHED_LOCALDNS_CORE_FILE}" should equal "livepatched-from-earlier-boot"
            The path "${LOCALDNS_LPS_REJECTED_MARKER}" should not be exist
        End

        It 'should skip the LPS fetch after an LPS patch was rejected earlier in this boot'
            mkdir -p "$(dirname "${LOCALDNS_LPS_REJECTED_MARKER}")"
            echo "v2" > "${LOCALDNS_LPS_REJECTED_MARKER}"
            stub_aks_node_controller "version: v2" "rendered"
            When call refresh_localdns_corefile_from_lps
            The status should be success
            The output should include "CoreDNS did not come up on LPS corefileVersion v2 earlier in this boot; skipping LocalDNS LPS config fetch."
            The output should not include "LocalDNS LPS config fetch outcome"
            The path "${LIVEPATCHED_LOCALDNS_CORE_FILE}" should not be exist
            The variable LOCALDNS_PENDING_COREFILE_VERSION should equal ""
        End

        It 'should warn that the next start serves the patch again when it cannot be removed'
            stub_aks_node_controller "version: v2" "rendered"
            refresh_localdns_corefile_from_lps > /dev/null
            discard_livepatched_localdns_corefile() { return 1; }
            When call abandon_lps_localdns_patch "did not start"
            The status should be success
            The output should include "WARNING: corefileVersion v2 could not be removed, so the next start serves it again."
            The contents of file "${LOCALDNS_LPS_REJECTED_MARKER}" should equal "v2"
        End

        It 'should warn and leave the limits when the baked limits cannot be read'
            stub_aks_node_controller "version: v2" "cpuQuota: 300.0%" "rendered"
            refresh_localdns_corefile_from_lps > /dev/null
            rm -f "${LOCALDNS_LIMITS_BAKED_SLICE_FILE}"
            When call abandon_lps_localdns_patch "did not start"
            The status should be success
            The output should include "WARNING: cannot read the baked limits from ${LOCALDNS_LIMITS_BAKED_SLICE_FILE}; the localdns.slice limits stay at corefileVersion v2's."
            The contents of file "${LOCALDNS_LIMITS_CGROUP_DIR}/cpu.max" should equal "300000 100000"
            The path "${LIVEPATCHED_LOCALDNS_CORE_FILE}" should not be exist
            The contents of file "${LOCALDNS_LPS_REJECTED_MARKER}" should equal "v2"
        End

        It 'should still succeed when the marker cannot be written'
            stub_aks_node_controller "version: v2" "rendered"
            refresh_localdns_corefile_from_lps > /dev/null
            echo "not a directory" > "${TEST_DIR}/blocker"
            LOCALDNS_LPS_REJECTED_MARKER="${TEST_DIR}/blocker/lps-corefile-rejected"
            When call abandon_lps_localdns_patch "did not start"
            The status should be success
            The output should include "WARNING: Failed to write ${LOCALDNS_LPS_REJECTED_MARKER}; the next start fetches from LPS again."
            The stderr should be present
            The path "${LIVEPATCHED_LOCALDNS_CORE_FILE}" should not be exist
        End
    End


# This section tests - build_localdns_iptable_rules, verify_default_route_interface, verify_network_file, verify_network_dropin_dir.
# These functions are defined in parts/linux/cloud-init/artifacts/localdns.sh file.
#------------------------------------------------------------------------------------------------------------------------------------
    Describe 'build_localdns_iptable_rules_and_verify_network_file'
        setup() {
            Include "./parts/linux/cloud-init/artifacts/localdns.sh"
            TEST_DIR="/tmp/localdnstest"
            DEFAULT_ROUTE_INTERFACE="eth0"
            NETWORK_FILE_DIR="${TEST_DIR}/etc/systemd/network"
            NETWORK_FILE="${NETWORK_FILE_DIR}/eth0.network"
            mkdir -p "$NETWORK_FILE_DIR"
            echo "[Network]" >> "$NETWORK_FILE"

            NETWORK_DROPIN_DIR="${NETWORK_FILE}.d"
            mkdir -p "${NETWORK_DROPIN_DIR}"

            NETWORK_DROPIN_FILE="${NETWORK_DROPIN_DIR}/70-localdns.conf"
            cat > "${NETWORK_DROPIN_FILE}" <<EOF
# Set DNS server to localdns cluster listernerIP.
[Network]
DNS=${LOCALDNS_NODE_LISTENER_IP}

# Disable DNS provided by DHCP to ensure local DNS is used.
[DHCP]
UseDNS=false
EOF

            # Setup RESOLV_CONF for fallback tests
            RESOLV_CONF="${TEST_DIR}/run/systemd/resolve/resolv.conf"
            mkdir -p "$(dirname "$RESOLV_CONF")"
            cat > "$RESOLV_CONF" <<EOF
nameserver 10.0.0.1
nameserver 10.0.0.2
nameserver 10.0.0.3
nameserver 10.0.0.4
EOF
        }
        cleanup() {
            rm -rf "$NETWORK_FILE_DIR"
            rm -rf "$NETWORK_DROPIN_DIR"
            rm -rf "$RESOLV_CONF"
        }
        BeforeEach 'setup'
        AfterEach 'cleanup'
        #------------------------- build_localdns_iptable_rules --------------------------------------------------
        It 'should build iptables rules correctly for OUTPUT and PREROUTING'
            When call build_localdns_iptable_rules
            The status should be success
            expected_rules=(
                "OUTPUT -p tcp -d 169.254.10.10 --dport 53 -j NOTRACK"
                "OUTPUT -p udp -d 169.254.10.10 --dport 53 -j NOTRACK"
                "OUTPUT -p tcp -d 169.254.10.11 --dport 53 -j NOTRACK"
                "OUTPUT -p udp -d 169.254.10.11 --dport 53 -j NOTRACK"
                "PREROUTING -p tcp -d 169.254.10.10 --dport 53 -j NOTRACK"
                "PREROUTING -p udp -d 169.254.10.10 --dport 53 -j NOTRACK"
                "PREROUTING -p tcp -d 169.254.10.11 --dport 53 -j NOTRACK"
                "PREROUTING -p udp -d 169.254.10.11 --dport 53 -j NOTRACK"
                "OUTPUT -p tcp -s 169.254.10.10 --sport 53 -j NOTRACK"
                "OUTPUT -p udp -s 169.254.10.10 --sport 53 -j NOTRACK"
                "OUTPUT -p tcp -s 169.254.10.11 --sport 53 -j NOTRACK"
                "OUTPUT -p udp -s 169.254.10.11 --sport 53 -j NOTRACK"
            )
            all_rules_found=true
            for expected_rule in "${expected_rules[@]}"; do
                found=false
                for actual_rule in "${IPTABLES_RULES[@]}"; do
                    if [[ "$actual_rule" == "$expected_rule" ]]; then
                        found=true
                        break
                    fi
                done

                if [[ "$found" == false ]]; then
                    all_rules_found=false
                    echo "Missing rule: $actual_rule"
                    exit 1
                fi
            done
            The value "${#IPTABLES_RULES[@]}" should equal "${#expected_rules[@]}"
        End

        It 'should build NOTRACK rules for both DNS request and response directions'
            When call build_localdns_iptable_rules
            The status should be success

            request_rule_count=0
            response_rule_count=0
            prerouting_response_rule_count=0
            for actual_rule in "${IPTABLES_RULES[@]}"; do
                if [[ "$actual_rule" == *"--dport 53 -j NOTRACK"* ]]; then
                    request_rule_count=$((request_rule_count + 1))
                fi
                if [[ "$actual_rule" == *"--sport 53 -j NOTRACK"* ]]; then
                    response_rule_count=$((response_rule_count + 1))
                fi
                if [[ "$actual_rule" == PREROUTING*"--sport 53 -j NOTRACK"* ]]; then
                    prerouting_response_rule_count=$((prerouting_response_rule_count + 1))
                fi
            done

            The value "$request_rule_count" should equal "8"
            The value "$response_rule_count" should equal "4"
            The value "$prerouting_response_rule_count" should equal "0"

            expected_response_rules=(
                "OUTPUT -p tcp -s 169.254.10.10 --sport 53 -j NOTRACK"
                "OUTPUT -p udp -s 169.254.10.10 --sport 53 -j NOTRACK"
                "OUTPUT -p tcp -s 169.254.10.11 --sport 53 -j NOTRACK"
                "OUTPUT -p udp -s 169.254.10.11 --sport 53 -j NOTRACK"
            )
            for expected_rule in "${expected_response_rules[@]}"; do
                found=false
                for actual_rule in "${IPTABLES_RULES[@]}"; do
                    if [[ "$actual_rule" == "$expected_rule" ]]; then
                        found=true
                        break
                    fi
                done

                if [[ "$found" == false ]]; then
                    echo "Missing response rule: $expected_rule"
                    exit 1
                fi
            done
        End

        #------------------------- verify_default_route_interface --------------------------------------------------
        It 'should succeed if default route interface is found'
            When call verify_default_route_interface
            The status should be success
            The variable DEFAULT_ROUTE_INTERFACE should equal "eth0"
        End

        It 'should fail if no default route interface is found'
            DEFAULT_ROUTE_INTERFACE=""
            # Mock awk to return empty DNS servers to trigger failure
            awk() {
                echo ""
            }
            When call verify_default_route_interface
            The status should be failure
            The stdout should include "Unable to determine the default route interface"
        End

        It 'should fail if default route interface variable is unset'
            unset DEFAULT_ROUTE_INTERFACE
            # Mock awk to return empty DNS servers to trigger failure
            awk() {
                echo ""
            }
            When call verify_default_route_interface
            The status should be failure
            The stdout should include "Unable to determine the default route interface"
        End

        It 'should use fallback method when DEFAULT_ROUTE_INTERFACE is empty and VNET DNS servers are available'
            DEFAULT_ROUTE_INTERFACE=""
            # Mock ip command to simulate successful fallback
            ip() {
                if [[ "$*" == *"route get 10.0.0.1"* ]]; then
                    echo '[{"dst":"10.0.0.1","gateway":"10.0.0.1","dev":"eth0","src":"10.0.0.4","uid":0}]'
                else
                    command ip "$@"
                fi
            }
            When call verify_default_route_interface
            The status should be success
            The stdout should include "Using upstream VNET DNS server: 10.0.0.1"
            The variable DEFAULT_ROUTE_INTERFACE should equal "eth0"
        End

        It 'should fail when fallback method also fails'
            DEFAULT_ROUTE_INTERFACE=""
            # Mock ip command to simulate failure for both primary and fallback
            ip() {
                return 1
            }
            When call verify_default_route_interface
            The status should be failure
            The stdout should include "Unable to determine the default route interface using fallback method"
        End

        It 'should skip fallback when FIRST_DNS_SERVER equals LOCALDNS_NODE_LISTENER_IP'
            DEFAULT_ROUTE_INTERFACE=""
            # Setup resolv.conf with localdns IP to test circular dependency prevention
            cat > "$RESOLV_CONF" <<EOF
nameserver 169.254.10.10
nameserver 10.0.0.2
EOF
            When call verify_default_route_interface
            The status should be failure
            The stdout should include "Unable to determine the default route interface using fallback method"
        End

        It 'should handle empty RESOLV_CONF gracefully'
            DEFAULT_ROUTE_INTERFACE=""
            # Empty resolv.conf
            > "$RESOLV_CONF"
            When call verify_default_route_interface
            The status should be failure
            The stdout should include "Unable to determine the default route interface using fallback method"
        End

        #------------------------- verify_network_file --------------------------------------------------------------
        It 'should succeed if networkfile is found'
            When call verify_network_file
            The status should be success
            The variable NETWORK_FILE should equal "$NETWORK_FILE"
        End

        It 'should fail if no networkfile is found'
            rm -rf "$NETWORK_FILE"
            When call verify_network_file
            The status should be failure
            The stdout should include "Unable to determine network file for interface"
        End

        It 'should fail if NETWORK_FILE is unset'
            unset NETWORK_FILE
            When call verify_network_file
            The status should be failure
            The stdout should include "Unable to determine network file for interface"
        End

        #------------------------- verify_network_dropin_dir -------------------------------------------------------
        It 'should succeed if networkdir is found'
            When call verify_network_dropin_dir
            The status should be success
            The variable NETWORK_DROPIN_DIR should equal "$NETWORK_DROPIN_DIR"
        End

        It 'should fail if no networkdir is found'
            rm -rf "$NETWORK_DROPIN_DIR"
            When call verify_network_dropin_dir
            The status should be failure
            The stdout should include "Network drop-in directory does not exist."
        End
    End


# This section tests - start_localdns
# This function is defined in parts/linux/cloud-init/artifacts/localdns.sh file.
#------------------------------------------------------------------------------------------------------------------------------------
    Describe 'start_localdns'
        setup() {
            Include "./parts/linux/cloud-init/artifacts/localdns.sh"
            LOCALDNS_PID_FILE="/tmp/localdns.pid"
        }
        cleanup() {
            rm -f "${LOCALDNS_PID_FILE}"
            rm -f ./mock-coredns.sh
        }
        BeforeEach 'setup'
        AfterEach 'cleanup'
        #------------------------- start_localdns ------------------------------------------------------------------
        It 'should start localdns and create the PID file'
            MOCK_SCRIPT="./mock-coredns.sh"
            cat > "$MOCK_SCRIPT" <<EOF
#!/bin/bash
# Simulate a long-running process that creates the PID file.
echo \$\$ > "${LOCALDNS_PID_FILE}"
sleep 10
EOF
            chmod +x "$MOCK_SCRIPT"
            COREDNS_COMMAND="$MOCK_SCRIPT"
            When call start_localdns
            The status should be success
            The file "${LOCALDNS_PID_FILE}" should be exist
            The output should include "Localdns PID is"
        End

        It 'should fail if PID file is not created in time'
            MOCK_SCRIPT="./mock-coredns.sh"
        cat > "$MOCK_SCRIPT" <<EOF
#!/bin/bash
# Simulate a long-running process that doesn't create the PID file.
sleep 10
EOF
            chmod +x "$MOCK_SCRIPT"
            COREDNS_COMMAND="$MOCK_SCRIPT"
            START_LOCALDNS_TIMEOUT=2
            When call start_localdns
            The status should be failure
            The output should include "Timed out waiting for CoreDNS to create PID file"
        End
    End


# This section tests - add_iptable_rules_to_skip_conntrack_from_pods
# This function is defined in parts/linux/cloud-init/artifacts/localdns.sh file.
#------------------------------------------------------------------------------------------------------------------------------------
    Describe 'add_iptable_rules_to_skip_conntrack_from_pods'
        setup() {
            Include "./parts/linux/cloud-init/artifacts/localdns.sh"
            LOCALDNS_NODE_LISTENER_IP="10.0.0.1"
            LOCALDNS_CLUSTER_LISTENER_IP="10.0.0.2"
            IPTABLES_RULES=("raw -t raw -p udp --dport 53 -j NOTRACK" "raw -t raw -p tcp --dport 53 -j NOTRACK")
            IPTABLES="echo iptables"
        }
        BeforeEach 'setup'
        #------------------------- add_iptable_rules_to_skip_conntrack_from_pods -------------------------------------
        It 'should create dummy localdns interface and set IPs, and add iptables rules'
            ip() {
                case "$1 $2" in
                    "link show")
                        return 1
                        ;;
                    "link add")
                        echo "Adding interface: $*"
                        ;;
                    "link set")
                        echo "Setting interface up: $*"
                        ;;
                    "addr add")
                        echo "Assigning IP: $*"
                        ;;
                    *)
                        echo "Unknown ip command: $*"
                        ;;
                esac
            }
            Path prepend "$(pwd)"
            When call add_iptable_rules_to_skip_conntrack_from_pods
            The output should include "Adding iptables rules to skip conntrack for queries to localdns."
            The output should include "iptables -A raw -t raw -p udp --dport 53 -j NOTRACK"
            The output should include "iptables -A raw -t raw -p tcp --dport 53 -j NOTRACK"
        End

        It 'should delete existing localdns interface'
            ip() {
                case "$1 $2" in
                    "link show")
                        return 0
                        ;;
                    "link delete")
                        echo "Deleting interface: $*"
                        ;;
                    *)
                        return 0
                        ;;
                esac
            }

            Path prepend "$(pwd)"
            When call add_iptable_rules_to_skip_conntrack_from_pods
            The output should include "Interface localdns already exists, deleting it."
            The output should include "Deleting interface: link delete localdns"
        End
    End


# This section tests - disable_dhcp_use_clusterlistener
# These functions are defined in parts/linux/cloud-init/artifacts/localdns.sh file.
#------------------------------------------------------------------------------------------------------------------------------------
    Describe 'disable_dhcp_use_clusterlistener'
        setup() {
            NETWORK_DROPIN_DIR="/tmp/test-systemd-network"
            NETWORK_DROPIN_FILE="${NETWORK_DROPIN_DIR}/10-localdns.conf"
            LOCALDNS_NODE_LISTENER_IP="169.254.10.10"

            Include "./parts/linux/cloud-init/artifacts/localdns.sh"

            NETWORK_FILE="/run/systemd/network/10-netplan-eth0.network"
            LOCALDNS_KEEP_DHCP_DROPIN_ROOT="/tmp/test-etc-systemd-network"
            KEEP_DHCP_DROPIN="${LOCALDNS_KEEP_DHCP_DROPIN_ROOT}/10-netplan-eth0.network.d/60-localdns-keep-dhcp.conf"
            MOCK_SYSTEMD_VERSION="255"
            networkctl() {
                if [ "$1" = "--version" ] && [ -n "${MOCK_SYSTEMD_VERSION}" ]; then
                    echo "systemd ${MOCK_SYSTEMD_VERSION} (${MOCK_SYSTEMD_VERSION}-1)"
                fi
                return 0
            }
        }
        cleanup() {
            rm -rf "$NETWORK_DROPIN_DIR" "/tmp/test-etc-systemd-network"
        }
        BeforeEach 'setup'
        AfterEach 'cleanup'
        #------------------------- disable_dhcp_use_clusterlistener -------------------------------------------------
            It 'should update network configuration and reload networkctl'
                NETWORKCTL_RELOAD_CMD="true"
                When call disable_dhcp_use_clusterlistener
                The status should be success
                The file "${NETWORK_DROPIN_FILE}" should be exist
                The contents of file "${NETWORK_DROPIN_FILE}" should include "UseDNS=false"
                The contents of file "${NETWORK_DROPIN_FILE}" should include "DNS=169.254.10.10"
            End

            It 'should fail if networkctl reload fails'
                NETWORKCTL_RELOAD_CMD="false"
                When call disable_dhcp_use_clusterlistener
                The status should be failure
                The output should include "Failed to reload networkctl."
            End

            It 'should write the keep-DHCP drop-in under /etc in the same reload as the DNS drop-in'
                NETWORKCTL_RELOAD_CMD="true"
                When call disable_dhcp_use_clusterlistener
                The status should be success
                The contents of file "${KEEP_DHCP_DROPIN}" should equal "[Network]
KeepConfiguration=dhcp"
                The file "${NETWORK_DROPIN_FILE}" should be exist
            End

            It 'should skip the keep-DHCP drop-in on systemd 249'
                NETWORKCTL_RELOAD_CMD="true"
                MOCK_SYSTEMD_VERSION="249"
                When call disable_dhcp_use_clusterlistener
                The status should be success
                The file "${KEEP_DHCP_DROPIN}" should not be exist
                The contents of file "${NETWORK_DROPIN_FILE}" should include "UseDNS=false"
            End

            It 'should write the keep-DHCP drop-in on systemd 256'
                NETWORKCTL_RELOAD_CMD="true"
                MOCK_SYSTEMD_VERSION="256"
                When call disable_dhcp_use_clusterlistener
                The status should be success
                The contents of file "${KEEP_DHCP_DROPIN}" should equal "[Network]
KeepConfiguration=dhcp"
            End

            It 'should skip the keep-DHCP drop-in on systemd 257'
                NETWORKCTL_RELOAD_CMD="true"
                MOCK_SYSTEMD_VERSION="257"
                When call disable_dhcp_use_clusterlistener
                The status should be success
                The file "${KEEP_DHCP_DROPIN}" should not be exist
                The contents of file "${NETWORK_DROPIN_FILE}" should include "UseDNS=false"
            End

            It 'should still point DNS at localdns when the keep-DHCP drop-in cannot be written'
                NETWORKCTL_RELOAD_CMD="true"
                mkdir -p "${LOCALDNS_KEEP_DHCP_DROPIN_ROOT}"
                touch "${KEEP_DHCP_DROPIN%/*}" # a file where the directory should be makes mkdir fail
                When call disable_dhcp_use_clusterlistener
                The status should be success
                The output should include "WARNING: Failed to write"
                The error should be present
                The contents of file "${NETWORK_DROPIN_FILE}" should include "UseDNS=false"
            End

    End


# This section tests - cleanup_iptables_and_dns
# This function is defined in parts/linux/cloud-init/artifacts/localdns.sh file.
#------------------------------------------------------------------------------------------------------------------------------------
    Describe 'cleanup_iptables_and_dns'
        setup() {
            NETWORK_DROPIN_FILE="/tmp/test-network-dropin.conf"
            DEFAULT_ROUTE_INTERFACE="eth0"
            NETWORK_FILE="/etc/systemd/network/eth0.network"
            NETWORK_DROPIN_DIR="/run/systemd/network/eth0.network.d"

            # Mock ip command for route lookup
            ip() {
                if [[ "$1" == "-j" && "$2" == "route" && "$3" == "get" ]]; then
                    echo '[{"dev":"eth0"}]'
                else
                    command ip "$@"
                fi
            }

            # Mock networkctl command
            networkctl() {
                if [[ "$1" == "--json=short" && "$2" == "status" && "$3" == "eth0" ]]; then
                    echo '{"NetworkFile":"/etc/systemd/network/eth0.network"}'
                elif [[ "$1" == "reload" ]]; then
                    return 0
                else
                    command networkctl "$@"
                fi
            }

            # Mock iptables command to simulate finding existing localdns rules
            mock_iptables() {
                case "$1" in
                    "-w")
                        if [[ "$2" == "-t" && "$3" == "raw" && "$4" == "-L" ]]; then
                            # Simulate iptables -L output with existing localdns rules
                            echo "Chain OUTPUT (policy ACCEPT 0 packets, 0 bytes)"
                            echo " 1     NOTRACK   tcp  --  *      *       0.0.0.0/0            169.254.10.10        tcp dpt:53 /* localdns: skip conntrack */"
                            echo " 2     NOTRACK   udp  --  *      *       0.0.0.0/0            169.254.10.10        udp dpt:53 /* localdns: skip conntrack */"
                            echo "Chain PREROUTING (policy ACCEPT 0 packets, 0 bytes)"
                            echo " 1     NOTRACK   tcp  --  *      *       0.0.0.0/0            169.254.10.10        tcp dpt:53 /* localdns: skip conntrack */"
                            echo " 2     NOTRACK   udp  --  *      *       0.0.0.0/0            169.254.10.10        udp dpt:53 /* localdns: skip conntrack */"
                        elif [[ "$2" == "-t" && "$3" == "raw" && "$4" == "-L" && "$5" == "OUTPUT" ]]; then
                            # Simulate iptables -L OUTPUT output
                            echo " 1     NOTRACK   tcp  --  *      *       0.0.0.0/0            169.254.10.10        tcp dpt:53 /* localdns: skip conntrack */"
                            echo " 2     NOTRACK   udp  --  *      *       0.0.0.0/0            169.254.10.10        udp dpt:53 /* localdns: skip conntrack */"
                        elif [[ "$2" == "-t" && "$3" == "raw" && "$4" == "-L" && "$5" == "PREROUTING" ]]; then
                            # Simulate iptables -L PREROUTING output
                            echo " 1     NOTRACK   tcp  --  *      *       0.0.0.0/0            169.254.10.10        tcp dpt:53 /* localdns: skip conntrack */"
                            echo " 2     NOTRACK   udp  --  *      *       0.0.0.0/0            169.254.10.10        udp dpt:53 /* localdns: skip conntrack */"
                        elif [[ "$2" == "-t" && "$3" == "raw" && "$4" == "-D" ]]; then
                            # Simulate successful rule deletion
                            return 0
                        fi
                        ;;
                esac
                return 0
            }

            Include "./parts/linux/cloud-init/artifacts/localdns.sh"
        }
        cleanup() {
            rm -rf "/tmp/test-network-dropin.conf"
        }
        BeforeEach 'setup'
        AfterEach 'cleanup'
        #------------------------- cleanup_iptables_and_dns -------------------------------------------------------
        It "should clean up existing localdns iptables rules and DNS configuration"
            iptables() { mock_iptables "$@"; }
            NETWORKCTL_RELOAD_CMD="true"
            touch "$NETWORK_DROPIN_FILE"
            When call cleanup_iptables_and_dns
            The status should be success
            The stdout should include "Cleaning up any existing localdns iptables rules..."
            The stdout should include "Found existing localdns iptables rules, removing them..."
            The stdout should include "Successfully removed existing localdns iptables rule from OUTPUT chain"
            The stdout should include "Successfully removed existing localdns iptables rule from PREROUTING chain"
            The stdout should include "Removing network drop-in file /tmp/test-network-dropin.conf."
            The file "${NETWORK_DROPIN_FILE}" should not be exist
        End

        It "should handle case when no existing localdns iptables rules are found"
            # Mock iptables to return no localdns rules
            mock_iptables_no_rules() {
                case "$1" in
                    "-w")
                        if [[ "$2" == "-t" && "$3" == "raw" && "$4" == "-L" ]]; then
                            echo "Chain OUTPUT (policy ACCEPT 0 packets, 0 bytes)"
                            echo "Chain PREROUTING (policy ACCEPT 0 packets, 0 bytes)"
                        fi
                        ;;
                esac
                return 0
            }
            iptables() { mock_iptables_no_rules "$@"; }
            NETWORKCTL_RELOAD_CMD="true"
            When call cleanup_iptables_and_dns
            The status should be success
            The stdout should include "Cleaning up any existing localdns iptables rules..."
            The stdout should include "No existing localdns iptables rules found."
        End

        It 'should return failure if network reload fails'
            iptables() { mock_iptables "$@"; }
            NETWORK_DROPIN_FILE="/tmp/test-network-dropin.conf"
            touch "$NETWORK_DROPIN_FILE"
            NETWORKCTL_RELOAD_CMD="false"
            When call cleanup_iptables_and_dns
            The status should be failure
            The output should include "Failed to reload network after removing the DNS configuration."
        End

        It 'should return success if no network file exists'
            # Mock iptables to return no localdns rules (empty output except for chain headers)
            mock_iptables_no_rules() {
                case "$1" in
                    "-w")
                        if [[ "$2" == "-t" && "$3" == "raw" && "$4" == "-L" ]]; then
                            echo "Chain OUTPUT (policy ACCEPT 0 packets, 0 bytes)"
                            echo "Chain PREROUTING (policy ACCEPT 0 packets, 0 bytes)"
                        elif [[ "$2" == "-t" && "$3" == "raw" && "$4" == "-L" && "$5" == "OUTPUT" ]]; then
                            # Empty output for chain-specific listing
                            return 0
                        elif [[ "$2" == "-t" && "$3" == "raw" && "$4" == "-L" && "$5" == "PREROUTING" ]]; then
                            # Empty output for chain-specific listing
                            return 0
                        fi
                        ;;
                esac
                return 0
            }
            iptables() { mock_iptables_no_rules "$@"; }
            NETWORK_DROPIN_FILE="/tmp/nonexistent-file.conf"
            NETWORKCTL_RELOAD_CMD="true"
            When call cleanup_iptables_and_dns
            The status should be success
            The stdout should include "No existing localdns iptables rules found."
        End

        It 'should remove the known drop-in without deriving network variables'
            iptables() { mock_iptables "$@"; }
            NETWORKCTL_RELOAD_CMD="true"
            touch "$NETWORK_DROPIN_FILE"
            # Cleanup must not need route/networkctl discovery.
            unset DEFAULT_ROUTE_INTERFACE
            unset NETWORK_DROPIN_DIR
            When call cleanup_iptables_and_dns
            The status should be success
            The stdout should include "Removing network drop-in file"
            The file "${NETWORK_DROPIN_FILE}" should not be exist
        End

        It 'continues DNS cleanup when network variable discovery would fail'
            iptables() { mock_iptables "$@"; }
            NETWORK_DROPIN_FILE="/tmp/localdns-cleanup-test/network/10-netplan-eth0.network.d/70-localdns.conf"
            mkdir -p "$(dirname "$NETWORK_DROPIN_FILE")"
            touch "$NETWORK_DROPIN_FILE"
            NETWORKCTL_RELOAD_CMD="true"
            unset NETWORK_DROPIN_DIR
            unset DEFAULT_ROUTE_INTERFACE
            # If the old implementation attempted network discovery here, this
            # mock would fail. The cleanup path must remove the known drop-in
            # without attempting discovery.
            initialize_network_variables() { return 1; }
            When call cleanup_iptables_and_dns
            The status should be success
            The stdout should include "Successfully removed existing localdns iptables rule"
            The stdout should include "Reloading network configuration succeeded."
            The file "${NETWORK_DROPIN_FILE}" should not be exist
            rm -rf /tmp/localdns-cleanup-test
        End

        It 'reports a drop-in removal failure but still reloads the network'
            iptables() { return 0; }
            NETWORKCTL_RELOAD_CMD="true"
            touch "$NETWORK_DROPIN_FILE"
            rm() {
                if [ "$1" = "-f" ] && [ "$2" = "$NETWORK_DROPIN_FILE" ]; then
                    return 1
                fi
                command rm "$@"
            }
            When call cleanup_iptables_and_dns
            The status should be failure
            The stdout should include "Failed to remove network drop-in file ${NETWORK_DROPIN_FILE}."
            The stdout should include "Reloading network configuration succeeded."
            The file "${NETWORK_DROPIN_FILE}" should be exist
        End
    End


# This section tests - cleanup_localdns_configs
# These functions is defined in parts/linux/cloud-init/artifacts/localdns.sh file.
#------------------------------------------------------------------------------------------------------------------------------------
    Describe 'cleanup_localdns_configs'
        setup() {
            IPTABLES_RULES=("INPUT -p udp --dport 53 -j ACCEPT" "OUTPUT -p udp --sport 53 -j ACCEPT")
            NETWORK_DROPIN_FILE="/tmp/test-network-dropin.conf"
            DEFAULT_ROUTE_INTERFACE="eth0"
            NETWORK_FILE="/etc/systemd/network/eth0.network"
            NETWORK_DROPIN_DIR="/run/systemd/network/eth0.network.d"
            COREDNS_PID="12345"
            LOCALDNS_SHUTDOWN_DELAY=1

            # Mock ip command for route lookup
            ip() {
                if [[ "$1" == "-j" && "$2" == "route" && "$3" == "get" ]]; then
                    echo '[{"dev":"eth0"}]'
                elif [[ "$1" == "link" && "$2" == "show" && "$3" == "dev" && "$4" == "localdns" ]]; then
                    return 0  # Interface exists
                elif [[ "$1" == "link" && "$2" == "del" && "$3" == "name" && "$4" == "localdns" ]]; then
                    return 0  # Successfully delete interface
                else
                    command ip "$@"
                fi
            }

            # Mock networkctl command
            networkctl() {
                if [[ "$1" == "--json=short" && "$2" == "status" && "$3" == "eth0" ]]; then
                    echo '{"NetworkFile":"/etc/systemd/network/eth0.network"}'
                elif [[ "$1" == "reload" ]]; then
                    return 0
                else
                    command networkctl "$@"
                fi
            }

            Include "./parts/linux/cloud-init/artifacts/localdns.sh"
        }
        cleanup() {
            rm -rf "/tmp/test-network-dropin.conf"
        }
        BeforeEach 'setup'
        AfterEach 'cleanup'
        #------------------------- cleanup_localdns_configs ------------------------------------------------------------
        It "should clean up iptables rules via cleanup_iptables_and_dns"
            # Mock iptables to simulate existing localdns rules
            mock_iptables() {
                case "$1" in
                    "-w")
                        if [[ "$2" == "-t" && "$3" == "raw" && "$4" == "-L" ]]; then
                            # Simulate iptables -L output with existing localdns rules
                            echo "Chain OUTPUT (policy ACCEPT 0 packets, 0 bytes)"
                            echo " 1     NOTRACK   tcp  --  *      *       0.0.0.0/0            169.254.10.10        tcp dpt:53 /* localdns: skip conntrack */"
                            echo " 2     NOTRACK   udp  --  *      *       0.0.0.0/0            169.254.10.10        udp dpt:53 /* localdns: skip conntrack */"
                            echo "Chain PREROUTING (policy ACCEPT 0 packets, 0 bytes)"
                            echo " 1     NOTRACK   tcp  --  *      *       0.0.0.0/0            169.254.10.10        tcp dpt:53 /* localdns: skip conntrack */"
                            echo " 2     NOTRACK   udp  --  *      *       0.0.0.0/0            169.254.10.10        udp dpt:53 /* localdns: skip conntrack */"
                        elif [[ "$2" == "-t" && "$3" == "raw" && "$4" == "-L" && "$5" == "OUTPUT" ]]; then
                            echo " 1     NOTRACK   tcp  --  *      *       0.0.0.0/0            169.254.10.10        tcp dpt:53 /* localdns: skip conntrack */"
                            echo " 2     NOTRACK   udp  --  *      *       0.0.0.0/0            169.254.10.10        udp dpt:53 /* localdns: skip conntrack */"
                        elif [[ "$2" == "-t" && "$3" == "raw" && "$4" == "-L" && "$5" == "PREROUTING" ]]; then
                            echo " 1     NOTRACK   tcp  --  *      *       0.0.0.0/0            169.254.10.10        tcp dpt:53 /* localdns: skip conntrack */"
                            echo " 2     NOTRACK   udp  --  *      *       0.0.0.0/0            169.254.10.10        udp dpt:53 /* localdns: skip conntrack */"
                        elif [[ "$2" == "-t" && "$3" == "raw" && "$4" == "-D" ]]; then
                            return 0
                        fi
                        ;;
                esac
                return 0
            }
            iptables() { mock_iptables "$@"; }
            NETWORKCTL_RELOAD_CMD="true"
            When call cleanup_localdns_configs
            The stdout should include "Cleaning up any existing localdns iptables rules..."
            The stdout should include "Found existing localdns iptables rules, removing them..."
            The stdout should include "Successfully removed existing localdns iptables rule from OUTPUT chain"
            The stdout should include "Successfully removed existing localdns iptables rule from PREROUTING chain"
            The stdout should include "Successfully cleanup localdns related configurations."
        End

        It 'should return failure if cleanup_iptables_and_dns fails'
            # Mock iptables to simulate failure during rule deletion
            mock_failing_iptables() {
                case "$1" in
                    "-w")
                        if [[ "$2" == "-t" && "$3" == "raw" && "$4" == "-L" ]]; then
                            echo "Chain OUTPUT (policy ACCEPT 0 packets, 0 bytes)"
                            echo " 1     NOTRACK   tcp  --  *      *       0.0.0.0/0            169.254.10.10        tcp dpt:53 /* localdns: skip conntrack */"
                        elif [[ "$2" == "-t" && "$3" == "raw" && "$4" == "-L" && "$5" == "OUTPUT" ]]; then
                            echo " 1     NOTRACK   tcp  --  *      *       0.0.0.0/0            169.254.10.10        tcp dpt:53 /* localdns: skip conntrack */"
                        elif [[ "$2" == "-t" && "$3" == "raw" && "$4" == "-D" ]]; then
                            return 1  # Simulate failure
                        fi
                        ;;
                esac
                return 0
            }
            iptables() { mock_failing_iptables "$@"; }
            When call cleanup_localdns_configs
            The status should be failure
            The output should include "Failed to remove existing localdns iptables rule from OUTPUT chain"
        End

        It 'should return success if removing network drop-in file succeeds'
            NETWORKCTL_RELOAD_CMD="true"
            NETWORK_DROPIN_FILE="/tmp/test-network-dropin.conf"
            touch "$NETWORK_DROPIN_FILE"
            # Mock iptables to return no rules found
            iptables() {
                case "$1" in
                    "-w")
                        if [[ "$2" == "-t" && "$3" == "raw" && "$4" == "-L" ]]; then
                            echo "Chain OUTPUT (policy ACCEPT 0 packets, 0 bytes)"
                            echo "Chain PREROUTING (policy ACCEPT 0 packets, 0 bytes)"
                        fi
                        ;;
                esac
                return 0
            }
            When call cleanup_localdns_configs
            The status should be success
            The output should include "Removing network drop-in file"
            The output should include "Successfully cleanup localdns related configurations."
            The file "${NETWORK_DROPIN_FILE}" should not be exist
        End

        It 'should return failure if network reload fails'
            NETWORK_DROPIN_FILE="/tmp/test-network-dropin.conf"
            touch "$NETWORK_DROPIN_FILE"
            NETWORKCTL_RELOAD_CMD="false"
            # Mock iptables to return no rules found
            iptables() {
                case "$1" in
                    "-w")
                        if [[ "$2" == "-t" && "$3" == "raw" && "$4" == "-L" ]]; then
                            echo "Chain OUTPUT (policy ACCEPT 0 packets, 0 bytes)"
                            echo "Chain PREROUTING (policy ACCEPT 0 packets, 0 bytes)"
                        fi
                        ;;
                esac
                return 0
            }
            When call cleanup_localdns_configs
            The status should be failure
            The output should include "Removing network drop-in file"
            The output should include "Failed to reload network after removing the DNS configuration."
        End

        It 'should return failure if SIGINT fails to send to CoreDNS'
            COREDNS_PID=$$
            kill() { return 1; }  # override kill
            ps() { return 0; }    # simulate process exists
            # Mock iptables to return no rules found
            iptables() {
                case "$1" in
                    "-w")
                        if [[ "$2" == "-t" && "$3" == "raw" && "$4" == "-L" ]]; then
                            echo "Chain OUTPUT (policy ACCEPT 0 packets, 0 bytes)"
                            echo "Chain PREROUTING (policy ACCEPT 0 packets, 0 bytes)"
                        fi
                        ;;
                esac
                return 0
            }
            NETWORKCTL_RELOAD_CMD="true"
            When call cleanup_localdns_configs
            The status should be failure
            The output should include "Sleeping ${LOCALDNS_SHUTDOWN_DELAY} seconds to allow connections to terminate."
            The output should include "Failed to send SIGINT to localdns"
        End

        It 'should return failure if localdns process does not terminate cleanly'
            COREDNS_PID=$$
            ps() { return 0; }
            kill() { return 0; }
            wait() { return 1; }
            # Mock iptables to return no rules found
            iptables() {
                case "$1" in
                    "-w")
                        if [[ "$2" == "-t" && "$3" == "raw" && "$4" == "-L" ]]; then
                            echo "Chain OUTPUT (policy ACCEPT 0 packets, 0 bytes)"
                            echo "Chain PREROUTING (policy ACCEPT 0 packets, 0 bytes)"
                        fi
                        ;;
                esac
                return 0
            }
            NETWORKCTL_RELOAD_CMD="true"
            When call cleanup_localdns_configs
            The status should be failure
            The output should include "Successfully sent SIGINT to localdns."
            The output should include "Localdns failed to terminate properly."
        End

        It 'should return success if localdns process terminates cleanly'
            COREDNS_PID=$$
            ps() { return 0; }
            kill() { return 0; }
            wait() { return 0; }
            # Mock iptables to return no rules found
            iptables() {
                case "$1" in
                    "-w")
                        if [[ "$2" == "-t" && "$3" == "raw" && "$4" == "-L" ]]; then
                            echo "Chain OUTPUT (policy ACCEPT 0 packets, 0 bytes)"
                            echo "Chain PREROUTING (policy ACCEPT 0 packets, 0 bytes)"
                        fi
                        ;;
                esac
                return 0
            }
            NETWORKCTL_RELOAD_CMD="true"
            When call cleanup_localdns_configs
            The status should be success
            The output should include "Successfully sent SIGINT to localdns."
            The output should include "Localdns terminated successfully."
            The output should include "Successfully cleanup localdns related configurations."
        End

        It 'should return failure if dummy interface cannot be removed'
            ip() {
                if [[ "$1" == "link" && "$2" == "show" ]]; then return 0; fi
                if [[ "$1" == "link" && "$2" == "del" ]]; then return 1; fi
            }
            # Mock iptables to return no rules found
            iptables() {
                case "$1" in
                    "-w")
                        if [[ "$2" == "-t" && "$3" == "raw" && "$4" == "-L" ]]; then
                            echo "Chain OUTPUT (policy ACCEPT 0 packets, 0 bytes)"
                            echo "Chain PREROUTING (policy ACCEPT 0 packets, 0 bytes)"
                        fi
                        ;;
                esac
                return 0
            }
            NETWORKCTL_RELOAD_CMD="true"
            When call cleanup_localdns_configs
            The status should be failure
            The output should include "Failed to remove localdns dummy interface."
        End

        It 'should return success if dummy interface was removed'
            ip() {
                if [[ "$1" == "link" && "$2" == "show" ]]; then return 0; fi
                if [[ "$1" == "link" && "$2" == "del" ]]; then return 0; fi
            }
            # Mock iptables to return no rules found
            iptables() {
                case "$1" in
                    "-w")
                        if [[ "$2" == "-t" && "$3" == "raw" && "$4" == "-L" ]]; then
                            echo "Chain OUTPUT (policy ACCEPT 0 packets, 0 bytes)"
                            echo "Chain PREROUTING (policy ACCEPT 0 packets, 0 bytes)"
                        fi
                        ;;
                esac
                return 0
            }
            NETWORKCTL_RELOAD_CMD="true"
            When call cleanup_localdns_configs
            The status should be success
            The output should include "Successfully removed localdns dummy interface."
            The output should include "Successfully cleanup localdns related configurations."
        End

        It 'should return success if none of the objects are present'
            # Mock iptables to return no rules found
            iptables() {
                case "$1" in
                    "-w")
                        if [[ "$2" == "-t" && "$3" == "raw" && "$4" == "-L" ]]; then
                            echo "Chain OUTPUT (policy ACCEPT 0 packets, 0 bytes)"
                            echo "Chain PREROUTING (policy ACCEPT 0 packets, 0 bytes)"
                        fi
                        ;;
                esac
                return 0
            }
            NETWORKCTL_RELOAD_CMD="true"
            When call cleanup_localdns_configs
            The status should be success
            The output should include "Successfully cleanup localdns related configurations."
        End
    End


# This section tests the signal traps installed at the bottom of localdns.sh.
#---------------------------------------------------------------------------------------------------
# These cannot be reached with Include: they sit below "${__SOURCED__:+return}", which is what
# stops sourcing from running the main block. The trap wiring is nonetheless the thing that
# decides what a systemd stop does -- a stop sends SIGTERM, and whether that reaps the watchdog
# sleep, runs cleanup in-process, and exits 0 is entirely determined by those three lines.
#
# So extract the real trap lines out of the shipped script and execute them, rather than
# restating them here. A spec that restated them would pass even if the traps were deleted,
# which is the failure mode worth avoiding: it would report healthy while a stop reverted to
# bash dying on the default action, leaving the watchdog sleep orphaned in the cgroup and
# cleanup to ExecStopPost alone.
    Describe 'signal traps'
        LOCALDNS_SRC="./parts/linux/cloud-init/artifacts/localdns.sh"

        # Build a harness containing the real trap lines plus stubs for what they call, so the
        # assertions below are about the shipped text and not about a copy of it.
        build_trap_harness() {
            harness=$(mktemp)
            {
                echo '#!/bin/bash'
                echo 'cleanup_localdns_configs() { echo "CLEANUP_RAN"; return 0; }'
                echo 'stop_watchdog_sleep() { echo "WATCHDOG_REAPED"; }'
                echo 'ERR_LOCALDNS_FAIL=99'
                grep -E "^trap .*TERM$" "$LOCALDNS_SRC"
                grep -E "^trap .*EXIT$" "$LOCALDNS_SRC"
                echo 'kill -TERM $$'
                # Long enough that the process is unambiguously still here if the signal is
                # ignored, so a missing trap shows up as a timeout rather than a pass.
                echo 'sleep 10'
                echo 'echo "REACHED_AFTER_SIGNAL"'
            } > "$harness"
        }
        cleanup_harness() {
            rm -f "$harness"
        }
        BeforeEach 'build_trap_harness'
        AfterEach 'cleanup_harness'

        It 'reaps the watchdog sleep and runs cleanup in-process on SIGTERM'
            # This is what changed a systemd stop: before SIGTERM was trapped, bash died on the
            # default action and neither of these ran. Both now do, which is what makes a stop
            # cost the LOCALDNS_SHUTDOWN_DELAY drain and tear the dummy interface down.
            When run command bash "$harness"
            The output should include "Received SIGTERM, shutting down."
            The output should include "WATCHDOG_REAPED"
            The output should include "Executing cleanup function."
            The output should include "CLEANUP_RAN"
            The status should be success
        End

        It 'exits 0 on SIGTERM so Restart=on-failure does not fire for a requested stop'
            # A non-zero exit here would make systemd treat every 'systemctl stop' as a failure
            # and restart the unit, and would also spend a slot of the StartLimitBurst budget.
            When run command bash "$harness"
            The status should equal 0
            The output should not include "REACHED_AFTER_SIGNAL"
        End

        It 'reports cleanup failure rather than exiting non-zero'
            # The EXIT trap deliberately swallows a cleanup failure: a best-effort cleanup error
            # must not turn a requested stop into a systemd failure.
            sed -i 's/cleanup_localdns_configs() { echo "CLEANUP_RAN"; return 0; }/cleanup_localdns_configs() { echo "CLEANUP_RAN"; return 1; }/' "$harness"
            When run command bash "$harness"
            The output should include "CLEANUP_RAN"
            The output should include "Cleanup failed with error code: 99."
            The status should equal 0
        End
    End


# This section tests - start_localdns_watchdog
# These functions is also defined in parts/linux/cloud-init/artifacts/localdns.sh file.
#------------------------------------------------------------------------------------------------------------------------------------
    Describe 'start_localdns_watchdog'
        setup() {
            Include "./parts/linux/cloud-init/artifacts/localdns.sh"
            LOCALDNS_EVENTS_DIR=$(mktemp -d)
        }
        BeforeEach 'setup'
        cleanup() { rm -rf "$LOCALDNS_EVENTS_DIR"; }
        AfterEach 'cleanup'
        #------------------------- start_localdns_watchdog ------------------------------------------------------------
        It 'should not do anything if NOTIFY_SOCKET and WATCHDOG_USEC are empty'
            NOTIFY_SOCKET=""
            WATCHDOG_USEC=""
            COREDNS_PID="12345"
            wait() { return 0; }
            export_resource_metrics() { return 0; }
            When call start_localdns_watchdog
            The status should be success
        End

        run_watchdog_once() {
            NOTIFY_SOCKET=/run/systemd/notify
            WATCHDOG_USEC=60000000
            SYSTEMD_NOTIFY_FLAGS=()
            localdns_ready() { return 0; }
            systemd-notify() { echo "NOTIFY $*"; }
            # Metrics are exported after both queries, just before the watchdog sleeps.
            export_resource_metrics() { exit 0; }
            start_localdns_watchdog
        }

        It 'logs both diagnostic streams and the exit code only for the failed listener'
            dig() {
                case "$5" in
                    @169.254.10.10) echo "healthy reply" ;;
                    @169.254.10.11)
                        echo ";; communications error: timed out"
                        echo ";; no servers could be reached" >&2
                        return 9
                        ;;
                esac
            }
            When run run_watchdog_once
            The status should be success
            The output should include "Health check failed: DNS query to 169.254.10.11 failed. dig exit code 9: ;; communications error: timed out ;; no servers could be reached"
            The output should not include "healthy reply"
            The output should not include "NOTIFY WATCHDOG=1"
            The stderr should be blank
        End

        It 'still checks the cluster listener when the node query fails without diagnostics'
            dig() {
                if [ "$5" = "@169.254.10.10" ]; then return 1; fi
                echo "connection refused" >&2
                return 9
            }
            When run run_watchdog_once
            The status should be success
            The output should include "DNS query to 169.254.10.10 failed. dig exit code 1"
            The output should include "DNS query to 169.254.10.11 failed. dig exit code 9: connection refused"
            The output should not include "NOTIFY WATCHDOG=1"
            The stderr should be blank
        End

        It 'keeps successful queries quiet and renews the watchdog'
            dig() { echo "healthy reply"; echo "warning" >&2; }
            When run run_watchdog_once
            The status should be success
            The output should include "NOTIFY WATCHDOG=1"
            The output should not include "healthy reply"
            The output should not include "warning"
            The stderr should be blank
        End

        It 'exports a repeated listener failure once and reports it again after recovery'
            run_watchdog_sequence() (
                NOTIFY_SOCKET=/run/systemd/notify
                WATCHDOG_USEC=60000000
                SYSTEMD_NOTIFY_FLAGS=()
                ticks=0
                localdns_ready() { return 0; }
                dig() {
                    case "${ticks}:${*: -1}" in
                        0:@169.254.10.11|1:@169.254.10.11|3:@169.254.10.11)
                            echo ';; communications error to 169.254.10.11#53: timed out' >&2
                            return 9
                            ;;
                    esac
                    return 0
                }
                systemd-notify() { echo "notify: $*"; }
                sleep() { :; }
                export_resource_metrics() {
                    ticks=$((ticks + 1))
                    if [ "$ticks" -eq 4 ]; then
                        jq -sr '"watchdog_events=\(length)", (.[] | "\(.TaskName)|\(.Message)")' "$LOCALDNS_EVENTS_DIR"/*.json
                        exit 0
                    fi
                }
                start_localdns_watchdog
            )
            When run run_watchdog_sequence
            The status should be success
            The output should include 'notify: WATCHDOG=1'
            The output should include 'watchdog_events=2'
            The output should include 'AKS.Runtime.localDNS.watchdog.Failed|Health check failed: DNS query to 169.254.10.11 failed. dig exit code 9: ;; communications error to 169.254.10.11#53: timed out'
        End
    End

    Describe 'LocalDNS startup failure telemetry'
        setup() {
            Include "./parts/linux/cloud-init/artifacts/localdns.sh"
            LOCALDNS_EVENTS_DIR=$(mktemp -d)
            RESOLV_CONF="$LOCALDNS_EVENTS_DIR/resolv.conf"
            : > "$RESOLV_CONF"
            DEFAULT_ROUTE_INTERFACE=""
            ip() { printf '[]\n'; }
        }
        cleanup() { rm -rf "$LOCALDNS_EVENTS_DIR"; }
        BeforeEach 'setup'
        AfterEach 'cleanup'

        It 'reports the missing route interface and alternate nameserver'
            read_startup_event() {
                initialize_network_variables || echo "startup status=$?"
                jq -r '"\(.TaskName)|\(.Message)"' "$LOCALDNS_EVENTS_DIR"/*.json
            }
            When call read_startup_event
            The output should include 'startup status=1'
            The output should include 'AKS.Runtime.localDNS.startup.Failed|Unable to determine the default route interface. alternate_nameserver=unavailable'
        End
    End

# This section tests the systemd notifications against a PID 1 that is too busy to acknowledge them.
# systemd-notify (systemd >= 246) waits up to 5s by default for PID 1 to acknowledge a message; on a
# busy node that wait times out, and under 'set -e' the failure used to end the script and tear down
# a healthy resolver. The harness runs the shipped --no-block probe, --ready and watchdog loop under
# the shipped 'set' line and traps, so 'set -e' behaves as it does on a node.
#------------------------------------------------------------------------------------------------------------------------------------
    Describe 'systemd notifications with a busy PID 1'
        LOCALDNS_SRC="./parts/linux/cloud-init/artifacts/localdns.sh"

        # $1: 246 = systemd-notify has --no-block, and without it the acknowledgement wait times out.
        #     245 = systemd-notify has no --no-block (Ubuntu 20.04) and no acknowledgement wait.
        build_notify_harness() {
            harness=$(mktemp)
            help_count=$(mktemp)
            {
                echo '#!/bin/bash'
                grep -m1 -E '^set -' "$LOCALDNS_SRC"
                echo 'ERR_LOCALDNS_FAIL=99'
                echo 'LOCALDNS_NODE_LISTENER_IP=169.254.10.10'
                echo 'LOCALDNS_CLUSTER_LISTENER_IP=169.254.10.11'
                echo 'DNS_HEALTH_CHECK_TIMEOUT=1'
                echo 'DNS_HEALTH_CHECK_TRIES=1'
                echo 'CURL_COMMAND=(curl)'
                # Healthy resolver: every health check passes.
                echo 'curl() { echo OK; }'
                echo 'dig() { return 0; }'
                echo 'sleep() { :; }'
                echo "HELP_COUNT_FILE=$help_count"
                echo 'systemd-notify() {'
                echo '    if [ "$1" = --help ]; then'
                echo '        echo x >> "$HELP_COUNT_FILE"'
                if [ "$1" = 246 ]; then
                    echo '        echo "     --no-block        Do not wait until operation finished"; return 0'
                    echo '    fi'
                    echo '    if [ "$1" = --no-block ]; then echo "NOTIFY_SENT ${*:2}"; return 0; fi'
                    echo '    echo "Failed to invoke barrier: Connection timed out" >&2; return 1'
                else
                    echo '        echo "     --ready           Inform the init system about service start-up completion"; return 0'
                    echo '    fi'
                    echo '    if [ "$1" = --no-block ]; then echo "systemd-notify: unrecognized option '"'"'--no-block'"'"'" >&2; return 1; fi'
                    echo '    echo "NOTIFY_SENT $*"'
                fi
                echo '}'
                echo 'cleanup_localdns_configs() { echo "CLEANUP_RAN"; return 0; }'
                # Stop after three healthy ticks.
                echo 'ticks=0'
                echo 'export_resource_metrics() { ticks=$((ticks + 1)); if [ "$ticks" -ge 3 ]; then echo "LOOP_SURVIVED"; echo "HELP_CALLS=$(wc -l < "$HELP_COUNT_FILE")"; trap - EXIT; exit 0; fi; }'
                sed -n '/^stop_watchdog_sleep() {/,/^}/p; /^start_localdns_watchdog() {/,/^}/p' "$LOCALDNS_SRC"
                # The watchdog's health check, which localdns.sh sources from localdns-limits.sh.
                sed -n '/^localdns_ready() {/,/^}/p' ./parts/linux/cloud-init/artifacts/localdns-limits.sh
                grep -E "^trap .*(ERR|EXIT)" "$LOCALDNS_SRC"
                echo 'NOTIFY_SOCKET=/run/systemd/notify'
                echo 'WATCHDOG_USEC=60000000'
                # The shipped startup sequence: probe --no-block support once, then send READY=1.
                sed -n '/^SYSTEMD_NOTIFY_FLAGS=()$/,/^esac$/p' "$LOCALDNS_SRC"
                sed -n '/^if \[ -n "\${NOTIFY_SOCKET:-}" \]; then$/,/^fi$/p' "$LOCALDNS_SRC"
                echo 'start_localdns_watchdog'
            } > "$harness"
        }
        cleanup_notify_harness() {
            rm -f "$harness" "$help_count"
        }
        AfterEach 'cleanup_notify_harness'

        It 'keeps serving when PID 1 is too slow to acknowledge, by passing --no-block'
            build_notify_harness 246
            When run command bash "$harness"
            The status should be success
            The output should include "NOTIFY_SENT --ready"
            The output should include "NOTIFY_SENT WATCHDOG=1"
            The output should include "LOOP_SURVIVED"
            # Support is probed once at startup, not on every tick.
            The output should include "HELP_CALLS=1"
            The output should not include "CLEANUP_RAN"
            The stderr should not include "Failed to invoke barrier"
        End

        It 'omits --no-block on systemd < 246, which rejects unknown options'
            build_notify_harness 245
            When run command bash "$harness"
            The status should be success
            The output should include "NOTIFY_SENT --ready"
            The output should include "NOTIFY_SENT WATCHDOG=1"
            The output should include "LOOP_SURVIVED"
            The output should include "HELP_CALLS=1"
            The output should not include "CLEANUP_RAN"
            The stderr should not include "unrecognized option"
        End

        It 'passes the flags on every systemd-notify call'
            # A call without "${SYSTEMD_NOTIFY_FLAGS[@]}" would wait for the acknowledgement again.
            check_notify_calls() {
                echo "flagged=$(grep -cE '^[^#]*systemd-notify "\$\{SYSTEMD_NOTIFY_FLAGS\[@\]\}" (WATCHDOG=1|WATCHDOG=trigger|--ready|EXTEND_TIMEOUT_USEC=[0-9]+)$' "$LOCALDNS_SRC")"
                grep -nE '^[^#]*systemd-notify ' "$LOCALDNS_SRC" | grep -vF -e '"${SYSTEMD_NOTIFY_FLAGS[@]}"' -e 'systemd-notify --help' || true
            }
            When call check_notify_calls
            The output should equal "flagged=4"
        End
    End

# This section tests - stop_watchdog_sleep
# This function is defined in parts/linux/cloud-init/artifacts/localdns.sh file.
#
# The watchdog waits by backgrounding 'sleep' so a signal can interrupt the wait. With
# KillMode=mixed systemd signals only the main process, so the child has to be reaped
# explicitly or it holds the unit's cgroup open and delays the stop. These use real
# processes and real signals rather than mocks -- a mocked kill would prove nothing about
# whether the child actually goes away.
#------------------------------------------------------------------------------------------------------------------------------------
    Describe 'stop_watchdog_sleep'
        setup() {
            Include "./parts/linux/cloud-init/artifacts/localdns.sh"
        }
        BeforeEach 'setup'

        It 'should kill an in-flight watchdog sleep'
            start_and_stop_sleep() {
                sleep 300 &
                WATCHDOG_SLEEP_PID=$!
                # Keep our own copy: stop_watchdog_sleep clears WATCHDOG_SLEEP_PID, so
                # checking that variable afterwards would test 'kill -0 ""' and pass even
                # if the child were still alive.
                child_pid=$WATCHDOG_SLEEP_PID
                # the child must genuinely be running before we try to stop it
                kill -0 "$child_pid" 2>/dev/null || { echo "child never started"; return 1; }
                stop_watchdog_sleep
                # and genuinely gone afterwards
                if kill -0 "$child_pid" 2>/dev/null; then
                    echo "child $child_pid survived stop_watchdog_sleep"
                    kill -9 "$child_pid" 2>/dev/null
                    return 1
                fi
                echo "child reaped"
                return 0
            }
            When call start_and_stop_sleep
            The status should be success
            The output should include "child reaped"
        End

        It 'should clear the recorded pid so a second call is a no-op'
            stop_twice() {
                sleep 300 &
                WATCHDOG_SLEEP_PID=$!
                stop_watchdog_sleep
                [ -z "${WATCHDOG_SLEEP_PID}" ] || { echo "pid not cleared"; return 1; }
                # calling again with nothing in flight must not error
                stop_watchdog_sleep
                echo "second call was a no-op"
            }
            When call stop_twice
            The status should be success
            The output should include "second call was a no-op"
        End

        It 'should do nothing when no sleep is in flight'
            no_sleep() {
                WATCHDOG_SLEEP_PID=""
                stop_watchdog_sleep
                echo "no-op ok"
            }
            When call no_sleep
            The status should be success
            The output should include "no-op ok"
        End
    End


# This section tests - wait_for_localdns_removed_from_resolv_conf
# This function is defined in parts/linux/cloud-init/artifacts/localdns.sh file.
#------------------------------------------------------------------------------------------------------------------------------------
    Describe 'wait_for_localdns_removed_from_resolv_conf'
        setup() {
            Include "./parts/linux/cloud-init/artifacts/localdns.sh"
            TEST_DIR="/tmp/localdnstest-$$"
            RESOLV_CONF="${TEST_DIR}/run/systemd/resolve/resolv.conf"
            mkdir -p "$(dirname "$RESOLV_CONF")"
        }
        cleanup() {
            rm -rf "$TEST_DIR"
        }
        BeforeEach 'setup'
        AfterEach 'cleanup'

        #------------------------- wait_for_localdns_removed_from_resolv_conf ------------------------------------------
        It 'should return success immediately if localdns IP is absent'
            cat > "$RESOLV_CONF" <<EOF
nameserver 10.0.0.1
nameserver 10.0.0.2
EOF
            When run wait_for_localdns_removed_from_resolv_conf 5
            The status should be success
            The stdout should include "DNS configuration refreshed successfully"
            The stdout should include "Current DNS: 10.0.0.1 10.0.0.2"
        End

        It 'should timeout if localdns IP is still present'
            cat > "$RESOLV_CONF" <<EOF
nameserver 169.254.10.10
nameserver 10.0.0.1
EOF
            When run wait_for_localdns_removed_from_resolv_conf 2
            The status should be failure
            The stdout should include "Timed out waiting for localdns to be removed from resolv.conf after 2 seconds"
            The stdout should include "Current DNS:"
        End

        It 'should keep waiting if resolv.conf has no nameservers'
            > "$RESOLV_CONF"
            When run wait_for_localdns_removed_from_resolv_conf 1
            The status should be failure
            The stdout should include "Timed out waiting for localdns to be removed"
        End

        It 'should succeed when nameservers appear during wait (async recovery)'
            # Start empty, then have the upstream nameserver appear mid-wait.
            # This is the point of the fix: an empty resolver must keep waiting
            # until the upstream is repopulated, then succeed - not false-succeed
            # on the empty window.
            > "$RESOLV_CONF"
            (sleep 1 && echo "nameserver 10.0.0.1" > "$RESOLV_CONF") &
            When run wait_for_localdns_removed_from_resolv_conf 5
            The status should be success
            The stdout should include "Current DNS: 10.0.0.1"
        End

        It 'should keep waiting if resolv.conf contains only comments'
            printf '# nameserver 10.0.0.1\n' > "$RESOLV_CONF"
            When run wait_for_localdns_removed_from_resolv_conf 1
            The status should be failure
            The stdout should include "Timed out waiting for localdns to be removed"
        End

        It 'should use default timeout of 5 seconds when not specified'
            cat > "$RESOLV_CONF" <<EOF
nameserver 10.0.0.1
EOF
            When run wait_for_localdns_removed_from_resolv_conf
            The status should be success
            The stdout should include "DNS configuration refreshed successfully"
        End

        It 'should fail when resolv.conf does not exist'
            rm -f "$RESOLV_CONF"
            When run wait_for_localdns_removed_from_resolv_conf 1
            The status should be failure
            The stdout should include "Timed out waiting for localdns to be removed"
        End

        It 'should not match partial IP addresses'
            cat > "$RESOLV_CONF" <<EOF
nameserver 169.254.10.100
EOF
            # 169.254.10.100 should NOT match 169.254.10.10
            When run wait_for_localdns_removed_from_resolv_conf 2
            The status should be success
            The stdout should include "DNS configuration refreshed successfully"
        End

        It 'should detect localdns IP among multiple nameservers'
            cat > "$RESOLV_CONF" <<EOF
nameserver 10.0.0.1
nameserver 169.254.10.10
nameserver 10.0.0.2
EOF
            When run wait_for_localdns_removed_from_resolv_conf 2
            The status should be failure
            The stdout should include "Timed out waiting for localdns to be removed"
        End

        It 'should succeed when localdns IP is removed during wait (async removal)'
            # Start with localdns IP present
            cat > "$RESOLV_CONF" <<EOF
nameserver 169.254.10.10
nameserver 10.0.0.1
EOF
            # Create background process that removes localdns IP after 2 seconds
            (sleep 2 && echo "nameserver 10.0.0.1" > "$RESOLV_CONF") &
            When run wait_for_localdns_removed_from_resolv_conf 5
            The status should be success
            The stdout should include "DNS configuration refreshed successfully"
        End

        It 'should ignore commented lines in resolv.conf'
            cat > "$RESOLV_CONF" <<EOF
# nameserver 169.254.10.10
nameserver 10.0.0.1
# This is a comment
nameserver 10.0.0.2
EOF
            When run wait_for_localdns_removed_from_resolv_conf 2
            The status should be success
            The stdout should include "DNS configuration refreshed successfully"
        End

        It 'should timeout when only localdns IP is present'
            cat > "$RESOLV_CONF" <<EOF
nameserver 169.254.10.10
EOF
            When run wait_for_localdns_removed_from_resolv_conf 2
            The status should be failure
            The stdout should include "Timed out waiting for localdns to be removed"
        End

        It 'should handle IPv6 nameservers mixed with IPv4'
            cat > "$RESOLV_CONF" <<EOF
nameserver 10.0.0.1
nameserver 2001:4860:4860::8888
nameserver 10.0.0.2
EOF
            When run wait_for_localdns_removed_from_resolv_conf 2
            The status should be success
            The stdout should include "DNS configuration refreshed successfully"
        End

        It 'should handle resolv.conf with search and options directives'
            cat > "$RESOLV_CONF" <<EOF
search example.com local
nameserver 10.0.0.1
nameserver 10.0.0.2
options timeout:2 attempts:3
EOF
            When run wait_for_localdns_removed_from_resolv_conf 2
            The status should be success
            The stdout should include "DNS configuration refreshed successfully"
            The stdout should include "Current DNS: 10.0.0.1 10.0.0.2"
        End

        It 'should handle whitespace variations in resolv.conf'
            # Use tabs and extra spaces
            printf "nameserver\t10.0.0.1\nnameserver   10.0.0.2\n" > "$RESOLV_CONF"
            When run wait_for_localdns_removed_from_resolv_conf 2
            The status should be success
            The stdout should include "DNS configuration refreshed successfully"
        End
    End

#------------------------------------------------------------------------------------------------------------------------------------
# This section tests - wait_for_upstream_network
# This function is defined in parts/linux/cloud-init/artifacts/localdns.sh file.
#------------------------------------------------------------------------------------------------------------------------------------
    Describe 'initialize_network_variables'
        setup() {
            Include "./parts/linux/cloud-init/artifacts/localdns.sh"
            TEST_DIR="$(mktemp -d)"
            LOCALDNS_EVENTS_DIR="${TEST_DIR}/events"
            GOOD_NETWORK_FILE="${TEST_DIR}/10-netplan-eth0.network"
            touch "${GOOD_NETWORK_FILE}"
            NETWORKCTL_STATUS_JSON="{\"NetworkFile\":\"${TEST_DIR}/not-there-yet.network\"}"
            ip() { echo '[{"dev":"eth0"}]'; }
            networkctl() { echo "${NETWORKCTL_STATUS_JSON}"; }
            unset DEFAULT_ROUTE_INTERFACE NETWORK_FILE NETWORK_DROPIN_DIR NETWORK_DROPIN_FILE
        }
        cleanup() { rm -rf "$TEST_DIR"; }
        BeforeEach 'setup'
        AfterEach 'cleanup'

        # A failed lookup must not leave a value behind that makes the next retry skip the lookup,
        # or the DNS drop-in ends up in a directory networkd ignores (e.g. /run/systemd/network/null.d).
        It 'looks the network file up again after a failed lookup'
            retry_after_missing_network_file() {
                if initialize_network_variables; then return 1; fi
                NETWORKCTL_STATUS_JSON="{\"NetworkFile\":\"${GOOD_NETWORK_FILE}\"}"
                initialize_network_variables && echo "NETWORK_FILE=${NETWORK_FILE} DROPIN_DIR=${NETWORK_DROPIN_DIR}"
            }
            When call retry_after_missing_network_file
            The status should be success
            The output should include "Failed to determine network file"
            The output should include "NETWORK_FILE=${GOOD_NETWORK_FILE}"
            The output should include "DROPIN_DIR=/run/systemd/network/10-netplan-eth0.network.d"
        End
    End

    Describe 'wait_for_upstream_network'
        setup() {
            Include "./parts/linux/cloud-init/artifacts/localdns.sh"
            TEST_DIR=$(mktemp -d)
            RESOLV_CONF="${TEST_DIR}/resolv.conf"
            ROUTE_MARKER="${TEST_DIR}/route-up"
            NETWORK_FILE_PATH="${TEST_DIR}/10-netplan-eth0.network"
            NOTIFY_LOG="${TEST_DIR}/notify.log"
            LOCALDNS_EVENTS_DIR="${TEST_DIR}/events"
            unset DEFAULT_ROUTE_INTERFACE NETWORK_FILE NETWORK_DROPIN_DIR NETWORK_DROPIN_FILE
            touch "$NETWORK_FILE_PATH"
            echo "nameserver 168.63.129.16" > "$RESOLV_CONF"
            NOTIFY_SOCKET=/run/systemd/notify
            SYSTEMD_NOTIFY_FLAGS=(--no-block)
            systemd-notify() { echo "$*" >> "$NOTIFY_LOG"; }
            # The default route is present once the marker file exists.
            ip() {
                if [ -f "$ROUTE_MARKER" ]; then
                    printf '[{"dev":"eth0"}]\n'
                else
                    printf '[]\n'
                fi
            }
            networkctl() { printf '{"NetworkFile":"%s"}\n' "$NETWORK_FILE_PATH"; }
        }
        cleanup() {
            rm -rf "$TEST_DIR"
        }
        BeforeEach 'setup'
        AfterEach 'cleanup'

        wait_for_upstream_network_and_read_events() {
            local status=0
            wait_for_upstream_network "$1" || status=$?
            jq -sr '"startup_events=\(length)", (.[] | "\(.TaskName)|\(.Message)")' "$LOCALDNS_EVENTS_DIR"/*.json
            return "$status"
        }

        It 'returns at once when the network is available, without extending the start timeout'
            touch "$ROUTE_MARKER"
            When call wait_for_upstream_network 10
            The status should be success
            The stdout should include "DNS configuration refreshed successfully"
            The stdout should not include "Waiting up to"
            The file "$NOTIFY_LOG" should not be exist
        End

        It 'waits for a default route that comes back, extending the start timeout meanwhile'
            (sleep 3 && touch "$ROUTE_MARKER") &
            When call wait_for_upstream_network 20
            The status should be success
            The stdout should include "Waiting up to 20 seconds"
            The stdout should include "Network is available. Default route interface: eth0."
            The contents of file "$NOTIFY_LOG" should include "--no-block EXTEND_TIMEOUT_USEC=90000000"
            The path "$LOCALDNS_EVENTS_DIR" should not be exist
        End

        It 'waits for upstream nameservers that come back with the route already up'
            touch "$ROUTE_MARKER"
            : > "$RESOLV_CONF"
            # Past the first attempt's 5s resolv.conf wait.
            (sleep 7 && echo "nameserver 168.63.129.16" > "$RESOLV_CONF") &
            When call wait_for_upstream_network 20
            The status should be success
            The stdout should include "Waiting up to 20 seconds"
            The stdout should include "Network is available."
        End

        It 'fails after max_wait_seconds when the network does not come back'
            When call wait_for_upstream_network_and_read_events 3
            The status should be failure
            The stdout should include "Timed out after 3 seconds waiting for the network."
            The stdout should include 'startup_events=1'
            The stdout should include 'AKS.Runtime.localDNS.startup.Failed|Unable to determine the default route interface. alternate_nameserver=present'
        End

        It 'emits one startup failure when the network file is still missing after retries'
            touch "$ROUTE_MARKER"
            rm "$NETWORK_FILE_PATH"
            When call wait_for_upstream_network_and_read_events 3
            The status should be failure
            The stdout should include 'startup_events=1'
            The stdout should include 'AKS.Runtime.localDNS.startup.Failed|Failed to determine network file during variable initialization.'
        End

        It 'emits one startup failure when resolv.conf is still stale on the final attempt'
            touch "$ROUTE_MARKER"
            echo "nameserver ${LOCALDNS_NODE_LISTENER_IP}" > "$RESOLV_CONF"
            When call wait_for_upstream_network_and_read_events 6
            The status should be failure
            The stdout should include 'startup_events=1'
            The stdout should include 'AKS.Runtime.localDNS.startup.Failed|DNS configuration was not refreshed within timeout.'
        End

        It 'does not notify systemd outside a Type=notify unit'
            NOTIFY_SOCKET=""
            When call wait_for_upstream_network 3
            The status should be failure
            The stdout should include "Timed out after 3 seconds"
            The file "$NOTIFY_LOG" should not be exist
        End

        # A waiting start that times out must still fit StartLimitBurst starts inside
        # StartLimitIntervalSec, or a lasting outage would never reach 'failed'.
        It 'is bounded below the restart budget threshold of localdns.service'
            check_bound() {
                local unit="./parts/linux/cloud-init/artifacts/localdns.service"
                local bound interval burst restart_sec
                bound=$(sed -n 's/^if ! wait_for_upstream_network \([0-9]*\); then$/\1/p' ./parts/linux/cloud-init/artifacts/localdns.sh)
                interval=$(sed -n 's/^StartLimitIntervalSec=//p' "$unit")
                burst=$(sed -n 's/^StartLimitBurst=//p' "$unit")
                restart_sec=$(sed -n 's/^RestartSec=//p' "$unit")
                echo "bound=${bound} threshold=$((interval / burst))"
                [ -n "$bound" ] && [ $((bound + restart_sec)) -lt $((interval / burst)) ]
            }
            When call check_bound
            The status should be success
            The stdout should equal "bound=120 threshold=144"
        End
    End

#------------------------------------------------------------------------------------------------------------------------------------
# This section tests - upstream_dns_servers_routable, upstream_dns_servers_listed and wait_for_network_reload_settled
# These functions are defined in parts/linux/cloud-init/artifacts/localdns.sh file.
#------------------------------------------------------------------------------------------------------------------------------------
    Describe 'wait_for_network_reload_settled'
        setup() {
            Include "./parts/linux/cloud-init/artifacts/localdns.sh"
            TEST_DIR="/tmp/localdnstest-$$"
            RESOLV_CONF="${TEST_DIR}/run/systemd/resolve/resolv.conf"
            ROUTE_CALL_COUNT_FILE="${TEST_DIR}/route-calls"
            mkdir -p "$(dirname "$RESOLV_CONF")"
            LOCALDNS_NODE_LISTENER_IP="169.254.10.10"
            NETWORK_DROPIN_FILE="${TEST_DIR}/70-localdns.conf"
        }
        cleanup() {
            rm -rf "$TEST_DIR"
        }
        BeforeEach 'setup'
        AfterEach 'cleanup'

        # Stand-ins for 'ip route get'. The script only ever checks the exit status.
        route_up() { ip() { return 0; }; }
        route_down() { ip() { return 1; }; }
        # Unroutable for the first two checks, routable afterwards - the tear-down and
        # re-acquire that a networkctl reload puts the link through.
        route_down_then_up() {
            ip() {
                local calls
                calls=$(cat "$ROUTE_CALL_COUNT_FILE" 2>/dev/null || echo 0)
                calls=$((calls + 1))
                echo "$calls" > "$ROUTE_CALL_COUNT_FILE"
                [ "$calls" -gt 2 ]
            }
        }

        #------------------------- upstream_dns_servers_routable ------------------------------------------------------
        It 'should report all upstream servers routable'
            route_up
            When call upstream_dns_servers_routable "10.0.0.1 10.0.0.2"
            The status should be success
        End

        It 'should report upstream servers unroutable when a route is missing'
            route_down
            When call upstream_dns_servers_routable "10.0.0.1"
            The status should be failure
        End

        #------------------------- upstream_dns_servers_listed --------------------------------------------------------
        It 'should detect an upstream server still listed in resolv.conf'
            When call upstream_dns_servers_listed "10.0.0.1 10.0.0.2" "169.254.10.10 10.0.0.2"
            The status should be success
        End

        It 'should not detect an upstream server that has been removed'
            When call upstream_dns_servers_listed "10.0.0.1 10.0.0.2" "169.254.10.10"
            The status should be failure
        End

        It 'should not match an upstream server as a substring of another IP'
            When call upstream_dns_servers_listed "10.0.0.1" "110.0.0.10"
            The status should be failure
        End

        #------------------------- wait_for_network_reload_settled ----------------------------------------------------
        It 'should skip the wait when there are no upstream servers'
            route_down
            When run wait_for_network_reload_settled "" 1
            The status should be success
            The stdout should include "No upstream DNS servers to check"
        End

        It 'should return once resolv.conf lists localdns and upstreams are routable'
            echo "nameserver 169.254.10.10" > "$RESOLV_CONF"
            route_up
            When run wait_for_network_reload_settled "10.0.0.1" 5
            The status should be success
            The stdout should include "upstream DNS servers are routable"
        End

        It 'should keep waiting while an upstream is unroutable and return once it comes back'
            # resolv.conf is already converged here, so the only thing left to wait on is the
            # route disappearing and coming back.
            echo "nameserver 169.254.10.10" > "$RESOLV_CONF"
            route_down_then_up
            When run wait_for_network_reload_settled "10.0.0.1" 5
            The status should be success
            The stdout should include "upstream DNS servers are routable"
        End

        It 'should keep waiting while resolv.conf still lists an upstream server'
            # networkd has not applied the drop-in yet. Returning here would signal ready before
            # the re-configure that takes the upstream route down has even started.
            echo "nameserver 10.0.0.1" > "$RESOLV_CONF"
            route_up
            When run wait_for_network_reload_settled "10.0.0.1" 1
            The status should be failure
            The stdout should include "Timed out after 1 seconds"
        End

        It 'should keep waiting while resolv.conf is empty'
            # A reload can leave resolv.conf with no nameservers at all for a moment. Signalling
            # ready there would release containerd and kubelet onto a node with no resolver.
            : > "$RESOLV_CONF"
            route_up
            When run wait_for_network_reload_settled "10.0.0.1" 1
            The status should be failure
            The stdout should include "Timed out after 1 seconds"
        End

        It 'should keep waiting when resolv.conf is missing entirely'
            rm -f "$RESOLV_CONF"
            route_up
            When run wait_for_network_reload_settled "10.0.0.1" 1
            The status should be failure
            The stdout should include "Timed out after 1 seconds"
        End

        It 'should time out when the upstream never becomes routable'
            echo "nameserver 169.254.10.10" > "$RESOLV_CONF"
            route_down
            When run wait_for_network_reload_settled "10.0.0.1" 1
            The status should be failure
            The stdout should include "Timed out after 1 seconds"
        End
    End

    Describe 'export_resource_metrics'
        setup() {
            Include "./parts/linux/cloud-init/artifacts/localdns.sh"
            TEST_DIR="/tmp/localdnstest"
            LOCALDNS_SCRIPT_PATH="${TEST_DIR}/opt/azure/containers/localdns"
            mkdir -p "$LOCALDNS_SCRIPT_PATH"

            # Create fake cgroup v2 directory with controllable values
            LOCALDNS_CGROUP_DIR="${TEST_DIR}/sys/fs/cgroup/localdns.slice/localdns.service"
            mkdir -p "$LOCALDNS_CGROUP_DIR"
            printf "usage_usec 1500000\nuser_usec 1000000\nsystem_usec 500000\n" > "$LOCALDNS_CGROUP_DIR/cpu.stat"
            printf "8388608" > "$LOCALDNS_CGROUP_DIR/memory.current"
        }
        cleanup() {
            rm -rf "/tmp/localdnstest"
        }
        BeforeEach 'setup'
        AfterEach 'cleanup'

        It 'should write active status when COREDNS_PID is alive'
            COREDNS_PID=$$
            When run export_resource_metrics
            The status should be success
            The file "${LOCALDNS_SCRIPT_PATH}/resources.prom" should be exist
            The contents of file "${LOCALDNS_SCRIPT_PATH}/resources.prom" should include 'localdns_service_status{status="active"} 1'
            The contents of file "${LOCALDNS_SCRIPT_PATH}/resources.prom" should include 'localdns_cpu_usage_seconds_total 1.500000000'
            The contents of file "${LOCALDNS_SCRIPT_PATH}/resources.prom" should include 'localdns_memory_usage_bytes 8388608'
        End

        It 'should write inactive status when COREDNS_PID is empty'
            COREDNS_PID=""
            When run export_resource_metrics
            The status should be success
            The file "${LOCALDNS_SCRIPT_PATH}/resources.prom" should be exist
            The contents of file "${LOCALDNS_SCRIPT_PATH}/resources.prom" should include 'localdns_service_status{status="inactive"} 0'
        End

        It 'should default to zero when cgroup files are missing'
            rm -rf "$LOCALDNS_CGROUP_DIR"
            COREDNS_PID=$$
            When run export_resource_metrics
            The status should be success
            The file "${LOCALDNS_SCRIPT_PATH}/resources.prom" should be exist
            The contents of file "${LOCALDNS_SCRIPT_PATH}/resources.prom" should include 'localdns_cpu_usage_seconds_total 0.000000000'
            The contents of file "${LOCALDNS_SCRIPT_PATH}/resources.prom" should include 'localdns_memory_usage_bytes 0'
        End
    End

# This section tests - annotate_node_with_hosts_plugin_status
# This function is defined in parts/linux/cloud-init/artifacts/localdns.sh file.
#------------------------------------------------------------------------------------------------------------------------------------
    Describe 'annotate_node_with_hosts_plugin_status'
        setup() {
            Include "./parts/linux/cloud-init/artifacts/localdns.sh"
            TEST_DIR="/tmp/localdnstest-$$"
            KUBECONFIG="${TEST_DIR}/var/lib/kubelet/kubeconfig"
            UPDATED_LOCALDNS_CORE_FILE="${TEST_DIR}/opt/azure/containers/localdns/updated.localdns.corefile"
            LOCALDNS_HOSTS_FILE="${TEST_DIR}/etc/localdns/hosts"
            LOCALDNS_HOSTS_PLUGIN_ANNOTATION_MARKER="${TEST_DIR}/opt/azure/containers/localdns-hosts-plugin-annotation.present"

            # Create test directories
            mkdir -p "$(dirname "$KUBECONFIG")"
            mkdir -p "$(dirname "$UPDATED_LOCALDNS_CORE_FILE")"
            mkdir -p "$(dirname "$LOCALDNS_HOSTS_FILE")"
            mkdir -p "$(dirname "$LOCALDNS_HOSTS_PLUGIN_ANNOTATION_MARKER")"

            # Mock hostname command
            hostname() {
                echo "TestNode123"
            }
        }
        cleanup() {
            rm -rf "$TEST_DIR"
            # Clean up mock kubectl symlink to prevent state leaking across specs
            rm -f /opt/bin/kubectl
            # Remove /opt/bin if it's empty and we created it
            if [ -d /opt/bin ] && [ -z "$(ls -A /opt/bin 2>/dev/null)" ]; then
                rmdir /opt/bin 2>/dev/null || true
            fi
        }
        BeforeEach 'setup'
        AfterEach 'cleanup'

        #------------------------- annotate_node_with_hosts_plugin_status ----------------------------------------------
        It 'should skip annotation if corefile does not exist'
            rm -f "$UPDATED_LOCALDNS_CORE_FILE"
            When run annotate_node_with_hosts_plugin_status
            The status should be success
            The stdout should include "Localdns corefile not found"
            The stdout should include "skipping annotation."
        End

        It 'should attempt to remove annotation if corefile does not contain hosts plugin block'
            # Create corefile without hosts plugin
            cat > "$UPDATED_LOCALDNS_CORE_FILE" <<'EOF'
.:53 {
    forward . 168.63.129.16
}
EOF
            When run annotate_node_with_hosts_plugin_status
            The status should be success
            The stdout should include "Localdns corefile does not contain hosts plugin block."
        End

        It 'should skip annotation if hosts file does not exist'
            # Create corefile with hosts plugin
            cat > "$UPDATED_LOCALDNS_CORE_FILE" <<'EOF'
.:53 {
    hosts /etc/localdns/hosts {
        fallthrough
    }
    forward . 168.63.129.16
}
EOF
            rm -f "$LOCALDNS_HOSTS_FILE"
            When run annotate_node_with_hosts_plugin_status
            The status should be success
            The stdout should include "Corefile has hosts plugin block but hosts file is missing or empty, skipping annotation."
        End

        It 'should skip annotation if hosts file has no IP mappings'
            # Create corefile with hosts plugin
            cat > "$UPDATED_LOCALDNS_CORE_FILE" <<'EOF'
.:53 {
    hosts /etc/localdns/hosts {
        fallthrough
    }
    forward . 168.63.129.16
}
EOF
            # Create empty hosts file
            cat > "$LOCALDNS_HOSTS_FILE" <<'EOF'
# Empty hosts file
EOF
            When run annotate_node_with_hosts_plugin_status
            The status should be success
            The stdout should include "Corefile has hosts plugin block but hosts file is missing or empty, skipping annotation."
        End

        It 'should skip annotation if kubectl binary is not found'
            # Create valid corefile and hosts file
            cat > "$UPDATED_LOCALDNS_CORE_FILE" <<'EOF'
.:53 {
    hosts /etc/localdns/hosts {
        fallthrough
    }
    forward . 168.63.129.16
}
EOF
            cat > "$LOCALDNS_HOSTS_FILE" <<'EOF'
10.0.0.1 mcr.microsoft.com
10.0.0.2 packages.aks.azure.com
EOF

            command() {
                if [[ "$1" == "-v" && "$2" == "/opt/bin/kubectl" ]]; then
                    return 1
                fi
            }
            When run annotate_node_with_hosts_plugin_status
            The status should be success
            The stdout should include "kubectl binary not found at /opt/bin/kubectl, skipping annotation."
        End

        It 'should timeout and skip annotation if kubeconfig does not exist after waiting'
            # Create valid corefile and hosts file
            cat > "$UPDATED_LOCALDNS_CORE_FILE" <<'EOF'
.:53 {
    hosts /etc/localdns/hosts {
        fallthrough
    }
    forward . 168.63.129.16
}
EOF
            cat > "$LOCALDNS_HOSTS_FILE" <<'EOF'
10.0.0.1 mcr.microsoft.com
EOF

            # Create mock kubectl binary that is executable
            mkdir -p /opt/bin
            cat > /opt/bin/kubectl <<'KUBECTL_EOF'
#!/bin/bash
echo "mock kubectl"
KUBECTL_EOF
            chmod +x /opt/bin/kubectl

            rm -f "$KUBECONFIG"
            # Use short timeout for testing (2 attempts = 6 seconds)
            KUBECONFIG_WAIT_ATTEMPTS=2
            When run annotate_node_with_hosts_plugin_status
            The status should be success
            The stdout should include "Waiting for TLS bootstrapping to complete"
            The stdout should include "Timeout waiting for kubeconfig"
        End

        It 'should set annotation successfully when using corefile with hosts plugin'
            # Create valid corefile and hosts file
            cat > "$UPDATED_LOCALDNS_CORE_FILE" <<'EOF'
.:53 {
    hosts /etc/localdns/hosts {
        fallthrough
    }
    forward . 168.63.129.16
}
EOF
            cat > "$LOCALDNS_HOSTS_FILE" <<'EOF'
# AKS critical FQDN addresses
10.0.0.1 mcr.microsoft.com
10.0.0.2 packages.aks.azure.com
10.0.0.3 management.azure.com
EOF
            touch "$KUBECONFIG"

            # Create mock kubectl in /opt/bin (must exist in container filesystem)
            # First verify we can write to /opt
            if [ ! -d /opt ]; then
                Skip "Cannot create /opt/bin/kubectl - /opt directory does not exist or is not writable"
            fi

            mkdir -p /opt/bin || Skip "Cannot create /opt/bin directory"

            cat > /opt/bin/kubectl <<'KUBECTL_EOF'
#!/bin/bash
if [[ "$1" == "--kubeconfig" && "$3" == "get" && "$4" == "node" ]]; then
    exit 0
elif [[ "$1" == "--kubeconfig" && "$3" == "annotate" && "$4" == "--overwrite" && "$5" == "node" ]]; then
    echo "node/testnode123 annotated"
    exit 0
fi
exit 1
KUBECTL_EOF
            chmod +x /opt/bin/kubectl || Skip "Cannot make /opt/bin/kubectl executable"

            # Verify the mock was created
            [ -x /opt/bin/kubectl ] || Skip "Mock kubectl was not created successfully"

            When call annotate_node_with_hosts_plugin_status
            The status should be success
            The stdout should include "Localdns is using hosts plugin and hosts file has 3 entries."
            The stdout should include "Setting annotation to indicate hosts plugin is in use for node testnode123."
            The stdout should include "Successfully set hosts plugin annotation."
            The path "$LOCALDNS_HOSTS_PLUGIN_ANNOTATION_MARKER" should be file
        End

        It 'should count entries with digit-starting hostnames correctly'
            cat > "$UPDATED_LOCALDNS_CORE_FILE" <<'EOF'
.:53 {
    hosts /etc/localdns/hosts {
        fallthrough
    }
    forward . 168.63.129.16
}
EOF
            cat > "$LOCALDNS_HOSTS_FILE" <<'EOF'
# AKS critical FQDN addresses
10.0.0.1 1password.com
10.0.0.2 mcr.microsoft.com
2001:db8::1 3scale.example.com
EOF
            # No kubectl available — function will count entries then skip at kubectl check
            rm -f /opt/bin/kubectl 2>/dev/null || true
            When run annotate_node_with_hosts_plugin_status
            The status should be success
            The stdout should include "hosts file has 3 entries"
            The stdout should include "kubectl binary not found"
        End

        It 'should handle kubectl annotation failure gracefully (non-fatal)'
            # Create valid corefile and hosts file
            cat > "$UPDATED_LOCALDNS_CORE_FILE" <<'EOF'
.:53 {
    hosts /etc/localdns/hosts {
        fallthrough
    }
    forward . 168.63.129.16
}
EOF
            cat > "$LOCALDNS_HOSTS_FILE" <<'EOF'
10.0.0.1 mcr.microsoft.com
EOF
            touch "$KUBECONFIG"

            # Create mock kubectl binary that fails annotation
            mkdir -p /opt/bin
            cat > /opt/bin/kubectl <<'KUBECTL_EOF'
#!/bin/bash
if [[ "$1" == "--kubeconfig" && "$3" == "get" && "$4" == "node" ]]; then
    exit 0
elif [[ "$1" == "--kubeconfig" && "$3" == "annotate" ]]; then
    echo "Error: failed to annotate node" >&2
    exit 1
fi
exit 1
KUBECTL_EOF
            chmod +x /opt/bin/kubectl

            When call annotate_node_with_hosts_plugin_status
            The status should be success
            The stdout should include "Setting annotation to indicate hosts plugin is in use for node testnode123."
            The stdout should include "Warning: Failed to set hosts plugin annotation (this is non-fatal)."
            The stderr should include "Error: failed to annotate node"
            The path "$LOCALDNS_HOSTS_PLUGIN_ANNOTATION_MARKER" should not be exist
        End

        It 'should convert hostname to lowercase for node name'
            # Create valid corefile and hosts file
            cat > "$UPDATED_LOCALDNS_CORE_FILE" <<'EOF'
.:53 {
    hosts /etc/localdns/hosts {
        fallthrough
    }
    forward . 168.63.129.16
}
EOF
            cat > "$LOCALDNS_HOSTS_FILE" <<'EOF'
10.0.0.1 mcr.microsoft.com
EOF
            touch "$KUBECONFIG"

            # Create mock kubectl binary that verifies lowercase node name
            mkdir -p /opt/bin
            cat > /opt/bin/kubectl <<'KUBECTL_EOF'
#!/bin/bash
if [[ "$1" == "--kubeconfig" && "$3" == "get" && "$4" == "node" ]]; then
    exit 0
elif [[ "$1" == "--kubeconfig" && "$3" == "annotate" && "$4" == "--overwrite" && "$5" == "node" && "$6" == "testnode123" ]]; then
    echo "node/testnode123 annotated (lowercase verified)"
    exit 0
else
    echo "Error: Expected lowercase node name 'testnode123' but got '$6'" >&2
    exit 1
fi
KUBECTL_EOF
            chmod +x /opt/bin/kubectl

            When call annotate_node_with_hosts_plugin_status
            The status should be success
            The stdout should include "Successfully set hosts plugin annotation."
        End

        It 'should wait for node to be registered before annotating'
            # Create valid corefile and hosts file
            cat > "$UPDATED_LOCALDNS_CORE_FILE" <<'EOF'
.:53 {
    hosts /etc/localdns/hosts {
        fallthrough
    }
    forward . 168.63.129.16
}
EOF
            cat > "$LOCALDNS_HOSTS_FILE" <<'EOF'
10.0.0.1 mcr.microsoft.com
EOF
            touch "$KUBECONFIG"

            # Create mock kubectl binary that simulates node not registered initially
            # Create a counter file to track attempts
            ATTEMPT_FILE="${TEST_DIR}/attempt_count"
            echo "0" > "$ATTEMPT_FILE"

            mkdir -p /opt/bin
            cat > /opt/bin/kubectl <<KUBECTL_EOF
#!/bin/bash
ATTEMPT_FILE="${ATTEMPT_FILE}"
count=\$(cat "\$ATTEMPT_FILE")
count=\$((count + 1))
echo "\$count" > "\$ATTEMPT_FILE"

# Simulate node not ready for first 2 attempts
if [[ "\$1" == "--kubeconfig" && "\$3" == "get" && "\$4" == "node" && \$count -le 2 ]]; then
    echo "Error from server (NotFound): nodes \"testnode123\" not found" >&2
    exit 1
elif [[ "\$1" == "--kubeconfig" && "\$3" == "get" && "\$4" == "node" ]]; then
    # Node is now registered
    exit 0
elif [[ "\$1" == "--kubeconfig" && "\$3" == "annotate" ]]; then
    echo "node/testnode123 annotated"
    exit 0
fi
exit 1
KUBECTL_EOF
            chmod +x /opt/bin/kubectl

            # Use short timeout for testing
            NODE_REGISTRATION_WAIT_ATTEMPTS=5

            When call annotate_node_with_hosts_plugin_status
            The status should be success
            The stdout should include "Waiting for node testnode123 to be registered in the cluster"
            The stdout should include "Node testnode123 is registered in the cluster"
            The stdout should include "Successfully set hosts plugin annotation"
        End

        It 'should remove stale annotation on rollback when corefile has no hosts plugin block'
            # Create corefile WITHOUT hosts plugin block (simulates rollback to BASE corefile)
            cat > "$UPDATED_LOCALDNS_CORE_FILE" <<'EOF'
.:53 {
    forward . 168.63.129.16
}
EOF
            touch "$KUBECONFIG"
            # Simulate prior annotation by creating marker
            touch "$LOCALDNS_HOSTS_PLUGIN_ANNOTATION_MARKER"

            if [ ! -d /opt ]; then
                Skip "Cannot create /opt/bin/kubectl - /opt directory does not exist or is not writable"
            fi

            # Create mock kubectl binary that verifies the annotation removal (- suffix)
            mkdir -p /opt/bin || Skip "Cannot create /opt/bin directory"
            cat > /opt/bin/kubectl <<'KUBECTL_EOF'
#!/bin/bash
if [[ "$1" == "--kubeconfig" && "$3" == "get" && "$4" == "node" ]]; then
    exit 0
elif [[ "$1" == "--kubeconfig" && "$3" == "annotate" && "$4" == "--overwrite" && "$5" == "node" ]]; then
    # Verify the annotation key ends with - (removal)
    if [[ "$7" == "kubernetes.azure.com/localdns-hosts-plugin-" ]]; then
        echo "node/testnode123 annotated"
        exit 0
    else
        echo "Error: Expected annotation removal key ending with -, got: $7" >&2
        exit 1
    fi
fi
exit 1
KUBECTL_EOF
            chmod +x /opt/bin/kubectl

            When call annotate_node_with_hosts_plugin_status
            The status should be success
            The stdout should include "Localdns corefile does not contain hosts plugin block."
            The stdout should include "Removing hosts plugin annotation for node testnode123 (hosts plugin not active)."
            The stdout should include "Successfully removed hosts plugin annotation."
            The path "$LOCALDNS_HOSTS_PLUGIN_ANNOTATION_MARKER" should not be exist
        End

        It 'should handle annotation removal failure gracefully (non-fatal)'
            # Create corefile WITHOUT hosts plugin block (rollback scenario)
            cat > "$UPDATED_LOCALDNS_CORE_FILE" <<'EOF'
.:53 {
    forward . 168.63.129.16
}
EOF
            touch "$KUBECONFIG"
            # Simulate prior annotation by creating marker
            touch "$LOCALDNS_HOSTS_PLUGIN_ANNOTATION_MARKER"

            if [ ! -d /opt ]; then
                Skip "Cannot create /opt/bin/kubectl - /opt directory does not exist or is not writable"
            fi

            # Create mock kubectl binary that fails the removal
            mkdir -p /opt/bin || Skip "Cannot create /opt/bin directory"
            cat > /opt/bin/kubectl <<'KUBECTL_EOF'
#!/bin/bash
if [[ "$1" == "--kubeconfig" && "$3" == "get" && "$4" == "node" ]]; then
    exit 0
elif [[ "$1" == "--kubeconfig" && "$3" == "annotate" ]]; then
    echo "Error: failed to remove annotation" >&2
    exit 1
fi
exit 1
KUBECTL_EOF
            chmod +x /opt/bin/kubectl

            When call annotate_node_with_hosts_plugin_status
            The status should be success
            The stdout should include "Removing hosts plugin annotation for node testnode123 (hosts plugin not active)."
            The stdout should include "Warning: Failed to remove hosts plugin annotation (this is non-fatal, annotation may not have existed)."
            The stderr should include "Error: failed to remove annotation"
            # Marker should be kept so the next restart retries removal
            The path "$LOCALDNS_HOSTS_PLUGIN_ANNOTATION_MARKER" should be file
        End

        It 'should timeout and skip annotation if node never registers'
            # Create valid corefile and hosts file
            cat > "$UPDATED_LOCALDNS_CORE_FILE" <<'EOF'
.:53 {
    hosts /etc/localdns/hosts {
        fallthrough
    }
    forward . 168.63.129.16
}
EOF
            cat > "$LOCALDNS_HOSTS_FILE" <<'EOF'
10.0.0.1 mcr.microsoft.com
EOF
            touch "$KUBECONFIG"

            # Create mock kubectl that always fails to find node
            mkdir -p /opt/bin
            cat > /opt/bin/kubectl <<'KUBECTL_EOF'
#!/bin/bash
if [[ "$1" == "--kubeconfig" && "$3" == "get" && "$4" == "node" ]]; then
    echo "Error from server (NotFound): nodes \"testnode123\" not found" >&2
    exit 1
fi
exit 1
KUBECTL_EOF
            chmod +x /opt/bin/kubectl

            # Use very short timeout for testing
            NODE_REGISTRATION_WAIT_ATTEMPTS=2

            When call annotate_node_with_hosts_plugin_status
            The status should be success
            The stdout should include "Waiting for node registration"
            The stdout should include "Timeout waiting for node testnode123 to be registered"
        End
    End

# This section tests cleanup_iptables_and_dns and the "cleanup" mode contract
# invoked by localdns.service ExecStopPost. The key guarantees under test:
#   1. DNS restoration (drop-in removal + network reload) still runs even when
#      iptables rule deletion fails (no early return).
#   2. cleanup_iptables_and_dns reports overall failure when any step fails.
#   3. "cleanup" mode exits 0 whether cleanup succeeds or fails, so a cleanup
#      error cannot wedge systemd recovery.
#------------------------------------------------------------------------------------------------------------------------------------
    Describe 'cleanup_iptables_and_dns'
        setup() {
            Include "./parts/linux/cloud-init/artifacts/localdns.sh"

            TEST_DIR="$(mktemp -d)"
            DEFAULT_ROUTE_INTERFACE="eth0"
            NETWORK_DROPIN_DIR="${TEST_DIR}/run/systemd/network/eth0.network.d"
            NETWORK_DROPIN_FILE="${NETWORK_DROPIN_DIR}/70-localdns.conf"
            mkdir -p "${NETWORK_DROPIN_DIR}"
            cat > "${NETWORK_DROPIN_FILE}" <<'EOF'
[Network]
DNS=169.254.10.10
EOF
            # No localdns iptables rules by default (empty listing).
            iptables() { return 0; }
            # networkctl reload succeeds by default.
            NETWORKCTL_RELOAD_CMD="networkctl_reload_mock"
            networkctl_reload_mock() { return 0; }
        }

        cleanup_dirs() {
            rm -rf "$TEST_DIR"
        }

        BeforeEach 'setup'
        AfterEach 'cleanup_dirs'

        It 'removes the DNS drop-in and reloads network on success'
            When call cleanup_iptables_and_dns
            The status should be success
            The stdout should include "Successfully removed network drop-in file."
            The stdout should include "Reloading network configuration succeeded."
            The path "$NETWORK_DROPIN_FILE" should not be exist
        End

        It 'leaves the keep-DHCP drop-in in place so the reload keeps the lease'
            LOCALDNS_KEEP_DHCP_DROPIN_ROOT="${TEST_DIR}/etc/systemd/network"
            keep_dhcp_dropin="${LOCALDNS_KEEP_DHCP_DROPIN_ROOT}/eth0.network.d/60-localdns-keep-dhcp.conf"
            mkdir -p "${keep_dhcp_dropin%/*}"
            printf '[Network]\nKeepConfiguration=dhcp\n' > "${keep_dhcp_dropin}"
            When call cleanup_iptables_and_dns
            The status should be success
            The stdout should include "Successfully removed network drop-in file."
            The path "$NETWORK_DROPIN_FILE" should not be exist
            The path "${keep_dhcp_dropin}" should be exist
        End

        It 'removes existing localdns iptables rules and reports success'
            # Simulate existing localdns rules whose deletion succeeds. The
            # listing output must contain the "localdns: skip conntrack" comment
            # so the script's grep keeps it; the rule number is the first field.
            iptables() {
                case "$*" in
                    *"-D "*) return 0 ;;   # deletion succeeds
                    *"-L "*) echo "1    RETURN  all  --  0.0.0.0/0  0.0.0.0/0  /* localdns: skip conntrack */" ;;
                    *) return 0 ;;
                esac
            }
            When call cleanup_iptables_and_dns
            The status should be success
            The stdout should include "Successfully removed existing localdns iptables rule"
            The stdout should include "Successfully removed network drop-in file."
            The stdout should include "Reloading network configuration succeeded."
            The path "$NETWORK_DROPIN_FILE" should not be exist
        End

        It 'still removes the DNS drop-in and reloads when iptables deletion fails'
            # Simulate existing localdns rules whose deletion fails. The listing
            # output must contain the "localdns: skip conntrack" comment so the
            # script's grep keeps it; the rule number is the first field.
            iptables() {
                case "$*" in
                    *"-D "*) return 1 ;;   # deletion always fails
                    *"-L "*) echo "1    RETURN  all  --  0.0.0.0/0  0.0.0.0/0  /* localdns: skip conntrack */" ;;
                    *) return 0 ;;
                esac
            }
            When call cleanup_iptables_and_dns
            # Overall status is failure because iptables cleanup failed...
            The status should be failure
            # ...but DNS restoration still ran.
            The stdout should include "Failed to remove existing localdns iptables rule"
            The stdout should include "Successfully removed network drop-in file."
            The stdout should include "Reloading network configuration succeeded."
            The path "$NETWORK_DROPIN_FILE" should not be exist
        End

        It 'reports failure when network reload fails'
            networkctl_reload_mock() { return 1; }
            When call cleanup_iptables_and_dns
            The status should be failure
            The stdout should include "Failed to reload network after removing the DNS configuration."
        End

        It 'cleanup mode exits 0 when cleanup succeeds'
            cleanup_iptables_and_dns() { return 0; }
            When run localdns_cleanup_mode
            The status should be success
        End

        It 'cleanup mode exits 0 even when cleanup fails'
            cleanup_iptables_and_dns() { return 1; }
            When run localdns_cleanup_mode
            The status should be success
            The stdout should include "LocalDNS cleanup failed: network drop-in may not have been removed"
        End
    End
End


    Describe 'livepatched corefile source selection'
        setup() {
            Include "./parts/linux/cloud-init/artifacts/localdns.sh"
            TEST_DIR="/tmp/localdns-livepatched-test"
            LOCALDNS_SCRIPT_PATH="${TEST_DIR}/opt/azure/containers/localdns"
            LOCALDNS_CORE_FILE="${LOCALDNS_SCRIPT_PATH}/localdns.corefile"
            LIVEPATCHED_LOCALDNS_CORE_FILE="${LOCALDNS_SCRIPT_PATH}/livepatched.localdns.corefile"
            UPDATED_LOCALDNS_CORE_FILE="${LOCALDNS_SCRIPT_PATH}/updated.localdns.corefile"
            RESOLV_CONF="${TEST_DIR}/run/systemd/resolve/resolv.conf"
            LOCALDNS_VNET_DNS_FORWARD_SERVERS_FILE="${TEST_DIR}/run/localdns/vnet-dns-forward-servers"
            mkdir -p "${LOCALDNS_SCRIPT_PATH}" "$(dirname "${RESOLV_CONF}")"
            echo 'nameserver 10.0.0.1' > "${RESOLV_CONF}"
        }
        cleanup() {
            rm -rf "${TEST_DIR}"
        }
        BeforeEach 'setup'
        AfterEach 'cleanup'

        It 'uses the livepatched Corefile when present'
            printf '.:53 {
    forward . 9.9.9.9
}
' > "${LOCALDNS_CORE_FILE}"
            printf '.:53 {
    forward . 168.63.129.16
}
' > "${LIVEPATCHED_LOCALDNS_CORE_FILE}"
            When run replace_azurednsip_in_corefile
            The status should be success
            The output should include 'Successfully updated'
            The contents of file "${UPDATED_LOCALDNS_CORE_FILE}" should include '10.0.0.1'
            The contents of file "${UPDATED_LOCALDNS_CORE_FILE}" should not include '9.9.9.9'
        End

        It 'falls back to the generated Corefile when no livepatched Corefile exists'
            printf '.:53 {
    forward . 168.63.129.16
}
' > "${LOCALDNS_CORE_FILE}"
            When run replace_azurednsip_in_corefile
            The status should be success
            The output should include 'Successfully updated'
            The contents of file "${UPDATED_LOCALDNS_CORE_FILE}" should include '10.0.0.1'
        End
    End
