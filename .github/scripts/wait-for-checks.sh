#!/usr/bin/env bash
# wait-for-checks.sh <sha>: succeed when the commit's checks have all passed.
#
# Fails when a check failed, or when they are not done after an hour. `test`
# and `lint` must have run. `desktop` does not count: a release has no desktop
# client in it. SELF is the caller's own job, which is always still running.
# Needs GH_TOKEN and GH_REPO.
set -euo pipefail

sha=$1
for ((i = 0; i < ${TRIES:-60}; i++)); do
    [ "$i" -eq 0 ] || sleep "${PAUSE:-60}"
    runs=$(gh api --paginate "repos/$GH_REPO/commits/$sha/check-runs?per_page=100" \
        --jq '.check_runs[] | [.name, .status, .conclusion // "none"] | @tsv' |
        awk -F'\t' -v self="${SELF:-}" '$1 != self && $1 != "desktop"')
    bad=$(awk -F'\t' '$2 == "completed" && $3 !~ /^(success|skipped|neutral)$/ {print $1 " (" $3 ")"}' <<<"$runs")
    if [ -n "$bad" ]; then
        echo "::error::Not releasing $sha, because these checks did not pass: ${bad//$'\n'/, }"
        exit 1
    fi
    if awk -F'\t' '$2 != "completed" {busy = 1} $3 == "success" {ok[$1] = 1}
        END {exit !(!busy && ok["test"] && ok["lint"])}' <<<"$runs"; then
        echo "All checks passed on $sha"
        exit 0
    fi
done
echo "::error::Not releasing $sha, because its checks did not finish in time"
exit 1
