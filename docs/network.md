---
title: Network
section: The network
order: 20
help: net
description: What every device is doing, the devices, sharing the line, and what's open.
---

The Network page opens on **What's happening**. It shows what each
device is doing on the internet right now, in plain words: "Living room
TV · Watching Netflix · ↓ 5.8 Mb/s". Anything panel doesn't recognise
comes first, in amber. The other tabs are **Devices**, **The line** and
**Open to the network**.

## What's happening

Each row is one device doing one thing. If you'd rather see every
single connection, press **Every connection**. You then get one row per
connection, with where it's from, where it's going, what it probably
is, how fast it's going and when it started. The search box works in
both views.

Click a row to see more. You'll see what panel thinks the device is
doing and why it thinks so. You'll also see both ends of the
connection, who owns the server on the other end (for example
"Datacamp, the Netherlands"), and how much data went back and forth.
Know what it is, or want your own name for it? Type a name, choose
what it is (**A game**, **Video**, **Music**, **Calls**, **Social**,
**Banking or shopping** or **Something else**) and press **Yes, call it
this**. panel then shows your name instead, wherever that server turns
up, on every device, in the group you chose. Call eu1.rustoria.uk
"Rustoria", a game, and it shows as "Playing Rustoria" under **Games**.
**For all of rustoria.uk** is ticked by default, so the name covers
every server of that site. Untick it to name only the one.

Some groups are worth a look:

- **Reporting to the maker**: a device telling its maker how it's
  used. Think of Windows' diagnostic data, Plex reporting what was
  played, or a smart TV recognising what's on screen and reporting it
  for advertising (Samsung and LG do this, called ACR).
- **Ads and tracking**: advertising and tracking networks. With ad
  blocking on, most never get through.
- **Smart home**: plugs, bulbs, cameras and doorbells talking to their
  maker's cloud.
- **Background**: what devices and apps do by themselves. Think of a
  phone talking to its maker's cloud, push messages, or a certificate
  check.
- **Banking and shopping**: banks, shops and payment services.
- **Around panel's DNS**, in amber: a device asking a public DNS
  service (Quad9, Google, Cloudflare, AdGuard, OpenDNS) directly. Its
  lookups skip panel's ad blocking. Better: set that device to use
  panel for DNS.

Where panel knows the service, the panel on the right says what it is,
and what stops if you block it. For example, blocking Plex's play
reports keeps Plex playing, but "watched" marks stop syncing between
your devices.

E-mail has its own group, named after the provider. For example,
Google's mail servers show up as **Gmail** ("Reading e-mail (Gmail)").
Microsoft's show up as **Outlook** and Apple's as **iCloud Mail**. Any
other provider is shown by its own name.

You only see traffic that crosses the edge of your home. That means a
device going out to the internet, something coming in through a port
forward, and panel's own traffic.

Devices on the [VPN](vpn.md) show up under **VPN**, with the name you
gave them there. When you open panel from away, you'll see "Using the
panel, over the VPN". When you use the NAS that way, you'll see "Using
the shares on …". Anything a VPN device does on the internet through
your home is listed like any other device's traffic. The VPN tunnel
itself shows up too, as "Connected to the VPN, from outside".

Where do the names come from? When a device looks up a name, your
router's DNS answers it, and panel remembers that answer for a day, also
across a restart or an update. Only the Network module can read that
list, and panel forgets each name a day after it was last looked up. Who
owns an address comes from a public list of every network on the
internet. panel downloads that list once a week.

