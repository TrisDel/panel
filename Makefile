# panel -- core
#
# Debian 12 or 13 on amd64 is the target. Installing is the release's own
# install.sh: build one with scripts/release.sh (README.md, "Installing on
# Debian"). There is no install target here, on purpose -- one installer,
# not two that drift.
#
# cgo is required: go-sqlite3 compiles the SQLite amalgamation, so a C
# compiler must be on the PATH. The binaries link against glibc.
#
# Keep this to POSIX make: no pattern rules, no conditionals, no $(shell).

# Bump on release. Stamped into every binary so a deployed machine can be
# asked what it is actually running, rather than assumed. release.sh reads it
# from here.
VERSION = 1.231.2

GO      ?= go

BINARIES = panel-masterd panel-api panel-brokerd panel-installd panelctl
MODULES  = panel-mod-net-linux panel-mod-sys-linux panel-mod-fw-linux panel-mod-dns-linux panel-mod-dhcp-linux panel-mod-vpn-linux panel-mod-containers-linux panel-mod-apps-linux panel-mod-nas-linux panel-mod-wifi-linux panel-mod-ap-linux

# The two that need cgo, for SQLite. Everything else is built WITHOUT it
# (1.92.3): the sandbox is applied to every thread with AllThreadsSyscall,
# which a binary linked with cgo refuses -- and the root daemons linked it
# only because this line said CGO_ENABLED=1 for all of them, which made
# net and os/user pick their cgo halves. release.sh reads this list.
CGO_BINARIES   = panel-api panelctl
NOCGO_BINARIES = panel-masterd panel-brokerd panel-installd

all: $(BINARIES) $(MODULES)

$(CGO_BINARIES):
	CGO_ENABLED=1 $(GO) build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o bin/$@ ./cmd/$@

$(NOCGO_BINARIES) $(MODULES):
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o bin/$@ ./cmd/$@

# Through leaves-nothing.sh (1.145.7): a test that changes the machine
# running it -- a file in /etc, a table in its kernel -- fails the build.
test:
	sh scripts/leaves-nothing.sh $(GO) test ./...
	$(GO) vet ./...
	$(GO) run ./scripts/goversion-check
	sh scripts/unbound-check.sh
	node --check web/app.js
	node scripts/grant-parity.mjs
	python3 scripts/contrast-check.py web/app.css
	python3 scripts/cast-check.py web/app.css
	python3 scripts/css-order-check.py web/app.css
	python3 scripts/drawer-check.py
	python3 scripts/media-override-check.py web/app.css
	node scripts/ui-smoke.mjs
# The render check needs jsdom, a dev dependency that is not shipped.
# Without it the check cannot run, and a check that could not run must
# not read as a pass. It says which it did.
#
# An if, not `a && b || echo`: in that shape a FAILING render check
# runs the echo, which succeeds, and make carries on -- the check
# reads as "not installed" exactly when it has found something. The
# 1.86.1 wiring had that shape; fixed while reconstructing it at 1.91.0.
	@if node -e "require.resolve('jsdom')" 2>/dev/null; then \
		node scripts/render-check.mjs; \
	else \
		echo "  --   jsdom is not installed; the dashboard was not rendered"; \
	fi
	node scripts/live-edit-check.mjs
	node scripts/clickable-check.mjs
	node scripts/keyed-list-check.mjs
	node scripts/nav-check.mjs
	node scripts/route-check.mjs
	node scripts/reorder-check.mjs
	node scripts/modules-ready-check.mjs
	node scripts/upgrade-check.mjs
	node scripts/brand-check.mjs
	node scripts/site-check.mjs
	node scripts/plain-check.mjs
	node scripts/contact-check.mjs
	node scripts/selector-check.mjs
	node scripts/chart-units-check.mjs
	node scripts/deploy-check.mjs
	node scripts/shared-file-check.mjs
	node scripts/pending-band-check.mjs
	node scripts/chart-scale-check.mjs
	node scripts/logrotate-check.mjs
	node scripts/sandbox-check.mjs
	node scripts/release-check.mjs
	node scripts/stray-binary-check.mjs
	node scripts/service-check.mjs
	sh scripts/shell-check.sh
	sh scripts/image-setup-check.sh
	sh scripts/pi-image-check.sh
	sh scripts/r5s-image-check.sh
	node scripts/dns-settings-check.mjs
	node scripts/spark-check.mjs
	sh scripts/device-script-check.sh
	node scripts/devices-check.mjs
	node scripts/version-check.mjs
	node scripts/dead-code-check.mjs
	node scripts/busy-check.mjs
	node scripts/field-choices-check.mjs
	node scripts/upgrade-notice-check.mjs
	node scripts/rate-units-check.mjs
	node scripts/ui-language-check.mjs
	node scripts/csp-check.mjs
	python3 scripts/log-discipline-check.py
	node scripts/conf-keys-check.mjs
	node scripts/css-classes-check.mjs
	node scripts/core-paths-check.mjs
	sh scripts/relay-release-check.sh

# The live one. Starts the real stack and checks it works, which nothing in
# `test` does -- every fault listed at the top of the script compiled, vetted
# and unit-tested clean before a person found it on a VM. Separate from
# `test` because it needs binaries and root (nftables, unix sockets,
# signals), and `make test` should stay runnable by anyone on a checkout.
smoke: all
	sh scripts/leaves-nothing.sh sh internal/testns/netns.sh sh scripts/smoke.sh

check: test smoke

version:
	@echo $(VERSION)

clean:
	rm -rf bin

.PHONY: all test smoke check clean version $(BINARIES) $(MODULES) $(CGO_BINARIES) $(NOCGO_BINARIES)

# A release tarball with its own installer. Built on a machine with
# gcc for Debian's glibc, because go-sqlite3 is cgo (scripts/release.sh).
release:
	sh scripts/release.sh
.PHONY: release

# The website (1.171.0, decisions 299-302): dist/site, static files to put
# on any web server -- the home page, the manual, the changelog, and this
# version's images and releases from dist/ with their .sha256. SITE_URL is
# where it will be, for the download links in the manual the panel serves
# (web/docs, made with `node scripts/site.mjs panel` and checked in).
site:
	node scripts/site.mjs site
.PHONY: site

# The site and its downloads, published (1.174.0): made, the downloads to
# R2 with the signed list last, then the site to its Worker
# (scripts/publish.sh says what it needs).
publish:
	sh scripts/publish.sh
.PHONY: publish

# panel-relay's own release, for a VPS rather than a panel (1.151.0;
# panel-relay(8)): dist/panel-relay-<version>.tar.gz.
relay:
	sh scripts/relay-release.sh
.PHONY: relay

# Every step of a release in order, with its progress (1.198.2;
# scripts/ship.sh): both releases, the images, panel-relay, publish.
ship:
	sh scripts/ship.sh
.PHONY: ship

# The releases and the site, without new images or panel-relay (1.207.1):
# the images and relay last published stay on the download page and in
# the bucket. Needs SITE_URL (in ~/.config/panel/ship.env).
updates:
	sh scripts/ship.sh --updates
.PHONY: updates
