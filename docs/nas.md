---
title: NAS
section: Storage and apps
order: 30
help: nas
description: Disks, shared folders, who's using them, mirrors, the monthly check and earlier versions.
---

The NAS module shows the disks plugged into the machine, and shares
folders on them with your computers. It's off until you switch it on on
the [Modules](modules.md) page.

The page starts with how your disks are and who's using the shares, for
example: "Both disks are well, 1.2T free. anna and ben are using the
shares." Below that you'll find **Shares**, the disks panel uses, their
**Earlier versions**, and any disks that are plugged in but not used.

## Share folders with the family

Photos, films and documents in one place, opened from every computer
at home.

**You need** a disk in the machine or on USB, and an account for each
person who opens the shares. Family members use their panel account
(see [Give the family access](accounts.md#give-the-family-access)). For
a TV or a scanner, make an account for shares only.

**Steps**

1. Go to **Modules**, open **NAS** and press **Enable** (or **Install
   and enable**).
2. On the **NAS** page, click the disk. Press **Use as it is…** to keep
   the files on it, or **Format…** to erase it and start empty.
3. Press **Share a folder**. Choose a folder on the disk, or make one
   with **New folder**.
4. For each account, choose **Read** or **Read and write**. Everyone
   else gets **No access**.
5. Press **Share it**.
6. On each computer, open the share with the name and password of its
   account. **How to open them** on the NAS page shows what to type.
   On Windows, type `\\panel` in File Explorer's address bar. On a Mac,
   choose **Go** › **Connect to Server** and type `smb://panel`.

**Check that it works.** The share's row on the NAS page shows who has
it open right now, and from which computer.

Shares work at home only. From outside, turn on the [VPN](vpn.md)
first.

## Shares

A share is a folder on a disk that you share with panel's accounts. For
each account, you choose **Read** or **Read and write**. Nobody else can
open it, and there's no guest access. People sign in with their panel
username and password.

**Share a folder** opens a box with your disks and their folders. Tap
a folder to choose it, or its arrow to look inside. Each folder says
how much is in it, and the files in a folder are listed greyed out
under **files here**, so you can see what's inside. You can't share a
file on its own. Hidden folders (their names start with a dot) aren't
listed. A folder that's already shared says so, and can't be shared a
second time. **New folder** makes a folder where you are. panel
creates it when you press **Share it**. The share's name is filled in
from the folder, and you can change it. To move a share to another
folder, open it and press **Change…**.

You can share a whole disk too: choose the disk itself. panel warns you
first. The disk's earlier versions and the apps' own data stay hidden in
it. Folders that an app or Syncthing made keep their owners, so they're
read-only over this share. And it holds every other share on that
disk, so whoever opens it sees those folders too. Everyone starts with
**Read**, and you give somebody **Read and write** on purpose.

A folder inside a shared folder can have a share of its own, for
example `Media/Films` for the children when `Media` is shared too. The
box tells you who can already open it through the other share.

Each share's row shows who's using it right now, and from which
computer. **How to open them** tells you what to type on each kind of
computer:

- **Windows:** in File Explorer's address bar, type `\\panel`.
- **Mac:** in the Finder, choose **Go**, then **Connect to Server**,
  and type `smb://panel`.
- **Linux:** in Files, choose **Other Locations**, then **Connect to
  Server** (or use Dolphin's address bar), and type `smb://panel`.

On the page, `panel` is replaced by your machine's own name, with its
address at home next to it. Press it to copy it. Windows also finds the
shares under Network, and a Mac shows them in the Finder's sidebar.

Shares only work at home. From anywhere else, connect with the
[VPN](vpn.md) first. [The relay](relay.md) only carries panel's pages,
not the shares. So if you try to open a share by panel's name from
outside, it won't connect.

If an account is disabled, deleted or gets a new password, it loses
whatever it had open. Shares on exFAT or NTFS disks are read-only.
Shares don't use a second factor: the password alone opens them.

## Accounts for shares only

These are for a TV, a scanner or a guest. They open the shares you give
them with their own username and password, but they can't sign in to
panel. You create them on the [Accounts](accounts.md) page. They only
exist on this machine.

If you give a share to another panel (see
[Your panels at a glance](fleet.md#a-share-from-the-nas)), that panel gets an account of
this kind. It's called `panel-` followed by the panel's name, and it's
listed here. Only that other panel knows its password.

## The disks

Click a disk to see how full it is, its mirror, its monthly check, and
**Eject**. The disk the system runs from is shown too, but panel never
offers to use it. Its drawer only shows its partitions and where they're
mounted, with nothing to press.

- **Use as it is.** If a disk already has btrfs, ext4, exFAT or NTFS on
  it, panel uses it with its files, at `/srv/<name>`. Apps can read from
  exFAT and NTFS disks, but can't write to them.
- **Format** erases the whole disk and makes it btrfs, compressed. You
  have to type the disk's device name (like `sdb`) to confirm.
- **Eject** before you unplug a disk. You can't eject a disk while an
  app keeps a folder or its data on it, or while a folder on it is
  shared. The drawer tells you what to do first.

When you plug a disk back in, panel uses it again right away. If a disk
is missing, the machine still starts normally.

## Mirrors

A mirror keeps the same files on two disks, so you don't lose anything
when one fails. To make one, add a second disk to a btrfs disk. The
second disk is erased, and the first one keeps its files. The copying
happens in the background, and you can follow it in the drawer. The
second disk can be smaller, as long as the data fits.

If one disk is missing for three minutes, panel carries on with the disk
that's left. It tells you so here and on Home. It then offers to put
another disk in its place, or to carry on with one disk. panel remembers
which disk it carried on with. It won't start from the other disk on its
own later, because the two would then have different files. You can
tell it to anyway.

If you plug the missing disk back in, panel takes it back the next time
the machine starts. You can also stop a mirror. Then you're back to one
disk, and the other one is emptied.

## The monthly check

Every btrfs disk gets checked on the first Sunday of the month, at
night, without slowing anything else down. panel reads every file back
and compares it with its checksum. On a mirror, it repairs a damaged
file from the other disk. The result is in the disk's drawer. If panel
found damage it couldn't repair, Home tells you.

## Earlier versions

Every btrfs disk keeps earlier versions of itself. panel takes a
snapshot of the whole disk every hour. It keeps those hourly snapshots
for a day, and then one per day for a month. So if you delete or change
a file by mistake, you can get it back.

```diagram
caption: Earlier versions: taken every hour, restored from the page or from Windows
grid:
  disk    snaps    win
  page    .        .
disk: `/srv/disk1` | your files
snaps [panel]: `.snapshots` | hourly for a day, daily for a month
win [outside]: Windows | a shared file's Properties
page [panel]: The NAS page | Earlier versions
disk -> snaps: every hour
snaps -> win: Previous Versions
snaps -> page: browsed
page -> disk: Restore, beside, never over
```

**Earlier versions** has a row for each disk. It shows how many
versions are kept, the newest one, and how far back they go. Disks that
aren't btrfs (ext4, exFAT, NTFS) don't keep any, and the row says so.

Click a disk's row to browse them. Choose a time, open folders, and
press **Restore** next to a file or folder. It goes back where it was.
If there's already something there, because the file changed since,
panel puts the earlier version next to it, with the time in its name:
`report (17 Oct 2026 14.00).docx`. panel never writes over anything.

If you deleted a whole folder, restore the folder, and the files in it
come back with it. Restoring runs as a job, like formatting, and you can
follow it at the top of the page.

On Windows, shared files and folders have earlier versions too.
Right-click one, choose **Properties**, then **Previous Versions**. From
there, you can open, copy or restore one.

A snapshot doesn't take up any space when it's made. It only holds on to
what's been changed or deleted since, until the snapshot goes away. When
a disk is nearly full (less than a twentieth free), panel stops taking
snapshots on it. It also removes its oldest snapshot every hour until
there's room again. The disk's row tells you when that happens. The
snapshots are in the disk's `.snapshots` folder, which is read-only. If
you share the whole disk, that folder stays hidden.

## Backups of other panels

This NAS can keep the backups of other panels (see
[Your panels at a glance](fleet.md#backups-to-the-nas)). They're listed under **Backups
of other panels**, with a row for each panel. Each row shows whether the
backups still arrive every night, when the last one arrived, how many
are kept, how much space they take, and on which disk.

Click a row to see each backup. An administrator can **Download** them.
The backups are locked with that panel's passphrase, so this NAS can't
open them.
