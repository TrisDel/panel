---
title: Access points
section: The network
order: 24.5
help: ap
description: MikroTik access points: setting a new one up, Wi-Fi for guests, devices kept apart, their networks, the devices on them, and each network's name, password, channel and width.
---

The Access points module looks after MikroTik access points on your
network. It sets a new one up, and shows each access point, its Wi-Fi
networks, and the devices on them with their signal. It gives your
guests a Wi-Fi of their own, and keeps things like TVs and plugs apart
from your computers. You can change a network's name, password, channel
and width, or switch it on or off.
Everything else on the access point you still set up yourself, in its
own WebFig or WinBox.
The module is off until you switch it on on the [Modules](modules.md)
page.

The page starts with how things are, for example: "2 access points, 17
devices on them." Below that, each access point gets its own section.
It shows the access point's name, model, RouterOS version and address,
whether it's answering, its networks, and what's connected right now.
Home has an **Access points** card that turns red when one stops
answering.

## What it works with

- A MikroTik access point with **RouterOS 7.9 or newer**. panel talks to
  it through RouterOS's REST API.
- Out of the box, a MikroTik is set up as a **router**: its network port
  is its internet side, and its firewall keeps panel out. Its Quick Set
  has no bridge or access point mode to change that. So the easiest way
  in is a reset to **CAP mode** (below). For one you don't want to wipe,
  the Add drawer has a few commands to paste once.
- An address that doesn't change. A new access point set up from the
  page gets one kept for it on the [DHCP](dhcp.md) page.

panel can set up and change networks on the current Wi-Fi package
(`wifi`, which was called `wifiwave2` before RouterOS 7.13). If an
access point still uses the old `wireless` package, panel shows its
networks and devices, but can't change them.

## Add a new access point

**You need**

