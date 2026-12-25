# Changelog

All notable changes to panel, newest first. Each version lists what was
added, changed, fixed or removed, and what it needs alongside it.

## 1.232.1 — 25 December 2026

### Fixed
- A panel's card on Home goes by the modules it runs. A NAS with the
  Network module no longer shows an internet line as if it were a router.
- A router's internet line says "The internet is up", not the check it
  made, like "Reaching 192.168.1.1:53". The same on Other panels.
- Free space on another panel's card says "383 GB free", not "383G free".

### Changed
- The website's pictures show the new Home, with a card for another
  panel.

## 1.232.0 — 25 December 2026

### Changed
- Home has a card for each of your other panels, right under the tiles.
  Each card says what the panel is, its version, the modules it runs,
  and a line for each job, like its disks or its apps. What needs a look
  on it shows in amber on its card. A new version ready there has an
  **Install on** button, for a panel that shares accounts with this one.
- What needs a look on another panel is no longer listed again under
  Worth a look. The sentence at the top still counts it.
- Panels tell each other when a new version is waiting to be installed.

### Removed
- The list of other panels under Today. The cards replace it.

## 1.231.2 — 25 December 2026

### Changed
- Yuvomi is offered on amd64 machines too, now that it has passed its
  tests there.

## 1.231.1 — 25 December 2026

### Changed
- Yuvomi is offered on arm64 machines, such as the NanoPi and the
  Raspberry Pi, now that it has passed its tests there. Offering it on
  amd64 comes after its tests on such a machine.

## 1.231.0 — 23 December 2026

### Added
- Yuvomi in the catalogue, the family planner: tasks, a shared calendar,
  meals and shopping lists, a budget and documents. panel makes its first
  administrator at install, with the name and password you type, and
  opens its page only then. It is offered once it has been tested on
  each kind of machine.
- A new kind in the catalogue, Household.

## 1.230.0 — 23 December 2026

### Added
- panel recognises many more connections. Names panel's own table doesn't
  know are looked up in the open domain list (domain-list-community by
  V2Fly, MIT licence). It names phone makers' clouds, push messages,
  trackers, banks, shops and thousands of other services. A copy comes
  with each panel release.
- Two new groups on What's happening: **Background**, for what devices
  and apps do by themselves, and **Banking and shopping**.
- panel's own table knows Rust and its community servers (Rustoria,
  Rustopia, Atlas, Moose), Rocket League, EA's downloads, Medal, EduPage,
  Mullvad and home.arpa.

### Changed
- Naming a connection: you choose what it is (a game, video, music,
  calls, social, banking or shopping, or something else), and it shows in
  that group, for example "Playing Rustoria" under Games. The name covers
  the whole site, for example all of rustoria.uk, unless you untick **For
  all of**. Names given before stay as they were, for their one name.

## 1.229.2 — 18 December 2026

### Fixed
- Answering an ask for more time for somebody who isn't paused closes
  the ask, and says so. Before, the answer was refused and the ask stayed
  on top of the app until it lapsed after an hour.

## 1.229.1 — 18 December 2026

### Fixed
- An ask for more time is answered when time is given another way: More
  time, No limit today, Allow more time… or a day off over a bedtime, or
  Unpause on a pause the schedule or the day's time made. Before, the ask
  stayed open for an hour. The child is told, as with an answer.

## 1.229.0 — 18 December 2026

### Added
- Asking for more time without signing in. On a device that is out of
  time, panel.home.arpa/more says why and has one button, Ask for more
  time. panel knows the device, so it knows whose it is. The answer shows
  on the same page.
- Phones, tablets, laptops and consoles open that page by themselves
  when their time runs out, as a "Sign in to network" message, where they
  support it.
- The household page shows the address on your own row while you have a
  bedtime or a daily time.

### Changed
- A paused device's connections are refused instead of left to time
  out, so apps and pages stop right away.

## 1.228.1 — 18 December 2026

### Fixed
- Pages opened over a VPN tunnel no longer hang the first time. A tunnel
  takes smaller packets than the home network, and the first packets of
  a secure page didn't fit. panel now tells each connection through a
  tunnel the size that fits, for every tunnel, whether or not devices
  are ticked.

