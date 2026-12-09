#!/bin/sh
set -eu

if [ "${BUILD_REASON:-}" != PullRequest ]; then
    echo "Pre-publication validation disabled: not a PR build"
    exit 0
fi

case "${SYSTEM_PULLREQUEST_TARGETBRANCH:-}" in
    "")
        echo "Cannot determine PR target branch; pre-publication validation remains disabled" >&2
        exit 1
        ;;
    official/?* | refs/heads/official/?*)
        echo "Pre-publication validation enabled for official branch PR"
        echo "##vso[task.setvariable variable=PREPUBLICATION_VALIDATION]true"
        ;;
    *)
        echo "Pre-publication validation disabled: target is not an official branch"
        ;;
esac
