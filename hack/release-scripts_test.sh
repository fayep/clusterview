#!/usr/bin/env bash
# Tests for the release scripts (conventional.sh, check-commits.sh, next-version.sh,
# release-notes.sh, changelog.sh) against throwaway git repositories. Run by `make test-scripts`.
set -euo pipefail
export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=advice.detachedHead GIT_CONFIG_VALUE_0=false

HACK="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=hack/next-version.sh
source "$HACK/next-version.sh"

failures=0
check() { # name got want
  if [[ "$2" == "$3" ]]; then printf '  ok   %s\n' "$1"; else printf '  FAIL %s: got %q, want %q\n' "$1" "$2" "$3"; failures=$((failures + 1)); fi
}
field() { grep "^$1=" | cut -d= -f2-; }
has() { # name expected-substring-of-$notes
  if grep -qF -- "$2" <<<"$notes"; then check "$1" yes yes; else check "$1" "missing: $2" yes; fi
}
lacks() { # name unexpected-substring-of-$notes
  if grep -qF -- "$2" <<<"$notes"; then check "$1" "present: $2" absent; else check "$1" absent absent; fi
}

echo "unit: semver"
check "patch" "$(bump 1.2.3 patch)" "1.2.4"
check "minor resets patch" "$(bump 1.2.3 minor)" "1.3.0"
check "major resets minor+patch" "$(bump 1.2.3 major)" "2.0.0"
check "multi-digit" "$(bump 0.9.19 patch)" "0.9.20"
check "bump_between major" "$(bump_between 1.4.2 2.0.0)" "major"
check "bump_between minor" "$(bump_between 0.1.2 0.2.0)" "minor"
check "bump_between patch" "$(bump_between 0.2.0 0.2.1)" "patch"

echo "unit: conventional subjects"
parse() { if cc_parse "$1"; then echo "$CC_TYPE|$CC_SCOPE|$CC_BANG|$CC_DESC"; else echo invalid; fi; }
check "type and description" "$(parse 'feat: add search')" "feat|||add search"
check "scope" "$(parse 'fix(ui): keep selection')" "fix|ui||keep selection"
check "breaking bang" "$(parse 'refactor(api)!: rename field')" "refactor|api|!|rename field"
check "dependabot style" "$(parse 'build(deps): Bump x from 1 to 2')" "build|deps||Bump x from 1 to 2"
check "unknown type" "$(parse 'feature: add search')" "invalid"
check "missing space" "$(parse 'feat:add search')" "invalid"
check "capitalized type" "$(parse 'Feat: add search')" "invalid"
check "plain sentence" "$(parse 'Add search')" "invalid"
check "uppercase scope" "$(parse 'fix(UI): x')" "invalid"
if cc_is_breaking "feat: x" $'details\n\nBREAKING CHANGE: removes the old API'; then check "BREAKING CHANGE footer" yes yes; else check "BREAKING CHANGE footer" no yes; fi
if cc_is_breaking "feat: x" "mentions BREAKING CHANGE: inline only"; then check "footer must start a line" yes no; else check "footer must start a line" no no; fi

echo "integration: check-commits.sh --message-file"
msgdir=$(mktemp -d)
repo=$(mktemp -d)
trap 'rm -rf "$repo" "$msgdir"' EXIT
msg() { # expected-exit message...
  printf '%s\n' "${@:2}" >"$msgdir/msg"
  if "$HACK/check-commits.sh" --message-file "$msgdir/msg" >/dev/null 2>&1; then got=0; else got=1; fi
  check "hook ${1/0/accepts}: ${2:0:44}" "$got" "${1/accepts/0}"
}
msg 0 "feat(ui): copy identifiers"
msg 0 "fix: keep selection" "" "Longer body."
msg 0 "# a comment first" "docs: explain releases"
msg 0 "Merge branch 'main' into feature"
msg 0 "fixup! feat(ui): copy identifiers"
msg 0 'Revert "feat(ui): copy identifiers"'
msg 1 "Add copy icons"
msg 1 "feat: $(printf 'x%.0s' {1..100})"
printf '\n# only comments\n' >"$msgdir/empty"
if "$HACK/check-commits.sh" --message-file "$msgdir/empty" >/dev/null 2>&1; then check "hook: empty message left to git" yes yes; else check "hook: empty message left to git" no yes; fi

cd "$repo"
git init -q -b main
git config user.email ci@example.com
git config user.name ci
commit() { git commit -q --allow-empty "$@"; }
merge_from() { # branch subject...  (commits on a branch, merged like a GitHub pull request)
  local b=$1; shift
  git checkout -q -b "$b"
  for s in "$@"; do commit -m "$s"; done
  git checkout -q main
  git merge -q --no-ff "$b" -m "Merge pull request #${PRN:-1} from someone/$b"
}

echo "integration: check-commits.sh RANGE"
commit -m "initial"
base=$(git rev-parse HEAD)
merge_from topic "feat: one" "fix(x): two"
check "range: conventional commits pass, merges skipped" \
  "$("$HACK/check-commits.sh" "$base..HEAD" >/dev/null 2>&1 && echo pass || echo fail)" pass