## 1.228.0 — 16 December 2026

### Fixed
- panel can be managed over a tunnel that dials out, also while devices
  go over it. Before, once a tunnel carried a device, panel answered by
  the internet line instead of the tunnel, and the page didn't load.
  Devices on the network that are reached over the tunnel answer the
  same way.

### Added
- On the VPN page, Settings shows the address to manage panel at from
  the other end of the tunnel.

## 1.227.2 — 15 December 2026

### Added
- A link to the source code on GitHub, in the footer of the website and
  the manual, and on the manual's start page.

## 1.227.1 — 15 December 2026

### Changed
- panel is open source, under the MIT licence.
- The examples in the manual and the tests use made-up names.

## 1.227.0 — 12 December 2026

### Added
- Priority on the Wi-Fi: while sharing the line is on, panel sets the
  MikroTik access points' Wi-Fi queues to follow each device's priority.
  A High device's downloads use the video queue, a Low device's the
  background queue. Put back when sharing is switched off. A setting
  made by hand on the access point is left alone.

### Changed
- Sharing the line: the marks websites and the provider put on incoming
  traffic are cleared before it reaches the home network, so only
  panel's priority counts. This now also applies with "Share uploads
  only", and to connections opened from outside.

## 1.226.0 — 5 December 2026

### Changed
- Network › Connections: the names behind addresses are kept for a day
  across a restart or an update, so connections that were open before it
  keep their names. Readable by the Network module only; each name is
  forgotten a day after it was last looked up.
- Modules that keep something of their own get a directory under
  `/var/db/panel-mod`. The earlier setting, `/var/db/panel/mod`, which the
  modules could not enter, is read as the new place.

## 1.225.2 — 3 December 2026

### Changed
- Household: "Allow more time…" at bedtime and "More time…" over a
  used-up day offer 15 minutes as their first choice, as the panel app
  does.

## 1.225.1 — 3 December 2026

### Changed
- Household: "Let back on" is now "Unpause" for a pause, and "Allow more
  time…" at bedtime. A paused device's "Resume" on the household page is
  "Unpause" too.

### Requires
- Panel app 0.22.1 for the same words in the app.

## 1.225.0 — 2 December 2026

### Added
- The manual has step-by-step guides for the things that take several
  steps or something set up elsewhere first: making panel your router,
  setting up the household, giving the family access, notifications,
  reaching home from a phone, sending devices over a VPN provider,
  opening a port to a device, adding an access point, Wi-Fi for guests,
  shared folders, Jellyfin and Plex, backups, the relay, pairing panels
  and the second factor. Each lists what you need first and ends with
  how to check that it works. The manual's front page lists them.
- VPN: a new device's configuration is shown as a QR code as well, for
  the WireGuard app on a phone.

## 1.224.0 — 2 December 2026

### Added
- Network › Devices: "Seen this week" lists the devices that were online
  in the last seven days but are not now, with when each was last seen
  and the address it had. It starts folded, and the browser remembers
  whether it was opened. The card's summary counts both, for example
  "19 online · 7 seen this week".
- A device that is away opens with when it was last and first seen, its
  last address and its hardware address. It can still be named, given to
  a person, sorted, paused or blocked.
- Forget a device: removes a device that is gone, with its name, owner,
  place, rules, pause, ad-blocking exception, priority, Isolated
  exceptions and reserved address. Its data use stays in the totals. If
  it comes back, it shows up as new. Only for devices that have been
  away for a few minutes.

### Fixed
- Access points: the messages about switching on the Isolated and Guest
  networks now point to Network › The line.

## 1.223.0 — 2 December 2026

### Added
- Access points: Wi-Fi for guests. One name and password for visitors on
  every MikroTik access point, on 2.4 and 5 GHz, on the router's Guest
  network with guests kept apart from each other. Turned on, changed and
  shared (with a QR code) from the new "Your Wi-Fi" section, and kept or
  undone like any other Wi-Fi change.
