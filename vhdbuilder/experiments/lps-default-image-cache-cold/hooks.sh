#!/bin/bash

lpsColdObserve() (
    set +x
    umask 077
    timeout --signal=TERM --kill-after=2s 20s python3 \
        /opt/azure/containers/lps-default-image-cache-cold/observe.py "$1" ||
        echo "LPS cold observation $1 failed; evidence invalid, provisioning continues"
)
