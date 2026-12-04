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
