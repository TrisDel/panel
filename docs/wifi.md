---
title: Wi-Fi
section: The network
order: 24
help: wifi
description: The machine's own wireless network, and the code to join it.
---

The Wi-Fi module turns the machine's radio into an access point. That
works with a Raspberry Pi 4's radio, or any other radio that can do it.
It's off until you switch it on on the [Modules](modules.md) page, which
also installs what it needs.

The page starts with how your Wi-Fi is doing, for example: "“Thuis” is
on, 5 GHz. 4 devices are on it." Below that you'll find the card to join
it, the devices that are on it with how good their signal is, and the
settings.

## Joining it

The card shows the Wi-Fi name and the password (press **Show** to see
it). It also has a QR code. Point a phone's camera at it, and the phone
joins. The [household](household.md) page has the same card, so
everyone at home can use it.

## Settings

You can change the **Name**, **Password**, **Band** and **Country**.
Click any of them to open a drawer with all four.

Changing the Wi-Fi drops everyone who's on it. So **Save** asks you
first. Then you have three minutes to [keep the
change](keeping-changes.md) while everyone reconnects. If the Wi-Fi
doesn't come back up, panel puts the old settings back right away.

- It uses WPA2 with a password.
- It uses one band at a time, 2.4 or 5 GHz. panel only picks channels
  that are allowed in your country, and avoids the ones radar may need.

## With the router

If this machine is also your router, the Wi-Fi can be your home
network, or part of it. When you switch the router on, you can pick the
Wi-Fi as your home network. It then gets the home network's address,
just like a cable would.
