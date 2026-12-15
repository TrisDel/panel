---
title: Maintenance
section: This machine
order: 44
help: maint, about
description: Keeping it up to date, reaching it from outside, backups, and restarting.
---

Maintenance starts with a sentence about what needs doing, and whether
panel can be reached from outside. Below that are rows in four groups:
**Keeping it up to date**, **Reaching it from outside**, **Backups** and
**The machine**. Click a row to open it.

## Updates

**This panel.** Upload a release here. That's the
`panel-<version>-linux-<arch>.tar.gz` file from the [download
page](../download/index.md). panel checks it, installs it next to the
version that's running, and restarts into it. Then you
[keep it](keeping-changes.md#an-update-of-panel). If the machine starts
a second time and you haven't kept it, panel goes back to the previous
version.

The About page does the same. You get there by clicking the version at
the top of any page.

Other panels that share accounts with yours pick up a new release from
yours, once yours runs it and you've kept it. They then offer it. You
still decide when to press **Install** and **Keep**.

### New versions by themselves

Once a day, each panel checks the download site for a newer version. If
there is one, panel downloads it and checks it. Then it tells you, on
Home and here, that it's ready to install. You still decide when to
press **Install** and **Keep**, just like with a release you upload.

```diagram
caption: A new version: checked, installed beside, and kept only when you say so
grid:
  site    check    run      kept
  .       .        back     .
site [outside]: The download site | a signed list
check [panel]: Checked | against panel's key
run [panel]: Installed beside | restarted into it
kept: Kept | you pressed Keep
back: The previous version | not kept, or no start
site -> check: once a day
check -> run: Install
run -> kept: Keep
run -> back
```

panel only trusts what was signed with the key we sign panel's
releases with. If a list of versions or a release isn't exactly what was
signed, panel refuses it, and shows you why here.

**Each day** switches the daily check on or off. **Check now** checks
right away, even when the daily check is off. It also downloads a
version again if you cleared it before. **Last looked** says when panel
last checked, and what it found.

## Debian's updates

Every night, at some minute between 02:00 and 05:00, the machine
installs Debian's own updates. Those are security fixes and small
updates for what's already installed, never a new major version of
anything. Your settings stay as they are, and anything an update fixed
gets restarted.

**panel never restarts the machine by itself.** Some updates need a
restart, like a new kernel. Then Home and this row tell you. You press
**Restart** twice to do it. The page follows the machine through its
restart, and reloads when the machine is back.

**Install now** runs the updates right away. Use the switch to turn the
nightly updates off.

## Its name

You can give panel a name in your own domain at Cloudflare, like
`home.example.com`. It then gets a certificate from Let's Encrypt, so
browsers trust it without a warning. You'll need the name, an email
address (optional), and a Cloudflare API token that's allowed to edit
that domain's DNS. panel tries the token before saving it, and never
shows it again. No port needs to be opened for this. The certificate
renews by itself.

On a router, that name works at home too: the router answers it with its
own address.

## Relay

This connects panel to a [relay](relay.md). That way, panels in
different places can reach each other. If you also switch on **From
outside**, you can open this panel by its name from a browser anywhere.
Give panel its name first, then type the relay's join code here.

**Kept out** lists the addresses the relay blocked, after repeated
failed sign-ins or after probing for pages panel doesn't have. Press
**Let it through** to unblock one.

## Backups

### Take a backup

Do this before big changes, and now and then anyway.

1. Go to **Maintenance** and click **Take a backup**.
2. Type a passphrase you won't lose, and keep it in your password
   manager. **It can't be recovered**, and without it the backup is
   useless.
3. Press **Download a backup**.
4. Keep the file somewhere other than this machine, like your computer
   or a cloud folder.

To have one made every night, pair a NAS (see [Backups to the
NAS](fleet.md#backups-to-the-nas)).

### What's in it

**Take a backup** saves an encrypted file with:

- the settings, the accounts, and which modules are on
- the VPN, with its devices and keys, and the devices you send over a
  tunnel that dials out
- the firewall, DHCP and DNS, with fixed addresses and block lists
- your household: device names and kinds, people and their devices,
  pause schedules and internet time
- the Isolated and Guest networks, and what Isolated devices may reach
- sharing the line and device priorities
- devices that are paused, have no internet, have websites blocked, or
  skip ad blocking

You have to choose a passphrase. **It can't be recovered**, so keep it
somewhere safe. A backup doesn't hold what panel saw happen, like
traffic and activity, or each account's own view settings.

**Restore** first shows you what it would change. It saves a copy of
how things are now, and asks for a restart. Any modules that were on in
the backup get switched on, and installed from the internet if they
need packages. Then the restore waits to be kept, with **Keep** and
**Undo**. **Undo** puts everything back, the household too.

### Moving to new hardware

A backup moves panel to another machine, like from a NanoPi R5S to a
mini PC.

1. On the old machine, install the latest version, then press **Take a
   backup**.
2. Install panel on the new machine. Don't switch Router on yet. Plug
   one of its ports into your network as it is now, so it doesn't hand
   out addresses next to your old router.
3. On the new machine, press **Restore** and choose the backup. Its
   ports probably have other names, so panel asks which one is the LAN.
   If your settings name the internet port, it asks for that one too.
   **Whichever one has the internet** is usually right. To see which
   name is which port, plug a cable into one port and look at
   **Interfaces** on the **Network** page (in Settings until Router is
   on). A port with no cable says **no carrier**.
4. Restart, then move the cables: the modem to the internet port, your
   switch to the LAN port. Check that devices get addresses and the
   internet works, then press **Keep**.

5. If panel has a name of its own (**Its name**) or uses a relay, move
   those last. On the old machine, press **Leave the relay** under
   **Relay**, then **Remove the name** under **Its name**. On the new
   one, give it the same name with your Cloudflare token, and join the
   relay with a new join code (`panel-relay code` on the relay). Then
   switch **From outside** on again. The relay only lets one panel
   have a name. If the old machine can't leave anymore, run
   `panel-relay remove <name>` on the relay instead.

The VPN moves with the backup, keys and all, so devices that dial in
keep their configuration. They still have to reach your home. If your
provider gives the new machine a different address, devices that dial
in to an address rather than a name need the new one. If panel sits
behind another router, forward the VPN's port to the new machine there.

Keep the old machine as it is for a while. Moving the cables back
undoes the move. Devices without a fixed address may get a different
one. If you've paired panels with the old machine, pair them with the
new one again. And run **Measure the line** on the new machine: how
well it shares a fast line depends on its processor.

A paired NAS can keep a backup every night (see
[Your panels at a glance](fleet.md#backups-to-the-nas)). If you've set that up, **To a
NAS** under Backups shows where the backups go and when the last one
arrived. It turns amber when the last one didn't arrive. Click it to
open Other panels. When you restore, you'll find those backups under **From a
NAS**, so you can use one of them instead of a file.

## Restart

Restarts panel. Press it twice to restart the whole machine.
