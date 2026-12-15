---
title: Notifications
section: Using panel
order: 15
description: Messages on your phone or by email when something needs you.
---

Panel can tell you when something needs you: in the panel app on your
iPhone, on your phone with the free ntfy app, by email, or any of
these. Each person sets up their own, from
their name at the top of the page, under **Notifications**.

## Set it up

Each person does this for themselves. Pick one or more of the three.

**On an iPhone with the panel app**

1. Sign in to panel in the panel app (see [Give the family access](accounts.md#give-the-family-access), steps 4 to 6).
2. When the app asks whether it may send notifications, press **Allow**.

That's all. Messages come to the app from then on.

**On any phone with ntfy**

1. Install the free **ntfy** app from the App Store or Google Play.
2. In panel, click your name at the top of the page. Under
   **Notifications**, press **Set up ntfy**.
3. In the ntfy app, tap **+** and subscribe to the topic panel shows,
   or scan its code with the phone's camera.

**By email**

1. An administrator sets up the mail server once, for everyone. Click
   your name at the top of the page. Under **Mail server**, fill in your
   mail provider's **server**, **port**, **how to connect**,
   **username**, **password** and **from** address, then press **Save
   the mail server**. Gmail and Outlook want an app password, which you
   make in your Google or Microsoft account's security settings.
2. Each person types their own address under **By email** and presses
   **Save**.

**Check that it works.** Press **Send a test**. It comes on every way
you set up, and panel says if one went wrong.

Then tick what you want to hear about under **What to send**. The list
below says what each one is.

## What it can tell you

What you can choose depends on your account:

- **Problems at home**, for administrators: the internet down and back,
  a disk failing or filling up, a backup to the NAS failing, DNS not
  answering, and someone pressing Tell on the household page.
- **New devices**, for administrators: a device joins that panel hasn't
  seen before. When a visitor brings a phone, a tablet and a watch,
  they come as one message.
- **App updates**, for whoever manages apps: a newer version of an
  installed app is out, and the day before an update's undo runs out.
  See [Newer versions](self-hosted.md#newer-versions).
- **Asks for more time**, for whoever gives it, with buttons for 15 minutes, 30 minutes or an hour: administrators, and
  anyone on the household page without a bedtime or daily time of their
  own.
- **Children's time running out**, for whoever gives time:
  "Sam has 10 minutes of internet left today", "Bedtime for Sam at
  21:00". In the panel app they come with buttons for more time and a
  later bedtime.
- **Your internet time**, for anyone with a bedtime or daily time:
  "10 minutes of internet left today", "Bedtime at 21:00, in 10
  minutes", and the answer when you ask for more.

When the internet goes down, panel can't reach ntfy or your mail server
either. You get the message when it's back, saying how long it was
down.

## On your phone

Install the ntfy app (Android or iPhone), then press **Set up ntfy**.
Panel makes a private topic for you. In the app, tap + and subscribe to
it, or scan the code with the phone's camera. Keep the topic to
yourself: whoever knows it can read your messages. **Stop** switches it
off. Set it up again and you get a new topic.

Messages go through ntfy.sh, the free public ntfy server. They say
what happened at home in a line, like the Activity page does.

## In the panel app

When the panel app asks whether it may send notifications, allow it.
The app gives panel its address and the messages come there too, with
nothing more to set up. Hold a message on the lock screen to answer:

- **An ask for more time:** 15 more minutes, 30 more minutes, 1 more
  hour, or No.
- **10 minutes left:** 15 more minutes, or 30 more minutes.
- **Bedtime in 10 minutes:** 30 minutes later, or 1 hour later tonight.

Answering opens the app, which does it and says so. Away from home,
the app reaches panel the way it always does, through the VPN, so turn
the VPN on first. Otherwise the app says the answer didn't get through.

Under **Notifications** on the web, **In the panel app** lists the
phones it goes to, and switches them all off and on again. Revoking a
phone under Panels stops its messages too.

Messages go through Expo's push service, which passes them to Apple,
like ntfy's go through ntfy.sh. Panel needs to reach the internet to
send them.

## By email

Type your address and press **Save**. An administrator first sets up
the mail server, in the same place. That's your mail provider's SMTP
server and its port: 587 with STARTTLS is the usual, 465 with TLS. Then
a username and password, and the address mail comes from. Gmail and Outlook want an
app password, not your normal one. A password is only ever sent over
TLS.

The email looks like panel: the logo, a coloured word for what it's
about (Problem, Household), the message, and buttons. When there are
details, like when the internet went down and came back, they're in a
box. The logo is inside the email, so it shows even when your mail
app blocks pictures, and opening it fetches nothing. The same message
is in there as plain text too, for a watch or a mail app that wants it.
At the bottom, **your account, Notifications** opens panel with Your
account showing, where you change which messages you get.

**Send a test** sends one now, both ways, and says if something went
wrong. Under it, panel shows how the last message went.

## Asking for more time

When your internet is paused by a bedtime or the day's time, or nearly
out, your row on the household page has **Ask for more time**. Everyone
who gives time gets a message, and picks how much: **15 min**, **30
min** or **1 hour**. The first answer counts, and you hear back. On the
household page, they see your ask on your row, with the same buttons
and **No**.

From ntfy, the buttons work right on the lock screen. ntfy shows three
buttons at most, so to say no, tap the message: it opens the household
page. An email has all four, the three amounts in a row and **Say no**
under them. Its buttons open a page with one button to
confirm, because mail programs open links to check them. The buttons work for an hour. After
that the ask lapses, and you can ask again.

The time is given the way **More time** and **Allow** are on the
household page: on top of the day's time when it's used up, over the
bedtime when one is on.

Buttons and links need panel to have a name of its own, under
[Maintenance](maintenance.md), **Its name**. Without one, the messages come without
them, and asks are answered on the household page.
