---
title: Household
section: Using panel
order: 13
help: household
description: For the people who live with it: is it working, who's home, pause the internet.
---

The household page is for the people who live with panel but don't run
it. It tells them whether everything at home is working and who's home,
and gives them a few safe buttons. Give someone the **household** role
on the [Accounts](accounts.md) page. This page then opens when they sign
in, and it's at the top of their menu.

An administrator on a router finds the page in the menu, after Network.

They can also look at Home, Network, NAS, Self-hosted, Activity's Recent
tab and Status, to see how things are. Those pages don't give them
anything to press. The only changes they can make are the ones on this
page. Accounts, the logs, the audit trail, the VPN and Maintenance
aren't for them.

## Is everything working

The line at the top says whether everything at home is working. When it
is, it's one short line with a green check, and you can tap it to see
the checks. When it isn't, it grows into a card, amber or red, with
what's wrong in plain words. The most likely cause comes first. For example,
"The internet cable is out" comes before "your provider isn't
answering".

Every 30 seconds, the router checks:

- **The line.** It pings the first hop and two public servers. If 5% of
  the pings get lost, the line is "unstable". If answers take 150 ms, it's
  "slow to answer".
- **DNS.** Whether names get answered.
- **The cables.** The internet cable and the home network's cable, and
  their speed.
- **The machine.** Its temperature and memory, and whether a disk is
  filling up or failing.

If the problem is the internet, the page offers **Restart the internet
connection**. If that didn't help, it offers **Restart the router**. Each
one takes two taps. There's also a wait between them: a minute for the
first, ten minutes for the second.

## Set up the household

Do this once, in this order: people first, then their devices, then
their bedtimes. panel only knows whose a device is once you tell it.

1. **Add the people.** Go to **Accounts**. Under **People at home**,
   press **Add a person**. Type their **name**, pick a **colour**, and
   choose **A grown-up** or **A child**. Press **Add**. Repeat for
   everyone.
