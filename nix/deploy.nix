# `nix run .#deploy -- <ssh host> <public url>`: rsync the bundle to /opt/tabnet
# and run deploy/setup.sh.
#
# Optional env vars (DOOR, MAX_NODES, MAX_NODES_PER_USER) are forwarded to
# setup.sh; unset variables keep their existing values on the host.
{ pkgs, bundle }:
pkgs.writeShellApplication {
  name = "tabnet-deploy";
  runtimeInputs = [
    pkgs.openssh
    pkgs.rsync
  ];
  text = ''
    if [ "$#" -ne 2 ]; then
      echo "usage: deploy <ssh host> <public url>" >&2
      exit 2
    fi
    host=$1
    address=$2

    # Compare by checksum because Nix store paths all have mtime 1970-01-01.
    rsync --archive --checksum --delete --chmod=u+w --rsync-path="sudo rsync" \
      ${bundle}/ "$host":/opt/tabnet/

    # Forward only explicitly set overrides so setup.sh preserves other values.
    settings=()
    for name in DOOR MAX_NODES MAX_NODES_PER_USER; do
      if [ -n "''${!name-}" ]; then
        settings+=("$name=''${!name}")
      fi
    done

    # Intentional client-side expansion of local override vars.
    # shellcheck disable=SC2029
    ssh "$host" sudo "''${settings[@]}" /opt/tabnet/deploy/setup.sh "$address"
  '';
}
