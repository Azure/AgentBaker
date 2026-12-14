#!/usr/bin/env shellspec

Describe 'ANC hotfix validation'
  setup() {
    TEST_ROOT="$(mktemp -d)"
    export TEST_ROOT
    sed "s|/opt/azure/containers|${TEST_ROOT}/containers|g" \
      e2e/scenario/validate_anc_hotfix.sh > "${TEST_ROOT}/validate.sh"
    mkdir -p "${TEST_ROOT}/containers"
    printf '#!/bin/sh\necho 202612.10.0\n' > "${TEST_ROOT}/containers/aks-node-controller"
    chmod +x "${TEST_ROOT}/containers/aks-node-controller"
    printf '%s\n' '{"hotfixes":{"202612.10":"202612.10.1"}}' > "${TEST_ROOT}/containers/aks-node-controller-hotfix.json"
  }
  cleanup() { rm -rf "${TEST_ROOT}"; }
  validate() { bash "${TEST_ROOT}/validate.sh" "${1:-false}"; }
  install_hotfix() {
    printf '#!/bin/sh\nprintf "%%s\\n" "%s"\n' "$1" > "${TEST_ROOT}/containers/aks-node-controller-hotfix"
    chmod +x "${TEST_ROOT}/containers/aks-node-controller-hotfix"
  }
  BeforeEach 'setup'
  AfterEach 'cleanup'

  It 'fails when a hotfix is absent in strict mode'
    When call validate
    The status should be failure
    The stderr should include 'missing or not executable'
  End

  It 'fails when a hotfix is not executable in strict mode'
    touch "${TEST_ROOT}/containers/aks-node-controller-hotfix"
    When call validate false
    The status should be failure
    The stderr should include 'missing or not executable'
  End

  It 'skips an absent hotfix before publication without claiming delivery'
    When call validate true
    The status should be success
    The output should include 'delivery is not verified'
  End

  It 'skips a non-executable hotfix before publication'
    touch "${TEST_ROOT}/containers/aks-node-controller-hotfix"
    When call validate true
    The status should be success
    The output should include 'not executable'
  End

  It 'accepts the exact installed version in strict mode'
    install_hotfix '202612.10.1'
    When call validate false
    The status should be success
    The output should include 'hotfix ANC=202612.10.1'
  End

  It 'accepts the exact installed version before publication'
    install_hotfix '202612.10.1'
    When call validate true
    The status should be success
    The output should include 'hotfix ANC=202612.10.1'
  End

  It 'rejects malformed configuration before publication'
    printf '%s\n' '{"hotfixes":{"202612.10":42}}' > "${TEST_ROOT}/containers/aks-node-controller-hotfix.json"
    When call validate true
    The status should be failure
    The stderr should include 'Invalid hotfix config'
  End

  It 'rejects malformed target versions before publication'
    printf '%s\n' '{"hotfixes":{"202612.10":"bad-version"}}' > "${TEST_ROOT}/containers/aks-node-controller-hotfix.json"
    When call validate true
    The status should be failure
    The stderr should include 'Unrecognized hotfix target'
  End

  It 'rejects an incorrect installed hotfix before publication'
    install_hotfix '202612.10.2'
    When call validate true
    The status should be failure
    The stderr should include 'actual hotfix=202612.10.2'
  End

  It 'rejects an unreadable installed version before publication'
    printf '#!/bin/sh\nexit 1\n' > "${TEST_ROOT}/containers/aks-node-controller-hotfix"
    chmod +x "${TEST_ROOT}/containers/aks-node-controller-hotfix"
    When call validate true
    The status should be failure
    The stderr should include 'Cannot read hotfix ANC version'
  End

  It 'treats other values as strict'
    When call validate yes
    The status should be failure
    The stderr should include 'missing or not executable'
  End
End
