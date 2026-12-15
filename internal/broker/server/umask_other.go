//go:build !unix

package server

func syscallUmask(int) int { return 0 }
