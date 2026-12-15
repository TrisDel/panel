---
title: DNS
section: The network
order: 22
help: dns
description: Names for every device, blocking ads and trackers, and encrypted lookups.
---

When a device looks up a name, like a website's, the router answers it.
If the name is on a block list, the router blocks it. Anything else, it
asks a DNS server on the internet. The page starts with a sentence about
today, for example: "Today 12,400 questions, 2,310 blocked as ads and
trackers. Asked onwards encrypted, through Cloudflare and Quad9 — both
answering well." Below that are the tabs **Today**, **Blocking**,
**Names here** and **Settings**.

```diagram
caption: A name looked up: answered, blocked, or asked onwards encrypted
grid:
  device    router    cf
  blocked   .         q9
  .         .         self
device: A device | asks for a name
router [panel]: The router | answers what it can
blocked: No such name | an ad or a tracker
cf [outside]: Cloudflare | over TLS
q9 [outside]: Quad9 | over TLS
self [outside]: The internet's own servers | if both stop
device -> router
router -> cf
router -> q9
router -> blocked: on a list
router --> self: if both stop
```

### Who answers

On a router, two programs share the work. **Unbound** answers every
lookup, blocks what's on the lists, and asks the internet. **dnsmasq**
hands out addresses and knows the names of the devices at home, and
Unbound asks it for those. You don't have to set anything up for this.
The Router module installs Unbound with everything else it needs. A
router that ran panel before 1.201.0 gets it with the update. Until
then, dnsmasq does it all, the way it used to.

Unbound loads the block lists without stopping. Big lists used to make
dnsmasq stop answering for a while every time they were refreshed, and
sometimes it didn't come back. That's what this fixes.

Devices on the **Isolated** and **Guest** networks get ads blocked too.
They can't look up the names of the devices at home.

## Today

Here you'll see how many lookups were answered, how many were blocked,
and how fast the answers came. You'll also see the names that were
blocked most today. Click one to see which devices asked for it. And you'll
see which devices asked the most. The numbers come from the lookups
logged since midnight.

**When lookups aren't logged**, there's nothing to count, and the page
tells you so. You can then press **Log for today only** (it switches off
again at midnight), or **Log from now on**. panel empties the log every
midnight, and also when it grows past 200 MB. The log holds every name
every device looked up, so panel doesn't keep older copies.

## Blocking

These are lists of names to block, such as ads and trackers. When a
device asks for a blocked name, the router answers "no such name". You
can switch lists on and off and refresh them here. Changes take effect
within a few seconds. On the household page, **Let ads through** turns
the lists off for fifteen minutes. That works straight away, and lookups
don't stop for it.

### One device without blocking

Some devices break when ads are blocked, like a TV's own app or a work
laptop. Open the device on the [Network](network.md#devices) page, and
press **Don't block ads for this device**. Everything else keeps getting
ads blocked. panel follows the device by its hardware address, so it
keeps working when the device gets a new address. Press **Block them
again** to undo it. Only people who may pause devices can do this.

This needs Unbound. Without it, the button isn't there.

## Names here

These are local names the router answers itself. For example a
printer's name, or panel's own name in your domain. The router always
answers `panel` and the machine's own name with its own address.

## Settings

Each setting is a row. Click one to change it. You'll also see how
well each DNS server on the internet is answering, and a button to
restart the DNS server.

**Encrypted DNS.** Switch it on, and the router asks Cloudflare and
Quad9 over TLS. They don't cache or log those lookups. If both stop
answering, the router looks names up itself, straight from the
internet's own servers, until Cloudflare or Quad9 answer again. That
isn't encrypted, but it doesn't go through your provider either. The
page tells you which one it's using. Without Unbound, press **Install
encrypted DNS** first. Then the router asks over HTTPS, and falls back
to your provider's servers.

Changing a setting makes Unbound read its settings again. That takes a
few seconds, and lookups wait for it. Lists switched on or off don't do
that.

Changes to the settings have to be [kept](keeping-changes.md). Turning
logging on or off doesn't, because it can't cut you off.
