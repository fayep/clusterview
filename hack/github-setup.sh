#!/usr/bin/env bash
# Configures the GitHub repository for the pull request → release flow. Idempotent.
#
#   hack/github-setup.sh [OWNER/REPO]     (default: the current directory's GitHub repo)
#
# Requires an authenticated `gh` with admin rights on the repository. Applies:
#   - default GITHUB_TOKEN permissions: read-only (each workflow job declares what it needs)
#   - ruleset "main" on the default branch: changes only via pull request, required Checks
#     jobs, no force pushes or deletion
#   - "Allow auto-merge" (lets a PR merge itself once checks pass; off per PR by default)
#   - delete head branches after merge
set -euo pipefail

repo=${1:-$(gh repo view --json nameWithOwner --jq .nameWithOwner)}
echo "Configuring $repo"

# Check run names of the jobs in .github/workflows/checks.yml as called from ci.yml
# (job id "checks"), and ci.yml's own "Commit messages" job. Keep in sync with those files.
checks=(
  "checks / Generate, lint, test"
  "checks / Fuzz"
  "checks / Build image and e2e on kind"
  "Commit messages"
)
github_actions_app_id=15368

gh api -X PUT "repos/$repo/actions/permissions/workflow" \
  -f default_workflow_permissions=read -F can_approve_pull_request_reviews=false
echo "  workflow token default: read-only"

gh repo edit "$repo" --enable-auto-merge --delete-branch-on-merge >/dev/null
echo "  auto-merge allowed; head branches deleted after merge"

status_checks=$(printf '%s\n' "${checks[@]}" |
  jq -R --argjson app "$github_actions_app_id" '{context: ., integration_id: $app}' | jq -s .)
ruleset=$(jq -n --argjson checks "$status_checks" '{
  name: "main",
  target: "branch",
  enforcement: "active",
  conditions: {ref_name: {include: ["~DEFAULT_BRANCH"], exclude: []}},
  rules: [
    {type: "deletion"},
    {type: "non_fast_forward"},
    {type: "pull_request", parameters: {
      required_approving_review_count: 0,
      dismiss_stale_reviews_on_push: true,
      require_code_owner_review: false,
      require_last_push_approval: false,
      required_review_thread_resolution: false
    }},
    {type: "required_status_checks", parameters: {
      strict_required_status_checks_policy: false,
      required_status_checks: $checks
    }}
  ]
}')

existing=$(gh api "repos/$repo/rulesets" --jq '.[] | select(.name == "main") | .id')
if [[ -n "$existing" ]]; then
  gh api -X PUT "repos/$repo/rulesets/$existing" --input - <<<"$ruleset" >/dev/null
  echo "  ruleset 'main' updated"
else
  gh api -X POST "repos/$repo/rulesets" --input - <<<"$ruleset" >/dev/null
  echo "  ruleset 'main' created"
fi

cat <<EOF

Done. Remaining manual steps:
  - After the first release, make the container package public if reviewers should pull it
    without logging in: https://github.com/users/${repo%%/*}/packages/container/${repo##*/}/settings
  - Releases happen when pull requests are merged. To release the current main by hand:
      gh workflow run tag-release.yml -R $repo
EOF
