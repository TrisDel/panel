# The panel's design language

Written because it was not. Every convention here already existed in
`web/app.css` and in the modules, and every one of them has been got wrong at
least once by somebody reading the surrounding code and guessing -- a button
that rendered as bare text, a state pill floating beside nothing, a summary
that drew no card at all. Comments in a stylesheet are read by whoever is
editing the stylesheet. This is for whoever is writing a page.

Nothing here is new taste. It is what the CSS already does, said out loud.

## Buttons

There are four, and the choice is about consequence, not emphasis.

| class | when | looks like |
|---|---|---|
| `btn` | the ordinary action of a card | outlined |
| `btn primary` | the affirmative one, when a card has two | marine, solid |
| `btn root` | a change that needs privilege, or that arms a rollback | privileged orange, solid |
| `btn quiet` | present without asking for attention: Cancel, Configure, Change settings, Show all, Eject, Stop | outline, no face (1.117.0; was bare text) |
| `btn danger` | starts or does something that destroys: Remove, Format... | red text, outline |
| `btn quiet danger` | cannot be undone by doing it again | outline; red on hover |

Seen from the page there are three kinds (the operator's review, 1.117.0):
filled for a page's main thing, an outline for the rest, red for what
destroys. `root` and `primary` are both the filled blue. Enable is an
outline: the state pill beside it already says the module is off.

A card's buttons go beside what they act on -- in its head, at the end of
the line they act on, or in `.cardacts` -- not in `.fwactions`, which is a
drawer's ruled row of form buttons.

Two rules that are easy to get wrong:

**`quiet` is not "small".** It is "secondary". A page's main action must not be
quiet: on the DHCP page "Change..." was `btn quiet` and rendered as bare text
beside cards that had real buttons, which read as a caption rather than a
control.

**`danger` is not "important".** Applying a firewall ruleset is important and is
`btn root`, because it can be undone -- the rollback timer does it for you.
Deleting an account and removing a tunnel are `danger`, because the panel holds
no copy of what they destroy.

**Privileged actions go through `ctx.button`, never a bare `el('button')`.** It
carries the busy state and refuses a second press while the first is in flight.
`ctx-usage` checks this; it caught the DHCP Apply button, which writes
/etc/dhcpd.conf and restarts a daemon.

## Structure

A page is section labels and cards, not headings and boxes.

- **`.sectionhead`** with a `.title` span, and optionally a `.note` span for a
  qualifier. This is the label that sits *outside* and above a card.
- **`.rows`** is a card. **`.row`** is a line in it: a `.grow` column carrying a
  `.label` and a `.value`, then any controls, then a state pill last.
- **`.row.wrapped`** with a `.detail` child when a row carries something
  underneath it. Do not nest the detail inside `.grow` -- that makes the left
  column as tall as the detail and leaves the row's pill floating in the middle
  of the empty space beside it.
- **`ctx.details`** for a disclosure, never a hand-built `<details>`. A hand-built
  one is recreated shut every time a live sample repaints, so it closes itself
  under the reader a few seconds after they opened it.

There is a second heading convention, `h3.section`, used in the firewall and
system pages. It predates `.sectionhead` and does the same job with a different
size and weight. **Unify them** -- but do it in a session where somebody can
see the screen, because which of the two should win is a judgement about how
the pages look, not about the markup.

## State pills

`el('span', { class: 'state ' + level })` where level is `good`, `warn`, `bad`
or `idle`. The pill goes last in a row, after the controls.

The word matters more than the colour. Prefer what is true over what is short:
"running, but off at boot" says something "warn" does not.

**Windows must be defensible.** wg(4) rekeys about every two minutes under
traffic and stops when there is none, so a tunnel silent for four minutes is
healthy and a two-state reading would put a red pill on a working VPN every
night. If a pill can cry wolf on a working system, its thresholds are wrong.

## Numbers

- **`fmt.rate`** for throughput: bits per second, decimal thousands. A line is
  sold as 100 Mb and every other tool on the machine agrees.
- **`fmt.bytes`** for an amount transferred: bytes, 1024s. A file really is
  1024 bytes to the kilobyte.
- **`fmt.duration`** for ages and uptimes. Under a minute it says seconds.
- **`fmt.date`** and **`fmt.dateTime`** for a day: "30 Sep 2026", and
  "30 Sep 2026, 16:18" (the operator's choice, 1.117.2), whatever language
  the browser is set to. Never `toLocaleDateString`, which wrote 9/30/2026.
  The web tier writes the same with Go's `"2 Jan 2006"`.

Somebody downloads a 700 MB file at 40 Mb/s. Both halves of that sentence are
conventional and the panel should say both.

## Live pages

Every module page is repainted from a sample every few seconds. That has two
consequences people keep rediscovering:

**A form must not be built inside `paint()`.** It is destroyed under whoever is
typing into it. Build it when it is opened, into a container hoisted outside
the redraw -- `paintEditor` and `paintWgEdit` are the pattern.
`live-edit-check` enforces this.

**Use `ctx.list` for a keyed list** rather than clearing and rebuilding. An
element that survives keeps its focus, its scroll position and its open
disclosure.

## Summaries

`summary(ctx)` draws through **`ctx.setCard({...})`**. It does not return a
card. A summary that returns an object returns it to nobody and Home shows an
empty grey rectangle -- which looks exactly like success from the inside, and
shipped once.

## Colour

Every colour is a token in `:root` and measured for contrast against the
surface it sits on. Do not introduce a hex value in a module.

`--in`, `--out` and `--local` carry a fact -- the direction of a connection --
rather than decorating one. If a colour is not carrying a fact, it should be
`--ink`, `--muted` or `--faint`.

## What cannot be checked here

None of the checks can see a page. Everything in this file that is enforced is
enforced structurally: which class name, which helper, which formatter. Whether
the result *looks* right has been established only by screenshots from the
person running it, and every layout fault in HANDOVER.md was found that way.

If one thing were to be added, it should be a headless render into an image
during `make test`, so that a floating pill is caught by the person who wrote
it rather than by the person running it.
