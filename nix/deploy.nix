# `nix run .#deploy -- <ssh host> <public address>`: copy the bundle to
# a machine and run the machine's own setup with it.
#
# DOOR, MAX_NODES and MAX_NODES_PER_USER in the environment are passed
# on to deploy/setup.sh, which says what each is. A setting that is not
# named stays as the machine last had it.
{ pkgs, bundle }:
pkgs.writeShellApplication {
  name = "tabnet-deploy";
  runtimeInputs = [
    pkgs.openssh
    pkgs.rsync
  ];
  text = ''
    if [ "$#" -ne 2 ]; then
      echo "usage: deploy <ssh host> <public address>" >&2
      exit 2
    fi
    host=$1
    address=$2

    # Files are compared by their bytes: everything in the store has the
    # same date, so a rebuilt binary of the same size would otherwise
    # pass for the old one.
    rsync --archive --checksum --delete --chmod=u+w --rsync-path="sudo rsync" \
      ${bundle}/ "$host":/opt/tabnet/

    # Only the settings this run names are passed on: the machine keeps
    # the rest as they were last set (deploy/setup.sh).
    settings=()
    for name in DOOR MAX_NODES MAX_NODES_PER_USER; do
      if [ -n "''${!name-}" ]; then
        settings+=("$name=''${!name}")
      fi
    done

    # The settings are expanded here, on purpose: they are this
    # command's own.
    # shellcheck disable=SC2029
    ssh "$host" sudo "''${settings[@]}" /opt/tabnet/deploy/setup.sh "$address"
  '';
}
