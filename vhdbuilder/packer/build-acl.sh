#!/bin/bash
set -euo pipefail

template=$1
case "${2:-}" in
  ""|--cvm) ;;
  *) echo "Unsupported ACL build option: $2" >&2; exit 1 ;;
esac

if [ "${2:-}" = "--cvm" ] || [ "${ACL_CANDIDATE_IMAGE:-false}" = "true" ]; then
  workdir=$(mktemp -d)
  trap 'rm -rf "$workdir"' EXIT
fi

if [ "${2:-}" = "--cvm" ]; then
  # Packer picks its parser from the file extension, so keep the .json suffix.
  cvm_template="${workdir}/vhd-image-builder-acl-cvm.json"

  if jq -e '.builders[0].security_type == "TrustedLaunch"' "$template" >/dev/null; then
    # Managed images cannot retain Secure Boot/vTPM.
    cp "$template" "$cvm_template"
    echo "Using Trusted Launch ACL image settings from $template"
  else
    # A TrustedLaunchAndConfidentialVmSupported gallery rejects capture straight from the VM,
    # so CVM builds publish through a managed image. TL builds keep the base template unchanged.
    jq '.builders[0] += {
          "managed_image_name": "{{user `sig_image_name`}}-{{user `captured_sig_version`}}",
          "managed_image_resource_group_name": "{{user `resource_group_name`}}"
        }' "$template" > "$cvm_template"
    echo "Using pre-CPS ACL image settings derived from $template"
  fi
  template=$cvm_template
fi

if [ "${ACL_CANDIDATE_IMAGE:-false}" = "true" ]; then
  candidate_template="${workdir}/acl-candidate.json"
  jq '.builders[0].azure_tags["abe2e-ignore"] = "true"' "$template" > "$candidate_template"
  template=$candidate_template
  echo "Building ACL candidate with abe2e-ignore=true at creation"
fi

packer build -timestamp-ui -var-file=vhdbuilder/packer/settings.json "$template"
