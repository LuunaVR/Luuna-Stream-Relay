# External Files and Cleanup

This page lists what the project's tooling creates, inside the repository folder and outside it, and how to remove it.
The relay itself writes only to its configured `data_dir`; the rest of this page is about the development scripts.

## Inside the Workspace

Everything the scripts create goes under `.local/`, which Git ignores. It can be deleted at any time. The Go
directory is the largest part: the toolchain, module cache and build cache take a couple of gigabytes after a full
build and test run.

| Path | Purpose | Created by |
|---|---|---|
| `.local/go/` | Go 1.27.4 toolchain, module cache, build cache and temporary files | `scripts/go.sh`, `scripts/go.ps1` |
| `.local/bin/` | Built binaries (`luuna-relay`, `lsr-dev`, `lsr-privacyscan`) | The build command, and the scripts that build first |
| `.local/tools/` | Pinned Gitleaks, actionlint and shellcheck, checksum verified | `scripts/install-tools.sh` |
| `.local/dev/` | A working directory for a local run: configuration, synthetic secrets, data | You, following [local-development.md](local-development.md) |
| `.local/smoke/` | Smoke-test configuration, synthetic secrets and logs | `scripts/smoke-local.sh` |
| `.local/soak/` | Soak-test configuration, synthetic secrets, logs and `soak.csv` | `scripts/soak-local.sh` |
| `.local/ui-demo/` | The dashboard demo: configuration, synthetic secrets, logs, and its data (saved clips, fake Twitch logins, sessions, dock links) | `scripts/ui-demo.sh` |
| `.local/inspector/` | Configuration, synthetic secrets and logs of an inspector test or rehearsal | `scripts/inspector-test.sh` |
| `.local/splice/` | Relay output and logs of a splice test | `scripts/real-splice-test.sh` |
| `.local/captures/` | Captured synthetic streams used as test input | `scripts/obs-capture.ps1` |
| `.local/obs/portable/` | A portable OBS Studio with its own configuration, logs and a throwaway profile | You place it there; `scripts/obs-capture.ps1` configures it |
| `.local/obs/media/` | Synthetic test media (patterns and tones) | `scripts/obs-capture.ps1` |

`scripts/cleanup.sh` also knows `.local/logs/` and `.local/scratch/` and removes them if they exist.

## Outside the Workspace

| Item | What happens |
|---|---|
| An existing Go installation | Used only to bootstrap the pinned toolchain. Its global settings are not changed. The scripts set Go's environment for their own process only. |
| The repository's Git configuration | `scripts/install-hooks.sh` sets `core.hooksPath` to `.githooks` in this repository's own config. Undo with `git config --local --unset core.hooksPath`. |
| The operating system's temporary directory | `scripts/ui-demo.sh` uses one short-lived directory there to keep its saved data between runs and removes it. Go's temporary files stay under `.local/go`. |
| Docker, local run | `docker compose up` in the repository creates, under the Compose project `luuna-stream-relay`, containers, a network and the images `luuna-relay:dev` and `luuna-relay-devtools:dev`. The local `compose.yaml` creates no volumes. Docker's build cache is shared with other projects and is not removed by the cleanup script. |
| The installed OBS configuration | `scripts/obs-capture.ps1` runs only the portable OBS in `.local/obs/portable` and refuses to run without its `portable_mode.txt`. It reads the installed OBS configuration folder before and after a run and warns if anything in it changed. Capture runs open an OBS window for a short time and use the GPU's hardware encoder. |
| A stream key file for an inspector test | You supply it, outside the repository. The script only reads it. Delete it when you no longer need it. |
| Environment variables, registry, PATH, services, firewall | None are changed on a development machine. |

On a production server, `deploy/server-setup.sh` does change the system, on purpose: it installs packages (Docker,
ufw, fail2ban, unattended-upgrades), adds the deployment user to the `docker` group, creates a 2 GB swap file and an
`/etc/fstab` entry, writes `/etc/fail2ban/jail.d/luuna-relay.local`, sets the firewall to your three ports and creates
`/opt/luuna-stream-relay`. The stack then creates the Compose project `luuna-stream-relay` with the volumes
`relay-data`, `caddy-data` and `caddy-config`, the network `internal` and the image `luuna-relay-caddy:local`. See
[deployment.md](deployment.md).

## Cleanup

The cleanup script is for development machines. The production stack uses the same Compose project name, so do not
run `--level all` on a server: it would remove the production volumes.

```sh
./scripts/cleanup.sh --level all            # dry run: lists what would be removed
./scripts/cleanup.sh --level all --apply    # asks you to type the project name first
```

On PowerShell:

```powershell
./scripts/cleanup.ps1 -Level all            # dry run
./scripts/cleanup.ps1 -Level all -Apply
```

Without `--apply` the script only prints its plan. With it, you must type the project name (`luuna-stream-relay`)
before anything is removed. The default level is `stop`. Each level includes the ones before it.

| Level | What it removes |
|---|---|
| `stop` | Stops this project's Docker Compose services. Nothing is deleted. |
| `build` | Also removes `.local/bin`, `.local/go` and `.local/tools`. |
| `runtime` | Also removes `.local/smoke`, `.local/dev`, `.local/logs`, `.local/captures`, `.local/splice`, `.local/scratch` and `.local/obs` (including the portable OBS and its configuration). |
| `all` | Also runs `docker compose -p luuna-stream-relay down --volumes` (this project's containers, network and named volumes), removes the image `luuna-relay:dev`, and removes all of `.local/`. |

The Docker steps are skipped when Docker is not installed or not running. The script refuses to run outside the
project root. It never deletes source files, other Docker projects, shared caches, the installed OBS configuration
or global configuration, and it never runs `docker prune`. It does not remove the `luuna-relay-devtools:dev` image;
remove that one yourself with `docker image rm luuna-relay-devtools:dev`.

### Verify

After `--level all`:

```sh
ls .local                                              # no such directory
docker compose -p luuna-stream-relay ps -a             # lists nothing
docker volume ls --filter name=luuna-stream-relay      # lists nothing
docker image ls luuna-relay                            # no luuna-relay:dev
docker image ls luuna-relay-devtools                   # nothing after you removed it
```

Deleting the repository folder does not remove Docker's containers, images and volumes, which live outside it. Run
the cleanup script first.
