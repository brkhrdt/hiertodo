package cli

import (
	"bytes"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
)

func TestNotePipedStdinAndNoInteractiveFlag(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "note_pipe.db")

	var out, errOut bytes.Buffer
	if code := Run([]string{"--db", dbPath, "add", "Build API"}, &out, &errOut); code != 0 {
		t.Fatalf("add #1 failed: %s", errOut.String())
	}
	out.Reset()
	errOut.Reset()
	if code := Run([]string{"--db", dbPath, "add", "Write Docs"}, &out, &errOut); code != 0 {
		t.Fatalf("add #2 failed: %s", errOut.String())
	}

	// 1. `command | todo note <id>` (piped stdin with explicit ID, no -i).
	out.Reset()
	errOut.Reset()
	code := RunWithIO(
		[]string{"--db", dbPath, "note", "1"},
		strings.NewReader("line one\nline two\n"),
		&out, &errOut, false,
	)
	if code != 0 || !strings.Contains(out.String(), "Added note #1 to todo #1") {
		t.Fatalf("piped note with id failed: code=%d out=%s err=%s", code, out.String(), errOut.String())
	}

	// Verify multiline note content was stored.
	out.Reset()
	errOut.Reset()
	if code := Run([]string{"--db", dbPath, "show", "1"}, &out, &errOut); code != 0 {
		t.Fatalf("show #1 failed: %s", errOut.String())
	}
	if !strings.Contains(out.String(), "line one\n    line two") {
		t.Fatalf("expected multiline piped note in show #1:\n%s", out.String())
	}

	// 2. `command | todo note` (piped stdin without ID, no -i -> picks todo via /dev/tty).
	origOpenTTY := openTTY
	t.Cleanup(func() { openTTY = origOpenTTY })
	openTTY = func() (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("#2\n")), nil
	}

	out.Reset()
	errOut.Reset()
	code = RunWithIO(
		[]string{"--db", dbPath, "note"},
		strings.NewReader("Piped from command output\n"),
		&out, &errOut, false,
	)
	if code != 0 || !strings.Contains(out.String(), "Added note #2 to todo #2") {
		t.Fatalf("piped note without id failed: code=%d out=%s err=%s", code, out.String(), errOut.String())
	}

	out.Reset()
	errOut.Reset()
	if code := Run([]string{"--db", dbPath, "show", "2"}, &out, &errOut); code != 0 {
		t.Fatalf("show #2 failed: %s", errOut.String())
	}
	if !strings.Contains(out.String(), "Piped from command output") {
		t.Fatalf("expected piped note in show #2:\n%s", out.String())
	}

	// 3. `todo note -m 'notes to add'` without ID (no -i) picks todo via /dev/tty when stdin is not TTY.
	openTTY = func() (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("docs\n\n")), nil
	}
	out.Reset()
	errOut.Reset()
	code = RunWithIO(
		[]string{"--db", dbPath, "note", "-m", "Added via -m without -i"},
		strings.NewReader(""),
		&out, &errOut, false,
	)
	if code != 0 || !strings.Contains(out.String(), "Added note #3 to todo #2") {
		t.Fatalf("note -m without id failed: code=%d out=%s err=%s", code, out.String(), errOut.String())
	}

	// 4. `todo note -m 'notes to add'` on interactive TTY (no -i) picks todo from stdin.
	out.Reset()
	errOut.Reset()
	code = RunWithIO(
		[]string{"--db", dbPath, "note", "-m", "Added via -m on TTY"},
		strings.NewReader("#1\n"),
		&out, &errOut, true,
	)
	if code != 0 || !strings.Contains(out.String(), "Added note #4 to todo #1") {
		t.Fatalf("note -m on TTY failed: code=%d out=%s err=%s", code, out.String(), errOut.String())
	}

	// 5. Cancelling picker during `command | todo note` exits cleanly without adding a note.
	openTTY = func() (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("q\n")), nil
	}
	out.Reset()
	errOut.Reset()
	code = RunWithIO(
		[]string{"--db", dbPath, "note"},
		strings.NewReader("Should not be added\n"),
		&out, &errOut, false,
	)
	if code != 0 || !strings.Contains(errOut.String(), "Cancelled.") {
		t.Fatalf("expected clean cancel, code=%d out=%s err=%s", code, out.String(), errOut.String())
	}

	// 6. Empty stdin returns error without invoking openTTY.
	openTTYCalled := false
	openTTY = func() (io.ReadCloser, error) {
		openTTYCalled = true
		return nil, errors.New("should not be called")
	}
	out.Reset()
	errOut.Reset()
	code = RunWithIO([]string{"--db", dbPath, "note"}, strings.NewReader("   \n"), &out, &errOut, false)
	if code == 0 || openTTYCalled {
		t.Fatalf("expected error on empty stdin without opening tty: code=%d called=%v err=%s", code, openTTYCalled, errOut.String())
	}

	out.Reset()
	errOut.Reset()
	code = RunWithIO([]string{"--db", dbPath, "note", "1"}, strings.NewReader(""), &out, &errOut, false)
	if code == 0 || !strings.Contains(errOut.String(), "note text is required") {
		t.Fatalf("expected note text required error: code=%d err=%s", code, errOut.String())
	}

	// 7. Piped stdin without ID when no /dev/tty is available returns a clear error.
	openTTY = func() (io.ReadCloser, error) {
		return nil, errors.New("no tty")
	}
	out.Reset()
	errOut.Reset()
	code = RunWithIO([]string{"--db", dbPath, "note"}, strings.NewReader("Some piped note\n"), &out, &errOut, false)
	if code == 0 || !strings.Contains(errOut.String(), "pass a todo ID") {
		t.Fatalf("expected missing tty guidance error: code=%d err=%s", code, errOut.String())
	}
}
