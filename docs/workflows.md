# Workflows, Hooks and Releases

This page covers the GitHub workflows, the local git hooks, the commit message rule, the privacy scan, the
versioning policy and how a release is made.

## GitHub Workflows

The workflows are in `.github/workflows`. Every action is pinned to an exact commit, and jobs have read-only
permissions unless they need more.

| Workflow | Runs on | What it does |
|---|---|---|
| CI | Every push to `main`, every pull request, weekly, manual, and as the first step of a release | Runs gofmt, `go vet`, staticcheck and the whole test suite with the race detector on Linux, with the Go build cache kept between runs. Runs `go vet` and the suite on Windows. Builds the container image with a start-up and health smoke test. These three are skipped when a push or pull request changes only Markdown files. Always runs the privacy scan and lints the workflows. |
| Security | Push to `main` and pull requests (not for Markdown-only changes), weekly, manual | Runs `govulncheck` on the code. Runs CodeQL for Go and JavaScript on public repositories only. |
| Image Scan | Changes to `Dockerfile`, `go.mod`, `deploy/` or the workflow itself, weekly, manual | Builds the image and fails on known fixable HIGH or CRITICAL vulnerabilities. It also checks the Dockerfiles for risky settings. The scanner is Trivy, a pinned release verified by checksum. |
| Publish Release | A manual run with a version, and a release being published on GitHub | A manual run checks the version against the code, re-runs CI, builds the binaries and creates a **draft** release with notes from `CHANGELOG.md`. Publishing the draft builds and pushes the container image. |
| Deploy | Manual, with approval | Copies the stack files to the server and runs the rollback-safe deploy script. Does nothing until enabled. |
| Commit format | Push to `main`, pull requests | Checks that every commit message follows the commit message rule. |

### CI

| Job | Checks |
|---|---|
| Test Linux | FFmpeg with libx265 is installed. Then `gofmt -l cmd internal`, `go vet ./...`, staticcheck, `go test -race -count=1 ./...` and a build of `./cmd/...`. |
| Test Windows | `go vet ./...` and `go test -count=1 ./...`. |
| Privacy Scan | `scripts/install-tools.sh` then `scripts/privacy-scan.sh`. |
| Lint Workflows | actionlint over the workflow files. |
| Docker Image | Builds the image, checks that it has FFmpeg with libx265 and runs as user 10001, then runs it with a read-only filesystem and checks the health check, `/readyz` and the version reported by `/api/v1/about`. |

### Security

`govulncheck` checks the Go standard library and code the relay is built with. CodeQL is skipped on a private
repository because code scanning there needs a paid plan. The weekly run catches new advisories that appear without a
change to the repository.

### Publish Release

Releases start as drafts and nothing is public until you publish one.

**Part 1, by hand:** in Actions, run Publish Release with a version such as `v1.2.3`. A version job first checks that the version looks like `vX.Y.Z`, that the tag does not exist yet, that the run is on `main` and, unless it has a suffix, that it equals the version in `cmd/luuna-relay/main.go` and the `Dockerfile`. After CI passes, the draft job:

- takes the release notes from the matching entry in `CHANGELOG.md` and refuses an entry that is missing, or one that uses sections other than Added, Updated, Fixed and Removed, or uses them out of that order;
- builds `luuna-relay` for Linux (amd64 and arm64) and Windows (amd64) with `CGO_ENABLED=0`, packs each with the license, the third-party notices, `README.md`, `examples/`, `deploy/` and `docs/`, and writes `SHA256SUMS`;
- creates a **draft** release with those files and the notes (a draft left by an earlier run of the same version is refreshed instead).

**Part 2, when you publish:** you open the draft under Releases, read it, edit the notes if you like, and click Publish release. That creates the tag on the commit that was checked and starts the image job, which builds the container image with the tag as its version and pushes it to `ghcr.io/<owner>/luuna-stream-relay:<tag>`.

Provenance attestations are created for the binaries and the image on public repositories only. Nothing in this workflow deploys. Deploying is the separate Deploy workflow, described in [deployment.md](deployment.md).

### Deploy

The workflow needs the repository variable `DEPLOY_ENABLED` set to `true`, the `production` environment with a
required reviewer, and the environment secrets `DEPLOY_HOST`, `DEPLOY_USER`, `DEPLOY_SSH_KEY` and
`DEPLOY_KNOWN_HOSTS`. The variables `DEPLOY_PATH` and `DEPLOY_SSH_PORT` (default 22) say where and how to connect.
It takes a release tag as input, checks that it looks like one, copies `compose.prod.yaml`, `Caddyfile`,
`Dockerfile.caddy` and `remote-deploy.sh` to the server, and runs the script with the matching image. The full setup is in
[deployment.md](deployment.md).

### Dependabot

`.github/dependabot.yml` proposes weekly updates for the pinned GitHub Actions, the base images in the `Dockerfile`
and the images in `deploy/`.

### Demo Site

