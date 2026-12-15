---
title: Accounts
section: This machine
order: 42
help: accounts
description: Who can sign in, their roles and second factor, SSH, and the people at home.
---

The Accounts page starts with who can sign in, for example: "2 accounts
sign in, 1 more is disabled. Anna has no second factor." Below that are
three sections: **Sign in to the panel**, **Open shares only**, and
**People at home**. Click any row to see everything about it.

## Accounts that sign in

Press **Add an account** next to the section's heading. Each account has
one or more roles:

| Role | What they can do |
|---|---|
| admin | Everything |
| operator | Run things day to day, but not change accounts or roles |
| auditor | Read the audit trail and see what's installed |
| household | Use the household page, and look at Home, Network, NAS, Self-hosted, Activity's Recent tab and Status |

In an account's drawer you can set its roles and its password. You can
also remove its second factor (handy when someone loses their phone),
and disable or delete the account.

## Give the family access

Let someone at home use the household page and the panel app, to see
who's home and to ask for more time, without changing anything else.

1. Go to **Accounts** and press **Add an account**.
2. Type their **username**, **display name** and a **password**. Choose
   the role **household**. Press **Add account**.
3. Under **People at home**, click the person and choose their account
   under **their account, if they sign in**. Press **Save**. Their
   household page then says "you" beside their devices.
4. On their phone, at home on your Wi-Fi, open the panel app. It finds
   panel under **On this network**.
5. The app shows panel's certificate. Compare it with the one under
   **This panel** on panel's [Panels](panels.md) page, and press **They
   match**.
6. Sign in with their username and password, give the phone a name,
   and press **Next**.

On a computer, they open panel's address in a browser and sign in.
From outside your home, they need a [second factor](#a-second-factor)
first.

## A second factor

A second factor is a code from an app on your phone, on top of your
password. You need one to sign in from outside your home.

1. Install an authenticator app on your phone, such as Google
   Authenticator, Microsoft Authenticator or your password manager.
2. In panel, click your name at the top of the page.
3. Under **Second factor**, press **Set up a second factor**.
4. Scan the QR code with the app.
5. Type the six-digit code the app shows, and press **Confirm**.

From then on, panel asks for the code when you sign in from outside.

When you sign in **from outside**, through the [relay](relay.md), panel
always asks for that code. You can't sign in from outside without one.
At home, your password is enough. An administrator can change that for
an account: tick **Ask for the code at home too** in the account's
drawer, under its second factor.

After too many failed sign-ins, the account is locked for a while.
Panels that share accounts count wrong codes together. And a code that
was used on one panel can't be used again on another.

## Notifications

Each account sets up its own messages, by ntfy on a phone or by email,
from their name at the top of the page. Which ones they can choose
depends on the account. An administrator sets up the mail server there
too. See [Notifications](notifications.md).

## Staying signed in

You stay signed in while you use panel. Having a page open counts as
using it. After 12 hours without using it, you're signed out. After 30
days you have to sign in again anyway. That's the same at home and from
outside.

## SSH

An administrator also gets an SSH login on the machine, with the same
name:

- **Keys only.** Paste your public key into your account's drawer. Then
  connect with `ssh <name>@<machine>`. Passwords aren't allowed for SSH,
  because they would skip the second factor.
- **`sudo` asks for your panel password.**
- **It follows the account.** If the account loses its admin role, or
  is disabled or deleted, panel locks the Linux login and ends its
  sessions. The home folder is kept.
- **Your keys are yours.** Other administrators can see them, but can't
  change them.

Anything you do over SSH goes around panel. It isn't in panel's audit
trail, and it doesn't wait to be kept.

## Open shares only

This section shows up on a machine with the [NAS](nas.md). These
accounts are for a TV, a scanner or a guest. They can open the shares
you give them, but they can't sign in to panel.

## People at home

These are the people in your household. Click a person to open their
drawer. There you can change their name, colour and account, and their
**devices**:

- **Remove** gives a device back to the house.
- **Give a device…** lets you pick from the devices seen in the last
  month. You'll see the house's devices, and other people's devices
  with whose they are. Giving someone else's device to this person moves
  it over.

Every change happens right away. If a device is paused, the pause moves
with it. You can also give a device to someone from that device's own
drawer, on the [Network](network.md) page.

Then, on the [household](household.md) page, you can pause a person,
and set their schedule and daily internet time.

## Several panels

Panels that share accounts have one list between them. A change on one
reaches the others within a second. See
[Panels](panels.md#sharing-accounts).
