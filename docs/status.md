---
title: Status
section: This machine
order: 40
help: sys
description: The machine: what needs a look, its disks, memory, what's using it, and the checks.
---

Status is about the machine itself. It starts with a sentence. That's
either what needs a look, or something like "Everything is fine: 41 °C,
memory 23% used, storage 51% full. Up for 12d 3h." Below that are the
sections.

## Needs a look

These are the checks that aren't fine, each in its own words. Home shows
them too.

## Storage

This shows each disk, how full it is and how much space is free. A disk
shows in amber when it has become read-only or has had errors.

**A disk that has become read-only** is usually how a failing SD card
shows itself. The system stops trusting the card. If that happens,
replace the card, and restore your last [backup](maintenance.md#backups).

## Memory and processor, and what is using it

This shows the five busiest apps and services. Press **Show all** to see
every one, with its processes.

## The checks

These are all the checks, grouped by area, with their numbers. They
cover the internet line, DNS, the cables, and the machine's temperature,
load, memory and disks. They also cover panel's own services: the home
network's DHCP, DNS (Unbound), and the Isolated and Guest networks'
DHCP. A service that has stopped, or restarted three times or more in
ten minutes, is a problem, with the last thing it said.

**Sharing the connection** checks that your devices have a way out: the
firewall's NAT on the internet port, which turns their home addresses
into the router's own. Without it the router itself is online, but your
devices aren't. Panel checks the firewall every half minute and puts
NAT back if it's missing. When it does, Activity says "Panel put the
shared connection back", and so does a notification if you get problems. They run every 30 seconds. When a problem starts,
it shows on [Activity](activity.md) right away. When it's been fine
again for a minute, Activity says it's over.

## Internet outages

Every ten seconds, panel pings your modem (the gateway). It also pings
two addresses on the internet, 1.1.1.1 and 9.9.9.9. If neither of those
two answers for a minute or more, panel counts that as an outage. These are panel's own pings, from the
router. If your devices lose the internet while the router itself
doesn't, or for less than a minute, it isn't listed here.

Each outage is listed here, with when it started and how long it
lasted. You'll also see whether your modem still answered. If it did,
the problem was your provider's line, not your own equipment. An outage
that's still going on shows first, in amber. When one ends, Home's
activity mentions it too.

You'll see the last 30 days. Press **Download for your provider** to get
a year of outages as a spreadsheet, to send along with a complaint.
Sometimes panel stopped watching during an outage, because it restarted
or the machine was off. Then the outage is listed as far as panel saw
it, and it says so. Only accounts that may see the network see this
section.

## Containers

This shows up when [Self-hosted](self-hosted.md) is on. It lists what
Podman is running. For panel's own apps you get Start, Stop and Restart.
panel leaves anything else alone.

## The machine

This shows the machine's name, model, system and hardware: its memory
and what kind, each disk and how it's connected, and each network port
and its speed. An administrator can rename the machine by clicking its
name. panel then restarts, so that everything shows the new name.

**Time zone** is the clock your household runs on. Pause schedules,
daily internet time, and every "until 7:00" on the
[household](household.md) page all use it. That's true wherever you
are when you set or read them.

If nobody has set a time zone, the machine runs on UTC. The Raspberry Pi
and NanoPi images start that way. When your browser is in a different
time zone, the row shows in amber. That matters: in the Netherlands in
summer, a bedtime of 21:00 would start at 23:00.

An administrator picks the time zone in its drawer. panel then restarts
to use it, which takes a few seconds. Routing, the firewall, DNS, DHCP,
the VPN and the apps keep running while it does.
