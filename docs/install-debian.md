---
title: Installing on Debian
section: Start
order: 6
description: On a Debian 12 or 13 machine you already run, from the release tarball.
---

panel installs onto Debian 12 (bookworm) or 13 (trixie), on amd64, from
its release tarball. It takes over the machine's network setup. So use a
machine that doesn't do anything else, or one you can still reach from a
console if the network goes wrong.

## The packages it uses

```sh
apt install dnsmasq nftables iproute2 ifupdown wireguard-tools openresolv \
            dhcpcd-base ca-certificates logrotate openssh-server ieee-data sudo
```

`ieee-data` lets the [Network](network.md) page show who made each
device. These are useful too: `iputils-ping`, `dnsutils`, and
`firmware-realtek` (from `non-free-firmware`). That last one is for the
Realtek network cards that many small PCs have.

## Making room for it

panel manages the network ports itself. Once the machine is a router, it
also runs DNS. So switch off what Debian uses for those:

```sh
systemctl disable --now systemd-resolved dnsmasq 2>/dev/null
rm -f /etc/resolv.conf && : > /etc/resolv.conf
systemctl disable --now systemd-networkd.socket systemd-networkd 2>/dev/null
systemctl mask systemd-networkd systemd-networkd.socket
```

Before you restart, make sure `/etc/network/interfaces` brings each port
up. After installing (below), `panelctl ifaces up` does that for you. It
adds every wired port that isn't listed yet, set to get its address by
DHCP.

## Install

Download `panel-<version>-linux-amd64.tar.gz` from the [download
page](../download/index.md), and check it against its `.sha256` file.
Then, as root:

```sh
tar xzf panel-<version>-linux-amd64.tar.gz
./panel-<version>/install.sh
panelctl -f /etc/panel/panel.conf user add admin -roles admin
systemctl enable --now panel
```

On Debian there's no default account. The third line creates yours.
Then open `https://<the machine's address>` and sign in.

panel uses its own certificate. On your first visit, compare its
fingerprint with what your browser shows:

```sh
grep -A1 fingerprint /var/log/panel/panel.log
```

## Updating

Upload the next release on the About page. You get there by clicking the
version at the top of any page. You'll have to keep the update. If the
new version doesn't start, panel goes back to the old one by itself. See
[Updates](maintenance.md#updates).

You can also run `install.sh` again over the top. It replaces the
programs and the pages. It doesn't touch `/etc/panel/panel.conf`, the
database or your settings. If there's a new default `panel.conf`, it's
saved next to yours as `panel.conf.new`.
