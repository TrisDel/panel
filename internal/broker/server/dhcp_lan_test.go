package server

import (
	"fmt"
	"testing"
)

func TestAddrOfInterfaceReadsTheKernel(t *testing.T) {
	// lo always has 127.0.0.1, which makes it the one interface every
	// machine running this test has.
	got := addrOfInterface("lo")
	fmt.Println("  lo ->", got)
	if got != "127.0.0.1" {
		t.Fatalf("expected 127.0.0.1 from lo, got %q", got)
	}
	if addrOfInterface("definitelynot0") != "" {
		t.Fatal("a missing interface should report no address")
	}
	if addrOfInterface("") != "" {
		t.Fatal("an empty name should report no address")
	}
}
