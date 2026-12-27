//go:build linux

package cli

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

func openLinuxPTY(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("cannot open /dev/ptmx in this environment: %v", err)
	}

	var unlock int32
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, master.Fd(), uintptr(syscall.TIOCSPTLCK), uintptr(unsafe.Pointer(&unlock))); errno != 0 {
		_ = master.Close()
		t.Skipf("TIOCSPTLCK failed: %v", errno)
	}

	var ptyNum uint32
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, master.Fd(), uintptr(syscall.TIOCGPTN), uintptr(unsafe.Pointer(&ptyNum))); errno != 0 {
		_ = master.Close()
		t.Skipf("TIOCGPTN failed: %v", errno)
	}

	slavePath := fmt.Sprintf("/dev/pts/%d", ptyNum)
	slave, err := os.OpenFile(slavePath, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		_ = master.Close()
		t.Skipf("cannot open %s: %v", slavePath, err)
	}
	return master, slave
}

func TestTerminalProbeRealPTYAutoAndNever(t *testing.T) {
	master, slave := openLinuxPTY(t)
	defer func() {
		_ = master.Close()
		_ = slave.Close()
	}()

	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")

	if !isTerminalWriter(slave) {
		t.Fatalf("isTerminalWriter(pty slave) = false, want true")
	}
	if !resolveColorEnabled(colorAuto, slave) {
		t.Fatalf("resolveColorEnabled(auto, pty slave) = false, want true")
	}
	if resolveColorEnabled(colorNever, slave) {
		t.Fatalf("resolveColorEnabled(never, pty slave) = true, want false")
	}

	// Verify real CLI run writing to the PTY emits ANSI in auto mode.
	dbPath := setupColorTestDB(t)
	var stderr bytes.Buffer
	code := Run([]string{"--db", dbPath, "list"}, slave, &stderr)
	if code != ExitCodeOK || stderr.Len() > 0 {
		t.Fatalf("PTY list failed: code=%d stderr=%q", code, stderr.String())
	}
	_ = slave.Close()

	outBytes, err := io.ReadAll(master)
	if err != nil && !strings.Contains(err.Error(), "input/output error") {
		t.Fatalf("read PTY master: %v", err)
	}
	out := string(outBytes)
	if !strings.Contains(out, ansiTodoID+"#1"+ansiReset) {
		t.Fatalf("expected ANSI-colored #1 on real PTY in auto mode, got:\n%q", out)
	}
}
