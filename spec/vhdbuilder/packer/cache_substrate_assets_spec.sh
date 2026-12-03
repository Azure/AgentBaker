#!/bin/bash

Describe 'Substrate sandbox asset cache'
  Include vhdbuilder/packer/cache-substrate-assets.sh

  setup() {
    local workdir
    workdir=$(mktemp -d "$SHELLSPEC_TMPBASE/substrate.XXXXXXXX")
    entries="$workdir/entries"
    manifest="$workdir/assets.sha256"
    file="$workdir/asset"
    printf 'abc' > "$file"
    printf '%s  %s\n' ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad "$file" > "$manifest"
    cached="$entries/908b76e257aae5605fc60365a8f8e13841a21639d0b5019ad059142c85b0d0ca/data"
  }
  BeforeEach 'setup'

  It 'installs verified bytes at the atelet cache key with read-only executable permissions'
    When call installSubstrateAssets "$entries" "$manifest"
    The status should be success
    The output should include 'OK'
    The contents of file "$cached" should equal 'abc'
    The value "$(stat -c %a "$cached")" should equal 555
  End

  It 'rejects a corrupt asset before publishing any entries'
    printf '%s  %s\n' 0000000000000000000000000000000000000000000000000000000000000000 "$file" >> "$manifest"
    When call installSubstrateAssets "$entries" "$manifest"
    The status should be failure
    The output should include 'FAILED'
    The stderr should include 'checksum'
    The path "$entries" should not be exist
  End

  It 'rejects a corrupt Kata release before extraction'
    Mock curl
      printf 'corrupt archive' > kata-static-4.3.1-amd64.tar.zst
    End
    When run env SKU_NAME=2404gen2containerd TMPDIR="$SHELLSPEC_TMPBASE" bash vhdbuilder/packer/cache-substrate-assets.sh "$entries"
    The status should be failure
    The output should include 'FAILED'
    The stderr should include 'checksum'
    The path "$entries" should not be exist
  End

  Describe 'other node images'
    Parameters
      ''
      '2404containerd'
      '2404gen2TLcontainerd'
      '2604minimalgen2containerd'
    End
    It "skips the bake for $1"
      When run env SKU_NAME="$1" bash vhdbuilder/packer/cache-substrate-assets.sh "$entries"
      The status should be success
      The path "$entries" should not be exist
    End
  End
End
