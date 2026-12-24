#!/usr/bin/env bash
# next-release.sh: print the version that HEAD should be released as, or
# nothing when no release is due. The reason goes to stderr.
#
# 1. docs/releases/<version>.md newer than the last release: that version, now.
# 2. Otherwise the commits since the last release that touch the corral binary:
#    a breaking change or feat raises the minor version, fix or perf the patch.
#    After 1.0 a breaking change raises the major version.
#    This waits until the last release is a week old, unless a commit has the
#    scope "security", as in "fix(security): ...".
#
# Needs the full history and the tags. NOW (epoch seconds) is for the tests.
set -euo pipefail

min_age=$((7 * 24 * 3600))
now=${NOW:-$(date +%s)}
say() { echo "next-release: $*" >&2; }
is_version() { [[ $1 =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; }

last=
while IFS= read -r t; do
    if is_version "$t"; then last=$t; break; fi
done < <(git tag --merged HEAD --list 'v*' --sort=-v:refname)
[ -n "$last" ] || { say "no earlier release found"; exit 1; }

planned=
for f in docs/releases/v*.md; do
    v=$(basename "$f" .md)
    is_version "$v" || continue
    if [ "$v" != "$last" ] && [ "$(printf '%s\n%s\n' "$last" "$v" | sort -V | tail -n1)" = "$v" ]; then
        planned=$(printf '%s\n%s\n' "$planned" "$v" | sed '/^$/d' | sort -V | head -n1)
    fi
done
if [ -n "$planned" ]; then
    say "$planned has release notes and is newer than $last"
    echo "$planned"
    exit 0
fi

# Conventional commit subjects; some start with an emoji.
subject='^[^a-zA-Z]*([a-z]+)(\(([^)]*)\))?(!)?:'
bump=none security=false
while IFS= read -r c; do
    [[ $(git log -1 --format=%s "$c") =~ $subject ]] || continue
    type=${BASH_REMATCH[1]} scope=${BASH_REMATCH[3]} bang=${BASH_REMATCH[4]}
    [ "$scope" = security ] && security=true
    if [ -n "$bang" ] || git log -1 --format=%b "$c" | grep -q '^BREAKING[ -]CHANGE:'; then
        bump=breaking
    elif [ "$type" = feat ] && [ "$bump" != breaking ]; then
        bump=minor
    elif [[ $type = fix || $type = perf ]] && [ "$bump" = none ]; then
        bump=patch
    fi
done < <(git log --first-parent --format=%H "$last..HEAD" -- \
    main.go go.mod go.sum cmd pkg \
    ':!*_test.go' ':!cmd/corral-*' ':!pkg/web/jstest')

if [ "$bump" = none ]; then
    say "nothing to release since $last"
    exit 0
fi
tagged=$(git for-each-ref --format='%(creatordate:unix)' "refs/tags/$last")
age=$((now - tagged))
if [ "$security" = false ] && [ "$age" -lt "$min_age" ]; then
    say "$last is less than a week old"
    exit 0
fi

IFS=. read -r major minor patch <<<"${last#v}"
case "$bump" in
    breaking) if [ "$major" -gt 0 ]; then major=$((major + 1)) minor=0; else minor=$((minor + 1)); fi; patch=0 ;;
    minor) minor=$((minor + 1)) patch=0 ;;
    patch) patch=$((patch + 1)) ;;
esac
say "$bump change since $last"
echo "v$major.$minor.$patch"
