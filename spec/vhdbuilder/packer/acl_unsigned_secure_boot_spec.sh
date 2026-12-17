#!/bin/bash

Describe 'Trusted Launch and Secure Boot for Linux test and scanning VMs'
  vm_options() (
    set -euo pipefail
    export OS_TYPE=Linux OS_SKU="$2" ARCHITECTURE=ARM64 FEATURE_FLAGS=None
    # Run the VM sizing and security options without creating a VM.
    unset TARGET_COMMAND_STRING VM_OPTIONS
    # shellcheck disable=SC1090
    source <(awk '
      /^VM_SIZE="Standard_D[28]ds_v5"/ { capture = 1 }
      capture { block = block $0 ORS }
      capture && /--security-type TrustedLaunch/ { found = 1 }
      found && /^fi$/ { print block; exit }
    ' "vhdbuilder/packer/$1")
    printf '%s\n' "${TARGET_COMMAND_STRING:-${VM_OPTIONS}}"
  )

  Context 'Azure Container Linux'
    Parameters
      test/run-test.sh unset true Standard_D2pds_v6
      test/run-test.sh true true Standard_D2pds_v6
      test/run-test.sh false false Standard_D2pds_v6
      vhd-scanning.sh unset true Standard_D8pds_v6
      vhd-scanning.sh true true Standard_D8pds_v6
      vhd-scanning.sh false false Standard_D8pds_v6
    End
    It "$1 with ACL_BASE_IMAGE_SIGNED=$2 uses Trusted Launch and Secure Boot=$3"
      if [ "$2" = unset ]; then
        unset ACL_BASE_IMAGE_SIGNED
      else
        export ACL_BASE_IMAGE_SIGNED="$2"
      fi
      When run vm_options "$1" AzureContainerLinux
      The status should be success
      The output should equal "--size $4 --security-type TrustedLaunch --enable-secure-boot $3 --enable-vtpm true"
    End
  End

  Context 'Azure Linux'
    Parameters
      test/run-test.sh Standard_D2pds_v5
      vhd-scanning.sh Standard_D8pds_v5
    End
    It "$1 does not enable Trusted Launch just because the image supports it"
      export TRUSTED_LAUNCH_SUPPORTED=True
      When run vm_options "$1" AzureLinux
      The status should be success
      The output should equal "--size $2"
    End
  End
End
