# `nix run .#icons`: regenerate checked-in PNG icons and docs/img/mark.svg from web/mark.svg.
{ pkgs }:
pkgs.writeShellApplication {
  name = "tabnet-icons";
  runtimeInputs = [ pkgs.librsvg ];
  text = ''
    if [ ! -f web/mark.svg ]; then
      echo "run this from the repository root" >&2
      exit 2
    fi

    # 32px favicon fallback and 512px PWA/manifest icon.
    rsvg-convert --width 32 --height 32 web/mark.svg --output web/icon-32.png
    rsvg-convert --width 512 --height 512 web/mark.svg --output web/icon-512.png

    # iOS applies its own corner mask and renders transparent corners as black,
    # so render the apple-touch-icon with square corners.
    square=$(mktemp --suffix=.svg)
    sed 's/rx="14"/rx="0"/' web/mark.svg > "$square"
    rsvg-convert --width 180 --height 180 "$square" --output web/icon-180.png
    rm "$square"

    mkdir -p docs/img
    cp web/mark.svg docs/img/mark.svg

    ls -l web/icon-*.png docs/img/mark.svg
  '';
}
