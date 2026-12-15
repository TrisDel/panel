package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"panel/internal/netprobe"
)

type answers struct{}

func (answers) Ping(ctx context.Context, addr string) (time.Duration, error) {
	return 12 * time.Millisecond, nil
}

/* GET /line (1.144.0): the module's routes build -- a second GET /health
 * would have made the mux panic as the module started -- and the line
 * answers with the echoes kept and the cables read from this machine. */
func TestTheLineIsAnswered(t *testing.T) {
	h := routes(log.New(io.Discard, "", 0), "", nil, nil, "", nil, &homeCards{}, nil, newPulse(pulseKeep), nil, make(chan struct{}))
	saved := line
	line = &netprobe.Prober{Pinger: answers{}}
	defer func() { line = saved }()
	line.Round(context.Background(), netprobe.Targets("192.168.1.1"), time.Now())

	req := httptest.NewRequest(http.MethodGet, "/line", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("without net.access: %d", rec.Code)
	}
	req.Header.Set("X-Panel-Grants", "net.access")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var got struct {
		Line  netprobe.Report  `json:"line"`
		Every int              `json:"every_seconds"`
		Links *[]netprobe.Link `json:"links"`
		Why   string           `json:"links_unavailable"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if len(got.Line.Targets) != 3 || got.Line.Targets[0].Role != "gateway" || got.Line.Targets[1].AvgMs != 12 || got.Every != 10 {
		t.Errorf("the line: %+v", got)
	}
	if got.Links == nil && got.Why == "" {
		t.Errorf("neither the cables nor why not: %s", rec.Body)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != 200 {
		t.Errorf("the module's own /health: %d", rec.Code)
	}
}
