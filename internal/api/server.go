// Package api is the unprivileged HTTP tier: sessions, authorisation, the
// event stream, the module registry and the audit trail. It holds no
// privileges of its own and reaches the system only by asking the broker.
package api

import (
	"context"
	"crypto/ed25519"
	"log"
	"net/http"
	"os"
	"panel/internal/notify"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"panel/internal/broker"
	"panel/internal/events"
	"panel/internal/httpx"
	"panel/internal/modreg"
	"panel/internal/owners"
	"panel/internal/store"
)

// Config configures the API tier.
type Config struct {
	/* NotifySink catches notifications instead of sending them, for tests
	 * (notify.go, 1.205.0); PanelURL is the address their links use, else
	 * panel's own name; NotifyGather how long new devices are gathered. */
	NotifySink func(username, channel string, m notify.Message)
	PanelURL   string
	// ExpoURL is Expo's push API, a test's stand-in, or "" for Expo's own (1.214.0).
	ExpoURL      string
	NotifyGather time.Duration
	/* Now is the clock the pause schedules are read by (1.140.0):
	 * time.Now, unless a test's. */
	Now func() time.Time
	// ScheduleEvery is how often the pause schedules are looked at: 15 seconds, unless a test's.
	ScheduleEvery time.Duration
	/* UsageEvery is how often devices' use is read for the daily
	 * allowance -- a minute, each reading a minute used or not -- and
	 * ActivePackets how many packets sent in one make it used (120);
	 * a test's otherwise (1.141.0, allowance.go). */
	UsageEvery    time.Duration
	ActivePackets int
	/* HealthEvery is how often the closer look is taken (30 seconds),
	 * and LookUp, when set, the DNS check's question (a test's); 1.144.0,
	 * health.go. */
	HealthEvery time.Duration
	LookUp      func(ctx context.Context, server, name string) error
	Version     string
	Store       *store.Store
	Hub         *events.Hub
	Broker      *broker.Client
	// UpgradeDir is where an uploaded release is spooled before the
	// broker stages it. The broker reads a fixed path under it, so this
	// and the broker's upgrade_dir must agree.
	UpgradeDir string
	/* The download site new versions are looked for on (1.174.0,
	 * site_release.go): its address, update_url; the key a release index
	 * must be signed with (nil: the one built in); and the client it is
	 * fetched with (nil: the default) -- the last two a test's. */
	UpdateURL    string
	ReleaseKey   ed25519.PublicKey
	SiteClient   *http.Client
	SiteFirst    time.Duration
	Modules      *modreg.Registry
	WebDir       string
	SessionTTL   time.Duration
	CookieName   string
	CookieSecure bool
	Proxies      *httpx.TrustedProxies
	DevMode      bool
	Logger       *log.Logger
	/* CertFingerprint is the SHA-256 of the web certificate this tier
	 * serves, as selfcert.Fingerprint writes it (1.130.1): shown on the
	 * Panels page so the app's pin can be compared with it by eye
	 * (decision 173). Empty when the panel serves no TLS of its own. */
	CertFingerprint string

	/* BlocklistDir is where the rendered blocklists are written, one file
	 * per list. dnsmasq reads them through conf-file directives.
	 *
	 * One file per list rather than one combined file, because that is
	 * what makes a single failing list survivable: its previous file stays
	 * where it is while the others are rewritten, so blocking never stops
	 * for the lists that are fine.
	 */
	BlocklistDir string

	/* OwnersDir is where the owner list is kept (1.156.0; internal/owners):
	 * who holds each internet address, fetched weekly. Empty: no owners. */
	OwnersDir string
	// OwnersURL is where it is fetched from; empty is owners.URL.
	OwnersURL string
}