- Access points: devices sorted as "A thing" or "A visitor's" are moved to
  the Isolated or Guest network by their hardware address, under the
  family's own Wi-Fi name. Sorting a device back to "Ours" brings it home.
- "Your Wi-Fi" on the Access points page: the family's, guests' and
  things' sides, with how many devices are on each.
- Household page: a "Wi-Fi for guests" tile with its name, password and
  QR code while it is on.

### Changed
- The access points carry the Isolated and Guest networks on their cable
  as VLANs 15 and 80. Before switching VLAN filtering on, panel leaves an
  undo task on the access point that switches it off again if panel
  cannot reach it afterwards.
- Panel checks every 15 minutes that each access point matches, so a new
  or reset one catches up by itself.

### Requires
- RouterOS 7.13 or newer on the access points, with the wifi package.
- The router's Isolated and Guest networks switched on.
- Panel app 0.22.0 for Wi-Fi for guests in the app.

## 1.222.1 — 2 December 2026

### Changed
- The changelog is now release notes: each version lists what was added,
  changed, fixed or removed. Versions before 1.200.0 are in the release
  archives.

## 1.222.0 — 2 December 2026

### Changed
- Wi-Fi speed test: test traffic now uses plain HTTP on the local network,
  with a short-lived ticket per test that only works from the testing
  device. This removes the encryption overhead that limited results to
  about 350 Mbit/s on smaller devices such as the NanoPi R5S. Passwords
  and sessions never travel over plain HTTP.
- Wi-Fi speed test on the web: the test runs in a small window of its own,
  and the result appears on the Wi-Fi speed page when the window closes.

### Requires
- Panel app 0.21.0 to test from the app.

## 1.221.0 — 2 December 2026

### Added
- Access points: each connected device shows its band, Wi-Fi generation,
  channel and channel width, link rate in both directions, and the width
  and number of spatial streams it is connected with. The line is
  highlighted when a device connects narrower than its channel.

## 1.220.0 — 2 December 2026

### Added
- Wi-Fi speed test: measures download, upload and response time between a
  device and panel over the Wi-Fi it is on. Available on a new Wi-Fi speed
  page under Network and in the panel app.
- Each result is kept with the device, access point, band and signal at
  that moment; the last 100 tests are kept. Grown-ups see every device's
  tests, children their own.

## 1.219.0 — 2 December 2026

### Removed
- The UniFi Network app, together with the features only it used:
  companion containers, generated app secrets and HTTPS-only app pages.
  Remove UniFi Network from the Apps page before updating. Access points
  are supported for MikroTik only.

## 1.218.0 — 2 December 2026

### Added
- Access points: a new MikroTik reset to CAP mode is found automatically
  once it is connected to a home port. Set it up with the password on its
  sticker: panel ends CAP mode, sets the Wi-Fi name, password and country
  (copied from your existing Wi-Fi by default), limits 5 GHz to 80 MHz,
  names the access point and reserves its address. Each step is shown.
- Wi-Fi networks on an access point have a channel width setting.
- An access point waiting for a central controller can be switched on
  with one button.

### Changed
- Each network shows whether it is actually running, including the radar
  check on some 5 GHz channels.
- The Add an access point drawer starts with the reset steps and offers a
  copy-and-paste command set for access points that should not be reset.

### Fixed
- The manual no longer refers to a Quick Set mode that does not exist.

## 1.217.0

### Added
- Household: people are marked as grown-ups or children.
- The household data includes how much of the internet connection is in
  use, and by which device.

## 1.216.1

### Changed
- Grown-ups of the household can sort devices into people and rooms.

## 1.216.0

### Added
- A device can be left out of its owner's rules (for example a phone that
  would switch to mobile data), and paused with them on request.
- A list of the devices at home, including recently seen ones.

## 1.215.0

### Added
- NAS: browse the disk to choose a folder to share, or share a whole disk.

## 1.214.0

### Added
- Notifications in the panel app, with buttons to answer requests for more
  time.
- Parents are told when a child's time is about to run out or bedtime is
  near, and can start bedtime later for one night.

## 1.213.1

