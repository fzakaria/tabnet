# `nix run .#icons`: regenerate checked-in PNG icons, docs/img/mark.svg and the
# link preview picture (tools/card.py) from web/mark.svg.
{ pkgs }:
let
  # The card's letters are Inter's, which the drawing has to be able to find
  # whatever fonts the machine has.
  fonts = pkgs.makeFontsConf { fontDirectories = [ pkgs.inter ]; };
in
pkgs.writeShellApplication {
  name = "tabnet-icons";
  runtimeInputs = [
    pkgs.librsvg
    pkgs.python3
  ];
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

    # The picture a link to the site is shown with.
    card=$(mktemp --suffix=.svg)
    python3 ${../tools/card.py} --mark web/mark.svg --out "$card"
    FONTCONFIG_FILE=${fonts} rsvg-convert "$card" --output web/card.png
    rm "$card"

    ls -l web/icon-*.png web/card.png docs/img/mark.svg
  '';
}
