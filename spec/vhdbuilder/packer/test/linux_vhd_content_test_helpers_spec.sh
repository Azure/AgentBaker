#!/bin/bash
# shellcheck disable=SC2329

# ShellSpec tests for content-test helpers and call sites

Describe 'tcpdump on Linux VHDs'
  loadCriticalTools() {
    # shellcheck source=/dev/null
    source <(sed -n '/^err()/,/^}/p; /^testCriticalTools()/,/^}/p' vhdbuilder/packer/test/linux-vhd-content-test.sh)
  }
  BeforeAll loadCriticalTools
  curl() { :; }
  nslookup() { :; }
  tcpdump() { [ "$1" = "--version" ] && return "$TCPDUMP_STATUS"; }

  Parameters
    Ubuntu
    AzureLinux
  End
  It "accepts a working tcpdump on $1"
    OS_SKU="$1" TCPDUMP_STATUS=0
    When call testCriticalTools
    The output should include 'tcpdump is installed'
  End

  Parameters
    Ubuntu
    AzureLinux
  End
  It "reports missing tcpdump on $1"
    OS_SKU="$1" TCPDUMP_STATUS=127
    When call testCriticalTools
    The stderr should include 'testCriticalTools:Error: tcpdump is not installed'
    The output should include 'testCriticalTools:Finish'
  End

  It 'skips tcpdump on Flatcar'
    OS_SKU=Flatcar TCPDUMP_STATUS=127
    When call testCriticalTools
    The stderr should be blank
    The output should not include tcpdump
  End
End

