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
merge_from() { # branch [trailer]
  git checkout -q -b "$1"; commit -m "work on $1"; git checkout -q main
  if [[ "${2:-trailer}" == trailer ]]; then
    git merge -q --no-ff "$1" -m "Merge branch '$1'" -m "Source-Branch: $1"
  else
    git merge -q --no-ff "$1" -m "$2"
  fi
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

merge_from breaking/old-style "Merge branch 'breaking/old-style'"
check "merge subject without trailer" "$(main | field bump)" "major"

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
git merge -q --no-ff feature/notes -m "Merge branch 'feature/notes'" -m "Source-Branch: feature/notes"
git tag v1.12.0
notes=$(GITHUB_REPOSITORY=o/r "$HACK/release-notes.sh" v1.12.0 v1.11.0 img@sha256:x)
has() { grep -qF -- "$2" <<<"$notes" && check "$1" yes yes || check "$1" "missing: $2" yes; }
has "title" "## ClusterView 1.12.0"
has "minor release headline" "Minor release"
has "summary counts" "4 commits from 1 merged branch: 1 breaking change, 1 addition, 1 fix, 1 other change"
has "breaking section" "- Remove v1alpha1 field, BREAKING for clients"
has "added section" "### Added"$'\n'"- Add node search"
has "fixed section" "- Fix crash on empty cluster"
has "changed section" "- Refactor reader"
has "merged branches" '- `feature/notes`'
has "install link" "https://github.com/o/r/releases/download/v1.12.0/install.yaml"
has "compare link" "https://github.com/o/r/compare/v1.11.0...v1.12.0"
has "image" "img@sha256:x"
first=$("$HACK/release-notes.sh" v0.1.0)
grep -q "First release" <<<"$first" && check "initial release headline" yes yes || check "initial release headline" no yes

echo "integration: reproducible merge (hack/prepare-merge.sh)"
git checkout -q main
git checkout -q -b feature/merge-me
commit -m "branch work"
git checkout -q main
commit -m "main moved on"
base=$(git rev-parse main) head=$(git rev-parse feature/merge-me)
sleep 1  # a different wall-clock second must not change the result
sha1=$("$HACK/prepare-merge.sh" "$base" "$head" feature/merge-me)
clone=$(mktemp -d)
git clone -q "$repo" "$clone"
sha2=$(cd "$clone" && git checkout -q "$head" 2>/dev/null; "$HACK/prepare-merge.sh" "$base" "$head" feature/merge-me)
rm -rf "$clone"
check "same merge SHA in separate clones" "$sha2" "$sha1"
check "merge parents are main then branch" "$(git log -1 --format=%P "$sha1")" "$base $head"
check "trailer drives the bump" "$(main "$sha1" | field bump)" "minor"
git checkout -q main
git checkout -q -b fix/conflict; echo a > f; git add f; commit -m "a"
git checkout -q main; echo b > f; git add f; commit -m "b"
if "$HACK/prepare-merge.sh" "$(git rev-parse main)" "$(git rev-parse fix/conflict)" fix/conflict >/dev/null 2>&1; then
  check "conflicting merge fails" "succeeded" "failed"
else
  check "conflicting merge fails" "failed" "failed"
fi
check "conflict leaves a clean tree" "$(git status --porcelain | wc -l | tr -d ' ')" "0"

echo
if ((failures)); then echo "$failures failure(s)"; exit 1; fi
echo "all release script tests passed"
