/* Package notify sends a message to a person's phone or inbox (1.205.0;
 * design/appliances.md, decisions 417-420): ntfy, for a phone, and email
 * through the household's own mail provider.
 *
 * The operator asked for "the major chat apps depending on what someone's
 * preference is"; WhatsApp sends only through Meta's paid business
 * platform, Signal has no API but an unofficial client with a number of
 * its own, and "Nobody uses telegram here. So email and ntfy might be
 * better." ntfy.sh, chosen over a server of our own: nothing to run, and
 * a phone's push goes through it either way.
 *
 * A Message is said once, the same in both: a title, the words, the page
 * it is about, and up to three actions -- buttons in ntfy, links in the
 * email. The email is plain text and HTML in one (1.210.0, email.go): the
 * HTML is the panel's own words, escaped, so nothing in it can be made to
 * look like something else. */
package notify

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/smtp"
	"strconv"
	"strings"
	"time"
)

// Message is what is sent.
type Message struct {
	Title string
	Body  string
	// Priority, ntfy's 1-5: 3 the default, 4 a problem, 2 a quiet word.
	Priority int
	// Tags are ntfy's: a word each, some of which its app shows as an emoji ("warning").
	Tags []string
	// Click opens the page it is about, when the notification is tapped; "" none.
	Click string
	// Actions are buttons in ntfy, links in an email.
	Actions []Action
	/* Label is the email's small coloured word above the title ("Problem",
	 * "Household"); Tone its colour, one of the Tone constants. Facts are
	 * the details, a box in the email and a line in ntfy (1.210.0). */
	Label string
	Tone  string
	Facts []Fact
	/* For the panel app's push (1.214.0, expo.go): Category picks the
	 * buttons the app shows when the notification is held ("ask", "left",
	 * "bedtime"), Data what the app needs to act on them. Neither is said
	 * in ntfy or an email. */
	Category string
	Data     map[string]any
}

// Fact is one detail: "Down at", "17:16".
type Fact struct{ Name, Value string }

// An email's label colours.
const (
	ToneInfo      = "info"      // blue: a test, a new device
	ToneProblem   = "problem"   // amber
	ToneGood      = "good"      // green: fixed
	ToneHousehold = "household" // teal: time, asks
)

/* Action is a button. POST is done by the phone itself, without opening
 * anything (ntfy's "http" action); otherwise it opens URL (its "view"). An
 * email gives the link either way: a mail scanner opens links, so a link
 * in an email must only show a page that asks, never act. EmailURL is that
 * page's, when it differs. */
type Action struct {
	Label    string
	URL      string
	POST     bool
	Body     string
	EmailURL string
	// Quiet is a lesser button in an email, on a line of its own ("Say no").
	Quiet bool
}

// NtfyServer is where a topic is published, unless one is given.
const NtfyServer = "https://ntfy.sh"

// Ntfy publishes to a topic.
type Ntfy struct {
	Server string
	Client *http.Client
}

/* NewTopic is a topic nobody guesses: on ntfy.sh, a topic is a password --
 * whoever knows it reads it. 26 characters of base32, 130 bits. */
func NewTopic() string {
	b := make([]byte, 16)
	rand.Read(b)
	return "panel-" + strings.ToLower(strings.TrimRight(base32.StdEncoding.EncodeToString(b), "="))
}

