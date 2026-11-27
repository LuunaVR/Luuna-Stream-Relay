# Deployment guide

How to run the relay on a VPS. **Nothing here has been run on a real server yet**
(there is no server); the pieces were tested locally and the workflows are
linted. Expect to fix small things on the first real deploy and tell the project
what they were. The project never buys or creates anything: the server, the
domain and the accounts are yours.

```
 OBS ──rtmps :<ingest port>──────▶ relay ──rtmps──▶ Twitch
 browser ──https :<web port>──▶ Caddy ──▶ relay (:8080, internal only)

 Ports 80 and 443 are never opened. The two public ports and SSH are ones you choose.
```

## 1. What you need

- A Linux VPS (x86-64 is what the image is built for). The relay does no video
  encoding, so 2 vCPU and 2 GB of memory are plenty. What matters is the
  network: for a 9 Mbps stream it receives 9 Mbps from OBS and sends 9 Mbps to
  Twitch (a prepared fallback is padded to the same bitrate), so plan for at
  least 15 Mbps each way and a data allowance that covers your streaming hours.
  Choose a region close to you or to your Twitch ingest.
- A domain whose DNS is at Porkbun (the plugin used for the certificate is Porkbun's;
  another DNS provider with an API would need a different Caddy plugin), for example
  `example.net`. The server's host is a long random label under it, such as
  `x7k2m9qp4d.example.net`, with an `A` record pointing at the server. The certificate is
  one wildcard for `*.example.net`, so only the wildcard, never the host, shows in the
  public certificate logs, and it covers every subdomain you add later at no cost (the
  certificate is free and renews itself). The bare `example.net` is not part of a wildcard;
  add it as a second name on the same site line if the server will ever serve it.
- Three ports you choose, none of them common (not 80, 443, 8080, 22, 1935): one
  for SSH, one for the dashboard over https (`LSR_WEB_PORT`) and one for rtmps from OBS
  (`LSR_INGEST_PORT`). Anything between 20000 and 60000 that nothing else uses is fine.
  An uncommon port will not stop a determined scanner, but it keeps out the automated
  sweeps of the usual ports, and the layers below do the rest.
