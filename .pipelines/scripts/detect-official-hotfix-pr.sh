#!/bin/sh
set -eu

if [ "${BUILD_REASON:-}" != PullRequest ]; then
    echo "Pre-publication validation disabled: not a PR build"
    exit 0
fi

case "${SYSTEM_PULLREQUEST_TARGETBRANCH:-}" in
    "" | official/* | refs/heads/official/*) ;;
    *)
        echo "Pre-publication validation disabled: target is not an official branch"
        exit 0
        ;;
esac

source_branch="${BUILD_SOURCEBRANCH:-}"
case "$source_branch" in
    refs/pull/*/merge)
        pr_number="${source_branch#refs/pull/}"
        pr_number="${pr_number%/merge}"
        ;;
    *) pr_number="" ;;
esac
case "$pr_number" in
    "" | *[!0-9]*)
        echo "Cannot identify GitHub PR from BUILD_SOURCEBRANCH: $source_branch" >&2
        exit 1
        ;;
esac
pr=$(curl --fail --silent --show-error --retry 3 --connect-timeout 10 --max-time 30 \
    "https://api.github.com/repos/Azure/AgentBaker/pulls/$pr_number")
printf '%s\n' "$pr" | jq -e --arg number "$pr_number" '
    type == "object" and (.number | tostring) == $number and
    .base.repo.full_name == "Azure/AgentBaker" and
    (.base.ref | type == "string") and
    (.labels | type == "array" and all(.[]; .name | type == "string"))
' >/dev/null || {
    echo "Invalid GitHub PR metadata for #$pr_number" >&2
    exit 1
}

if printf '%s\n' "$pr" | jq -e '(.base.ref | startswith("official/")) and any(.labels[]; .name == "hotfix")' >/dev/null; then
    echo "Pre-publication validation enabled for official hotfix PR #$pr_number"
    echo "##vso[task.setvariable variable=PREPUBLICATION_VALIDATION]true"
else
    echo "Pre-publication validation disabled: PR is not an official hotfix"
fi
