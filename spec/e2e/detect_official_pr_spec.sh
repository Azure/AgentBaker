#!/usr/bin/env shellspec

Describe 'Official branch PR detection'
  ROOT_DIR="$(pwd)"

  setup() {
    BUILD_REASON=PullRequest
    SYSTEM_PULLREQUEST_TARGETBRANCH=refs/heads/official/v20261208
    export BUILD_REASON SYSTEM_PULLREQUEST_TARGETBRANCH
  }

  detect() { sh "${ROOT_DIR}/.pipelines/scripts/detect-official-pr.sh"; }
  BeforeEach 'setup'

  It 'enables validation for official PRs'
    When call detect
    The status should be success
    The output should include '##vso[task.setvariable variable=PREPUBLICATION_VALIDATION]true'
    The output should include '##vso[task.logissue type=warning]Pre-publication mode permits a missing hotfix binary. After PMC publication, AgentBaker E2E runs; verify delivery of the intended version separately.'
  End

  It 'accepts an official target without the refs prefix'
    SYSTEM_PULLREQUEST_TARGETBRANCH=official/v20261208
    When call detect
    The status should be success
    The output should include '##vso[task.setvariable variable=PREPUBLICATION_VALIDATION]true'
    The output should include '##vso[task.logissue type=warning]Pre-publication mode permits a missing hotfix binary. After PMC publication, AgentBaker E2E runs; verify delivery of the intended version separately.'
  End

  It 'leaves non-PR builds strict even on an official branch'
    BUILD_REASON=Manual
    When call detect
    The status should be success
    The output should not include '##vso[task.setvariable'
  End

  It 'leaves non-official PRs strict'
    SYSTEM_PULLREQUEST_TARGETBRANCH=refs/heads/dev
    When call detect
    The status should be success
    The output should not include '##vso[task.setvariable'
  End

  It 'fails explicitly when the PR target is unavailable'
    unset SYSTEM_PULLREQUEST_TARGETBRANCH
    When call detect
    The status should be failure
    The stderr should include 'Cannot determine PR target branch'
  End

  It 'does not treat an empty official branch name as valid'
    SYSTEM_PULLREQUEST_TARGETBRANCH=refs/heads/official/
    When call detect
    The status should be success
    The output should not include '##vso[task.setvariable'
  End
End
