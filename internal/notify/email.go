package notify

/* The email (1.210.0). Until now it was plain text, which a mail app shows
 * in a typewriter font with the links bare -- "This mail formatting looks
 * horrible." Now it is two in one: the same plain text, for a watch, a
 * preview line or a text-only reader, and beside it an HTML page in
 * panel's look -- the logo, a coloured label, the title, the words, the
 * facts in a box and the actions as buttons (the mockups' look A).
 *
 * What keeps it safe is what kept the plain text safe: every word is the
 * panel's own, html/template escapes it all, and every link is one the
 * panel made. The logo goes inside the message (two small PNGs, for a
 * light and a dark mail app), so it shows with remote pictures blocked
 * and nothing is fetched from anywhere when it's opened -- no web font
 * either: IBM Plex where it's installed, the system's own font where not.
 *
 * The HTML is tables, as mail apps want; the dark look is a
 * prefers-color-scheme rule, which Apple Mail and others honour and the
 * rest ignore, showing the light one. */

import (
	"bytes"
	"crypto/rand"
	_ "embed"
	"encoding/base32"
	"encoding/base64"
	"html/template"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"time"
)

//go:embed logo-light.png
var logoLight []byte

//go:embed logo-dark.png
var logoDark []byte

// The logo's place in the message: cid: names, the PNGs' own size halved.
const (
	cidLight = "logo-light@panel"
	cidDark  = "logo-dark@panel"
)

// confirmNote is said under buttons that go to a page that asks first.
const confirmNote = "Each button opens a page that asks you to confirm, so a mail scanner can't answer for you."

/* Email is the message as mail: plain text and HTML, the title the
 * subject, the actions as links on lines of their own in the one and
 * buttons in the other. */
func Email(from, to string, m Message, now time.Time) []byte {
	var b bytes.Buffer
	header := func(k, v string) { b.WriteString(k + ": " + v + "\r\n") }
	header("From", "panel <"+from+">")
	header("To", to)
	header("Subject", mime.QEncoding.Encode("utf-8", oneLine(m.Title)))
	header("Date", now.Format(time.RFC1123Z))
	header("Message-ID", "<"+token()+"@"+domainOf(from)+">")
	header("MIME-Version", "1.0")
	header("Auto-Submitted", "auto-generated")

	alt := multipart.NewWriter(&b)
	header("Content-Type", `multipart/alternative; boundary="`+alt.Boundary()+`"`)
	b.WriteString("\r\nThis is a message in two forms, plain text and HTML.\r\n")

	// The plain text, first: a mail app shows the last form it can.
	w, _ := alt.CreatePart(textproto.MIMEHeader{
		"Content-Type":              {"text/plain; charset=utf-8"},
		"Content-Transfer-Encoding": {"8bit"}})
	// CRLF lines; a line starting with "." is escaped by net/smtp's writer, not here.
	for _, line := range strings.Split(plainText(m), "\n") {
		w.Write([]byte(strings.TrimRight(line, "\r") + "\r\n"))
	}

	// The HTML and the two logos it shows, together.
	boundary := multipart.NewWriter(nil).Boundary()
	w, _ = alt.CreatePart(textproto.MIMEHeader{
		"Content-Type": {`multipart/related; type="text/html"; boundary="` + boundary + `"`}})
	rel := multipart.NewWriter(w)
	rel.SetBoundary(boundary)
	hw, _ := rel.CreatePart(textproto.MIMEHeader{
		"Content-Type":              {"text/html; charset=utf-8"},
		"Content-Transfer-Encoding": {"quoted-printable"}})
	qp := quotedprintable.NewWriter(hw)
	qp.Write([]byte(HTML(m)))
	qp.Close()
	for _, img := range []struct {
		cid  string
		data []byte
	}{{cidLight, logoLight}, {cidDark, logoDark}} {
		iw, _ := rel.CreatePart(textproto.MIMEHeader{
			"Content-Type":              {"image/png"},
			"Content-Transfer-Encoding": {"base64"},
			"Content-ID":                {"<" + img.cid + ">"},
			"Content-Disposition":       {`inline; filename="panel.png"`}})
		enc := base64.StdEncoding.EncodeToString(img.data)
		for len(enc) > 76 {
			iw.Write([]byte(enc[:76] + "\r\n"))
			enc = enc[76:]
		}
		iw.Write([]byte(enc + "\r\n"))
	}
	rel.Close()
	alt.Close()
	return b.Bytes()
}

func token() string {
	id := make([]byte, 12)
	rand.Read(id)
	return strings.ToLower(base32.StdEncoding.EncodeToString(id))
}