// ValidTopic is what ntfy takes: letters, digits, - and _, 1 to 64.
func ValidTopic(t string) bool {
	if t == "" || len(t) > 64 {
		return false
	}
	for _, r := range t {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

// Send publishes m to topic.
func (n Ntfy) Send(ctx context.Context, topic string, m Message) error {
	if !ValidTopic(topic) {
		return errors.New("not an ntfy topic")
	}
	server := strings.TrimRight(n.Server, "/")
	if server == "" {
		server = NtfyServer
	}
	body := map[string]any{"topic": topic, "title": m.Title, "message": ntfyText(m)}
	if m.Priority > 0 {
		body["priority"] = m.Priority
	}
	if len(m.Tags) > 0 {
		body["tags"] = m.Tags
	}
	if m.Click != "" {
		body["click"] = m.Click
	}
	var acts []map[string]any
	for _, a := range m.Actions {
		if len(acts) == 3 { // ntfy's most
			break
		}
		if a.POST {
			act := map[string]any{"action": "http", "label": a.Label, "url": a.URL, "method": "POST", "clear": true}
			if a.Body != "" {
				act["body"] = a.Body
				act["headers"] = map[string]string{"Content-Type": "application/json"}
			}
			acts = append(acts, act)
		} else {
			acts = append(acts, map[string]any{"action": "view", "label": a.Label, "url": a.URL, "clear": true})
		}
	}
	if len(acts) > 0 {
		body["actions"] = acts
	}
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	c := n.Client
	if c == nil {
		c = &http.Client{Timeout: 20 * time.Second}
	}
	resp, err := c.Do(req)
	if err != nil {
		return fmt.Errorf("ntfy did not answer: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		got, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return fmt.Errorf("ntfy said %d: %s", resp.StatusCode, strings.TrimSpace(string(got)))
	}
	return nil
}

/* SMTP is the household's mail provider. Security: "starttls" (port 587,
 * the usual), "tls" (465), or "none" -- refused for a password unless the
 * server is this machine, as net/smtp refuses it. */
type SMTP struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Security string `json:"security"`
	Username string `json:"username"`
	Password string `json:"password,omitempty"`
	From     string `json:"from"`
	// Timeout for the whole conversation; 30 s when zero.
	Timeout time.Duration `json:"-"`
	// TLS, for tests: the server's certificate pool and name.
	TLS *tls.Config `json:"-"`
}

// Ready says enough is filled in to send.
func (s SMTP) Ready() bool { return s.Host != "" && s.Port > 0 && s.From != "" }

// Check says what's wrong with the settings, as a person would put it.
func (s SMTP) Check() error {
	switch {
	case s.Host == "" || strings.ContainsAny(s.Host, " /:@"):
		return errors.New("the mail server's name, like smtp.example.com")
	case s.Port <= 0 || s.Port > 65535:
		return errors.New("the mail server's port, usually 587 or 465")
	case s.Security != "starttls" && s.Security != "tls" && s.Security != "none":
		return errors.New("how to connect: STARTTLS, TLS or none")
	case !ValidAddress(s.From):
		return errors.New("the address the mail comes from")
	}
	return nil
}

// ValidAddress is a plain user@domain, nothing more: no names, no lists, nothing a header could carry.
func ValidAddress(a string) bool {
	if len(a) > 254 || strings.ContainsAny(a, " \t\r\n<>,;\"()[]\\") {
		return false
	}
	at := strings.LastIndexByte(a, '@')
	return at > 0 && at < len(a)-3 && strings.Contains(a[at:], ".")
}

// Send mails m to one address.
func (s SMTP) Send(ctx context.Context, to string, m Message) error {
	if err := s.Check(); err != nil {
		return err
	}
	if !ValidAddress(to) {
		return errors.New("not an email address")
	}
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	if dl, ok := ctx.Deadline(); ok && time.Until(dl) < timeout {
		timeout = time.Until(dl)
	}
	addr := net.JoinHostPort(s.Host, strconv.Itoa(s.Port))
	tc := s.TLS
	if tc == nil {
		tc = &tls.Config{ServerName: s.Host, MinVersion: tls.VersionTLS12}
	}
	d := net.Dialer{Timeout: timeout}
	var conn net.Conn
	var err error
	if s.Security == "tls" {
		conn, err = tls.DialWithDialer(&d, "tcp", addr, tc)
	} else {
		conn, err = d.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("the mail server did not answer: %w", err)
	}
	conn.SetDeadline(time.Now().Add(timeout))
	c, err := smtp.NewClient(conn, s.Host)
	if err != nil {
		conn.Close()
		return fmt.Errorf("the mail server: %w", err)
	}
	defer c.Close()
	if s.Security == "starttls" {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return errors.New("the mail server doesn't offer STARTTLS")
		}
		if err := c.StartTLS(tc); err != nil {
			return fmt.Errorf("the mail server's TLS: %w", err)
		}
	}
	if s.Username != "" {
		if err := c.Auth(smtp.PlainAuth("", s.Username, s.Password, s.Host)); err != nil {
			return fmt.Errorf("the mail server refused the username or password: %w", err)
		}
	}
	if err := c.Mail(s.From); err != nil {
		return fmt.Errorf("the mail server refused the sender: %w", err)
	}
	if err := c.Rcpt(to); err != nil {
		return fmt.Errorf("the mail server refused %s: %w", to, err)
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(Email(s.From, to, m, time.Now())); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("the mail server did not take it: %w", err)
	}
	return c.Quit()
}

// ntfyText is the words, and the facts on a line under them.
func ntfyText(m Message) string {
	if len(m.Facts) == 0 {
		return m.Body
	}
	var fs []string
	for _, f := range m.Facts {
		fs = append(fs, f.Name+" "+f.Value)
	}
	return strings.TrimSpace(m.Body + "\n" + strings.Join(fs, " · "))
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func domainOf(addr string) string {
	if at := strings.LastIndexByte(addr, '@'); at >= 0 {
		return addr[at+1:]
	}
	return "panel"
}
