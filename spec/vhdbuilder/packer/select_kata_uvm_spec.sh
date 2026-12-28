#!/bin/bash

Describe 'select-kata-uvm.sh'
  # shellcheck disable=SC2329
  setup() {
    WORK_DIR="$SHELLSPEC_TMPBASE/select-kata-uvm"
    FIXTURES="$WORK_DIR/fixtures"
    CURL_LOG="$WORK_DIR/curl.log"
    SELECT_KATA_UVM="$PWD/vhdbuilder/packer/select-kata-uvm.sh"
    rm -rf "$WORK_DIR"
    mkdir -p "$FIXTURES"
    printf 'newest guest\n' > "$WORK_DIR/kata-containers.img"
    printf '4.1.0.kata2-3.azl3\n' > "$WORK_DIR/kata-containers-version.txt"
    printf '4.1.0.kata2-2.azl3\n' > "$WORK_DIR/kata-host-version.txt"
    cat > "$FIXTURES/builds.json" <<'EOF'
{"count":3,"value":[{"id":300,"buildNumber":"master.1227.1"},{"id":200,"buildNumber":"master.1213.1"},{"id":100,"buildNumber":"master.1206.1"}]}
EOF
    printf '4.1.0.kata2-3.azl3\n' > "$FIXTURES/300.version"
    printf 'guest 300\n' > "$FIXTURES/300.img"
    printf '4.1.0.kata2-2.azl3\n' > "$FIXTURES/200.version"
    printf 'guest 200\n' > "$FIXTURES/200.img"
    printf '4.1.0.kata2-2.azl3\n' > "$FIXTURES/100.version"
    printf 'guest 100\n' > "$FIXTURES/100.img"
    export WORK_DIR FIXTURES CURL_LOG SELECT_KATA_UVM
    export SYSTEM_ACCESSTOKEN=test-token SYSTEM_COLLECTIONURI=https://dev.example.com/organization/
  }
  BeforeEach 'setup'

  Mock curl
    output=''
    url=''
    while [ "$#" -gt 0 ]; do
      case "$1" in
        -o) output=$2; shift 2 ;;
        -H) printf 'header %s\n' "$2" >> "$CURL_LOG"; shift 2 ;;
        --retry|--retry-delay|--connect-timeout) shift 2 ;;
        -*) shift ;;
        *) url=$1; shift ;;
      esac
    done
    printf 'url %s\n' "$url" >> "$CURL_LOG"
    case "$url" in
      'https://dev.example.com/organization/CloudNativeCompute/_apis/build/builds?'*)
        cat "$FIXTURES/builds.json" ;;
      'https://dev.example.com/organization/CloudNativeCompute/_apis/build/builds/'*'/artifacts?artifactName=mariner-kata-3-0-uvm&'*)
        run=${url#*/_apis/build/builds/}
        run=${run%%/*}
        [ ! -e "$FIXTURES/$run.no-artifact" ] || exit 22
        printf '{"resource":{"downloadUrl":"https://artifacts.example.com/%s/content?format=zip"}}\n' "$run" ;;
      'https://artifacts.example.com/'*'/content?format=file&subPath=%2Fkata-containers-version.txt')
        run=${url#https://artifacts.example.com/}
        run=${run%%/*}
        [ -e "$FIXTURES/$run.version" ] || exit 22
        cat "$FIXTURES/$run.version" ;;
      'https://artifacts.example.com/'*'/content?format=file&subPath=%2Fkata-containers.img')
        run=${url#https://artifacts.example.com/}
        run=${run%%/*}
        if [ ! -e "$FIXTURES/$run.img" ]; then
          printf 'partial' > "$output"
          exit 22
        fi
        cat "$FIXTURES/$run.img" > "$output" ;;
      *)
        exit 22 ;;
    esac
  End

  # shellcheck disable=SC2329
  select_kata_uvm() {
    (cd "$WORK_DIR" && bash "$SELECT_KATA_UVM" "$WORK_DIR/kata-host-version.txt")
  }

  It 'keeps the newest UVM when it was built from the host package'
    printf '4.1.0.kata2-3.azl3\n' > "$WORK_DIR/kata-host-version.txt"
    When call select_kata_uvm
    The status should be success
    The output should include 'Kata UVM matches the host package: 4.1.0.kata2-3.azl3'
    The contents of file "$WORK_DIR/kata-containers.img" should equal 'newest guest'
    The path "$CURL_LOG" should not be exist
  End

  It 'switches to the newest UVM built from the host package'
    When call select_kata_uvm
    The status should be success
    The output should include 'Using the Kata UVM of pipeline 417429 run 200 (master.1213.1), built from 4.1.0.kata2-2.azl3'
    The output should include 'The newer Kata UVM 4.1.0.kata2-3.azl3 needs an ACL Kata base image with that host package'
    The contents of file "$WORK_DIR/kata-containers.img" should equal 'guest 200'
    The contents of file "$WORK_DIR/kata-containers-version.txt" should equal '4.1.0.kata2-2.azl3'
    The contents of file "$CURL_LOG" should include 'header Authorization: Bearer test-token'
    The contents of file "$CURL_LOG" should include "builds?definitions=417429&branchName=refs/heads/master&statusFilter=completed&resultFilter=succeeded&queryOrder=finishTimeDescending&\$top=50"
    The contents of file "$CURL_LOG" should not include 'builds/100/'
  End

  It 'skips runs without the UVM artifact or its version file'
    : > "$FIXTURES/300.no-artifact"
    rm "$FIXTURES/200.version"
    When call select_kata_uvm
    The status should be success
    The output should include 'Skipping run 300: no mariner-kata-3-0-uvm artifact'
    The output should include 'Skipping run 200: no readable kata-containers-version.txt'
    The output should include 'run 100 (master.1206.1)'
    The contents of file "$WORK_DIR/kata-containers.img" should equal 'guest 100'
  End

  It 'fails when no recent UVM was built from the host package'
    printf '4.1.0.kata1-1.azl3\n' > "$WORK_DIR/kata-host-version.txt"
    When call select_kata_uvm
    The status should be failure
    The output should include 'Kata host package 4.1.0.kata1-1.azl3 differs from the newest Kata UVM 4.1.0.kata2-3.azl3'
    The stderr should include 'None of the last 50 successful master runs of pipeline 417429 has a Kata UVM built from 4.1.0.kata1-1.azl3.'
    The contents of file "$WORK_DIR/kata-containers.img" should equal 'newest guest'
    The contents of file "$WORK_DIR/kata-containers-version.txt" should equal '4.1.0.kata2-3.azl3'
  End

  It 'keeps the newest UVM when the matching UVM cannot be downloaded'
    rm "$FIXTURES/200.img"
    When call select_kata_uvm
    The status should be failure
    The output should include 'looking for a UVM built from 4.1.0.kata2-2.azl3'
    The contents of file "$WORK_DIR/kata-containers.img" should equal 'newest guest'
    The contents of file "$WORK_DIR/kata-containers-version.txt" should equal '4.1.0.kata2-3.azl3'
    The path "$WORK_DIR/kata-containers.img.part" should not be exist
  End

  It 'fails when the UVM runs cannot be listed'
    rm "$FIXTURES/builds.json"
    When call select_kata_uvm
    The status should be failure
    The output should include 'looking for a UVM built from 4.1.0.kata2-2.azl3'
    The stderr should include 'Cannot list the runs of pipeline 417429'
    The contents of file "$WORK_DIR/kata-containers.img" should equal 'newest guest'
  End

  It 'needs an access token to look up older UVM builds'
    unset SYSTEM_ACCESSTOKEN
    When call select_kata_uvm
    The status should be failure
    The output should include 'looking for a UVM built from 4.1.0.kata2-2.azl3'
    The stderr should include 'SYSTEM_ACCESSTOKEN: is needed to look up Kata UVM builds'
    The path "$CURL_LOG" should not be exist
  End

  It 'rejects a host version file with more than one version'
    printf '4.1.0.kata2-2.azl3\n4.1.0.kata2-3.azl3\n' > "$WORK_DIR/kata-host-version.txt"
    When call select_kata_uvm
    The status should be failure
    The stderr should include 'Missing or invalid Kata host version in'
    The path "$CURL_LOG" should not be exist
  End

  It 'rejects a missing UVM version file'
    rm "$WORK_DIR/kata-containers-version.txt"
    When call select_kata_uvm
    The status should be failure
    The stderr should include 'Missing or invalid Kata UVM version in kata-containers-version.txt'
  End
End
