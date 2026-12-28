#!/bin/bash
set -euo pipefail

base_template=${ACL_PACKER_TEMPLATE:-vhdbuilder/packer/vhd-image-builder-acl.json}

workdir=$(mktemp -d)
trap 'rm -rf "$workdir"' EXIT
# Packer picks its parser from the file extension, so keep the .json suffix.
kata_template="${workdir}/vhd-image-builder-acl-kata.json"
host_version_file="${workdir}/kata-host-version.txt"

# The ACL Kata base image ships the Kata host packages. Before the build scripts run, read the host
# package version on the VM, let select-kata-uvm.sh pick the Kata guest image (UVM) built from it, and
# upload that UVM and its version. Check the pair once install-dependencies.sh is done, as
# vhd-image-builder-mariner.json does for Azure Linux Kata.
jq --arg host_version_file "$host_version_file" '
  def provisioner_index($script):
    [.provisioners[] | (.inline // "") | tostring | contains("/bin/bash -eux /home/packer/" + $script)] | index(true)
    // error("no provisioner runs " + $script + " in the base template");
  provisioner_index("pre-install-dependencies.sh") as $pre |
  provisioner_index("install-dependencies.sh") as $install |
  .variables += {
    "system_collection_uri": "{{env `SYSTEM_COLLECTIONURI`}}",
    "system_team_project_id": "{{env `SYSTEM_TEAMPROJECTID`}}"
  } |
  .provisioners = .provisioners[:$pre] + [
    {
      "type": "shell",
      "script": "vhdbuilder/packer/validate-kata-uvm-version.sh",
      "environment_vars": [
        "FEATURE_FLAGS={{user `feature_flags`}}",
        "OS_SKU=AzureContainerLinux",
        "KATA_HOST_VERSION_FILE=/home/packer/kata-host-version.txt"
      ]
    },
    {
      "type": "file",
      "direction": "download",
      "source": "/home/packer/kata-host-version.txt",
      "destination": $host_version_file
    },
    {
      "type": "shell-local",
      "command": ("bash vhdbuilder/packer/select-kata-uvm.sh " + ($host_version_file | @sh))
    },
    {
      "type": "file",
      "source": "kata-containers.img",
      "destination": "/home/packer/kata-containers.img"
    },
    {
      "type": "file",
      "source": "kata-containers-version.txt",
      "destination": "/home/packer/kata-containers-version.txt"
    }
  ] + .provisioners[$pre:$install + 1] + [
    {
      "type": "shell",
      "script": "vhdbuilder/packer/validate-kata-uvm-version.sh",
      "environment_vars": [
        "FEATURE_FLAGS={{user `feature_flags`}}",
        "OS_SKU=AzureContainerLinux",
        "SYSTEM_COLLECTIONURI={{user `system_collection_uri`}}",
        "SYSTEM_TEAMPROJECTID={{user `system_team_project_id`}}"
      ]
    }
  ] + .provisioners[$install + 1:]
' "$base_template" > "$kata_template"

echo "Using ACL Kata image settings derived from $base_template"
bash "$(dirname "$0")/build-acl.sh" "$kata_template"
