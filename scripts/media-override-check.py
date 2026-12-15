"""A narrow-window rule must actually beat the wide one it corrects.

What this cannot see: an element carrying two classes. A rule row is
<div class="row rulerow">, so ".rows .row" and ".rulerow" both match it and the
first wins -- and nothing in the stylesheet says those are the same element.
Knowing that needs the markup, not the sheet. The rule row is handled by
matching it through .rows explicitly; anything else with two classes has the
same trap and no check behind it.

CSS resolves a tie by specificity before source order, so a rule written inside
a media query can lose to a more specific rule outside it. `.toprow.two` is two
classes and outranked `.toprow` in `@media (max-width: 900px)`, so the two
column layout survived onto a phone and the cards ran off the edge of the
screen.

Nothing else sees this. The CSS is valid, both rules are correct on their own,
and css-order-check.py only looks at `display: none`. It shows up as a page that
is fine on a laptop and broken on a phone, which is the screenshot nobody takes.
"""
import re
import sys

COMMENT = re.compile(r'/\*.*?\*/', re.S)
MEDIA = re.compile(r'@media([^{]*)\{((?:[^{}]|\{[^{}]*\})*)\}')
RULE = re.compile(r'([^{}]+)\{([^{}]*)\}')
PROP = re.compile(r'([a-z-]+)\s*:')


def specificity(sel):
    """Enough of the cascade to compare two class-based selectors."""
    sel = re.sub(r'::?[a-z-]+(\([^)]*\))?', '', sel)
    return (
        len(re.findall(r'#[\w-]+', sel)),
        len(re.findall(r'\.[\w-]+', sel)) + len(re.findall(r'\[[^]]+\]', sel)),
        len(re.findall(r'(?:^|[\s>+~])[a-z]+', sel)),
    )


def declarations(body):
    return {m.group(1) for m in PROP.finditer(body)}


def main(path):
    css = COMMENT.sub(lambda m: ' ' * len(m.group(0)), open(path).read())
    outside = MEDIA.sub(lambda m: ' ' * len(m.group(0)), css)

    # Every plain rule: which properties it sets, and how specific it is.
    plain = []
    for m in RULE.finditer(outside):
        props = declarations(m.group(2))
        for sel in (s.strip() for s in m.group(1).split(',')):
            if sel:
                plain.append((sel, specificity(sel), props))

    bad = 0
    for mq in MEDIA.finditer(css):
        # Selectors this query restates for itself. A rule that also appears
        # inside the query is not being overridden by the one outside it --
        # ":root" and "body.tape-shut" both live in the narrow block, so the
        # wide block's copy never reaches that width at all.
        inside = {s.strip() for m in RULE.finditer(mq.group(2))
                  for s in m.group(1).split(',') if s.strip()}
        for m in RULE.finditer(mq.group(2)):
            props = declarations(m.group(2))
            for sel in (s.strip() for s in m.group(1).split(',')):
                if not sel:
                    continue
                spec = specificity(sel)
                base = sel.split('.')[0] + '.' if False else sel
                for other, ospec, oprops in plain:
                    if ospec <= spec or other in inside:
                        continue
                    # Only a rule matching the *same element* can override
                    # this one. ".rail" and ".rail a" are different elements
                    # and never clash, however specific the second is -- so
                    # the tail after the base has to be a qualifier on the
                    # same element (.two, :hover, [attr]) rather than a
                    # descendant, which is what a space means.
                    base = sel.split(':')[0].strip()
                    same_element = False
                    if other.startswith(base):
                        tail = other[len(base):]
                        # A qualifier on the same element (.two, :hover) can
                        # override; a descendant (a space) is a different
                        # element and never can.
                        same_element = bool(tail) and tail[0] not in ' >+~'
                    else:
                        # An element can carry more than one class.
                        #
                        # ".rulerow" and ".rows .row" look unrelated, and a
                        # rule row is <div class="row rulerow"> -- so the
                        # second is more specific and wins, and the narrow
                        # layout written for ".rulerow" never applied.
                        # Compared by last class rather than by prefix, so a
                        # bare ".x" is weighed against any ".y .x" as well.
                        last_other = other.split()[-1]
                        same_element = last_other == base and ' ' in other
                    if not same_element:
                        continue
                    clash = props & oprops
                    if clash:
                        print('media: "%s" inside @media%s is outranked by "%s"'
                              % (sel, mq.group(1).strip(), other))
                        print('        both set %s, and the wider rule wins'
                              % ', '.join(sorted(clash)))
                        bad += 1
    if bad:
        print('%d rule(s) will not apply where they were meant to' % bad)
        return 1
    print('media: narrow-window rules beat the ones they correct')
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv[1] if len(sys.argv) > 1 else 'web/app.css'))
