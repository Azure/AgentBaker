#!/bin/bash

# PIS nodes skip basePrep. Per-cluster files must be written from provisioning CustomData in
# nodePrep and must not be captured in the image.

Describe 'cse_main.sh PIS-safe configuration'
    CSE_MAIN="./parts/linux/cloud-init/artifacts/cse_main.sh"

    phase_body() {
        awk -v name="${1}" '
            $0 ~ "^function " name "[[:space:]]*[{]" { inside = 1 }
            inside { print }
            inside && /^}/ { exit }
        ' "${CSE_MAIN}"
    }

    code_lines() {
        grep -v '^[[:space:]]*#'
    }

    phase_count() {
        phase_body "${1}" | code_lines | grep -c -- "${2}" || true
    }

    script_count() {
        code_lines < "${CSE_MAIN}" | grep -c -- "${1}" || true
    }

    node_prep_event_calls() {
        phase_body "nodePrep" | code_lines |
            sed -n 's/^[[:space:]]*logs_to_events "[^"]*" \([A-Za-z_][A-Za-z0-9_]*\).*/\1/p'
    }

    dispatch_calls() {
        awk '
            $0 == "if [ ! -f /opt/azure/containers/base_prep.complete ]; then" { inside = 1 }
            inside { print }
        ' "${CSE_MAIN}" |
            code_lines |
            grep -E '^if .*base_prep.complete|^[[:space:]]*(basePrep|nodePrep)$|^if .*PRE_PROVISION_ONLY'
    }

    chrony_dispatch_calls() {
        awk '
            /AKS.CSE.configureNodeTimeSync/ { inside = 1 }
            inside { print }
        ' "${CSE_MAIN}" |
            code_lines |
            grep -E 'AKS.CSE.configureNodeTimeSync|^if .*base_prep.complete|^[[:space:]]*(basePrep|nodePrep)$|^if .*PRE_PROVISION_ONLY'
    }

    Describe 'cloud provider config and cluster CA'
        It 'does not write per-cluster files in basePrep'
            base_prep_counts() {
                phase_count "basePrep" "configureAzureJson"
                phase_count "basePrep" "ensureKubeCACert"
            }
            When call base_prep_counts
            The line 1 of output should equal "0"
            The line 2 of output should equal "0"
        End

        It 'writes each per-cluster file exactly once in nodePrep'
            node_prep_counts() {
                phase_count "nodePrep" "configureAzureJson"
                phase_count "nodePrep" "ensureKubeCACert"
            }
            When call node_prep_counts
            The line 1 of output should equal "1"
            The line 2 of output should equal "1"
        End

        It 'has no duplicate writer elsewhere in the script'
            writer_totals() {
                script_count "configureAzureJson"
                script_count "ensureKubeCACert"
            }
            When call writer_totals
            The line 1 of output should equal "1"
            The line 2 of output should equal "1"
        End

        It 'applies live SSH policy before writing azure.json and ca.crt'
            When call node_prep_event_calls
            The line 1 of output should equal "disableSSHPubkeyAuth"
            The line 2 of output should equal "configureAzureJson"
            The line 3 of output should equal "ensureKubeCACert"
        End

        It 'writes azure.json before secure TLS bootstrap consumes it'
            node_prep_order() {
                phase_body "nodePrep" | code_lines | grep -n -E 'configureAzureJson|configureAndEnableSecureTLSBootstrapping'
            }
            When call node_prep_order
            The line 1 of output should include "configureAzureJson"
            The line 2 of output should include "configureAndEnableSecureTLSBootstrapping"
        End

        It 'writes ca.crt before the API server check consumes it'
            node_prep_order() {
                phase_body "nodePrep" | code_lines | grep -n -E 'ensureKubeCACert|cacert /etc/kubernetes/certs/ca.crt'
            }
            When call node_prep_order
            The line 1 of output should include "ensureKubeCACert"
            The line 2 of output should include "cacert /etc/kubernetes/certs/ca.crt"
        End

        It 'writes azure.json before kubelet starts'
            node_prep_order() {
                phase_body "nodePrep" | code_lines | grep -n -E 'configureAzureJson|ensureKubelet$'
            }
            When call node_prep_order
            The line 1 of output should include "configureAzureJson"
            The line 2 of output should include "ensureKubelet"
        End
    End

    Describe 'experimental node settings'
        It 'applies live MGLRU and MTU settings during nodePrep before kubelet configuration'
            experimental_order() {
                phase_body nodePrep | code_lines |
                    sed -n 's/.*AKS.CSE.\(configureMGLRU\|configurePrimaryNicMTU\|configureK8s\)".*/\1/p'
            }
            When call experimental_order
            The output should equal "configureMGLRU
