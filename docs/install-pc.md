---
title: Installing on a generic x86 PC
section: Start
order: 4
help: install
description: Start from a USB stick, look around, then install onto the disk from the browser.
---

On a generic x86 PC (any 64-bit Intel or AMD machine), panel starts from
a USB stick. It runs from memory and doesn't change anything on the
machine. So you can try it first. For example, check that the network
ports work and see which addresses they get. When you're happy, install
it onto a disk from your browser.

The same image runs in a virtual machine. See [Installing in a virtual
machine](install-vm.md).

## The stick

1. Download `panel-…-live.iso` from the [download
   page](../download/index.md). Check it against its `.sha256` file.
2. Write it to a USB stick. You can use balenaEtcher or Raspberry Pi
   Imager. On Linux, `sudo dd if=panel-….iso of=/dev/sdX bs=4M` works
   too.

The stick starts on old PCs (BIOS) and new ones (UEFI). It also includes
the firmware most network cards need.

## Starting from it

Pick the stick in the PC's boot menu. When it starts, every wired port
asks for an address. If nothing answers on a port, panel gives that port
an address of its own (`169.254.…`). That way, a laptop plugged
straight into it can still reach panel. The screen lists each port, its
address, and how to sign in: `admin`, password `panel`.

Plugged in a cable later? Type `ports` on the console to try again.

While panel runs from the stick, nothing you change is saved. Every page
reminds you of that in a band at the top.

## Installing onto a disk

The band at the top has an **Install onto this machine** button (for
administrators only). The page lists the disks with their model, size
and partitions. It shows the stick you're running from, but never offers
it. It also doesn't offer disks smaller than 4 GB.

1. Choose the disk. The page tells you what installing does: **the disk
   is erased**.
2. Type the disk's model to confirm, and press **Erase it and install**.
   You'll see the installer's progress as it goes.
3. When it's done, take the stick out, then press **Restart**.

Sometimes panel can't tell the stick apart from the other disks. Then the
page doesn't offer anything, and sends you to the console instead. There,
`sudo panelctl install` lists the disks.

After installing, the default password stops working. The first time you
sign in, panel asks you for a new one. Root is locked.
