package upgrade

import (
	"os"
	"testing"
)

func TestPlanningARealRelease(t *testing.T) {
	tarball := os.Getenv("PANEL_REAL_RELEASE")
	if tarball == "" {
		t.Skip("no real release named")
	}
	cfg := testConfig(t)
	rel, err := stageFrom(t, cfg, tarball)
	if err != nil {
		t.Fatal(err)
	}
	p, err := PlanFor(cfg, rel)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("onto an empty install: %d changed, full=%v, restart=%v",
		len(p.Changed), p.Full, p.Restart)
	if !p.Full {
		t.Error("a release onto a machine without panel-masterd must be a full restart")
	}
	if _, err := Apply(cfg, rel, 0); err != nil {
		t.Fatal(err)
	}
	p2, err := PlanFor(cfg, rel)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("reinstalling the same release: %d changed, restart=%v",
		len(p2.Changed), p2.Restart)
	if len(p2.Changed) != 0 {
		t.Errorf("reinstalling the same release reported %v as changed", p2.Changed)
	}
}
