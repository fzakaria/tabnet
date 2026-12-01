# The Go sources and the site's files, and nothing else: a change to the
# docs or the deployment rebuilds nothing.
{ lib }:
lib.fileset.toSource {
  root = ../.;
  fileset = lib.fileset.unions [
    ../go.mod
    ../go.sum
    ../cmd
    ../internal
    # The node's build products are left out, so a checkout that has run
    # tools/build-node.sh builds the same thing as one that has not.
    (lib.fileset.fileFilter (file: !(file.hasExt "gz") && file.name != "wasm_exec.js") ../web)
  ];
}
