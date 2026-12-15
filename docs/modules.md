---
title: Modules
section: This machine
order: 43
help: modules
description: Choosing what the machine does, and installing what each part needs.
---

A module is one job the machine does. The Modules page lists them in the
same groups as the menu: Network, Storage, Self-hosted and This machine.
At the top, a line says how many are on and if anything needs a look.

Each row says whether the module is **On**, **Off**, **Not installed**
or **Always on**, and what it needs. Click a row to open it. You'll find
**Enable**, **Disable**, **Install** and **Remove** there.

## The modules

| Module | What it does |
|---|---|
| Router | Addresses and names for your home network, and sharing the internet |
| Firewall | What may come in, go out and pass through |
| Wi-Fi | Turns the machine's radio into an access point |
| Access points | MikroTik access points on your network |
| VPN | A WireGuard tunnel |
| NAS | Disks and shared folders |
| Self-hosted | Apps in containers |
| Network, Status | Always on |

The Router needs the Firewall. So switching the Router on switches the
Firewall on too.

## Switching one on

Some modules need Debian packages that aren't installed yet. For those,
you'll see **Install and enable**. That starts a job that downloads what
it needs from the internet, and you can follow its steps in the row.
Only one job runs at a time. If a job fails, panel tells you which step
failed and offers **Retry**.

Sometimes an update of panel adds a package to a module you already
use. panel then installs that package after you've kept the update.

## Make panel your router

panel takes over from the router your provider gave you: it hands out
addresses, answers names, blocks ads and runs the firewall. Your
provider's box stays in place for the internet connection.

**You need**

- A machine with two network ports, such as the NanoPi R5S. One port
  goes to the internet, the other to your home network.
- A computer with a cable. Your connection drops once, while the cables
  move.

**Steps**

1. Plug a cable from your provider's box into panel's internet port
   (**WAN** on the NanoPi R5S). panel gets an address from your
   provider's box.
2. On a computer on your provider's network, open panel at that address
   and sign in.
3. Go to **Modules**, open **Router** and press **Enable**.
4. Choose the port for your home network. panel suggests one with a
   cable in it (**LAN1** on the NanoPi R5S).
5. Leave the address at `192.168.50.1`, or type another. Your home
   network becomes the 192.168.50.x addresses.
6. Press **Enable Router**, then **Keep** on the band at the top.
7. Plug your switch, access point or computer into the home port. Each
   device gets a new address, starting with 192.168.50.
8. Open panel at `https://192.168.50.1` from your home network.
9. On the **Router** row, panel asks whether it should stay reachable
   from the internet side. Press **Close it**, then **Keep**.
10. Switch off the Wi-Fi on your provider's box, so every device joins
    your home network behind panel.

**Check that it works.** Home says the internet is fine, and the
[Network](network.md) page lists your devices with 192.168.50.x
addresses.

**If it goes wrong.** If you don't press **Keep**, panel puts everything
back by itself. See [Keeping changes](keeping-changes.md).

## Switching the router off

panel asks what should happen to the home port. It can keep its
address, or get one from your other router (by DHCP). The router's
firewall is put away, and the machine stops passing traffic between
networks. You keep this change like any other.

If you switch the router on again later, your router rules come back
exactly as they were.

## Choose what this machine is for…

At the bottom of the page is the question a new machine asks after its
first sign-in. Use it to choose again.
