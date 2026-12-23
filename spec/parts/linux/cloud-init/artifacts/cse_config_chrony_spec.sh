Describe 'managed Chrony time synchronization'
    Include "./parts/linux/cloud-init/artifacts/cse_helpers.sh"

    setup() {
        TEST_DIR="$(mktemp -d)"
        SOURCE_DIR="${TEST_DIR}/sources"
        UBUNTU_OS_NAME=UBUNTU
        OS=UBUNTU
        OS_VARIANT=""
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

    Describe 'image installation exclusions'
        It 'keeps the ACL time synchronization baked into chronyd'
            OS=AZURELINUX
            OS_VARIANT=AZURECONTAINERLINUX
            When call install_chrony_time_sync_service "$TEST_DIR"
            The output should eq 'Keeping the existing time synchronization setup for AZURELINUX'
            The path "${TEST_DIR}/etc/chrony.conf" should not be exist
            The path "${TEST_DIR}/etc/systemd/system/chronyd.service.d/10-aks-time-sync.conf" should not be exist
            The status should be success
        End

        It 'keeps the OSGuard time synchronization setup unchanged'
            OS=AZURELINUX
            OS_VARIANT=OSGUARD
            When call install_chrony_time_sync_service "$TEST_DIR"
            The output should eq 'Keeping the existing time synchronization setup for AZURELINUX'
            The path "${TEST_DIR}/etc/chrony.conf" should not be exist
            The path "${TEST_DIR}/etc/systemd/system/chronyd.service.d/10-aks-time-sync.conf" should not be exist
            The status should be success
        End
    End

    Describe 'Ubuntu AppArmor profile'
        setup_apparmor() {
            mkdir -p "${TEST_DIR}/etc/apparmor.d/local"
            touch "${TEST_DIR}/etc/apparmor.d/usr.sbin.chronyd"
        }
        BeforeEach 'setup_apparmor'

        It 'allows Chrony to read the generated time sources'
            When call install_chrony_time_sync_service "$TEST_DIR"
            The contents of file "${TEST_DIR}/etc/apparmor.d/local/usr.sbin.chronyd" should eq '/run/aks-time-sync/{,*} r,'
            The status should be success
        End

        It 'does not duplicate the AppArmor rule on reinstall'
            install_chrony_time_sync_service "$TEST_DIR"
            When call install_chrony_time_sync_service "$TEST_DIR"
            The lines of contents of file "${TEST_DIR}/etc/apparmor.d/local/usr.sbin.chronyd" should eq 1
            The status should be success
        End

        It 'leaves AppArmor alone on images without a Chrony profile'
            rm "${TEST_DIR}/etc/apparmor.d/usr.sbin.chronyd"
            When call install_chrony_time_sync_service "$TEST_DIR"
            The path "${TEST_DIR}/etc/apparmor.d/local/usr.sbin.chronyd" should not be exist
            The status should be success
        End
    End

    Describe 'CSE handoff'
        systemctl() {
            case "$1" in
                show)
                    if [ "$3" = ActiveState ]; then cat "${TEST_DIR}/active_state"; else cat "${TEST_DIR}/result"; fi
                    ;;
                is-active)
                    [ "$(cat "${TEST_DIR}/chrony_state")" = active ]
                    ;;
                restart)
                    echo "systemctl restart $2"
                    [ "$restart_result" = success ] || return 1
                    set_boot_state active success "$chrony_state_after_restart"
                    "$after_restart"
                    ;;
                status) echo "systemctl status $2 $3" ;;
            esac
        }

        journalctl() {
            echo "journalctl $*"
        }

        logs_to_events() {
            echo "event $1"
        }

        timeout() {
            shift
            echo "$*"
        }

        set_boot_state() {
            echo "$1" > "${TEST_DIR}/active_state"
            echo "$2" > "${TEST_DIR}/result"
            echo "${3:-active}" > "${TEST_DIR}/chrony_state"
        }

        setup_handoff() {
            restart_result=success
            chrony_state_after_restart=active
            after_restart=:
            find_hyperv_phc() { return 1; }
        }
        BeforeEach 'setup_handoff'

        It 'leaves Chrony alone when the service succeeded during boot'
            set_boot_state active success
            When call configure_chrony_time_sync_service
            The line 1 of output should eq 'aks-time-sync.service configured Chrony during boot'
            The line 2 of output should eq 'Chrony time source: Unknown'
            The line 3 of output should eq 'event AKS.CSE.chronyTimeSource.Unknown'
            The line 4 of output should eq 'chronyc -n sources'
            The lines of output should eq 4
            The status should be success
        End

        It 'retries the failed generator with one Chrony restart'
            set_boot_state failed exit-code
            When call configure_chrony_time_sync_service
            The line 1 of output should eq 'Chrony time synchronization is not running after boot; restarting chrony'
            The line 2 of output should eq 'systemctl restart chrony'
            The line 3 of output should eq 'Chrony time source: Unknown'
            The lines of output should eq 5
            The status should be success
        End

        It 'starts the generator through Chrony when it never ran during boot'
            set_boot_state inactive success
            When call configure_chrony_time_sync_service
            The line 2 of output should eq 'systemctl restart chrony'
            The line 3 of output should eq 'Chrony time source: Unknown'
            The lines of output should eq 5
            The status should be success
        End

        It 'restarts Chrony when the generator succeeded but Chrony is not running'
            set_boot_state active success activating
            When call configure_chrony_time_sync_service
            The line 2 of output should eq 'systemctl restart chrony'
            The line 3 of output should eq 'Chrony time source: Unknown'
            The lines of output should eq 5
            The status should be success
        End

        It 'restarts the native Azure Linux Chrony service'
            OS=AZURELINUX
            set_boot_state failed exit-code
            When call configure_chrony_time_sync_service
            The line 2 of output should eq 'systemctl restart chronyd'
            The line 4 of output should eq 'event AKS.CSE.chronyTimeSource.Unknown'
            The lines of output should eq 5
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
            The error should include 'journalctl -u aks-time-sync.service -u chrony -b --no-pager'
            The status should eq 246
        End

        It 'fails provisioning when Chrony stops after the restart'
            set_boot_state active success activating
            chrony_state_after_restart=activating
            When call configure_chrony_time_sync_service
            The line 2 of output should eq 'systemctl restart chrony'
            The error should include 'failed to configure and start chrony'
            The status should eq 246
        End

        Describe 'Hyper-V PHC that appears after boot'
            setup_late_phc() {
                SOURCES_FILE="${TEST_DIR}/sources.conf"
                PHC_SOURCE='refclock PHC /dev/ptp_hyperv poll 3 dpoll -2 stratum 2'
                printf '%s\n' '' "$(microsoft_ntp_sources)" > "$SOURCES_FILE"
                find_hyperv_phc() { echo /dev/ptp_hyperv; }
                regenerate_phc_sources() { printf '%s\n' "$PHC_SOURCE" '' > "$SOURCES_FILE"; }
                set_boot_state active success
            }
            BeforeEach 'setup_late_phc'

            It 'restarts Chrony once so the generator selects the PHC'
                after_restart=regenerate_phc_sources
                When call configure_chrony_time_sync_service "$SOURCES_FILE"
                The line 1 of output should eq 'Hyper-V PHC appeared after Chrony started; restarting chrony to use it'
                The line 2 of output should eq 'systemctl restart chrony'
                The line 3 of output should eq 'Chrony time source: PHC /dev/ptp_hyperv'
                The line 4 of output should eq 'event AKS.CSE.chronyTimeSource.PHC'
                The lines of output should eq 5
                The status should be success
            End

            It 'leaves Chrony alone when it already uses the PHC'
                regenerate_phc_sources
                When call configure_chrony_time_sync_service "$SOURCES_FILE"
                The line 1 of output should eq 'aks-time-sync.service configured Chrony during boot'
                The line 2 of output should eq 'Chrony time source: PHC /dev/ptp_hyperv'
                The output should not include 'systemctl restart'
                The status should be success
            End

            It 'fails provisioning when the PHC restart fails'
                restart_result=failure
                When call configure_chrony_time_sync_service "$SOURCES_FILE"
                The line 2 of output should eq 'systemctl restart chrony'
                The lines of output should eq 2
                The error should include 'failed to configure and start chrony'
                The status should eq 246
            End
        End

        Describe 'time source reporting'
            It 'reports the Hyper-V PHC device Chrony uses'
                printf '%s\n' 'refclock PHC /dev/ptp_hyperv poll 3 dpoll -2 stratum 2' '' > "${TEST_DIR}/sources.conf"
                When call log_chrony_time_source chrony "${TEST_DIR}/sources.conf"
                The line 1 of output should eq 'Chrony time source: PHC /dev/ptp_hyperv'
                The line 2 of output should eq 'event AKS.CSE.chronyTimeSource.PHC'
                The status should be success
            End

            It 'reports the Microsoft NTP fallback'
                printf '%s\n' '' "$(microsoft_ntp_sources)" > "${TEST_DIR}/sources.conf"
                When call log_chrony_time_source chrony "${TEST_DIR}/sources.conf"
                The line 1 of output should eq 'Chrony time source: MicrosoftNTP'
                The line 2 of output should eq 'event AKS.CSE.chronyTimeSource.MicrosoftNTP'
                The status should be success
            End

            It 'does not fail provisioning when Chrony sources are unavailable'
                timeout() { return 1; }
                When call log_chrony_time_source chrony "${TEST_DIR}/missing.conf"
                The line 1 of output should eq 'Chrony time source: Unknown'
                The line 3 of output should eq 'WARNING: unable to retrieve Chrony sources'
                The status should be success
            End
        End

        Describe 'Microsoft NTP synchronization check'
            setup_ntp_sources() {
                printf '%s\n' '' "$(microsoft_ntp_sources)" > "${TEST_DIR}/sources.conf"
                STATUS_FILE="${TEST_DIR}/ntp-sync.status"
                mkdir -p "${TEST_DIR}/dev"
            }
            BeforeEach 'setup_ntp_sources'
            chronyc() { [ "$1" = waitsync ] && return "$WAITSYNC_STATUS"; echo "chronyc $*"; }

            Parameters
                0 'event AKS.CSE.chronyNtpSync.Synchronized' 1
                1 'event AKS.CSE.chronyNtpSync.NotSynchronized' 3
            End
            It "reports waitsync exit $1 without failing provisioning"
                run_check() {
                    start_chrony_ntp_sync_check_for_microsoft_ntp "$STATUS_FILE" "${TEST_DIR}/sources.conf"
                    wait
                    report_chrony_ntp_sync_check "$STATUS_FILE"
                }
                WAITSYNC_STATUS="$1"
                When call run_check
                The line 1 of output should eq 'Checking Chrony synchronization with Microsoft NTP in the background'
                The line 2 of output should eq "$2"
                The lines of output should eq "$(( $3 + 1 ))"
                The status should be success
            End

            It 'reports a pending check without waiting and collects diagnostics'
                printf 'pending\n' > "$STATUS_FILE"
                sleep() { echo unexpected sleep; }
                When call report_chrony_ntp_sync_check "$STATUS_FILE"
                The line 1 of output should eq 'event AKS.CSE.chronyNtpSync.Pending'
                The line 2 of output should eq 'chronyc -n sources -v'
                The line 3 of output should eq 'chronyc -n tracking'
                The output should not include 'unexpected sleep'
                The status should be success
            End

            It 'skips the check when Chrony uses the Hyper-V PHC'
                printf '%s\n' 'refclock PHC /dev/ptp0 poll 3 dpoll -2 stratum 2' '' > "${TEST_DIR}/sources.conf"
                When call start_chrony_ntp_sync_check_for_microsoft_ntp "$STATUS_FILE" "${TEST_DIR}/sources.conf"
                The output should be blank
                The path "$STATUS_FILE" should not be exist
            End

            It 'reports nothing when no check was started'
                When call report_chrony_ntp_sync_check "$STATUS_FILE"
                The output should be blank
                The status should be success
            End

            run_acl_check() {
                chronyc() {
                    case "$*" in
                        waitsync*) return "$WAITSYNC_STATUS" ;;
                        '-N sources') printf '^* %s 3 6 377 2 +0.123 +/- 1.234\n' "$ACL_SELECTED_PEER" ;;
                        *) echo "chronyc $*" ;;
                    esac
                }
                timeout() {
                    [ "$1" = 5 ] || return 1
                    shift
                    "$@"
                }
                logs_to_events() {
                    if [ "$1" = 'AKS.CSE.chronyNtpSync.Synchronized' ]; then
                        echo "event $1: ${*:3}"
                    else
                        echo "event $1"
                    fi
                }
                check_acl_chrony_time_sync "$STATUS_FILE" "${TEST_DIR}/dev"
                wait
                report_chrony_ntp_sync_check "$STATUS_FILE"
            }

            It 'reports the ACL selected Microsoft NTP peer after synchronization'
                WAITSYNC_STATUS=0 ACL_SELECTED_PEER=time.windows.com
                When call run_acl_check
                The line 1 of output should eq 'Keeping the Chrony configuration built into ACL'
                The line 2 of output should eq 'event AKS.CSE.chronyTimeSource.NTP'
                The line 3 of output should eq 'Checking Chrony synchronization with configured NTP sources in the background'
                The line 4 of output should include 'event AKS.CSE.chronyNtpSync.Synchronized'
                The line 4 of output should include 'NTP peer time.windows.com'
                The status should be success
            End

            It 'reports the ACL selected non-Microsoft NTP peer after synchronization'
                WAITSYNC_STATUS=0 ACL_SELECTED_PEER=10.0.0.4
                When call run_acl_check
                The line 4 of output should include 'event AKS.CSE.chronyNtpSync.Synchronized'
                The line 4 of output should include 'NTP peer 10.0.0.4'
                The status should be success
            End
        End

        Describe 'ACL Hyper-V PHC detection'
            setup_acl_phc() {
                STATUS_FILE="${TEST_DIR}/ntp-sync.status"
                mkdir -p "${TEST_DIR}/dev"
                touch "${TEST_DIR}/dev/ptp_hyperv"
                PHC_ROW='#* PHC0 0 3 377 2 +0.123 +/- 1.234'
                NTP_ROW='^* time.windows.com 3 6 377 2 +0.123 +/- 1.234'
                ACL_SOURCES="$NTP_ROW"
                ACL_SOURCES_AFTER_RESTART="$PHC_ROW"
                SOURCES_STATUS=0
                timeout() {
                    [ "$1" = 5 ] || return 1
                    shift
                    "$@"
                }
                chronyc() {
                    case "$*" in
                        '-n sources')
                            printf '%s\n' "$ACL_SOURCES"
                            return "$SOURCES_STATUS"
                            ;;
                        waitsync*) return 0 ;;
                    esac
                }
                systemctl() {
                    case "$1" in
                        restart)
                            echo "systemctl restart $2"
                            [ "$restart_result" = success ] || return 1
                            ACL_SOURCES="$ACL_SOURCES_AFTER_RESTART"
                            ;;
                        is-active) [ "$restart_result" = success ] ;;
                        status) echo "systemctl status $2" ;;
                    esac
                }
            }
            BeforeEach 'setup_acl_phc'

            run_acl_phc_check() {
                local status=0

                check_acl_chrony_time_sync "$STATUS_FILE" "${TEST_DIR}/dev" || status=$?
                wait
                return "$status"
            }

            It 'reports the PHC chronyd already configured without checking NTP'
                ACL_SOURCES="$PHC_ROW"
                When call run_acl_phc_check
                The line 2 of output should eq 'event AKS.CSE.chronyTimeSource.PHC'
                The lines of output should eq 2
                The path "$STATUS_FILE" should not be exist
                The status should be success
            End

            It 'restarts chronyd once when the PHC appeared after it started'
                When call run_acl_phc_check
                The line 2 of output should eq 'Hyper-V PHC appeared after chronyd started; restarting chronyd to use it'
                The line 3 of output should eq 'systemctl restart chronyd'
                The line 4 of output should eq 'event AKS.CSE.chronyTimeSource.PHC'
                The lines of output should eq 4
                The path "$STATUS_FILE" should not be exist
                The status should be success
            End

            It 'checks NTP when chronyd still lacks the PHC after restarting'
                ACL_SOURCES_AFTER_RESTART="$NTP_ROW"
                When call run_acl_phc_check
                The line 3 of output should eq 'systemctl restart chronyd'
                The line 4 of output should eq 'event AKS.CSE.chronyTimeSource.NTP'
                The line 5 of output should eq 'Checking Chrony synchronization with configured NTP sources in the background'
                The path "$STATUS_FILE" should be exist
                The status should be success
            End

            It 'fails provisioning when chronyd cannot restart'
                restart_result=failure
                When call run_acl_phc_check
                The line 3 of output should eq 'systemctl restart chronyd'
                The error should include 'failed to restart chronyd with the Hyper-V PHC'
                The path "$STATUS_FILE" should not be exist
                The status should eq 246
            End

            It 'checks NTP without restarting when chronyd sources are unavailable'
                SOURCES_STATUS=1
                When call run_acl_phc_check
                The line 2 of output should eq 'event AKS.CSE.chronyTimeSource.Unknown'
                The output should not include 'systemctl restart'
                The path "$STATUS_FILE" should be exist
                The status should be success
            End
        End

        Describe 'VHD build verification'
            It 'restarts Chrony with the generated sources'
                set_boot_state inactive success inactive
                When call verify_chrony_time_sync_service
                The line 1 of output should eq 'Verifying chrony starts with aks-time-sync sources'
                The line 2 of output should eq 'systemctl restart chrony'
                The status should be success
            End

            It 'fails the build when Chrony cannot start'
                set_boot_state inactive success inactive
                restart_result=failure
                When call verify_chrony_time_sync_service
                The line 2 of output should eq 'systemctl restart chrony'
                The error should include 'failed to configure and start chrony'
                The error should include 'journalctl -u aks-time-sync.service -u chrony -b --no-pager'
                The status should eq 1
            End

            It 'skips images that keep their existing time synchronization'
                OS=AZURELINUX
                OS_VARIANT=AZURECONTAINERLINUX
                When call verify_chrony_time_sync_service
                The output should be blank
                The status should be success
            End

            It 'skips OSGuard images without the managed time sync service'
                OS=AZURELINUX
                OS_VARIANT=OSGUARD
                When call verify_chrony_time_sync_service
                The output should be blank
                The status should be success
            End
        End
    End
End
