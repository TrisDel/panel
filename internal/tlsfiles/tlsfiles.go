/* Package tlsfiles picks the certificate panel-api answers with (1.150.0;
 * design/appliances.md, decision 232): the panel's name's, from Let's
 * Encrypt, to a browser that asks for that name; the panel's own to one
 * that asks by address, or for any other name, as before.
 *
 * Both are read from their files, and again when a file changes -- looked
 * at no more than every Every -- so a renewed certificate is served
 * without restarting the panel. A file that cannot be read keeps what was
 * there: a renewal half-written is not a reason to stop answering. */
package tlsfiles

import (
	"crypto/tls"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Loader is the certificates, and the name the second is for.
type Loader struct {
	// Cert and Key are the panel's own.
	Cert, Key string
	// NamedDir holds the name's: cert.pem, key.pem, and name.
	NamedDir string
	Every    time.Duration
	Now      func() time.Time

	mu      sync.Mutex
	checked time.Time
	own     *tls.Certificate
	ownAt   time.Time
	named   *tls.Certificate
	namedAt time.Time
	name    string
}

func (l *Loader) now() time.Time {
	if l.Now != nil {
		return l.Now()
	}
	return time.Now()
}

func mtime(paths ...string) time.Time {
	var latest time.Time
	for _, p := range paths {
		if fi, err := os.Stat(p); err == nil && fi.ModTime().After(latest) {
			latest = fi.ModTime()
		}
	}
	return latest
}

// refresh reads what changed; with l.mu held.
func (l *Loader) refresh() {
	every := l.Every
	if every == 0 {
		every = 30 * time.Second
	}
	if l.own != nil && l.now().Sub(l.checked) < every {
		return
	}
	l.checked = l.now()
	if at := mtime(l.Cert, l.Key); l.own == nil || at.After(l.ownAt) {
		if c, err := tls.LoadX509KeyPair(l.Cert, l.Key); err == nil {
			l.own, l.ownAt = &c, at
		}
	}
	if l.NamedDir == "" {
		return
	}
	cert, key, namef := filepath.Join(l.NamedDir, "cert.pem"), filepath.Join(l.NamedDir, "key.pem"), filepath.Join(l.NamedDir, "name")
	at := mtime(cert, key, namef)
	if at.IsZero() {
		l.named, l.name = nil, "" // taken away
		return
	}
	if l.named == nil || at.After(l.namedAt) {
		c, err := tls.LoadX509KeyPair(cert, key)
		b, nerr := os.ReadFile(namef)
		if err == nil && nerr == nil {
			l.named, l.namedAt, l.name = &c, at, strings.TrimSpace(string(b))
		}
	}
}

// Name is the name the second certificate is for, or "".
func (l *Loader) Name() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.refresh()
	return l.name
}

// GetCertificate is for tls.Config.
func (l *Loader) GetCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.refresh()
	if l.named != nil && l.name != "" && strings.EqualFold(hello.ServerName, l.name) {
		return l.named, nil
	}
	if l.own == nil {
		return nil, errors.New("the panel's certificate could not be read")
	}
	return l.own, nil
}
