#!/usr/bin/env shellspec

Describe 'ACL CVM Packer settings'
  setup() {
    TEST_ROOT="${SHELLSPEC_TMPBASE}/build-acl-cvm"
    MOCK_BIN="${TEST_ROOT}/bin"
    BASE_TEMPLATE="${TEST_ROOT}/acl.json"
    CAPTURED_TEMPLATE="${TEST_ROOT}/acl-cvm.json"
    rm -rf "$TEST_ROOT"
    mkdir -p "$MOCK_BIN"
    cat > "$BASE_TEMPLATE" <<'EOF'
{"builders":[{"type":"azure-arm","shared_image_gallery_destination":{"image_name":"acl"}}],"provisioners":[{"type":"shell","inline":["true"]}]}
EOF
    cat > "${MOCK_BIN}/packer" <<'EOF'
#!/bin/sh
for argument in "$@"; do
  template=$argument
done
cp "$template" "$CAPTURED_TEMPLATE"
exit "${PACKER_EXIT_CODE:-0}"
EOF
    chmod +x "${MOCK_BIN}/packer"
    export CAPTURED_TEMPLATE
    PATH="${MOCK_BIN}:${PATH}"
    export PATH
  }

  BeforeEach 'setup'

  build_and_validate_cvm_template() {
    cp "$ACL_PACKER_TEMPLATE" "${TEST_ROOT}/original.json" &&
      make --no-print-directory -f packer.mk build-packer \
        ARCHITECTURE=X86_64 HYPERV_GENERATION=V2 OS_SKU=AzureContainerLinux FEATURE_FLAGS=cvm &&
      cmp "$ACL_PACKER_TEMPLATE" "${TEST_ROOT}/original.json" &&
      jq -e '
        (.builders[0].managed_image_name == "{{user `sig_image_name`}}-{{user `captured_sig_version`}}") and
        (.builders[0].managed_image_resource_group_name == "{{user `resource_group_name`}}") and
        (.builders[0] | has("secure_boot_enabled") | not) and
        (.builders[0] | has("vtpm_enabled") | not) and
        (.builders[0] | has("security_type") | not) and
        (.builders[0] | has("security_encryption_type") | not) and
        (.builders[0].shared_image_gallery_destination | has("confidential_vm_image_encryption_type") | not) and
        (.builders[0].shared_image_gallery_destination | has("specialized") | not) and
        .provisioners == [{"type":"shell","inline":["true"]}]
      ' "$CAPTURED_TEMPLATE" >/dev/null
  }

  It 'publishes via a managed image without changing security settings or provisioners'
    ACL_PACKER_TEMPLATE="$BASE_TEMPLATE"
    export ACL_PACKER_TEMPLATE
    When call build_and_validate_cvm_template
    The status should be success
    The output should include "Using pre-CPS ACL image settings derived from $BASE_TEMPLATE"
  End

  validate_candidate_cvm_template() {
    build_and_validate_cvm_template &&
      jq -e '.builders[0].azure_tags["abe2e-ignore"] == "true"' "$CAPTURED_TEMPLATE" >/dev/null
  }

  It 'tags CVM and CVM FIPS candidates before Packer while preserving managed-image settings'
    ACL_PACKER_TEMPLATE="$BASE_TEMPLATE"
    ACL_CANDIDATE_IMAGE=true
    export ACL_PACKER_TEMPLATE ACL_CANDIDATE_IMAGE
    When call validate_candidate_cvm_template
    The status should be success
    The output should include "Using pre-CPS ACL image settings derived from $BASE_TEMPLATE"
    The output should include 'Building ACL candidate with abe2e-ignore=true at creation'
  End

  build_and_validate_trusted_launch_template() {
    jq '.builders[0] += {
      "security_type": "TrustedLaunch",
      "secure_boot_enabled": true,
      "vtpm_enabled": true
    }' "$BASE_TEMPLATE" > "${TEST_ROOT}/trusted-launch.json" &&
      cp "${TEST_ROOT}/trusted-launch.json" "${TEST_ROOT}/original.json" &&
      ACL_PACKER_TEMPLATE="${TEST_ROOT}/trusted-launch.json" \
        make --no-print-directory -f packer.mk build-packer \
          ARCHITECTURE=X86_64 HYPERV_GENERATION=V2 OS_SKU=AzureContainerLinux FEATURE_FLAGS=cvm &&
      cmp "${TEST_ROOT}/trusted-launch.json" "${TEST_ROOT}/original.json" &&
      jq -e --slurpfile original "${TEST_ROOT}/original.json" '
        . == ($original[0] |
          if env.ACL_CANDIDATE_IMAGE == "true"
          then .builders[0].azure_tags["abe2e-ignore"] = "true"
          else . end)
      ' "$CAPTURED_TEMPLATE" >/dev/null
  }

  It 'keeps Trusted Launch CVM builds on gallery capture without incompatible managed-image settings'
    When call build_and_validate_trusted_launch_template
    The status should be success
    The output should include 'Using Trusted Launch ACL image settings'
  End

  It 'tags Trusted Launch CVM candidates without adding incompatible managed-image settings'
    ACL_CANDIDATE_IMAGE=true
    export ACL_CANDIDATE_IMAGE
    When call build_and_validate_trusted_launch_template
    The status should be success
    The output should include 'Using Trusted Launch ACL image settings'
    The output should include 'Building ACL candidate with abe2e-ignore=true at creation'
  End

  It 'propagates a Packer failure when both CVM and candidate settings are applied'
    ACL_CANDIDATE_IMAGE=true
    PACKER_EXIT_CODE=17
    export ACL_CANDIDATE_IMAGE PACKER_EXIT_CODE
    When run bash vhdbuilder/packer/build-acl.sh "$BASE_TEMPLATE" --cvm
    The status should equal 17
    The output should include "Using pre-CPS ACL image settings derived from $BASE_TEMPLATE"
    The output should include 'Building ACL candidate with abe2e-ignore=true at creation'
  End

  validate_cvm_mglru_upload() {
    bash ./vhdbuilder/packer/build-acl.sh "$ACL_PACKER_TEMPLATE" --cvm &&
      jq -e '[.provisioners[] | select(.type == "file" and
        .source == "parts/linux/cloud-init/artifacts/aks-mglru.conf" and
        .destination == "/home/packer/aks-mglru.conf")] | length == 1' \
        "$CAPTURED_TEMPLATE" >/dev/null
  }

  It 'inherits the MGLRU rule upload from the production ACL template'
    ACL_PACKER_TEMPLATE=vhdbuilder/packer/vhd-image-builder-acl.json
    export ACL_PACKER_TEMPLATE
    When call validate_cvm_mglru_upload
    The status should be success
    The output should include "Using pre-CPS ACL image settings derived from $ACL_PACKER_TEMPLATE"
  End

  It 'keeps the production Packer destination generalized and uses generalized ACL CVM deployment flags'
    # These assertions intentionally match literal Packer and shell expressions.
    # shellcheck disable=SC2016
    When call sh -c '
      jq -e '\''
        .variables.sig_image_name == "{{env `SIG_IMAGE_NAME`}}" and
        .builders[0].shared_image_gallery_destination.image_name == "{{user `sig_image_name`}}" and
        (.builders[0].shared_image_gallery_destination | has("specialized") | not)
      '\'' vhdbuilder/packer/vhd-image-builder-acl.json >/dev/null &&
      grep -F -- '\''--security-type ConfidentialVM --enable-secure-boot true --enable-vtpm true --os-disk-security-encryption-type VMGuestStateOnly'\'' vhdbuilder/packer/test/run-test.sh >/dev/null &&
      grep -F '\''if [ "${OS_SKU:-}" != "AzureContainerLinux" ]; then'\'' vhdbuilder/packer/test/run-test.sh >/dev/null &&
      grep -F '\''TARGET_COMMAND_STRING+=" --specialized true"'\'' vhdbuilder/packer/test/run-test.sh >/dev/null &&
      grep -F '\''TEST_VM_USER_DATA_ARGS=(--user-data "@./vhdbuilder/packer/acl-customdata.json")'\'' vhdbuilder/packer/test/run-test.sh >/dev/null &&
      grep -F -- '\''--security-type ConfidentialVM --enable-secure-boot true --enable-vtpm true --os-disk-security-encryption-type VMGuestStateOnly'\'' vhdbuilder/packer/vhd-scanning.sh >/dev/null &&
      grep -F '\''if [ "${OS_SKU:-}" != "AzureContainerLinux" ]; then'\'' vhdbuilder/packer/vhd-scanning.sh >/dev/null &&
      grep -F '\''VM_OPTIONS+=" --specialized true"'\'' vhdbuilder/packer/vhd-scanning.sh >/dev/null
    '
    The status should be success
  End
End