type Server struct {
	cfg Config
	// notifyDevices gathers new devices into one message (notify.go, 1.205.0).
	notifyDevices deviceBatch
	// dataUse is the last reading of the devices' counters (data_use.go, 1.206.0).
	dataUse dataUseState
	// notifyWarned is who was told their time is nearly out or bedtime near, today.
	notifyWarned warnBook
	// finds are the tokens of devices being looked for (device_find.go, 1.197.0).
	finds findBook
	// outages follows the line's rounds for the outage log (outages.go, 1.190.0).
	outages outageWatch
	// rulesMu holds the household's pause rules while one is changed (schedule.go, allowance.go).
	rulesMu sync.Mutex
	// usageLast is each counted device's last reading (allowance.go).
	usageLast    map[string]usageSeen
	usageWatched bool
	// The closer look (health.go): the last checks, and DNS's failures in a row.
	healthMu       sync.Mutex
	healthRun      sync.Mutex // one look at a time
	healthLast     []healthCheck
	healthDNSFails int
	// healthRestarts is each watched service's restart count over the last ten minutes (1.207.0).
	healthRestarts map[string][]restartSample
	// healthSharingAt is when the broker last put the shared connection back, as last seen (1.208.0).
	healthSharingAt int64
	started         time.Time
	logins          *rateLimiter
	closeOnce       sync.Once
	/* The last couple of minutes of interface counters, so a page that
	 * has just opened can draw a full chart rather than filling in from
	 * the right over the following minute. */
	traffic *trafficRing
	// usage: how much of the internet is in use now, for the household (1.217.0; usage_now.go).
	usage usageNow
	// speedTickets: the speed test's plain-HTTP tickets (1.222.0; speedtest.go).
	speedTickets speedTickets
	// ssh is SSH access for administrators (1.93.0); see ssh_accounts.go.
	ssh sshState
	// pendingTimer says core.pending changed at a deadline (pending.go).
	pendingTimer pendingTimer
	// The last module job this tier saw finish (install_handlers.go).
	jobMu       sync.Mutex
	lastJobSeen string
	// Home's cards (home.go, 1.99.0).
	homeOnce     sync.Once
	homeWake     chan struct{}
	homeWakeOnce sync.Once
	// What happens, as it happens (activity.go, 1.100.0).
	evOnce sync.Once
	// Other panels on Home (peerhome.go, 1.102.0).
	peerOnce sync.Once
	peerS    *peerHomeState
	// The fleet (fleet.go, 1.101.0).
	release releaseState // one update for every panel (fleet_release.go)
	siteMu  sync.Mutex   // the download site's state, one change at a time (site_release.go)
	fleetMu sync.Mutex
	fleetS  *fleetState
	// The relay (relay.go, 1.151.0), under fleetMu.
	relayS *relayState
	// Second factors being set up (totp.go, 1.152.0).
	totpSetups totpSetups
	// Sharing accounts (fleet_accounts.go, 1.113.0).
	acctOnce sync.Once
	acctS    *accountsState
	// Managing another panel (fleet_manage.go, 1.114.0).
	peerPx peerProxies
	// Panels seen through another (fleet_through.go, 1.177.0).
	thrOnce sync.Once
	thrS    *throughState
	// Two-factor news from the fleet already taken (totp_fleet.go, 1.177.0).
	totpNews totpNews
	// Whether the last read of the module states failed: said once (1.116.1).
	statesFailed atomic.Bool
	// The NAS module's share logins (nas_shares.go, 1.116.0).
	sharesOnce sync.Once
	// The night's backups to the NAS, when each was last tried (fleet_backups.go, 1.183.0).
	backupTriesOnce sync.Once
	backupTriesS    *backupTries
	sharesC         chan struct{}
	evS             *eventsState
	homeS           *homeState
	// The owner list, for the Network page's connections (1.156.0; connections.go).
	owners     *owners.Keeper
	ownersBusy atomic.Bool

	/* Closed when the process is shutting down, to end long-lived
	 * responses.
	 *
	 * http.Server.Shutdown waits for connections to become idle, and an
	 * event stream never does -- it is a response that stays open by
	 * design. Without something to end it, Shutdown blocked for its whole
	 * timeout every single time, the supervisor's grace period elapsed,
	 * and the init reported "1 process refused to stop" on an otherwise
	 * healthy panel.
	 *
	 * A channel rather than a context because there is nothing to carry:
	 * every stream selects on it and returns. Wired up by
	 * Server.OnShutdown, which the api registers with the http.Server. */
	shutdown chan struct{}
}

// OnShutdown ends every open event stream. Registered with
// http.Server.RegisterOnShutdown so it runs at the start of Shutdown rather
// than after it, which is the point -- it is what lets Shutdown finish.
func (s *Server) OnShutdown() {
	s.closeOnce.Do(func() { close(s.shutdown) })
}

func New(cfg Config) *Server {
	if cfg.Logger == nil {
		cfg.Logger = log.Default()
	}
	if cfg.CookieName == "" {
		cfg.CookieName = "panel_session"
	}
	if cfg.SessionTTL <= 0 {
		cfg.SessionTTL = 12 * time.Hour
	}
	if cfg.Proxies == nil {
		// Fail closed: an unconfigured deployment believes nobody.
		cfg.Proxies = httpx.None()
	}
	s := &Server{
		cfg:      cfg,
		started:  time.Now(),
		logins:   newRateLimiter(10, time.Minute),
		traffic:  newTrafficRing(),
		shutdown: make(chan struct{}),
	}
	if cfg.OwnersDir != "" {
		s.owners = &owners.Keeper{Dir: cfg.OwnersDir, URL: cfg.OwnersURL}
		if err := s.owners.Open(); err != nil {
			cfg.Logger.Printf("owners: %v", err)
		}
	}
	return s
}

