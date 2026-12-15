"""Two things every drawer has to get right.

Both were wrong across the tree and both were found by a user looking at
a screenshot rather than by anything here.

1. A DESTRUCTIVE ACTION MUST NOT LOOK LIKE CANCEL.

   Delete, Remove and Forget were all `class: 'quiet'` -- the same
   styling as the button that does nothing -- while Save was a coloured
   fill. The one irreversible thing on the drawer looked like the one
   with no consequences. Deleting a firewall rule can take away the port
   you are connected over.

2. A LABEL AND VALUE ROW MUST LET THE VALUE WRAP.

   `.addr` and `.setrow` both put a fixed label beside a flexible value
   and neither could shrink. A WireGuard public key is 44 unbreakable
   characters: in one the LABEL wrapped to three lines, in the other the
   value ran past the edge of the drawer.

Neither is something a runtime check can see -- the first is a class
name, the second is CSS -- so this reads the source.
"""

import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent

# Words that name an action which cannot be undone.
DESTRUCTIVE = re.compile(
    r"""button\(\s*'((?:Delete|Remove|Forget|Revoke)[^']*)'""", re.I)

failed = 0


def fail(msg, detail=None):
    global failed
    print(f'  FAIL {msg}')
    if detail:
        print(f'         {detail}')
    failed += 1


for path in sorted(ROOT.glob('modules/*/ui/*.js')) + [ROOT / 'web' / 'app.js']:
    src = path.read_text()
    rel = path.relative_to(ROOT)
    for m in DESTRUCTIVE.finditer(src):
        # The options object is within a few lines of the call.
        tail = src[m.end():m.end() + 1400]
        opts = re.search(r"\{\s*class:\s*'([^']+)'", tail)
        if not opts:
            continue
        cls = opts.group(1)
        if 'danger' not in cls:
            fail(f'{rel}: "{m.group(1)}" is class "{cls}"',
                 'an action that cannot be undone must not look like Cancel')

# 3. NOTHING IS EDITED BY A BUTTON THAT SAYS SO.
#
# Every list in this panel is edited by clicking the thing you want to
# change: the peer row, the firewall rule, the account. Accounts had an
# "Edit" button that expanded the card, which the drawer pass took out at
# 1.46.0 -- and a "Change" button came back on the split-tunnel card at
# 1.52.0 without anybody noticing, including me.
#
# The words are the tell. An action button says what it DOES: Save, Add,
# Remove, Restart. A button named for the act of editing is a button
# standing in for a row somebody should have been able to click.
EDIT_BUTTON = re.compile(r"""button\(\s*'(Edit|Change|Modify|Configure|Adjust)\b[^']*'""")

for path in sorted(ROOT.glob('modules/*/ui/*.js')) + [ROOT / 'web' / 'app.js']:
    src_js = path.read_text()
    rel = path.relative_to(ROOT)
    for m in EDIT_BUTTON.finditer(src_js):
        fail(f'{rel}: a button named "{m.group(1)}"',
             'the thing being edited should be clickable instead')

css = (ROOT / 'web' / 'app.css').read_text()

for name in ('.addr', '.setrow'):
    block = re.search(re.escape(name) + r'\s*\{([^}]*)\}', css)
    if not block:
        fail(f'{name} is gone; this check needs updating')
        continue
    if 'flex-wrap: wrap' not in block.group(1):
        fail(f'{name} does not wrap',
             'a value longer than the row overflows instead of taking its own line')

for name in ('.addr .v', '.setval'):
    block = re.search(re.escape(name) + r'\s*\{([^}]*)\}', css)
    if not block:
        fail(f'{name} is gone; this check needs updating')
        continue
    body = block.group(1)
    if 'min-width: 0' not in body:
        fail(f'{name} cannot shrink', 'without min-width: 0 a flex item never goes below its content')
    if 'overflow-wrap: anywhere' not in body:
        fail(f'{name} will not break a long token',
             'a base64 key has no word boundary, so break-word leaves it overflowing')

if failed:
    print(f'\n{failed} drawer problem(s)')
    sys.exit(1)
print('drawers: destructive actions look destructive, and long values wrap')
