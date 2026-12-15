//go:build !linux

package httpx

import "errors"

// Elsewhere the kernel's own retransmission timeout is what there is.
func setUserTimeout(uintptr, int) {}

func userTimeout(uintptr) (int, error) { return 0, errors.New("TCP_USER_TIMEOUT is Linux's") }
