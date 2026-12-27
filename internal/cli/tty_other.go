//go:build !linux && !darwin && !freebsd && !openbsd && !netbsd && !dragonfly && !windows

package cli

func isTerminalFd(uintptr) bool {
	return false
}
