#!/usr/bin/env bash
# Generates summarized Markdown release notes for TAG, covering commits since PREVIOUS.
#
#   hack/release-notes.sh TAG [PREVIOUS] [IMAGE_REF]
#
# Commits are grouped by intent from their subject line (Added / Fixed / Changed), merge
# commits are summarized as "merged branches", and a one-paragraph summary leads the notes.
# Env: GITHUB_REPOSITORY (owner/repo) enables compare, install and pull request links.
#      BUMP (major|minor|patch), SOURCE_BRANCH and PR_NUMBER, when set, describe the merged pull
#      request; otherwise the bump and branches are derived from merge commits in the range.
set -euo pipefail

tag=${1:?usage: release-notes.sh TAG [PREVIOUS] [IMAGE_REF]}
prev=${2:-}
image=${3:-}
repo=${GITHUB_REPOSITORY:-}
version=${tag#v}

range=$tag
[[ -n "$prev" ]] && range="$prev..$tag"

# Written for bash 3.2 (stock macOS) as well as CI: no mapfile, and empty arrays are expanded
# with ${a[@]+"${a[@]}"} so `set -u` doesn't treat them as unbound.
subjects=() branches=()
while IFS= read -r line; do [[ -n "$line" ]] && subjects+=("$line"); done \
  < <(git log --no-merges --reverse --format='%s' "$range")
# shellcheck source=hack/next-version.sh
source "$(dirname "$0")/next-version.sh"   # for source_branch
while IFS= read -r c; do
  b=$(source_branch "$c")
  [[ -n "$b" ]] && branches+=("$b")
done < <(git log --merges --reverse --format=%H "$range")

added=() fixed=() changed=() breaking=()
for s in ${subjects[@]+"${subjects[@]}"}; do
  lower=$(tr '[:upper:]' '[:lower:]' <<<"$s")
  if [[ "$s" == *"BREAKING"* || "$lower" =~ ^[a-z]+(\(.*\))?!: ]]; then
    breaking+=("$s")
  elif [[ "$lower" =~ ^(feat(\(.*\))?:|add|implement|introduce|support|enable|allow|new) ]]; then
    added+=("$s")
  elif [[ "$lower" =~ ^(fix(\(.*\))?:|fix|correct|resolve|repair|prevent|handle|avoid) ]]; then
    fixed+=("$s")
  else
    changed+=("$s")
  fi
done

kind=${BUMP:-}
if [[ -n "${SOURCE_BRANCH:-}" ]]; then
  branches=("$SOURCE_BRANCH")
fi
[[ -n "$kind" ]] || kind="patch"
[[ -n "${BUMP:-}" ]] || for b in ${branches[@]+"${branches[@]}"}; do
  case "$b" in
    breaking/*) kind="major" ;;
    feature/*) [[ "$kind" == patch ]] && kind="minor" ;;
  esac
done
[[ -z "$prev" ]] && kind="initial"

plural() { if (($1 == 1)); then echo "$1 $2"; else echo "$1 ${2}s"; fi; }

stats=""
if [[ -n "$prev" ]]; then
  stats=$(git diff --shortstat "$prev" "$tag" | sed 's/^ *//')
fi

{
  echo "## ClusterView $version"
  echo
  case "$kind" in
    initial) echo "First release of ClusterView." ;;
    major) echo "**Major release: contains breaking changes. Review the notes below before upgrading.**" ;;
    minor) echo "Minor release with new functionality; backwards compatible." ;;
    patch) echo "Patch release with fixes and maintenance; backwards compatible." ;;
  esac
  echo
  summary="This release contains $(plural "${#subjects[@]}" commit)"
  ((${#branches[@]})) && summary+=" from $(plural "${#branches[@]}" "merged branch")"
  parts=()
  ((${#breaking[@]})) && parts+=("$(plural "${#breaking[@]}" "breaking change")")
  ((${#added[@]})) && parts+=("$(plural "${#added[@]}" addition)")
  ((${#fixed[@]})) && parts+=("$(plural "${#fixed[@]}" fix)" )
  ((${#changed[@]})) && parts+=("$(plural "${#changed[@]}" "other change")")
  if ((${#parts[@]})); then
    joined=$(printf '%s, ' "${parts[@]}")
    summary+=": ${joined%, }"
  fi
  summary+="."
  [[ -n "$stats" ]] && summary+=" ($stats)"
  echo "$summary"
  echo

  section() { # title items...
    local title=$1; shift
    (($#)) || return 0
    echo "### $title"
    for item in "$@"; do echo "- $item"; done
    echo
  }
  section "⚠️ Breaking changes" ${breaking[@]+"${breaking[@]}"}
  section "Added" ${added[@]+"${added[@]}"}
  section "Fixed" ${fixed[@]+"${fixed[@]}"}
  section "Changed" ${changed[@]+"${changed[@]}"}

  if ((${#branches[@]})); then
    echo "### Merged branches"
    for b in ${branches[@]+"${branches[@]}"}; do echo "- \`$b\`"; done
    if [[ -n "${PR_NUMBER:-}" && -n "$repo" ]]; then
      echo "- Pull request: https://github.com/$repo/pull/$PR_NUMBER"
    fi
    echo
  fi

  echo "### Install"
  echo
  echo '```sh'
  if [[ -n "$repo" ]]; then
    echo "kubectl apply --server-side -f https://github.com/$repo/releases/download/$tag/install.yaml"
    echo "kubectl wait --for=condition=Established crd/clusterviews.clusterview.example.com"
    echo "kubectl apply -f https://github.com/$repo/releases/download/$tag/clusterview-samples.yaml"
  else
    echo "kubectl apply --server-side -f install.yaml"
    echo "kubectl apply -f clusterview-samples.yaml"
  fi
  echo '```'
  echo
  if [[ -n "$image" ]]; then
    echo "**Image:** \`$image\` (multi-arch: linux/amd64, linux/arm64; signed with cosign keyless, SBOM and provenance attached)"
    echo
  fi
  if [[ -n "$repo" && -n "$prev" ]]; then
    echo "**Full changelog:** https://github.com/$repo/compare/$prev...$tag"
  fi
}