// plainText is the message as it always was, the facts as lines of their own.
func plainText(m Message) string {
	var body strings.Builder
	body.WriteString(m.Body)
	body.WriteString("\n")
	if len(m.Facts) > 0 {
		body.WriteString("\n")
		for _, f := range m.Facts {
			body.WriteString(f.Name + ": " + f.Value + "\n")
		}
	}
	for _, a := range m.Actions {
		body.WriteString("\n" + a.Label + ":\n" + a.emailURL() + "\n")
	}
	if m.Click != "" {
		body.WriteString("\nOpen panel:\n" + m.Click + "\n")
	}
	body.WriteString("\n-- \nSent by panel. Which messages you get is under your account, Notifications.\n")
	return body.String()
}

func (a Action) emailURL() string {
	if a.EmailURL != "" {
		return a.EmailURL
	}
	return a.URL
}

// tone is a label's colours: light, then dark.
type tone struct{ Ink, Wash, DarkInk, DarkWash, Edge string }

var tones = map[string]tone{
	ToneInfo:      {"#0A66C9", "#E7F1FD", "#7DB6F5", "#1B2F48", "rgba(10,102,201,0.35)"},
	ToneProblem:   {"#8A5A00", "#FBF2E0", "#F0C26B", "#3D2E10", "rgba(196,140,20,0.45)"},
	ToneGood:      {"#0F6E56", "#E4F2EC", "#7FD6B5", "#15372C", "rgba(15,110,86,0.35)"},
	ToneHousehold: {"#0E6F7E", "#E1F2F4", "#7FD3DF", "#173A40", "rgba(14,111,126,0.35)"},
}

type htmlButton struct {
	Label, URL string
	Width      string // a share of the row, when there are several
}

type htmlPage struct {
	Title, Preheader, Label string
	Tone                    tone
	Lines                   []string
	Facts                   [][]Fact // two to a row
	Row                     []htmlButton
	Quiet                   []htmlButton
	Note                    string
	Open                    string // "Open panel" as a link, under buttons
	Host, Account           string
	LogoLight, LogoDark     template.URL
}

// HTML is the message's HTML page, look A of the mockups.
func HTML(m Message) string {
	p := htmlPage{Title: oneLine(m.Title), Label: m.Label, LogoLight: "cid:" + cidLight, LogoDark: "cid:" + cidDark}
	t, ok := tones[m.Tone]
	if !ok {
		t = tones[ToneInfo]
	}
	p.Tone = t
	for _, l := range strings.Split(strings.TrimSpace(m.Body), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			p.Lines = append(p.Lines, l)
		}
	}
	if len(p.Lines) > 0 {
		p.Preheader = p.Lines[0]
	}
	for i := 0; i < len(m.Facts); i += 2 {
		p.Facts = append(p.Facts, m.Facts[i:min(i+2, len(m.Facts))])
	}
	asks := false
	for _, a := range m.Actions {
		bt := htmlButton{Label: a.Label, URL: a.emailURL()}
		if a.EmailURL != "" {
			asks = true
		}
		if a.Quiet {
			p.Quiet = append(p.Quiet, bt)
		} else {
			p.Row = append(p.Row, bt)
		}
	}
	if len(p.Row) > 1 {
		for i := range p.Row {
			// 3% between each: a fixed gap is squeezed away by the shares.
			p.Row[i].Width = strconv.Itoa((100-3*(len(p.Row)-1))/len(p.Row)) + "%"
		}
	}
	if asks {
		p.Note = confirmNote
	}
	if m.Click != "" {
		if len(m.Actions) == 0 {
			p.Row = []htmlButton{{Label: "Open panel", URL: m.Click}}
		} else {
			p.Open = m.Click
		}
		if u, err := url.Parse(m.Click); err == nil && u.Host != "" {
			p.Host = u.Host
			p.Account = u.Scheme + "://" + u.Host + "/#account"
		}
	}
	var b strings.Builder
	if err := page.Execute(&b, p); err != nil {
		return "<p>" + template.HTMLEscapeString(m.Title) + "</p>"
	}
	return b.String()
}

const font = `'IBM Plex Sans',-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,Ubuntu,Cantarell,'Helvetica Neue',Arial,sans-serif`

