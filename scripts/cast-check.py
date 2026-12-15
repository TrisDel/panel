#!/usr/bin/env python3
"""Check that the neutral tokens all lean the same way.

The defect this catches is disagreement, not colour. Backgrounds leaning blue
under text leaning green read as muddy whatever the contrast ratios say, and it
is invisible in a diff. A warm palette or a cool one is a choice; half of each
is a mistake.
"""
import re
import sys

NEUTRAL = ('paper', 'surface', 'sunk', 'ink', 'muted', 'faint', 'rule',
           'tape-bg', 'tape-fg')
FLAT = 2  # a spread this small has no direction worth insisting on


def lean(hexval):
    h = hexval.lstrip('#')
    r, g, b = (int(h[i:i + 2], 16) for i in (0, 2, 4))
    if max(r, g, b) - min(r, g, b) <= FLAT:
        return None
    return 'warm' if r >= b else 'cool'


def main(path):
    css = open(path).read()
    bad = 0
    for theme, match in zip(('light', 'dark'), re.finditer(r':root\s*\{([^}]*)\}', css)):
        seen = {}
        for name, hexval in re.findall(r'--([a-z-]+):\s*(#[0-9A-Fa-f]{6})', match.group(1)):
            if name not in NEUTRAL:
                continue
            direction = lean(hexval)
            if direction:
                seen.setdefault(direction, []).append('--%s %s' % (name, hexval))
        if len(seen) > 1:
            print('cast: the %s neutrals disagree:' % theme)
            for direction, tokens in sorted(seen.items()):
                print('        %-5s %s' % (direction, ', '.join(tokens)))
            bad += 1
    if bad:
        return 1
    print('cast: the neutrals agree in both themes')
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv[1] if len(sys.argv) > 1 else 'web/app.css'))
