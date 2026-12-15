# panel

panel runs a small machine at home. It can be your router, a NAS for your
files, a home for apps you run yourself, or all of those on one box. You
manage it from a web page that tells you what's going on in plain words.
If a change could cut you off, panel waits for you to confirm it. If you
don't, it undoes the change by itself.

It runs on Debian 12 or 13, on a Raspberry Pi 4, a NanoPi R5S, an ordinary
x86 PC or a virtual machine.

## What it does

- **Router.** Addresses and names for your network, a firewall, port
  forwards and a fair share of the line for every device.
- **Wi-Fi.** Its own Wi-Fi, or MikroTik access points it sets up for you,
  with a guest network and an isolated one for smart devices.
- **Household.** A page for everyone at home. Pause a device, set
  bedtimes and allowances, see who is home.
- **VPN.** WireGuard to get home from outside, and tunnels out for the
  devices you choose.
- **NAS and apps.** Shared folders, backups, and apps such as Jellyfin and
  Syncthing in containers.
- **Several boxes.** Pair panels, share accounts and manage one from
  another.

Every part runs as its own small program with only the rights it needs.
A broker makes the changes to the system, and only the ones it is asked
for.

## Installing

The manual is in [docs/](docs/index.md). Start with
[Getting started](docs/getting-started.md), then the install guide for
your machine:

- [Raspberry Pi 4](docs/install-raspberry-pi.md)
- [NanoPi R5S](docs/install-nanopi-r5s.md)
- [An x86 PC from a USB stick](docs/install-pc.md)
- [A Debian machine you already have](docs/install-debian.md)
- [A virtual machine](docs/install-vm.md)

## Building

On Debian or Ubuntu, amd64:

```sh
apt install golang-go gcc iproute2 nftables dnsmasq-base nodejs python3
make          # every program, into bin/
make test     # the Go tests and the checks on the web pages
make smoke    # starts the whole thing and probes it, needs root
```

`make test` leaves the machine as it was. The tests that need the kernel's
firewall run in a network namespace of their own.

`scripts/release.sh` builds a release with its own `install.sh`. The man
pages are in [man/](man/). What changed in each version is in
[CHANGELOG.md](CHANGELOG.md).

## Licence

MIT. See [LICENSE](LICENSE). The IBM Plex and Quicksand fonts are under
the SIL Open Font License, which is next to them.
