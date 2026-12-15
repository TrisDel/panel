---
title: Home
section: Using panel
order: 12
help: home
description: A sentence, four tiles, what's worth a look, the traffic, and today.
---

Home tells you how things are in one sentence, like "Everything is
fine." or "Two things need a look." The line under it says whether the
internet is up and who's home. Below that you'll find four tiles, what's
worth a look, the traffic, what happened today, and your other panels.

While panel is still waiting for the machine to answer, Home shows grey
shapes where everything will go, and doesn't say anything yet.

## The tiles

The tiles depend on what the machine does:

- **A router:** your internet speed right now, how many devices are
  online, blocking (how many sites the block lists hold), and this
  panel's version.
- **A NAS:** how much storage is free, your disks (whether they're
  mirrored and all well), and the shares, with how many people are using
  them.
- **Self-hosted apps:** how many apps are running, storage, and memory.

If the machine does more than one of these, you get the most important
tile of each first. Click a tile to open its page. A tile with nothing
to show isn't drawn.

## Worth a look

This part only shows up when there's something to look at, in amber.
That can be one of these:

- A problem on any page, or on another panel.
- A [request from another panel](fleet.md#requests) waiting for your
  answer.
- A new version that's ready to install.
- Debian's updates, if they need a restart or failed.

Click one to go to what it's about. If another panel isn't answering,
that shows on its own card, not here. A panel that's switched off isn't
a problem.

## Traffic

This shows what goes in and out of your internet port. You'll see the
download and upload speed right now. You'll also see the highest speed
of each in the last day. panel leaves out the first reading after it was off, so a
restart doesn't count as a peak. Below that is a chart of the last
minute. Use the buttons to switch to the last hour, day or 30 days.

To chart a different port, pick it from the list next to those buttons.
Press **Keep** to make it the default, here and on the old Home.

Point at the chart (or tap it on a phone) to see a dot on each line at
that moment, with the time and both speeds.

This works on every machine, router or not. If the machine isn't a
router, it charts the port your internet goes out through.

## Today

This is what happened today, one line per event. That includes a device
showing up for the first time, a cable plugged in or pulled out, and the
internet going down or coming back. It also includes sign-ins, changes
that were kept or undone, and VPN devices connecting and disconnecting.
Click a line to go to what it's about. The whole week is on
[Activity](activity.md).

## Other panels

Once this panel is [paired](panels.md#pair-two-panels) with others, each one
gets a line here. The line says how it's doing, like "Disk 2 failing"
or "Not answering", and turns amber when something's wrong. Click one
to see its disks, apps, internet and devices, and to **Manage** it if
it shares accounts with this panel. **All of them** opens Settings ›
Other panels, with a card for each and everything else.
