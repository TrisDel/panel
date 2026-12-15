#!/usr/bin/env python3
"""Check that a rule hidden by default is revealed after it, not before.

CSS at equal specificity is decided by order. A media query that reveals an
element cannot come before the plain rule that hides it -- the plain rule wins
and the element is hidden at every width. That is invisible in a diff and shows
up only as something missing on a narrow screen.
"""
import re
import sys

COMMENT = re.compile(r'/\*.*?\*/', re.S)
RULE = re.compile(r'([^{}]+)\{([^{}]*)\}')
MEDIA = re.compile(r'@media[^{]*\{((?:[^{}]|\{[^{}]*\})*)\}')


def selectors(text):
    """The selector list, without the comments and whitespace before it."""
    return [s.strip() for s in text.strip().split(',') if s.strip()]


def hidden_attribute_wins(path):
    """The `hidden` attribute must outrank class rules that set display.

    The browser's own `[hidden] { display: none }` has the lowest specificity
    there is, so any class rule setting `display` beats it. This panel hides
    sixty-odd elements by assigning `.hidden = true` and styles most of them
    by class -- six were found at 1.57.1 never hiding at all, including both
    `.err` banners, which meant an error shown once stayed on screen for ever.

    Checked as one global rule rather than per element: the per-element
    version would need to know which elements are hidden from JavaScript,
    which is a guess, and one rule fixes every present and future case.
    """
    css = COMMENT.sub(' ', open(path).read())
    for m in RULE.finditer(css):
        if '[hidden]' not in m.group(1):
            continue
        if re.search(r'display:\s*none\s*!important', m.group(2)):
            print('  ok   the hidden attribute outranks class rules')
            return 0
    print('  FAIL nothing makes [hidden] win over class rules')
    print('         elements hidden with .hidden = true stay visible '
          'wherever a class sets display; add '
          '[hidden] { display: none !important; }')
    return 1


def main(path):
    css = COMMENT.sub(lambda m: ' ' * len(m.group(0)), open(path).read())
    bad = 0

    # Where each selector is hidden by a plain rule, outside any media query.
    outside = MEDIA.sub(lambda m: ' ' * len(m.group(0)), css)
    hidden_at = {}
    for m in RULE.finditer(outside):
        if not re.search(r'display:\s*none', m.group(2)):
            continue
        for sel in selectors(m.group(1)):
            hidden_at[sel] = m.start()

    # Where each selector is given a display inside a media query.
    for m in MEDIA.finditer(css):
        at = m.start()
        for r in RULE.finditer(m.group(1)):
            if not re.search(r'display:\s*(?!none)[a-z-]', r.group(2)):
                continue
            for sel in selectors(r.group(1)):
                if sel in hidden_at and hidden_at[sel] > at:
                    print('order: %s is revealed in a media query at byte %d but hidden '
                          'by a plain rule at byte %d, which wins'
                          % (sel, at, hidden_at[sel]))
                    bad += 1

    # And the other way round: hidden inside a media query, shown by a plain
    # rule further down.
    #
    # This is the one that shipped. ".at-width" was set to display:none inside
    # the narrow block and to display:inline-flex plainly below it, so nothing
    # was ever hidden -- while the row it belonged to had been told not to
    # wrap, which squeezed the address to nothing and made the page scroll
    # sideways. The check only looked at the first direction and passed it.
    shown_at = {}
    for m in RULE.finditer(outside):
        if not re.search(r'display:\s*(?!none)[a-z-]', m.group(2)):
            continue
        for sel in selectors(m.group(1)):
            shown_at[sel] = m.start()

    for m in MEDIA.finditer(css):
        at = m.start()
        for r in RULE.finditer(m.group(1)):
            if not re.search(r'display:\s*none', r.group(2)):
                continue
            for sel in selectors(r.group(1)):
                if sel in shown_at and shown_at[sel] > at:
                    print('order: %s is hidden in a media query at byte %d but shown '
                          'by a plain rule at byte %d, which wins'
                          % (sel, at, shown_at[sel]))
                    bad += 1

    bad += hidden_attribute_wins(path)

    if bad:
        return 1
    print('order: nothing is hidden or shown by a rule that outranks the other')
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv[1] if len(sys.argv) > 1 else 'web/app.css'))