Which service a name belongs to comes first from panel's own table. For
a name that isn't in it, panel looks in the open domain list,
[domain-list-community](https://github.com/v2fly/domain-list-community)
by V2Fly (MIT licence). It names thousands of services, trackers and
phone makers' clouds. panel carries a copy, which comes with each panel
release. The panel on the right says "in the open domain list" for a
name it found there.

## Blocking one device from one thing

You can stop one device from reaching one thing. Open the connection
and press **Block it for**. The device then can't reach that server
until someone lets it through again. You can do that in the same place,
or on the [Firewall](firewall.md) page, which lists every block.

If the server has a name, panel blocks the name, not just the address.
So if the server moves to a new address, it's still blocked.

## Devices

This tab has one row per device, busiest first. Each row shows how
much the device is using right now, its last hour, and how many
connections it has open.

A device counts as online while it answers. When one has been quiet for
a minute, panel asks it, at most every two minutes, whether it's still
there. A phone that has left with you stops answering, and it's shown
as asleep within a few minutes.

### Data use per month

The last column, **This month**, is how much each device downloaded and
uploaded this calendar month. To see the heaviest users first, pick
**Most data this month first** next to the search box. Open a device to
see this month split into down and up, and its last twelve months as
bars.

Only traffic through the router counts. Copying files from a PC to the
NAS at home doesn't. Everything behind a second router counts as that
router. panel starts counting when it's updated to 1.206.0, and keeps
13 months. Amounts are in GB as your provider counts them (1 GB is
1,000 MB).

### Finding a device

Looking for one device? Type in the search box above the list. You can
search by name, by IP address, or by hardware (MAC) address, written
with colons, dashes or nothing in between. Part of one is enough, like
"50.23" or "aa02". The search also finds devices that are asleep, and
shows the address each one last had and when panel last saw it.

If the device is on Wi-Fi, the row says which Wi-Fi. That's either an
[access point](access-points.md) or panel's own [Wi-Fi](wifi.md). You'll
also see the network name, the band and how good the signal is. A weak
signal shows in amber. For example: "on Hallway · “Home-5” 5 GHz · good
signal". Devices on a cable don't show this. Neither do devices on an
access point that panel doesn't manage.

Click a device to open it. You'll see its addresses, its hardware (MAC)
address, what it probably is, which Wi-Fi it's on and for how long, and
its last hour in detail. You can also change a few things there:

- **Name and kind.** Give it a name and say what it is, like "Anna's
  iPhone" (a phone) or "Kitchen plug" (a smart plug). panel then uses
  that name everywhere. Clear both fields to go back to the device's
  own name.
- **Belongs to.** Say whose device it is. This is what the
  [household](household.md) page uses.
- **Internet.** Pause the device's internet.
- **Ads and trackers.** Press **Don't block ads for this device** if
  it breaks when they're blocked. See [DNS](dns.md#one-device-without-blocking).
- **Priority.** Set it to High, Normal or Low, or press **Boost for 2
  hours**.

### Devices that are away

Under the devices online, **Seen this week** lists the ones that were
here in the last seven days but aren't now, most recent first. Each
row says when panel last saw it, like "yesterday 21:40", and the
address it had. It starts folded. Click it to open, and your browser
remembers that. The line at the top of the card counts both: "19
online · 7 seen this week". To find a device that's been away longer,
search for it.

Click a device that's away to see when it was last and first seen, its
last address and its hardware address. You can still name it, say whose
it is and where it belongs, and pause or block it. That takes effect
when it's back.

**Forget a device** that's gone for good, like one that was sold or
broken, or a visitor's that won't be back:

1. Click it under **Seen this week**, or find it with the search box.
2. Press **Forget** and the device's name, at the bottom.
3. Press **Forget it**.

panel forgets its name, whose it is, where it belongs, its rules, its
pause and its reserved address. Its data use stays in the totals. If
it ever comes back, it shows up as New. You can only forget a device
that has been away for a few minutes, and only if you may give devices
to people.

### Which device is which

Got five phones that all call themselves "iPhone"? Press **Find a
device…** at the top of the Devices card. How it works depends on the
device:

- **A phone, tablet or computer.** panel shows a QR code. Make sure the
  device is on your home Wi-Fi, scan the code with its camera, and open
  the link. The device's screen says "Found", and panel asks you what to
  call it and whose it is. The code works once, for ten minutes. Its
  link is plain HTTP, so the device doesn't need to trust panel's
  certificate. Nothing is sent to the device.
- **A plug, light, camera or anything without a screen.** Press the
  button, then switch the device off, wait ten seconds, and switch it
  back on. When it comes back, it asks panel for an address, and panel
  shows it to you: "One device asked. Is this it?" This only works if
  panel is the router that hands out addresses.

Only administrators (whoever may give devices to people) can name and
find devices. Everyone can see the names.

**What a device probably is**, like "Android phone or tablet · Samsung",
is panel's guess. It's based on what the device said when it asked for
an address, and on who made its network card. panel never sends
anything to the device to find out. Many phones use a different private
address on each network, and those addresses don't say who made the
phone.

## Ports

**The line** starts with your machine's ports: each wired port, each
USB network card and the Wi-Fi. For each one you see what kind it is,
whether a cable is plugged in, how fast the link is, and what the port
does:

- **Home network.** Your devices connect here. panel gives them
  addresses.
- **Internet.** This port connects to your provider's box. There is
  exactly one.
- **Not used.**

To change them, press **Change…** and choose a role for each port.
Added a USB network card? Set it to **Home network** next to the port
you already had. Your home network then uses both ports.

**Several home ports are one network.** panel joins them in a bridge
called `br-lan`. A bridge works like a small switch inside the machine.
A phone on the Wi-Fi and a PC on the USB port get addresses from the
same pool, and they can see each other. The home network's address,
DHCP, DNS, the firewall rules and the Isolated and Guest networks all
move to the bridge, so nothing else needs changing. If you go back to
one port, the bridge goes away and that port gets the address again.

```diagram
caption: Two home ports joined as one network
grid:
  internet  router  wifi
  .         .       pc
internet [outside]: The internet | your provider's box
router [panel]: This machine | eth0 internet, br-lan home
wifi: Wi-Fi | wlan0, panel's access point
pc: A PC | on the USB card, eth1
internet <-> router: eth0
router <-> wifi: br-lan
router <-> pc: br-lan
```

**Wi-Fi** can be part of the home network only while it runs as panel's
own access point. Set that up on the Wi-Fi page first. Wi-Fi that
connects to another network can't be bridged, and panel doesn't use
Wi-Fi for the internet connection.

**Moving the internet to another port** works the same way. Choose
**Internet** on the new port, then move the cable from your provider's
box to it. The old internet port can then become a home port.

**Applying a change** drops the home network for a few seconds while the
address moves. Wi-Fi devices join again by themselves and keep their
addresses. Like a firewall change, you have to
[keep it](keeping-changes.md) in the band at the top. If you don't,
everything goes back by itself: the ports, the interfaces file, the
Wi-Fi, DHCP and the firewall. To stop you cutting yourself off, panel
won't take away the port you're connected through, and won't move the
internet off it either. Make the change from a device on the home
network.

**A USB card that's unplugged** stays listed as "Not plugged in". When
you plug it back in, it joins the home network again by itself. It's
remembered by its name, such as `eth1`. If you plug in a different
card, it may get the same name and take the old card's place.

You can change the ports only while panel is the router, and only if
you're allowed to change the firewall. The bridge and its ports are
changed here only. The interfaces list further down doesn't change
them.

## Networks

Besides your normal home network, panel can run two extra networks.
You'll find them on **The line**. Each one is a separate network that
travels over the same cable as your home network, as a VLAN.

| | Isolated | Guest |
|---|---|---|
| Addresses | 192.168.15.x, tag 15 | 192.168.80.x, tag 80 |
| Can it use the internet? | yes | yes |
| Can it reach your home devices? | no: it can't reach them, see them or look up their names | no |
| Can your home reach it? | yes, one way: for casting and control | no |
| What it can use on the router | getting an address and looking up names | getting an address and looking up names |

**Isolated** is for TVs, plugs, cameras and consoles. They can use the
internet, but they can't scan your home, see your devices' hardware
addresses or look up their names. They get names from a separate
resolver that knows nothing about your home. Ads and trackers are
blocked there too, with the same lists. **Guest** is for visitors. For
now, both networks are IPv4 only.

Turning a network on or off is a firewall change. You have to
[keep it](keeping-changes.md) using the band at the top of the page. If
you don't, it switches back by itself. You can only do this while this
machine is your router, and only if you're allowed to change the
firewall.

How does a device join one of these networks? On a MikroTik
[access point](access-points.md#your-wi-fi) that panel looks after,
guests join **Wi-Fi for guests**, and devices you sort as *A thing* or
*A visitor's* are moved to Isolated or Guest, under your own Wi-Fi
name. On a cable, use a switch port that's tagged for the network: tag
15 for Isolated, tag 80 for Guest. The switch connects to panel's home
network port with one cable.

```diagram
caption: Three networks on one cable: Home untagged, Isolated and Guest tagged
grid:
  internet  router    switch
  .         .         devices
internet [outside]: The internet | your provider
router [panel]: Router | Home, Isolated, Guest
switch: A switch | each port one network
devices: Devices | the PC on Home, the PS5 on Isolated
internet <-> router
router <-> switch: one cable, three networks
switch <-> devices
```

**Devices on these networks** show up in the Devices list along with
your home devices. They're named after what they said when they asked
for an address. You can name and find them like any other device.

**Casting.** Your phone at home can still find the TV on Isolated.
Here's how. When your phone looks for TVs, panel asks the same question
on the Isolated network, but leaves out who's asking and anything about
your home. It then passes the TV's answer back to your phone. Questions
from the Isolated side never reach your home, so a device there never
finds out what's on your home network. panel doesn't announce itself on
either network.

**Exceptions.** Sometimes an isolated device needs to reach one thing
at home, like a smart-home hub that talks to your NAS. Open the isolated
device, go to **May reach at home**, and pick the home device. This
works by address, so give that home device a fixed address on the DHCP
page first. Only people who may change the firewall can do this. It
takes effect right away.

**New devices.** Nothing new is trusted until you say so. Each new
device panel finds shows up grey, with **New** next to its name. It
also appears above the list, under *needs a look*, with what it
probably is and a suggested place for it:

| If you choose | It goes |
|---|---|
| Ours | Trusted, on your home network |
| A thing | The Isolated network |
| A visitor's | The Guest network |
| Blocked | No internet |

Pick a place for each one, then press **Sort these** to sort them all
at once. That's handy on a new panel, when everything is new. To sort
one device, open it and use **Where it belongs**.

Some devices get sorted for you. If you give a device to a person, it
counts as yours. If a device joins Guest, it counts as a visitor's. A
device that nobody sorts for a week becomes *Unsorted*. It's still not
trusted, but it stops asking for attention. While a device is waiting,
Home shows a *New devices* card.

Blocked takes effect right away. Isolated and Guest take effect on
the Wi-Fi of your [access points](access-points.md#your-wi-fi): the
device drops off for a few seconds and comes back on its network. On a
cable, or without an access point that panel looks after, panel
remembers your choice. Only people who may give devices to people can
sort them.

**Never the internet.** Open any device, on any network, and you can
switch its internet off for good. That's useful for a camera or a plug
you don't want calling home. It stays off until you turn it back on.
At home, the device keeps working as before. Only people who may pause
devices can do this.

## Sharing the line

As a router, panel shares your internet fairly. A device can use the
whole line while nobody else needs it. As soon as others want some
too, everyone gets an equal share. It's shared per device first, then
per connection. So a download that opens fifty connections doesn't
crowd out a phone with just one.

To do that, panel needs to know how fast your line is. Press **Measure
the line** and panel tests downloading and uploading for ten seconds
each, using Cloudflare's speed test. You can also type the speeds in
yourself. panel then keeps traffic to 90% of those speeds. That way any
queue builds up in panel, where it's shared fairly, and not in your
modem.

You can also give a device a priority. **High** goes first, but never
takes more than half the line. **Low** gets whatever's left, and always
at least a little.

Priority also counts on the Wi-Fi of your MikroTik [access
points](access-points.md): a High device's downloads go in the Wi-Fi's
video queue, and a Low device's in its background queue. Everyone else
shares the normal one. What a website or your provider marked on its
own traffic doesn't count, at home or on the Wi-Fi. This works with
**Share uploads only** too.

### Does this box keep up?

Sharing a fast line takes work, and a small box might not manage it.
So after **Measure the line** measures your line, panel switches sharing
on and measures again. The card then shows what the line reached with
sharing on, under **With sharing on**, and how busy the busiest
processor core was.

- If both directions come close to the speeds panel shares out, the
  card says this box keeps up.
- If uploads keep up but downloads don't, the card suggests **Share
  uploads only**. Downloads then run at the line's full speed and
  aren't shared out. Uploads still are, and priority still counts for
  them. Uploads are where a full queue hurts calls and games most. You
  can press **Share downloads too** to go back.
- If uploads don't keep up either, the card suggests switching sharing
  off.

For example, a NanoPi R5S on a 900 Mb/s line reaches about 750 Mb/s
with sharing on. That's close enough.

panel also spreads the network ports' work over all the processor's
cores, so one core doesn't do all of it. It does this at every start.

## Open to the network

This shows what this machine accepts from each side, based on the
firewall rules that are active right now:

```
The LAN (eth1)       panel 443, 80, SSH 22, DHCP 67, DNS 53, ping
The internet (eth0)  ping
```

Port 80 just sends your browser on to panel's normal port.

## On a machine that is not a router

panel still lists the connections for the network it's on, by address.
There are no devices to pause, and no line to share.
