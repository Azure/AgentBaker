#!/bin/bash
# shellcheck disable=SC2329

Describe 'E2E pre-publication validation mode'
  run_mode() {
    local script
    script=$(awk '
      /^        - bash: \|$/ { script = "" }
      /^            / { script = script substr($0, 13) "\n" }
      /^          displayName: Set pre-publication validation mode$/ {
        printf "%s", script
        found = 1
        exit
      }
      END { if (!found) exit 1 }
    ' .pipelines/templates/e2e-template.yaml) || return
    if [ "$#" -gt 0 ]; then
      SYSTEM_PULLREQUEST_TARGETBRANCH="$1" bash -c "$script"
    else
      env -u SYSTEM_PULLREQUEST_TARGETBRANCH bash -c "$script"
    fi
  }

  It 'continues E2E in strict mode when PR target branch metadata is absent'
    When call run_mode
    The status should be success
    The stdout should equal ''
    The stderr should include '##vso[task.logissue type=warning]'
    The stderr should include 'continuing with strict ANC hotfix validation'
  End

  It 'continues E2E in strict mode when the PR target branch is empty'
    When call run_mode ''
    The status should be success
    The stdout should equal ''
    The stderr should include 'continuing with strict ANC hotfix validation'
  End

  Describe 'known target branches'
    Parameters
      dev
      refs/heads/dev
    End

    It "keeps strict validation for $1"
      When call run_mode "$1"
      The status should be success
      The output should equal ''
    End
  End

  Describe 'official target branches'
    Parameters
      official/20261218
      refs/heads/official/20261218
      refs/heads/OFFICIAL/20261218
    End

    It "enables pre-publication validation for $1"
      When call run_mode "$1"
      The status should be success
      The output should equal '##vso[task.setvariable variable=E2E_PREPUBLICATION_VALIDATION]true'
    End
  End
End
