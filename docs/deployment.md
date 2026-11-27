# Deployment Guide

This guide sets up the relay on a small VPS. The stack is the relay and Caddy in Docker. Caddy serves the
dashboard over HTTPS with a wildcard certificate, and the relay accepts OBS over rtmps using the same
certificate. Ports 80 and 443 are never opened; the dashboard port and the ingest port are ones you choose.

```mermaid
flowchart LR
  OBS["OBS at home"] -->|"rtmps, your ingest port"| Relay
  Browser["Browser or OBS dock"] -->|"https, your web port"| Caddy
  subgraph VPS["Your VPS, Docker network 198.51.100.0/24"]
    Caddy["Caddy<br/>198.51.100.11, port 8443"] -->|"http, port 8080"| Relay["Relay<br/>198.51.100.10, ports 1936 and 8080"]
    Caddy -.->|"certificate files, volume caddy-data"| Relay
  end
  Caddy -.->|"DNS challenge"| DNS["Porkbun DNS API"]
  Relay -->|"rtmps"| Twitch["Twitch"]
```

The server, the domain and the accounts are yours; the project does not provide or create any of them.

## 1. What You Need

- **A Linux VPS.** The image is built for x86-64. The relay does not re-encode video, and FFmpeg runs only briefly
  while a fallback is prepared, so 2 vCPU and 2 GB of memory are a reasonable size (the stack limits the relay
  container to 1.4 GB). Bandwidth matters more: the relay receives your stream from OBS and sends the same amount
  to Twitch, and a prepared fallback is padded to the same bitrate. A 9 Mbps stream needs 9 Mbps in and 9 Mbps out
  plus headroom, and a data allowance that covers your streaming hours. Choose a region close to you or to your
  Twitch ingest.
- **A domain with DNS at Porkbun**, for example `example.net`. The certificate is requested through Porkbun's API
  (the Caddy image is built with the Porkbun DNS plugin); another DNS provider would need a different plugin.
  The server's host name is a long random label under the domain, such as `x7k2m9qp4d.example.net`, with an `A`
  record pointing at the server. The certificate is one wildcard for `*.example.net`, so only the wildcard appears
  in public certificate logs, never the host name. It renews itself. The bare `example.net` is not covered by a
  wildcard.
- **Three ports you choose**, none of them a common one (not 80, 443, 8080, 22 or 1935): one for SSH, one for the
  dashboard over https (`LSR_WEB_PORT`) and one for rtmps from OBS (`LSR_INGEST_PORT`). Any unused port between
  1024 and 65535 works with the setup script, and 20000 to 60000 is a sensible range. An uncommon port does not stop
  a determined scanner, but it keeps out automated sweeps of the usual ports.
