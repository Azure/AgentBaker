#!/usr/bin/env shellspec

Describe 'ANC hotfix validation'
  setup() {
    TEST_ROOT="$(mktemp -d)"
    export TEST_ROOT
    sed "s|/opt/azure/containers|${TEST_ROOT}/containers|g; s|/var/log/azure/aks-node-controller.output|${TEST_ROOT}/launcher.log|g; s|/var/log/azure/aks/provision.json|${TEST_ROOT}/provision.json|g" \
      e2e/scenario/validate_anc_hotfix.sh > "${TEST_ROOT}/validate.sh"
    mkdir -p "${TEST_ROOT}/containers"
    cat > "${TEST_ROOT}/containers/aks-node-controller" <<'EOF'
#!/bin/sh
echo 202612.08.0
EOF
    chmod +x "${TEST_ROOT}/containers/aks-node-controller"
    printf '%s\n' '{"hotfixes":{"202612.08":"202612.08.1"}}' > "${TEST_ROOT}/containers/aks-node-controller-hotfix.json"
    printf '%s\n' '{"ExitCode":"0","Error":""}' > "${TEST_ROOT}/provision.json"
    touch "${TEST_ROOT}/containers/provision.complete"
    cat > "${TEST_ROOT}/launcher.log" <<EOF
Found ANC hotfix config at ${TEST_ROOT}/containers/aks-node-controller-hotfix.json; running download-hotfix
{"time":"2026-12-09T00:48:19Z","level":"INFO","msg":"aks-node-controller hotfix download started"}
{"time":"2026-12-09T00:48:19Z","level":"INFO","msg":"downloading ANC hotfix","current":"202612.08.0","target":"202612.08.1"}
ANC download-hotfix failed; binary selection follows
Using VHD-baked binary: ${TEST_ROOT}/containers/aks-node-controller
Launching aks-node-controller with args: test
aks-node-controller completed successfully
EOF
  }

  cleanup() { rm -rf "${TEST_ROOT}"; }
  validate() { bash "${TEST_ROOT}/validate.sh" "${1:-}"; }
  install_hotfix() {
    printf '#!/bin/sh\nprintf "%%s\\n" "%s"\n' "$1" > "${TEST_ROOT}/containers/aks-node-controller-hotfix"
    chmod +x "${TEST_ROOT}/containers/aks-node-controller-hotfix"
  }
  BeforeEach 'setup'
  AfterEach 'cleanup'

  It 'requires an installed hotfix in strict mode even with successful fallback'
    When call validate
    The status should be failure
    The stderr should include 'missing or not executable'
  End

  It 'accepts the exact installed version in strict mode'
    install_hotfix '202612.08.1'
    When call validate
    The status should be success
    The output should include 'hotfix ANC=202612.08.1'
  End

  It 'accepts the exact installed version in pre-publication mode'
    install_hotfix '202612.08.1'
    When call validate '202612.08.1'
    The status should be success
    The output should include 'hotfix ANC=202612.08.1'
  End

  It 'accepts verified fallback only for the configured candidate'
    When call validate '202612.08.1'
    The status should be success
    The output should include 'successfully provisioned after download failure'
  End

  It 'does not relax another target'
    When call validate '202612.08.2'
    The status should be failure
    The stderr should include 'missing or not executable'
  End

  It 'rejects a malformed pre-publication target'
    When call validate "202612.08.1'; echo injected"
    The status should be failure
    The stderr should include 'Invalid pre-publication target'
  End

  It 'rejects a malformed pointer'
    printf '%s\n' '{"hotfixes":{"202612.08":42}}' > "${TEST_ROOT}/containers/aks-node-controller-hotfix.json"
    When call validate '202612.08.1'
    The status should be failure
    The stderr should include 'Invalid hotfix config'
  End

  It 'rejects an incorrect installed hotfix even with valid fallback evidence'
    install_hotfix '202612.08.2'
    When call validate '202612.08.1'
    The status should be failure
    The stderr should include 'actual hotfix=202612.08.2'
  End

  It 'rejects an unreadable installed hotfix version'
    printf '#!/bin/sh\nexit 1\n' > "${TEST_ROOT}/containers/aks-node-controller-hotfix"
    chmod +x "${TEST_ROOT}/containers/aks-node-controller-hotfix"
    When call validate '202612.08.1'
    The status should be failure
    The stderr should include 'Cannot read hotfix ANC version'
  End

  It 'rejects a non-executable hotfix'
    touch "${TEST_ROOT}/containers/aks-node-controller-hotfix"
    When call validate '202612.08.1'
    The status should be failure
    The stderr should include 'Non-executable hotfix'
  End

  It 'rejects evidence for a different target'
    sed -i 's/"target":"202612.08.1"/"target":"202612.08.2"/' "${TEST_ROOT}/launcher.log"
    When call validate '202612.08.1'
    The status should be failure
    The stderr should include 'No verified fail-open'
  End

  It 'rejects missing failure evidence'
    sed -i '/ANC download-hotfix failed/d' "${TEST_ROOT}/launcher.log"
    When call validate '202612.08.1'
    The status should be failure
    The stderr should include 'No verified fail-open'
  End

  It 'rejects reordered selection and failure evidence'
    sed -i '/ANC download-hotfix failed/d' "${TEST_ROOT}/launcher.log"
    printf '%s\n' 'ANC download-hotfix failed; binary selection follows' >> "${TEST_ROOT}/launcher.log"
    When call validate '202612.08.1'
    The status should be failure
    The stderr should include 'No verified fail-open'
  End

  It 'rejects a stale success followed by another attempt'
    printf '%s\n' "Found ANC hotfix config at ${TEST_ROOT}/containers/aks-node-controller-hotfix.json; running download-hotfix" >> "${TEST_ROOT}/launcher.log"
    When call validate '202612.08.1'
    The status should be failure
    The stderr should include 'No verified fail-open'
  End

  It 'rejects fallback without launcher success'
    sed -i '/aks-node-controller completed successfully/d' "${TEST_ROOT}/launcher.log"
    When call validate '202612.08.1'
    The status should be failure
    The stderr should include 'No verified fail-open'
  End

  It 'rejects failed provisioning'
    printf '%s\n' '{"ExitCode":"1","Error":"failed"}' > "${TEST_ROOT}/provision.json"
    When call validate '202612.08.1'
    The status should be failure
    The stderr should include 'Provisioning status is not successful'
  End

  It 'rejects a missing completion marker'
    rm "${TEST_ROOT}/containers/provision.complete"
    When call validate '202612.08.1'
    The status should be failure
    The stderr should include 'Provisioning did not complete'
  End
End
