---
title: Firewall
section: The network
order: 21
help: fw
description: Rules in plain words, port forwards, and what happens to everything else.
---

The Firewall page says whether the firewall is on, what may come in
from the internet, and how many devices are blocked from something.
Below that are four tabs: **Rules**, **Put in order**, **Port
forwards** and **Settings**.

```diagram
caption: The firewall's three parts, on a router
grid:
  internet   pass   home
  .          self   .
internet [outside]: The internet
pass [panel]: Passing through | your home and the internet
self [panel]: This machine | reaching it, leaving it
home: Your home | its devices
internet <-> pass: port forwards
pass <-> home
internet <-> self
home <-> self: the panel, names
group The router: pass self
```

Every change here has to be [kept](keeping-changes.md) before it stays.

## Rules

First you'll see the blocks for single devices. You make those on the
[Network](network.md) page. Then each part of the firewall is shown as
rows in plain words, with how often each rule matched:

- **Reaching this machine:** what may talk to the machine itself.
- **Passing through:** what may go between your home and the internet.
  This part only exists on a router.
- **Leaving this machine:** what the machine itself may send.

Click a row to change it. Below your own rules are the rules that
modules need, which you can't change. For example, an app's port is open
to your home network while the app is on. Your own blocks still win over
those rules.

## Put in order

Each row has arrows, and there's a bar above them. Move rules around on
the page, then press **Apply**. That sends the whole new order in one
go, and you keep it like any other change.

## Port forwards

This only exists on a router. A port forward sends a port on the
internet side to a device at home. There's one row per forward.

### Open a port to a device

For example, so a game console can host games, or a camera's own app
can reach it from outside.

**You need** to know the port, and whether it's TCP or UDP. The
device's maker lists it, for example "TCP 8080".

**Steps**

1. Give the device a fixed address first, or the forward points to the
   wrong device one day. Go to **DHCP**, click the device, and press
   **Always give it** followed by its address. Press **Keep** if the band
   at the top asks.
2. Go to **Firewall** and press **Forward a port**.
3. Leave **Arriving on** at the internet side. Choose the **Protocol**
   and type the **Port**.
4. Under **To**, type the device's address from step 1. Leave **On
   port** empty to use the same port.
5. Under **Note**, say what it's for, like "Console games".
6. Press **Check and apply**, then **Keep** on the band at the top.
7. Is panel behind your provider's box? Then forward the same port on
   that box too, to panel's address on it.

**Check that it works.** From outside your home, such as a phone on
mobile data, open the device's app or an "open port check" site for
your home's address and the port.

**Close it again** when you no longer need it: click the row and press
**Remove this forward**. A port forward lets the whole internet reach
that one device, so keep only the ones you use.

## Settings

Here you choose what happens to traffic that no rule matches. You can
also see how many rules are yours, and put back the default rules.

## On a machine that is not a router

A machine that isn't a router gets the **base firewall**. panel builds
it from what's switched on. It keeps these open: panel itself, port 80
(which only sends you on to panel), SSH, ping, and whatever the modules
need. An app's ports are only open to the machine's own private
networks, never to a public one. Everything else coming in is dropped,
and nothing passes through.

Your own rules come after those. Replies are always let out before any
of your rules apply. So no rule can lock you out of panel or SSH.
