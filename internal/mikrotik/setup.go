package mikrotik

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// The names of what the panel makes on an AP.
const (
	UserName  = "panel"
	GroupName = "panel"
	/* The certificates' names begin so; each setup adds a tag of its own
	 * ("panel-https-x7k2…", 1.210.4), so none it makes needs an old one
	 * gone first. */
	CertName = "panel-https"
	CAName   = "panel-ca" // what signs CertName on the AP (1.210.3)
	comment  = "Made by the panel: it reads and changes this AP's Wi-Fi"
)

/* Policies are what the panel's group may do: read and write (the Wi-Fi's
 * settings), sensitive (a password -- to show it and to put it back),
 * test (the Wi-Fi's monitor), and the API itself -- "rest-api" from the
 * RouterOS that has it, "api" and "web" on one that does not (fallback). */
const (
	Policies         = "read,write,test,sensitive,api,rest-api"
	policiesFallback = "read,write,test,sensitive,api,web"
)

// Login is what the person adding an AP types: its address and its admin login.
type Login struct {
	Addr netip.Addr
	Port uint16 // the HTTPS port, when it is not 443 (0: 443, or what the AP says its service uses)
	// HTTPPort is plain HTTP's, tried when HTTPS does not answer (0: 80).
	HTTPPort uint16
	User     string
	Pass     string
}

// Account is what the panel keeps of an AP: its own login there, and the pin.
type Account struct {
	Base     string `json:"base"`
	User     string `json:"user"`
	Pass     string `json:"pass"`
	Pin      string `json:"pin"`
	From     string `json:"from,omitempty"` // the address the panel's account may log in from
	Identity string `json:"identity,omitempty"`
	Board    string `json:"board,omitempty"`
	Version  string `json:"version,omitempty"`
	// Made says what was made on the AP, for the person and the audit trail.
	Made []string `json:"made,omitempty"`
}

// ErrLogin is the AP refusing the login it was given.
var ErrLogin = errors.New("the access point refused that login: check the user and the password")

/* ErrNoREST is an AP that answers but has no REST API: RouterOS 6, or a
 * 7 older than 7.9 with only plain HTTP on. */
var ErrNoREST = errors.New("the access point answers, but not its REST API: it needs RouterOS 7.9 or newer " +
	"(System > Packages > Check for updates), or its HTTPS service switched on (IP > Services > www-ssl)")

/* Bootstrap sets the panel up on an AP with the admin login, and forgets
 * the login (see the package's comment). Safe to run again: what it finds
 * already made it makes over. */