// Handler builds the routing table.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	// Unauthenticated.
	mux.HandleFunc("GET /api/health", s.handleHealth)
	mux.HandleFunc("POST /api/session", s.handleLogin)

	// Session-scoped; no extra permission beyond being logged in.
	mux.Handle("GET /api/session", s.authed("", s.handleWhoami))
	mux.Handle("DELETE /api/session", s.authed("", s.handleLogout))
	mux.Handle("POST /api/session/password", s.authed("", s.handleChangeOwnPassword))
	/* A second factor, each person's own (1.152.0, decisions 245-247;
	 * totp.go); an administrator's removal is with the accounts below. */
	mux.Handle("POST /api/session/totp", s.authed("", s.handleTOTPBegin))
	mux.Handle("POST /api/session/totp/confirm", s.authed("", s.handleTOTPConfirm))
	mux.Handle("POST /api/session/totp/remove", s.authed("", s.handleTOTPRemoveOwn))
	/* Phones (1.130.0, phones.go): a session from a paired phone's token,
	 * the phones, and revoking one. */
	mux.HandleFunc("POST /api/session/device", s.handlePhoneSession)
	mux.Handle("GET /api/phones", s.authed("", s.handlePhones))
	/* Every change waiting to be confirmed, in one answer (1.130.2,
	 * pending.go); what each account may see of them. */
	mux.Handle("GET /api/pending", s.authed("", s.handlePending))
	mux.Handle("DELETE /api/phones/{id}", s.authed("", s.handlePhoneRevoke))
	// The app's address for notifications, from its phone's own session (1.214.0, notify.go).
	mux.Handle("POST /api/phone/push", s.authed("", s.handlePhonePush))

	// Settings belong to the person, not to a role: no permission beyond
	// holding the session they were saved from.
	/* Upgrading the panel. "panel.admin" rather than a permission of its
	 * own: replacing the binaries is not a narrower power than
	 * administering the machine, and inventing a permission for it would
	 * suggest it could be granted to somebody who is not an admin. */
	mux.Handle("GET /api/upgrade", s.authed("panel.admin", s.handleUpgradeState))
	mux.Handle("POST /api/upgrade/upload", s.authed("panel.admin", s.handleUpgradeUpload))
	mux.Handle("POST /api/upgrade/from-panel", s.authed("panel.admin", s.handleUpgradeFromPanel))
	// The download site (1.174.0, decisions 319-322): look now, and the daily look on or off.
	mux.Handle("POST /api/upgrade/check", s.authed("panel.admin", s.handleUpgradeCheck))
	mux.Handle("POST /api/upgrade/site", s.authed("panel.admin", s.handleUpgradeSite))
	/* Debian's updates (1.129.0): their nightly run, its switch, now, and
	 * the restart they ask for. */
	mux.Handle("GET /api/os", s.authed("panel.admin", s.handleOSState))
	mux.Handle("POST /api/os/settings", s.authed("panel.admin", s.handleOSSettings))
	mux.Handle("POST /api/os/install", s.authed("panel.admin", s.handleOSInstall))
	mux.Handle("POST /api/os/restart", s.authed("panel.admin", s.handleOSRestart))
	/* This machine onto a disk, while it runs the live image (1.139.0). */
	mux.Handle("GET /api/machine", s.authed("core.machine.install", s.handleMachine))
	mux.Handle("POST /api/machine/install", s.authed("core.machine.install", s.handleMachineInstall))
	mux.Handle("POST /api/machine/restart", s.authed("core.machine.install", s.handleMachineRestart))
	// The device's name, from the Status page (1.121.0).
	mux.Handle("POST /api/hostname", s.authed("panel.admin", s.handleHostname))
	// The house's clock (1.195.0): read wherever such times are shown, set by an administrator.
	mux.Handle("GET /api/timezone", s.authedAny([]string{"panel.admin", "core.household.read", "core.user.read"}, s.handleTimezone))
	mux.Handle("POST /api/timezone", s.authed("panel.admin", s.handleSetTimezone))
	// Its name and home addresses, for the NAS page's shares (1.175.0, decision 331).
	mux.Handle("GET /api/hostname", s.authedAny([]string{"nas.access", "panel.admin"}, s.handleHere))
	// Every check with its figures, for the Status page (1.165.0, decision 281).
	mux.Handle("GET /api/checks", s.authed("sys.access", s.handleChecks))
	/* The household page (1.125.0): the household role's one page, and
	 * its four actions; the people, and whose devices are whose, kept
	 * from the Accounts page and the Network page's device drawer. */
	mux.Handle("GET /api/household", s.authed("core.household.read", s.handleHousehold))
	mux.Handle("POST /api/household/{action}", s.authed("core.household.act", s.handleHouseholdAction))
	// The devices at home, by whose they are or their room (1.216.0; household_devices.go).
	mux.Handle("GET /api/household/devices", s.authed("core.household.read", s.handleHouseholdDevices))
	// The Wi-Fi speed test, between a device and this panel (1.220.0; speedtest.go).
	mux.Handle("GET /api/speedtest", s.authed("core.household.read", s.handleSpeedTest))
	mux.Handle("GET /api/speedtest/down", s.authed("core.household.read", s.handleSpeedDown))
	mux.Handle("POST /api/speedtest/up", s.authed("core.household.read", s.handleSpeedUp))
	mux.Handle("GET /api/speedtest/ping", s.authed("core.household.read", s.handleSpeedPing))
	mux.Handle("POST /api/speedtest/result", s.authed("core.household.read", s.handleSpeedResult))
	mux.Handle("POST /api/speedtest/start", s.authed("core.household.read", s.handleSpeedStart))
	// Notifications (notify.go, 1.205.0): one's own; the mail server, an administrator's.
	mux.Handle("GET /api/notify", s.authed("", s.handleNotify))
	mux.Handle("POST /api/notify", s.authed("", s.handleSetNotify))
	mux.Handle("POST /api/notify/test", s.authed("", s.handleNotifyTest))
	mux.Handle("POST /api/notify/smtp", s.authed("panel.admin", s.handleSetNotifySMTP))
	/* An answer from a notification: no session -- it is pressed on a
	 * phone's lock screen -- but a token signed for that ask, that answer
	 * and that account, good while the ask is open. */
	mux.HandleFunc("GET /api/notify/answer", s.handleNotifyAnswer)
	mux.HandleFunc("POST /api/notify/answer", s.handleNotifyAnswer)
	/* A device's internet paused (1.133.0): any device, from the Network
	 * page, by somebody who may (administrators); any device or person
	 * from the household page, through its pause action (1.135.0). */
	mux.Handle("GET /api/device-pause", s.authed("core.device.pause", s.handleDevicePauses))
	mux.Handle("POST /api/device-pause", s.authed("core.device.pause", s.handleDevicePause))
	// Sharing the line fairly (1.149.0, decision 228; shaping.go).
	mux.Handle("GET /api/shaping", s.authed("net.access", s.handleShapingState))
	mux.Handle("POST /api/shaping", s.authed(permPriority, s.forwardBody("core.shaping.set")))
	mux.Handle("POST /api/shaping/measure", s.authed(permPriority, s.forwardBody("core.shaping.measure")))
	mux.Handle("POST /api/device-priority", s.authed(permPriority, s.forwardBody("core.shaping.priority")))
	/* The panel's own name and its certificate (1.150.0, decision 232):
	 * an administrator's, on the Maintenance page. */
	mux.Handle("GET /api/certificate", s.authed("panel.admin", func(w http.ResponseWriter, r *http.Request) {
		s.forwardVerb(w, r, "core.cert.state", map[string]any{})
	}))
	mux.Handle("POST /api/certificate", s.authed("panel.admin", s.forwardBody("core.cert.set")))
	mux.Handle("POST /api/certificate/renew", s.authed("panel.admin", s.forwardBody("core.cert.renew")))
	mux.Handle("POST /api/certificate/remove", s.authed("panel.admin", s.forwardBody("core.cert.remove")))
	/* The relay (1.151.0, decisions 238-243): joining one, From outside,
	 * leaving -- an administrator's, on the Maintenance page. */
	mux.Handle("GET /api/relay", s.authed("panel.admin", s.handleRelay))
	mux.Handle("POST /api/relay/join", s.authed("panel.admin", s.handleRelayJoin))
	mux.Handle("POST /api/relay/outside", s.authed("panel.admin", s.handleRelayOutside))
	mux.Handle("POST /api/relay/leave", s.authed("panel.admin", s.handleRelayLeave))
	mux.Handle("POST /api/relay/unblock", s.authed("panel.admin", s.handleRelayUnblock))
	/* And to the household (1.171.0, decision 304): the Network page's
	 * "Belongs to" names them, read only. */
	mux.Handle("GET /api/people", s.authedAny([]string{"core.user.read", "core.household.read"}, s.handlePeople))
	mux.Handle("POST /api/people", s.authed("core.user.write", s.handleAddPerson))
	mux.Handle("POST /api/people/{id}", s.authed("core.user.write", s.handlePersonAction))
	mux.Handle("POST /api/device-owner", s.authed("core.user.write", s.handleDeviceOwner))
	mux.Handle("POST /api/upgrade/apply", s.authed("panel.admin", s.thenPending(s.handleUpgradeApply)))
	mux.Handle("POST /api/upgrade/restart", s.authed("panel.admin", s.thenPending(s.handleUpgradeRestart)))
	mux.Handle("POST /api/upgrade/discard", s.authed("panel.admin", s.handleUpgradeDiscard))
	mux.Handle("POST /api/upgrade/confirm", s.authed("panel.admin", s.thenPending(s.handleUpgradeConfirm)))
	mux.Handle("POST /api/upgrade/revert", s.authed("panel.admin", s.thenPending(s.handleUpgradeRevert)))
	mux.Handle("POST /api/upgrade/rollback", s.authed("panel.admin", s.thenPending(s.handleUpgradeRollback)))
	mux.Handle("POST /api/backup", s.authed("panel.admin", s.handleBackupCreate))
	mux.Handle("POST /api/backup/preview", s.authed("panel.admin", s.handleBackupPreview))
	mux.Handle("POST /api/backup/restore", s.authed("panel.admin", s.handleBackupRestore))
	mux.Handle("POST /api/backup/restore/undo", s.authed("panel.admin", s.handleBackupRestoreUndo))
	mux.Handle("POST /api/backup/restore/confirm", s.authed("panel.admin", func(w http.ResponseWriter, r *http.Request) {
		s.forwardVerb(w, r, "core.backup.restore.confirm", map[string]any{})
	}))
	mux.Handle("GET /api/backup/restore", s.authed("panel.admin", func(w http.ResponseWriter, r *http.Request) {
		s.forwardVerb(w, r, "core.backup.restore.state", map[string]any{})
	}))

	/* Home's cards (1.99.0): what this account may have on Home, and the
	 * newest of each. Every signed-in account has a Home; each card is
	 * filtered by the permission its module's page needs. */
	mux.Handle("GET /api/home", s.authed("", s.handleHome))
	/* The Panels page (1.101.0): this panel, the paired ones, the others
	 * found on the network; pairing and revoking are an administrator's. */
	mux.Handle("GET /api/fleet", s.authed("core.fleet.read", s.handleFleet))
	mux.Handle("POST /api/fleet/look", s.authed("core.fleet.read", s.handleFleetLook))
	// Requests between panels (fleet_requests.go, 1.180.0).
	mux.Handle("GET /api/fleet/requests", s.authed("core.fleet.read", s.handleRequests))
	mux.Handle("POST /api/fleet/requests", s.authed("core.fleet.pair", s.handleRequestAsk))
	mux.Handle("POST /api/fleet/requests/in/{id}/approve", s.authed("core.fleet.pair", s.handleRequestApprove))
	mux.Handle("POST /api/fleet/requests/in/{id}/refuse", s.authed("core.fleet.pair", s.handleRequestRefuse))
	mux.Handle("POST /api/fleet/requests/{dir}/{id}/close", s.authed("core.fleet.pair", s.handleRequestClose))
	// A share from the NAS (fleet_shares.go, 1.182.0).
	mux.Handle("GET /api/fleet/peers/{fp}/shares", s.authed("core.fleet.read", s.handlePeerShares))
	mux.Handle("POST /api/fleet/requests/out/{id}/stop", s.authed("core.fleet.pair", s.handleRequestStop))
	// Backups to the NAS (fleet_backups.go, 1.183.0).
	mux.Handle("POST /api/fleet/requests/out/{id}/backup", s.authed("panel.admin", s.handleBackupNow))
	mux.Handle("GET /api/backup/nas", s.authed("panel.admin", s.handleNASBackups))
	mux.Handle("GET /api/backups-kept", s.authedAny([]string{"nas.manage", "panel.admin"}, s.handleBackupsKept))
	mux.Handle("GET /api/fleet/requests/in/{id}/backups", s.authed("panel.admin", s.handleKeptBackups))
	mux.Handle("GET /api/fleet/requests/in/{id}/backups/{name}", s.authed("panel.admin", s.handleKeptBackupDownload))
	mux.Handle("POST /api/backup/nas/fetch", s.authed("panel.admin", s.handleNASBackupFetch))
	mux.Handle("POST /api/fleet/code", s.authed("core.fleet.pair", s.handleFleetCode))
	mux.Handle("DELETE /api/fleet/code", s.authed("core.fleet.pair", s.handleFleetCodeEnd))
	mux.Handle("POST /api/fleet/pair", s.authed("core.fleet.pair", s.handleFleetPairWith))
	mux.Handle("DELETE /api/fleet/peers/{fp}", s.authed("core.fleet.pair", s.handleFleetUnpairWith))
	mux.Handle("POST /api/fleet/peers/{fp}/share/preview", s.authed("core.fleet.pair", s.handleSharePreview))
	mux.Handle("POST /api/fleet/peers/{fp}/share", s.authed("core.fleet.pair", s.handleShare))
	mux.Handle("DELETE /api/fleet/peers/{fp}/share", s.authed("core.fleet.pair", s.handleShareEnd))
	mux.Handle("GET /api/prefs/{scope}", s.authed("", s.handleGetPrefs))
	mux.Handle("PUT /api/prefs/{scope}", s.authed("", s.handleSetPrefs))
	mux.Handle("DELETE /api/prefs/{scope}", s.authed("", s.handleDeletePrefs))

	// Inventory and events.
	mux.Handle("GET /api/modules", s.authed("core.module.read", s.handleModules))
	/* Enabling and disabling a module (1.92.0). panel.admin, like an
	 * upgrade: switching what this device IS is not a narrower power than
	 * administering it. */
	mux.Handle("POST /api/modules/{id}", s.authed("panel.admin", s.handleModuleSet))
	// Installing and removing a module's packages (1.94.0).
	mux.Handle("POST /api/modules/{id}/install", s.authed("panel.admin", s.handleModuleInstall))
	mux.Handle("POST /api/modules/{id}/bundle", s.authed("panel.admin", s.handleModuleBundle))
	mux.Handle("POST /api/modules/{id}/remove", s.authed("panel.admin", s.handleModuleRemove))
	mux.Handle("GET /api/modules/job", s.authed("core.module.read", s.handleModuleJob))
	/* Switching Router on for a device that is not a router (1.97.0):
	 * the ports that can become the LAN, and the question about the panel
	 * on the internet side afterwards. */
	/* The profiles page (1.98.0): whether to show it, and "decide later". */
	mux.Handle("GET /api/profiles", s.authed("panel.admin", s.handleProfiles))
	mux.Handle("POST /api/profiles", s.authed("panel.admin", s.handleProfileAnswer))
	mux.Handle("GET /api/modules/router/lan-ports", s.authed("panel.admin", s.handleRouterLANPorts))
	mux.Handle("POST /api/modules/router/wan-access", s.authed("panel.admin", s.handleRouterWANAccess))
	mux.Handle("GET /api/channels", s.authed("core.event.subscribe", s.handleChannels))
	mux.Handle("GET /api/events", s.authed("core.event.subscribe", s.handleEvents))

	// The privileged path, exercised end to end with an empty verb table.
	mux.Handle("POST /api/broker/ping", s.authed("core.broker.ping", s.handleBrokerPing))
	mux.Handle("GET /api/broker/verbs", s.authed("core.broker.ping", s.handleBrokerVerbs))

	// Administration.
	mux.Handle("GET /api/users", s.authed("core.user.read", s.handleListUsers))
	mux.Handle("POST /api/users", s.authed("core.user.write", s.handleCreateUser))
	mux.Handle("GET /api/users/{id}", s.authed("core.user.read", s.handleGetUser))
	mux.Handle("POST /api/users/{id}/password", s.authed("core.user.write", s.handleSetPassword))
	mux.Handle("POST /api/users/{id}/name", s.authed("core.user.write", s.handleSetDisplayName))
	mux.Handle("POST /api/users/{id}/roles", s.authed("core.user.write", s.handleSetRoles))
	mux.Handle("POST /api/users/{id}/disabled", s.authed("core.user.write", s.handleSetDisabled))
	mux.Handle("POST /api/users/{id}/totp-home", s.authed("core.user.write", s.handleSetTOTPHome))
	mux.Handle("POST /api/users/{id}/totp/remove", s.authed("core.user.write", s.handleTOTPRemove))
	mux.Handle("DELETE /api/users/{id}", s.authed("core.user.write", s.handleDeleteUser))
	// SSH access for administrators (1.93.0).
	mux.Handle("GET /api/users/{id}/ssh", s.authed("core.user.read", s.handleUserSSH))
	mux.Handle("POST /api/users/{id}/ssh/keys", s.authed("core.user.write", s.handleUserSSHKeys))
	mux.Handle("POST /api/users/{id}/ssh/adopt", s.authed("core.user.write", s.handleUserSSHAdopt))
	mux.Handle("GET /api/roles", s.authed("core.user.read", s.handleListRoles))
	mux.Handle("GET /api/audit", s.authed("core.audit.read", s.handleAudit))
	// The Activity page's Recent tab (1.120.0): every moment the card shows five of.
	/* What happened, without the audit trail (1.171.0, decision 304):
	 * a permission of its own, which the household role has and every
	 * role that read the audit trail was given. */
	mux.Handle("GET /api/activity", s.authed("core.activity.read", s.handleActivity))
	// Same permission net's own module requires for a read, since this is
	// exactly that: a read of net's own data, just the historical kind net
	// itself does not keep.
	mux.Handle("GET /api/net-history", s.authed("net.access", s.handleNetHistory))
	// Same permission as the net module's own reads: this is net's data,
	// just the part net itself cannot keep because it cannot write.
	mux.Handle("GET /api/net-devices", s.authed("net.access", s.handleNetDevices))
	// The networks besides Home (1.198.0): Isolated and Guest, switched through the firewall's window.
	mux.Handle("GET /api/networks", s.authed("net.access", s.handleNetworks))
	mux.Handle("POST /api/networks", s.authed("fw.ruleset.write", s.thenPending(s.handleSetNetwork)))
	// The ports' roles (1.213.0): the home network's ports, the internet's.
	mux.Handle("GET /api/ports", s.authed("net.access", s.handlePorts))
	mux.Handle("POST /api/ports", s.authed("fw.ruleset.write", s.thenPending(s.handleSetPorts)))
	// No internet for a device, and the Isolated network's exceptions (1.198.1).
	mux.Handle("GET /api/device-internet", s.authed("core.device.pause", s.handleDeviceInternet))
	mux.Handle("POST /api/device-internet", s.authed("core.device.pause", s.handleSetDeviceInternet))
	mux.Handle("GET /api/device-adblock", s.authed("core.device.pause", s.handleDeviceAdblock))
	mux.Handle("POST /api/device-adblock", s.authed("core.device.pause", s.handleSetDeviceAdblock))
	mux.Handle("POST /api/networks/allow", s.authed("fw.ruleset.write", s.handleNetworkAllow))
	// Devices' names and kinds as given (1.197.0), and finding which device is which.
	mux.Handle("GET /api/device-labels", s.authedAny([]string{"net.access", "core.household.read", "core.user.read"}, s.handleDeviceLabels))
	mux.Handle("POST /api/device-label", s.authed("core.user.write", s.handleDeviceLabel))
	// New devices, and where each belongs (1.199.0, device_places.go).
	mux.Handle("GET /api/device-places", s.authedAny([]string{"net.access", "core.user.read"}, s.handleDevicePlaces))
	// Data use per device per month (data_use.go, 1.206.0).
	mux.Handle("GET /api/device-data", s.authedAny([]string{"net.access", "core.user.read"}, s.handleDeviceData))
	mux.Handle("GET /api/device-data/{mac}", s.authedAny([]string{"net.access", "core.user.read"}, s.handleDeviceData))
	mux.Handle("POST /api/device-place", s.authed("core.user.write", s.handleSetDevicePlace))
	// Forgetting a device that is gone (1.224.0): who may give devices to people.
	mux.Handle("POST /api/device-forget", s.authed("core.user.write", s.handleForgetDevice))
	mux.Handle("POST /api/device-find", s.authed("core.user.write", s.handleDeviceFindStart))
	mux.Handle("GET /api/device-find/{token}", s.authed("core.user.write", s.handleDeviceFindState))
	mux.Handle("GET /here/{token}", s.HereHandler(true))
	// Asking for more time without signing in (1.229.0; more.go), on port 80 too.
	mux.Handle("GET /more", s.MoreHandler(true))
	mux.Handle("POST /more", s.MoreHandler(true))
	// Which Wi-Fi each device is on (1.196.0): the access points' and this panel's own.
	mux.Handle("GET /api/wifi-devices", s.authed("net.access", s.handleWiFiDevices))
	// The connections, what each is for, and a far end named (1.156.0; connections.go).
	mux.Handle("GET /api/connections", s.authed("net.access", s.handleConnections))
	// The internet's outages (1.190.0; outages.go).
	mux.Handle("GET /api/outages", s.authed("net.access", s.handleOutages))
	mux.Handle("GET /api/outages.csv", s.authed("net.access", s.handleOutagesCSV))
	mux.Handle("POST /api/connections/name", s.authed("net.write", s.handleFarName))
	// A device kept from a far end, and every one, for the Firewall page (1.157.0; blocks.go).
	mux.Handle("POST /api/connections/block", s.authed("net.write", s.handleBlock))
	mux.Handle("GET /api/connections/blocks", s.authed("net.access", s.handleBlocks))

	/* Blocklists. Under dns.access to read, because they are part of what
	 * the resolver is doing, and dns.conf.write to change -- the same
	 * permission that edits the resolver's settings, since adding a list
	 * changes what the network can reach. */
	mux.Handle("GET /api/blocklists", s.authed("dns.access", s.handleBlocklists))
	mux.Handle("POST /api/blocklists", s.authed("dns.conf.write", s.handleAddBlocklist))
	mux.Handle("POST /api/blocklists/refresh", s.authed("dns.conf.write", s.handleRefreshBlocklists))
	mux.Handle("POST /api/blocklists/{id}", s.authed("dns.conf.write", s.handleBlocklistAction))
	/* Share-only accounts (1.119.0): the NAS page's, in this database. */
	mux.Handle("GET /api/share-accounts", s.authed("nas.access", s.handleShareAccounts))
	mux.Handle("POST /api/share-accounts", s.authed("nas.manage", s.handleAddShareAccount))
	mux.Handle("POST /api/share-accounts/{name}", s.authed("nas.manage", s.handleShareAccountAction))
	/* The logs.
	 *
	 * Listing needs core.log.read; reading one of the logs that names people
	 * and their failed sign-ins needs core.log.sensitive as well. Somebody who
	 * may watch the daemons is not thereby somebody who may read who tried to
	 * get in, and that is a distinction worth being able to grant separately.
	 */
	mux.Handle("GET /api/logs", s.authed("core.log.read", s.handleListLogs))
	mux.Handle("GET /api/logs/{id}", s.authed("core.log.read", s.handleReadLog))

	/* Another panel's pages, through this one (fleet_manage.go, 1.114.0):
	 * this panel's session and CSRF token; that panel's permissions. */
	mux.Handle("/peer/{fp}/", s.authed("core.fleet.read", s.handlePeer))

	// Module namespaces are proxied to their own daemons.
	mux.Handle("/api/m/{id}/", s.authedModule())

	// Module UI bundles, imported by the shell at runtime. Behind a session
	// so the module inventory stays unreadable to an anonymous caller.
	mux.Handle("GET /modules/{id}/{path...}", s.authed("core.module.read", s.handleModuleAsset))

	// Static shell. In production httpd(8) serves this from a chroot and
	// relayd routes only /api to us; this exists so a development machine
	// needs one process, not three.
	if s.cfg.WebDir != "" {
		mux.Handle("/", s.staticHandler())
	}

	return httpx.Chain(s.probeWatch(s.FleetHandler(mux)),
		httpx.TagRequests(),
		httpx.Recover(s.cfg.Logger),
		httpx.StripActorHeaders(),
		httpx.SecurityHeaders(s.cfg.DevMode),
		httpx.AccessLog(s.cfg.Logger, s.cfg.Proxies),
	)
}

