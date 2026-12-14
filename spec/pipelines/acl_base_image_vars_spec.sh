#!/bin/bash
# shellcheck disable=SC2016

Describe 'ACL base-image version overrides'
  run_override() {
    local step script
    step=$(awk -v source="$1" '
      /^          - bash:/ { step = "" }
      { step = step $0 "\n" }
      $0 == "            displayName: Set SIG_SOURCE_IMAGE_VERSION (" source ", override)" {
        printf "%s", step
        found = 1
        exit
      }
      END { if (!found) exit 1 }
    ' .pipelines/templates/.acl-base-image-vars.yaml) || return
    # Check the template wiring as well as the Bash behavior.
    printf '%s\n' "$step" |
      grep -Fx '              VERSION_OVERRIDE: ${{ parameters.SIG_SOURCE_IMAGE_VERSION_OVERRIDE }}' >/dev/null || return
    script=$(printf '%s\n' "$step" | sed -n '/^          - bash: |$/,/^            env:$/ {
      /^              / { s/^              //; p; }
    }')
    VERSION_OVERRIDE="$2" bash -c "$script"
  }

  Describe 'valid versions'
    Parameters
      acg 20261105.1246473.0
      acg 0.20261023.1234357
      acldevel 20261105.1246473.0
      acldevel 0.20261023.1234357
    End
    It "preserves the numeric $1 override $2"
      When call run_override "$1" "$2"
      The status should be success
      The output should equal "##vso[task.setvariable variable=SIG_SOURCE_IMAGE_VERSION]$2"
    End
  End

  Describe 'invalid versions'
    Parameters
      acg 1.2
      acg 1.2.3.4
      acg 1.2.3-rc1
      acg "1.2.3'; printf INJECTED; #"
      acg '$(printf INJECTED)'
      acldevel 1.2
      acldevel 1.2.3.4
      acldevel 1.2.3-rc1
      acldevel "1.2.3'; printf INJECTED; #"
      acldevel '$(printf INJECTED)'
    End
    It "rejects malformed or shell-like $1 input without evaluating or logging it"
      When call run_override "$1" "$2"
      The status should equal 1
      The output should equal '##vso[task.logissue type=error]SIG_SOURCE_IMAGE_VERSION_OVERRIDE must be a numeric major.minor.patch gallery version.'
    End
  End
End

Describe 'ACL 4.0 base-image request'
  run_request() {
    local step script
    step=$(awk '
      /^          - bash:/ { step = "" }
      { step = step $0 "\n" }
      $0 == "            displayName: Request proposed ACL 4.0 base image" {
        printf "%s", step
        found = 1
        exit
      }
      END { if (!found) exit 1 }
    ' .pipelines/templates/.acl-base-image-vars.yaml) || return
    printf '%s\n' "$step" |
      grep -Fx '              VERSION_OVERRIDE: ${{ parameters.SIG_SOURCE_IMAGE_VERSION_OVERRIDE }}' >/dev/null || return
    script=$(printf '%s\n' "$step" | sed -n '/^          - bash: |$/,/^            env:$/ {
      /^              / { s/^              //; s/\${{ parameters.VARIANT }}/arm64/; p; }
    }')
    VERSION_OVERRIDE="$1" bash -c "$script"
  }

  It 'records the PR-pinned request without resolving it before checkout'
    When call run_request 4.0.2026120801
    The status should be success
    The line 1 of output should equal '##vso[task.setvariable variable=ACL40_VERSION]4.0.2026120801'
    The line 2 of output should equal '##vso[task.setvariable variable=ACL40_ARCHITECTURE]arm64'
    The line 3 of output should equal '##vso[task.setvariable variable=ACL40_RESOLVE]true'
  End

  Parameters
    empty ''
    latest latest
  End
  It "rejects the $1 request without recording it"
    When call run_request "$2"
    The status should equal 1
    The output should equal '##vso[task.logissue type=error]ACL 4.0 requires SIG_SOURCE_IMAGE_VERSION_OVERRIDE pinned in a PR as 4.0.YYYYMMDDNN.'
  End

  It 'rejects shell-like input without recording a request'
    When call run_request '$(printf INJECTED)'
    The status should equal 1
    The output should not include ACL40_RESOLVE
    The output should not include INJECTED
  End

  It 'resolves only after the build template checks out the repo'
    checkout_line=$(grep -n 'template: ./.template-override-components-json.yaml' .pipelines/templates/.builder-release-template.yaml | cut -d: -f1)
    resolve_line=$(grep -n 'inlineScript: python3 .pipelines/scripts/resolve-acl40-source.py resolve' .pipelines/templates/.builder-release-template.yaml | cut -d: -f1)
    When call test "$checkout_line" -lt "$resolve_line"
    The status should be success
    The contents of file .pipelines/templates/.acl-base-image-vars.yaml should not include 'resolve-acl40-source.py'
  End
End
