#!/bin/sh
# Configure and start the tabnet systemd service from /opt/tabnet:
#
#   setup.sh <public url>
#
# Listens on port 8000. Safe to re-run after uploading a new bundle: existing
# settings in /etc/tabnet/settings are preserved and the service restarts.
# Active tabs disconnect on restart and rejoin when reloaded.
set -eu

if [ "$#" -ne 1 ]; then
  echo "usage: setup.sh <public url>" >&2
  exit 2
fi
PUBLIC_URL=$1
BUNDLE=/opt/tabnet

# Preserve previously configured values unless overridden in the environment.
SETTINGS=/etc/tabnet/settings
if [ -f "$SETTINGS" ]; then
  previous=$(cat "$SETTINGS")
  for line in $previous; do
    name=${line%%=*}
    eval "current=\${$name-}"
    if [ -z "$current" ]; then
      eval "$name=\${line#*=}"
    fi
  done
fi

# Enabled auth doors (comma-separated, shown in order, e.g. DOOR=github,exe):
#
#   github  GitHub OAuth app. Requires GITHUB_CLIENT_ID and GITHUB_CLIENT_SECRET
#           in /etc/tabnet/github.env, with callback URL:
#           <public url>/door/github/callback
#   exe     Trusts exe.dev reverse-proxy identity headers. Only safe when port
#           8000 is unreachable except through exe.dev's proxy.
DOOR=${DOOR:-exe}

# Concurrency caps (headscale peer broadcasts are O(n^2)).
MAX_NODES=${MAX_NODES:-200}
MAX_NODES_PER_USER=${MAX_NODES_PER_USER:-4}

# Internal HTTP listen address behind your HTTPS reverse proxy.
# On exe.dev: `ssh exe.dev share port <vm> 8000`.
LISTEN=0.0.0.0:8000

for kind in $(echo "$DOOR" | tr ',' ' '); do
  case "$kind" in
    github)
      if [ ! -f /etc/tabnet/github.env ]; then
        echo "setup.sh: github door requires /etc/tabnet/github.env" >&2
        exit 1
      fi
      ;;
    exe) ;;
    *)
      echo "setup.sh: unknown door '$kind' (expected github or exe)" >&2
      exit 2
      ;;
  esac
done

mkdir -p /etc/tabnet /var/lib/tabnet
chmod 700 /var/lib/tabnet

cat > "$SETTINGS" <<SETTINGS_END
DOOR=$DOOR
MAX_NODES=$MAX_NODES
MAX_NODES_PER_USER=$MAX_NODES_PER_USER
SETTINGS_END

cat > /etc/tabnet/env <<ENV_END
PUBLIC_URL=$PUBLIC_URL
LISTEN=$LISTEN
DOOR=$DOOR
MAX_NODES=$MAX_NODES
MAX_NODES_PER_USER=$MAX_NODES_PER_USER
ENV_END

install -m 644 "$BUNDLE/deploy/tabnet.service" /etc/systemd/system/tabnet.service
systemctl daemon-reload
systemctl enable tabnet.service
systemctl restart tabnet.service

echo "tabnet serving $PUBLIC_URL on port ${LISTEN##*:} (door: $DOOR)"