// handleModuleAsset serves a file from a module's ui directory.
//
// The manifest already refused an absolute or dot-dot ui path at load time;
// this re-checks the resolved path against the module directory anyway,
// because one validation of an attacker-influenced path is never enough.
func (s *Server) handleModuleAsset(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	mod, ok := s.cfg.Modules.Get(id)
	// A disabled module's page is not served: it never shows (1.92.0).
	if !ok || !mod.Enabled {
		http.NotFound(w, r)
		return
	}

	uiRoot, err := filepath.Abs(filepath.Join(mod.Dir, "ui"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	target, err := filepath.Abs(filepath.Join(uiRoot, filepath.Clean("/"+r.PathValue("path"))))
	if err != nil || target != uiRoot && !strings.HasPrefix(target, uiRoot+string(os.PathSeparator)) {
		http.NotFound(w, r)
		return
	}
	info, err := os.Stat(target)
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeFile(w, r, target)
}

func (s *Server) staticHandler() http.Handler {
	root := http.Dir(s.cfg.WebDir)
	fs := http.FileServer(root)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clean := filepath.Clean(r.URL.Path)
		if strings.HasPrefix(clean, "/api/") || strings.HasPrefix(clean, "/modules/") {
			http.NotFound(w, r)
			return
		}
		// Single page shell: unknown paths fall back to index.html so deep
		// links into a module view survive a reload.
		if clean != "/" {
			if _, err := os.Stat(filepath.Join(s.cfg.WebDir, clean)); os.IsNotExist(err) {
				// No such page: from outside, a probe (1.199.2, relay.go).
				markProbe(r)
				r = r.Clone(r.Context())
				r.URL.Path = "/"
			}
		}
		w.Header().Set("Cache-Control", "no-cache")
		fs.ServeHTTP(w, r)
	})
}

