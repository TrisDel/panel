"""The panel's own logs say what happened, never what it was.

A log viewer changes what logging costs. Before one exists, /var/log/daemon is
read by whoever already has root; afterwards it is readable by anybody holding
the log permission. Every careless line written from then on is a disclosure to
a wider audience than the person writing it had in mind, and nobody adding a
Printf next year will be thinking about that.

The audit trail was built with this discipline -- it records that a ruleset was
committed, not the ruleset. The daemon log has never had it enforced, and it
holds today only because nobody happened to break it. This is what makes that
deliberate rather than lucky.

What is refused: a log line interpolating a variable whose name says it carries
a value -- a file body, a key, a password, a candidate ruleset. Names are a
weak signal and this will miss a leak called something else; it catches the
shape that actually recurs, which is somebody logging the thing they were
debugging.
"""
import re
import sys
from pathlib import Path

# Names that mean "this is the content", not "this is what happened".
CARRIES_A_VALUE = re.compile(
    r'^(\w+\.)?('
    r'body|content|contents|text'
    r'|password|passwd|passphrase'
    r'|secret|token|totp'
    r'|pwHash|hash'
    r'|privKey|privateKey|wgkey|wpakey|key'
    r'|candidate|ruleset'
    r')$',
    re.I,
)

# A Printf and everything up to the end of its call.
PRINTF = re.compile(r'\b(?:log|logger|l)\.(?:Printf|Print|Println|Fatalf)\((.*)$')


def arguments(call):
    """The arguments after the format string, split on top-level commas.

    Looking at the arguments and not the message is the whole point: a line may
    say the word "candidate" in its prose while interpolating a filename, which
    is what a first version of this check flagged, and may say nothing
    suspicious at all while interpolating a file body, which is what it missed.
    """
    depth = 0
    in_str = False
    out = []
    cur = ''
    i = 0
    # Step over the format string first.
    while i < len(call):
        c = call[i]
        if c == '"' and (i == 0 or call[i - 1] != '\\'):
            in_str = not in_str
            i += 1
            if not in_str:
                break
            continue
        i += 1
    for c in call[i:]:
        if c in '([{':
            depth += 1
        elif c in ')]}':
            if depth == 0:
                break
            depth -= 1
        if c == ',' and depth == 0:
            out.append(cur.strip())
            cur = ''
            continue
        cur += c
    if cur.strip():
        out.append(cur.strip())
    return [a for a in out if a]


def main(root='.'):
    bad = 0
    checked = 0
    for path in sorted(Path(root).rglob('*.go')):
        s = str(path)
        if '_test.go' in s or '/vendor/' in s:
            continue
        # panelctl prints to the terminal of the person who ran it, which is
        # not a log anybody else reads.
        if 'cmd/panelctl/' in s:
            continue
        for n, line in enumerate(path.read_text().split('\n'), 1):
            stripped = line.strip()
            if stripped.startswith('//') or stripped.startswith('*'):
                continue
            m = PRINTF.search(line)
            if not m:
                continue
            checked += 1
            for arg in arguments(m.group(1)):
                if CARRIES_A_VALUE.match(arg):
                    print('log: %s:%d interpolates %s, whose name says it is a value'
                          % (path, n, arg))
                    print('       %s' % stripped[:100])
                    bad += 1

    if bad:
        print()
        print('log: %d line(s) may put a value in a log a viewer can show' % bad)
        print('     Say what happened and to what, not what it was.')
        return 1
    print('log: %d log lines, none carrying a value' % checked)
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv[1] if len(sys.argv) > 1 else '.'))
