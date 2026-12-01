# Minimal Go + web source fileset so doc and deploy edits don't trigger rebuilds.
{ lib }:
lib.fileset.toSource {
  root = ../.;
  fileset = lib.fileset.unions [
    ../go.mod
    ../go.sum
    ../cmd
    ../internal
    # Exclude local build-node.sh outputs so Nix builds stay deterministic.
    (lib.fileset.fileFilter (file: !(file.hasExt "gz") && file.name != "wasm_exec.js") ../web)
  ];
}