Describe 'Ubuntu 26.04 CVM Chrony NTP fallback'
  setupChrony() {
    # shellcheck source=/dev/null
    source <(sed -n '/^err()/,/^}/p; /^testChronyNtpFallback()/,/^}/p' vhdbuilder/packer/test/linux-vhd-content-test.sh)
    OS_SKU=Ubuntu OS_VERSION=26.04 FEATURE_FLAGS=minimal,cvm
    CVM_PLATFORM=tdx
    PLATFORM_STATUS=0
    systemd-detect-virt() {
      [ "$1" = --cvm ] || return 2
      [ "$PLATFORM_STATUS" -eq 0 ] || return "$PLATFORM_STATUS"
      printf '%s\n' "$CVM_PLATFORM"
    }
    SOURCES_FILE="${SHELLSPEC_WORKDIR}/sources.conf"
    printf '%s\n' 'server time.windows.com iburst' 'pool pool.time.windows.com iburst' > "$SOURCES_FILE"
    SYNC_STATUS=0
    SOURCE='^* time.windows.com 3'
  }
  BeforeEach setupChrony
  chronyc() {
    case "$*" in
      'waitsync '*) return "$SYNC_STATUS" ;;
      '-N sources') echo "$SOURCE" ;;
      *) return 1 ;;
    esac
  }

  Context 'CVM platform'
    It 'checks the fallback on TDX'
      When call testChronyNtpFallback "$SOURCES_FILE"
      The status should be success
      The output should include 'testChronyNtpFallback:Finish'
    End

    It 'requires and selects only the Hyper-V PHC on AMD SEV-SNP'
      CVM_PLATFORM=sev-snp
      printf '%s\n' 'refclock PHC /dev/ptp_hyperv poll 3 dpoll -2 stratum 2' > "$SOURCES_FILE"
      SOURCE='#* PHC 0 3 377 2 +0.123 +/- 1.234'
      When call testChronyNtpFallback "$SOURCES_FILE"
      The status should be success
      The output should include 'testChronyNtpFallback:Finish'
    End

    It 'rejects NTP fallback configuration on AMD SEV-SNP'
      CVM_PLATFORM=sev-snp
      When call testChronyNtpFallback "$SOURCES_FILE"
      The status should be failure
      The stderr should include 'Expected only one PHC refclock and no NTP sources on SEV-SNP'
      The output should not include 'waitsync'
    End

    It 'rejects mixed PHC and NTP configuration on AMD SEV-SNP'
      CVM_PLATFORM=sev-snp
      printf '%s\n' 'refclock PHC /dev/ptp_hyperv poll 3 dpoll -2 stratum 2' 'server time.windows.com iburst' > "$SOURCES_FILE"
      When call testChronyNtpFallback "$SOURCES_FILE"
      The status should be failure
      The stderr should include 'Expected only one PHC refclock and no NTP sources on SEV-SNP'
      The output should not include 'waitsync'
    End

    It 'fails when the CVM platform cannot be detected'
      PLATFORM_STATUS=1
      When call testChronyNtpFallback "$SOURCES_FILE"
      The status should be failure
      The output should include 'testChronyNtpFallback:Start'
      The stderr should include 'Unable to detect confidential VM platform'
    End

    It 'fails on an unsupported confidential VM platform'
      CVM_PLATFORM=unknown
      When call testChronyNtpFallback "$SOURCES_FILE"
      The status should be failure
      The output should include 'testChronyNtpFallback:Start'
      The stderr should include "Expected Intel TDX or AMD SEV-SNP, detected 'unknown'"
    End
  End

  Context 'SEV-SNP live Chrony sources'
    Parameters
      0 '#* PHC 0 3 377 2 +0.123 +/- 1.234' 0 ''
      0 '#? PHC 0 3 377 2 +0.123 +/- 1.234' 1 'select the Hyper-V PHC'
      1 '#* PHC 0 3 377 2 +0.123 +/- 1.234' 1 'did not synchronize'
    End
    It "checks PHC waitsync status $1 and source '$2'"
      CVM_PLATFORM=sev-snp
      printf '%s\n' 'refclock PHC /dev/ptp_hyperv poll 3 dpoll -2 stratum 2' > "$SOURCES_FILE"
      SYNC_STATUS="$1" SOURCE="$2"
      When call testChronyNtpFallback "$SOURCES_FILE"
      The status should equal "$3"
      The output should include 'testChronyNtpFallback:Start'
      if [ -n "$4" ]; then
        The stderr should include "$4"
      else
        The stderr should be blank
      fi
    End
  End

  Context 'generated configuration'
    Parameters
      'server time.windows.com' '# pool pool.time.windows.com'
      'server time.windows.com.invalid' 'pool pool.time.windows.com'
      'server time.windows.com' 'pool pool.time.windows.com' 'refclock PHC /dev/ptp0'
    End
    It "rejects invalid fallback configuration: $*"
      printf '%s\n' "$@" > "$SOURCES_FILE"
      When call testChronyNtpFallback "$SOURCES_FILE"
      The status should be failure
      The output should include 'testChronyNtpFallback:Start'
      The stderr should include 'testChronyNtpFallback:Error: Expected only server'
    End
  End

  Context 'live Chrony sources'
    Parameters
      0 '^* time.windows.com 3' 0 ''
      0 '^* pool.time.windows.com 3' 0 ''
      1 '^* time.windows.com 3' 1 'did not synchronize'
      0 '^+ time.windows.com 3' 1 'select a Microsoft NTP source'
      0 '^* ntp.ubuntu.com 3' 1 'select a Microsoft NTP source'
    End
    It "checks waitsync status $1 and source '$2'"
      SYNC_STATUS="$1" SOURCE="$2"
      When call testChronyNtpFallback "$SOURCES_FILE"
      The status should equal "$3"
      The output should include 'testChronyNtpFallback:Start'
      if [ -n "$4" ]; then
        The stderr should include "$4"
      else
        The stderr should be blank
      fi
    End
  End

  Parameters
    Ubuntu 26.04 minimal
    Ubuntu 24.04 cvm
    AzureContainerLinux acl cvm
  End
  It "skips $1 $2 $3"
    OS_SKU="$1" OS_VERSION="$2" FEATURE_FLAGS="$3"
    When call testChronyNtpFallback /dev/null
    The status should be success
    The output should be blank
    The stderr should be blank
  End
End

