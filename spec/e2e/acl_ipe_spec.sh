#!/usr/bin/env shellspec

Describe 'ACL untagged IPE state'
  setup_policies() {
    policies=$(mktemp -d)
    cmdline="quiet acl.ipe.policy_sha256=$(printf '%064d' 1)"
  }
  cleanup_policies() {
    rm -f "$policies/acl_ipe_boot_policy/active" "$policies/.other/active"
    if [ -d "$policies/acl_ipe_boot_policy" ]; then rmdir "$policies/acl_ipe_boot_policy"; fi
    if [ -d "$policies/.other" ]; then rmdir "$policies/.other"; fi
    rmdir "$policies"
  }
  BeforeEach 'setup_policies'
  AfterEach 'cleanup_policies'

  check_untagged() (
    . ./e2e/scenario/validate_acl_overlayfs.sh
    acl_check_ipe_inactive "$policies" "$1"
  )

  It 'accepts an older image without a policy'
    When call check_untagged 'quiet'
    The status should be success
  End

  It 'requires the advertised boot policy to be loaded'
    When call check_untagged "$cmdline"
    The status should be failure
    The stderr should include 'acl_ipe_boot_policy'
  End

  It 'accepts a loaded but inactive policy'
    mkdir "$policies/acl_ipe_boot_policy"
    echo 0 > "$policies/acl_ipe_boot_policy/active"
    When call check_untagged "$cmdline"
    The status should be success
  End

  It 'rejects an active boot policy even if containerd fell back to overlayfs'
    mkdir "$policies/acl_ipe_boot_policy"
    echo 1 > "$policies/acl_ipe_boot_policy/active"
    When call check_untagged "$cmdline"
    The status should be failure
    The stderr should include 'active=1'
  End

  It 'rejects any other active policy even without a boot token'
    mkdir "$policies/.other"
    echo 1 > "$policies/.other/active"
    When call check_untagged 'quiet'
    The status should be failure
    The stderr should include '.other'
  End
End

Describe 'ACL signed /usr execution probe'
  setup_probe() {
    probe_dir=$(mktemp -d)
    probe="$probe_dir/true.exe"
  }
  cleanup_probe() {
    rm -f "$probe"
    rmdir "$probe_dir"
  }
  BeforeEach 'setup_probe'
  AfterEach 'cleanup_probe'

  # ShellSpec calls the probe, which invokes these command mocks indirectly.
  # shellcheck disable=SC2329
  run_probe() (
    . ./e2e/scenario/validate_acl_ipe.sh
    unshare() {
      [ "$1 $2 $3" = "--mount --propagation private" ] || return 1
      shift 3
      "$@"
    }
    mount() { [ "$usr_dev" != 42 ] && [ "$*" = "-o ro,nosuid,nodev /dev/mapper/usr /usr" ]; }
    stat() {
      case "$*" in
        '-Lc %r /dev/mapper/usr') echo 42 ;;
        '-Lc %d /usr') echo "$usr_dev" ;;
        '-Lc %d /usr/bin/true') echo "$probe_dev" ;;
        *) return 1 ;;
      esac
    }
    export -f mount stat
    export probe_dev="$1"
    export usr_dev="${2:-77}"
    ipe_run_signed_probe "$probe"
  )

  It 'runs and copies the binary on the verified device'
    When call run_probe 42
    The status should be success
    The output should match pattern '[1-9]*'
    The path "$probe" should be executable
  End

  It 'uses the existing mount when /usr is already the verified device'
    When call run_probe 42 42
    The status should be success
    The output should match pattern '[1-9]*'
  End

  It 'rejects a resolved executable on another device before copying it'
    When call run_probe 43
    The status should be failure
    The stderr should include 'not the verified /usr device'
    The path "$probe" should not be file
  End
End
