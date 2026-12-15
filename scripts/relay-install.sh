#!/bin/sh
# Install panel-relay on a Debian VPS (1.151.0; panel-relay(8)). Shipped as
# install.sh in panel-relay-<version>.tar.gz, beside the programs:
#
#     sudo sh install.sh
#
# Asks for the relay's name, an email for Let's Encrypt, and a Cloudflare
# token that may edit the zone's DNS -- or reads RELAY_NAME, RELAY_EMAIL,
# RELAY_TOKEN, RELAY_ADDRESS and RELAY_ADDRESS6. Run again to upgrade: the
# configuration is kept, the program replaced, the relay restarted.
set -eu

HERE=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
ETC=${RELAY_ETC:-/etc/panel-relay}
STATE=${RELAY_STATE:-/var/lib/panel-relay}

if [ "$(id -u)" != 0 ]; then
	echo "Run it as root: sudo sh install.sh" >&2
	exit 1
fi

case "$(dpkg --print-architecture 2>/dev/null || uname -m)" in
amd64 | x86_64) BIN=panel-relay-amd64 ;;
arm64 | aarch64) BIN=panel-relay-arm64 ;;
*)
	echo "panel-relay is built for amd64 and arm64; this machine is $(uname -m)." >&2
	exit 1
	;;
esac

ask() {
	# ask VAR "question" [default]: from the environment, or the terminal.
	eval "have=\${$1:-}"
	if [ -z "$have" ]; then
		if [ -n "${3:-}" ]; then
			printf '%s [%s]: ' "$2" "$3" > /dev/tty
		else
			printf '%s: ' "$2" > /dev/tty
		fi
		read -r have < /dev/tty || have=""
		[ -n "$have" ] || have=${3:-}
	fi
	eval "$1=\$have"
}

# A public address: not one of the private or shared ranges.
public4() {
	case "$1" in
	10.* | 127.* | 192.168.* | 169.254.* | 100.6[4-9].* | 100.[7-9][0-9].* | 100.1[01][0-9].* | 100.12[0-7].*) return 1 ;;
	172.1[6-9].* | 172.2[0-9].* | 172.3[01].*) return 1 ;;
	"") return 1 ;;
	esac
	return 0
}

install -m 0755 "$HERE/$BIN" /usr/local/bin/panel-relay
install -m 0644 "$HERE/panel-relay.service" /etc/systemd/system/panel-relay.service
install -d /usr/local/share/man/man8
install -m 0644 "$HERE/panel-relay.8" /usr/local/share/man/man8/panel-relay.8

getent group panel-relay > /dev/null || groupadd --system panel-relay
id panel-relay > /dev/null 2>&1 ||
	useradd --system --gid panel-relay --home-dir "$STATE" --shell /usr/sbin/nologin panel-relay
install -d -m 0700 -o panel-relay -g panel-relay "$STATE"
install -d -m 0750 -o root -g panel-relay "$ETC"

if [ ! -f "$ETC/relay.conf" ]; then
	echo "panel-relay: a few questions, once."
	ask RELAY_NAME "The relay's name, in your domain at Cloudflare (like relay.example.com)"
	guess=$(ip -4 route get 1.1.1.1 2> /dev/null | sed -n 's/.* src \([0-9.]*\).*/\1/p')
	public4 "$guess" || guess=""
	ask RELAY_ADDRESS "This machine's public IPv4 address" "$guess"
	if ! public4 "$RELAY_ADDRESS"; then
		echo "$RELAY_ADDRESS is not a public address; browsers and panels could not reach it." >&2
		exit 1
	fi
	guess6=$(ip -6 route get 2606:4700:4700::1111 2> /dev/null | sed -n 's/.* src \([0-9a-f:]*\).*/\1/p')
	case "$guess6" in fe80:* | fd* | fc* | ::1) guess6="" ;; esac
	ask RELAY_ADDRESS6 "Its public IPv6 address, if it has one (empty: none)" "$guess6"
	ask RELAY_EMAIL "An email for Let's Encrypt to write to, if a certificate needs you (empty: none)" ""
	if [ -z "${RELAY_TOKEN:-}" ]; then
		printf "A Cloudflare API token that may edit the zone's DNS (Zone, DNS, Edit): " > /dev/tty
		stty -echo < /dev/tty 2> /dev/null || true
		read -r RELAY_TOKEN < /dev/tty || RELAY_TOKEN=""
		stty echo < /dev/tty 2> /dev/null || true
		echo > /dev/tty
	fi
	[ -n "$RELAY_TOKEN" ] || {
		echo "Without a token the relay can have no certificate." >&2
		exit 1
	}
	umask 027
	{
		echo "# panel-relay(8). Written by install.sh."
		echo "name = $RELAY_NAME"
		echo "address = $RELAY_ADDRESS"
		[ -z "$RELAY_ADDRESS6" ] || echo "address6 = $RELAY_ADDRESS6"
		[ -z "$RELAY_EMAIL" ] || echo "email = $RELAY_EMAIL"
		echo "cloudflare_token_file = $ETC/cloudflare.token"
		echo "state_dir = $STATE"
	} > "$ETC/relay.conf"
	printf '%s\n' "$RELAY_TOKEN" > "$ETC/cloudflare.token"
	chown root:panel-relay "$ETC/relay.conf" "$ETC/cloudflare.token"
	chmod 0640 "$ETC/relay.conf" "$ETC/cloudflare.token"
fi

systemctl daemon-reload
systemctl enable panel-relay > /dev/null 2>&1
# Only what this start says: an earlier one's "on" line is not this one's.
since=$(date '+%Y-%m-%d %H:%M:%S')
systemctl restart panel-relay

# Its certificate takes a minute or two the first time: the DNS challenge
# waits for the record to be seen.
echo "panel-relay: starting; the first certificate takes a minute or two..."
tries=0
until journalctl -u panel-relay --since "$since" --no-pager 2> /dev/null | grep -q "panel-relay .*, on "; do
	tries=$((tries + 1))
	if ! systemctl is-active --quiet panel-relay; then
		echo "panel-relay did not start. What it said:" >&2
		journalctl -u panel-relay --since "$since" --no-pager >&2 || true
		exit 1
	fi
	if [ "$tries" -gt 150 ]; then
		# Running, without a certificate yet: it keeps trying by itself.
		echo "panel-relay has no certificate yet; it keeps trying by itself. What it said:" >&2
		journalctl -u panel-relay --since "$since" --no-pager >&2 || true
		echo "Watch it with: journalctl -u panel-relay -f   then make a join code with: panel-relay code" >&2
		exit 1
	fi
	sleep 2
done
echo "panel-relay: running."
if command -v ufw > /dev/null 2>&1 && ufw status 2> /dev/null | grep -q "Status: active"; then
	echo "ufw is on: allow the relay's port with: ufw allow 443/tcp"
fi
echo
/usr/local/bin/panel-relay -f "$ETC/relay.conf" code
