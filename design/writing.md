# How panel's text is written

For the manual (`docs/`), the website (`site/`) and the words on panel's own
pages. Not for the changelog, the handover or the design notes: those are
written for us, and they keep their own style.

Since 1.199.4. Before that, our text was correct but dense: things doing what
people do ("Blocked holds at once"), words left out for the reader to fill in
("a visitor's, on Guest"), unusual phrases ("waits to be kept"), and long gaps
between a subject and its verb. Each sentence carried a lot, and was hard to
read. Clark, Martin and Mahowald's paper "Why is AI-generated language so hard to
understand?" describes exactly these features, and why text written by AI
models has more of them. This guide is the fix.

`scripts/plain-check.mjs` checks the parts of this that can be measured, on
every release.

## The two voices

**The manual** explains how to use panel. It talks to "you", is casual, and
says exactly what happens. The Network page (`docs/network.md`) is the model.

**The website** is us, talking about something we built for ourselves. It
says "we", is matter of fact, and doesn't sell. We built panel because we
wanted a router and NAS that just work, and updates we're not afraid to
install. That's the reason to try it, so the site says it plainly. No
slogans, no "built to be trusted".

## The rules

1. **Someone does something.** The subject is "you", a person, a device or
   panel. Not a setting, a page or a state. "You can block a device", not
   "Blocking holds at once". "panel puts the old settings back", not "the old
   settings come back".
2. **One idea per sentence.** If a sentence has a semicolon, or a colon
   followed by a list of clauses, it's probably two sentences. Aim for under
   25 words. Over 35 is too long.
3. **Keep the verb close to its subject.** Don't put a list of four things
   between them.
4. **Write it out in full.** No dropped words for the reader to fill in. "A
   device that joins Guest counts as a visitor's", not "one that joins Guest
   as a visitor's".
5. **Everyday words.** "Right away", not "at once". "Turn off", not "switch
   so". "Check", not "look at again". Technical words are fine when they're
   the real name of something (VLAN, DHCP, port forward). Say what they mean
   the first time.
6. **Contractions.** "It's", "you'll", "don't". We're talking, not writing a
   contract.
7. **Give an example when it's abstract.** "For example, a smart-home hub
   that talks to your NAS."
8. **Questions are fine as signposts.** "Got five phones that all call
   themselves iPhone?" Use them sparingly.
9. **Buttons and pages in bold, exactly as they appear.** **Keep**, **Find
   a device…**, **The line**.
10. **Don't change headings in the manual lightly.** The app's ? buttons link
    to them.

## Before and after

> Blocked holds at once. Isolated and Guest put a device there once the
> access point can move it; until then the place is kept.

> Blocked takes effect right away. Isolated and Guest only take effect once
> your access point can move devices between networks. Until then, panel
> remembers your choice.

> A row opens a drawer with the guess and what it rests on, both ends, who
> owns the far one ("Datacamp, the Netherlands"), and how much it carried.

> Click a row to see more. You'll see what panel thinks the device is doing
> and why it thinks so. You'll also see both ends of the connection, who owns
> the server on the other end (for example "Datacamp, the Netherlands"), and
> how much data went back and forth.

> The people who live with it don't run it. They get a page of their own.

> Your family doesn't need to understand any of this. They get their own
> simple page.

## What the check looks at

`scripts/plain-check.mjs` reads `docs/*.md` and the site's own pages, and
fails on:

- a sentence over 35 words;
- a semicolon in running text;
- a few phrases from the old style: "at once" (but "all at once" is fine),
  "may be let", "what it rests on".

It also prints, without failing, the sentences between 26 and 35 words, so
we can see where the text is getting heavy. Code, tables, diagrams and
headings are skipped.