- **A Porkbun API key and secret**, with API access switched on for the one domain used here (Account, API Access,
  then the domain's details). A Porkbun key is not limited to one domain: it can change the DNS of every domain that
  has API access on. Enable it only for this domain, keep the key only in the server's `.env` (`chmod 600`), and
  revoke it if the server is ever in doubt.
- **A GitHub account with this repository**, and the Twitch application used for sign-in (see
  [twitch-setup.md](twitch-setup.md)).

## 2. Prepare the Server

1. Create a non-root user for the deployment, allow SSH keys only (disable password login) and keep the system
   updated. Move SSH to your own port (`Port` in `/etc/ssh/sshd_config`). Open the new port in the firewall and test
   a second login before closing the old one. If your home address is stable, allow SSH only from that address
   (`ufw allow from <your address> to any port <your SSH port>`). If you deploy from GitHub, set the repository
   variable `DEPLOY_SSH_PORT` to that port.
2. Install Docker, the firewall rules, fail2ban, a 2 GB swap file and automatic security updates with
   `deploy/server-setup.sh`. Copy it to the server and run it as the deployment user:
   ```sh
   SSH_PORT=<your SSH port> WEB_PORT=<web port> INGEST_PORT=<ingest port> bash server-setup.sh
   ```
   The script uses Ubuntu's own `docker.io` and `docker-compose-v2` packages. It refuses to run unless SSH is already
   listening on your SSH port, so the firewall cannot lock you out, and it does not change the SSH settings. It opens
   only your three ports, bans repeated failed SSH logins, and creates `/opt/luuna-stream-relay` with a
   `config/secrets` directory. Log out and in once afterwards so the docker group applies.

## 3. Secrets and Configuration

All of this stays on the server and none of it goes into GitHub. Replace `example.net`, `x7k2m9qp4d` and the ports
with your own values.

```sh
cd /opt/luuna-stream-relay
umask 077

# The operator token (for scripts and break-glass use) and the key that encrypts saved
# Twitch logins. Each is a random 256-bit value. There is no relay key to make by hand:
# the relay makes one for every streamer and shows it on the dashboard (Connections tab).
gen() { printf 'lsr_%s' "$(openssl rand -base64 32 | tr '+/' '-_' | tr -d '=\n')"; }
gen > config/secrets/admin.token
gen > config/secrets/account-encryption.key

# The Twitch application's client secret, from the Twitch developer console.
printf '%s' 'PASTE-THE-CLIENT-SECRET' > config/secrets/twitch-client-secret
```

Copy `deploy/relay.example.json` to `config/relay.json` and replace the placeholders:

- the host name and zone everywhere they appear, including the certificate file names under `wildcard_.<zone>`;
- the public ingest address (`ingest.public_url`) and the redirect URL (`twitch.redirect_url`), with your web and
  ingest ports;
- your Twitch client id;
- your numeric Twitch user id, as the channel's `twitch_user_id` and in `twitch.admin_user_ids`.

Copy `deploy/env.example` to `.env` and set `LSR_ZONE`, `LSR_HOST`, `LSR_WEB_PORT`, `LSR_INGEST_PORT`, and the
Porkbun key and secret. `LSR_IMAGE` is written by the deploy script.

The relay container runs as user 10001. Give it the configuration and keep it unreadable to everyone else:

```sh
sudo chown -R 10001:10001 config && sudo chmod -R u=rX,go-rwx config
```

The template starts the channel in `private-test` mode with `publishing.public_unlock` off. Leave that until you
have tested on the real server (see [Going Live](#9-going-live)).

### Who May Use the Relay

By default only the admins (`twitch.admin_user_ids`) and the owners of the channels in `channels` can use the
relay. To let other people ask for access, add an `access` section. Anyone can then sign in with Twitch, but they
only see a page to read the terms and request access until an admin approves them in the Admin tab (Access
Requests). `channel` is the template for the channel made for each approved person. It must use
`stream_key_source` `twitch` and must not set `id`, `twitch_user_id`, `ingest_key_sha256` or `fallback_clip`. The
list is kept in `data_dir/access.json`.

```json
"access": { "enabled": true, "channel": { "output": { "server_url": "rtmps://live.twitch.tv/app", "stream_key_source": "twitch", "mode": "private-test" } } }
```

The Terms of Service & Privacy page (`internal/control/web/assets/tos.js`) is plain text written by the project and
is not legal advice. Have it reviewed for your country before you invite other people. When you change it, change
`TermsVersion` in `internal/access/access.go` and the version in `tos.js` together, so everyone has to accept the
new terms.

## 4. Twitch Application Redirect URL

In the Twitch developer console, add this OAuth redirect URL to your application, with your host name and web port:

```
https://x7k2m9qp4d.example.net:47213/auth/twitch/callback
```

It must match `twitch.redirect_url` in `config/relay.json` exactly. The full registration of the application is in
[twitch-setup.md](twitch-setup.md).

## 5. Deploy

Both routes use the same stack files: `compose.prod.yaml`, `Caddyfile`, `Dockerfile.caddy` and `remote-deploy.sh`
from `deploy/`, placed in `/opt/luuna-stream-relay` next to `config/` and `.env`. Caddy needs a minute to obtain the
certificate on the first start, and the rtmps port answers once the certificate exists.

### From a Release Image

A release (a tag `vX.Y.Z`, see Publish Release in [workflows.md](workflows.md)) makes the workflow publish the image to GitHub's container registry as
`ghcr.io/<owner>/luuna-stream-relay:vX.Y.Z` (owner in lower case). If the package is private, log the server in once
with a fine-grained token that can only read packages:

```sh
echo "$READ_PACKAGES_TOKEN" | docker login ghcr.io -u YOUR-GITHUB-USER --password-stdin
```

Copy the four files from `deploy/` to `/opt/luuna-stream-relay`, then run:

```sh
cd /opt/luuna-stream-relay && chmod +x remote-deploy.sh
./remote-deploy.sh ghcr.io/your-github-user/luuna-stream-relay:v0.2.4
```

The script accepts only a `ghcr.io` image reference. It records the image in `.env`, pulls it, builds the Caddy
image, starts the stack and waits up to about two minutes for the relay's health check. If the new image does not
become healthy, it goes back to the previous image on its own.

### Building on the Server from Source

Without a release image, build it on the server. Clone the repository (or copy `Dockerfile`, `go.mod`, `LICENSE`,
`THIRD_PARTY_NOTICES.md`, `cmd/` and `internal/`) and build:

```sh
docker build -t luuna-relay:local .
```

In `/opt/luuna-stream-relay`, set `LSR_IMAGE=luuna-relay:local` and `COMPOSE_FILE=compose.prod.yaml` in `.env` (see
`env.example`), then start the stack:

```sh
docker compose build caddy
docker compose up -d
```

### Check the Result

Open `https://x7k2m9qp4d.example.net:47213/` (your host name and web port) and sign in with Twitch.

Then check from another computer that the server shows nothing to someone who does not know its name, using the
server's address and your ports:

```sh
curl -sk https://<server address>:<web port>/ ; echo "exit $?"        # must fail: no certificate, no page
openssl s_client -connect <server address>:<ingest port> </dev/null    # must fail the handshake and show no certificate
nmap -p 80,443,8080 <server address>                                   # must show closed or filtered
```

A client that names the wrong host, or no host, is refused before it sees a certificate.

## 6. Point OBS at the Relay

The address for OBS is on the dashboard's Connections tab, in Getting Started. It has the form
`rtmps://x7k2m9qp4d.example.net:41936/app/<relay key>`, with the key blurred until clicked. The full OBS setup
(Twitch service, custom server, Enhanced Broadcasting and the VOD track) is in [obs-setup.md](obs-setup.md).

Two settings in `config/relay.json` matter here:

- `ingest.public_url` is the address the relay is reached at. The dashboard shows each streamer that address with
  their own key added.
- `ingest.require_address_approval` is on by default. The first connection from a new address is refused and appears
  on the Connections tab to approve. Approved addresses are kept in `addresses.json` in the data directory.

## 7. Automated Deploys from GitHub

The Deploy workflow copies the four stack files to the server and runs `remote-deploy.sh` over SSH, after a person
approves the run. It is manual (`workflow_dispatch`) and does nothing until it is enabled.

1. In the repository under Settings, Environments, create `production` and add yourself as a required reviewer.
2. In that environment, add the secrets:
   - `DEPLOY_HOST`: the server's address.
   - `DEPLOY_USER`: the deployment user.
   - `DEPLOY_SSH_KEY`: a dedicated key pair used for nothing else (`ssh-keygen -t ed25519`), with the public half in
     that user's `authorized_keys`.
   - `DEPLOY_KNOWN_HOSTS`: the server's host key line. Take it from the provider's console or compare the
     fingerprint; do not trust a first scan.
3. In Settings, Secrets and variables, Variables, add `DEPLOY_PATH` (`/opt/luuna-stream-relay`), `DEPLOY_ENABLED`
   set to `true`, and `DEPLOY_SSH_PORT` if SSH is not on port 22.
4. Under Actions, run Deploy with a release tag such as `v0.2.4` and approve it.

The relay's configuration and secrets stay on the server. GitHub holds only the access needed to deploy. See
[workflows.md](workflows.md) for how the workflow fits with the others.

## 8. Operating the Relay

Run these in `/opt/luuna-stream-relay`.

| Task | How |
|---|---|
| Update | Tag a release, then run Deploy (or `./remote-deploy.sh <image>` by hand). |
| Roll back | Run Deploy with an older tag, or `./remote-deploy.sh` with the older image. |
| Logs | `docker compose logs -f relay`. The Admin tab also shows recent log lines. |
| Health | `https://x7k2m9qp4d.example.net:47213/readyz` answers `200` when every channel is responding. |
| Restart after a config change | `docker compose restart relay`. The configuration is read at start. |
| Stop a stream in an emergency | Stop Stream on the dashboard, or from the server: `curl -X DELETE -H "Authorization: Bearer $(cat config/secrets/admin.token)" http://198.51.100.10:8080/api/v1/channels/main/output`, or `docker compose stop relay`. |

**Back up** the data volume and keep `config/` and `.env` somewhere safe. The volume holds saved fallback clips,
learned encoder settings, encrypted Twitch logins, sessions, dock links, the approval list and usage records:

```sh
docker run --rm -v luuna-stream-relay_relay-data:/d -v "$PWD":/b busybox tar czf /b/relay-data.tgz -C /d .
```

Certificates renew automatically, and the relay picks up a renewed certificate without a restart.

## 9. Going Live

Until you change the settings below, every start on the server is a Twitch private bandwidth test that nobody can
watch. A real broadcast needs three separate things, so that it cannot happen by accident:

| Switch | Where | Value |
|---|---|---|
| `publishing.public_unlock` | `config/relay.json` | `true` |
| `LSR_PUBLIC_PUBLISH_UNLOCK` | environment of the relay container | `i-understand-this-goes-live` |
| `output.mode` of the channel | `config/relay.json` | `public` |

The relay allows a public session only when the first two are both set. It never allows one while running tests or
in CI. The channel mode is the most the channel may do: with `public` set, the dashboard's Test Broadcast switch
(Advanced tab) decides each time. Test Broadcast is on by default, and Start then sends a private test. Turning it
off asks for confirmation, and the next Start goes live and may notify followers. On a channel whose mode is
`private-test`, the switch is disabled and the relay only sends tests. The same applies to the `access.channel`
template for approved people.

`private-test` mode needs `publishing.allow_private_test` to be `true`, which the template sets.

`compose.prod.yaml` passes `LSR_PUBLIC_PUBLISH_UNLOCK` from `.env` to the relay container, and it is empty by default.
To unlock, add this line to `.env` on the server:

```sh
LSR_PUBLIC_PUBLISH_UNLOCK=i-understand-this-goes-live
```

Then edit `config/relay.json` (`public_unlock` and the channel's `mode`), and run `docker compose up -d --force-recreate relay` so the
relay starts with the variable and the configuration, and confirm the lock state in the log:

```sh
docker compose logs relay | grep "publishing lock"
```

The line shows `"public_unlocked":true` when a live broadcast is possible. To lock it again, set `public_unlock` back to `false` or
remove the variable, and recreate the relay the same way.

Go through the private tests on the real server first. [twitch-setup.md](twitch-setup.md) describes Test Broadcast
and going live from the Twitch side.

## 10. Security Notes

- Only your three chosen ports (SSH, dashboard, rtmps) face the internet, never 80 or 443. The control API is
  reachable only through Caddy over HTTPS.
- The layers, none of which is the only one: uncommon ports; a wildcard certificate, so the host name is not in the
  public certificate logs; a host name nobody would guess; Caddy answering only that exact host (any other name
  under the zone is closed without an answer); the rtmps port answering only a client that asks for that host name
  (`ingest.tls_any_server_name` turns this off); key-only SSH from your address; a relay key per streamer; and the
  address approval list.
- The relay container runs read-only as an unprivileged user, with all capabilities dropped and
  `no-new-privileges`. Caddy also runs unprivileged.
- The relay key travels only over rtmps. Never use a plain `rtmp://` address across the internet.
- The operator token is for scripts and break-glass use. The sign-in page does not offer it when Twitch sign-in is
  configured.
- Dock links are bearer URLs. Treat them like passwords and reset them on the Connections tab if one leaks.
- Keep the deploy key limited to the deployment user, and rotate it if anything leaks.
