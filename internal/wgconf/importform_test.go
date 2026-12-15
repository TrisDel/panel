package wgconf

import (
	"testing"
	"time"
)

func TestWhatTheImportFormProducesParses(t *testing.T) {
	/* The form in modules/vpn-linux/ui/import.js builds a wg-quick file
	 * and puts it through this parser rather than assembling a model
	 * directly -- one path to a tunnel instead of two, so everything the
	 * parser checks applies to a filled-in form as well.
	 *
	 * That only holds if what the form writes is really a configuration.
	 * This is the exact text it produced in a stub run.
	 */
	const fromForm = `[Interface]
PrivateKey = aFq0hFV7dsQQrfDLPjHqEDVaGpIWZVBnMvJ1YoRZ3Ug=
Address = 10.66.4.19/32
DNS = 10.66.0.1

[Peer]
PublicKey = ilQqQxEIk5bueQ/qnuIYgb6FzelvrEEk09WXp6M4ORI=
AllowedIPs = 0.0.0.0/0
Endpoint = de-fra.example.net:51820
`
	got, err := Parse(fromForm)
	if err != nil {
		t.Fatalf("the form produced something the parser refuses: %v", err)
	}
	if len(got.Unread) != 0 {
		t.Fatalf("lines the parser did not understand: %v", got.Unread)
	}
	c := got.Config
	c.Interface = "wg0"
	c.PublicKey, _ = PublicKeyOf(c.PrivateKey)
	if problems := c.Validate(); len(problems) > 0 {
		t.Fatalf("the form produced an invalid tunnel: %v", problems)
	}
	if c.Serves() {
		t.Fatal("a form with no listen port should dial out")
	}
	if _, err := c.Render(time.Now()); err != nil {
		t.Fatalf("it will not render: %v", err)
	}
}

func TestAFormWithAMissingFieldIsRefusedWithAReason(t *testing.T) {
	// Somebody who leaves the endpoint out gets told, rather than getting
	// a tunnel that comes up and dials nothing.
	const noPeer = "[Interface]\nPrivateKey = aFq0hFV7dsQQrfDLPjHqEDVaGpIWZVBnMvJ1YoRZ3Ug=\nAddress = 10.66.4.19/32\n"
	if _, err := Parse(noPeer); err == nil {
		t.Fatal("a configuration with no peer was accepted")
	}
}
