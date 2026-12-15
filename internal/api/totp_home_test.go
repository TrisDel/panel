package api

import (
	"context"
	"testing"
)

/* A second factor is needed from outside only (decision 247): at home an
 * account signs in by its password alone, unless an administrator asks for
 * the code at home too (1.187.0, decision 376). From outside the code is
 * always asked, whatever that says. */
func TestASecondFactorIsAskedAtHomeOnlyWhenWanted(t *testing.T) {
	ctx := context.Background()
	const key = "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP"

	// Home, by default: the password alone.
	p := mkTestPanel(t)
	admin := userID(t, p.st, "admin1")
	if err := p.st.EnrolTOTP(ctx, admin, key); err != nil {
		t.Fatal(err)
	}
	c2 := &panelClient{t: t, h: p.srv.Handler()}
	if code, out := c2.do("POST", "/api/session", `{"username":"admin1","password":"admin pass 1"}`); code != 200 {
		t.Fatalf("at home by default, without the code: %d %v", code, out)
	}

	// An administrator asks for it at home too.
	if code, out := p.c.do("POST", "/api/users/"+itoa(admin)+"/totp-home", `{"ask":true}`); code != 200 {
		t.Fatalf("setting it: %d %v", code, out)
	}
	if u, _ := p.st.GetUser(ctx, admin); !u.TOTPHomeAsk || !u.TOTPEnabled {
		t.Fatalf("not kept: %+v", u)
	}
	c3 := &panelClient{t: t, h: p.srv.Handler()}
	if code, out := c3.do("POST", "/api/session", `{"username":"admin1","password":"admin pass 1"}`); code != 401 || errCode(out) != "totp_required" {
		t.Fatalf("asked at home once it is wanted: %d %v", code, out)
	}
	if code, out := c3.do("POST", "/api/session", `{"username":"admin1","password":"admin pass 1","totp":"`+totpNow(key)+`"}`); code != 200 {
		t.Fatalf("at home, with the code: %d %v", code, out)
	}

	// And taken back, it is the password alone again.
	if code, out := p.c.do("POST", "/api/users/"+itoa(admin)+"/totp-home", `{"ask":false}`); code != 200 {
		t.Fatalf("taking it back: %d %v", code, out)
	}
	c4 := &panelClient{t: t, h: p.srv.Handler()}
	if code, out := c4.do("POST", "/api/session", `{"username":"admin1","password":"admin pass 1"}`); code != 200 {
		t.Errorf("at home after it was taken back: %d %v", code, out)
	}

	// From outside, the code is asked whatever the option says.
	_, home, b := outsideHome(t)
	hadmin := userID(t, home.st, "admin1")
	if err := home.st.EnrolTOTP(ctx, hadmin, key); err != nil {
		t.Fatal(err)
	}
	base := "https://home.example.com"
	if code, out := call(t, b, "POST", base+"/api/session", `{"username":"admin1","password":"admin pass 1"}`, nil); code != 401 || errCode(out) != "totp_required" {
		t.Errorf("from outside, without the code: %d %v", code, out)
	}
	if code, out := call(t, b, "POST", base+"/api/session", `{"username":"admin1","password":"admin pass 1","totp":"`+totpAt(key, 1)+`"}`, nil); code != 200 {
		t.Errorf("from outside, with the code: %d %v", code, out)
	}
}