Describe 'Ubuntu 26.04 minimal lshw dependency'
  BeforeAll "eval \"\$(sed -n '/^testLshwInstalled()/,/^}/p' vhdbuilder/packer/test/linux-vhd-content-test.sh)\""
  err() { echo "$1:Error: $2" >&2; }
  dpkg-query() {
    # shellcheck disable=SC2016
    [ "$*" = '-W -f=${Status} lshw' ] || return 1
    printf '%s\n' "$PACKAGE_STATUS"
    return "$QUERY_STATUS"
  }
  Parameters
    Ubuntu 26.04 minimal 'install ok installed' 0 0
    Ubuntu 26.04 minimal '' 1 1
    Ubuntu 26.04 minimal 'deinstall ok config-files' 0 1
    Ubuntu 26.04 26_04-lts-minimal-cvm '' 1 1
    Ubuntu 26.04 26_04-lts-gen2 '' 1 0
    Ubuntu 24.04 minimal '' 1 0
    AzureLinux 3.0 minimal '' 1 0
  End
  It "checks lshw for $1 $2 $3 with package status '$4'"
    OS_SKU="$1" OS_VERSION="$2" IMG_SKU="$3" PACKAGE_STATUS="$4" QUERY_STATUS="$5"
    When call testLshwInstalled
    The status should equal "$6"
    The output should include 'testLshwInstalled:Start'
    if [ "$6" -ne 0 ]; then
      The stderr should include 'testLshwInstalled:Error: lshw is not installed'
    fi
  End
End

Describe 'eMudhra root removal'
  BeforeAll "eval \"\$(sed -n '/^testEmudhraRootRemoval()/,/^}/p' vhdbuilder/packer/test/linux-vhd-content-test.sh)\""
  err() { echo "$1:Error: $2" >&2; }
  openssl() {
    if [ "$1" = crl2pkcs7 ]; then
      printf 'subject=CN = %s\n' "$CONTROL" "$ROOT"
      return "$READ_STATUS"
    fi
    cat
  }
  Parameters
    'DigiCert Global Root G2' '' 0 /dev/null 0
    'DigiCert Global Root G2' 'emSign ECC Root CA - G3' 0 /dev/null 1
    'DigiCert Global Root G2' 'AAA Certificate Services' 0 /dev/null 1
    '' '' 0 /dev/null 1
    'DigiCert Global Root G2' '' 1 /dev/null 1
    'DigiCert Global Root G2' '' 0 "${SHELLSPEC_WORKDIR}/absent-ca-bundle" 1
  End
  It "checks root '$2', read status $3 and bundle $4"
    CONTROL="$1" ROOT="$2" READ_STATUS="$3"
    When call testEmudhraRootRemoval "$4"
    The status should equal "$5"
    if [ "$5" -ne 0 ]; then
      The stderr should include 'testEmudhraRootRemoval:Error:'
    fi
  End
End

Describe 'Linux content-test legacy parameters'
  read_legacy_parameters() {
    eval "$(sed -n '/^OS_VERSION=/,/^AGENTBAKER_REPOSITORY_URL=/p' vhdbuilder/packer/test/linux-vhd-content-test.sh)"
    printf '<%s>\n' "$OS_VERSION" "$ENABLE_FIPS" "$OS_SKU" "$GIT_BRANCH" \
      "$IMG_SKU" "$FEATURE_FLAGS" "$GIT_COMMIT_HASH" "$AGENTBAKER_REPOSITORY_URL"
  }

  Parameters
    ''
    'https://github.com/example/AgentBaker.git'
  End

  It 'accepts unprefixed values and retains the repository URL default'
    arguments=(22.04 false Ubuntu refs/heads/main 22_04-lts-gen2 cvm commit)
    if [ -n "$1" ]; then arguments+=("$1"); fi
    expected_output=$(printf '<%s>\n' "${arguments[@]:0:7}" "${1:-https://github.com/Azure/AgentBaker.git}")

    When call read_legacy_parameters "${arguments[@]}"
    The status should be success
    The output should equal "$expected_output"
  End
End

Describe 'parseAutologinSessions helper function'
  # Extract only the function definition using sed - clean approach!
  BeforeAll "eval \"\$(sed -n '/^parseAutologinSessions()/,/^}/p' './vhdbuilder/packer/test/linux-vhd-content-test.sh')\""

  Describe 'parseAutologinSessions'
    It 'returns empty when no sessions exist'
      loginctl() {
        if [ "$1" = "list-sessions" ]; then
          echo ""
        fi
      }
      When call parseAutologinSessions
      The output should equal ""
    End

    It 'returns empty when only SSH sessions exist (Remote=yes)'
      loginctl() {
        case "$1" in
          "list-sessions")
            echo "1 1000 user seat0"
            ;;
          "show-session")
            cat <<EOF
