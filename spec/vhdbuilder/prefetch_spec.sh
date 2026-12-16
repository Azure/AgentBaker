#!/bin/bash
# shellcheck disable=SC2329

Describe 'Prefetch optimization handoff'
  resolve_optimization() {
    export BUILDER="$1" OS_SKU="$2" ARCHITECTURE="$3" FEATURE_FLAGS="$4"
    export GENERATE_PUBLISHING_INFO="$5" RUN_PREFETCH_OPTIMIZATION="$6"
    if [ "$5" = unset ]; then unset GENERATE_PUBLISHING_INFO; fi
    local script output compatible effective
    script=$(awk '
      /^  - bash: \|$/ { script = ""; collecting = 1; next }
      collecting && /^      / { script = script substr($0, 7) "\n"; next }
      /^    displayName: Determine Prefetch Optimization compatibility$/ { print script; found = 1; exit }
      /^    displayName: Build VHD$/ { exit }
      END { if (!found) exit 1 }
    ' .pipelines/templates/.builder-release-template.yaml) || return $?
    output=$(bash -eu -c "$script") || return $?
    compatible=$(printf '%s\n' "$output" | sed -n 's/^##vso\[task.setvariable variable=PREFETCH_COMPATIBLE\]//p')
    effective=$(printf '%s\n' "$output" | sed -n 's/^##vso\[task.setvariable variable=RUN_PREFETCH_OPTIMIZATION\]//p')
    printf 'compatible=%s optimization=%s\n' "$compatible" "${effective:-$RUN_PREFETCH_OPTIMIZATION}"
  }

  Parameters
    packer Ubuntu ARM64 cvm True True False False
    packer Ubuntu X86_64 cvm True True True True
    packer Ubuntu ARM64 None True True True True
    packer AzureLinux ARM64 cvm True True False False
    imagecustomizer AzureLinuxOSGuard X86_64 None True True False False
    packer AzureContainerLinux X86_64 None True True False False
    packer Ubuntu X86_64 None False True True False
    packer Ubuntu X86_64 None unset True True False
    packer Ubuntu X86_64 None True False True False
    packer Ubuntu arm64 cvm true true False False
    packer Ubuntu X86_64 None true true True true
  End

  It "resolves $1/$2/$3/$4 publishing=$5 requested=$6 before Packer"
    When call resolve_optimization "$1" "$2" "$3" "$4" "$5" "$6"
    The status should be success
    The output should equal "compatible=$7 optimization=$8"
  End
End