configurePrimaryNicMTU
configureK8s"
        End

        It 'does not bake requested MGLRU or MTU settings into cached images'
            experimental_base_prep() {
                phase_count basePrep configureMGLRU
                phase_count basePrep configurePrimaryNicMTU
            }
            When call experimental_base_prep
            The output should equal "0
0"
        End
    End

    Describe 'GPU driver cleanup'
        It 'cleans up only in basePrep, before customer customization'
            cleanup_counts() {
                phase_count "basePrep" "AKS.CSE.cleanUpGPUDrivers"
                phase_count "nodePrep" "AKS.CSE.cleanUpGPUDrivers"
                script_count "AKS.CSE.cleanUpGPUDrivers"
            }
            When call cleanup_counts
            The line 1 of output should equal "1"
            The line 2 of output should equal "0"
            The line 3 of output should equal "1"
        End
    End

    It 'does not apply SSH access policy during image preparation'
        When call phase_count basePrep disableSSH
        The output should equal "0"
    End

    Describe 'SSH access'
        prepare_node_prep() {
            NODE_PREP_SCRIPT=$(mktemp)
            phase_body nodePrep > "$NODE_PREP_SCRIPT"
        }
        cleanup_node_prep() { rm -f "$NODE_PREP_SCRIPT"; }
        BeforeEach prepare_node_prep
        AfterEach cleanup_node_prep

        disableSSH() { echo disabled; }
        disableSSHPubkeyAuth() { echo entra; }
        logs_to_events() {
            [ "$2" != configureAzureJson ] || exit 0
            shift
            "$@"
        }
        run_node_prep() {
            . "$NODE_PREP_SCRIPT"
            nodePrep
        }

        Parameters
            true false disabled
            true true disabled
            false true entra
            false false ''
        End
        It "applies live SSH policy in nodePrep for disabled=$1 and entra=$2"
            DISABLE_SSH="$1"
            DISABLE_PUBKEY_AUTH="$2"
            When run run_node_prep
            The status should be success
            The output should equal "$3"
        End
    End

    Describe 'NVIDIA GPU driver mode'
        It 'configures managed GPU mode once in nodePrep and never in basePrep'
            mode_writer_counts() {
                phase_count "basePrep" "configureManagedGPUExperience"
                phase_count "nodePrep" "configureManagedGPUExperience"
                script_count "configureManagedGPUExperience"
                script_count "configureNvidiaGPUDriverMode"
            }
            When call mode_writer_counts
            The line 1 of output should equal "0"
            The line 2 of output should equal "1"
            The line 3 of output should equal "1"
            The line 4 of output should equal "0"
        End

        It 'configures the mode after eligibility is resolved and before kubelet startup'
            mode_writer_order() {
                phase_body "nodePrep" | code_lines |
                    grep -E 'skip_nvidia_driver_install=|ENABLE_MANAGED_GPU_EXPERIENCE_DRA=|AKS.CSE.configureManagedGPUExperience|AKS.CSE.ensureKubelet'
            }
            When call mode_writer_order
            The line 1 of output should include 'skip_nvidia_driver_install='
            The line 2 of output should include 'ENABLE_MANAGED_GPU_EXPERIENCE_DRA='
            The line 3 of output should include 'AKS.CSE.configureManagedGPUExperience'
            The line 4 of output should include 'AKS.CSE.ensureKubelet'
        End

        It 'fails provisioning when the mode cannot be reconciled'
            mode_writer_call() {
                phase_body "nodePrep" | code_lines | grep 'AKS.CSE.configureManagedGPUExperience'
            }
            When call mode_writer_call
            The output should include 'configureManagedGPUExperience || exit $ERR_ENABLE_MANAGED_GPU_EXPERIENCE'
        End

        Describe 'ineligible nodes'
            Parameters
                false false
                true true
            End

            It "skips managed GPU configuration for GPU_NODE=$1 and skip_nvidia_driver_install=$2"
                GPU_NODE=$1
                skip_nvidia_driver_install=$2
                logs_to_events() { echo "$1"; }
                run_gpu_configuration() {
                    # The existing GPU guard must skip both hardware setup and
                    # managed-mode reconciliation on ineligible nodes.
                    eval "$(phase_body nodePrep | awk '
                        /# Install and configure GPU drivers if this is a GPU node/ { inside = 1 }
                        /# Install and configure AMD AMA/ { exit }
                        inside { print }
                    ')"
                }

                When call run_gpu_configuration

                The status should be success
                The output should equal ''
            End
        End
    End

    Describe 'artifact streaming'
        streaming_call='AKS.CSE.ensureContainerd.ensureArtifactStreaming'

        It 'activates ACL streaming only in nodePrep so PIS images keep sysexts masked'
            streaming_gates() {
                phase_count "basePrep" "${streaming_call}"
                phase_count "nodePrep" "${streaming_call}"
                script_count "${streaming_call}"
                phase_body "basePrep" | code_lines | grep -B1 -- "${streaming_call}" | head -1
                phase_body "nodePrep" | code_lines | grep -B1 -- "${streaming_call}" | head -1
            }
            When call streaming_gates
            The line 1 of output should equal "1"
            The line 2 of output should equal "1"
            The line 3 of output should equal "2"
            The line 4 of output should equal '    if [ "${ARTIFACT_STREAMING_ENABLED}" = "true" ] && ! isACL "$OS" "$OS_VARIANT"; then'
            The line 5 of output should equal '    if [ "${ARTIFACT_STREAMING_ENABLED}" = "true" ] && isACL "$OS" "$OS_VARIANT"; then'
        End

        It 'activates ACL streaming before kubelet startup'
            streaming_order() {
                phase_body "nodePrep" | code_lines | grep -E "${streaming_call}|AKS.CSE.ensureKubelet\""
            }
            When call streaming_order
            The line 1 of output should include "${streaming_call}"
            The line 2 of output should include 'AKS.CSE.ensureKubelet'
            The lines of output should equal 2
        End

        It 'fails provisioning when ACL streaming cannot be activated'
            streaming_call_line() {
                phase_body "nodePrep" | code_lines | grep -- "${streaming_call}"
            }
            When call streaming_call_line
            The output should include 'ensureArtifactStreaming || exit $ERR_ARTIFACT_STREAMING_INSTALL'
        End
    End

    Describe 'stage gate'
        It 'configures Chrony before either provisioning stage'
            When call chrony_dispatch_calls
            The line 1 of output should include 'AKS.CSE.configureNodeTimeSync'
            The line 2 of output should equal 'if [ ! -f /opt/azure/containers/base_prep.complete ]; then'
            The line 3 of output should equal '    basePrep'
            The line 4 of output should equal 'if [ "${PRE_PROVISION_ONLY}" != "true" ]; then'
            The line 5 of output should equal '    nodePrep'
            The lines of output should equal 5
        End

        It 'skips basePrep for cached images and nodePrep for image creation'
            When call dispatch_calls
            The line 1 of output should equal 'if [ ! -f /opt/azure/containers/base_prep.complete ]; then'
            The line 2 of output should equal '    basePrep'
            The line 3 of output should equal 'if [ "${PRE_PROVISION_ONLY}" != "true" ]; then'
            The line 4 of output should equal '    nodePrep'
            The lines of output should equal 4
        End
    End
End
