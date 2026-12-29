#!/usr/bin/env bash
set -eux

retrycmd_if_failure() {
    retries=$1; wait_sleep=$2; timeout=$3; shift && shift && shift
    for i in $(seq 1 $retries); do
        timeout $timeout "${@}" && break || \
        if [ $i -eq $retries ]; then
            echo Executed \"$@\" $i times;
            return 1
        else
            sleep $wait_sleep
        fi
    done
    echo Executed \"$@\" $i times;
}

waitForContainerdReady() {
    local ret=0

    echo "Waiting for containerd to become ready..."
    retrycmd_if_failure 240 0.1 1 bash -c 'ctr version >/dev/null 2>&1'
    ret=$?
    if [ "$ret" -ne 0 ]; then
        echo "containerd did not become ready"
        return 1
    fi
}

prefetch() {
    local image=$1
    local files=$2

    mount_dir=$(mktemp -d)
    ctr -n k8s.io images mount "$image" "$mount_dir"

    for f in $files; do
        echo "prefetching $f in $image"
        path="${mount_dir}${f}"
        stat -c %s "$path"
        cat "$path" > /dev/null
    done

    ctr -n k8s.io images unmount "$mount_dir"
}

systemctl start containerd || exit 1
waitForContainerdReady || exit 1

{{- range $image := .Images}}
prefetch "{{$image.Tag}}" "{{range $index, $binary := $image.Binaries}}{{if $index}} {{end}}{{$binary}}{{end}}"
{{- end}}
