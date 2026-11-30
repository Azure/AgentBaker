#!/bin/bash

Describe 'resolve_security_type_feature'
  Include './vhdbuilder/packer/produce-packer-settings-functions.sh'

  Parameters
    False True None False TrustedLaunchSupported
    True True None False TrustedLaunch
    True False None False TrustedLaunch
    False False cvm False ConfidentialVMSupported
    False False None False Standard
    true true None false TrustedLaunch
    false true None false TrustedLaunchSupported
    False True None True TrustedLaunchAndConfidentialVmSupported
    false true None true TrustedLaunchAndConfidentialVmSupported
    True True None True TrustedLaunch
    False False None True Standard
  End

  It "resolves enabled=$1 supported=$2 flags=$3 cvmSupported=$4 to $5"
    ENABLE_TRUSTED_LAUNCH="$1"
    TRUSTED_LAUNCH_SUPPORTED="$2"
    FEATURE_FLAGS="$3"
    CONFIDENTIAL_VM_SUPPORTED="$4"

    When call resolve_security_type_feature
    The status should be success
    The variable SECURITY_TYPE_FEATURE should equal "$5"
  End
End