The demo linked from the README is not built by a workflow. It is the `pages` branch, which GitHub Pages publishes
as it is (Settings, Pages, Deploy from a branch, `pages`, `/ (root)`). The branch holds copies of the dashboard and dock
files from `main` plus `assets/mock.js`, a small simulation that answers the API calls, so nothing in it contacts a
relay, OBS or Twitch. When the dashboard changes, check out `pages` in a separate worktree and run `build.sh` there
with the path to `internal/control/web` (its README has the exact command). The hooks and the privacy scan work in a
worktree like in any checkout: they scan the worktree you commit or push from.

## Git Hooks

Turn the hooks on once per clone:

```sh
./scripts/install-hooks.sh
```

This sets `core.hooksPath` to `.githooks` for this repository only. Undo it with
`git config --local --unset core.hooksPath`. The hooks need the tools from `./scripts/install-tools.sh` for the
Gitleaks part of the scan.

| Hook | What it does |
|---|---|
| `pre-commit` | Runs the privacy scan on the staged snapshot (`scripts/privacy-scan.sh --staged`). |
| `commit-msg` | Checks the message against the commit message rule. |
| `pre-push` | Checks the message of every commit being pushed, runs the privacy scan on the checkout you push from, runs the project rules on every file version the pushed commits bring in (including one that a later commit removes), and runs Gitleaks over the history that is being pushed. |

## Commit Message Format

`scripts/commit-message-check.sh` holds the rule. A commit message is one line:

- `type: subject`, where the type is one of `feat`, `fix`, `docs`, `test`, `refactor`, `perf`, `chore`, `build`,
  `ci`, `style` or `revert`;
- at most 72 characters;
- all lowercase, including acronyms and names (`obs`, not `OBS`);
- no commas;
- no body, no description and no trailers (so no `Co-Authored-By`).

Merge commits are not checked; squash and push one commit instead. For example:

```
fix: keep the fallback running while the buffer drains
```

The `commit-msg` and `pre-push` hooks enforce the rule on your machine. The Commit format workflow runs
`scripts/check-commit-messages.sh` over the commits of a push or pull request and reports a broken message on GitHub. When the commit it compares against no longer exists (after a force push), it
checks only the newest commit.

## Privacy Scan

`scripts/privacy-scan.sh` is the publication gate. It runs `cmd/lsr-privacyscan`, which applies the project's own
rules and then Gitleaks (configured in `.gitleaks.toml`). It fails closed: a missing scanner, an unreadable file or any
finding stops the commit or push. Output names only the file, the line and the rule, never the matched text.

The project rules report:

- local absolute paths (Windows user paths, UNC paths, `/home/` and `/Users/` paths);
- private keys, relay keys, Twitch stream keys and OAuth tokens;
- IP addresses other than loopback and the documentation ranges (`192.0.2.0/24`, `198.51.100.0/24`,
  `203.0.113.0/24`);
- e-mail addresses other than generic example and GitHub no-reply addresses;
- the current operating system account name and host name;
- real `.env` files, and files that cannot be reviewed as text, such as archives, executables, databases, key and
  certificate files and packet captures.

A line can carry the pragma `lsr-privacy:allow` with a reason for a generic example that is reviewed and safe.

To add values specific to you, such as a real host name or account name, put one regular expression per line in a file
outside the repository and point `LSR_PRIVATE_PATTERNS_FILE` at it. Blank lines and lines starting with `#` are
ignored.

```sh
./scripts/install-tools.sh     # pinned Gitleaks, actionlint and shellcheck into .local/tools
./scripts/privacy-scan.sh      # the working tree
./scripts/privacy-scan.sh --staged
./scripts/privacy-scan.sh --pushed <commit>   # what pushing that commit would publish (project rules only)
```

The script scans the repository it is run from, which can be a linked git worktree, and takes Gitleaks and its
configuration from the checkout that holds the script. `--pushed` reads every file version reachable from the commit
that no remote-tracking branch has yet, so content that was added and then removed in a later commit is still checked.
The pre-push hook runs it for each pushed commit and runs Gitleaks over the history itself.

## Versioning

The project uses `MAJOR.MINOR.PATCH`:

| Part | When it changes |
|---|---|
| Minor | A new feature. |
| Patch | Fixes, layout changes and wording. |
| Major | Only deliberately. |

The version is written in two places that must match:

- `var version` in `cmd/luuna-relay/main.go`, shown in the dashboard footer;
- `ARG VERSION` at the top of the `Dockerfile`.

Change both in the same commit and add an entry to `CHANGELOG.md`. The Publish Release workflow refuses a version that
does not match them, and the builds it makes carry the version of the tag.

## Cutting a Release

1. Update the version in `cmd/luuna-relay/main.go` and the `Dockerfile`, and add the entry to `CHANGELOG.md` with the sections Added, Updated, Fixed and Removed (in that order, leaving out empty ones).
2. Commit it with a message that follows the rule above, and push it to `main`. Wait for CI to pass.
3. In Actions, run Publish Release with the version (for example `v0.2.14`). It creates the draft release.
4. Open the draft under Releases, check the notes and files, and click Publish release. The image is then pushed to `ghcr.io/<owner>/luuna-stream-relay:v0.2.14`.
5. Deploy it with the Deploy workflow or `remote-deploy.sh`, as described in [deployment.md](deployment.md).