var page = template.Must(template.New("email").Funcs(template.FuncMap{
	"font": func() template.CSS { return template.CSS(font) },
	"css":  func(s string) template.CSS { return template.CSS(s) },
}).Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="light dark">
<meta name="supported-color-schemes" content="light dark">
<title>{{.Title}}</title>
<style>
@media (prefers-color-scheme: dark) {
  .bg { background: #1A1A1C !important; }
  .card { background: #26262A !important; border-color: #36363B !important; }
  .label { border-color: transparent !important; }
  .ink { color: #F2F2F4 !important; }
  .soft { color: #C9C9CE !important; }
  .muted { color: #A1A1A8 !important; }
  .facts { background: #1F1F22 !important; }
  .quiet { background: #26262A !important; color: #F2F2F4 !important; border-color: #4A4A50 !important; }
  .lnk { color: #7DB6F5 !important; }
  .label { color: {{css .Tone.DarkInk}} !important; background: {{css .Tone.DarkWash}} !important; }
  .logo-l { display: none !important; }
  .logo-d { display: block !important; max-height: none !important; overflow: visible !important; }
}
</style>
</head>
<body class="bg" style="margin:0;padding:0;background:#F2F3F5;">
{{if .Preheader}}<div style="display:none;max-height:0;overflow:hidden;opacity:0;">{{.Preheader}}</div>{{end}}
<table role="presentation" class="bg" width="100%" cellpadding="0" cellspacing="0" border="0" style="background:#F2F3F5;">
<tr><td align="center" style="padding:32px 16px;">
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="max-width:560px;font-family:{{font}};">
<tr><td style="padding:0 2px 18px;">
<img class="logo-l" src="{{.LogoLight}}" width="122" height="28" alt="panel" style="display:block;border:0;height:28px;width:122px;">
<!--[if !mso]><!--><div class="logo-d" style="display:none;max-height:0;overflow:hidden;"><img src="{{.LogoDark}}" width="122" height="28" alt="panel" style="display:block;border:0;height:28px;width:122px;"></div><!--<![endif]-->
</td></tr>
<tr><td class="card" style="background:#FFFFFF;border:1px solid rgba(128,128,128,0.32);border-radius:14px;padding:32px 32px 28px;">
{{if .Label}}<table role="presentation" cellpadding="0" cellspacing="0" border="0"><tr><td class="label" style="background:{{css .Tone.Wash}};color:{{css .Tone.Ink}};border:1px solid {{css .Tone.Edge}};border-radius:999px;padding:3px 10px;font-family:{{font}};font-size:12px;line-height:16px;font-weight:500;">{{.Label}}</td></tr></table>
<div style="height:16px;line-height:16px;font-size:16px;">&nbsp;</div>{{end}}
<h1 class="ink" style="margin:0;font-family:{{font}};font-size:24px;line-height:30px;font-weight:600;color:#1D1D1F;">{{.Title}}</h1>
{{range .Lines}}<p class="soft" style="margin:14px 0 0;font-family:{{font}};font-size:16px;line-height:25px;color:#3A3A40;">{{.}}</p>
{{end}}
{{if .Facts}}<table role="presentation" class="facts" width="100%" cellpadding="0" cellspacing="0" border="0" style="margin-top:20px;background:#F7F8F9;border:1px solid rgba(128,128,128,0.22);border-radius:10px;">
{{range .Facts}}<tr>{{range .}}<td width="50%" valign="top" style="padding:12px 18px;font-family:{{font}};">
<div class="muted" style="font-size:12px;line-height:16px;color:#5F5F66;">{{.Name}}</div>
<div class="ink" style="font-size:16px;line-height:22px;font-weight:500;color:#1D1D1F;">{{.Value}}</div>
</td>{{end}}</tr>
{{end}}</table>{{end}}
{{if .Row}}<table role="presentation" width="{{if gt (len .Row) 1}}100%{{end}}" cellpadding="0" cellspacing="0" border="0" style="margin-top:24px;">
<tr>{{range $i, $b := .Row}}{{if $i}}<td width="3%" style="font-size:0;line-height:0;">&nbsp;</td>{{end}}<td {{if $b.Width}}width="{{$b.Width}}" {{end}}align="center" style="background:#0A66C9;border-radius:10px;">
<a href="{{$b.URL}}" style="display:block;padding:13px {{if $b.Width}}6px{{else}}22px{{end}};white-space:nowrap;font-family:{{font}};font-size:16px;line-height:20px;font-weight:500;color:#FFFFFF;text-decoration:none;">{{$b.Label}}</a></td>{{end}}</tr>
</table>{{end}}
{{range .Quiet}}<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="margin-top:10px;">
<tr><td class="quiet" align="center" style="background:#FFFFFF;border:1px solid #D9D5CC;border-radius:10px;">
<a class="quiet" href="{{.URL}}" style="display:block;padding:12px 22px;font-family:{{font}};font-size:15px;line-height:20px;font-weight:500;color:#1D1D1F;text-decoration:none;">{{.Label}}</a></td></tr>
</table>{{end}}
{{if .Note}}<p class="muted" style="margin:16px 0 0;font-family:{{font}};font-size:13px;line-height:20px;color:#5F5F66;">{{.Note}}</p>{{end}}
{{if .Open}}<p style="margin:16px 0 0;font-family:{{font}};font-size:15px;line-height:20px;"><a class="lnk" href="{{.Open}}" style="color:#0A66C9;text-decoration:none;font-weight:500;">Open panel &rarr;</a></p>{{end}}
</td></tr>
<tr><td class="muted" style="padding:20px 4px 0;font-family:{{font}};font-size:13px;line-height:20px;color:#5F5F66;">
Sent by panel{{if .Host}} at {{.Host}}{{end}}.<br>
Which messages you get: {{if .Account}}<a class="lnk" href="{{.Account}}" style="color:#0A66C9;">your account, Notifications</a>{{else}}your account, Notifications{{end}}.
</td></tr>
</table>
</td></tr>
</table>
</body>
</html>
`))
