Describe 'managed Chrony time synchronization'
    setup() {
        TEST_DIR="$(mktemp -d)"
        SOURCE_DIR="${TEST_DIR}/sources"
        UBUNTU_OS_NAME=UBUNTU
        OS=UBUNTU
        ERR_CHRONY_CONFIG_FAIL=246
        ERR_CHRONY_NTP_SYNC_FAIL=245
        . ./parts/linux/cloud-init/artifacts/cse_config_chrony.sh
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

        It 'uses Microsoft NTP when the Hyper-V PHC is absent'
            When call generate_chrony_time_sources "$SOURCE_DIR"
            The output should include 'Hyper-V PHC is unavailable'
            The contents of file "${SOURCE_DIR}/sources.conf" should include 'server time.windows.com iburst'
            The contents of file "${SOURCE_DIR}/sources.conf" should include 'pool pool.time.windows.com iburst'
            The contents of file "${SOURCE_DIR}/sources.conf" should not include 'refclock'
            The status should be success
        End

        It 'configures only the Hyper-V PHC when it is available'
            find_hyperv_phc() {
                echo /dev/ptp_hyperv
            }
            Mock udevadm
                echo 'unexpected device wait'
            End
            When call generate_chrony_time_sources "$SOURCE_DIR"
            The output should not include 'unexpected device wait'
            The contents of file "${SOURCE_DIR}/sources.conf" should include 'refclock PHC /dev/ptp_hyperv'
            The contents of file "${SOURCE_DIR}/sources.conf" should not include 'time.windows.com'
            The contents of file "${SOURCE_DIR}/sources.conf" should not include 'pool '
            The status should be success
        End

        It 'uses the Hyper-V PHC without NTP regardless of the confidential VM platform'
            find_hyperv_phc() { echo /dev/ptp_hyperv; }
            When call generate_chrony_time_sources "$SOURCE_DIR"
            The output should include 'Configuring Chrony with Hyper-V PHC /dev/ptp_hyperv'
            The contents of file "${SOURCE_DIR}/sources.conf" should include 'refclock PHC /dev/ptp_hyperv'
            The contents of file "${SOURCE_DIR}/sources.conf" should not include 'time.windows.com'
            The status should be success
        End

        It 'falls back to Microsoft NTP when the Hyper-V PHC is unavailable'
            When call generate_chrony_time_sources "$SOURCE_DIR"
            The output should include 'Hyper-V PHC is unavailable'
            The output should include 'Configuring Chrony with Microsoft NTP sources as the PHC fallback'
            The contents of file "${SOURCE_DIR}/sources.conf" should include 'server time.windows.com'
            The contents of file "${SOURCE_DIR}/sources.conf" should include 'pool pool.time.windows.com'
            The contents of file "${SOURCE_DIR}/sources.conf" should not include 'refclock'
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
            detect_confidential_vm_platform() { return 1; }
            When call generate_chrony_time_sources "$SOURCE_DIR"
            The output should include 'Configuring Chrony with Hyper-V PHC /dev/ptp1'
            The contents of file "${SOURCE_DIR}/sources.conf" should include 'refclock PHC /dev/ptp1'
            The contents of file "${SOURCE_DIR}/sources.conf" should not include 'time.windows.com'
            The status should be success
        End

        It 'uses Microsoft NTP when PHC detection times out'
            Mock udevadm
                return 1
            End
            When call generate_chrony_time_sources "$SOURCE_DIR"
            The output should include 'Hyper-V PHC is unavailable'
            The error should include 'timed out waiting for Hyper-V PHC'
            The contents of file "${SOURCE_DIR}/sources.conf" should include 'server time.windows.com'
            The status should be success
        End

        It 'removes stale PHC configuration when the clock is absent on a later boot'
            mkdir -p "$SOURCE_DIR"
            echo 'refclock PHC /dev/ptp0' > "${SOURCE_DIR}/sources.conf"
            When call generate_chrony_time_sources "$SOURCE_DIR"
            The output should include 'Hyper-V PHC is unavailable'
            The contents of file "${SOURCE_DIR}/sources.conf" should not include 'refclock'
            The contents of file "${SOURCE_DIR}/sources.conf" should include 'server time.windows.com'
            The status should be success
        End

        It 'reports configuration write failures'
            find_hyperv_phc() { echo /dev/ptp_hyperv; }
            touch "$SOURCE_DIR"
            When call generate_chrony_time_sources "$SOURCE_DIR"
            The output should include 'Configuring Chrony with Hyper-V PHC /dev/ptp_hyperv'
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
        systemctl() {
            case "$1" in
                show)
                    if [ "$3" = ActiveState ]; then cat "${TEST_DIR}/active_state"; else cat "${TEST_DIR}/result"; fi
                    ;;
                restart)
                    echo "systemctl restart $2"
                    [ "$restart_result" = success ] || return 1
                    set_boot_state active success
                    ;;
                status) echo "systemctl status $2 $3" ;;
            esac
        }

        set_boot_state() {
            echo "$1" > "${TEST_DIR}/active_state"
            echo "$2" > "${TEST_DIR}/result"
        }

        setup_handoff() {
            restart_result=success
        }
        BeforeEach 'setup_handoff'

        It 'leaves Chrony alone when the service succeeded during boot'
            set_boot_state active success
            When call configure_chrony_time_sync_service
            The output should eq 'aks-time-sync.service configured Chrony during boot'
            The status should be success
        End

        It 'retries the failed generator with one Chrony restart'
            set_boot_state failed exit-code
            When call configure_chrony_time_sync_service
            The line 1 of output should eq 'aks-time-sync.service did not succeed during boot; running it again'
            The line 2 of output should eq 'systemctl restart chrony'
            The lines of output should eq 2
            The status should be success
        End

        It 'starts the generator through Chrony when it never ran during boot'
            set_boot_state inactive success
            When call configure_chrony_time_sync_service
            The line 2 of output should eq 'systemctl restart chrony'
            The lines of output should eq 2
            The status should be success
        End

        It 'restarts the native Azure Linux Chrony service'
            OS=AZURELINUX
            set_boot_state failed exit-code
            When call configure_chrony_time_sync_service
            The line 2 of output should eq 'systemctl restart chronyd'
            The lines of output should eq 2
            The status should be success
        End

        It 'fails provisioning when the rerun fails'
            set_boot_state failed exit-code
            restart_result=failure
            When call configure_chrony_time_sync_service
            The line 2 of output should eq 'systemctl restart chrony'
            The lines of output should eq 2
            The error should include 'failed to configure and start chrony'
            The error should include 'systemctl status aks-time-sync.service chrony'
            The status should eq 246
        End
    End
End