Remote=yes
Service=sshd
Type=tty
EOF
            ;;
        esac
      }
      When call parseAutologinSessions
      The output should equal ""
    End

    It 'returns session ID when console autologin session found (Remote=no + Service=login)'
      loginctl() {
        case "$1" in
          "list-sessions")
            echo "42 1000 core seat0"
            ;;
          "show-session")
            cat <<EOF
Remote=no
Service=login
Type=tty
EOF
            ;;
        esac
      }
      When call parseAutologinSessions
      The output should equal "42"
    End

    It 'returns multiple session IDs when multiple autologin sessions exist'
      loginctl() {
        case "$1" in
          "list-sessions")
            cat <<EOF
1 1000 user seat0
2 1001 core seat1
3 1002 admin seat2
EOF
            ;;
          "show-session")
            cat <<EOF
Remote=no
Service=login
Type=tty
EOF
            ;;
        esac
      }
      When call parseAutologinSessions
      The line 1 of output should equal "1"
      The line 2 of output should equal "2"
      The line 3 of output should equal "3"
    End

    It 'returns only autologin sessions when mixed with SSH sessions'
      loginctl() {
        case "$1" in
          "list-sessions")
            cat <<EOF
1 1000 user seat0
2 1001 core pts/0
3 1002 admin seat1
EOF
            ;;
          "show-session")
            case "$2" in
              "1")
                cat <<EOF
Remote=no
Service=login
Type=tty
EOF
                ;;
              "2")
                cat <<EOF
Remote=yes
Service=sshd
Type=tty
EOF
                ;;
              "3")
                cat <<EOF
Remote=no
Service=login
Type=tty
EOF
                ;;
            esac
            ;;
        esac
      }
      When call parseAutologinSessions
      The line 1 of output should equal "1"
      The line 2 of output should equal "3"
    End

    It 'detects format changes when both Remote and Service fields are missing'
      loginctl() {
        case "$1" in
          "list-sessions")
            echo "99 1000 user seat0"
            ;;
          "show-session")
            # Missing both Remote= and Service= fields - format changed!
            cat <<EOF
Type=tty
State=active
EOF
            ;;
        esac
      }
      When call parseAutologinSessions
      The output should equal "PARSE_ERROR:99"
      The error should include "Cannot parse loginctl output"
      The error should include "format may have changed"
    End

    It 'handles sessions with only Remote field present (partial data)'
      loginctl() {
        case "$1" in
          "list-sessions")
            echo "98 1000 user seat0"
            ;;
          "show-session")
            cat <<EOF
Remote=yes
Type=tty
EOF
            ;;
        esac
      }
      When call parseAutologinSessions
      The output should equal ""
    End

    It 'handles sessions with only Service field present (partial data)'
      loginctl() {
        case "$1" in
          "list-sessions")
            echo "97 1000 user seat0"
            ;;
          "show-session")
            cat <<EOF
Service=login
Type=tty
EOF
            ;;
        esac
      }
      When call parseAutologinSessions
      The output should equal ""
    End


    It 'detects when loginctl show-session fails or returns empty'
      loginctl() {
        case "$1" in
          "list-sessions")
            echo "99 1000 user seat0"
            ;;
          "show-session")
            # Simulate failure - returns empty output
            return 1
            ;;
        esac
      }
      When call parseAutologinSessions
      The output should equal "PARSE_ERROR:99"
      The error should include "Command may have failed"
    End
  End
End

