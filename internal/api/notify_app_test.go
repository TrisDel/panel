package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"panel/internal/notify"
)

/* The panel app's push, through Expo (1.214.0): a message goes to each of
 * the account's phones with an address, saying which panel it is from; a
 * phone Expo says the app is gone from is forgotten; an account with the
 * app on and no phone left is told so. */
func TestNotificationsReachThePanelAppThroughExpo(t *testing.T) {
	var bodies []string
	gone := false
	expo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
		if gone {
			w.Write([]byte(`{"data":[{"status":"error","message":"gone","details":{"error":"DeviceNotRegistered"}}]}`))
			return
		}
		w.Write([]byte(`{"data":[{"status":"ok","id":"x"}]}`))
	}))
	defer expo.Close()
	api, st := phonePanel(t)
	api.cfg.ExpoURL = expo.URL
	api.cfg.CertFingerprint = "AB:CD:EF:01:23:45:67:89:AA:BB"
	ctx := context.Background()
	_, tok := pairPhone(t, &panelClient{t: t, h: api.Handler()}, "anna", "household pass 1", "Anna's iPhone")
	phone, code, _ := fromToken(t, api, tok)
	if code != 200 {
		t.Fatal(code)
	}
	if _, got := phone.do("POST", "/api/phone/push", `{"token":"ExponentPushToken[annasphone0001]"}`); got["ok"] != true {
		t.Fatal(got)
	}
	p := api.notifyPrefsOf(ctx, "anna")
	if !p.App {
		t.Fatal("the app not switched on with the first address")
	}
	m := notify.Message{Title: "Sam asks for more time", Category: "ask", Data: map[string]any{"kind": "ask"}}
	if probs := api.notifySend(ctx, "anna", p, m); len(probs) != 0 {
		t.Fatalf("problems: %v", probs)
	}
	var sent []map[string]any
	json.Unmarshal([]byte(bodies[0]), &sent)
	d, _ := sent[0]["data"].(map[string]any)
	if len(sent) != 1 || sent[0]["to"] != "ExponentPushToken[annasphone0001]" || sent[0]["categoryId"] != "ask" ||
		d["panel"] != "pabcdef0123456789" || d["kind"] != "ask" {
		t.Errorf("sent: %s", bodies[0])
	}
	// Gone from the phone: forgotten, and said.
	gone = true
	api.notifySend(ctx, "anna", p, m)
	if ps, _ := st.PushPhones(ctx, mustUser(t, api, "anna")); len(ps) != 0 {
		t.Errorf("still kept: %v", ps)
	}
	if probs := api.notifySend(ctx, "anna", p, m); len(probs) != 1 || !strings.Contains(probs[0], "no phone with the panel app") {
		t.Errorf("nowhere to send: %v", probs)
	}
}

func mustUser(t *testing.T, api *Server, name string) int64 {
	t.Helper()
	u, err := api.cfg.Store.GetUserByUsername(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	return u.ID
}