- A Porkbun API key and secret, with API access turned on for that one domain
  (Account, API Access; then the domain's details). **A Porkbun key is not limited to
  one domain**, it can change the DNS of every domain that has API access on, so turn
  it on only for the domain you use here, keep the key only in the server's `.env`
  (`chmod 600`), and revoke it if the server is ever in doubt.
- A GitHub account with this repository, and the Twitch application you
  registered for login (README, "Twitch sign-in").

## 2. Prepare the server

1. Create a non-root user for deployment, allow SSH keys only (disable password
   login), keep the system updated. Move SSH to your uncommon port
   (`Port` in `/etc/ssh/sshd_config`; open the new port in the firewall and test a
   second login before closing the old one), and, if your home address is stable, allow
   it only from that address (`ufw allow from <your address> to any port <port>`). If you
   deploy from GitHub, set the repository variable `DEPLOY_SSH_PORT` to that port.
2. Firewall (example with ufw):
   ```sh
   sudo ufw default deny incoming
   sudo ufw allow <your SSH port>/tcp
   sudo ufw allow <LSR_WEB_PORT>/tcp
   sudo ufw allow <LSR_INGEST_PORT>/tcp
   sudo ufw enable
   ```
3. Install Docker, the firewall rules, fail2ban, swap and automatic security updates
   with the script `deploy/server-setup.sh` (copy it to the server and run
   `SSH_PORT=... WEB_PORT=... INGEST_PORT=... bash server-setup.sh`). It uses Ubuntu's own
   `docker.io` and `docker-compose-v2` packages, because Docker's repository may not have
   a brand-new Ubuntu release yet. It refuses to run unless SSH is already listening on
   your SSH port, so it cannot cut you off. Log out and in once afterwards for the docker
   group.
4. Create the directory the deployment uses:
   ```sh
   sudo install -d -o "$USER" -g "$USER" -m 750 /opt/luuna-stream-relay
   mkdir -p /opt/luuna-stream-relay/config/secrets
   ```

## 3. Secrets and configuration (on the server only)

None of this goes into GitHub. Replace `example.net`, `x7k2m9qp4d` and the ports in the examples with your own.

```sh
cd /opt/luuna-stream-relay
umask 077

# Operator token (for scripts and break-glass use) and the key that encrypts
# saved Twitch logins. Each is a random 256-bit value. There is no relay key to
# make by hand: the relay makes one for every streamer and shows it on the
# dashboard (Connections tab, Getting Started).
gen() { printf 'lsr_%s' "$(openssl rand -base64 32 | tr '+/' '-_' | tr -d '=\n')"; }
gen > config/secrets/admin.token
gen > config/secrets/account-encryption.key

# The Twitch application's client secret, from the Twitch developer console.
printf '%s' 'PASTE-THE-CLIENT-SECRET' > config/secrets/twitch-client-secret
```

Copy `deploy/relay.example.json` to `config/relay.json` and fill in the
placeholders: the zone and host (everywhere they appear, including the certificate
file names under `wildcard_.<zone>`), the two ports, your Twitch client id, your numeric
Twitch user id (as owner and admin). Copy `deploy/env.example` to `.env` and set
`LSR_ZONE`, `LSR_HOST`, `LSR_WEB_PORT`, `LSR_INGEST_PORT` and the Porkbun key and secret.

The container runs as user 10001, so give it the configuration (and keep it
unreadable to others):

```sh
sudo chown -R 10001:10001 config && sudo chmod -R u=rX,go-rwx config
```

**Who may use it.** By default only the admins and the owners of channels in
`channels` get in. To let people ask, add an `access` section: anyone can sign in
with Twitch, but gets only a page to read the terms and request access until an
admin approves them in the Admin tab (Access Requests). `channel` is the
template for the channel made for each approved person (Twitch output, no key
or id, `stream_key_source` `twitch`); the list lives in `data_dir/access.json`.

```json
"access": { "enabled": true, "channel": { "output": { "server_url": "rtmps://live.twitch.tv/app", "stream_key_source": "twitch", "mode": "private-test" } } }
```

The Terms of Service & Privacy (`internal/control/web/assets/tos.js`) are plain text written
by the project, not legal advice. Have them reviewed for your country before you
invite other people, and change `TermsVersion` (Go) and the version in `tos.js`
together whenever they change, so everyone has to accept them again.

The template starts in **private-test mode** with the public unlock off. Do not
change that until the private tests on the real server have passed (see
"Going public" below).

## 4. Twitch application

In the Twitch developer console, add the OAuth redirect URL
`https://x7k2m9qp4d.example.net:47213/auth/twitch/callback` (your host and web port) to your application (keep the
localhost one for local work). It must match `twitch.redirect_url` exactly.

## 5. First deploy

Releases publish the image to GitHub's container registry. For a private
repository the package is private too, so log the server in once with a
fine-grained token that can only read packages:

```sh
echo "$READ_PACKAGES_TOKEN" | docker login ghcr.io -u YOUR-GITHUB-USER --password-stdin
```

Without a release (no GitHub package yet), you can build the image on the server from the
source instead: copy `Dockerfile`, `go.mod`, `LICENSE`, `THIRD_PARTY_NOTICES.md`, `cmd/` and
`internal/` to a folder there, run `docker build -t luuna-relay:local .`, set
`LSR_IMAGE=luuna-relay:local` in `.env` and run `docker compose up -d` in
`/opt/luuna-stream-relay` (the `.env` also needs `COMPOSE_FILE=compose.prod.yaml`, see
`env.example`). The first real deploy of this guide was done this way.

Then, after a release tag exists (push a tag like `v0.1.0`; the Release
workflow builds and publishes), copy `deploy/compose.prod.yaml`,
`deploy/Caddyfile` and `deploy/remote-deploy.sh` to `/opt/luuna-stream-relay`
and run:

```sh
cd /opt/luuna-stream-relay && chmod +x remote-deploy.sh
./remote-deploy.sh ghcr.io/your-github-user/luuna-stream-relay:v0.1.0
```

It pulls the image, starts the relay and Caddy, waits for the relay's health
check, and goes back to the previous image on its own if the new one does not
become healthy. Caddy needs a minute to obtain the certificate; the relay's
`rtmps` port starts answering once it exists.

Open `https://x7k2m9qp4d.example.net:47213/` (your host and web port) and sign in with Twitch.

Check that the server shows nothing to someone who does not know its name (from any other
computer; use your server's address and your ports):

```sh
curl -sk https://<server address>:<web port>/ ; echo "exit $?"        # must fail (no certificate, no page)
openssl s_client -connect <server address>:<ingest port> </dev/null    # must fail the handshake, showing no certificate
nmap -p 80,443,8080 <server address>                                   # must show closed or filtered
```

The first two are the same check the relay and Caddy were tested with locally (a client
that names the wrong host, or no host, is refused before it sees a certificate).

## 6. Point OBS at it

- OBS 32.2 or newer, nothing but OBS's own settings: Settings, Stream, service **Twitch**,
  **Connect Account**, server **Specify Custom Server...** with the address from the
  dashboard's Connections tab (`rtmps://x7k2m9qp4d.example.net:41936/app/<relay key>`,
  blurred until clicked; Reset Address makes a new key), tick **Enable Enhanced
  Broadcasting**, and in Settings, Output (Advanced, Streaming) tick **Twitch VOD Track**.
  OBS negotiates with Twitch itself; the relay keeps the credential and configuration id
  OBS publishes with and uses them for its own outgoing connection. The first connection
  from a new address is refused and shows up on the Connections tab in the Getting Started steps to approve (`ingest.require_address_approval`, on by default); approved
  addresses are kept in `addresses.json` in the data directory.
- `ingest.public_url` (`rtmps://x7k2m9qp4d.example.net:41936/app`) is the address the relay
  is reached at; the dashboard shows each streamer that address with their key added.

## 7. Automated deploys from GitHub (optional)

The Deploy workflow copies the three deployment files and runs the deploy
script over SSH, after a human approves it.

1. Repository **Settings, Environments**: create `production` and add yourself
   as a required reviewer.
2. In that environment add secrets: `DEPLOY_HOST` (the server's address),
   `DEPLOY_USER`, `DEPLOY_SSH_KEY` (a dedicated key pair used for nothing else:
   `ssh-keygen -t ed25519`, public half in the server user's
   `authorized_keys`), and `DEPLOY_KNOWN_HOSTS` (the server's host key line;
   take it from the provider's console or compare the fingerprint, do not just
   trust a first scan).
3. Repository **Settings, Secrets and variables, Variables**: `DEPLOY_PATH`
   (`/opt/luuna-stream-relay`) and `DEPLOY_ENABLED` set to `true`.
4. Run **Actions, Deploy, Run workflow** with a release tag such as `v0.1.0`,
   and approve it.

The relay's configuration and secrets stay on the server; GitHub only holds the
SSH access to deploy.

## 8. Operating it

- **Update:** tag a release, run Deploy (or `remote-deploy.sh` by hand).
- **Roll back:** run Deploy with an older tag (or `remote-deploy.sh` with the
  older image).
- **Logs:** `docker compose logs -f relay` in the deployment directory.
- **Health:** `https://x7k2m9qp4d.example.net:47213/readyz` answers `200` when every
  channel is responding.
- **Stop a stream in an emergency:** the dashboard's Stop button, or
  `curl -X DELETE -H "Authorization: Bearer $(cat config/secrets/admin.token)" http://198.51.100.10:8080/api/v1/channels/main/output`
  from the server, or `docker compose stop relay` (the outgoing session ends).
- **Back up** the data volume (saved fallback clips, learned encoder settings,
  encrypted Twitch logins, dock links) and keep `config/` somewhere safe:
  ```sh
  docker run --rm -v luuna-stream-relay_relay-data:/d -v "$PWD":/b busybox tar czf /b/relay-data.tgz -C /d .
  ```
- **Certificates** renew automatically; the relay picks up a renewed one without
  a restart.

## 9. Going public

Only after private tests succeed on the real server. A public broadcast needs
two deliberate changes, on purpose: `"public_unlock": true` in
`publishing` and the environment variable `LSR_PUBLIC_PUBLISH_UNLOCK` for the
relay container, plus changing the channel's `mode` to `public`. The dashboard
asks for confirmation before it goes live. Until then, every start is a Twitch
private bandwidth test.

## 10. Security notes

- Only your three chosen ports (SSH, dashboard, rtmps) face the internet, never 80
  or 443. The control API is reachable only through Caddy (HTTPS).
- Layers, none of which is the only one: uncommon ports; a wildcard certificate, so
  the host is not in the public certificate logs; a host name nobody would guess; Caddy
  answering only that exact host (anything else is closed without an answer) and the
  rtmps port answering only a client that asks for its name (`tls_any_server_name`
  turns that off); key-only SSH from your address; a relay key per streamer; the
  approval list.
- The relay key travels only over rtmps. Never use a plain `rtmp://` address
  across the internet.
- The operator token is for scripts and break-glass use. The sign-in page does
  not offer it when Twitch sign-in is configured.
- Dock links are bearer URLs: treat them like passwords, revoke them from the
  Connections tab if one leaks.
- Keep the deploy key's access limited to the deployment user and rotate it if
  anything leaks.
