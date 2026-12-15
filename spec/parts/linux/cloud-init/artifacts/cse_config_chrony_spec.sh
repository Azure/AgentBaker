Describe 'managed Chrony time synchronization'
    setup() {
        TEST_DIR="$(mktemp -d)"
        SOURCE_DIR="${TEST_DIR}/sources"
        POLICY_FILE="${TEST_DIR}/policy"
        UBUNTU_OS_NAME=UBUNTU
        OS=UBUNTU
        IS_CUSTOM_CLOUD=false
        BLOCK_OUTBOUND_NETWORK=false
        ERR_CHRONY_CONFIG_FAIL=246
        ERR_CHRONY_NTP_SYNC_FAIL=245
        . ./parts/linux/cloud-init/artifacts/cse_config_chrony.sh
        printf 'ALLOW_PUBLIC_NTP=true\n' > "$POLICY_FILE"
    }

    cleanup() {
        rm -rf "$TEST_DIR"
    }

    BeforeEach 'setup'
    AfterEach 'cleanup'

    Describe 'Hyper-V clock identity'
        setup_clocks() {
            mkdir -p "${TEST_DIR}/sys/ptp0" "${TEST_DIR}/sys/ptp1" "${TEST_DIR}/dev"
            printf 'mlx5\n' > "${TEST_DIR}/sys/ptp0/clock_name"
            printf 'hyperv\n' > "${TEST_DIR}/sys/ptp1/clock_name"
            ln -s /dev/zero "${TEST_DIR}/dev/ptp0"
            ln -s /dev/null "${TEST_DIR}/dev/ptp1"
        }

        BeforeEach 'setup_clocks'

        It 'selects Hyper-V rather than the first PTP device'
            When call find_hyperv_phc "${TEST_DIR}/sys" "${TEST_DIR}/dev"
            The output should eq "${TEST_DIR}/dev/ptp1"
            The status should be success
        End

        It 'uses the stable alias when it points at Hyper-V'
            ln -s ptp1 "${TEST_DIR}/dev/ptp_hyperv"
            When call find_hyperv_phc "${TEST_DIR}/sys" "${TEST_DIR}/dev"
            The output should eq "${TEST_DIR}/dev/ptp_hyperv"
            The status should be success
        End

        It 'does not trust an alias pointing at another clock'
            ln -s ptp0 "${TEST_DIR}/dev/ptp_hyperv"
            When call find_hyperv_phc "${TEST_DIR}/sys" "${TEST_DIR}/dev"
            The output should eq "${TEST_DIR}/dev/ptp1"
            The status should be success
        End

        It 'rejects a clock with no character device'
            rm "${TEST_DIR}/dev/ptp1"
            touch "${TEST_DIR}/dev/ptp1"
            When call find_hyperv_phc "${TEST_DIR}/sys" "${TEST_DIR}/dev"
            The output should be blank
            The status should be failure
        End
    End

    Describe 'boot-time source generation'
        setup_sources() {
            find_hyperv_phc() { return 1; }
        }
        BeforeEach 'setup_sources'

        Mock udevadm
            :
        End

        It 'uses Microsoft NTP when PHC is absent'
            When call generate_chrony_time_sources "$SOURCE_DIR" "$POLICY_FILE"
            The output should include 'Hyper-V PHC is unavailable'
            The contents of file "${SOURCE_DIR}/sources.conf" should include 'server time.windows.com iburst'
            The contents of file "${SOURCE_DIR}/sources.conf" should include 'pool pool.time.windows.com iburst'
            The contents of file "${SOURCE_DIR}/sources.conf" should not include 'refclock'
            The contents of file "${SOURCE_DIR}/sources.conf" should not include 'prefer'
            The status should be success
        End

        It 'combines PHC with Microsoft NTP when both are available'
            find_hyperv_phc() {
                echo /dev/ptp_hyperv
            }
            Mock udevadm
                echo 'unexpected device wait'
            End
            When call generate_chrony_time_sources "$SOURCE_DIR" "$POLICY_FILE"
            The output should not include 'unexpected device wait'
            The contents of file "${SOURCE_DIR}/sources.conf" should include 'refclock PHC /dev/ptp_hyperv'
            The contents of file "${SOURCE_DIR}/sources.conf" should include 'server time.windows.com'
            The status should be success
        End

        It 'detects PHC after pending device events finish'
            find_hyperv_phc() {
                [ -f "${TEST_DIR}/settled" ] || return 1
                echo /dev/ptp1
            }
            udevadm() {
                [ "$*" = 'settle --timeout=30' ] || return 1
                touch "${TEST_DIR}/settled"
            }
            When call generate_chrony_time_sources "$SOURCE_DIR" "$POLICY_FILE"
            The output should include 'Configuring Chrony with Hyper-V PHC /dev/ptp1'
            The contents of file "${SOURCE_DIR}/sources.conf" should include 'refclock PHC /dev/ptp1'
            The status should be success
        End

        It 'falls back to Microsoft NTP after the bounded device wait fails'
            Mock udevadm
                return 1
            End
            When call generate_chrony_time_sources "$SOURCE_DIR" "$POLICY_FILE"
            The output should include 'Configuring Chrony with Microsoft NTP sources'
            The error should include 'timed out waiting for Hyper-V PHC'
            The contents of file "${SOURCE_DIR}/sources.conf" should include 'server time.windows.com'
            The status should be success
        End

        It 'removes stale PHC configuration when the clock is absent on a later boot'
            mkdir -p "$SOURCE_DIR"
            echo 'refclock PHC /dev/ptp0' > "${SOURCE_DIR}/sources.conf"
            When call generate_chrony_time_sources "$SOURCE_DIR" "$POLICY_FILE"
            The output should include 'Hyper-V PHC is unavailable'
            The contents of file "${SOURCE_DIR}/sources.conf" should not include 'refclock'
            The status should be success
        End

        It 'omits public sources when node policy forbids them'
            printf 'ALLOW_PUBLIC_NTP=false\n' > "$POLICY_FILE"
            find_hyperv_phc() {
                echo /dev/ptp_hyperv
            }
            When call generate_chrony_time_sources "$SOURCE_DIR" "$POLICY_FILE"
            The output should include 'Public NTP sources are disabled'
            The contents of file "${SOURCE_DIR}/sources.conf" should include 'refclock PHC'
            The contents of file "${SOURCE_DIR}/sources.conf" should not include 'time.windows.com'
            The status should be success
        End

        It 'fails explicitly and removes stale sources when no permitted source exists'
            mkdir -p "$SOURCE_DIR"
            echo 'server time.windows.com' > "${SOURCE_DIR}/sources.conf"
            printf 'ALLOW_PUBLIC_NTP=false\n' > "$POLICY_FILE"
            When call generate_chrony_time_sources "$SOURCE_DIR" "$POLICY_FILE"
            The output should include 'Public NTP sources are disabled'
            The error should include 'no Hyper-V PHC is available and public NTP is disabled'
            The contents of file "${SOURCE_DIR}/sources.conf" should not include 'time.windows.com'
            The status should be failure
        End

        It 'does not enable public NTP without a policy file'
            rm "$POLICY_FILE"
            find_hyperv_phc() {
                echo /dev/ptp1
            }
            When call generate_chrony_time_sources "$SOURCE_DIR" "$POLICY_FILE"
            The output should include 'Chrony source policy is unavailable'
            The contents of file "${SOURCE_DIR}/sources.conf" should not include 'time.windows.com'
            The status should be success
        End

        It 'rejects invalid policy instead of enabling a fallback'
            printf 'ALLOW_PUBLIC_NTP=invalid\n' > "$POLICY_FILE"
            When call generate_chrony_time_sources "$SOURCE_DIR" "$POLICY_FILE"
            The error should include 'invalid ALLOW_PUBLIC_NTP'
            The status should be failure
        End

        It 'reports configuration write failures'
            touch "$SOURCE_DIR"
            When call generate_chrony_time_sources "$SOURCE_DIR" "$POLICY_FILE"
            The output should include 'Hyper-V PHC is unavailable'
            The error should include 'failed to create Chrony source directory'
            The status should be failure
        End
    End

    Describe 'image installation'
        Parameters
            UBUNTU /etc/chrony/chrony.conf chrony
            AZURELINUX /etc/chrony.conf chronyd
            MARINER /etc/chrony.conf chronyd
        End

        It "installs the generated-source include and service dependency for $1"
            OS="$1"
            When call install_chrony_time_sync_service "$TEST_DIR"
            The contents of file "${TEST_DIR}$2" should include 'include /run/aks-time-sync/sources.conf'
            The contents of file "${TEST_DIR}$2" should not include 'refclock PHC'
            The contents of file "${TEST_DIR}/etc/systemd/system/$3.service.d/10-aks-time-sync.conf" should include 'Requires=aks-time-sync.service'
            The status should be success
        End
    End

    Describe 'CSE handoff'
        Mock systemctl
            echo "systemctl $*"
        End

        setup_handoff() {
            find_hyperv_phc() { echo /dev/ptp_hyperv; }
            logs_to_events() { shift; "$@"; }
        }
        BeforeEach 'setup_handoff'

        It 'retains boot-managed configuration instead of rewriting the main file'
            When call configure_chrony_time_sync_service "$POLICY_FILE"
            The contents of file "$POLICY_FILE" should include 'ALLOW_PUBLIC_NTP=true'
            The line 1 of output should eq 'systemctl restart aks-time-sync.service'
            The line 2 of output should eq 'systemctl restart chrony'
            The status should be success
        End

        Describe 'restricted egress'
            Parameters
                IS_CUSTOM_CLOUD
                BLOCK_OUTBOUND_NETWORK
            End

            It "disables public NTP for $1"
                export "$1=true"
                When call configure_chrony_time_sync_service "$POLICY_FILE"
                The contents of file "$POLICY_FILE" should include 'ALLOW_PUBLIC_NTP=false'
                The output should include 'systemctl restart aks-time-sync.service'
                The status should be success
            End
        End

        It 'preserves the boot policy when ANC omits legacy environment flags'
            unset IS_CUSTOM_CLOUD BLOCK_OUTBOUND_NETWORK
            printf 'ALLOW_PUBLIC_NTP=false\n' > "$POLICY_FILE"
            When call configure_chrony_time_sync_service "$POLICY_FILE"
            The contents of file "$POLICY_FILE" should include 'ALLOW_PUBLIC_NTP=false'
            The output should include 'systemctl restart aks-time-sync.service'
            The status should be success
        End

        It 'derives policy from known legacy flags for an older RP'
            rm "$POLICY_FILE"
            When call configure_chrony_time_sync_service "$POLICY_FILE"
            The contents of file "$POLICY_FILE" should include 'ALLOW_PUBLIC_NTP=true'
            The output should include 'systemctl restart aks-time-sync.service'
            The status should be success
        End

        It 'creates a restricted policy when the older RP did not create its directory'
            BLOCK_OUTBOUND_NETWORK=true
            POLICY_FILE="${TEST_DIR}/default/aks-time-sync"
            When call configure_chrony_time_sync_service "$POLICY_FILE"
            The contents of file "$POLICY_FILE" should include 'ALLOW_PUBLIC_NTP=false'
            The output should include 'systemctl restart aks-time-sync.service'
            The status should be success
        End

        It 'disables public NTP when neither boot policy nor legacy flags are available'
            rm "$POLICY_FILE"
            unset IS_CUSTOM_CLOUD BLOCK_OUTBOUND_NETWORK
            When call configure_chrony_time_sync_service "$POLICY_FILE"
            The contents of file "$POLICY_FILE" should include 'ALLOW_PUBLIC_NTP=false'
            The output should include 'systemctl restart aks-time-sync.service'
            The status should be success
        End

        It 'does not capture node policy during PIS preparation'
            PRE_PROVISION_ONLY=true
            When call configure_chrony_time_sync_service "$POLICY_FILE"
            The output should eq 'Deferring node time synchronization policy until real-node provisioning'
            The path "$POLICY_FILE" should not be exist
            The status should be success
        End

        It 'uses the native Azure Linux service'
            OS=AZURELINUX
            When call configure_chrony_time_sync_service "$POLICY_FILE"
            The output should include 'systemctl restart chronyd'
            The status should be success
        End

        It 'stops provisioning when source generation fails'
            Mock systemctl
                return 1
            End
            When call configure_chrony_time_sync_service "$POLICY_FILE"
            The error should include 'failed to configure Chrony time synchronization service'
            The status should eq 246
        End

        It 'requires synchronization when only network sources are available'
            find_hyperv_phc() {
                return 1
            }
            Mock chronyc
                [ "$1" != waitsync ] || exit 1
                echo "diagnostics: $1"
            End
            When call configure_chrony_time_sync_service "$POLICY_FILE"
            The output should include 'systemctl restart chrony'
            The error should include 'Chrony failed to synchronize'
            The error should include 'diagnostics: sources'
            The status should eq 245
        End
    End
End
