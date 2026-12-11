#!/usr/bin/env bash
# Checks that commit messages follow Conventional Commits (see conventional.sh).
#
#   hack/check-commits.sh --message-file FILE    as a commit-msg hook (hack/hooks/commit-msg)
#   hack/check-commits.sh RANGE                   e.g. origin/main..HEAD; merge commits skipped
#
# Also accepted: git's own "Revert \"...\"" subjects; in --message-file mode only, git-generated
# "Merge ..." subjects and fixup!/squash!/amend! commits (which must be squashed before merging,
# so RANGE mode rejects them). Subjects may be at most CC_MAX_SUBJECT characters.
set -euo pipefail
# shellcheck source=hack/conventional.sh
source "$(dirname "$0")/conventional.sh"

usage() {
  echo "usage: check-commits.sh --message-file FILE | RANGE" >&2
  exit 2
}

# problem SUBJECT [LOCAL]: prints why SUBJECT is unacceptable, or nothing if it's fine.
# LOCAL=1 allows the subjects git generates while you work (merges, fixups).
problem() {
  local s=$1 local_mode=${2:-}
  if [[ -n "$local_mode" && ( "$s" =~ ^Merge\  || "$s" =~ ^(fixup|squash|amend)!\  ) ]]; then
    return 0
  fi
  if [[ "$s" =~ ^(fixup|squash|amend)!\  ]]; then
    echo "fixup!/squash!/amend! commits must be squashed before merging"
    return 0
  fi
  if ((${#s} > CC_MAX_SUBJECT)); then
    echo "subject is ${#s} characters; keep it to $CC_MAX_SUBJECT"
    return 0
  fi
  if [[ "$s" =~ ^Revert\ \".*\"$ ]] || cc_parse "$s"; then
    return 0
  fi
  echo "not a Conventional Commit subject"
}

help_text() {
  cat >&2 <<EOF

Commit subjects must look like "type(scope): description" (scope optional), where type is
one of: ${CC_TYPES//|/, }. Add "!" after the type/scope, or a "BREAKING CHANGE: ..." footer,
for breaking changes. The type decides the release: feat -> minor, breaking -> major,
anything else -> patch. Examples:
  feat(ui): copy identifiers to the clipboard
  fix: keep the node selected while the server restarts
  refactor(controller)!: rename status.nodes to status.nodeSummaries
EOF
}

case "${1:-}" in
  "") usage ;;
  --message-file)
    file=${2:-}
    [[ -f "$file" ]] || usage
    # The subject is the first line that isn't a comment; ignore everything after git's
    # "commit --verbose" scissors line.
    subject=$(sed -e '/^# -* >8 -*$/,$d' -e '/^#/d' -e '/^[[:space:]]*$/d' "$file" | head -n1)
    [[ -n "$subject" ]] || exit 0 # empty message: git aborts the commit itself
    why=$(problem "$subject" local)
    if [[ -n "$why" ]]; then
      echo "commit-msg: $why:" >&2
      echo "  $subject" >&2
      help_text
      exit 1
    fi
    ;;
  *)
    bad=0
    while IFS= read -r line; do
      [[ -n "$line" ]] || continue
      sha=${line%% *} subject=${line#* }
      why=$(problem "$subject")
      if [[ -n "$why" ]]; then
        echo "${sha:0:7} $subject" >&2
        echo "        ^ $why" >&2
        bad=1
      fi
    done < <(git log --no-merges --format='%H %s' "$1")
    if ((bad)); then
      help_text
      exit 1
    fi
    echo "commit messages OK ($1)"
    ;;
esac
