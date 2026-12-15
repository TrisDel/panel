---
title: Wi-Fi speed
section: The network
order: 24.6
help: speed
description: How fast a phone, tablet or laptop reaches panel over the Wi-Fi it's on, from the web page or the app, and the earlier tests to compare rooms.
---

The **Wi-Fi speed** page, under Network, tests how fast the device
you're using reaches panel, over the Wi-Fi it's on right now. It doesn't
test the internet. Home already says how your internet line is doing.

Press **Test**. A small window opens and the test runs there, over plain
HTTP: the panel's encrypted page would slow it down (on a NanoPi R5S it
stopped around 350 Mbit/s where the Wi-Fi did 650). Only random data
travels over it, with a ticket that lasts three minutes and works only
from your device's address. Allow pop-ups for the panel if your browser
asks. The test takes about 15 seconds:

1. The response time, five times.
2. The download speed: panel sends random data on four streams together
   for six seconds.
3. The upload speed: the same, the other way.

The result says the download speed in a few words:

| Speed | It says |
| --- | --- |
| 200 Mbit/s or more | Very fast: plenty for several 4K films all at once |
| 50 to 200 | Fast: good for 4K films and video calls |
| 15 to 50 | OK for video: fine for HD video and calls |
| Under 15 | Slow: move closer to an access point, or test in another room |

When panel knows how fast your internet line is, the result also says
whether the Wi-Fi here keeps up with it.

The window says the result and keeps it. Press **Done** to close it: the
Wi-Fi speed page then shows the result too.

## Where you were

Each test is kept with the device's name and where it was at that
moment: the access point and network it was on, the band, and its
signal. That works for MikroTik access points on the
[Access points](access-points.md) page and for panel's own
[Wi-Fi](wifi.md). On a cable, or another Wi-Fi, the test still runs and
says so.

Test in each room to find where the Wi-Fi is weak. panel keeps the last
100 tests. A grown-up sees every device's tests. A child sees only their
own device's.

## In the app

The app has a **Test the Wi-Fi here** button on its internet card. It
shows only while the phone is on the home network: on mobile data or
away, there's nothing to test. The app tests over plain HTTP as well,
without a window. Its tests are kept with the others and
marked as from the app.

## Good to know

- The test's data goes over plain HTTP on port 80, which panel already
  answers on at home. Your password and session never do: the encrypted
  page hands out the ticket, and only random data uses it.
- A test uses the Wi-Fi fully for 15 seconds. Others on the same access
  point notice it for that long.
- A device the panel can't see on the home network can't run a test.