2. **Give them their devices.** Click a person under **People at home**.
   Under **Give a device…**, pick each of their phones, tablets and
   consoles. Not sure which device is which? Use **Find a device…** on
   the [Network](network.md#which-device-is-which) page.
3. **Set a bedtime.** Go to **Household** and open **Bedtimes and daily
   time**. Click a child. Under **School days**, press **+ Add a time**
   and type the hours, like 21:00 to 07:00. Do the same under
   **Weekend**. Press **Save**.
4. **Set a daily time**, if you want one. In the same drawer, under
   **How long a day**, choose the time for school days and the weekend.
   Press **Save**.
5. **Let them sign in**, if they should. See [Give the family
   access](accounts.md#give-the-family-access).

**Check that it works.** Under **People**, each person shows their
devices, like "Home · iPhone, Switch". At bedtime, their row says
"Paused until 7:00".

## The people

You add people on the [Accounts](accounts.md#people-at-home) page. You
give a device to a person in their drawer there. You can also do that in
the device's own drawer on the [Network](network.md) page, under
**Belongs to**.

Under **People**, everyone is listed, split into **Home** and **Away**.
Someone is home when one of their devices has been on the network in
the last ten minutes. Each person gets three lines:

- their name, with a green dot on their initial when they're home and an
  empty ring when they're away
- where they are: "Home · Mac, iPhone", or "Away · last seen 16:40"
- what their internet does: "Internet on", "Paused until 21:30", or
  "Internet on · 40 min left today", with a bar for the day's time

Each person has one button: **Pause**, **Unpause** (a pause you
made), **Allow more time…** (at bedtime), or **More time** (the day's
time is used up). Pausing a person pauses all their devices, also while they're
away, so it's already in place when they come home. Tap a person to
pause just one of their devices, or to see their schedule.

**Pause everyone**, next to the heading, pauses every device at home in
one go. While it's on, a row at the top of the list says so, with
**Unpause**. **Shared devices** are the devices that don't belong to
anyone, like the TV.

## Pausing the internet

You can pause for 30 minutes, an hour, until 7:00, or until you press
**Unpause**. A paused device loses the internet, even a film that's
already playing. Apps and pages stop right away, rather than keep loading.
It can still reach everything at home, like the printer, the media box
and panel. Only the person who made a pause, or an administrator, can
lift it.

panel recognises a device by its hardware address. Some phones use a
different private address on each network. When such a phone changes
its address, panel sees it as a new device. And when a phone uses
mobile data, the router can't pause it.

## Schedules

You can pause a person or a device at set times each week. There are
separate times for school days (Monday to Friday, and the nights before
them) and for the weekend. You can set up to eight times for each. A
time that goes past midnight, like 21:00–07:00, belongs to the morning
it ends on.

The times use the household's clock: the machine's [time
zone](status.md#the-machine), not your browser's. So if you set 21:00
from abroad, it means 21:00 at home. And "until 7:00" means 7:00 at
home. The schedule's drawer says which time zone that is. It warns you
if the machine is on UTC and you're not.

While a schedule pauses someone, **Allow more time…** lets them back on.
You can choose 15 minutes, 30 minutes, an hour, until the paused time
ends, or the rest of today. **Follow the schedule** undoes that.

Before a bedtime starts, the panel app can make it later tonight: 30
minutes or an hour, from its person's sheet or from the "Bedtime in 10
minutes" notification. It starts that much later, tonight only.
**Follow the schedule** undoes that too.

## Daily internet time

This gives a person or a device a number of minutes per day, with
separate amounts for school days and the weekend. A minute only counts
while a device is really using the internet, not while it's idle. If a
person has several devices, they share the time.

When the time is used up, the devices are paused until midnight. **More
time…** gives 15 minutes, 30 minutes, an hour, or no limit for the
rest of the day.

Anyone on the household page can set schedules and daily time. They
can't change their own, unless they're an administrator.

## Grown-ups and children

Each person is a grown-up or a child. Children get the cards and the
buttons on the household page and in the app, and "Pause the children
for dinner" pauses exactly them. Grown-ups answer their asks for more
time. Say which on the People page, in the person's drawer, or on their
screen in the app. Until someone says, panel guesses: a person with a
bedtime or a daily time is a child, anyone else a grown-up. A child
can't change it.

## Devices left out of a person's rules

A phone with mobile data just switches to 4G or 5G when the Wi-Fi is
paused. So in a person's drawer, under **Follows their bedtime and
daily time**, each of their devices has a switch. Switched off, the
device is still theirs, and still counts for who's home. But their
bedtime, their daily time and pausing them leave it alone, and it
doesn't use up any of their daily time. A schedule or a pause of the
device's own still works.

The first time a device that looks like a phone is given to someone,
panel asks whether it has mobile data. **Yes, leave it alone** switches
it off. **No, limit it** keeps it with the rest.

When a device is left out, you can still take it along now and then.
Pausing the person offers **Also pause the iPhone**, unticked. And on an
evening with a bedtime, **The iPhone too, tonight** pauses it with the
rest until the bedtime ends.

If you had given each device its own schedule to keep one out, and
they're all the same, the drawer offers **Make it one bedtime**. That
moves the schedule to the person, and leaves out the devices that had
none.

## Around the house

The rest of the page is tiles:

- **Wi-Fi password** shows the Wi-Fi name, the password (press
  **Show**), and a QR code. Point a phone's camera at it to join.
- **Bedtimes and daily time** lists everyone's schedules and daily time.
- **Let ads through** switches off ad blocking for the whole network,
  for fifteen minutes. After that, it switches back on by itself. The
  tile counts down, and tapping it blocks ads again.
- **Restart the internet** is there while everything works, for when it
  feels slow or odd. It takes two taps.

Below them, **Something isn't working? Tell…** sends a note to the
administrator. It shows up on [Activity](activity.md), and as a
[notification](notifications.md) for an administrator who gets them.

## Asking for more time

Paused by a bedtime or the day's time, or nearly out, your own row has
**Ask for more time**. Whoever gives time sees the ask on your row and
picks **15 min**, **30 min**, **1 hour** or **No**, and gets it as a [notification](notifications.md)
if they've set them up. The answer shows on your row.

### Without signing in

A child doesn't need to sign in to ask. On the device that is out of
time, open **panel.home.arpa/more**, or the name of your panel with
`/more` after it. panel knows the device, so it knows whose it is. The
page says why the internet is paused and has one button, **Ask for more
time**. The answer shows on the same page.

Many phones, tablets, laptops and consoles open that page by themselves
when their time runs out, as a "Sign in to network" message. Android
phones and game consoles do this reliably. iPhones and Macs mostly do
it after Wi-Fi is turned off and on.

The same rules apply. Only the device's own person can ask, and only
when a bedtime or the day's time paused them. A pause somebody set by
hand says who set it, and has no button. A device that belongs to
nobody can't ask.

Your own row on the household page shows the address while you have a
bedtime or a daily time.

Everything people do here shows up in the audit trail and on Activity.
