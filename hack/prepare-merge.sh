#!/usr/bin/env bash
# Creates a reproducible merge commit of HEAD_SHA into BASE_SHA and checks it out (detached).
#
#   hack/prepare-merge.sh BASE_SHA HEAD_SHA BRANCH
#
# Identity, timestamps (the branch head's commit time) and message are fixed, so running this
# in different CI jobs yields the same commit SHA. merge-to-main relies on that to push exactly
# the commit that passed the checks. The Source-Branch trailer drives the version bump
# (hack/next-version.sh). Prints the merge commit SHA.
set -euo pipefail
base=${1:?usage: prepare-merge.sh BASE_SHA HEAD_SHA BRANCH}
head=${2:?usage: prepare-merge.sh BASE_SHA HEAD_SHA BRANCH}
branch=${3:?usage: prepare-merge.sh BASE_SHA HEAD_SHA BRANCH}

export GIT_AUTHOR_NAME="github-actions[bot]" GIT_COMMITTER_NAME="github-actions[bot]"
export GIT_AUTHOR_EMAIL="41898282+github-actions[bot]@users.noreply.github.com"
export GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
when=$(git log -1 --format=%cI "$head")
export GIT_AUTHOR_DATE="$when" GIT_COMMITTER_DATE="$when"

git checkout -q --detach "$base"
if ! git merge -q --no-ff --no-edit -m "Merge branch '$branch'" -m "Source-Branch: $branch" "$head" >&2; then
  git merge --abort 2>/dev/null || true
  echo "error: '$branch' does not merge cleanly into main; merge or rebase main into it and push again" >&2
  exit 1
fi
git rev-parse HEAD
