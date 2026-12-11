#!/usr/bin/env bash
# Tests for hack/next-version.sh and hack/release-notes.sh against throwaway git repositories. Run by `make test-scripts`.
set -euo pipefail
export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=advice.detachedHead GIT_CONFIG_VALUE_0=false

HACK="$(cd "$(dirname "$0")" && pwd)"
SCRIPT="$HACK/next-version.sh"
# shellcheck source=hack/next-version.sh
source "$SCRIPT"

failures=0
check() { # name got want
  if [[ "$2" == "$3" ]]; then printf '  ok   %s\n' "$1"; else printf '  FAIL %s: got %q, want %q\n' "$1" "$2" "$3"; failures=$((failures + 1)); fi
}
field() { grep "^$1=" | cut -d= -f2-; }

echo "unit: bump / bump_kind"
check "patch" "$(bump 1.2.3 patch)" "1.2.4"
check "minor resets patch" "$(bump 1.2.3 minor)" "1.3.0"
check "major resets minor+patch" "$(bump 1.2.3 major)" "2.0.0"
check "multi-digit" "$(bump 0.9.19 patch)" "0.9.20"
check "feature/ -> minor" "$(bump_kind feature/login)" "minor"
check "breaking/ -> major" "$(bump_kind breaking/api-v2)" "major"
check "fix/ -> patch" "$(bump_kind fix/typo)" "patch"
check "no branch -> patch" "$(bump_kind '')" "patch"
check "prefix must be leading" "$(bump_kind my-feature/x)" "patch"

echo "integration: git history"
repo=$(mktemp -d)
trap 'rm -rf "$repo"' EXIT
cd "$repo"
git init -q -b main
git config user.email ci@example.com
git config user.name ci
commit() { git commit -q --allow-empty "$@"; }
merge_from() { # branch [subject]
  git checkout -q -b "$1"; commit -m "work on $1"; git checkout -q main
  git merge -q --no-ff "$1" -m "${2:-Merge pull request #1 from someone/$1}"
}

commit -m "initial"
out=$(main)
check "first release is 0.1.0" "$(field tag <<<"$out")" "v0.1.0"
check "first release has no previous" "$(field previous <<<"$out")" ""
git tag v0.1.0

out=$(main)
check "already tagged -> idempotent" "$(field tag <<<"$out")/$(field bump <<<"$out")" "v0.1.0/none"

merge_from fix/typo
check "other branch -> patch" "$(main | field tag)" "v0.1.1"
git tag v0.1.1

merge_from feature/search
out=$(main)
check "feature -> minor" "$(field tag <<<"$out")" "v0.2.0"
check "branch reported" "$(field branch <<<"$out")" "feature/search"
check "previous reported" "$(field previous <<<"$out")" "v0.1.1"
git tag v0.2.0

merge_from breaking/new-api
check "breaking -> major" "$(main | field tag)" "v1.0.0"
git tag v1.0.0

commit -m "direct commit"
check "direct commit -> patch" "$(main | field tag)" "v1.0.1"
git tag v1.0.1

merge_from feature/pr "Merge pull request #12 from someone/feature/pr"
check "GitHub PR merge subject" "$(main | field bump)" "minor"
git tag v1.1.0

merge_from breaking/local "Merge branch 'breaking/local'"
check "local git merge subject" "$(main | field bump)" "major"

git tag v1.10.0 HEAD~1 2>/dev/null || true
git tag v1.9.0-rc.1
check "semver ordering (1.10 > 1.9), pre-releases ignored" "$(latest_tag)" "v1.10.0"

