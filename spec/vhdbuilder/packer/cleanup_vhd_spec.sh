#!/bin/bash
# shellcheck disable=SC2329,SC2317

Describe 'cleanup-vhd.sh'
  Describe 'removeCloudInitMountEntries'
    setup() {
      # cleanup-vhd.sh changes the system when sourced, so load only the helper.
      eval "$(sed -n '/^removeCloudInitMountEntries()/,/^}/p' ./vhdbuilder/packer/cleanup-vhd.sh)"
      TEST_DIR=$(mktemp -d "${SHELLSPEC_WORKDIR}/cleanup-vhd.XXXXXX")
      FSTAB="${TEST_DIR}/fstab"
    }
    BeforeEach 'setup'

    resource_disk_entry() {
      printf '/dev/disk/cloud/azure_resource-part1\t/mnt\tauto\tdefaults,nofail,x-systemd.after=cloud-init-network.service,_netdev,comment=cloudconfig\t0\t2\n'
    }

    It 'removes the build VM resource disk entry and keeps the other entries'
      {
        echo 'UUID=1111 / ext4 defaults 0 1'
        echo 'UUID=2222 /boot/efi vfat umask=0077 0 2'
        resource_disk_entry
        echo 'tmpfs /dev/shm tmpfs nodev,nosuid,noexec'
      } > "$FSTAB"
      chmod 0640 "$FSTAB"
      inode_before=$(stat -c %i "$FSTAB")

      When call removeCloudInitMountEntries "$FSTAB"
      The status should be success
      The line 1 of output should equal "cleanup-vhd: removing cloud-init mount entries of the build VM from ${FSTAB}"
      The line 2 of output should include "azure_resource-part1"
      The contents of file "$FSTAB" should equal "$(printf '%s\n' 'UUID=1111 / ext4 defaults 0 1' 'UUID=2222 /boot/efi vfat umask=0077 0 2' 'tmpfs /dev/shm tmpfs nodev,nosuid,noexec')"
      The value "$(stat -c %i "$FSTAB")" should equal "$inode_before"
      The value "$(stat -c %a "$FSTAB")" should equal "640"
      The path "${FSTAB}.tmp.$$" should not be exist
    End

    It 'removes the entry Azure Linux 3 cloud-init writes'
      {
        echo 'UUID=1111 / ext4 defaults 0 1'
        printf '/dev/disk/cloud/azure_resource-part1\t/mnt\tauto\tdefaults,nofail,x-systemd.after=cloud-init.service,_netdev,comment=cloudconfig\t0\t2\n'
      } > "$FSTAB"

      When call removeCloudInitMountEntries "$FSTAB"
      The status should be success
      The line 1 of output should equal "cleanup-vhd: removing cloud-init mount entries of the build VM from ${FSTAB}"
      The contents of file "$FSTAB" should equal 'UUID=1111 / ext4 defaults 0 1'
    End

    It 'leaves an fstab without cloud-init entries unchanged'
      printf '%s\n' 'UUID=1111 / ext4 defaults 0 1' 'tmpfs /dev/shm tmpfs nodev,nosuid,noexec' > "$FSTAB"

      When call removeCloudInitMountEntries "$FSTAB"
      The status should be success
      The output should equal ""
      The contents of file "$FSTAB" should equal "$(printf '%s\n' 'UUID=1111 / ext4 defaults 0 1' 'tmpfs /dev/shm tmpfs nodev,nosuid,noexec')"
    End

    It 'empties an fstab that only has cloud-init entries'
      {
        resource_disk_entry
        printf '/mnt/swapfile\tnone\tswap\tsw,comment=cloudconfig\t0\t0\n'
      } > "$FSTAB"

      When call removeCloudInitMountEntries "$FSTAB"
      The status should be success
      The line 1 of output should equal "cleanup-vhd: removing cloud-init mount entries of the build VM from ${FSTAB}"
      The file "$FSTAB" should be empty file
    End

    It 'does nothing when fstab does not exist'
      When call removeCloudInitMountEntries "$FSTAB"
      The status should be success
      The output should equal ""
      The path "$FSTAB" should not be exist
    End
  End
End
