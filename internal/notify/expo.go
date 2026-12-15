package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

/* Expo sends to the panel app on a phone (1.214.0; decision 27's "push
 * notifications through Apple's service ... optional, and off unless
 * switched on"). The operator chose Expo's push service over talking to
 * Apple directly: EAS already holds the app's Apple push key, so the
 * panel holds nothing; what is said passes through Expo's servers, as
 * ntfy's passes through ntfy.sh.
 *
 * One request for every phone of an account: the same message to each
 * token. What comes back per token is a ticket: "ok", or an error, of
 * which DeviceNotRegistered means the app is gone from that phone and the
 * token is to be forgotten (Gone). The receipts Expo offers later are not
 * asked for: a message lost between Expo and Apple is not one the panel
 * could send again any better. */

// ExpoPushURL is Expo's push API.
const ExpoPushURL = "https://exp.host/--/api/v2/push/send"

// expoToken is what an Expo push token looks like.
var expoToken = regexp.MustCompile(`^Expo(nent)?PushToken\[[A-Za-z0-9_-]{8,200}\]$`)

// ExpoToken says a string is an Expo push token.
func ExpoToken(t string) bool { return expoToken.MatchString(t) }

// Expo is the push service.
type Expo struct {
	URL    string // ExpoPushURL, or a test's
	Client *http.Client
}

// ExpoResult is how a send went, per token: Gone are to be forgotten.
type ExpoResult struct {
	Gone     []string
	Problems []string
}

type expoMessage struct {
	To                string         `json:"to"`
	Title             string         `json:"title"`
	Body              string         `json:"body,omitempty"`
	Data              map[string]any `json:"data,omitempty"`
	Sound             string         `json:"sound,omitempty"`
	Priority          string         `json:"priority,omitempty"`
	CategoryID        string         `json:"categoryId,omitempty"`
	InterruptionLevel string         `json:"interruptionLevel,omitempty"`
	TTL               int            `json:"ttl,omitempty"`
}

// Send sends m to each token.
func (e Expo) Send(ctx context.Context, tokens []string, m Message) ExpoResult {
	var res ExpoResult
	if len(tokens) == 0 {
		return res
	}
	body := m.Body
	if len(m.Facts) > 0 {
		var fs []string
		for _, f := range m.Facts {
			fs = append(fs, f.Name+" "+f.Value)
		}
		if body != "" {
			body += "\n"
		}
		body += strings.Join(fs, " · ")
	}
	level := "active"
	if m.Priority >= 4 {
		level = "time-sensitive"
	} else if m.Priority > 0 && m.Priority <= 2 {
		level = "passive"
	}
	var msgs []expoMessage
	for _, t := range tokens {
		data := map[string]any{}
		for k, v := range m.Data {
			data[k] = v
		}
		if m.Click != "" {
			data["click"] = m.Click
		}
		msgs = append(msgs, expoMessage{To: t, Title: m.Title, Body: body, Data: data, Sound: "default",
			Priority: "high", CategoryID: m.Category, InterruptionLevel: level, TTL: 3600})
	}
	raw, _ := json.Marshal(msgs)
	url := e.URL
	if url == "" {
		url = ExpoPushURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		res.Problems = append(res.Problems, err.Error())
		return res
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	client := e.Client
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		res.Problems = append(res.Problems, "Expo could not be reached: "+err.Error())
		return res
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		res.Problems = append(res.Problems, fmt.Sprintf("Expo answered %d: %s", resp.StatusCode, strings.TrimSpace(string(b))))
		return res
	}
	var out struct {
		Data []struct {
			Status  string `json:"status"`
			Message string `json:"message"`
			Details struct {
				Error string `json:"error"`
			} `json:"details"`
		} `json:"data"`
	}
	if err := json.Unmarshal(b, &out); err != nil {
		res.Problems = append(res.Problems, "Expo's answer could not be read")
		return res
	}
	for i, t := range out.Data {
		if t.Status == "ok" || i >= len(tokens) {
			continue
		}
		if t.Details.Error == "DeviceNotRegistered" {
			res.Gone = append(res.Gone, tokens[i])
			continue
		}
		res.Problems = append(res.Problems, "Expo: "+strings.TrimSpace(t.Message+" "+t.Details.Error))
	}
	return res
}
