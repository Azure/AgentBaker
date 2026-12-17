#!/usr/bin/env shellspec

Describe 'Linux Packer builder VM creation tags'
  validate_creation_tags() {
    jq -e '
      [.builders[] | select(.type == "azure-arm" and .os_type == "Linux")] |
      length > 0 and all(.[];
        .azure_tags.ExcludeMdeAutoProvisioning == "true"
      )
    ' "$1"
  }

  Parameters:dynamic
    for template in vhdbuilder/packer/vhd-image-builder-*.json; do
      %data "$template"
    done
  End

  It "excludes MDE auto-provisioning at VM creation in $1"
    When call validate_creation_tags "$1"
    The status should be success
    The output should equal true
  End
End
