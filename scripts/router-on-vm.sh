#!/bin/sh
# router-on-vm.sh -- a plain device in QEMU, to try switching Router on (1.97.0).
#
# Three steps, each its own command:
#
#   sh router-on-vm.sh install   boot the live ISO and install it to disk
#   sh router-on-vm.sh run       boot the installed disk with TWO ports
#   sh router-on-vm.sh client    boot a throwaway client on the second port's network
#
# Both ports from the start: since 1.98.0 first boot makes every port a
# DHCP client and nothing a router, so the machine comes up plain -- the
# second port, with nothing serving DHCP on its wire, gets a 169.254.x.x
# address -- and the panel asks what it is for after the first sign-in.
# (Before 1.98.0 two ports at first boot made it a router straight away,
# and this installed with one.)
#
# Networks:
#   port 1 (WAN)  QEMU user networking: 10.0.2.15, the internet through the host.
#                 The panel is at https://localhost:8443 and SSH at localhost:2222,
#                 forwarded from the host -- so your browser comes in through the
#                 WAN, which is the case decision 17 is about.
#   port 2 (LAN)  a QEMU multicast socket: a wire only the VMs on it share.
#                 The client VM is on it too.
set -eu

WORKDIR="${WORKDIR:-$HOME/panel-router-vm}"
ISO="${ISO:-}"                        # the live ISO from scripts/debian-image.sh
CLIENT_ISO="${CLIENT_ISO:-}"         # any small live ISO with a DHCP client
RAM_MB="${RAM_MB:-2048}"
DISK_SIZE="${DISK_SIZE:-8G}"
LAN_MCAST="${LAN_MCAST:-230.0.0.2:1235}"

KVM=""
[ -w /dev/kvm ] && KVM="-enable-kvm -cpu host"

SELF="$(cd "$(dirname "$0")" && pwd)/$(basename "$0")"
mkdir -p "$WORKDIR"
cd "$WORKDIR"

wan() {
	echo "-netdev user,id=wan,hostfwd=tcp::8443-:443,hostfwd=tcp::8080-:80,hostfwd=tcp::2222-:22" \
		"-device virtio-net-pci,netdev=wan,mac=52:54:00:12:34:56"
}
lan() {
	echo "-netdev socket,id=lan,mcast=$LAN_MCAST" \
		"-device virtio-net-pci,netdev=lan,mac=52:54:00:00:50:01"
}

case "${1:-}" in
install)
	if [ -z "$ISO" ] || [ ! -f "$ISO" ]; then
		echo "Set ISO to the live image, e.g.:" >&2
		echo "  ISO=\$PWD/dist/panel-X.Y.Z-trixie-amd64-live.iso sh $SELF install" >&2
		exit 1
	fi
	[ -f disk.qcow2 ] || qemu-img create -f qcow2 disk.qcow2 "$DISK_SIZE"
	cat <<EOF

On the VM's console, once it has settled (uplink found, 10.0.2.15):
  install                  lists the disks
  then the command it prints, e.g.  panelctl install /dev/vda
When it says it is installed, close the VM and run:  sh $SELF run

EOF
	# shellcheck disable=SC2046
	exec qemu-system-x86_64 -m "$RAM_MB" -smp 2 $KVM \
		-drive file=disk.qcow2,if=virtio,format=qcow2 \
		-cdrom "$ISO" -boot d \
		$(wan) $(lan)
	;;
run)
	[ -f disk.qcow2 ] || { echo "No disk yet: run  sh $SELF install  first." >&2; exit 1; }
	cat <<EOF

The panel:  https://localhost:8443   (accept the certificate)
SSH:        ssh -p 2222 admin@localhost   (with your key, once added)

To keep a copy to go back to before trying:  qemu-img snapshot -c before-router disk.qcow2
and to go back later (VM off):               qemu-img snapshot -a before-router disk.qcow2

EOF
	# shellcheck disable=SC2046
	exec qemu-system-x86_64 -m "$RAM_MB" -smp 2 $KVM \
		-drive file=disk.qcow2,if=virtio,format=qcow2 \
		$(wan) $(lan)
	;;
client)
	if [ -z "$CLIENT_ISO" ] || [ ! -f "$CLIENT_ISO" ]; then
		echo "No client ISO${CLIENT_ISO:+ at $CLIENT_ISO}. Any small live ISO with a DHCP client works:" >&2
		echo "  CLIENT_ISO=/path/to/live.iso sh $SELF client" >&2
		exit 1
	fi
	cat <<EOF

On the client, log in, then (the client's own DHCP client: udhcpc, dhclient):
  ip link set eth0 up && udhcpc -i eth0      an address from the router's DHCP
  ip addr show eth0; ip route                 192.168.50.x, via 192.168.50.1
  ping -c3 192.168.50.1                       the router
  wget -q --spider http://deb.debian.org && echo internet ok
                                              the internet through it (not ping: QEMU's
                                              user networking often drops it)
  nslookup debian.org 192.168.50.1            DNS from the router

EOF
	# shellcheck disable=SC2046
	exec qemu-system-x86_64 -m 256 $KVM \
		-cdrom "$CLIENT_ISO" -boot d \
		-netdev socket,id=lan,mcast="$LAN_MCAST" \
		-device virtio-net-pci,netdev=lan,mac=52:54:00:00:50:11
	;;
*)
	sed -n '2,20p' "$SELF" | sed 's/^# \{0,1\}//'
	exit 1
	;;
esac