// Housekeeping runs the periodic chores the tier owns.
func (s *Server) Housekeeping(ctx context.Context) {
	sessions := time.NewTicker(10 * time.Minute)
	modules := time.NewTicker(30 * time.Second)
	// Coarser than the dashboard's own live poll (5s): which interfaces exist
	// and what they are doing changes on the order of minutes, and a sample
	// every 60s gives 24 hours of TrafficRetention in 1,440 rows per
	// interface, not tens of thousands.
	traffic := time.NewTicker(60 * time.Second)
	// More often than traffic: the neighbour table is a snapshot of a
	// moving thing, not a monotonic counter, so a missed sweep loses a
	// sighting outright where a missed traffic sample only coarsens a rate
	// the next reading still accounts for.
	presence := time.NewTicker(30 * time.Second)
	outages := time.NewTicker(outagesEvery)
	defer outages.Stop()
	// Pause schedules looked at every 15 seconds (1.140.0; schedule.go).
	every := s.cfg.ScheduleEvery
	if every <= 0 {
		every = 15 * time.Second
	}
	schedules := time.NewTicker(every)
	defer schedules.Stop()
	// The daily allowance's minutes, one a reading (1.141.0; allowance.go).
	usage := time.NewTicker(s.usageEvery())
	defer usage.Stop()
	// The closer look at the line, the cables and the machine (1.144.0; health.go).
	health := time.NewTicker(s.healthEvery())
	defer health.Stop()
	go s.healthTick(ctx)
	/* Hourly, to find the lists whose own daily interval has elapsed --
	 * not to fetch hourly. A ticker matching the refresh interval would
	 * mean a list added at 3pm waits until the next midnight-ish tick;
	 * checking often and fetching rarely decouples the two. */
	blocklists := time.NewTicker(time.Hour)
	defer sessions.Stop()
	defer modules.Stop()
	defer traffic.Stop()
	defer blocklists.Stop()

	/* The default lists, added once on a machine that has none. Here
	 * rather than in New() because it touches the database and
	 * Housekeeping is where this server does work of its own -- and
	 * because a failure should not stop the panel starting. */
	s.ensureDefaultBlocklists(ctx)
	/* Which modules are on, before the first page asks: the proxy refuses
	 * a disabled module's requests from this answer (1.92.0). The broker
	 * may not be up yet; the modules ticker and every module list ask
	 * again. */
	s.refreshModuleStates(ctx)
	/* The Linux accounts of administrators, caught up with whatever
	 * changed while this was not running -- panelctl, a restore, an older
	 * panel (1.93.0). Asked again on the modules tick until the broker
	 * has answered once. */
	s.sshReconcile(ctx)
	/* And a first pass, so a machine that has been off for a week does
	 * not wait an hour for the ticker to notice. Only lists whose
	 * interval has elapsed are fetched, so this is usually a no-op. */
	s.refreshDueBlocklists(ctx)
	// The owner list, when due (1.156.0): in the background, it is seven megabytes.
	go s.refreshOwners(ctx)
	// Newer app versions and undo copies about to go, said once (1.212.0; app_updates.go).
	go s.appUpdatesLoop(ctx)
	/* The download site, when due (1.174.0): a few minutes after starting,
	 * so a panel restarting into a new version is not straight away
	 * fetching. */
	go func() {
		select {
		case <-ctx.Done():
		case <-time.After(s.siteFirst()):
			s.siteTick(ctx)
		}
	}()
	/* Ads let through when the panel stopped: blocked again if their
	 * fifteen minutes are up (1.125.0). */
	s.householdTick(ctx)
	defer presence.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-sessions.C:
			// The Activity card keeps seven days (1.100.0).
			if _, err := s.cfg.Store.PruneMoments(ctx, time.Now()); err != nil {
				s.cfg.Logger.Printf("activity prune: %v", err)
			}
			if n, err := s.cfg.Store.PurgeExpiredSessions(ctx); err != nil {
				s.cfg.Logger.Printf("session purge: %v", err)
			} else if n > 0 {
				s.cfg.Logger.Printf("purged %d expired sessions", n)
			}
			s.logins.sweep()
			s.relayPrune(time.Now())
			if _, err := s.cfg.Store.PruneOutages(ctx, time.Now()); err != nil {
				s.cfg.Logger.Printf("outages prune: %v", err)
			}
		case <-modules.C:
			s.refreshModuleStates(ctx)
			if s.sshDirty() {
				s.sshReconcile(ctx)
			}
			s.cfg.Modules.Recheck()
		case <-traffic.C:
			s.sampleNetTraffic(ctx)
			/* Rolled up on the same tick as the sample.
			 *
			 * A ticker of its own would be a second schedule to reason
			 * about, and there is nothing to roll up that the sampler did
			 * not just produce. Running it more often than the fine
			 * sampler cannot find new data; running it less often only
			 * delays what is already bounded by the bucket size.
			 */
			if err := s.cfg.Store.RollUpTraffic(ctx, time.Now()); err != nil {
				s.cfg.Logger.Printf("traffic rollup: %v", err)
			}
		case <-outages.C:
			s.followOutages(ctx)
		case <-presence.C:
			s.sampleDevicePresence(ctx)
			// Ads let through for fifteen minutes: blocked again when they are up.
			s.householdTick(ctx)
			// A far end blocked by name: the addresses it was given since (1.157.0).
			s.learnBlocks(ctx, "")
		case <-blocklists.C:
			s.refreshDueBlocklists(ctx)
			go s.refreshOwners(ctx)
			// New versions on the download site, once a day (1.174.0).
			go s.siteTick(ctx)
		case <-schedules.C:
			s.rulesTick(ctx)
		case <-usage.C:
			s.usageTick(ctx)
		case <-health.C:
			s.healthTick(ctx)
		}
	}
}
