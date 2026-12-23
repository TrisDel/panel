---
title: The manual
section: Start
order: 0
description: How to install panel, and what each of its pages does.
---

panel runs a small machine at home. It can be your router, a NAS for
your files, a home for apps you run yourself, or all of those on one
box. You manage it from a web page that tells you what's going on in
plain words. If a change could cut you off, panel waits for you to
confirm it. If you don't, it undoes the change by itself.

This manual is for whoever installs panel and looks after it. Everyone
else at home only needs the household page, and that page explains
itself.

panel is open source, under the MIT licence. The source code is on
[GitHub](https://github.com/TrisDel/panel).

## Where to start

- **New to panel?** [Getting started](getting-started.md) explains what
  it is, what it runs on, and what your first ten minutes look like.
- **Installing:** on a [Raspberry Pi 4](install-raspberry-pi.md), a
  [NanoPi R5S](install-nanopi-r5s.md), a [generic x86 PC from a
  USB stick](install-pc.md), [a Debian machine you already
  have](install-debian.md), or [a virtual machine](install-vm.md) to
  try it.
- **Several boxes:** [Panels](panels.md) explains how to pair them,
  share accounts between them, and manage one from another. [The
  relay](relay.md) connects boxes in other places.
- **Finding your way around:** [The pages](the-interface.md) explains
  the menu, the drawers, and the band at the top that asks you to keep a
  change.

## Step by step

Setting something up that takes a few steps, or something elsewhere
first? These guides go through it in order, and end with how to check
that it works.

| To… | Guide |
|---|---|
| Make panel the router at home | [Make panel your router](modules.md#make-panel-your-router) |
| Add your family, their devices and bedtimes | [Set up the household](household.md#set-up-the-household) |
| Let someone at home sign in, on the web or in the app | [Give the family access](accounts.md#give-the-family-access) |
| Get messages on your phone or by email | [Notifications: set it up](notifications.md#set-it-up) |
| Reach home from your phone | [Reach home from your phone](vpn.md#reach-home-from-your-phone) |
| Send some devices out through a VPN provider | [Send devices over a VPN provider](vpn.md#send-devices-over-a-vpn-provider) |
| Let the internet reach one device | [Open a port to a device](firewall.md#open-a-port-to-a-device) |
| Add a MikroTik access point | [Add a new access point](access-points.md#add-a-new-access-point) |
| Give visitors their own Wi-Fi | [Turn on Wi-Fi for guests](access-points.md#your-wi-fi) |
| Share folders with every computer at home | [Share folders with the family](nas.md#share-folders-with-the-family) |
| Watch your films on the TV | [Watch your films with Jellyfin](self-hosted.md#watch-your-films-with-jellyfin) |
| Keep a copy of every setting | [Take a backup](maintenance.md#take-a-backup) |
| Move panel to another machine | [Moving to new hardware](maintenance.md#moving-to-new-hardware) |
| Open panel from anywhere | [Set up a relay](relay.md#set-up-a-relay-in-order) |
| Make two panels work as one | [Pair two panels](panels.md#pair-two-panels) |
| Sign in safely from outside | [A second factor](accounts.md#a-second-factor) |

## What each page does

| Page | What it's for |
|---|---|
| [Home](home.md) | How things are, in a sentence and four tiles |
| [Household](household.md) | For the family: who's home, pausing the internet, schedules |
| [Network](network.md) | What every device is doing, the devices, the line |
| [Firewall](firewall.md) | What may come in, go out and pass through |
| [DNS](dns.md) and [DHCP](dhcp.md) | Names, blocking ads, and an address for each device |
| [Wi-Fi](wifi.md) | The machine's own wireless network |
| [Access points](access-points.md) | MikroTik access points, their networks and devices |
| [VPN](vpn.md) | Reaching home from somewhere else |
| [NAS](nas.md) | Disks, mirrors and shared folders |
| [Self-hosted](self-hosted.md) | Jellyfin, Plex, Syncthing, TREK and Yuvomi |
| [Status](status.md) | The machine itself: its disks, memory and checks |
| [Activity](activity.md) | What happened, the logs and the audit trail |
| [Accounts](accounts.md) | Who can sign in, and what they can do |
| [Modules](modules.md) | Choosing what the machine does |
| [Maintenance](maintenance.md) | Updates, backups, its name and the relay |
| [Panels](panels.md) | Several panels working together |

The [reference](reference/index.md) has the manual pages for the
programs and for `panel.conf`.
