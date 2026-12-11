#!/usr/bin/env bash
# Computes the next release version for a commit on main.
#
#   hack/next-version.sh [COMMIT]     (default: HEAD)
#
# Prints KEY=VALUE lines (suitable for $GITHUB_OUTPUT):
#   version=0.2.0  tag=v0.2.0  previous=v0.1.3  bump=minor
#
# Rules:
#   - No existing vX.Y.Z tag: the first release is 0.1.0.
#   - Otherwise the bump comes from the Conventional Commits since the latest tag (see
#     conventional.sh): major if any commit is breaking ("type!:" or a "BREAKING CHANGE:"
#     footer), minor if any is a "feat", patch otherwise.
#   - If COMMIT already carries a release tag, that tag is reported with bump=none so reruns
#     are idempotent.
set -euo pipefail

INITIAL_VERSION=0.1.0
SEMVER_TAG_RE='^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$'

# shellcheck source=hack/conventional.sh
source "$(dirname "${BASH_SOURCE[0]}")/conventional.sh"

# semver_tags: all vX.Y.Z tags in ascending semver order (pre-release tags are ignored).
semver_tags() {
  git tag --list 'v*' | grep -E "$SEMVER_TAG_RE" | sort -t. -k1,1V -k2,2n -k3,3n || true
}

# latest_tag: highest vX.Y.Z tag in the repository.
latest_tag() {
  semver_tags | tail -n1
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

# bump_between OLD NEW: the kind of change between two X.Y.Z versions (major|minor|patch).
bump_between() {
  local a1 a2 b1 b2 _
  IFS=. read -r a1 a2 _ <<<"$1"
  IFS=. read -r b1 b2 _ <<<"$2"
  if ((b1 != a1)); then echo major; elif ((b2 != a2)); then echo minor; else echo patch; fi
}

main() {
  local commit existing prev kind version
  commit=$(git rev-parse --verify "${1:-HEAD}^{commit}")

  existing=$(git tag --points-at "$commit" --list 'v*' | grep -E "$SEMVER_TAG_RE" | head -n1 || true)
  if [[ -n "$existing" ]]; then
    printf 'version=%s\ntag=%s\nprevious=%s\nbump=none\n' "${existing#v}" "$existing" "$existing"
    return
  fi

  prev=$(latest_tag)
  if [[ -z "$prev" ]]; then
    version=$INITIAL_VERSION
    kind=initial
  else
    kind=$(cc_bump "$prev..$commit")
    version=$(bump "${prev#v}" "$kind")
  fi
  printf 'version=%s\ntag=v%s\nprevious=%s\nbump=%s\n' "$version" "$version" "$prev" "$kind"
}

# Allow `source hack/next-version.sh` in tests without running main.
if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
  main "$@"
fi