func Bootstrap(ctx context.Context, l Login) (*Account, error) {
	if !l.Addr.IsValid() {
		return nil, errors.New("no address")
	}
	if l.User == "" {
		return nil, errors.New("the access point's admin user is needed")
	}
	acct := &Account{User: UserName}
	httpsPort := l.Port
	if httpsPort == 0 {
		httpsPort = 443
	}

	// HTTPS first: an AP that has it on is spoken to that way from the start.
	admin := NewClient("https://"+HostPort(l.Addr, httpsPort), l.User, l.Pass, "")
	defer admin.Close()
	res, err := admin.One(ctx, "/system/resource")
	switch {
	case err == nil:
		acct.Base, acct.Pin = admin.Base, admin.Seen()
	case IsStatus(err, http.StatusUnauthorized):
		return nil, ErrLogin
	case isError(err):
		return nil, ErrNoREST
	default:
		// No HTTPS: over plain HTTP, once, to switch it on.
		hp := l.HTTPPort
		if hp == 0 {
			hp = 80
		}
		plain := NewClient("http://"+HostPort(l.Addr, hp), l.User, l.Pass, "")
		defer plain.Close()
		res, err = plain.One(ctx, "/system/resource")
		switch {
		case err == nil:
		case IsStatus(err, http.StatusUnauthorized):
			return nil, ErrLogin
		case isError(err):
			return nil, ErrNoREST
		default:
			return nil, fmt.Errorf("nothing answers at %s, over HTTPS or HTTP: check the address, and that the access point is on "+
				"(%v)", l.Addr, err)
		}
		if err := needSeven(res["version"]); err != nil {
			return nil, err
		}
		fp, cn, made, err := makeCert(ctx, plain, l.Addr)
		if err != nil {
			return nil, err
		}
		port, err := httpsOn(ctx, plain, made.cert)
		if err != nil {
			return nil, err
		}
		clearOld(ctx, plain, made)
		if l.Port == 0 && port != 0 {
			httpsPort = port
		}
		acct.Made = append(acct.Made, "a certificate ("+made.cert+", signed by "+made.ca+")", "its HTTPS service, with that certificate")
		admin.Close()
		admin = NewClient("https://"+HostPort(l.Addr, httpsPort), l.User, l.Pass, "")
		defer admin.Close()
		/* The service starts a moment after it is switched on. The pin is
		 * the fingerprint the AP gave over the session above, or -- should
		 * its fingerprint be written another way than this package's --
		 * the certificate that bears the name just made for it, which only
		 * that session knew. */
		var lastErr error
		for i := 0; i < 20; i++ {
			if res, lastErr = admin.One(ctx, "/system/resource"); lastErr == nil {
				break
			}
			if IsStatus(lastErr, http.StatusUnauthorized) {
				return nil, ErrLogin
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(500 * time.Millisecond):
			}
		}
		if lastErr != nil {
			return nil, fmt.Errorf("the access point's HTTPS service was switched on, and does not answer: %w", lastErr)
		}
		seen := admin.Seen()
		if seen != fp && admin.SeenName() != cn {
			return nil, ErrPin
		}
		acct.Base, acct.Pin = admin.Base, seen
	}
	if err := needSeven(res["version"]); err != nil {
		return nil, err
	}
	admin.setPin(acct.Pin)

	// The panel's group and user, its password long and random.
	pass, err := password(32)
	if err != nil {
		return nil, err
	}
	if err := ensureGroup(ctx, admin); err != nil {
		return nil, err
	}
	from := admin.Local()
	if err := ensureUser(ctx, admin, pass, from); err != nil {
		return nil, err
	}
	acct.Made = append(acct.Made, "a user group ("+GroupName+")", "a user ("+UserName+"), allowed in from "+from.String()+" only")
	acct.Pass, acct.From = pass, from.String()

	// As itself, from now on.
	me := NewClient(acct.Base, acct.User, acct.Pass, acct.Pin)
	defer me.Close()
	var id Item
	for i := 0; i < 10; i++ { // a user just made can take a moment to be let in
		if id, err = me.One(ctx, "/system/identity"); err == nil || !IsStatus(err, http.StatusUnauthorized) {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
	if err != nil {
		return nil, fmt.Errorf("the panel's own account on the access point does not work: %w", err)
	}
	acct.Identity, acct.Board, acct.Version = id["name"], res["board-name"], res["version"]
	return acct, nil
}

func isError(err error) bool {
	var e *Error
	return errors.As(err, &e)
}

// needSeven refuses RouterOS 6: no REST, and no Wi-Fi package the panel speaks.
func needSeven(v string) error {
	major, _, _ := Version(v)
	if major != 0 && major < 7 {
		return fmt.Errorf("the access point runs RouterOS %s; the panel needs 7.9 or newer", strings.Fields(v)[0])
	}
	return nil
}

// Version reads "7.16.2 (stable)" as 7, 16, 2.
func Version(v string) (major, minor, patch int) {
	f := strings.Fields(v)
	if len(f) == 0 {
		return
	}
	p := strings.SplitN(f[0], ".", 3)
	num := func(i int) int {
		if i >= len(p) {
			return 0
		}
		s := p[i]
		for j, ch := range s {
			if ch < '0' || ch > '9' {
				s = s[:j]
				break
			}
		}
		n, _ := strconv.Atoi(s)
		return n
	}
	return num(0), num(1), num(2)
}

/* makeCert makes the panel's certificate on the AP and signs it there:
 * EC, so a small AP signs it in a moment rather than a minute. Its
 * fingerprint as the AP gives it, the common name it was made with, and
 * the names it and its CA have.
 *
 * Signed by a CA of its own, made just before (1.210.3). It used to sign
 * itself, "sign panel-https" with no ca=, and the operator's AP said
 * "400 Bad Request: failure: CA not found": a certificate without
 * key-cert-sign can't sign, itself included. A CA (key-cert-sign,
 * crl-sign) signing itself and then the server's certificate is how
 * RouterOS's manual does it. Nothing trusts that CA but the AP: panel
 * pins the server's certificate, not the CA.
 *
 * New names each time (1.210.4): removing the unsigned panel-https the
 * failed try left, his AP said "missing or invalid resource identifier",
 * and setup stopped there. Now nothing waits on a removal; clearOld
 * tidies afterwards, as far as the AP lets it. */
type certNames struct{ cert, ca string }

func makeCert(ctx context.Context, c *Client, addr netip.Addr) (string, string, certNames, error) {
	tag, err := password(10)
	if err != nil {
		return "", "", certNames{}, err
	}
	tag = strings.ToLower(tag)
	cn := "panel-" + tag
	made := certNames{cert: CertName + "-" + tag, ca: CAName + "-" + tag}
	if err := c.Do(ctx, http.MethodPut, "/certificate", map[string]string{
		"name": made.ca, "common-name": cn + "-ca", "key-size": "prime256v1",
		"days-valid": "3650", "key-usage": "key-cert-sign,crl-sign",
	}, nil); err != nil {
		return "", "", made, fmt.Errorf("making a CA on the access point: %w", err)
	}
	if err := c.Do(ctx, http.MethodPost, "/certificate/sign", map[string]string{"number": made.ca}, nil); err != nil {
		return "", "", made, fmt.Errorf("signing the CA on the access point: %w", err)
	}
	if _, err := signed(ctx, c, made.ca); err != nil {
		return "", "", made, err
	}
	if err := c.Do(ctx, http.MethodPut, "/certificate", map[string]string{
		"name": made.cert, "common-name": cn, "subject-alt-name": "IP:" + addr.String(), "key-size": "prime256v1",
		"days-valid": "3650", "key-usage": "digital-signature,key-encipherment,tls-server",
	}, nil); err != nil {
		return "", "", made, fmt.Errorf("making a certificate on the access point: %w", err)
	}
	if err := c.Do(ctx, http.MethodPost, "/certificate/sign", map[string]string{"number": made.cert, "ca": made.ca}, nil); err != nil {
		return "", "", made, fmt.Errorf("signing the certificate on the access point: %w", err)
	}
	fp, err := signed(ctx, c, made.cert)
	if err != nil {
		return "", "", made, err
	}
	return fp, cn, made, nil
}

/* clearOld removes the panel's earlier certificates from the AP, once
 * HTTPS serves the new one: any named panel-https or panel-ca, with or
 * without a tag, but the two just made -- servers first, as removing a
 * CA takes what it signed. By its .id, else by name with /remove; one the
 * AP won't remove stays, harmless, and setup goes on. */
func clearOld(ctx context.Context, c *Client, keep certNames) {
	all, err := c.Items(ctx, "/certificate")
	if err != nil {
		return
	}
	ours := func(name, base string) bool { return name == base || strings.HasPrefix(name, base+"-") }
	for _, base := range []string{CertName, CAName} {
		for _, it := range all {
			name := it["name"]
			if !ours(name, base) || name == keep.cert || name == keep.ca {
				continue
			}
			if id := it[".id"]; id != "" && c.Do(ctx, http.MethodDelete, "/certificate/"+itemID(id), nil, nil) == nil {
				continue
			}
			_ = c.Do(ctx, http.MethodPost, "/certificate/remove", map[string]string{"numbers": name}, nil)
		}
	}
}

// signed waits for the AP to finish signing a certificate: its fingerprint.
func signed(ctx context.Context, c *Client, name string) (string, error) {
	for i := 0; i < 60; i++ {
		got, err := c.Items(ctx, "/certificate?name="+url.QueryEscape(name))
		if err != nil {
			return "", err
		}
		if len(got) == 1 && got[0]["fingerprint"] != "" {
			return normPin(got[0]["fingerprint"]), nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return "", errors.New("the access point did not finish signing " + name)
}

// httpsOn switches www-ssl on with the panel's certificate: the port it answers on.
func httpsOn(ctx context.Context, c *Client, cert string) (uint16, error) {
	svc, err := c.Items(ctx, "/ip/service?name=www-ssl")
	if err != nil || len(svc) != 1 {
		if err == nil {
			err = errors.New("no www-ssl service")
		}
		return 0, fmt.Errorf("reading the access point's services: %w", err)
	}
	if err := c.Do(ctx, http.MethodPatch, "/ip/service/"+itemID(svc[0][".id"]),
		map[string]string{"certificate": cert, "disabled": "false"}, nil); err != nil {
		return 0, fmt.Errorf("switching the access point's HTTPS service on: %w", err)
	}
	port, _ := strconv.Atoi(svc[0]["port"])
	if port <= 0 || port > 65535 {
		port = 0
	}
	return uint16(port), nil
}

func ensureGroup(ctx context.Context, c *Client) error {
	have, err := c.Items(ctx, "/user/group?name="+url.QueryEscape(GroupName))
	if err != nil {
		return fmt.Errorf("reading the access point's user groups: %w", err)
	}
	set := func(policy string) error {
		if len(have) > 0 {
			return c.Do(ctx, http.MethodPatch, "/user/group/"+itemID(have[0][".id"]),
				map[string]string{"policy": policy, "comment": comment}, nil)
		}
		return c.Do(ctx, http.MethodPut, "/user/group", map[string]string{"name": GroupName, "policy": policy, "comment": comment}, nil)
	}
	if err := set(Policies); err != nil {
		// A RouterOS without the rest-api policy refuses the name: the older set.
		if !isError(err) {
			return err
		}
		if err2 := set(policiesFallback); err2 != nil {
			return fmt.Errorf("making the panel's user group on the access point: %w", err)
		}
	}
	return nil
}

func ensureUser(ctx context.Context, c *Client, pass string, from netip.Addr) error {
	have, err := c.Items(ctx, "/user?name="+url.QueryEscape(UserName))
	if err != nil {
		return fmt.Errorf("reading the access point's users: %w", err)
	}
	bits := 32
	if from.Is6() {
		bits = 128
	}
	v := map[string]string{"group": GroupName, "password": pass, "comment": comment}
	if from.IsValid() {
		v["address"] = netip.PrefixFrom(from, bits).String()
	}
	if len(have) > 0 {
		v["disabled"] = "false"
		err = c.Do(ctx, http.MethodPatch, "/user/"+itemID(have[0][".id"]), v, nil)
	} else {
		v["name"] = UserName
		err = c.Do(ctx, http.MethodPut, "/user", v, nil)
	}
	if err != nil {
		return fmt.Errorf("making the panel's user on the access point: %w", err)
	}
	return nil
}

const passChars = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"

// password is n characters, random, of letters and digits nobody misreads.
func password(n int) (string, error) {
	var b strings.Builder
	max := big.NewInt(int64(len(passChars)))
	for i := 0; i < n; i++ {
		x, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", err
		}
		b.WriteByte(passChars[x.Int64()])
	}
	return b.String(), nil
}
