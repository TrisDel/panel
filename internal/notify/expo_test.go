package notify

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

/* The panel app's push through Expo (1.214.0): each token one message,
 * with the buttons' category, what the app acts on, and how urgent; a token
 * Expo no longer knows is said to be gone; Expo's other errors said. */
func TestExpoSendsAndSaysWhichTokensAreGone(t *testing.T) {
	var got []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &got)
		if r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("content type %q", r.Header.Get("Content-Type"))
		}
		w.Write([]byte(`{"data":[{"status":"ok","id":"a"},{"status":"error","message":"not registered","details":{"error":"DeviceNotRegistered"}},{"status":"error","message":"too big","details":{"error":"MessageTooBig"}}]}`))
	}))
	defer srv.Close()
	toks := []string{"ExponentPushToken[aaaaaaaaaa]", "ExponentPushToken[bbbbbbbbbb]", "ExponentPushToken[cccccccccc]"}
	res := Expo{URL: srv.URL}.Send(context.Background(), toks, Message{Title: "Mila asks for more time", Body: "How much more?",
		Priority: 4, Click: "https://panel.home/#household", Category: "ask", Data: map[string]any{"kind": "ask", "panel": "p0123"}})
	if len(got) != 3 || got[0]["to"] != toks[0] || got[0]["categoryId"] != "ask" || got[0]["interruptionLevel"] != "time-sensitive" ||
		got[0]["title"] != "Mila asks for more time" {
		t.Fatalf("sent: %v", got)
	}
	data, _ := got[1]["data"].(map[string]any)
	if data["kind"] != "ask" || data["panel"] != "p0123" || data["click"] != "https://panel.home/#household" {
		t.Errorf("data: %v", data)
	}
	if strings.Join(res.Gone, ",") != toks[1] || len(res.Problems) != 1 || !strings.Contains(res.Problems[0], "MessageTooBig") {
		t.Errorf("result: %+v", res)
	}
}

func TestExpoTokens(t *testing.T) {
	for tok, ok := range map[string]bool{
		"ExponentPushToken[xxxxxxxxxxxxxxxxxxxxxx]": true,
		"ExpoPushToken[xxxxxxxxxxxxxxxxxxxxxx]":     true,
		"ExponentPushToken[short]":                  false,
		"ExponentPushToken[a b]":                    false,
		"https://evil/":                             false,
		"":                                          false,
	} {
		if ExpoToken(tok) != ok {
			t.Errorf("%q: %v", tok, !ok)
		}
	}
}
