package notify

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

/* ntfy: the JSON its API takes -- the topic, title, words, priority, the
 * page to open, a POST button with its body and a view button. */
func TestNtfyIsSentAsItsAPITakesIt(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("%s %s %s", r.Method, r.URL.Path, r.Header.Get("Content-Type"))
		}
		json.NewDecoder(r.Body).Decode(&got)
	}))
	defer srv.Close()
	topic := NewTopic()
	if !ValidTopic(topic) || len(topic) < 30 || topic == NewTopic() {
		t.Fatalf("a topic: %q", topic)
	}
	err := Ntfy{Server: srv.URL}.Send(context.Background(), topic, Message{Title: "Aiden asks for 30 more minutes", Body: "His time for today is used up.",
		Priority: 4, Tags: []string{"hourglass"}, Click: "https://router.example/#household",
		Actions: []Action{{Label: "Give 30 min", URL: "https://router.example/api/notify/answer", POST: true, Body: `{"t":"x"}`},
			{Label: "Open panel", URL: "https://router.example/#household"}}})
	if err != nil {
		t.Fatal(err)
	}
	acts, _ := got["actions"].([]any)
	if got["topic"] != topic || got["title"] != "Aiden asks for 30 more minutes" || got["priority"] != float64(4) || got["click"] != "https://router.example/#household" || len(acts) != 2 {
		t.Fatalf("%v", got)
	}
	a0, a1 := acts[0].(map[string]any), acts[1].(map[string]any)
	if a0["action"] != "http" || a0["method"] != "POST" || a0["body"] != `{"t":"x"}` || a1["action"] != "view" {
		t.Errorf("the buttons: %v", acts)
	}
	if err := (Ntfy{Server: srv.URL}).Send(context.Background(), "no spaces allowed", Message{}); err == nil {
		t.Error("a topic that isn't one, sent")
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "too many", 429) }))
	defer bad.Close()
	if err := (Ntfy{Server: bad.URL}).Send(context.Background(), topic, Message{Title: "x"}); err == nil || !strings.Contains(err.Error(), "429") {
		t.Errorf("a refusal: %v", err)
	}
}

/* Email, through a mail server that takes what it's given: the sign-in,
 * the envelope, and a plain-text message with the actions as the links
 * that ask (EmailURL), a subject made safe, a line of "." kept. */
func TestEmailIsSentThroughTheMailServer(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	type seen struct{ auth, from, to, data string }
	done := make(chan seen, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		r, w := bufio.NewReader(c), c
		say := func(s string) { io.WriteString(w, s+"\r\n") }
		var got seen
		say("220 mail.example ESMTP")
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\r\n")
			switch {
			case strings.HasPrefix(line, "EHLO"):
				say("250-mail.example")
				say("250 AUTH PLAIN")
			case strings.HasPrefix(line, "AUTH PLAIN "):
				b, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(line, "AUTH PLAIN "))
				got.auth = string(b)
				say("235 ok")
			case strings.HasPrefix(line, "MAIL FROM:"):
				got.from = line
				say("250 ok")
			case strings.HasPrefix(line, "RCPT TO:"):
				got.to = line
				say("250 ok")
			case line == "DATA":
				say("354 go on")
				var b strings.Builder
				for {
					l, _ := r.ReadString('\n')
					if l == ".\r\n" {
						break
					}
					b.WriteString(l)
				}
				got.data = b.String()
				say("250 queued")
			case line == "QUIT":
				say("221 bye")
				done <- got
				return
			default:
				say("250 ok")
			}
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	s := SMTP{Host: "127.0.0.1", Port: port, Security: "none", Username: "panel@example.nl", Password: "secret", From: "panel@example.nl"}
	m := Message{Title: "Aiden asks for 30\r\nBcc: x@evil more minutes", Body: "His time is used up.\n.\nThat's all.", Click: "https://router.example/#household",
		Actions: []Action{{Label: "Give 30 min", URL: "https://router.example/api/notify/answer", POST: true, EmailURL: "https://router.example/api/notify/answer?t=give"}}}
	if err := s.Send(context.Background(), "robin@example.nl", m); err != nil {
		t.Fatal(err)
	}
	var got seen
	select {
	case got = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the mail server heard nothing")
	}
	if got.auth != "\x00panel@example.nl\x00secret" || got.from != "MAIL FROM:<panel@example.nl>" || got.to != "RCPT TO:<robin@example.nl>" {
		t.Errorf("the envelope: %+v", got)
	}
	d := got.data
	if !strings.Contains(d, "Subject: Aiden asks for 30 Bcc: x@evil more minutes\r\n") || strings.Contains(d, "\r\nBcc:") {
		t.Errorf("a subject that could add a header: %q", d)
	}
	if !strings.Contains(d, "Give 30 min:\r\nhttps://router.example/api/notify/answer?t=give\r\n") || !strings.Contains(d, "\r\n..\r\nThat's all.") ||
		!strings.Contains(d, "Content-Type: text/plain; charset=utf-8") || !strings.Contains(d, "Open panel:\r\nhttps://router.example/#household") {
		t.Errorf("the message: %q", d)
	}
	for _, bad := range []string{"a@b", "x y@z.nl", "<a@b.nl>", "a@b.nl,c@d.nl", "a@b.nl\r\nBcc: c@d.nl"} {
		if ValidAddress(bad) {
			t.Errorf("%q taken as an address", bad)
		}
	}
	if (SMTP{Host: "smtp.x.nl", Port: 587, Security: "starttls", From: "a@b.nl"}).Check() != nil || (SMTP{Host: "smtp x", Port: 587, Security: "starttls", From: "a@b.nl"}).Check() == nil {
		t.Error("the settings' check")
	}
}