- panel as your router, handing out addresses (see [Make panel your
  router](modules.md#make-panel-your-router)).
- The Access points module: go to **Modules**, open **Access points**
  and press **Enable**.
- A MikroTik access point, like a wAP ax, and the password on its
  sticker.

**Steps**

1. Unplug the access point.
2. Hold its small reset button and plug it back in. On a wAP ax the
   button is under the bottom cover, next to where the power plugs in.
3. Keep holding while the light flashes. Let go when it **stays on**.
   It's now in CAP mode: it asks panel for an address and waits to be
   set up.
4. Connect it with a cable to a home port of panel.
5. Within a minute, the **Access points** page says **A new access
   point is plugged in**. Press **Set it up…**.
6. Type **the password on its sticker**. panel uses it once and doesn't
   keep it.
7. Check **its Wi-Fi**. By default it gets the same name and password
   as your other Wi-Fi, so phones move between them without asking.
8. Give it a name, such as Living room, and press **Set it up**.

panel shows each step as it goes, done or not. A step that fails says
why. **Set up again** can finish the job, because nothing done twice
breaks.

**Check that it works.** Within a minute the access point's row shows
its networks as on, and devices start joining it. A 5 GHz network on a
radar channel listens for radar first, for up to ten minutes, and its
row says so meanwhile.

**What panel does on it**, in order:

1. It logs in and makes its own account (see How panel gets in,
   below).
2. It ends CAP mode and gives the Wi-Fi back to the access point.
3. It sets the name and password (WPA2 and WPA3) on each radio and
   switches them on. 5 GHz may use at most 80 MHz.
4. It sets the country, the same as your Wi-Fi's. The country decides
   which channels it may use.
5. It names the access point.
6. It keeps the access point's address for it on the [DHCP](dhcp.md)
   page.

**Not now** hides the notice until that MikroTik has been unplugged for
a while and comes back.

## One you don't want to wipe

Join the access point's own Wi-Fi, open 192.168.88.1, click
**Terminal** and paste the commands from the Add drawer once. They put
its internet port into its bridge, have it ask panel for an address,
and switch off its own address, DHCP and firewall. Its own Wi-Fi drops
when the last line runs. That's expected. Then plug it into panel and
set it up as above.

An access point that's already set up as one and that panel can reach
can be added with its address and admin login, under **Add one by its
address and admin login**. That only makes panel's account: its Wi-Fi
stays as it is.

## How panel gets in

panel uses the admin login once, to set up its own access, and doesn't
keep it. That's the user `admin` and, on a new access point, the
password on its sticker:

```diagram
caption: Adding an access point: its admin login once, the panel's own account after
grid:
  you       panel     ap
you: You | its address and admin login
panel [panel]: This panel | keeps its own login, root's alone
ap [outside]: The access point | RouterOS 7.9 or newer
you -> panel: once
panel <-> ap: HTTPS, its certificate pinned
```

1. Out of the box, the access point's HTTPS service is off. In that
   case, panel connects over plain HTTP, makes a certificate on the
   access point (`panel-https-…`, signed by a small CA it makes there,
   `panel-ca-…`), and switches HTTPS on with it. Any earlier ones of
   panel's it removes afterwards, where the access point lets it. For this one step, the
   admin password crosses your home network unencrypted.
2. Over HTTPS, panel creates a user group called `panel`, with a user
   called `panel` in it. That user gets a long random password, and can
   only log in from this panel's address.
3. panel remembers the access point's certificate. From then on, it
   only talks to it over HTTPS, only if the certificate matches, and
   only as the `panel` user.

panel doesn't write the admin password down anywhere. It keeps its own
login in a file that only root on this machine can read. The module's
page never sees it.

The `panel` user can read and change settings, and can see passwords.
It needs to see the Wi-Fi passwords, so the page can show them and so a
change can be undone. It can't manage the access point's users, and it
can't restart it.

**Set up again** does the whole setup once more. Use it when an access
point was reset, or when its certificate or account changed. The page
tells you when the access point stops letting panel in. An access point
reset to CAP mode later says its networks are **waiting for a central
controller**. **Turn its Wi-Fi on** gives them back to it, as they are. **Forget**
deletes panel's login for it. The `panel` user and group stay on the
access point until you remove them there (System › Users).

## Your Wi-Fi

Once an access point answers, the page starts with **Your Wi-Fi**:
three sides of your home, with how many devices are on each now.

- **For the family**: your own Wi-Fi name, on the Home network.
- **For guests**: Wi-Fi for guests, with its own name and password.
  Guests get the internet, and nothing else. They can't see your
  computers, phones, cameras or the panel, and they can't see each
  other.
- **For things**: devices you sorted as *A thing*. They stay on your
  own Wi-Fi name, but the access point puts them on the
  [Isolated network](network.md#networks). There they reach the
  internet, and are kept apart from your computers and phones.

Each uses one of the router's networks, so switch
[Isolated and Guest](network.md#networks) on first, under **Network** ›
**The line**. Without them, the page says so.

**Turn on Wi-Fi for guests**

1. Switch on the Guest network first: go to **Network** › **The line**,
   and under **Networks**, switch on **Guest**. Press **Keep**.
2. Go to **Access points**. Under **Your Wi-Fi**, press **Turn it
   on…**.
3. Check the **Name** and **Password**. panel suggests your own name
   with "Guest" after it, and a password that's easy to read out. **New
   one** makes another.
4. Press **Save**. The Wi-Fi restarts for a few seconds.
5. Join the new network with your phone, then press **Keep** on the
   band at the top within three minutes.

**Share…** shows the QR code guests join with their phone's camera,
with the name and password. **Change…** changes it or switches it off.
The Household page and the panel app show it too, under **Wi-Fi for
guests**.

**Check that it works.** A phone on the guest Wi-Fi gets an address
starting with 192.168.80, and can't open panel.

**Devices kept apart.** On the [Network](network.md) page, sort a device
as *A thing* or *A visitor's*. The access points then put it on Isolated
or Guest by its hardware address. It keeps its Wi-Fi name, so you don't
join it again. It drops off for a few seconds and comes back on its own
side. Sort it as *Ours* to bring it back home. In the list of devices,
one that was moved says **Isolated** or **Guest** first.

This only works for devices on your access points' Wi-Fi. A device on a
cable, or on this machine's own Wi-Fi, stays where it is. A phone that
uses a different hardware address for each Wi-Fi (a "private address")
keeps the one it uses on yours, so sorting it still works.

**What panel sets on the access point.** It tags Isolated and Guest on
the access point's cable (VLANs 15 and 80), and turns on VLAN filtering
on its bridge. Home, and the address panel reaches the access point
on, stay untagged as before. Each radio gets a second network for
guests, and each moved device an entry in the Wi-Fi access list. Everything panel
adds is marked "panel" in its comment, and panel leaves the rest
alone. Turning VLAN filtering on is the one step that could cut panel
off from the access point. So before that, panel leaves a task on the
access point that turns it off again after a few minutes. Once panel
can read the access point again, it removes that task. If it can't,
the access point turns VLAN filtering off by itself. panel checks every
15 minutes that each access point still matches, so a new or reset one
catches up by itself.

**Priority on the Wi-Fi.** While [sharing the line](network.md) is on,
panel sets each Wi-Fi network's queues to follow the priority panel
gives devices (in RouterOS, `qos-classifier` becomes
`dscp-high-3-bits`). A High device's downloads then go first on the air
too. When sharing is switched off, panel puts back the networks it
changed, within 15 minutes. One you set yourself stays as you set it.
Changing it can restart the Wi-Fi for a few seconds.

```diagram
caption: One cable to the access point, three sides of your home
grid:
  router    ap        family
  .         .         guests
  .         .         things
router [panel]: Router | Home, Isolated, Guest
ap: Access point | one cable, tagged
family: Your Wi-Fi | family devices: Home
guests: Wi-Fi for guests | Guest
things: Your Wi-Fi, sorted as a thing | Isolated
router <-> ap: Home untagged, 15 and 80 tagged
ap <-> family
ap <-> guests
ap <-> things
```

## Changing a network

Each network is a row, with its name, band, whether it's really on,
its channel and width, and how many devices are on it. A network that's
on but not running says why: **starting: checking for weather radar**
(it ends by itself), **waiting for a central controller**, or the access
point's own reason. Click a row to open a drawer with **Name**,
**Password**, **Channel**, **Width** and **On**.

Changing a network drops everyone on it, so **Save** asks first. panel
makes the change on the access point right away. Then you have three
minutes to [keep it](keeping-changes.md), just like with panel's own
Wi-Fi. Join the network again, and press **Keep** on the band at the
top. If you don't keep it, panel puts the access point back the way it
was. That still happens if the broker restarts in the meantime.

- **Channel.** You can let the access point choose, or pick a channel
  in the network's band. On 5 GHz, channels 52 to 144 need the access
  point to listen for radar first. That can take up to ten minutes
  before the network comes up. Which channels are allowed depends on
  the access point's country. If it refuses a channel, panel tells you
  and changes nothing.
- **Width.** How wide the channel may be: 20 MHz, or up to 40, 80 or
  160 MHz (2.4 GHz: up to 40). Wider is faster. Narrower is steadier and
  leaves room for the neighbours. 80 MHz suits most homes, and a new
  access point gets at most 80 on 5 GHz.
- Some settings come from a profile that several networks on the access
  point share. panel changes those for this network only. The profile
  stays as it is. If you undo the change, the network goes back to the
  profile's setting.
- A second network on the same radio uses the same channel. Change the
  channel on the first network instead.
- Wi-Fi for guests shows up as a second network on each radio. Change
  it under **Your Wi-Fi**, not here.
- You can only make one change at a time, across all access points.

## The devices

This lists each device on an access point, with the network it's on,
how long it's been connected, and its signal in one word: strong, good,
fair or weak. A line under each says how it's connected:

- the band and its Wi-Fi generation, for example "5 GHz Wi-Fi 6"
- the channel it's on and how wide that channel is now
- the link rate each way, as the access point reports it: down is what
  the device receives, up what it sends. A speed test gets roughly half
  to two thirds of the link rate
- the width and number of streams it's connected with, where the rate
  makes that clear. When that's narrower than the channel, the line is
  amber: the device can't do more, or something in the room holds it
  back.

An idle device often shows a very low rate, such as 1 or 6 Mbit/s. That's
normal: it speeds up as soon as it has something to send. If panel is your router, devices are named from the
addresses panel gave them. The [Network](network.md) page's device list
also shows which access point each device is on, and its signal.
