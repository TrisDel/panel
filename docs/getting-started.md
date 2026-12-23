---
title: Getting started
section: Start
order: 1
help: profiles
description: What it runs on, and your first sign-in.
---

A fresh machine doesn't do anything on its own. After you sign
in for the first time, you choose what it's for. You can change that
later on the [Modules](modules.md) page.

## What it can be

- **A router.** It hands out addresses and answers names. It blocks ads
  and trackers, and shares the internet fairly between devices. It can
  pause a child's devices at bedtime. It can also run its own Wi-Fi, and
  a VPN so you can reach home from anywhere.
- **A NAS.** Plug in a disk, and it becomes shared folders. Your
  computers open them with your panel username and password. You can
  use two disks as a mirror, and every disk is checked once a month.
- **Self-hosted apps.** Jellyfin and Plex for films and music, Syncthing
  to keep folders in sync, TREK to plan trips, and Yuvomi to plan the
  household together. Each one runs in its
  own container, and only your home network can reach it.

One box can do all of these. Or you can give each job its own box, all
running panel: a router, a NAS, and a box for your apps. The menu and
the Home page follow what each box does.

```diagram
use: overview
```

## Several boxes, managed as one

Panels on the same network find each other. Once you pair them and
share accounts, they have one list of people and passwords. Every box's
problems show up on each Home. You can manage the others from any one of
them, even a box your browser can't reach. When you install a new
release on one box, the others offer it too. Boxes in other places can
join through a relay. See [Panels](panels.md) and [The relay](relay.md).

## What it runs on

- **A Raspberry Pi 4**, from an SD card image. See [Installing on a
  Raspberry Pi 4](install-raspberry-pi.md).
- **A FriendlyElec NanoPi R5S**, a small router board with three
  network ports. You start it from a card, then install onto its
  built-in storage. See [Installing on a NanoPi R5S](install-nanopi-r5s.md).
- **A generic x86 PC**, meaning any 64-bit Intel or AMD machine. You
  start it from a USB stick, then install onto its disk. See [Installing
  on a generic x86 PC](install-pc.md).
- **Debian 12 or 13** that you already run, on amd64. See [Installing
  on Debian](install-debian.md).
- **A virtual machine**, in Proxmox, virt-manager or VirtualBox, to try
  it as a NAS or a router. See [Installing in a virtual
  machine](install-vm.md).

A router needs two network ports: one for the internet and one for your
home. A NAS or an app server needs only one.

## The first sign-in

1. **Find its address.** When it starts, the machine's screen lists
   each port and its address. Once it's your router, you can also reach
   it at `https://panel` on your network.
2. **Open it in a browser.** Type `https://` and the address. The first
   time, your browser warns you about the certificate, because panel
   made its own. That's expected. To get rid of the warning, see [A
   certificate the browser trusts](maintenance.md#its-name).
3. **Sign in as `admin` with the password `panel`.** panel asks you to
   choose a new password right away. You can't do anything else until
   you have.
4. **Choose what the machine is for.** panel asks this once: **Router**,
   or **decide later**. If you choose Router, panel asks which port your
   home network is on. It suggests a port that has a cable in it but
   where nothing answers yet. You switch on the NAS or Self-hosted apps
   on [Modules](modules.md).
5. **Set the time zone,** on a Raspberry Pi or NanoPi. They start in
   UTC. Go to [Status](status.md#the-machine), The machine, **Time
   zone**. The household page's schedules use it.

## Changes that wait to be kept

Some changes could cut you off: the firewall, the names and addresses
the router hands out, the network ports, the Wi-Fi and the VPN. panel
tries those changes first, without keeping them yet. A band at the top
of every page counts down, with **Keep**. If you lost the connection
and can't press Keep, the machine puts everything back by itself.
Updates of panel itself work the same way. See [Changes that wait to be
kept](keeping-changes.md).

## Next

- Add an account for each person who looks after the machine, with a
  second factor. See [Accounts](accounts.md).
- Take a backup. See [Maintenance](maintenance.md#backups).
- Give the people at home the household page. See
  [Household](household.md).