Describe 'Inspektor Gadget version helper functions'
  BeforeAll "eval \"\$(sed -n '/^extractIgUpstreamVersion()/,/^}/p;/^igPackageVersionsShareUpstreamVersion()/,/^}/p' './vhdbuilder/packer/test/linux-vhd-content-test.sh')\""

  Describe 'extractIgUpstreamVersion'
    It 'extracts the upstream version from an Ubuntu package version'
      When call extractIgUpstreamVersion "0.51.0-ubuntu24.04u4"
      The output should equal "0.51.0"
    End

    It 'extracts the upstream version from an Azure Linux package version'
      When call extractIgUpstreamVersion "0.51.0-4.azl3"
      The output should equal "0.51.0"
    End

    It 'fails for an unparsable package version'
      When call extractIgUpstreamVersion "not-a-version"
      The status should equal 1
      The output should equal ""
    End
  End

  Describe 'igPackageVersionsShareUpstreamVersion'
    It 'accepts matching upstream versions with different distro revisions'
      When call igPackageVersionsShareUpstreamVersion "0.51.0-4.azl3" "0.51.0-1.azl3"
      The status should equal 0
    End

    It 'rejects different upstream versions'
      When call igPackageVersionsShareUpstreamVersion "0.51.1-1.azl3" "0.51.0-1.azl3"
      The status should equal 1
    End
  End
End

Describe 'testCronPermissions invocation'
  BeforeAll "eval \"\$(sed -n '/^testCronPermissions()/,/^}/p' './vhdbuilder/packer/test/linux-vhd-content-test.sh')\""

  checkPathPermissions() {
    echo "checkPathPermissions:$2:$3:$4"
  }

  checkPathDoesNotExist() {
    echo "checkPathDoesNotExist:$2"
  }

  runCronPermissionsTest() {
    # Exercise argument expansion at the real call site without running the full VHD suite.
    eval "$(sed -n '/^testCronPermissions /p' './vhdbuilder/packer/test/linux-vhd-content-test.sh')"
  }

  Describe 'images exempt from cron checks'
    Parameters
      "" "AzureContainerLinux"
      "azure-linux-3-acl" "AzureContainerLinux"
      "" "Flatcar"
      "minimal" "Ubuntu"
    End

    It 'preserves the cron exemption at the call site'
      IMG_SKU="$1"
      OS_SKU="$2"

      When call runCronPermissionsTest
      The status should be success
      The output should include "testCronPermissions: Skipping cron file check"
      The output should not include "checkPathPermissions:"
      The output should not include "checkPathDoesNotExist:"
    End
  End

  It 'still checks cron paths for regular Ubuntu images'
    IMG_SKU="22_04-lts-gen2"
    OS_SKU="Ubuntu"

    When call runCronPermissionsTest
    The status should be success
    The output should include "checkPathPermissions:/etc/cron.allow:640:1"
    The output should include "checkPathPermissions:/etc/cron.hourly:600:1"
    The output should include "checkPathPermissions:/etc/crontab:600:0"
    The output should include "checkPathDoesNotExist:/etc/cron.deny"
    The output should not include "testCronPermissions: Skipping cron file check"
  End
End

Describe 'containerd.service readiness notification'
  BeforeAll "eval \"\$(sed -n '/^testContainerdServiceTypeNotify()/,/^}/p' vhdbuilder/packer/test/linux-vhd-content-test.sh)\""
  err() { echo "$1:Error: $2" >&2; }
  systemctl() {
    case "$*" in
      'show -p Type --value containerd.service') echo "$SERVICE_TYPE" ;;
      'show -p ActiveState --value containerd.service') echo "$ACTIVE_STATE" ;;
      *) return 1 ;;
    esac
  }
  Parameters
    AzureLinux notify active 0 ''
    AzureLinuxOSGuard notify active 0 ''
    Ubuntu notify active 0 ''
    AzureLinux simple active 1 'has Type=simple, expected notify'
    AzureLinux notify activating 1 'is activating, expected active after READY=1'
    AzureLinux notify failed 1 'is failed, expected active after READY=1'
    AzureContainerLinux simple inactive 0 ''
    Flatcar simple inactive 0 ''
  End
  It "checks $1 with Type=$2 and ActiveState=$3"
    OS_SKU="$1" SERVICE_TYPE="$2" ACTIVE_STATE="$3"
    When call testContainerdServiceTypeNotify
    The status should equal "$4"
    The output should include 'testContainerdServiceTypeNotify:Start'
    if [ -n "$5" ]; then
      The stderr should include "testContainerdServiceTypeNotify:Error: containerd.service $5"
    fi
  End
End
