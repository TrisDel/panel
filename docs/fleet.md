---
title: Your panels at a glance
section: Using panel
order: 14
help: fleet
description: Every panel at once: how each is doing, how it's reached, and everything else it reports.
---

Once this panel is paired with another, you can see all your panels
together in two places. Home has a line for each one, under
[Other panels](home.md#other-panels). And **Settings › Other panels**
starts with a card for each. This panel comes first, then the
[paired](panels.md#pair-two-panels) ones, then the ones [seen through
them](panels.md#seen-through-another-panel). Until 1.202.0 this was a
page of its own, called Fleet, in the menu.

The line above the cards says how they're doing, like "3 panels, all
working." Or it says which ones need a look and which aren't answering.

Each panel gets a card. The card shows its name, and a line for each job
it does. For a router, that's the internet and how many devices are
online. For a NAS, the disks and how much space is free. For
Self-hosted, how many apps are running. A line turns amber when
something's wrong, and says what. If something's wrong that none of
those lines cover, it gets a line of its own. Below that you'll see
what kind of machine it is, its version, and how long it's been up.

A whole card turns amber when that panel needs attention or has stopped
answering. A panel that isn't answering says since when. The tag on each
card says how it's reached: **This panel**, **Paired**, **Shares
accounts**, or **Through** followed by the panel it's seen through.

## A panel's card, opened

Click a card for a closer look at that panel, taken from its own Home.
You'll see each disk and how full it is, who's using the shares, each
app and whether it's running, and the backups it keeps for other panels.
You'll also see the internet, the devices, DNS and the VPN. It stays up
to date while it's open.

Below that is everything else that panel reports:

- What's wrong, if anything, in its own words.
- How it's reached, and from where.
- Whether its accounts are shared with this panel.
- When it last answered, and when it was paired.
- The modules it runs, and its key.

If a panel shares accounts with this one and can be managed from here,
it has a **Manage** button. That opens its pages from here (see
[Managing another panel](panels.md#managing-another-panel)).

You pair panels, share accounts and revoke them in **Settings**, under
**Other panels**.

## Requests

One panel can ask another for something. For example, a panel can ask
the router for a **fixed address and a name**. Open the router's card
(or its row under Other panels). The name is filled in with this panel's
own name, and you can change it. Then press **Ask**. If the router
agrees, it keeps this panel's current address for it, and answers to
that name on your network.

The router gives the address to whichever panel the request came from.
So only a panel on the router's own network can ask. A panel reached
through the [relay](relay.md) can't.

The request waits on the router until an administrator there answers
it. The router's Home shows it under Worth a look, and **Settings ›
Other panels** lists it with **Approve** and **Refuse**. Approving changes the router's
DHCP settings, like any other change there. So the band at the top asks
you to **Keep** it. If it gets rolled back, the request waits again.
Both panels show where the request stands.

**Settings › Other panels** lists every request, answered or not.

## A share from the NAS

A panel that runs apps can ask a NAS for one of its shares. For example,
your films folder, for Jellyfin. Open the NAS's card (or its row under
Other panels), and choose the share. Only tick **Write too** if the apps
should be able to change and delete files there. A share on a disk that
can't be written to is always read-only. Then press **Ask**.

The NAS's administrator approves it like any other request. The NAS then
creates a share account for the asking panel, called `panel-` followed
by its name. That account gets read access, or read and write, to that
share. The asking panel makes up the password, and it never leaves that
panel. The NAS only gets what Samba needs to check it.

Once it's given, the asking panel mounts the share under `/srv/`, with a
short name (like `/srv/nasfilms`). It stays mounted across restarts.
When you install an app or change its folders, the share is listed next
to the disks, with **Use this share**. The first time a share is mounted,
panel installs `cifs-utils`, the program that mounts it.

```diagram
caption: A share from the NAS, for an app on another box
grid:
  app      box      nas
app: Jellyfin | the films folder
box [panel]: The app box | `/srv/nasfilms`
nas [panel]: The NAS | the share Films
app -> box
box <-> nas: as panel-appbox
```

**Stop using…** on the request asks you first. Then panel unmounts the
share, but not while an app keeps a folder on it. The NAS then takes
away the account's access. Unpairing the two panels does the same on
both.

Only a panel with Self-hosted switched on can ask. And only a NAS on the
same network can be asked, because shares aren't mounted through the
relay.

## Backups to the NAS

A panel can ask a NAS to keep its backups. Open the NAS's card (or its
row under Other panels). Choose a passphrase, type it twice, and press
**Ask**. The passphrase locks every backup. The asking panel keeps it,
because it needs it every night. You'll need it too, to restore a
backup, so write it down.

The NAS's administrator approves it like any other request, and chooses
which disk to keep the backups on. Every night between 2 and 5, the
panel makes a backup. That's the same file you get from **Take a
backup** on Maintenance. If anything changed since the last one, the
panel sends it to the NAS over their paired connection.

The NAS keeps the newest backup of each of the last 7 days, and of each
of the 4 weeks before that. It can't read them. Press **Back up now** on
the request to send one right away.

```diagram
caption: Each night, a backup sent to the NAS, locked with a passphrase it does not have
grid:
  router   nas    disk
router [panel]: Your router | makes it, 2 to 5 at night
nas [panel]: The NAS | 7 days and 4 weeks kept
disk: A disk of the NAS | it cannot read them
router -> nas: locked, over the pairing
nas -> disk
```

To restore one, go to **Maintenance › Restore**. The NAS's backups are
listed under **From a NAS**. Press **Use this one**, then type the
passphrase, just like with a file.

If you install a panel again from scratch, the NAS sees it as a new
panel. It doesn't show it the old panel's backups. To get one, go to the
NAS. Open **Kept backups…** on the request, or **Backups of other
panels** on the NAS page. Each backup has **Download**. Then restore that
file on the new panel. This also works while you're managing the NAS
through another panel.

**Stop…** asks you first, and then the panel stops sending backups. The
ones already kept stay, and Restore still lists them. Unpairing the two
panels does the same.

## Who sees it

The cards are for whoever may see the other panels' cards on Home. That's
administrators, operators and auditors. The household page doesn't have
it.

The cards follow the panels as they change. It also checks this panel's
own line again every minute.
