package apps

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"strings"
	"time"
)

/* Certification (decisions 70 and 73): `panelctl certify <app>` runs the
 * application exactly as its unit would, checks it, and writes a Report.
 * The operator runs it on the Pi (arm64) and the VM (amd64) and the
 * reports ship in the release, in certified/. */

// Check is one thing certify looked at.
type Check struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

// Report is what certify found, for one application on one machine.
type Report struct {
	App     string    `json:"app"`
	Version string    `json:"version"`
	Digest  string    `json:"digest"` // the recipe's: the index
	Arch    string    `json:"arch"`   // GOARCH of the machine it ran on
	Image   string    `json:"image"`  // the image podman chose for it
	Panel   string    `json:"panel"`  // the panel's version
	Podman  string    `json:"podman"`
	OS      string    `json:"os"`
	At      time.Time `json:"at"`
	Passed  bool      `json:"passed"`
	Checks  []Check   `json:"checks"`
}

//go:embed certified
var certifiedFS embed.FS

var reports = loadReports() // app/arch -> report

func loadReports() map[string]Report {
	reports := map[string]Report{}
	entries, _ := fs.Glob(certifiedFS, "certified/*.json")
	for _, e := range entries {
		b, _ := certifiedFS.ReadFile(e)
		var r Report
		if err := json.Unmarshal(b, &r); err != nil {
			panic(fmt.Sprintf("apps: %s: %v", e, err))
		}
		if path.Base(e) != r.App+"-"+r.Arch+".json" {
			panic(fmt.Sprintf("apps: %s is a report for %s on %s", e, r.App, r.Arch))
		}
		reports[r.App+"/"+r.Arch] = r
	}
	return reports
}

/* trusted is the applications a test says to treat as certified
 * (PANEL_TEST_APPS_TRUST, a comma list), from the environment the panel
 * was started with: smoke cannot download anything to certify. */
func trusted(id string) bool {
	for _, t := range strings.Split(os.Getenv("PANEL_TEST_APPS_TRUST"), ",") {
		if t != "" && t == id {
			return true
		}
	}
	return false
}

/* Certified is the report that lets the application be offered on arch,
 * and whether there is one: passed, for this recipe's exact image. A
 * report for another release of the image does not count. */
func Certified(a App, arch string) (Report, bool) {
	if trusted(a.ID) {
		return Report{App: a.ID, Arch: arch, Digest: a.Digest, Passed: true}, true
	}
	r, ok := reports[a.ID+"/"+arch]
	if !ok || !r.Passed || r.Digest != a.Digest || r.Version != a.Version {
		return r, false
	}
	return r, true
}

// Reports is every report there is for the application, by architecture.
func Reports(id string) map[string]Report {
	out := map[string]Report{}
	for k, r := range reports {
		if strings.HasPrefix(k, id+"/") {
			out[r.Arch] = r
		}
	}
	return out
}
