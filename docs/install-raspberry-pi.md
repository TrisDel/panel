---
title: Installing on a Raspberry Pi 4
section: Start
order: 2
description: Write the card, plug in the cable, sign in.
---

panel runs from an SD card in a Raspberry Pi 4. The card holds Debian's
own system for the Pi, with panel already installed.

## What you need

- A Raspberry Pi 4 and its power supply.
- An SD card of 8 GB or more. Get a good one. If the card fails, the
  machine stops working. panel warns you when the card starts to fail.
- A network cable to your current router, for the first sign-in.
- If you want to use it as a router, a second network port. That can be
  a USB network adapter. Or you can use the Pi's own Wi-Fi as your home
  network (see [Wi-Fi](wifi.md)).

## Write the card

1. Download `panel-<version>-rpi4-trixie.img.xz` from the [download
   page](../download/index.md). Check it against its `.sha256` file.
2. Write it to the card with Raspberry Pi Imager. Choose **Choose OS**,
   then **Use custom**, and pick the file. Imager unpacks it by itself.

Don't use Imager's own settings for a user, Wi-Fi or SSH. panel sets
those up itself.

## The first start

Put the card in the Pi. Plug in the network cable first, then the power.
The first start takes a minute or two longer than later ones. That's
because panel does a few things first. It:

- Grows the system to fill the whole card.
- Names the machine `panel-` followed by the end of its hardware
  address.
- Makes its SSH keys and its certificate.
- Asks your network for an address on every wired port.

If the Pi has a screen, it shows the address. If not, look for
`panel-…` in your current router's list of devices.

Then open `https://<address>` and sign in as `admin` with the password
`panel`. See [The first sign-in](getting-started.md#the-first-sign-in).

## Good to know

- You can't log in on the Pi's console: root is locked. An
  administrator gets an SSH login from the [Accounts](accounts.md#ssh)
  page.
- The Pi slows itself down when it gets too hot, or when its power
  supply is too weak. [Status](status.md) and Home tell you when that
  happens.
- Debian's own updates install every night. See
  [Maintenance](maintenance.md#debians-updates).
