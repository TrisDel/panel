---
title: Self-hosted
section: Storage and apps
order: 31
help: apps
description: Jellyfin, Plex, Syncthing, TREK and Yuvomi, each in a container of its own.
---

Self-hosted runs apps from panel's catalogue. Each app runs in its own
container. The module is off until you switch it on on the
[Modules](modules.md) page. That also installs Podman, the program that
runs the containers.

```diagram
caption: An app in its container, open to your home network only
grid:
  tv       app      disk
  .        .        nas
tv: Your TV, a phone | at home
app [panel]: Jellyfin | its own container
disk: A disk | `/srv/disk1`
nas: Or a NAS's share | `/srv/nasfilms`
tv -> app: port 8096
app -> disk: its folders
app --> nas
```

The page starts with how the apps are doing, for example: "2 of 3 apps
running. Jellyfin has an update." Below that are your installed apps,
**Now playing** while Jellyfin is playing something, **Kept from removed
apps**, and the catalogue.

## Watch your films with Jellyfin

Your films, series and music on every TV, phone and browser at home.
Plex works the same way, with a Plex account instead of step 5.

**You need** your films on a disk the machine can see. Put them in a
shared folder first, so you can copy new ones in from your computer.
See [Share folders with the family](nas.md#share-folders-with-the-family).

**Steps**

1. Go to **Modules**, open **Self-hosted** and press **Enable** (or
   **Install and enable**).
2. On the **Self-hosted** page, click **Jellyfin** in the catalogue and
   press **Install**.
3. Under **Your films, series and music**, choose the folder with your
   films. Jellyfin can read it but never changes it.
4. Wait while panel downloads and starts it. You can follow the steps.
5. On Jellyfin's row, press **Make its administrator**. Type a username
   and password, and press **Make the administrator and connect**.
6. Press **Open**. Sign in to Jellyfin, and add a library for the folder
   `/media`. That's the folder you chose in step 3.
7. On a TV or phone, install the Jellyfin app. It finds the server at
   home by itself.

For Plex: in step 5, press **Link to your Plex account** and type the
code from plex.tv/claim. In step 6, add a library for `/media` in Plex.

**Check that it works.** Play something on a TV. The Self-hosted page
and Home show it under **Now playing**.

## The catalogue

| App | What it does | Port |
|---|---|---|
| Jellyfin | Your films, series and music, to watch anywhere at home | 8096 |
| Plex | The same, with Plex's apps (amd64 only for now) | 32400 |
| Syncthing | Keeps a folder in sync with your other devices | 8384 |
| TREK | Plans trips | 3000 |
| Yuvomi | The family planner: tasks, calendar, meals, shopping, budget | 3010 |

panel only offers an app after we've tested it. We ran that exact app
image on a machine like yours, and checked three things. Nothing in it
runs as root. It only listens where it should. And it starts again after
being stopped. Apps that aren't offered are still listed, with the
reason why.

## Installing

Press **Install** in an app's drawer. panel asks you for the app's
folders, like where your films are, and lists your disks to choose from.
It also asks for anything the app needs first, such as a username and
password for Syncthing. Then it downloads the app, creates its account
and folders, and starts it. You can follow the steps as it goes.

You can also use a share from a NAS on your network as a folder. Ask the
NAS for it from its card under [Settings › Other
panels](fleet.md#a-share-from-the-nas). Once
the NAS agrees, the share is listed next to your disks, with **Use this
share**. The app then uses that share as its folder.

## An installed app

Once the app is answering, its row gets an **Open** button. Its drawer
has everything else: **Start** or **Stop**, and **Update** when a panel
release brings a newer version. It also shows where the app keeps its
data, any old copies, and the app's own setup. **Remove** is at the
bottom.

- **Its ports are only open to your home network**, and only while the
  app is on. If an app needs a first account, its ports only open once
  you've created that account.
- **Folders.** If an app only needs to read a folder, it gets read-only
  access. panel never deletes your folders.
- **Move to a disk** moves a folder, or the app's own data, onto a disk
  from the [NAS](nas.md). panel stops the app, copies everything, checks
  the copy, and starts the app again. The old copy stays, listed under
  the app, until you remove it.
- **Updates never happen automatically.** An app's data often can't go
  back to an older version, so you decide when.

## Newer versions

panel looks once a day for a newer version of each app you've
installed. It only looks for small steps, like Jellyfin 12.1 to 12.1.1.
Bigger ones, like 12.1 to 12.2, come with a panel release, after we've
tested them.

When there is one, the app's row says so, Home counts it as an update,
and you can get a notification (**App updates**, under your account,
Notifications). It's said once per version.

panel hasn't tested a version found this way, so **Update** does more
than usual:

1. It downloads the new version while the app keeps running.
2. It stops the app and checks the new version on your device, the same
   way we check apps before offering them. Nothing may run as root, it
   may only listen where it should, and it has to start again after a
   stop. If a check fails, nothing changes and the app starts again.
3. It copies the app's own data, if there's room. The drawer shows how
   big the copy is first. Your own folders aren't copied or touched.
4. It starts the new version. If it doesn't answer within five minutes,
   panel puts the old version back by itself, with its data.

For 14 days after that, the app's drawer shows **Keep** and **Undo**.

- **Undo** puts back the version it ran before, and its data as it was
  just before the update. Whatever changed in the app since then is lost.
- **Keep** removes the old version and the copy of the data, to free the
  space.
- If you press neither, panel keeps the update and removes the copy after
  14 days. You get a notification the day before.

A panel release never moves an app back to an older version. If you're
on Jellyfin 12.1.1 and the release has 12.1, it leaves yours as it is.
A release with a newer version than yours still offers it as an update.
- **Remove** asks you to type the app's name first. If you tick **also
  delete**, its data is deleted too. Your own folders never are.

## The apps

**Jellyfin** reads your films, series and music, without changing them.
You create its first administrator on this page, before it opens to your
network. Press **Connect** to sign in once, so panel gets a key. The page
and Home then show what each screen is playing, with Pause, Resume and
Stop. If the machine has a graphics chip, Jellyfin gets to use it for
converting video.

**Plex** reads the same folder as Jellyfin. It starts out locked down.
It doesn't search your network, doesn't send usage data, and can't be
reached from outside. Its port stays closed until you press **Link to
your Plex account** and enter a code from plex.tv/claim.

**Syncthing** keeps a folder in sync with your other devices. You type
a username and password for its page when you install it. Syncthing
saves them, and panel doesn't keep them.

**TREK** plans trips. When you install it, you type an email address and
password for its first administrator. TREK asks for a new password the
first time you sign in. Remember to switch off its own sign-up page in
its settings.

**Yuvomi** is a planner for the whole household: tasks, a shared
calendar, meals and shopping lists, a budget and documents. When you
install it, you type a name and password for its first administrator.
panel makes that account as soon as Yuvomi has started, and only keeps
the name. Then you add the rest of the family in Yuvomi itself. Nobody
can sign themselves up. Documents are kept in Yuvomi's own database, so
a backup of Yuvomi has them too. It finds public holidays and the
weather on the internet.