### Fixed
- The Interfaces list shows the home network's bridge and its ports.

## 1.213.0

### Added
- Several ports can form the home network, as one bridge. Port roles are
  changed as a single change that is undone automatically unless kept.

## 1.212.0

### Added
- Apps: newer versions are found and can be installed after a check on
  this machine, with a copy of the app's data and a way back for 14 days.

## 1.211.0

### Added
- VPN: up to eight WireGuard tunnels, each with its own devices.

## 1.210.5

### Fixed
- Changes to a MikroTik access point by item now work; the item id was
  sent in a form RouterOS does not accept.

## 1.210.4

### Fixed
- Adding a MikroTik no longer stops on certificates left by an earlier
  attempt.

## 1.210.3

### Fixed
- Adding a MikroTik: its HTTPS certificate is signed by a CA of its own,
  as RouterOS requires.

## 1.210.2

### Fixed
- The panel's own encrypted DNS lookups are recognised in What's happening.

## 1.210.1

### Fixed
- Emails read well in mail apps that apply their own dark mode.

## 1.210.0

### Changed
- Emails are formatted in panel's style, with the logo, a card and
  buttons, alongside the plain-text version.

## 1.209.2

### Fixed
- Publishing updates no longer removes the install images from the
  download site.

## 1.209.1

### Changed
- What's happening recognises pings, hosting providers and Apple's usage
  statistics.

## 1.209.0

### Changed
- What's happening describes what connections are for in more detail,
  including reporting to manufacturers, advertising and smart-home
  services, and what blocking them does.

## 1.208.2

### Fixed
- Building the NanoPi R5S image recovers from an interrupted download of
  its sources.

## 1.208.1

### Changed
- Internal: the Go module is named `panel`; outdated comments updated.

## 1.208.0

### Added
- Connection sharing is checked every 30 seconds and restored if it is
  lost, with a health check and a notification.

## 1.207.1

### Added
- Releases can be published without building new install images.

## 1.207.0

### Fixed
- The Isolated and Guest networks' DHCP service no longer restarts
  repeatedly.
- Services that fail are reported, and times are shown in the house's
  time zone.

## 1.206.1

### Fixed
- An empty list no longer draws a blank strip.

## 1.206.0

### Added
- Data use per device per month, on the Devices list and each device's
  page.

## 1.205.4

### Added
- The website can be published without a release.

## 1.205.3

### Changed
- Getting started opens with what a fresh machine does.

## 1.205.2

### Changed
- Requests for more time no longer name an amount; whoever answers
  chooses 15, 30 or 60 minutes.

## 1.205.1

### Fixed
- On a phone, your account is reachable from the initial at the top.

## 1.205.0

### Added
- Notifications by ntfy and email: problems, new devices, children's time
  running out, and requests for more time.

## 1.204.1

### Fixed
- Schedules set on a person's devices count as that person's schedules.

## 1.204.0

### Changed
- The household page shows who is home and who is away, and what their
  internet is doing.

## 1.203.0

### Added
- A backup can move the whole home to new hardware, including the
  household's records and the VPN, and asks which ports to use when they
  differ.

## 1.202.0

### Changed
- Household is in the main menu; other panels' status is shown on Home and
  in Other panels.

## 1.201.3

### Fixed
- Unbound's DNSSEC root key is installed, and Unbound's own error is shown
  when it does not start.

## 1.201.2

### Fixed
- The Unbound configuration is checked against the Unbound version the
  appliance runs.

## 1.201.1

### Fixed
- Unbound is given only settings its version supports.

## 1.201.0

### Added
- Unbound answers DNS, with ad blocking per network and the option to let
  one device through the blocklists.

## 1.200.1

### Fixed
- Blocklist changes and the encrypted-DNS fallback reach both DNS
  services, which fixes DNS stopping while ad blocking was on.

## 1.200.0

### Changed
- Routing uses all processor cores for network traffic, and fair sharing
  of the line is measured after it is switched on, with advice to share
  uploads only when the device cannot keep up.

## Earlier versions

Versions before 1.200.0 are in the release archives.
