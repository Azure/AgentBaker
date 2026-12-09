#!/usr/bin/env shellspec

Describe 'Official hotfix PR detection'
  ROOT_DIR="$(pwd)"

  setup() {
    TEST_ROOT="$(mktemp -d)"
    export TEST_ROOT
    mkdir -p "${TEST_ROOT}/bin"
    cat > "${TEST_ROOT}/bin/curl" <<'EOF'
#!/bin/sh
printf '%s\n' "$*" > "$TEST_ROOT/curl-args"
if [ "${MOCK_CURL_FAILURE:-false}" = true ]; then
  exit 22
fi
cat "$TEST_ROOT/pr.json"
EOF
    chmod +x "${TEST_ROOT}/bin/curl"
    PATH="${TEST_ROOT}/bin:${PATH}"
    export PATH
    BUILD_REASON=PullRequest
    BUILD_SOURCEBRANCH=refs/pull/42/merge
    SYSTEM_PULLREQUEST_TARGETBRANCH=refs/heads/official/v20261208
    export BUILD_REASON BUILD_SOURCEBRANCH SYSTEM_PULLREQUEST_TARGETBRANCH
    printf '%s\n' '{"number":42,"base":{"ref":"official/v20261208","repo":{"full_name":"Azure/AgentBaker"}},"labels":[{"name":"hotfix"}]}' > "${TEST_ROOT}/pr.json"
  }

  cleanup() { rm -rf "${TEST_ROOT}"; }
  detect() { bash "${ROOT_DIR}/.pipelines/scripts/detect-official-hotfix-pr.sh"; }
  BeforeEach 'setup'
  AfterEach 'cleanup'

  It 'enables validation only for a labeled official PR'
    When call detect
    The status should be success
    The output should include '##vso[task.setvariable variable=PREPUBLICATION_VALIDATION]true'
    The contents of file "${TEST_ROOT}/curl-args" should include '/pulls/42'
  End

  It 'leaves non-PR builds strict without querying GitHub'
    BUILD_REASON=Manual
    When call detect
    The status should be success
    The output should not include '##vso[task.setvariable'
    The path "${TEST_ROOT}/curl-args" should not be exist
  End

  It 'leaves a PR to a non-official branch strict without querying GitHub'
    SYSTEM_PULLREQUEST_TARGETBRANCH=refs/heads/dev
    When call detect
    The status should be success
    The output should not include '##vso[task.setvariable'
    The path "${TEST_ROOT}/curl-args" should not be exist
  End

  It 'leaves an unlabeled official PR strict'
    printf '%s\n' '{"number":42,"base":{"ref":"official/v20261208","repo":{"full_name":"Azure/AgentBaker"}},"labels":[]}' > "${TEST_ROOT}/pr.json"
    When call detect
    The status should be success
    The output should not include '##vso[task.setvariable'
  End

  It 'checks the live target even if pipeline metadata claims it is official'
    printf '%s\n' '{"number":42,"base":{"ref":"dev","repo":{"full_name":"Azure/AgentBaker"}},"labels":[{"name":"hotfix"}]}' > "${TEST_ROOT}/pr.json"
    When call detect
    The status should be success
    The output should not include '##vso[task.setvariable'
  End

  It 'checks GitHub when the pipeline target variable is unavailable'
    unset SYSTEM_PULLREQUEST_TARGETBRANCH
    When call detect
    The status should be success
    The output should include '##vso[task.setvariable variable=PREPUBLICATION_VALIDATION]true'
  End

  It 'fails if the GitHub request fails'
    MOCK_CURL_FAILURE=true
    export MOCK_CURL_FAILURE
    When call detect
    The status should be failure
  End

  It 'rejects malformed or mismatched PR metadata'
    printf '%s\n' '{"number":43,"base":{"ref":"official/v20261208","repo":{"full_name":"Azure/AgentBaker"}},"labels":[{"name":"hotfix"}]}' > "${TEST_ROOT}/pr.json"
    When call detect
    The status should be failure
    The stderr should include 'Invalid GitHub PR metadata'
  End

  It 'rejects a malformed source branch'
    BUILD_SOURCEBRANCH='refs/pull/not-a-number/merge'
    When call detect
    The status should be failure
    The stderr should include 'Cannot identify GitHub PR'
  End
End
