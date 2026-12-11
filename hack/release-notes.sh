#!/usr/bin/env bash
# Generates summarized Markdown release notes for TAG, covering commits since PREVIOUS.
#
#   hack/release-notes.sh TAG [PREVIOUS] [IMAGE_REF]
#
# Commits are grouped by intent from their subject line (Added / Fixed / Changed), merged pull
# requests and branches are listed, and a one-paragraph summary leads the notes.
# Env: GITHUB_REPOSITORY (owner/repo) enables compare, install and pull request links.
#      BUMP (major|minor|patch) sets the headline; otherwise it is derived from the merged
#      branches. SOURCE_BRANCH and PR_NUMBER add the triggering pull request if its merge
#      commit doesn't name it (squash and rebase merges).
#      FORMAT=changelog emits a dated "## [X.Y.Z] - YYYY-MM-DD" section without install and
#      image details, for hack/changelog.sh.
set -euo pipefail

tag=${1:?usage: release-notes.sh TAG [PREVIOUS] [IMAGE_REF]}
prev=${2:-}
image=${3:-}
repo=${GITHUB_REPOSITORY:-}
format=${FORMAT:-release}
version=${tag#v}

range=$tag
[[ -n "$prev" ]] && range="$prev..$tag"

# Written for bash 3.2 (stock macOS) as well as CI: no mapfile, and empty arrays are expanded
# with ${a[@]+"${a[@]}"} so `set -u` doesn't treat them as unbound.
subjects=()
while IFS= read -r line; do [[ -n "$line" ]] && subjects+=("$line"); done \
  < <(git log --no-merges --reverse --format='%s' "$range")

# merged: "branch|pr" for each merged pull request or branch, oldest first.
merged=()
add_merged() { # branch pr
  local m
  for m in ${merged[@]+"${merged[@]}"}; do [[ "${m%%|*}" == "$1" ]] && return 0; done
  merged+=("$1|$2")
}
while IFS= read -r s; do
  if [[ "$s" =~ ^Merge\ pull\ request\ \#([0-9]+)\ from\ [^/]+/(.+)$ ]]; then
    add_merged "${BASH_REMATCH[2]}" "${BASH_REMATCH[1]}"
  elif [[ "$s" =~ ^Merge\ branch\ \'([^\']+)\' ]]; then
    add_merged "${BASH_REMATCH[1]}" ""
  fi
done < <(git log --merges --reverse --format=%s "$range")
if [[ -n "${SOURCE_BRANCH:-}" ]]; then
  add_merged "$SOURCE_BRANCH" "${PR_NUMBER:-}"
fi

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
if [[ -z "$kind" ]]; then
  kind="patch"
  for m in ${merged[@]+"${merged[@]}"}; do
    case "${m%%|*}" in
      breaking/*) kind="major" ;;
      feature/*) [[ "$kind" == patch ]] && kind="minor" ;;
    esac
  done
fi
[[ -z "$prev" ]] && kind="initial"

# plural N SINGULAR [PLURAL]: "1 fix", "2 fixes"; PLURAL defaults to SINGULAR + "s".
plural() { if (($1 == 1)); then echo "$1 $2"; else echo "$1 ${3:-${2}s}"; fi; }

stats=""
if [[ -n "$prev" ]]; then
  stats=$(git diff --shortstat "$prev" "$tag" | sed 's/^ *//')
fi

{
  if [[ "$format" == changelog ]]; then
    date=$(git log -1 --format=%cs "$tag^{commit}")
    if [[ -n "$repo" ]]; then
      echo "## [$version](https://github.com/$repo/releases/tag/$tag) - $date"
    else
      echo "## [$version] - $date"
    fi
  else
    echo "## ClusterView $version"
  fi
  echo
  case "$kind" in
    initial) echo "First release of ClusterView." ;;
    major) echo "**Major release: contains breaking changes. Review the notes below before upgrading.**" ;;
    minor) echo "Minor release with new functionality; backwards compatible." ;;
    patch) echo "Patch release with fixes and maintenance; backwards compatible." ;;
  esac
  echo
  summary="This release contains $(plural "${#subjects[@]}" commit)"
  ((${#merged[@]})) && summary+=" from $(plural "${#merged[@]}" "merged branch" "merged branches")"
  parts=()
  ((${#breaking[@]})) && parts+=("$(plural "${#breaking[@]}" "breaking change")")
  ((${#added[@]})) && parts+=("$(plural "${#added[@]}" addition)")
  ((${#fixed[@]})) && parts+=("$(plural "${#fixed[@]}" fix fixes)")
  ((${#changed[@]})) && parts+=("$(plural "${#changed[@]}" "other change")")
  if ((${#parts[@]})); then
    joined=$(printf '%s, ' "${parts[@]}")
    summary+=": ${joined%, }"
  fi
  summary+="."
  [[ -n "$stats" ]] && summary+=" ($stats)"
  echo "$summary"
  echo

  # In a changelog, version sections are "##", so these become "####".
  h="###"
  [[ "$format" == changelog ]] && h="####"
  section() { # title items...
    local title=$1; shift
    (($#)) || return 0
    echo "$h $title"
    for item in "$@"; do echo "- $item"; done
    echo
  }
  section "⚠️ Breaking changes" ${breaking[@]+"${breaking[@]}"}
  section "Added" ${added[@]+"${added[@]}"}
  section "Fixed" ${fixed[@]+"${fixed[@]}"}
  section "Changed" ${changed[@]+"${changed[@]}"}

  if ((${#merged[@]})); then
    echo "$h Merged"
    for m in "${merged[@]}"; do
      b=${m%%|*} pr=${m#*|}
      if [[ -n "$pr" && -n "$repo" ]]; then
        echo "- \`$b\` ([#$pr](https://github.com/$repo/pull/$pr))"
      elif [[ -n "$pr" ]]; then
        echo "- \`$b\` (#$pr)"
      else
        echo "- \`$b\`"
      fi
    done
    echo
  fi

  if [[ "$format" != changelog ]]; then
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
  fi
  if [[ -n "$repo" && -n "$prev" ]]; then
    echo "**Full changelog:** https://github.com/$repo/compare/$prev...$tag"
    if [[ "$format" == changelog ]]; then echo; fi
  fi
}
