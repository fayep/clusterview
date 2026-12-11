#!/usr/bin/env bash
# Generates summarized Markdown release notes for TAG, covering commits since PREVIOUS.
#
#   hack/release-notes.sh TAG [PREVIOUS] [IMAGE_REF]
#
# Commits are grouped by their Conventional Commits type (see conventional.sh): breaking
# changes, feat -> Added, fix -> Fixed, perf -> Performance, docs -> Documentation, everything
# else -> Maintenance. Commits from before the convention are grouped by their first word
# instead. The headline states the kind of release (major/minor/patch, from the version
# numbers), merged pull requests and branches are listed, and a summary leads the notes.
# Env: GITHUB_REPOSITORY (owner/repo) enables compare, install and pull request links.
#      SOURCE_BRANCH and PR_NUMBER add the triggering pull request if its merge commit
#      doesn't name it (squash and rebase merges).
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
# shellcheck source=hack/next-version.sh
source "$(dirname "$0")/next-version.sh"   # semver helpers and conventional.sh

commits=()
while IFS= read -r c; do [[ -n "$c" ]] && commits+=("$c"); done \
  < <(git log --no-merges --reverse --format=%H "$range")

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

breaking=() added=() fixed=() perf=() docs=() maint=() changed=()
for c in ${commits[@]+"${commits[@]}"}; do
  s=$(git log -1 --format=%s "$c")
  body=$(git log -1 --format=%b "$c")
  if cc_parse "$s"; then
    entry=$CC_DESC
    [[ -n "$CC_SCOPE" ]] && entry="**$CC_SCOPE:** $CC_DESC"
    if cc_is_breaking "$s" "$body"; then
      breaking+=("$entry")
      continue
    fi
    case "$CC_TYPE" in
      feat) added+=("$entry") ;;
      fix) fixed+=("$entry") ;;
      perf) perf+=("$entry") ;;
      docs) docs+=("$entry") ;;
      *) maint+=("$entry") ;;
    esac
    continue
  fi
  # Commits from before the convention: group by their first word.
  lower=$(tr '[:upper:]' '[:lower:]' <<<"$s")
  if [[ "$s" == *"BREAKING"* ]]; then
    breaking+=("$s")
  elif [[ "$lower" =~ ^(add|implement|introduce|support|enable|allow|new) ]]; then
    added+=("$s")
  elif [[ "$lower" =~ ^(fix|correct|resolve|repair|prevent|handle|avoid) ]]; then
    fixed+=("$s")
  else
    changed+=("$s")
  fi
done

if [[ -z "$prev" ]]; then
  kind="initial"
else
  kind=$(bump_between "${prev#v}" "$version")
fi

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
  summary="This release contains $(plural "${#commits[@]}" commit)"
  ((${#merged[@]})) && summary+=" from $(plural "${#merged[@]}" "merged branch" "merged branches")"
  parts=()
  ((${#breaking[@]})) && parts+=("$(plural "${#breaking[@]}" "breaking change")")
  ((${#added[@]})) && parts+=("$(plural "${#added[@]}" addition)")
  ((${#fixed[@]})) && parts+=("$(plural "${#fixed[@]}" fix fixes)")
  ((${#perf[@]})) && parts+=("$(plural "${#perf[@]}" "performance improvement")")
  ((${#docs[@]})) && parts+=("$(plural "${#docs[@]}" "documentation change")")
  ((${#maint[@]})) && parts+=("$(plural "${#maint[@]}" "maintenance change")")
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
  section "Performance" ${perf[@]+"${perf[@]}"}
  section "Documentation" ${docs[@]+"${docs[@]}"}
  section "Maintenance" ${maint[@]+"${maint[@]}"}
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
