package server

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The broker runs under pledge("stdio rpath wpath cpath unix proc exec"). It has
// no "fattr", deliberately: a privileged process that can change file modes
// anywhere is a broader thing than one that cannot.
//
// A call to Chmod therefore does not fail -- it aborts the process. That cannot
// be tested by running the code on anything but OpenBSD, and it has now escaped
// twice, so this reads the source instead. Set the mode when the file is
// created, which needs no promise.
func TestBrokerNeverChangesFileModes(t *testing.T) {
	banned := regexp.MustCompile(`\.Chmod\(|os\.Chmod\(|Chown\(|Chtimes\(|\.Truncate\(`)

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		body, err := os.ReadFile(filepath.Join(".", e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(body), "\n") {
			if strings.Contains(line, "//") && banned.MatchString(line) {
				continue // a comment about the rule is not a violation of it
			}
			// Startup happens before pledge is applied, and the socket has to
			// be given its owner and mode somewhere. Marking those lines makes
			// the exception visible instead of exempting whole files.
			if strings.Contains(line, "pledge-ok:") {
				continue
			}
			if banned.MatchString(line) {
				t.Errorf("%s:%d needs a pledge promise the broker does not have:\n\t%s",
					e.Name(), i+1, strings.TrimSpace(line))
			}
		}
	}
}
