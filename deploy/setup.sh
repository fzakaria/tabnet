#!/bin/sh
# Set the network's machine up, from the bundle in /opt/tabnet:
#
#   setup.sh <public address>
#
# Installs the gate as a service on port 8000. Safe to run again after a
# new bundle is copied over: the settings stay and the gate restarts.
# Everyone on the network is disconnected by a restart and rejoins when
# they reload the page.
set -eu

if [ "$#" -ne 1 ]; then
  echo "usage: setup.sh <public address>" >&2
  exit 2
fi
PUBLIC_URL=$1
BUNDLE=/opt/tabnet

# What this machine was last set up with stays as it was unless this
# run says otherwise: someone who deploys a new bundle without naming
# every setting again does not undo the ones that were named before.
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

# How visitors prove who they are. One kind of door, or several with
# commas between, which the page offers in that order: DOOR=github,exe.
#
#   github  GitHub's sign-in. Needs an OAuth app, whose client ID and
#           secret go in /etc/tabnet/github.env as GITHUB_CLIENT_ID and
#           GITHUB_CLIENT_SECRET. The app's redirect address is
#           <public address>/door/github/callback.
#   exe     exe.dev's own sign-in, by the headers its proxy adds. Only
#           for a machine that nothing reaches except through exe.dev's
#           proxy, since anyone who can reach the port directly can
#           send the headers themselves.
DOOR=${DOOR:-exe}

# The most tabs on the network at once, and the most of one visitor's.
# Every tab holds two connections to this machine, and every tab is told
# about every other, so the work grows with the square of the count.
MAX_NODES=${MAX_NODES:-200}
MAX_NODES_PER_USER=${MAX_NODES_PER_USER:-4}

# The port the gate serves on, which is the one to put HTTPS in front
# of. On exe.dev: `ssh exe.dev share port <vm> 8000`.
LISTEN=0.0.0.0:8000

# Each kind of door named has to be one there is, and to have what the
# kind needs.
for kind in $(echo "$DOOR" | tr ',' ' '); do
  case "$kind" in
    github)
      # Both lines have to be there before the gate is restarted: a
      # gate told to have this door without them does not start, and
      # the site is down until someone notices.
      for name in GITHUB_CLIENT_ID GITHUB_CLIENT_SECRET; do
        if ! grep -q "^$name=." /etc/tabnet/github.env 2>/dev/null; then
          echo "setup.sh: the github door needs $name in /etc/tabnet/github.env" >&2
          exit 1
        fi
      done
      ;;
    exe) ;;
    *)
      echo "setup.sh: no door of the kind '$kind' (github or exe)" >&2
      exit 2
      ;;
  esac
done

mkdir -p /etc/tabnet /var/lib/tabnet
chmod 700 /var/lib/tabnet

# The settings as the next run reads them, and as the service does.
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

echo "tabnet is serving $PUBLIC_URL from port ${LISTEN##*:}, door: $DOOR"