commit -m "Not conventional"
commit -m "fixup! feat: one"
out=$("$HACK/check-commits.sh" "$base..HEAD" 2>&1 || true)
check "range: plain subject reported" "$(grep -c 'not a Conventional Commit subject' <<<"$out")" "1"
check "range: fixup reported" "$(grep -c 'must be squashed' <<<"$out")" "1"
git reset -q --hard HEAD~2

echo "integration: next version"
out=$(main)
check "first release is 0.1.0" "$(field tag <<<"$out")" "v0.1.0"
check "first release has no previous" "$(field previous <<<"$out")" ""
git tag v0.1.0
out=$(main)
check "already tagged -> idempotent" "$(field tag <<<"$out")/$(field bump <<<"$out")" "v0.1.0/none"

merge_from b1 "fix: a" "chore: b" "docs: c"
check "fix/chore/docs -> patch" "$(main | field tag)" "v0.1.1"
git tag v0.1.1

merge_from b2 "fix: a" "feat(ui): b"
out=$(main)
check "any feat -> minor" "$(field tag <<<"$out")" "v0.2.0"
check "bump reported" "$(field bump <<<"$out")" "minor"
check "previous reported" "$(field previous <<<"$out")" "v0.1.1"
git tag v0.2.0

merge_from b3 "feat: a" "refactor(api)!: b"
check "bang -> major" "$(main | field tag)" "v1.0.0"
git tag v1.0.0

merge_from b4 "fix: a" "feat: b" $'chore: c\n\nBREAKING CHANGE: drops Go 1.25'
check "BREAKING CHANGE footer -> major" "$(main | field tag)" "v2.0.0"
git tag v2.0.0

commit -m "Legacy subject"
check "non-conventional -> patch" "$(main | field tag)" "v2.0.1"
git tag v2.0.1

git tag v2.10.0 HEAD 2>/dev/null || true
git tag v2.9.0-rc.1
check "semver ordering (2.10 > 2.9), pre-releases ignored" "$(latest_tag)" "v2.10.0"
git tag -d v2.10.0 v2.9.0-rc.1 >/dev/null

echo "integration: release notes"
PRN=7 merge_from notes "feat(ui): node search" "fix: crash on empty cluster" "perf: cache node list" \
  "docs: release process" "ci: pin shellcheck" "refactor(api)!: rename status field"
PRN=8 merge_from notes2 "Add legacy thing"
git tag v3.0.0
notes=$(GITHUB_REPOSITORY=o/r "$HACK/release-notes.sh" v3.0.0 v2.0.1 img@sha256:x)
has "title" "## ClusterView 3.0.0"
has "headline from version numbers" "**Major release"
has "summary counts" "7 commits from 2 merged branches: 1 breaking change, 2 additions, 1 fix, 1 performance improvement, 1 documentation change, 1 maintenance change"
has "breaking section, scope shown" "### ⚠️ Breaking changes"$'\n'"- **api:** rename status field"
has "feat -> Added, scope shown" "- **ui:** node search"
has "fix -> Fixed" "### Fixed"$'\n'"- crash on empty cluster"
has "perf -> Performance" "### Performance"$'\n'"- cache node list"
has "docs -> Documentation" "### Documentation"$'\n'"- release process"
has "ci -> Maintenance" "### Maintenance"$'\n'"- pin shellcheck"
has "legacy subject grouped by first word" "- Add legacy thing"
lacks "type prefixes stripped" "feat(ui):"
has "merged PRs linked" "[#7](https://github.com/o/r/pull/7)"
has "install link" "https://github.com/o/r/releases/download/v3.0.0/install.yaml"
has "compare link" "https://github.com/o/r/compare/v2.0.1...v3.0.0"
has "image" "img@sha256:x"
notes=$("$HACK/release-notes.sh" v0.2.0 v0.1.1)
has "minor headline" "Minor release"
has "singular" "2 commits from 1 merged branch: 1 addition, 1 fix."
notes=$("$HACK/release-notes.sh" v0.1.0)
has "initial release headline" "First release"

echo "integration: release notes for a squash-merged pull request"
commit -m "fix: squashed change (#42)"
git tag v3.0.1
notes=$(GITHUB_REPOSITORY=o/r SOURCE_BRANCH=fix/squashed PR_NUMBER=42 "$HACK/release-notes.sh" v3.0.1 v3.0.0)
# shellcheck disable=SC2016 # literal backticks (Markdown), nothing to expand
has "PR branch listed" '- `fix/squashed`'
has "PR link" "https://github.com/o/r/pull/42"

echo "integration: changelog"
log=$(GITHUB_REPOSITORY=o/r "$HACK/changelog.sh")
sections=$(grep -E '^## \[' <<<"$log" | sed -E 's/^## \[([^]]+)\].*/\1/' | tr '\n' ' ')
check "newest first, semver order" "$sections" "3.0.1 3.0.0 2.0.1 2.0.0 1.0.0 0.2.0 0.1.1 0.1.0 "
notes=$log
has "changelog title" "# Changelog"
has "section links to release" "## [3.0.1](https://github.com/o/r/releases/tag/v3.0.1) - "
has "subsections nested under versions" "#### Fixed"
lacks "no install blocks in changelog" "### Install"

echo
if ((failures)); then echo "$failures failure(s)"; exit 1; fi
echo "all release script tests passed"
