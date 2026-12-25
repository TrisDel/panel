<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="design/brand/panel-logo-white.svg">
    <img src="design/brand/panel-logo-ink.svg" alt="panel" height="64">
  </picture>
</p>

<h3 align="center">A home network that just works.</h3>

<p align="center">
  Router, Wi-Fi, NAS and your own apps on one small box at home.<br>
  Managed from a web page that tells you what's going on in plain words.
</p>

<p align="center">
  <a href="https://itsapanel.com"><strong>Website</strong></a> ·
  <a href="https://itsapanel.com/download/"><strong>Download</strong></a> ·
  <a href="docs/index.md"><strong>Manual</strong></a> ·
  <a href="CHANGELOG.md"><strong>Changelog</strong></a>
</p>

<p align="center">
  <img alt="MIT licence" src="https://img.shields.io/badge/licence-MIT-1E7FE8">
  <img alt="Debian 12 and 13" src="https://img.shields.io/badge/Debian-12%20%7C%2013-A81D33?logo=debian&logoColor=white">
  <img alt="amd64 and arm64" src="https://img.shields.io/badge/arch-amd64%20%7C%20arm64-555">
  <img alt="Written in Go" src="https://img.shields.io/badge/Go-1.22-00ADD8?logo=go&logoColor=white">
</p>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="site/img/home-wide-dark.webp">
    <img src="site/img/home-wide-light.webp" alt="panel's Home page: everything is fine, the internet speed, storage and apps, and a card for another panel">
  </picture>
</p>

## Why panel

We wanted a router and NAS we could trust, and updates we're not afraid
to install. With OpenWrt and UniFi, every update felt like a gamble.

panel tries every risky change first. If a firewall rule or a Wi-Fi
password cuts you off, you can't press **Keep**, so panel puts the old
settings back by itself. Updates work the same way. If a new version
won't start, panel goes back to the old one. Nobody has to drive over
to fix it.

## What it does

<table>
  <tr>
    <td align="center" width="25%"><img src="site/img/household-phone-light.webp" alt="The household page" width="200"><br><sub><b>Household</b></sub></td>
    <td align="center" width="25%"><img src="site/img/network-phone-light.webp" alt="The Network page" width="200"><br><sub><b>Network</b></sub></td>
    <td align="center" width="25%"><img src="site/img/nas-phone-light.webp" alt="The NAS page" width="200"><br><sub><b>NAS</b></sub></td>
    <td align="center" width="25%"><img src="site/img/apps-phone-light.webp" alt="Self-hosted apps" width="200"><br><sub><b>Apps</b></sub></td>
  </tr>
</table>

**🏠 A page for everyone at home.** Pause the internet for one person,
one device or everyone. Bedtimes and daily limits, different on school
nights. The rest of the family gets a simple page with buttons that
can't break anything.

**📡 Every device, and what it's doing.** "Watching Netflix",
"Listening to Spotify". See which devices phone home, which ones go
around your DNS, and how good each one's Wi-Fi signal is.

**🛡️ New devices aren't trusted until you say so.** Phones and laptops,
smart devices and visitors each get a network of their own. Casting
still works. Ads and trackers are blocked on all of them.

**📶 Wi-Fi.** Its own access point, or MikroTik access points that
panel sets up for you, with a guest network and a QR code to join.

**⚖️ Fair for everyone.** One big download can't hog the connection.
Give a device priority, or a two-hour boost.

**💾 Your files, safe.** Shared folders on one disk, or two as a mirror so
one can fail. Every disk is checked once a month. Hourly copies for a day
and daily copies for a month.

**📦 Your own apps.** Jellyfin, Plex, Syncthing and more, each in its own
container and tested on hardware like yours.

**🔐 From anywhere.** WireGuard to get home, and tunnels out for the
devices you choose. Or reach your panel by name through a small relay
you rent, which passes things along and can't read them.

**🧩 One box or several.** Router, NAS and apps can share one box or
each have their own. Pair them once. After that you sign in once, see
everything on one page and update them all together.

## Get started

panel runs on Debian 12 or 13. Pick your machine:

| Machine | Guide |
|---|---|
| Raspberry Pi 4 | [Install on a Raspberry Pi](docs/install-raspberry-pi.md) |
| NanoPi R5S | [Install on a NanoPi R5S](docs/install-nanopi-r5s.md) |
| Any 64-bit PC | [Install from a USB stick](docs/install-pc.md) |
| A Debian machine you have | [Install on Debian](docs/install-debian.md) |
| Just trying it | [Install in a virtual machine](docs/install-vm.md) |

Then read [Getting started](docs/getting-started.md). The whole manual is
in [docs/](docs/index.md), and every panel serves it at `/docs`.

## How it's built

- **Go**, with one dependency (SQLite). The web pages are plain
  JavaScript, with no framework and no build step.
- **Every part is its own program.** The network, firewall, DNS, Wi-Fi,
  VPN, NAS and apps each run as a separate daemon with its own account.
- **Locked down.** Each daemon is confined with Landlock to the files and
  network access it needs. Only the broker changes the system, and it
  checks every request first.
- **Signed updates.** Every release is signed, and a panel checks the
  signature before it installs anything.

## Building from source

On Debian or Ubuntu:

```sh
apt install golang-go gcc iproute2 nftables dnsmasq-base nodejs python3
make          # every program, into bin/
make test     # the Go tests and the checks on the web pages
make smoke    # starts the whole thing and probes it, needs root
```

`make test` leaves the machine as it was. The tests that need the
kernel's firewall run in a network namespace of their own.
`scripts/release.sh` builds a release with its own `install.sh`. The man
pages are in [man/](man/).

## Contributing

Issues are welcome. For a bigger change, open an issue first so we can
talk about it.

## Licence

panel is free and open source, under the [MIT licence](LICENSE). The IBM
Plex and Quicksand fonts are under the SIL Open Font License, which is
next to them.
