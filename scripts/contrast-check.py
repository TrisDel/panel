#!/usr/bin/env python3
"""Check that every text colour is readable on the surface it sits on.

Run by "make test". Dark mode is where this goes wrong: a value chosen by eye
against a light background can fall well under the threshold when the same
token is reused on a dark one, and nobody notices until somebody says they
cannot read it.
"""
import math
import re
import sys

THRESHOLD = 4.5   # WCAG AA for body text


def lin(c):
    c = c / 255
    return c / 12.92 if c <= 0.03928 else ((c + 0.055) / 1.055) ** 2.4


def lum(h):
    h = h.lstrip('#')
    r, g, b = (int(h[i:i + 2], 16) for i in (0, 2, 4))
    return 0.2126 * lin(r) + 0.7152 * lin(g) + 0.0722 * lin(b)


def ratio(a, b):
    la, lb = lum(a), lum(b)
    hi, lo = max(la, lb), min(la, lb)
    return (hi + 0.05) / (lo + 0.05)


# COLOUR-BLIND SEPARATION of the traffic pair (1.91.13).
#
# Download and upload are told apart by colour on every traffic chart, so the
# pair has to stay apart for the colour-blind too. Machado et al. (2009)
# dichromacy matrices at full severity, applied to linear sRGB, then the
# distance in OKLab x100 -- the same measure as the dataviz validator the
# pair was chosen with (it reproduces that tool's 9.8 and 10.0 exactly).
# 8 is the target; under it, a reader with deuteranopia or protanopia sees
# two blues.
MACHADO = {
    'protanopia': ((0.152286, 1.052583, -0.204868), (0.114503, 0.786281, 0.099216),
                   (-0.003882, -0.048116, 1.051998)),
    'deuteranopia': ((0.367322, 0.860646, -0.227968), (0.280085, 0.672501, 0.047413),
                     (-0.011820, 0.042940, 0.968881)),
    'tritanopia': ((1.255528, -0.076749, -0.178779), (-0.078411, 0.930809, 0.147602),
                   (0.004733, 0.691367, 0.303900)),
}
CVD_TARGET = 8.0


def oklab(rgb):
    r, g, b = (max(0.0, min(1.0, c)) for c in rgb)
    l = (0.4122214708 * r + 0.5363325363 * g + 0.0514459929 * b) ** (1 / 3)
    m = (0.2119034982 * r + 0.6806995451 * g + 0.1073969566 * b) ** (1 / 3)
    s = (0.0883024619 * r + 0.2817188376 * g + 0.6299787005 * b) ** (1 / 3)
    return (0.2104542553 * l + 0.7936177850 * m - 0.0040720468 * s,
            1.9779984951 * l - 2.4285922050 * m + 0.4505937099 * s,
            0.0259040371 * l + 0.7827717662 * m - 0.8086757660 * s)


def cvd_worst(a, b):
    """The smallest separation of two colours under any dichromacy."""
    def linear(h):
        h = h.lstrip('#')
        return [lin(int(h[i:i + 2], 16)) for i in (0, 2, 4)]
    la, lb = linear(a), linear(b)
    sim = lambda c, m: [sum(m[i][j] * c[j] for j in range(3)) for i in range(3)]
    return min((100 * math.dist(oklab(sim(la, m)), oklab(sim(lb, m))), k)
               for k, m in MACHADO.items())


def blocks(css):
    """Return the token maps for the light and dark themes."""
    out = []
    for match in re.finditer(r':root\s*\{([^}]*)\}', css):
        body = match.group(1)
        tokens = dict(re.findall(r'--([a-z-]+):\s*(#[0-9A-Fa-f]{6})', body))
        if 'ink' in tokens:
            out.append(tokens)
    return out


def main(path):
    css = open(path).read()
    themes = blocks(css)
    if len(themes) < 2:
        print('contrast: expected a light and a dark theme, found %d' % len(themes))
        return 1

    bad = 0
    for name, tokens in zip(('light', 'dark'), themes):
        # The kinds' hues (1.172.0): a tile's and a heading's words are in them.
        for fg in ('ink', 'muted', 'faint', 'marine', 'privl', 'danger',
                   'in', 'out', 'local', 'up-text', 'teal', 'caution',
                   'k-purple', 'k-pink', 'k-orange', 'k-indigo'):
            for bg in ('surface', 'paper', 'sunk'):
                if fg not in tokens or bg not in tokens:
                    continue
                r = ratio(tokens[fg], tokens[bg])
                if r < THRESHOLD:
                    print('contrast: %s --%s on --%s is %.2f:1, under %.1f'
                          % (name, fg, bg, r, THRESHOLD))
                    bad += 1

        # Text that sits on something other than a page surface was never
        # measured, which is how white on --privl reached a browser at 2.07:1
        # in the dark theme. A button face is a background; check it as one.
        # State pills sit on their own tint rather than on a page surface, so
        # they are their own pairing. idle sits on --sunk, which is a surface
        # but not the one the checker would otherwise pair --faint with.
        for fg, bg in (('#FFFFFF', 'marine-solid'),
                       ('#FFFFFF', 'privl-solid'),
                       ('privl', 'privl-wash'),
                       ('marine', 'marine-wash'),
                       ('danger', 'danger-wash'),
                       ('faint', 'sunk'),
                       # Direction, on the connections list. Colour that
                       # carries a fact has to be as legible as the words it
                       # replaced.
                       ('in', 'in-wash'),
                       ('out', 'out-wash'),
                       ('local', 'local-wash'),
                       # The section hues and the busy pill (1.116.0).
                       ('up-text', 'violet-wash'),
                       ('caution', 'caution-wash')):
            if bg not in tokens:
                print('contrast: %s has no --%s' % (name, bg))
                bad += 1
                continue
            fgv = fg if fg.startswith('#') else tokens.get(fg)
            if not fgv:
                continue
            r = ratio(fgv, tokens[bg])
            if r < THRESHOLD:
                print('contrast: %s %s on --%s is %.2f:1, under %.1f'
                      % (name, fg, bg, r, THRESHOLD))
                bad += 1

        # The traffic marks: lines, fills and dots, not text. 3:1 against the
        # card (WCAG's non-text contrast), and apart from each other for the
        # colour-blind. Missing tokens are a failure: every chart uses them.
        for mark in ('down', 'up'):
            if mark not in tokens:
                print('contrast: %s has no --%s' % (name, mark))
                bad += 1
                continue
            r = ratio(tokens[mark], tokens['surface'])
            if r < 3.0:
                print('contrast: %s --%s on --surface is %.2f:1, under 3.0 -- '
                      'the trace fades into the card' % (name, mark, r))
                bad += 1
        if 'down' in tokens and 'up' in tokens:
            sep, kind = cvd_worst(tokens['down'], tokens['up'])
            if sep < CVD_TARGET:
                print('contrast: %s --down and --up are %.1f apart for %s, under %.0f '
                      '-- download and upload look alike' % (name, sep, kind, CVD_TARGET))
                bad += 1

        # A solid face also has to be visible against the card it sits on.
        for face in ('marine-solid', 'privl-solid'):
            if face not in tokens or 'surface' not in tokens:
                continue
            r = ratio(tokens[face], tokens['surface'])
            if r < 3.0:
                print('contrast: %s --%s on --surface is %.2f:1, under 3.0 -- '
                      'the button disappears into the card' % (name, face, r))
                bad += 1
    if bad:
        return 1
    print('contrast: every text colour clears %.1f:1 on every surface' % THRESHOLD)
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv[1] if len(sys.argv) > 1 else 'web/app.css'))
