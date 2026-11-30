#!/bin/bash

lpsColdObserve() (
    set +x
    umask 077
    # The phase argument is expanded by the bounded child shell.
    # shellcheck disable=SC2016
    timeout --signal=TERM --kill-after=2s 20s bash -c '
        until systemctl is-active --quiet containerd.service; do
            systemctl is-failed --quiet containerd.service && exit 1
            sleep 0.1
        done
        exec python3 /opt/azure/containers/lps-default-image-cache-cold/observe.py "$1"
    ' -- "$1" ||
        echo "LPS cold observation $1 failed; evidence invalid, provisioning continues"
)
