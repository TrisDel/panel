package notify

import (
	"bytes"
	"encoding/base64"
	"html/template"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"strings"
	"testing"
	"time"
)

/* The email as a mail app reads it (1.210.0): plain text and HTML side by
 * side, the HTML with its two logos inside the message; the words escaped,
 * the buttons the links that ask, the lesser one apart, the facts in a box
 * and the note under buttons that go to a page asking first. */
func TestEmailIsPlainTextAndHTMLWithTheLogoInside(t *testing.T) {
	m := Message{Title: `Noor <script>alert(1)</script> asks for more time`, Body: "Noor's internet is paused, or nearly.\n<b>bold</b>",
		Click: "https://panel.example/#household", Label: "Household", Tone: ToneHousehold,
		Facts: []Fact{{"Down at", "17:16"}, {"Back at", "17:22"}, {"Today", "the 2nd time"}},
		Actions: []Action{
			{Label: "15 min", URL: "https://panel.example/api/notify/answer", POST: true, EmailURL: "https://panel.example/api/notify/answer?t=a"},
			{Label: "30 min", URL: "https://panel.example/api/notify/answer", POST: true, EmailURL: "https://panel.example/api/notify/answer?t=b"},
			{Label: "1 hour", URL: "https://panel.example/api/notify/answer", POST: true, EmailURL: "https://panel.example/api/notify/answer?t=c"},
			{Label: "Say no", URL: "https://panel.example/api/notify/answer?t=d", EmailURL: "https://panel.example/api/notify/answer?t=d", Quiet: true}}}
	raw := Email("panel@example.nl", "robin@example.nl", m, time.Date(2026, 11, 13, 23, 15, 0, 0, time.UTC))
	for i, line := range strings.Split(string(raw), "\r\n") {
		if len(line) > 998 {
			t.Fatalf("line %d is %d long: mail servers refuse past 998", i, len(line))
		}
	}
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	mt, params, _ := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if mt != "multipart/alternative" {
		t.Fatalf("the message is %s", mt)
	}
	alt := multipart.NewReader(msg.Body, params["boundary"])
	plain, err := alt.NextPart()
	if err != nil || !strings.HasPrefix(plain.Header.Get("Content-Type"), "text/plain") {
		t.Fatalf("plain text first: %v %v", err, plain.Header)
	}
	text, _ := io.ReadAll(plain)
	for _, want := range []string{"15 min:\r\nhttps://panel.example/api/notify/answer?t=a", "Say no:\r\nhttps://panel.example/api/notify/answer?t=d",
		"Down at: 17:16\r\n", "Open panel:\r\nhttps://panel.example/#household"} {
		if !strings.Contains(string(text), want) {
			t.Errorf("the plain text lacks %q:\n%s", want, text)
		}
	}
	relPart, err := alt.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	mt, params, _ = mime.ParseMediaType(relPart.Header.Get("Content-Type"))
	if mt != "multipart/related" {
		t.Fatalf("the second form is %s", mt)
	}
	rel := multipart.NewReader(relPart, params["boundary"])
	hp, err := rel.NextPart()
	if err != nil || !strings.HasPrefix(hp.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("the HTML: %v", err)
	}
	h, _ := io.ReadAll(quotedprintable.NewReader(hp))
	html := string(h)
	cids := map[string]bool{}
	for {
		p, err := rel.NextPart()
		if err != nil {
			break
		}
		b, _ := io.ReadAll(p)
		png, _ := base64.StdEncoding.DecodeString(strings.ReplaceAll(string(b), "\r\n", ""))
		if !bytes.HasPrefix(png, []byte("\x89PNG")) {
			t.Errorf("%s is no PNG", p.Header.Get("Content-ID"))
		}
		cids[strings.Trim(p.Header.Get("Content-ID"), "<>")] = true
	}
	if !cids[cidLight] || !cids[cidDark] || !strings.Contains(html, `src="cid:`+cidLight+`"`) || !strings.Contains(html, `src="cid:`+cidDark+`"`) {
		t.Errorf("the logos: %v", cids)
	}
	if strings.Contains(html, "<script>") || strings.Contains(html, "<b>bold") || !strings.Contains(html, "&lt;script&gt;") {
		t.Error("the words were not escaped")
	}
	for _, want := range []string{
		`href="https://panel.example/api/notify/answer?t=a"`, `width="31%"`, ">Say no<", `class="quiet"`, template.HTMLEscapeString(confirmNote), ">Household<",
		">Down at<", ">17:22<", ">the 2nd time<", "Open panel &rarr;", `href="https://panel.example/#account"`, "at panel.example.", "#0E6F7E",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("the HTML lacks %q", want)
		}
	}
	if strings.Contains(html, `href="https://panel.example/api/notify/answer"`) {
		t.Error("a button acts from a mail scanner: it must go to the page that asks")
	}

	// No actions: the page it's about is the one button; no note.
	html = HTML(Message{Title: "panel can reach you", Body: "Nothing is wrong.", Click: "https://panel.example/", Label: "Test message"})
	if !strings.Contains(html, ">Open panel</a>") || strings.Contains(html, "mail scanner") || strings.Contains(html, "Open panel &rarr;") || !strings.Contains(html, "#0A66C9") {
		t.Errorf("a message with only a page:\n%s", html)
	}
	// Nothing to link: no button, no account link, still a page.
	html = HTML(Message{Title: "x", Body: "y"})
	if strings.Contains(html, "<a ") || !strings.Contains(html, "Sent by panel.") {
		t.Errorf("a message with no links:\n%s", html)
	}
	if got := ntfyText(Message{Body: "It's back now.", Facts: []Fact{{"Down at", "17:16"}, {"Back at", "17:22"}}}); got != "It's back now.\nDown at 17:16 · Back at 17:22" {
		t.Errorf("ntfy's facts: %q", got)
	}
}
