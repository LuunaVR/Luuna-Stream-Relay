# Deployment guide

How to run the relay on a VPS. **Nothing here has been run on a real server yet**
(there is no server); the pieces were tested locally and the workflows are
linted. Expect to fix small things on the first real deploy and tell the project
what they were. The project never buys or creates anything: the server, the
domain and the accounts are yours.

```
 OBS ──rtmps :1936──────────────▶ relay ──rtmps──▶ Twitch
 browser ──https :443──▶ Caddy ──▶ relay (:8080, internal only)
```

## 1. What you need

- A Linux VPS (x86-64 is what the image is built for). The relay does no video
  encoding, so 2 vCPU and 2 GB of memory are plenty. What matters is the
  network: for a 9 Mbps stream it receives 9 Mbps from OBS and sends 9 Mbps to
  Twitch (a prepared fallback is padded to the same bitrate), so plan for at
  least 15 Mbps each way and a data allowance that covers your streaming hours.
  Choose a region close to you or to your Twitch ingest.
- A domain name you control (for example `relay.example.net`) with an `A` (and
  optionally `AAAA`) record pointing at the server.
- Ports open in the provider's firewall: `22` (SSH), `80` and `443` (HTTPS and
  the certificate challenge), `1936` (rtmps for OBS).
- A GitHub account with this repository, and the Twitch application you
  registered for login (README, "Twitch sign-in").

## 2. Prepare the server

1. Create a non-root user for deployment, allow SSH keys only (disable password
   login), keep the system updated.
2. Firewall (example with ufw):
   ```sh
   sudo ufw default deny incoming
   sudo ufw allow 22/tcp
   sudo ufw allow 80/tcp
   sudo ufw allow 443/tcp
   sudo ufw allow 443/udp
   sudo ufw allow 1936/tcp
   sudo ufw enable
   ```
3. Install Docker Engine and the Compose plugin from Docker's official
   instructions, and add the deployment user to the `docker` group.
4. Create the directory the deployment uses:
   ```sh
   sudo install -d -o "$USER" -g "$USER" -m 750 /opt/luuna-stream-relay
   mkdir -p /opt/luuna-stream-relay/config/secrets
   ```

## 3. Secrets and configuration (on the server only)

None of this goes into GitHub. Replace `relay.example.net` with your domain.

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
placeholders: the domain (everywhere it appears), your Twitch client id, your numeric
Twitch user id (as owner and admin). Copy
`deploy/env.example` to `.env` and set `LSR_DOMAIN`.

The container runs as user 10001, so give it the configuration (and keep it
unreadable to others):

```sh
sudo chown -R 10001:10001 config && sudo chmod -R u=rX,go-rwx config
```

The template starts in **private-test mode** with the public unlock off. Do not
change that until the private tests on the real server have passed (see
"Going public" below).

## 4. Twitch application

In the Twitch developer console, add the OAuth redirect URL
`https://relay.example.net/auth/twitch/callback` to your application (keep the
localhost one for local work). It must match `twitch.redirect_url` exactly.

## 5. First deploy

Releases publish the image to GitHub's container registry. For a private
repository the package is private too, so log the server in once with a
fine-grained token that can only read packages:

```sh
echo "$READ_PACKAGES_TOKEN" | docker login ghcr.io -u YOUR-GITHUB-USER --password-stdin
```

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

Open `https://relay.example.net/` and sign in with Twitch.

## 6. Point OBS at it

- Service: Twitch, server: Auto (as before), stream key: the **relay key** shown
  on the dashboard's Connections tab (Getting Started, hidden until you click it;
  Reset Key makes a new one).
- Start OBS with `--config-url https://relay.example.net/api/v3/GetClientConfiguration`
  (the Connections tab shows the exact option).
- The relay hands OBS its own `rtmps://relay.example.net:1936/app` address
  during the Enhanced Broadcasting negotiation (that is `ingest.public_url`).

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
- **Health:** `https://relay.example.net/readyz` answers `200` when every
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

- Only ports 80, 443 and 1936 face the internet. The control API is reachable
  only through Caddy (HTTPS).
- The relay key travels only over rtmps. Never use a plain `rtmp://` address
  across the internet.
- The operator token is for scripts and break-glass use. The sign-in page does
  not offer it when Twitch sign-in is configured.
- Dock links are bearer URLs: treat them like passwords, revoke them from the
  Connections tab if one leaks.
- Keep the deploy key's access limited to the deployment user and rotate it if
  anything leaks.
