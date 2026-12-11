#!/usr/bin/env bash
# Computes the next release version for a commit on main.
#
#   hack/next-version.sh [COMMIT]     (default: HEAD)
#
# Prints KEY=VALUE lines (suitable for $GITHUB_OUTPUT):
#   version=0.2.0  tag=v0.2.0  previous=v0.1.3  bump=minor  branch=feature/foo
#
# Rules:
#   - No existing vX.Y.Z tag: the first release is 0.1.0.
#   - The bump comes from the branch that was merged into main:
#       breaking/*  -> major     feature/*  -> minor     anything else -> patch
#   - The branch is read from the commit's "Source-Branch:" trailer (written by the
#     merge-to-main workflow), falling back to "Merge branch '<b>'" or
#     "Merge pull request #N from <owner>/<b>" subjects. A direct commit is a patch.
#   - If COMMIT already carries a release tag, that tag is reported with bump=none so reruns
#     are idempotent.
set -euo pipefail

INITIAL_VERSION=0.1.0
SEMVER_TAG_RE='^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$'

# latest_tag: highest vX.Y.Z tag reachable in the repo (pre-release tags are ignored).
latest_tag() {
  git tag --list 'v*' | grep -E "$SEMVER_TAG_RE" | sort -t. -k1,1V -k2,2n -k3,3n | tail -n1 || true
}

# source_branch COMMIT: the merged branch name, or empty for a direct commit.
source_branch() {
  local commit=$1 b msg
  b=$(git log -1 --format='%(trailers:key=Source-Branch,valueonly,separator=)' "$commit" | tr -d '[:space:]')
  if [[ -n "$b" ]]; then echo "$b"; return; fi
  msg=$(git log -1 --format=%s "$commit")
  if [[ "$msg" =~ ^Merge\ branch\ \'([^\']+)\' ]]; then echo "${BASH_REMATCH[1]}"; return; fi
  if [[ "$msg" =~ ^Merge\ pull\ request\ \#[0-9]+\ from\ [^/]+/(.+)$ ]]; then echo "${BASH_REMATCH[1]}"; return; fi
  echo ""
}

# bump_kind BRANCH: major | minor | patch
bump_kind() {
  case "$1" in
    breaking/*) echo major ;;
    feature/*) echo minor ;;
    *) echo patch ;;
  esac
}

# bump VERSION KIND: apply a semver bump to X.Y.Z.
bump() {
  local major minor patch
  IFS=. read -r major minor patch <<<"$1"
  case "$2" in
    major) echo "$((major + 1)).0.0" ;;
    minor) echo "${major}.$((minor + 1)).0" ;;
    patch) echo "${major}.${minor}.$((patch + 1))" ;;
    *) echo "unknown bump kind: $2" >&2; return 1 ;;
  esac
}

main() {
  local commit=${1:-HEAD} existing prev branch kind version
  commit=$(git rev-parse --verify "${commit}^{commit}")

  existing=$(git tag --points-at "$commit" --list 'v*' | grep -E "$SEMVER_TAG_RE" | head -n1 || true)
  branch=$(source_branch "$commit")
  if [[ -n "$existing" ]]; then
    printf 'version=%s\ntag=%s\nprevious=%s\nbump=none\nbranch=%s\n' "${existing#v}" "$existing" "$existing" "$branch"
    return
  fi

  prev=$(latest_tag)
  kind=$(bump_kind "$branch")
  if [[ -z "$prev" ]]; then
    version=$INITIAL_VERSION
  else
    version=$(bump "${prev#v}" "$kind")
  fi
  printf 'version=%s\ntag=v%s\nprevious=%s\nbump=%s\nbranch=%s\n' "$version" "$version" "$prev" "$kind" "$branch"
}

# Allow `source hack/next-version.sh` in tests without running main.
if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
  main "$@"
fi
