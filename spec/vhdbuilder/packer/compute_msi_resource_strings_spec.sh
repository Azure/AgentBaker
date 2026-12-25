#!/bin/bash

# Tests for compute_msi_resource_strings function from produce-packer-settings-functions.sh

Describe 'compute_msi_resource_strings function'
  Include './vhdbuilder/packer/produce-packer-settings-functions.sh'

  setup_environment() {
    unset OS_TYPE WINDOWS_SKU CDIR REQUIRE_PRIVATE_WINDOWS_PATCH
    unset AZURE_MSI_RESOURCE_STRING
    unset PRIVATE_PACKAGES_URL
    unset WINDOWS_PRIVATE_PACKAGES_URL
    unset WINDOWS_BASE_IMAGE_URL
    unset WINDOWS_CONTAINERIMAGE_JSON_URL
    unset COMPONENTS_JSON
    unset msi_resource_strings
  }

  BeforeEach 'setup_environment'

  AfterAll 'rm -rf ./.shellspec-scratch'

  write_components_json() {
    # $1: "true" to write a package with windowsDownloadRequiresAzCopy=true, anything else for none
    # Written under the repo tree (not /tmp) so this works even with a snap-confined jq install
    # that can't read outside the home/repo tree.
    mkdir -p "./.shellspec-scratch"
    COMPONENTS_JSON="./.shellspec-scratch/components-$$-${RANDOM}.json"
    if [ "$1" = "true" ]; then
      cat > "$COMPONENTS_JSON" <<'EOF'
{
  "Packages": [
    {
      "windowsDownloadLocation": "c:\\akse-cache\\private\\",
      "downloadURIs": {
        "windows": {
          "default": {
            "versionsV2": [{"latestVersion": "1.0.0"}],
            "downloadURL": "https://privatestorageaccount.blob.core.windows.net/c/f-v${version}.zip",
            "windowsDownloadRequiresAzCopy": true
          }
        }
      }
    }
  ]
}
EOF
    else
      cat > "$COMPONENTS_JSON" <<'EOF'
{
  "Packages": [
    {
      "windowsDownloadLocation": "c:\\akse-cache\\public\\",
      "downloadURIs": {
        "windows": {
          "default": {
            "versionsV2": [{"latestVersion": "1.0.0"}],
            "downloadURL": "https://acs-mirror.azureedge.net/f-v${version}.zip"
          }
        }
      }
    }
  ]
}
EOF
    fi
  }

  Describe 'Windows patch identity'
    patch_setup() {
      OS_TYPE=Windows
      WINDOWS_SKU=target
      AZURE_MSI_RESOURCE_STRING=/subscriptions/test/resourceGroups/example/providers/Microsoft.ManagedIdentity/userAssignedIdentities/reader
      write_components_json false
      CDIR=$(dirname "$COMPONENTS_JSON")
      mkdir -p "$CDIR/windows"
      jq -n '{WindowsBaseVersions:{target:{patches_to_apply:[
        {id:"KB123",url:"https://example.invalid/test.msu",windowsDownloadRequiresAzCopy:true,sha256:("a"*64)}
      ]},other:{patches_to_apply:[]}}}' > "$CDIR/windows/windows_settings.json"
    }
    BeforeEach patch_setup

    update_settings() {
      local settings="$CDIR/windows/windows_settings.json"
      jq "$1" "$settings" > "$settings.tmp" && mv "$settings.tmp" "$settings"
    }

    Context 'invalid overrides'
      Parameters
        'missing ID' 'del(.WindowsBaseVersions.target.patches_to_apply[0].id)'
        'empty array ID' '.WindowsBaseVersions.target.patches_to_apply[0].id = []'
        'invalid ID in another SKU' '.WindowsBaseVersions.other.patches_to_apply = [{id:"KB",url:"https://example.invalid/public.msu"}]'
        'same URL without either marker' '.WindowsBaseVersions.other.patches_to_apply = [{id:"KB123",url:"https://example.invalid/test.msu"}]'
        'digest without flag' 'del(.WindowsBaseVersions.target.patches_to_apply[0].windowsDownloadRequiresAzCopy)'
        'digest with false flag' '.WindowsBaseVersions.target.patches_to_apply[0].windowsDownloadRequiresAzCopy = false'
        'private patch without digest' 'del(.WindowsBaseVersions.target.patches_to_apply[0].sha256)'
        'unmarked blob' '.WindowsBaseVersions.other.patches_to_apply = [{id:"KB456",url:"https://example.blob.core.windows.net/c/x.msu"}]'
      End
      It "rejects $1 before Packer even without the requirement switch"
        update_settings "$2"
        When call compute_msi_resource_strings msi_resource_strings
        The status should be failure
        The error should eq 'Invalid Windows patch settings: check KB IDs, URLs, download flags and digests across all SKUs'
      End
    End
    It 'allows the same private source across SKUs and a public patch alongside it'
      update_settings '.WindowsBaseVersions.other.patches_to_apply = .WindowsBaseVersions.target.patches_to_apply |
        .WindowsBaseVersions.target.patches_to_apply += [{id:"KB456",url:"https://example.invalid/public.msu"}]'
      REQUIRE_PRIVATE_WINDOWS_PATCH=True
      When call compute_msi_resource_strings msi_resource_strings
      The status should be success
      The variable msi_resource_strings[0] should eq "$AZURE_MSI_RESOURCE_STRING"
    End
    It 'rejects whitespace in a managed identity resource ID'
      AZURE_MSI_RESOURCE_STRING='/subscriptions/invalid id'
      When call compute_msi_resource_strings msi_resource_strings
      The status should be failure
      The error should include 'requires AZURE_MSI_RESOURCE_STRING'
    End
    It 'attaches the identity for the selected SKU even with no private components'
      When call compute_msi_resource_strings msi_resource_strings
      The status should be success
      The variable msi_resource_strings[0] should eq "$AZURE_MSI_RESOURCE_STRING"
    End
    It 'fails before Packer without a configured identity'
      unset AZURE_MSI_RESOURCE_STRING
      When call compute_msi_resource_strings msi_resource_strings
      The status should be failure
      The error should include 'requires AZURE_MSI_RESOURCE_STRING'
    End
    It 'does not attach for a different SKU'
      WINDOWS_SKU=other
      When call compute_msi_resource_strings msi_resource_strings
      The status should be success
      The output should include 'Skipping UAMI assignment'
    End
    It 'refuses stock settings when a private override is expected'
      WINDOWS_SKU=other
      REQUIRE_PRIVATE_WINDOWS_PATCH=True
      When call compute_msi_resource_strings msi_resource_strings
      The status should be failure
      The error should include 'Expected a private Windows patch'
    End
    It 'does not consider Windows patches on Linux'
      OS_TYPE=Linux
      When call compute_msi_resource_strings msi_resource_strings
      The status should be success
      The output should include 'Skipping UAMI assignment'
    End
  End

  Describe 'no components.json signal, no legacy env vars'
    It 'leaves msi_resource_strings empty even when AZURE_MSI_RESOURCE_STRING is set'
      AZURE_MSI_RESOURCE_STRING="/subscriptions/x/resourceGroups/y/providers/.../uami"
      write_components_json "false"
      When call compute_msi_resource_strings msi_resource_strings
      The status should be success
      The value "${#msi_resource_strings[@]}" should eq "0"
      The output should include "Skipping UAMI assignment"
    End

    It 'leaves msi_resource_strings empty when AZURE_MSI_RESOURCE_STRING is unset, regardless of the flag'
      unset AZURE_MSI_RESOURCE_STRING
      write_components_json "true"
      When call compute_msi_resource_strings msi_resource_strings
      The status should be success
      The value "${#msi_resource_strings[@]}" should eq "0"
      The output should include "Skipping UAMI assignment"
    End
  End

  Describe 'windowsDownloadRequiresAzCopy=true in components.json'
    It 'populates msi_resource_strings when AZURE_MSI_RESOURCE_STRING is set'
      AZURE_MSI_RESOURCE_STRING="/subscriptions/x/resourceGroups/y/providers/.../uami"
      write_components_json "true"
      When call compute_msi_resource_strings msi_resource_strings
      The status should be success
      The variable msi_resource_strings[0] should eq "$AZURE_MSI_RESOURCE_STRING"
      The output should be present
      The output should include "Assigning UAMI to Packer VM"
    End
  End

  Describe 'legacy env vars still work on their own (regression check)'
    It 'populates msi_resource_strings for PRIVATE_PACKAGES_URL alone'
      AZURE_MSI_RESOURCE_STRING="/subscriptions/x/resourceGroups/y/providers/.../uami"
      PRIVATE_PACKAGES_URL="https://example.com/private.tar"
      write_components_json "false"
      When call compute_msi_resource_strings msi_resource_strings
      The status should be success
      The variable msi_resource_strings[0] should eq "$AZURE_MSI_RESOURCE_STRING"
      The output should be present
    End

    It 'populates msi_resource_strings for WINDOWS_PRIVATE_PACKAGES_URL alone'
      AZURE_MSI_RESOURCE_STRING="/subscriptions/x/resourceGroups/y/providers/.../uami"
      WINDOWS_PRIVATE_PACKAGES_URL="https://example.com/win-private.zip"
      write_components_json "false"
      When call compute_msi_resource_strings msi_resource_strings
      The status should be success
      The variable msi_resource_strings[0] should eq "$AZURE_MSI_RESOURCE_STRING"
      The output should be present
    End

    It 'populates msi_resource_strings for WINDOWS_BASE_IMAGE_URL alone'
      AZURE_MSI_RESOURCE_STRING="/subscriptions/x/resourceGroups/y/providers/.../uami"
      WINDOWS_BASE_IMAGE_URL="https://example.com/base.vhd"
      write_components_json "false"
      When call compute_msi_resource_strings msi_resource_strings
      The status should be success
      The variable msi_resource_strings[0] should eq "$AZURE_MSI_RESOURCE_STRING"
      The output should be present
    End

    It 'populates msi_resource_strings for WINDOWS_CONTAINERIMAGE_JSON_URL alone'
      AZURE_MSI_RESOURCE_STRING="/subscriptions/x/resourceGroups/y/providers/.../uami"
      WINDOWS_CONTAINERIMAGE_JSON_URL="https://example.com/images.json"
      write_components_json "false"
      When call compute_msi_resource_strings msi_resource_strings
      The status should be success
      The variable msi_resource_strings[0] should eq "$AZURE_MSI_RESOURCE_STRING"
      The output should be present
    End
  End

  Describe 'missing components.json file'
    It 'does not error and treats it as no AzCopy signal present'
      AZURE_MSI_RESOURCE_STRING="/subscriptions/x/resourceGroups/y/providers/.../uami"
      COMPONENTS_JSON="./.shellspec-scratch/does-not-exist-$$-${RANDOM}.json"
      When call compute_msi_resource_strings msi_resource_strings
      The status should be success
      The value "${#msi_resource_strings[@]}" should eq "0"
      The output should include "Skipping UAMI assignment"
    End
  End
End
