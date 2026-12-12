# Releasing and delivery

How changes reach `main` and become releases. The README has a summary; this is the full
reference for the pipeline, versioning, the release contents and the repository settings.

## Pull request → main → release pipeline

```
 pull request (opened / updated)
   └─ ci.yml → checks.yml, on GitHub's merge of the PR into main
        ├─ verify: generated-file drift, lint, unit + envtest + script tests
        ├─ fuzz:   30s per fuzz target
        └─ e2e:    build image, deploy to kind, hack/e2e.sh

 pull request merged into main (by a person, or by GitHub auto-merge / merge queue)
   └─ push to main → tag-release.yml
        tag     : next semver from the Conventional Commits since the last release,
                  annotated tag on that commit (the PR is looked up for the notes)
        release : release.yml: make verify on that commit, image, signature, notes, GitHub release
```

Nothing is merged automatically by these workflows; merging stays a pull request decision. To
make passing checks a precondition, `hack/github-setup.sh` requires the check runs
`checks / Generate, lint, test`, `checks / Fuzz`, `checks / Build image and e2e on kind` and
`Commit messages` on `main`. GitHub's own "auto-merge" option and the merge
queue (`merge_group` is already handled by `ci.yml`) work with this unchanged.

**Commit messages** follow [Conventional Commits](https://www.conventionalcommits.org):
`type(scope): description`, where type is one of `feat`, `fix`, `docs`, `refactor`, `perf`,
`test`, `build`, `ci`, `chore`, `revert` or `style`, and the scope is optional. They're
checked by the `commit-msg` hook (`make hooks`) and by the required *Commit messages* check on
every pull request (`hack/check-commits.sh`). Dependabot writes `build(deps):` and `ci(deps):`
messages.

**Versioning** (`hack/next-version.sh`, [semver](https://semver.org)), from the commits since
the last release:

| Commits include | Bump | Example |
|---|---|---|
| a breaking change: `type!:` or a `BREAKING CHANGE:` footer | major | 0.4.2 → 1.0.0 |
| a `feat` | minor | 0.4.2 → 0.5.0 |
| anything else | patch | 0.4.2 → 0.4.3 |

The first release is **0.1.0**. *Tag release* runs on every push to `main`, i.e. every merged
pull request, whatever the merge method. A manual run (`workflow_dispatch`) does the same for
the current `main`. Tagging is idempotent: an already-tagged commit is skipped. Run
`make version` to see what the current checkout would be released as.

**One version, everywhere.** `internal/version` holds `Version`, `Commit` and `BuildDate`,
set at link time with `-ldflags -X`:

| Build | Version |
|---|---|
| Release (`release.yml`) | the tag's semver, e.g. `0.3.0`, with the tagged commit and its commit time (so rebuilds are reproducible) |
| `make build` / `docker-build` / `dev` / `run` | `git describe`, e.g. `0.3.0`, `0.3.0-4-gabc1234` or `0.3.0-dirty`; `0.0.0-dev.<sha>` before the first tag |
| plain `go build` | `dev` |

It's exposed as `clusterview --version`, in the startup log, in the API server User-Agent
(`clusterview/0.3.0`, visible in audit logs), at `GET /api/version`, in the UI header, in the
`clusterview_build_info{version,commit}` metric, in OCI image labels and in the manifests'
`app.kubernetes.io/version` label. e2e asserts that the API and the label both match the
version the image was built with.

**Releases** (`release.yml`; called by tag-release, or by pushing a `vX.Y.Z` tag by hand):
- Builds `linux/amd64` + `linux/arm64` images, cross-compiled rather than emulated, and pushes
  them to `ghcr.io/<owner>/<repo>` as `X.Y.Z`, `X.Y` and `latest`, with SBOM and provenance
  attestations.
- Signs the image keylessly with cosign.
- Publishes a GitHub release titled `ClusterView X.Y.Z` with a digest-pinned `install.yaml`,
  the sample ClusterViews, and summarized release notes from `hack/release-notes.sh`. The notes
  have a headline for the kind of release, a one-line summary ("4 commits from 1 merged
  branch: 1 addition, 2 fixes, …" plus diff stats), sections by commit type (Breaking changes,
  Added, Fixed, Performance, Documentation, Maintenance) with the scope in bold, the merged
  pull requests, install commands, the image digest and a compare link. Commits from before
  the convention are grouped by their first word.
- Runs `make verify` on the tagged commit first, because `main` may have moved since the pull
  request's checks ran, so nothing is published without passing the gate. (Enable "Require
  branches to be up to date" or the merge queue if you also want e2e to have run against the
  exact merge commit.)
- The notes list every pull request merged since the previous release, with links.
- Attaches `CHANGELOG.md`: the notes of every release, newest first, generated from git
  history by `hack/changelog.sh`. It isn't committed to the repository, since `main` only
  changes through pull requests.

**Repository settings:** run `hack/github-setup.sh` once, with `gh` authenticated as a repo
admin. It is idempotent and sets:
- default `GITHUB_TOKEN` permissions to read-only (every workflow job declares the permissions
  it needs, e.g. `contents: write` to tag, `packages: write` to push images),
- a ruleset on `main`: changes only through pull requests, the Checks jobs and *Commit
  messages* must pass, no force pushes or deletion,
- "Allow auto-merge" (opt-in per pull request) and deleting head branches after merge.

Rulesets need a public repository or a paid plan. Making the GHCR package public is a manual
step in the package settings; the script prints the link.

Tags pushed with `GITHUB_TOKEN` don't trigger workflows, so *Tag release* calls the release
workflow directly. Because it runs on the push to `main` rather than on a pull request event, it
always runs with the base repository's token, including for merged pull requests from forks.
That's why it doesn't need `pull_request_target`, which GitHub restricts on public repositories
by default.

Dependabot keeps Go modules, actions and the base image current.

**Licensing:** the project is MIT. `make lint-licenses` (part of `make lint`, so it runs in CI
and the pre-commit hook) fails the build if any dependency compiled into the binary has a
forbidden, restricted, reciprocal or unknown license. Today every dependency is Apache-2.0,
BSD or MIT/ISC. The image ships all third-party license texts under `/licenses`.