echo "integration: release notes"
git tag v1.11.0
git checkout -q -b feature/notes
commit -m "Add node search"
commit -m "Fix crash on empty cluster"
commit -m "Refactor reader"
commit -m "Remove v1alpha1 field, BREAKING for clients"
git checkout -q main
git merge -q --no-ff feature/notes -m "Merge pull request #7 from someone/feature/notes"
git tag v1.12.0
notes=$(GITHUB_REPOSITORY=o/r "$HACK/release-notes.sh" v1.12.0 v1.11.0 img@sha256:x)
has() { # name expected-substring-of-$notes
  if grep -qF -- "$2" <<<"$notes"; then check "$1" yes yes; else check "$1" "missing: $2" yes; fi
}
has "title" "## ClusterView 1.12.0"
has "minor release headline" "Minor release"
has "summary counts" "4 commits from 1 merged branch: 1 breaking change, 1 addition, 1 fix, 1 other change"
has "breaking section" "- Remove v1alpha1 field, BREAKING for clients"
has "added section" "### Added"$'\n'"- Add node search"
has "fixed section" "- Fix crash on empty cluster"
has "changed section" "- Refactor reader"
# shellcheck disable=SC2016 # literal backticks (Markdown), nothing to expand
has "merged branches" '- `feature/notes`'
has "install link" "https://github.com/o/r/releases/download/v1.12.0/install.yaml"
has "compare link" "https://github.com/o/r/compare/v1.11.0...v1.12.0"
has "image" "img@sha256:x"
first=$("$HACK/release-notes.sh" v0.1.0)
if grep -q "First release" <<<"$first"; then check "initial release headline" yes yes; else check "initial release headline" no yes; fi

echo "integration: pull request merges (--branch)"
git checkout -q main
git tag v2.0.0
commit -m "Add widget (#41)"   # a squash merge: no branch name in the commit
check "squash merge without --branch -> patch" "$(main | field bump)" "patch"
out=$(main --branch feature/widget)
check "--branch feature/ -> minor" "$(field tag <<<"$out")" "v2.1.0"
check "--branch reported" "$(field branch <<<"$out")" "feature/widget"
check "--branch breaking/ -> major" "$(main --branch breaking/api HEAD | field tag)" "v3.0.0"
check "--branch overrides the commit subject" \
  "$(git commit -q --allow-empty -m "Merge pull request #9 from someone/feature/y" && main --branch fix/z | field bump)" "patch"
git tag v2.0.1

echo "integration: release notes for a merged pull request"
commit -m "Add exporter (#42)"
git tag v2.1.0
notes=$(GITHUB_REPOSITORY=o/r BUMP=minor SOURCE_BRANCH=feature/exporter PR_NUMBER=42 "$HACK/release-notes.sh" v2.1.0 v2.0.1)
has "PR bump headline" "Minor release"
# shellcheck disable=SC2016 # literal backticks (Markdown), nothing to expand
has "PR branch listed" '- `feature/exporter`'
has "PR link" "https://github.com/o/r/pull/42"
has "squash commit listed" "- Add exporter (#42)"

echo "integration: multiple merged pull requests, plurals"
merge_from fix/one "Merge pull request #51 from someone/fix/one"
merge_from feature/two "Merge pull request #52 from someone/feature/two"
commit -m "Fix crash A"
commit -m "Fix crash B"
git tag v2.2.0
notes=$(GITHUB_REPOSITORY=o/r "$HACK/release-notes.sh" v2.2.0 v2.1.0)
has "both PRs listed (1)" "[#51](https://github.com/o/r/pull/51)"
has "both PRs listed (2)" "[#52](https://github.com/o/r/pull/52)"
has "plural of fix" "2 fixes"
has "plural of merged branch" "from 2 merged branches"
has "bump derived from merged branches" "Minor release"

echo "integration: changelog"
log=$(GITHUB_REPOSITORY=o/r "$HACK/changelog.sh")
sections=$(grep -E '^## \[' <<<"$log" | sed -E 's/^## \[([^]]+)\].*/\1/' | tr '\n' ' ')
check "newest first, semver order, no pre-releases" "$sections" \
  "2.2.0 2.1.0 2.0.1 2.0.0 1.12.0 1.11.0 1.10.0 1.1.0 1.0.1 1.0.0 0.2.0 0.1.1 0.1.0 "
notes=$log
has "changelog title" "# Changelog"
has "section links to release" "## [2.2.0](https://github.com/o/r/releases/tag/v2.2.0) - "
has "subsections nested under versions" "#### Fixed"
has "first release has no compare link" "First release of ClusterView."
if grep -q "### Install" <<<"$log"; then check "no install blocks in changelog" present absent; else check "no install blocks in changelog" absent absent; fi

echo
if ((failures)); then echo "$failures failure(s)"; exit 1; fi
echo "all release script tests passed"
