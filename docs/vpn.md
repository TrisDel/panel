---
title: VPN
section: The network
order: 25
help: vpn
description: WireGuard tunnels, so a phone or a laptop elsewhere can reach home, or devices go out through a VPN provider.
---

The VPN module runs a WireGuard tunnel. Once it's set up, your phone or
laptop can reach your home network from anywhere, as if it were at
home. You switch it on and off on the [Modules](modules.md) page.

```diagram
caption: A device dials in, and is on your home network
grid:
  phone   router   home
phone [outside]: Your phone | away, in WireGuard
router [panel]: The router | UDP 51820 open
home: Your home network | the NAS, the printer
phone -> router: the tunnel
router <-> home: as if at home
group At home: router home
```

The page starts with how the tunnel is doing, for example: "The tunnel
is up: devices dial in on UDP 51820. 2 of 3 devices seen in the last few
minutes." Below that you'll find the devices, **Over the tunnel**, and
the settings.

## Reach home from your phone

Your phone or laptop dials in to panel, and can then reach everything
at home: the NAS, the printer, panel itself.

**You need**

- The **WireGuard** app on the phone or laptop (App Store, Google Play
  or wireguard.com).
- Your home's address on the internet. Your provider's box shows it, or
  visit a "what is my IP" site from home. If your provider changes it
  now and then, use a dynamic DNS name from your provider's box instead.
- If panel sits behind your provider's box: a port forward there, for
  **UDP 51820** to panel's address on that box. Is panel your router
  and connected straight to the modem? Then panel opens the port itself.

**Steps**

1. Go to **Modules**, open **VPN** and press **Enable**.
2. Open **VPN** and press **Set up a tunnel**. Leave **Send name
   lookups through this appliance** ticked, and press **Create it**.
   Press **Keep** on the band at the top.
3. Press **Add a device**. Give it a **Name**, like "Robin's iPhone".
4. Under **How this device reaches home**, type your home's address and
   the port, like `203.0.113.7:51820`. Press **Add it**.
5. On a phone: in the WireGuard app, press **+**, choose **Create from
   QR code**, and scan the code panel shows. On a laptop: copy the text
   into a file ending in `.conf`, and import that file in the WireGuard
   app.
6. Press **Done**. panel shows this only once. It doesn't keep the
   device's private key.

**Check that it works.** Switch the phone to mobile data, turn the
tunnel on in the WireGuard app, and open panel at its home address. On
the VPN page, the device's row says **active**.

**If it doesn't connect.** Check the port forward on your provider's
box, and that the address you typed in step 4 is still your home's. A
device that lost its configuration: open it, press **Remove this
device**, and add it again.

## Send devices over a VPN provider

Send some devices out through a VPN provider such as Mullvad or Proton,
for example a TV that should look as if it's in another country. Every
other device keeps using your own line. You can have up to eight
tunnels, each with its own devices.

**You need** a WireGuard configuration file from your VPN provider,
one for each country or server you want. On Mullvad's site, for
example, it's under **WireGuard configuration**.

**Steps**

1. Go to **Modules**, open **VPN** and press **Enable**.
2. Open **VPN**. Press **Import a configuration**, or **Add another
   tunnel…** if you already have one.
3. Drop the `.conf` file in, or press **Choose a file**. Then press
   **Apply it**.
4. Press **Rename** and call it something you'll recognize, like
   "Mullvad NL".
5. Open **Over the tunnel**, tick the devices that should use this
   tunnel, and press **Save**.
6. Repeat from step 2 for another country, and choose its devices.

A device uses one tunnel at a time. Ticking it for another moves it.
These changes apply straight away, without a countdown.

**Check that it works.** On a ticked device, open a "what is my IP"
site. It shows the VPN provider's country, not yours. A device's page
on [Network](network.md) also says which tunnel it goes out over.

## Devices that dial in

Each device's row shows when it was last seen and how much data it sent
and received.

Devices connect to a UDP port. On a router, panel opens that port to the
internet for you. If this machine sits behind another router, forward
that port to this machine on the other router.

## Dialing out instead

The tunnel can also work the other way round. Then this machine connects
out to a VPN somewhere else, using a configuration file you import. In
that case, no port needs to be open.

```diagram
caption: Dialing out: the devices you tick go through the tunnel, the rest through your own line
grid:
  ticked   router   vpn
  others   .        line
ticked: Devices you ticked | under Over the tunnel
others: The rest | every other device
router [panel]: The router | dials out
vpn [outside]: A VPN elsewhere | from your configuration
line [outside]: Your own line | as before
ticked -> router
others -> router
router -> vpn: the tunnel
router -> line
```

## Over the tunnel

When the tunnel dials out, you can tick devices here. Those devices use
the tunnel to reach the internet. Every other device uses your own line
as before.

Some tunnels only carry their own network and no internet. With those,
you can't send devices through the tunnel, because they would lose the
internet.

A tunnel takes slightly smaller packets than your own network. panel
tells each connection through it the size that fits when the connection
starts. So pages open right away the first time, without waiting for a
packet that was too big to be sent again.

## Managing panel over the tunnel

You can manage panel from the other end of a tunnel that dials out. For
example, from a laptop on your own VPN server while you're away. Open
panel at this end's address on the tunnel. Settings shows it, under
**Managing panel**.

This keeps working when devices go over the tunnel, also when it
carries everything (0.0.0.0/0). panel sends its answers back through the
tunnel a request came in on. A device on your network answers that way
too.

A tunnel you added after the first only does this while at least one
device goes over it.

## More than one tunnel

You can add more tunnels that dial out, up to eight in all. For example,
one VPN that comes out in the Netherlands and one in the US. Each
device picks which one it uses, or none.

```diagram
caption: Each device goes over its own tunnel, or none
grid:
  tv       router   nl
  laptop   .        us
  others   .        line
tv: The TV | over Mullvad NL
laptop: A laptop | over Proton US
others: The rest | no tunnel
router [panel]: The router | three ways out
nl [outside]: Mullvad NL | a tunnel
us [outside]: Proton US | another tunnel
line [outside]: Your own line | as before
tv -> router
laptop -> router
others -> router
router -> nl
router -> us
router -> line
```

Press **Add another tunnel** (or **Add a tunnel** once there are a few)
and import the configuration file from your VPN provider. The new
tunnel comes up, and nothing moves until you choose devices for it.

With more than one tunnel, the page starts with the list of tunnels.
Press one to see how it's doing, which devices go over it, and its
settings. **Rename** gives it a name you'll recognize, like the
provider or the country.

- **A device uses one tunnel at a time.** When you tick a device that
  already goes over another tunnel, the list says so, and saving moves
  it. The same goes for this appliance itself.
- **Only the first tunnel can be one devices dial in to.** The others
  dial out. They don't need a port opened.
- **The DNS line in a provider's file isn't used** for the extra
  tunnels. The devices you send over them keep asking panel for names.
- **Changes to the extra tunnels apply straight away**, without the
  countdown to keep them. They only move the devices you chose for
  them, so they can't cut you off.

A device's own page on Network shows which tunnel it goes out over.

## Settings

Here you can bring the tunnel up or down, and change its address. You'll
also see its public key, which is safe to share, and what it needs to
reach. You can delete the tunnel here too. Every change has to be
[kept](keeping-changes.md).

The tunnel's private keys never reach this page. After a restart, the
tunnel comes back up by itself, unless you took it down here.

## Switching it off

Switching the VPN off on the Modules page takes the tunnel down. panel
remembers whether it was up, so switching the VPN on again brings it
back the way it was. panel won't let you switch it off while you're
connected through the tunnel, because that would cut you off.
