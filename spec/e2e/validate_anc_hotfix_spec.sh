#!/usr/bin/env shellspec

Describe 'ANC hotfix validation'
  setup() {
    TEST_ROOT="$(mktemp -d)"
    export TEST_ROOT
    sed "s|/opt/azure/containers|${TEST_ROOT}/containers|g" \
      e2e/scenario/validate_anc_hotfix.sh > "${TEST_ROOT}/validate.sh"
    mkdir -p "${TEST_ROOT}/containers"
    cat > "${TEST_ROOT}/containers/aks-node-controller" <<'EOF'
#!/bin/sh
echo 202612.08.0
EOF
    chmod +x "${TEST_ROOT}/containers/aks-node-controller"
    printf '%s\n' '{"hotfixes":{"202612.08":"202612.08.1"}}' > "${TEST_ROOT}/containers/aks-node-controller-hotfix.json"
  }

  cleanup() { rm -rf "${TEST_ROOT}"; }
  validate() { bash "${TEST_ROOT}/validate.sh" "${1:-false}"; }
  install_hotfix() {
    printf '#!/bin/sh\nprintf "%%s\\n" "%s"\n' "$1" > "${TEST_ROOT}/containers/aks-node-controller-hotfix"
    chmod +x "${TEST_ROOT}/containers/aks-node-controller-hotfix"
  }
  BeforeEach 'setup'
  AfterEach 'cleanup'

  It 'requires an installed hotfix in strict mode by default'
    When call validate
    The status should be failure
    The stderr should include 'missing or not executable'
  End

  It 'requires an executable hotfix in strict mode'
    touch "${TEST_ROOT}/containers/aks-node-controller-hotfix"
    When call validate false
    The status should be failure
    The stderr should include 'missing or not executable'
  End

  It 'skips a missing hotfix in pre-publication mode without claiming delivery'
    When call validate true
    The status should be success
    The output should include 'delivery is not verified'
  End

  It 'skips a non-executable hotfix in pre-publication mode'
    touch "${TEST_ROOT}/containers/aks-node-controller-hotfix"
    When call validate true
    The status should be success
    The output should include 'not executable'
  End

  It 'also skips a different requested patch in pre-publication mode'
    printf '%s\n' '{"hotfixes":{"202612.08":"202612.08.7"}}' > "${TEST_ROOT}/containers/aks-node-controller-hotfix.json"
    When call validate true
    The status should be success
    The output should include 'hotfix 202612.08.7'
  End

  It 'accepts the exact installed version in strict mode'
    install_hotfix '202612.08.1'
    When call validate false
    The status should be success
    The output should include 'hotfix ANC=202612.08.1'
  End

  It 'accepts the exact installed version in pre-publication mode'
    install_hotfix '202612.08.1'
    When call validate true
    The status should be success
    The output should include 'hotfix ANC=202612.08.1'
  End

  It 'rejects malformed configuration in pre-publication mode'
    printf '%s\n' '{"hotfixes":{"202612.08":42}}' > "${TEST_ROOT}/containers/aks-node-controller-hotfix.json"
    When call validate true
    The status should be failure
    The stderr should include 'Invalid hotfix config'
  End

  It 'rejects a malformed target in pre-publication mode'
    printf '%s\n' '{"hotfixes":{"202612.08":"bad-version"}}' > "${TEST_ROOT}/containers/aks-node-controller-hotfix.json"
    When call validate true
    The status should be failure
    The stderr should include 'Unrecognized hotfix target'
  End

  It 'rejects an incorrect installed hotfix in pre-publication mode'
    install_hotfix '202612.08.2'
    When call validate true
    The status should be failure
    The stderr should include 'actual hotfix=202612.08.2'
  End

  It 'rejects an unreadable installed version in pre-publication mode'
    printf '#!/bin/sh\nexit 1\n' > "${TEST_ROOT}/containers/aks-node-controller-hotfix"
    chmod +x "${TEST_ROOT}/containers/aks-node-controller-hotfix"
    When call validate true
    The status should be failure
    The stderr should include 'Cannot read hotfix ANC version'
  End

  It 'treats other mode values as strict when the hotfix is missing'
    When call validate yes
    The status should be failure
    The stderr should include 'missing or not executable'
  End

  It 'treats uppercase True as strict'
    When call validate True
    The status should be failure
    The stderr should include 'missing or not executable'
  End

  It 'accepts a correct installed hotfix with another mode value'
    install_hotfix '202612.08.1'
    When call validate yes
    The status should be success
    The output should include 'hotfix ANC=202612.08.1'
  End
End
