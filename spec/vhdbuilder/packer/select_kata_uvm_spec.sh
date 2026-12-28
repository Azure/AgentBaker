#!/bin/bash

Describe 'select-kata-uvm.sh'
  # Runs 300, 200 and 100 of the UVM pipeline, newest first. A fixture file holds a response body,
  # a <fixture>.status file overrides the HTTP status, and a missing fixture answers 404.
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
    for run in 300 200 100; do
      printf '{"resource":{"downloadUrl":"https://artifacts.example.com/%s/content?format=zip"}}\n' "$run" > "$FIXTURES/$run.artifact"
      printf 'guest %s\n' "$run" > "$FIXTURES/$run.img"
    done
    printf '4.1.0.kata2-3.azl3\n' > "$FIXTURES/300.version"
    printf '4.1.0.kata2-2.azl3\n' > "$FIXTURES/200.version"
    printf '4.1.0.kata2-2.azl3\n' > "$FIXTURES/100.version"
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
        -w|--retry|--retry-delay|--connect-timeout|--max-time) shift 2 ;;
        -*) shift ;;
        *) url=$1; shift ;;
      esac
    done
    printf 'url %s\n' "$url" >> "$CURL_LOG"
    run=${url#https://artifacts.example.com/}
    run=${run%%/*}
    case "$url" in
      'https://dev.example.com/organization/CloudNativeCompute/_apis/build/builds?'*)
        fixture=builds.json ;;
      'https://dev.example.com/organization/CloudNativeCompute/_apis/build/builds/'*'/artifacts?artifactName=mariner-kata-3-0-uvm&api-version=7.1')
        run=${url#*/_apis/build/builds/}
        fixture=${run%%/*}.artifact ;;
      'https://artifacts.example.com/'*'/content?format=file&subPath=%2Fkata-containers-version.txt')
        fixture=$run.version ;;
      'https://artifacts.example.com/'*'/content?format=file&subPath=%2Fkata-containers.img')
        fixture=$run.img ;;
      *)
        fixture=unknown ;;
    esac
    # A <fixture>.exit file makes curl stop part way with that exit code, as on a cut-off download.
    if [ -e "$FIXTURES/$fixture.exit" ]; then
      printf 'partial' > "$output"
      printf '200'
      exit "$(cat "$FIXTURES/$fixture.exit")"
    fi
    if [ -e "$FIXTURES/$fixture.status" ]; then
      status=$(cat "$FIXTURES/$fixture.status")
    elif [ -e "$FIXTURES/$fixture" ]; then
      status=200
    else
      status=404
    fi
    if [ "$status" = 200 ]; then
      cat "$FIXTURES/$fixture" > "$output"
    else
      printf '<html>%s</html>\n' "$status" > "$output"
    fi
    printf '%s' "$status"
  End

  # TMPDIR keeps the script's temporary directory where the examples can check that it is removed.
  # shellcheck disable=SC2329
  select_kata_uvm() {
    mkdir -p "$WORK_DIR/tmp"
    (cd "$WORK_DIR" && TMPDIR="$WORK_DIR/tmp" bash "$SELECT_KATA_UVM" "$WORK_DIR/kata-host-version.txt")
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
    The output should include 'The newest Kata UVM, 4.1.0.kata2-3.azl3, needs an ACL Kata base image with that host package'
    The output should not include 'test-token'
    The contents of file "$WORK_DIR/kata-containers.img" should equal 'guest 200'
    The contents of file "$WORK_DIR/kata-containers-version.txt" should equal '4.1.0.kata2-2.azl3'
    The contents of file "$CURL_LOG" should include 'header Authorization: Bearer test-token'
    The contents of file "$CURL_LOG" should include "builds?definitions=417429&branchName=refs/heads/master&statusFilter=completed&resultFilter=succeeded&queryOrder=finishTimeDescending&\$top=50"
    The contents of file "$CURL_LOG" should not include 'builds/100/'
    The path "$WORK_DIR/tmp" should be empty directory
  End

  It 'skips runs without the UVM artifact or its version file'
    rm "$FIXTURES/300.artifact" "$FIXTURES/200.version"
    When call select_kata_uvm
    The status should be success
    The output should include 'Skipping run 300: no mariner-kata-3-0-uvm artifact'
    The output should include 'Skipping run 200: no kata-containers-version.txt'
    The output should include 'run 100 (master.1206.1)'
    The contents of file "$WORK_DIR/kata-containers.img" should equal 'guest 100'
  End

  It 'stops instead of skipping a run that cannot be read'
    printf '500' > "$FIXTURES/200.artifact.status"
    When call select_kata_uvm
    The status should be failure
    The output should include 'looking for a UVM built from 4.1.0.kata2-2.azl3'
    The stderr should include 'HTTP 500 from https://dev.example.com/organization/CloudNativeCompute/_apis/build/builds/200/artifacts'
    The stderr should include 'Cannot read the mariner-kata-3-0-uvm artifact of run 200'
    The contents of file "$WORK_DIR/kata-containers.img" should equal 'newest guest'
    The contents of file "$CURL_LOG" should not include 'builds/100/'
  End

  It 'stops on an artifact answer without a download URL'
    printf '{"resource":{}}\n' > "$FIXTURES/200.artifact"
    When call select_kata_uvm
    The status should be failure
    The output should include 'looking for a UVM built from 4.1.0.kata2-2.azl3'
    The stderr should include 'Cannot read the mariner-kata-3-0-uvm artifact of run 200'
    The contents of file "$CURL_LOG" should not include 'builds/100/'
  End

  It 'stops when the token is rejected'
    printf '203' > "$FIXTURES/300.version.status"
    When call select_kata_uvm
    The status should be failure
    The output should include 'looking for a UVM built from 4.1.0.kata2-2.azl3'
    The stderr should include 'HTTP 203 from https://artifacts.example.com/300/content'
    The stderr should include 'Cannot read kata-containers-version.txt of run 300'
    The contents of file "$WORK_DIR/kata-containers.img" should equal 'newest guest'
  End

  It 'stops on a version file that does not hold a version'
    printf '<html>sign in</html>\n' > "$FIXTURES/300.version"
    When call select_kata_uvm
    The status should be failure
    The output should include 'looking for a UVM built from 4.1.0.kata2-2.azl3'
    The stderr should include 'Cannot read kata-containers-version.txt of run 300'
    The contents of file "$WORK_DIR/kata-containers.img" should equal 'newest guest'
  End

  It 'fails when no recent UVM was built from the host package'
    printf '4.1.0.kata1-1.azl3\n' > "$WORK_DIR/kata-host-version.txt"
    When call select_kata_uvm
    The status should be failure
    The output should include 'Kata host package 4.1.0.kata1-1.azl3 differs from the newest Kata UVM 4.1.0.kata2-3.azl3'
    The stderr should include 'None of the 3 newest successful master runs of pipeline 417429 has a Kata UVM built from 4.1.0.kata1-1.azl3.'
    The contents of file "$WORK_DIR/kata-containers.img" should equal 'newest guest'
    The contents of file "$WORK_DIR/kata-containers-version.txt" should equal '4.1.0.kata2-3.azl3'
  End

  It 'fails when the UVM pipeline has no successful runs'
    printf '{"count":0,"value":[]}\n' > "$FIXTURES/builds.json"
    When call select_kata_uvm
    The status should be failure
    The output should not include 'Skipping'
    The stderr should include 'None of the 0 newest successful master runs of pipeline 417429'
    The contents of file "$CURL_LOG" should not include 'artifacts'
  End

  It 'keeps the newest UVM when the matching UVM cannot be downloaded'
    printf '503' > "$FIXTURES/200.img.status"
    When call select_kata_uvm
    The status should be failure
    The output should include 'looking for a UVM built from 4.1.0.kata2-2.azl3'
    The stderr should include 'HTTP 503 from https://artifacts.example.com/200/content'
    The stderr should include 'Cannot download kata-containers.img of run 200'
    The contents of file "$WORK_DIR/kata-containers.img" should equal 'newest guest'
    The contents of file "$WORK_DIR/kata-containers-version.txt" should equal '4.1.0.kata2-3.azl3'
    The path "$WORK_DIR/kata-containers.img.part" should not be exist
  End

  It 'keeps the newest UVM when the image download is cut off'
    printf '18' > "$FIXTURES/200.img.exit"
    When call select_kata_uvm
    The status should be failure
    The output should include 'looking for a UVM built from 4.1.0.kata2-2.azl3'
    The stderr should include 'Cannot download kata-containers.img of run 200'
    The contents of file "$WORK_DIR/kata-containers.img" should equal 'newest guest'
    The contents of file "$WORK_DIR/kata-containers-version.txt" should equal '4.1.0.kata2-3.azl3'
    The path "$WORK_DIR/kata-containers.img.part" should not be exist
    The path "$WORK_DIR/tmp" should be empty directory
  End

  It 'does not fall back to an older run when the matching image is missing'
    rm "$FIXTURES/200.img"
    When call select_kata_uvm
    The status should be failure
    The output should include 'looking for a UVM built from 4.1.0.kata2-2.azl3'
    The stderr should include 'Cannot download kata-containers.img of run 200'
    The contents of file "$WORK_DIR/kata-containers.img" should equal 'newest guest'
    The contents of file "$CURL_LOG" should not include 'builds/100/'
  End

  It 'fails when the UVM runs cannot be listed'
    printf '401' > "$FIXTURES/builds.json.status"
    When call select_kata_uvm
    The status should be failure
    The output should include 'looking for a UVM built from 4.1.0.kata2-2.azl3'
    The stderr should include 'HTTP 401 from https://dev.example.com/organization/CloudNativeCompute/_apis/build/builds'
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

  It 'needs the collection URI to look up older UVM builds'
    unset SYSTEM_COLLECTIONURI
    When call select_kata_uvm
    The status should be failure
    The output should include 'looking for a UVM built from 4.1.0.kata2-2.azl3'
    The stderr should include 'SYSTEM_COLLECTIONURI: is needed to look up Kata UVM builds'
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
