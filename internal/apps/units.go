package apps

import (
	"net/http"
	"strconv"
	"time"
)

/* An app's units, images and health check. Until 1.219.0 an app could
 * have companions -- containers of their own beside it, with secrets the
 * installer made -- which only UniFi's controller had (its MongoDB, 1.193.0).
 * UniFi went with that release ("we will not be supporting that anymore,
 * so no code for that"), and the machinery with it: an app is one
 * container, its page plain HTTP on this machine's networks. */

// Units are the app's units: its own.
func (a App) Units() []string { return []string{a.Unit()} }

// Refs are every image it runs: its own.
func (a App) Refs() []string { return []string{a.Ref()} }

// DownloadSize is what installing it downloads on arch.
func (a App) DownloadSize(arch string) int64 { return a.Sizes[arch] }

// HealthClient is where its health check is asked on this machine, and the client to ask it with.
func HealthClient(a App) (string, *http.Client) {
	return "http://127.0.0.1:" + strconv.Itoa(a.Health.Port) + a.Health.Path, &http.Client{Timeout: 5 * time.Second}
}
