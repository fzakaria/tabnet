#!/usr/bin/env python3
"""Draw the picture a link to the site is shown with, as an SVG.

The picture is 1200 by 630, which is what link previews ask for: the
site's mark, its name and what it is on the left, and on the right three
browser tabs joined to each other, as the tabs of the network are.

usage: card.py --mark web/mark.svg --out card.svg
"""
import argparse
import re

# The picture's size, and the site's greens.
WIDTH, HEIGHT = 1200, 630
FIELD = "#052a1f"
GLOW = "#0f6a4c"
INK = "#eefaf4"
MUTED = "#9cc9b7"
ACCENT = "#0b6e4f"
ONLINE = "#6ee7a8"

# The mark's own size, from its viewBox, and how big the card draws it.
MARK_SIZE = 64
MARK_DRAWN = 92

# The outline of a browser tab, the one the mark has, on a grid of 24, and
# where the middle of that outline is on the grid.
TAB_OUTLINE = "M1.5 20.5H3a2 2 0 0 0 2-2V7a3 3 0 0 1 3-3h8a3 3 0 0 1 3 3v11.5a2 2 0 0 0 2 2h1.5z"
TAB_MIDDLE_X, TAB_MIDDLE_Y = 12, 12.25

# How many times its grid a tab is drawn at, and where on the grid the
# light of a tab that is online sits.
TAB_SCALE = 7.5
LIGHT_X, LIGHT_Y, LIGHT_RADIUS = 19.3, 4.9, 2.5

# The three tabs: whose each is, and where its middle is in the picture.
TABS = [("alice", 915, 185), ("bob", 770, 425), ("carol", 1060, 425)]


def tab(name, x, y):
    """One tab with its member's name on it, its middle at x, y."""
    left = x - TAB_MIDDLE_X * TAB_SCALE
    top = y - TAB_MIDDLE_Y * TAB_SCALE
    return [
        f'<g transform="translate({left:.1f},{top:.1f}) scale({TAB_SCALE})">',
        f'<path d="{TAB_OUTLINE}" fill="url(#tab)"/>',
        f'<circle cx="{LIGHT_X}" cy="{LIGHT_Y}" r="{LIGHT_RADIUS}" fill="{ONLINE}" stroke="{FIELD}" stroke-width="1.1"/>',
        "</g>",
        f'<text x="{x}" y="{y + 22}" text-anchor="middle" font-family="Inter" font-weight="600" font-size="27" fill="{ACCENT}">{name}</text>',
    ]


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--mark", required=True)
    parser.add_argument("--out", required=True)
    arguments = parser.parse_args()

    # The mark, without its own <svg> wrapping, to draw inside the
    # card's. The mark's two gradients are renamed: the card has a
    # gradient called "tab" of its own.
    with open(arguments.mark) as file:
        mark = re.sub(r"</?svg[^>]*>", "", file.read())
    mark = mark.replace('id="tab"', 'id="mark-tab"').replace("url(#tab)", "url(#mark-tab)")

    parts = [
        f'<svg xmlns="http://www.w3.org/2000/svg" width="{WIDTH}" height="{HEIGHT}" viewBox="0 0 {WIDTH} {HEIGHT}">',
        "<defs>",
        '<radialGradient id="glow" cx="76%" cy="50%" r="55%">',
        f'<stop offset="0" stop-color="{GLOW}"/><stop offset="1" stop-color="{FIELD}" stop-opacity="0"/>',
        "</radialGradient>",
        '<linearGradient id="tab" x1="0" y1="0" x2="0" y2="1">',
        '<stop offset="0" stop-color="#ffffff"/><stop offset="1" stop-color="#dcf3e9"/>',
        "</linearGradient>",
        "</defs>",
        f'<rect width="{WIDTH}" height="{HEIGHT}" fill="{FIELD}"/>',
        f'<rect width="{WIDTH}" height="{HEIGHT}" fill="url(#glow)"/>',
    ]

    # A line between every two tabs, under the tabs.
    for index, (_, x, y) in enumerate(TABS):
        _, next_x, next_y = TABS[(index + 1) % len(TABS)]
        parts.append(
            f'<line x1="{x}" y1="{y}" x2="{next_x}" y2="{next_y}" stroke="{ONLINE}" stroke-opacity="0.75" stroke-width="5" stroke-linecap="round"/>'
        )
    for name, x, y in TABS:
        parts += tab(name, x, y)

    # The mark, the name, and what the site is.
    scale = MARK_DRAWN / MARK_SIZE
    parts += [
        f'<g transform="translate(70,92) scale({scale})">{mark}</g>',
        f'<text x="182" y="160" font-family="Inter" font-weight="700" font-size="68" letter-spacing="-2" fill="{INK}">tabnet</text>',
        f'<text font-family="Inter" font-weight="700" font-size="52" letter-spacing="-1" fill="{INK}">',
        '<tspan x="70" y="300">A private network</tspan>',
        '<tspan x="70" y="364">you join by</tspan>',
        '<tspan x="70" y="428">opening a tab</tspan>',
        "</text>",
        f'<text x="70" y="520" font-family="Inter" font-weight="400" font-size="30" fill="{MUTED}">Sign in once. Every tab knows who is calling.</text>',
        "</svg>",
    ]
    with open(arguments.out, "w") as file:
        file.write("\n".join(parts))


if __name__ == "__main__":
    main()
