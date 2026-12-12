# AGENTS.md

Guidance for AI coding agents (and humans) working in this repository. `README.md` explains
what ClusterView is, how to run it and why it's designed this way; read its Architecture and
Design decisions sections before changing behavior. This file covers how to work here.

## Workflow

- **`main` only changes through pull requests.** A ruleset requires PRs and the checks
  `checks / Generate, lint, test`, `checks / Fuzz`, `checks / Build image and e2e on kind` and
  `Commit messages`. Never push to `main` or force-push it. Work on a branch, push it, open a PR
  with `gh pr create`. Only merge when the user asks you to, and only once checks are green.
- **Every merge to `main` is released automatically** (`.github/workflows/tag-release.yml`):
  the version is derived from the commits, a tag is pushed, and a signed image plus a GitHub
  release are published. Don't create tags or releases by hand.
- **Commit messages must be [Conventional Commits](https://www.conventionalcommits.org)**
  (`type(scope): description`). The type decides the release: a `feat` makes it minor, `type!:`
  or a `BREAKING CHANGE:` footer makes it major, anything else patch. Pick the type for what
  the change means to users of ClusterView. Enforced by the `commit-msg` hook and by CI
  (`hack/check-commits.sh`). Allowed types: feat, fix, docs, refactor, perf, test, build, ci,
  chore, revert, style.
- Keep one concern per PR. If two open PRs touch the same lines, say so and resolve the
  conflict on the PR that merges second, by merging `main` into it (don't rewrite pushed
  branches).
- Install the hooks once per clone: `make hooks` (credential guard, generated-file drift, lint
  and unit tests before each commit; commit-message check).

## Before you commit

| Run | When |
|---|---|
| `make lint` | Always. Go (golangci-lint, gofmt/goimports), shellcheck, actionlint, JS syntax, manifests, dependency licenses |
| `make unit` | Always. Go unit tests and release-script tests |
| `make test` | Go changes. Adds the envtest controller suite (real API server) and coverage |
| `make generate` | After changing `api/` types or `+kubebuilder` markers; commit the output |
| `make fuzz` | Changes to `internal/cluster` aggregation or `internal/server` handlers |
| `make e2e` | Changes to the operator, manifests, Dockerfile or UI behavior (builds, deploys to kind and runs `hack/e2e.sh`, always on the kind context) |
| `make verify` | Everything CI's verify job runs (generated-file drift, lint, all tests) |

Report test results faithfully, including failures. For UI changes, check them in a browser
(`make dev` for fake data without a cluster, or kind) and describe what you saw.

## Conventions

- **Generated files are never edited by hand:** `api/v1alpha1/zz_generated.deepcopy.go`,
  `deploy/crd/`, `deploy/rbac/role.yaml`. RBAC comes from `+kubebuilder:rbac` markers next to
  the code that needs the permission; least privilege is asserted by `hack/e2e.sh`, so add a
  marker for any new API access and extend the e2e allow/deny checks.
- **Code comments document behavior and contracts** (what a function guarantees, edge cases,
  constraints that break things if removed), not justifications for decisions. Rationale goes
  in the commit message, the PR description, or the README's Design decisions section.
- **Aggregation is pure:** `internal/cluster.Build` and the `Convert*` functions take objects
  and return values, with no I/O. Keep it that way and unit/fuzz-test there.
- **Resource quantities** go through `capped` in `internal/cluster/build.go`; don't convert
  `resource.Quantity` values elsewhere or compare them with `Quantity.Cmp` in that path (see
  the comment there and the caps documented in the README).
- **UI** (`web/static/`) is plain JS with no build step and no dependencies. Insert API data
  with `textContent` only, never `innerHTML`. State that should survive reloads goes in the
  URL hash.
- **Toolchain is Go-only:** extra tools are `go run`/`go install`ed at pinned versions or
  downloaded into `bin/` by the Makefile. Don't add Node, Python or other runtimes to the
  build, CI or release path.
- **Portability:** the Makefile must work with GNU make 3.81 (stock macOS) and 4.x. Shell
  scripts must run on bash 3.2 (stock macOS) and pass shellcheck: no `mapfile`, expand
  possibly-empty arrays as `${a[@]+"${a[@]}"}`. Test scripts in `hack/release-scripts_test.sh`.
- **Docs:** update `README.md` in the same PR when behavior, commands or limits change, and
  `docs/RELEASING.md` when the delivery pipeline, versioning or repository settings change. `CHANGELOG.md` is generated at release time; don't write one.
  Don't name the current release in docs: every merge makes a new one, so link
  `releases/latest` instead.

## Safety

- **Never read, print, copy or commit credentials.** Kubeconfig files (e.g. a
  `*kubeconfig*.yaml` in the repo root) are gitignored and blocked by the pre-commit guard
  (`hack/check-secrets.sh`). Use them only by path: `KUBECONFIG=<file> kubectl …`.
- **Check the kube context before any cluster operation.** Local testing uses the kind cluster
  (`kind-clusterview`); anything else is a real cluster that needs the user's go-ahead first.
- The UI and API are unauthenticated by design and meant to run behind an authenticating
  gateway (README, Security). Don't add public exposure without that context.
- Security issues in dependencies are reported privately to their maintainers; don't describe
  unfixed ones in commits, PRs, issues or code comments.

## Gotchas

- `kubectl port-forward` exits when its pod is replaced; use `make port-forward`, which
  reconnects. Restart a running `make port-forward` after pulling changes to
  `hack/port-forward.sh`: bash reads scripts as it executes them, so editing one under a running
  loop breaks the loop.
- kind images accumulate on Docker's disk; if `kind load` fails with "no space left on
  device", recreate the cluster (`make kind-down kind-up`) rather than deleting unrelated
  Docker data.
- Pushes, tags and comments made with the workflow `GITHUB_TOKEN` don't trigger other
  workflows; that's why tag-release calls the release workflow directly.
- `pull_request_target` is restricted on public repositories by default; tag-release runs on
  push to `main` instead.
- In zsh, `path` is tied to `$PATH`: don't use it as a variable name in shell snippets.
