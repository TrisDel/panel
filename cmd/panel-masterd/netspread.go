package main

import (
	"context"
	"log"
	"runtime"
	"strings"
	"time"

	"panel/internal/netspread"
)

/* spreadNetwork keeps the network ports' work spread over the cores
 * (1.200.0; internal/netspread): asked every minute, as a port brought
 * down and up asks for its interrupt again. panel.conf's net_spread =
 * false leaves the machine as it is. */
func spreadNetwork(ctx context.Context, logger *log.Logger, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	said := ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		said = spreadOnce(logger, said)
	}
}

// spreadOnce spreads them once; said is the last problem logged, so one isn't logged every minute.
func spreadOnce(logger *log.Logger, said string) string {
	ports, irqs, queues, err := netspread.Read("/sys", "/proc")
	if err != nil {
		if err.Error() != said {
			logger.Printf("WARNING: the network ports' cores could not be read: %v", err)
		}
		return err.Error()
	}
	changed, err := netspread.Apply("/proc", netspread.Compute(runtime.NumCPU(), ports, irqs, queues))
	if len(changed) > 0 {
		logger.Printf("the network ports spread over the cores: %s", strings.Join(changed, ", "))
	}
	if err != nil {
		if err.Error() != said {
			logger.Printf("WARNING: the network ports' cores: %v", err)
		}
		return err.Error()
	}
	return ""
}
