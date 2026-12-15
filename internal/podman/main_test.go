package podman

import (
	"testing"

	"panel/internal/testns"
)

/* In namespaces of their own (1.145.7): the containers these run join
 * podman's default network, whose set-up loads "ip filter" and "ip nat"
 * into the kernel and switches IPv4 forwarding on -- on the machine
 * running the tests, before this. */
func TestMain(m *testing.M) { testns.Main(m) }
