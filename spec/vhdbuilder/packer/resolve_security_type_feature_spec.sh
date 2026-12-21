#!/bin/bash

Describe 'resolve_security_type_feature'
  Include './vhdbuilder/packer/produce-packer-settings-functions.sh'

  Parameters
    True None TrustedLaunchSupported
    true None TrustedLaunchSupported
    True cvm TrustedLaunchSupported
    False cvm ConfidentialVMSupported
    False None Standard
  End

  It "resolves supported=$1 flags=$2 to $3"
    TRUSTED_LAUNCH_SUPPORTED="$1"
    FEATURE_FLAGS="$2"

    When call resolve_security_type_feature
    The status should be success
    The variable SECURITY_TYPE_FEATURE should equal "$3"
  End
End
