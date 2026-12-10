#!/bin/bash
set -euo pipefail
# Don't echo commands to the console, as this will cause Azure DevOps to do odd things with setvariable.
set +x

# Sets the Windows VHD BUILD_DATE (YYMMDD) before any build step needs it, and ANC_VERSION, which
# stamps aks-node-controller with the release date in the Linux VHD format (YYYYMM.DD.0).
#
# Uses: USE_RELEASE_DATE, RELEASE_DATE (YYMMDD), CUSTOM_BUILD_DATE (YYMMDD, overrides the others)
# Outputs: BUILD_DATE, ANC_VERSION
set_windows_build_date() {
  if [ "${USE_RELEASE_DATE:-}" = "False" ]; then
    echo "use current date as build date"
    BUILD_DATE=$(date +"%y%m%d")
  else
    echo "use release date as build date"
    BUILD_DATE="${RELEASE_DATE:-}"
  fi
  if [ -n "${CUSTOM_BUILD_DATE:-}" ]; then
    echo "set BUILD_DATE to ${CUSTOM_BUILD_DATE}"
    BUILD_DATE="${CUSTOM_BUILD_DATE}"
  fi
  case "${BUILD_DATE}" in
    [0-9][0-9][0-9][0-9][0-9][0-9]) ;;
    *)
      echo "The build date '${BUILD_DATE}' is not valid. Format: YYMMDD."
      return 1
      ;;
  esac
  ANC_VERSION="20${BUILD_DATE:0:4}.${BUILD_DATE:4:2}.0"
  echo "Set build date to ${BUILD_DATE}, aks-node-controller version to ${ANC_VERSION}"
  echo "##vso[task.setvariable variable=BUILD_DATE]${BUILD_DATE}"
  echo "##vso[task.setvariable variable=ANC_VERSION]${ANC_VERSION}"
}

if [ "${BASH_SOURCE[0]}" = "$0" ]; then
  set_windows_build_date
fi
