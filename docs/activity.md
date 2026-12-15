---
title: Activity
section: This machine
order: 41
help: activity
description: What happened this week, the logs, and the audit trail.
---

Activity has three tabs: **Recent**, **Logs** and **Audit**.

## Recent

This is what happened over the last seven days, one line per event.
That includes a device showing up for the first time, a cable plugged in
or pulled out, and the internet going down or coming back. It also
includes sign-ins, changes that were kept or undone, pauses, VPN devices
connecting and disconnecting, and problems starting and ending. Click a
line to go to what it's about. Home shows today's lines.

Times are the house's: the time zone the panel is set to, under Status,
**The machine**. Looking from abroad, you see them as they were at
home, the same as the machine's own logs.

### Firewall changes nobody made

Sometimes you'll see **Firewall rules changed** when nobody touched the
firewall. That's panel keeping the rules in line with something else.
For example, someone paused a device, a schedule's pause ended, an app
opened its ports, or a blocked website got a new address. The line says
what it was, like "the internet paused for Sam's iPad · by anna". If
panel did it by itself, it says "by panel, by itself".

Press **What changed in the rules** under the line to see the rules
themselves. Lines starting with + were added, and lines starting with -
were taken away. A device's name is shown next to its hardware address.

## Logs

Here you can read panel's own log, the broker's audit log, and the DNS
server's log (dnsmasq). Some logs contain people's names and their
failed sign-ins. Those need a separate permission.

## Audit

This lists every request that changed something. For each one, you'll
see who made it, where they were, what they asked for, and what panel
answered. Nobody can edit it, not even an administrator: the database
won't allow it. It isn't included in backups, because it's a record of
this one machine.
