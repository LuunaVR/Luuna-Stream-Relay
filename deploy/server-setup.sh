#!/usr/bin/env bash
# First-day setup of the server, run ON THE SERVER as the deployment user (it uses sudo).
#
#   SSH_PORT=<port> WEB_PORT=<port> INGEST_PORT=<port> bash server-setup.sh
#
# Safe to run again. It installs Docker (from Ubuntu's own packages) and the small
# security tools, adds a 2 GB swap file, opens only the three ports you chose in the
# firewall, bans repeated failed SSH logins, and makes the deployment directory. It does
# not touch the SSH settings (do those by hand first, see docs/deployment.md) and it never
# prints a secret.
set -euo pipefail

: "${SSH_PORT:?set SSH_PORT}" "${WEB_PORT:?set WEB_PORT}" "${INGEST_PORT:?set INGEST_PORT}"
for p in "$SSH_PORT" "$WEB_PORT" "$INGEST_PORT"; do
  case "$p" in ''|*[!0-9]*) echo "not a number: $p" >&2; exit 2 ;; esac
  if [ "$p" -lt 1024 ] || [ "$p" -gt 65535 ] || [ "$p" = 8080 ]; then
    echo "choose ports between 1024 and 65535 (not 8080): $p" >&2; exit 2
  fi
done
if [ "$SSH_PORT" = "$WEB_PORT" ] || [ "$SSH_PORT" = "$INGEST_PORT" ] || [ "$WEB_PORT" = "$INGEST_PORT" ]; then
  echo "the three ports must be different" >&2; exit 2
fi
[ "$(id -u)" -ne 0 ] || { echo "run as your normal user, not root" >&2; exit 2; }

say() { printf '\n== %s\n' "$*"; }

say "Checking SSH is already on port $SSH_PORT (the firewall below must not cut it off)"
if ! sudo ss -tln | grep -q ":$SSH_PORT "; then
  echo "SSH is not listening on $SSH_PORT. Stop here and fix that first." >&2
  exit 1
fi

say "Packages"
sudo apt-get update -y
sudo DEBIAN_FRONTEND=noninteractive apt-get install -y \
  ca-certificates curl ufw fail2ban unattended-upgrades docker.io docker-compose-v2

say "Docker for $USER"
sudo systemctl enable --now docker
if ! id -nG "$USER" | tr ' ' '\n' | grep -qx docker; then
  sudo usermod -aG docker "$USER"
  echo "added $USER to the docker group (takes effect at the next login)"
fi

say "Swap (2 GB safety net for FFmpeg)"
if ! swapon --show | grep -q .; then
  sudo fallocate -l 2G /swapfile
  sudo chmod 600 /swapfile
  sudo mkswap /swapfile >/dev/null
  sudo swapon /swapfile
  grep -q '^/swapfile ' /etc/fstab || echo '/swapfile none swap sw 0 0' | sudo tee -a /etc/fstab >/dev/null
else
  echo "swap already on"
fi

say "Firewall: only your three ports"
sudo ufw default deny incoming
sudo ufw default allow outgoing
sudo ufw allow "$SSH_PORT"/tcp
sudo ufw allow "$WEB_PORT"/tcp
sudo ufw allow "$INGEST_PORT"/tcp
sudo ufw --force enable
sudo ufw status

say "Ban repeated failed SSH logins"
sudo tee /etc/fail2ban/jail.d/luuna-relay.local >/dev/null <<EOF
[sshd]
enabled = true
port = $SSH_PORT
maxretry = 4
findtime = 10m
bantime = 1h
EOF
sudo systemctl enable --now fail2ban
sudo systemctl restart fail2ban

say "Automatic security updates"
sudo systemctl enable --now unattended-upgrades

say "Deployment directory"
sudo install -d -o "$USER" -g "$USER" -m 750 /opt/luuna-stream-relay
mkdir -p /opt/luuna-stream-relay/config/secrets
chmod 700 /opt/luuna-stream-relay/config/secrets

say "Done"
echo "docker: $(docker --version 2>/dev/null || sudo docker --version)"
echo "compose: $(docker compose version 2>/dev/null || sudo docker compose version)"
echo "listening ports:"; sudo ss -tlnp | awk 'NR==1 || /LISTEN/' | cut -c1-110
echo
echo "Log out and in once so the docker group applies, then continue with docs/deployment.md."
