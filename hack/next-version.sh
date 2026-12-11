#!/usr/bin/env bash
# Computes the next release version for a commit on main.
#
#   hack/next-version.sh [--branch BRANCH] [COMMIT]     (COMMIT defaults to HEAD)
#
# Prints KEY=VALUE lines (suitable for $GITHUB_OUTPUT):
#   version=0.2.0  tag=v0.2.0  previous=v0.1.3  bump=minor  branch=feature/foo
#
# Rules:
#   - No existing vX.Y.Z tag: the first release is 0.1.0.
#   - The bump comes from the branch that was merged into main:
#       breaking/*  -> major     feature/*  -> minor     anything else -> patch
#   - The branch is --branch if given (the tag-release workflow passes the head branch of the
#     pull request the commit belongs to, which works for merge, squash and rebase merges).
#     Otherwise it is read from COMMIT's "Merge pull request #N from <owner>/<b>" or
#     "Merge branch '<b>'" subject. No branch means a patch.
#   - If COMMIT already carries a release tag, that tag is reported with bump=none so reruns
#     are idempotent.
set -euo pipefail

INITIAL_VERSION=0.1.0
SEMVER_TAG_RE='^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$'

# latest_tag: highest vX.Y.Z tag reachable in the repo (pre-release tags are ignored).
latest_tag() {
  semver_tags | tail -n1
}

# semver_tags: all vX.Y.Z tags in ascending semver order (pre-release tags are ignored).
semver_tags() {
  git tag --list 'v*' | grep -E "$SEMVER_TAG_RE" | sort -t. -k1,1V -k2,2n -k3,3n || true
}

# source_branch COMMIT: the merged branch name, or empty for a direct commit.
source_branch() {
  local commit=$1 msg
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
  local branch="" have_branch=false commit existing prev kind version
  if [[ "${1:-}" == "--branch" ]]; then
    branch=${2:?--branch needs a value}
    have_branch=true
    shift 2
  fi
  commit=$(git rev-parse --verify "${1:-HEAD}^{commit}")

  existing=$(git tag --points-at "$commit" --list 'v*' | grep -E "$SEMVER_TAG_RE" | head -n1 || true)
  $have_branch || branch=$(source_branch "$commit")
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
