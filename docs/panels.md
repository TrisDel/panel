---
title: Panels
section: This machine
order: 45
help: panels
description: Several panels: finding, pairing, seeing through each other, sharing accounts, and managing one from another.
---

You can run panel on one box that does everything, or on several boxes:
a router, a NAS and an app server, for example. Panels on the same
network find each other. Once you pair them, they work as one. They
share one list of accounts, every box's problems show up on each Home,
and you can manage any box from any other. Panels in different places
find each other through a [relay](relay.md).

This page is under **Settings › Other panels**. At the top, once you
have another panel, are the [cards](fleet.md) showing how each one is
doing. Below them you pair panels and share accounts. It also lists
every [request](fleet.md#requests) between this panel and the others.
Home shows a line for each panel too.

## Pair two panels

**You need** an administrator account on both panels, and both on the
same network, or both joined to the same [relay](relay.md).

1. On the first panel, go to **Settings** › **Other panels** and press
   **Show a pairing code**. The code is ten characters long and works
   once, for ten minutes. Press it to copy it.
2. On the second panel, go to **Settings** › **Other panels**. Under
   **On this network, not paired**, find the first panel and press
   **Pair…**.
3. Type or paste the code, and press **Pair**.

You can also show the code by running `panelctl pair code` on the first
panel's console.

**Check that it works.** Each panel now lists the other with its name,
version and modules, and **answering now**. Its problems show up on your
Home too.

The two panels check each other's keys when they connect. Either panel
can unpair. To share one list of accounts between them, see [Sharing
accounts](#sharing-accounts).

## Seen through another panel

You also see panels that are paired with a panel you're paired with. And
so on, down the chain. Say the router is paired with the NAS, and the
NAS with the media box. Then the router sees the media box too.

It's listed under **Seen through another panel**, with which panel it's
seen through and how many panels away it is. Its problems show up on
Home. But that's all: you can't share accounts with it or manage it.

```diagram
caption: Seen through another panel: the NAS carries what the router asks of the media box
grid:
  router   nas
  .        media
router [panel]: Router
nas [panel]: NAS
media [panel]: Media box | paired with the NAS
router <-> nas: paired
nas <-> media: paired
router --> media: seen through the NAS
```

Sometimes the two can't reach each other. The media box might be
behind the router, for example. Then the panel in between passes the
questions along.

If you unpair any link in the chain, the panels beyond it disappear
within a minute. If one of them is also on your network, you can pair
with it directly (**Pair directly…**), so you can share accounts with it.

## Sharing accounts

Pairing alone only lets panels see each other. To share accounts, an
administrator on each side has to agree. One shows a code to share
accounts, and the other types it in under **Share accounts**.

Before anything is shared, the page lists every account that's
different on the two panels. You choose which version to keep. From then
on, accounts, roles, passwords, second factors and SSH keys are the same
on both. A change on one reaches the other within a second.

Either side can stop sharing. When it does, both panels keep every
account. A code from a second factor that was used on one panel can't be
used again on another. Wrong codes count on all panels together: five
wrong codes in total lock the account.

## Managing another panel

When a panel shares accounts with yours, you can pick it with the
switcher next to the logo. The whole page then becomes that panel's,
with its menu and its pages. An amber band at the top reminds you, with
**Back**. Your browser only talks to your own panel, which passes the
requests along. So you can even manage a panel that your browser can't
reach directly.

## Phones

Phones paired with a panel are listed under **Phones**. You'll see whose
phone it is, when it was paired, and when and where it was last seen.
If you revoke a phone, its sessions end right away.

## One update for all

Once one panel is running a new release and you've kept it, other panels
that share accounts with it download that release from it. They offer it
on Home and on Maintenance. You still decide when to press **Install**
and **Keep**.

## This panel

This shows the certificate's fingerprint. Compare it with what a phone
shows the first time it connects.
