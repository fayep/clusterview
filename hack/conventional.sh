#!/usr/bin/env bash
# shellcheck disable=SC2034 # CC_* variables are read by the scripts that source this file
# Conventional Commits (https://www.conventionalcommits.org) helpers. Sourced by
# check-commits.sh, next-version.sh and release-notes.sh so that validation, versioning and
# release notes share one definition. Written for bash 3.2 (stock macOS) and later.
#
# A conventional subject is "type(scope)!: description"; scope and "!" are optional. A commit
# is breaking if its subject has "!" or its body has a "BREAKING CHANGE:" (or
# "BREAKING-CHANGE:") footer.

CC_TYPES='feat|fix|docs|refactor|perf|test|build|ci|chore|revert|style'
CC_SUBJECT_RE="^(${CC_TYPES})(\(([a-z0-9._/-]+)\))?(!)?: ([^ ].*)$"
CC_MAX_SUBJECT=100

# cc_parse SUBJECT: returns 0 and sets CC_TYPE, CC_SCOPE, CC_BANG ("!" or "") and CC_DESC if
# SUBJECT is conventional; returns 1 otherwise.
cc_parse() {
  if [[ "$1" =~ $CC_SUBJECT_RE ]]; then
    CC_TYPE=${BASH_REMATCH[1]}
    CC_SCOPE=${BASH_REMATCH[3]}
    CC_BANG=${BASH_REMATCH[4]}
    CC_DESC=${BASH_REMATCH[5]}
    return 0
  fi
  return 1
}

# cc_is_breaking SUBJECT BODY: whether a conventional commit is a breaking change.
cc_is_breaking() {
  cc_parse "$1" || return 1
  [[ -n "$CC_BANG" ]] && return 0
  grep -qE '^BREAKING[ -]CHANGE: ' <<<"$2"
}

# cc_bump RANGE: "major", "minor" or "patch" for the non-merge commits in RANGE (a git
# revision range such as v1.2.0..HEAD): major if any is breaking, else minor if any is a feat,
# else patch. Non-conventional commits count as patch-level.
cc_bump() {
  local kind=patch c subject body
  while IFS= read -r c; do
    [[ -n "$c" ]] || continue
    subject=$(git log -1 --format=%s "$c")
    body=$(git log -1 --format=%b "$c")
    if cc_is_breaking "$subject" "$body"; then
      echo major
      return
    fi
    if cc_parse "$subject" && [[ "$CC_TYPE" == feat ]]; then
      kind=minor
    fi
  done < <(git rev-list --no-merges "$1")
  echo "$kind"
}
