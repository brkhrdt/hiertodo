package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var ansiEscapeRe = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func stripANSI(s string) string {
	return ansiEscapeRe.ReplaceAllString(s, "")
}

func runColorCLI(t *testing.T, dbPath string, args ...string) (int, string, string) {
	t.Helper()
	full := append([]string{"--db", dbPath}, args...)
	var out, errOut bytes.Buffer
	code := Run(full, &out, &errOut)
	return code, out.String(), errOut.String()
}

func mustRunColorCLI(t *testing.T, dbPath string, args ...string) string {
	t.Helper()
	code, out, errOut := runColorCLI(t, dbPath, args...)
	if code != ExitCodeOK {
		t.Fatalf("cli %v failed (code=%d): stderr=%q stdout=%q", args, code, errOut, out)
	}
	return out
}

func setupColorTestDB(t *testing.T) string {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "color.db")

	// Include literal "#999" in topic/desc/note to verify only genuine todo IDs are colored,
	// and non-ASCII Unicode text ("Café", "Über") to verify rune-accurate case-insensitive match ranges.
	mustRunColorCLI(t, dbPath, "add", "Ship TLS and Café #999", "--mode", "list", "-d", "Check tls cert at Café #999")
	mustRunColorCLI(t, dbPath, "add", "-p", "1", "Verify TLS handshake", "-d", "Ensure ÜBER tls config")
	mustRunColorCLI(t, dbPath, "note", "2", "Note mentions TLS and über café #999 twice: tls")
	mustRunColorCLI(t, dbPath, "meta", "set", "1", "env", "prod")
	return dbPath
}

func TestColorModesRedirectAndEnvOverrides(t *testing.T) {
	dbPath := setupColorTestDB(t)

	// Default (auto) to a non-TTY writer (bytes.Buffer / redirected stdout) is plain.
	autoRedirected := mustRunColorCLI(t, dbPath, "list")
	if ansiEscapeRe.MatchString(autoRedirected) {
		t.Fatalf("expected plain output on non-TTY in auto mode, got:\n%q", autoRedirected)
	}

	// Explicit --color always emits ANSI even on non-TTY, and stripping ANSI matches plain verbatim.
	alwaysGlobal := mustRunColorCLI(t, dbPath, "--color", "always", "list")
	if !strings.Contains(alwaysGlobal, ansiTodoID+"#1"+ansiReset) {
		t.Fatalf("expected colored todo ID #1 in --color always output, got:\n%q", alwaysGlobal)
	}
	if stripANSI(alwaysGlobal) != autoRedirected {
		t.Fatalf("stripped --color always output differed from plain:\ngot:\n%s\nwant:\n%s", stripANSI(alwaysGlobal), autoRedirected)
	}

	// Subcommand --color always and --color never override global --color.
	alwaysSub := mustRunColorCLI(t, dbPath, "list", "--color", "always")
	if alwaysSub != alwaysGlobal {
		t.Fatalf("list --color always differed from --color always list")
	}
	neverOverride := mustRunColorCLI(t, dbPath, "--color", "always", "list", "--color", "never")
	if neverOverride != autoRedirected {
		t.Fatalf("subcommand --color never did not override global --color always:\n%q", neverOverride)
	}

	// Simulate TTY stdout for auto mode, NO_COLOR, TERM=dumb, and explicit overrides.
	origTTY := isTerminalWriter
	isTerminalWriter = func(io.Writer) bool { return true }
	defer func() { isTerminalWriter = origTTY }()

	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")
	autoTTY := mustRunColorCLI(t, dbPath, "list")
	if !strings.Contains(autoTTY, ansiTodoID+"#1"+ansiReset) {
		t.Fatalf("expected color in auto mode on TTY, got:\n%q", autoTTY)
	}

	// Explicit --color never disables color even on a TTY.
	neverTTY := mustRunColorCLI(t, dbPath, "--color", "never", "list")
	if ansiEscapeRe.MatchString(neverTTY) {
		t.Fatalf("expected no ANSI with --color never on TTY, got:\n%q", neverTTY)
	}

	// NO_COLOR disables auto mode on TTY, while --color always still forces color.
	t.Setenv("NO_COLOR", "1")
	if ansiEscapeRe.MatchString(mustRunColorCLI(t, dbPath, "list")) {
		t.Fatalf("expected NO_COLOR=1 to disable color in auto mode")
	}
	if !strings.Contains(mustRunColorCLI(t, dbPath, "--color", "always", "list"), ansiTodoID+"#1"+ansiReset) {
		t.Fatalf("expected --color always to override NO_COLOR=1")
	}

	// TERM=dumb disables auto mode on TTY.
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "dumb")
	if ansiEscapeRe.MatchString(mustRunColorCLI(t, dbPath, "list")) {
		t.Fatalf("expected TERM=dumb to disable color in auto mode")
	}

	// Invalid --color values fail cleanly.
	for _, args := range [][]string{
		{"--color", "bogus", "list"},
		{"--color=", "list"},
		{"list", "--color", "yes"},
		{"search", "--color", "invalid", "TLS"},
		{"show", "--color", "nope", "1"},
	} {
		code, _, errOut := runColorCLI(t, dbPath, args...)
		if code == ExitCodeOK {
			t.Errorf("cli %v unexpectedly succeeded", args)
		}
		if !strings.Contains(errOut, "invalid --color value") {
			t.Errorf("cli %v: expected invalid --color error, got %q", args, errOut)
		}
	}
}

func TestColorTodoIDsAndSearchMatchesParityAndUnicode(t *testing.T) {
	dbPath := setupColorTestDB(t)

	// Genuine todo IDs (#1, #2) are colored; literal "#999" in topic/desc/note is NOT colored.
	listColored := mustRunColorCLI(t, dbPath, "--color", "always", "list")
	if !strings.Contains(listColored, ansiTodoID+"#1"+ansiReset) || !strings.Contains(listColored, ansiTodoID+"#2"+ansiReset) {
		t.Fatalf("missing colored todo IDs in list:\n%q", listColored)
	}
	if strings.Contains(listColored, ansiTodoID+"#999") {
		t.Fatalf("literal #999 in topic must not be colored as a todo ID:\n%q", listColored)
	}

	// Show colors genuine ID, Parent ID, and child IDs, but not literal #999, with exact plain parity.
	showPlain := mustRunColorCLI(t, dbPath, "--color", "never", "show", "2")
	showColored := mustRunColorCLI(t, dbPath, "--color", "always", "show", "2")
	if !strings.Contains(showColored, "ID:          "+ansiTodoID+"#2"+ansiReset) {
		t.Fatalf("show missing colored ID #2:\n%q", showColored)
	}
	if !strings.Contains(showColored, "Parent:      "+ansiTodoID+"#1"+ansiReset) {
		t.Fatalf("show missing colored Parent #1:\n%q", showColored)
	}
	if strings.Contains(showColored, ansiTodoID+"#999") {
		t.Fatalf("show colored literal #999 in note:\n%q", showColored)
	}
	if stripANSI(showColored) != showPlain {
		t.Fatalf("stripped colored show differed from plain:\ngot:\n%s\nwant:\n%s", stripANSI(showColored), showPlain)
	}

	// Search highlights actual ASCII case-insensitive matches (preserving original case) in topic, desc, and note.
	searchPlain := mustRunColorCLI(t, dbPath, "--color", "never", "search", "tls")
	searchColored := mustRunColorCLI(t, dbPath, "--color", "always", "search", "tls")
	for _, want := range []string{
		ansiMatch + "TLS" + ansiReset,
		ansiMatch + "tls" + ansiReset,
		ansiTodoID + "#1" + ansiReset,
		ansiTodoID + "#2" + ansiReset,
	} {
		if !strings.Contains(searchColored, want) {
			t.Errorf("colored search missing %q:\n%q", want, searchColored)
		}
	}
	if stripANSI(searchColored) != searchPlain {
		t.Fatalf("stripped colored search differed from plain:\ngot:\n%s\nwant:\n%s", stripANSI(searchColored), searchPlain)
	}

	// Non-ASCII case-insensitive search match highlighting ("café" matches "Café" and "café"; "über" matches "ÜBER" and "über").
	cafePlain := mustRunColorCLI(t, dbPath, "--color", "never", "search", "café")
	cafeColored := mustRunColorCLI(t, dbPath, "--color", "always", "search", "café")
	if !strings.Contains(cafeColored, ansiMatch+"Café"+ansiReset) || !strings.Contains(cafeColored, ansiMatch+"café"+ansiReset) {
		t.Fatalf("expected non-ASCII match highlights for Café/café:\n%q", cafeColored)
	}
	if stripANSI(cafeColored) != cafePlain {
		t.Fatalf("stripped non-ASCII colored search differed from plain:\ngot:\n%s\nwant:\n%s", stripANSI(cafeColored), cafePlain)
	}

	uberPlain := mustRunColorCLI(t, dbPath, "--color", "never", "search", "über")
	uberColored := mustRunColorCLI(t, dbPath, "--color", "always", "search", "über")
	if !strings.Contains(uberColored, ansiMatch+"über"+ansiReset) {
		t.Fatalf("expected non-ASCII match highlight for über:\n%q", uberColored)
	}
	if stripANSI(uberColored) != uberPlain {
		t.Fatalf("stripped non-ASCII colored search differed from plain:\ngot:\n%s\nwant:\n%s", stripANSI(uberColored), uberPlain)
	}

	// Direct unit check on highlightMatches for non-ASCII Unicode case folding and multi-match accuracy.
	sty := styler{enabled: true}
	hlUnicode := sty.highlightMatches("Ensure ÜBER and über + Café/café", "über")
	if !strings.Contains(hlUnicode, ansiMatch+"ÜBER"+ansiReset) || !strings.Contains(hlUnicode, ansiMatch+"über"+ansiReset) {
		t.Fatalf("highlightMatches missed non-ASCII case-folded matches: %q", hlUnicode)
	}
	if stripANSI(hlUnicode) != "Ensure ÜBER and über + Café/café" {
		t.Fatalf("highlightMatches altered text: %q", stripANSI(hlUnicode))
	}
	hlCJK := sty.highlightMatches("タスク: 日本語テスト", "日本語")
	if hlCJK != "タスク: "+ansiMatch+"日本語"+ansiReset+"テスト" {
		t.Fatalf("highlightMatches CJK mismatch: %q", hlCJK)
	}
	// Consistency with strings.ToLower search semantics: long-s ('ſ') does not lowercase to 's'.
	if got := sty.highlightMatches("ſample", "s"); got != "ſample" {
		t.Fatalf("highlightMatches should not highlight non-ToLower fold 'ſ' for 's': %q", got)
	}
	// Literal LIKE metacharacters (% and _) match literally without wildcard expansion.
	mustRunColorCLI(t, dbPath, "add", "Reach 100% foo_bar coverage")
	litPlain := mustRunColorCLI(t, dbPath, "--color", "never", "search", "100% foo_bar")
	litColored := mustRunColorCLI(t, dbPath, "--color", "always", "search", "100% foo_bar")
	if !strings.Contains(litColored, ansiMatch+"100% foo_bar"+ansiReset) {
		t.Fatalf("expected literal match highlight for 100%% foo_bar:\n%q", litColored)
	}
	if stripANSI(litColored) != litPlain {
		t.Fatalf("stripped literal colored search differed from plain:\ngot:\n%s\nwant:\n%s", stripANSI(litColored), litPlain)
	}

	// list --search highlights topic matches while preserving exact plain text parity (no extra lines).
	listSearchPlain := mustRunColorCLI(t, dbPath, "--color", "never", "list", "-q", "café")
	listSearchColored := mustRunColorCLI(t, dbPath, "--color", "always", "list", "-q", "café")
	if !strings.Contains(listSearchColored, ansiMatch+"Café"+ansiReset) {
		t.Fatalf("expected list -q to highlight topic match Café:\n%q", listSearchColored)
	}
	if stripANSI(listSearchColored) != listSearchPlain {
		t.Fatalf("stripped colored list -q differed from plain:\ngot:\n%s\nwant:\n%s", stripANSI(listSearchColored), listSearchPlain)
	}
}

func TestTerminalProbeRejectsNonTTYCharDevicePipeAndFile(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")

	// Real non-TTY character device (/dev/null): ModeCharDevice is true on Unix,
	// but genuine terminal probing must report false.
	devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("open %s: %v", os.DevNull, err)
	}
	defer func() { _ = devNull.Close() }()

	if fi, err := devNull.Stat(); err == nil && (fi.Mode()&os.ModeCharDevice) != 0 {
		if isTerminalWriter(devNull) {
			t.Fatalf("isTerminalWriter(%s) = true for non-TTY character device, want false", os.DevNull)
		}
		if resolveColorEnabled(colorAuto, devNull) {
			t.Fatalf("resolveColorEnabled(auto, %s) = true, want false", os.DevNull)
		}
	}

	// Real OS pipe must not be treated as a TTY.
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer func() { _ = pr.Close(); _ = pw.Close() }()
	if isTerminalWriter(pw) {
		t.Fatalf("isTerminalWriter(pipe) = true, want false")
	}

	// Regular file must not be treated as a TTY.
	tmpFile, err := os.CreateTemp(t.TempDir(), "out-*.txt")
	if err != nil {
		t.Fatalf("CreateTemp: %v", err)
	}
	defer func() { _ = tmpFile.Close() }()
	if isTerminalWriter(tmpFile) {
		t.Fatalf("isTerminalWriter(regular file) = true, want false")
	}
}

func TestColorIsolatedFromMachineAndJSONOutputs(t *testing.T) {
	dbPath := setupColorTestDB(t)

	// Force TTY=true AND pass --color always to prove structured JSON outputs never emit ANSI.
	origTTY := isTerminalWriter
	isTerminalWriter = func(io.Writer) bool { return true }
	defer func() { isTerminalWriter = origTTY }()

	// version --json and machine capabilities
	for _, args := range [][]string{
		{"--color", "always", "version", "--json"},
		{"--color", "always", "machine", "capabilities"},
		{"--color", "always", "meta", "list", "--json", "1"},
	} {
		out := mustRunColorCLI(t, dbPath, args...)
		if ansiEscapeRe.MatchString(out) {
			t.Fatalf("structured command %v emitted ANSI escapes: %q", args, out)
		}
		var parsed any
		if err := json.Unmarshal([]byte(out), &parsed); err != nil {
			t.Fatalf("structured command %v emitted invalid JSON: %v\n%s", args, err, out)
		}
	}

	// machine exec list/search/show with --color always
	for _, req := range []map[string]any{
		{"apiVersion": 1, "op": "list", "scope": map[string]any{"fullAccess": true}},
		{"apiVersion": 1, "op": "search", "scope": map[string]any{"fullAccess": true}, "params": map[string]any{"query": "TLS"}},
		{"apiVersion": 1, "op": "show", "scope": map[string]any{"fullAccess": true}, "params": map[string]any{"id": 1}},
	} {
		raw, _ := json.Marshal(req)
		var stdout, stderr bytes.Buffer
		code := RunWithIO([]string{"--db", dbPath, "--color", "always", "machine", "exec"}, bytes.NewReader(raw), &stdout, &stderr, false)
		if code != ExitCodeOK || stderr.Len() > 0 {
			t.Fatalf("machine exec %v failed: code=%d stderr=%q", req["op"], code, stderr.String())
		}
		if ansiEscapeRe.MatchString(stdout.String()) {
			t.Fatalf("machine exec %v emitted ANSI escapes: %q", req["op"], stdout.String())
		}
		var resp map[string]any
		if err := json.Unmarshal(stdout.Bytes(), &resp); err != nil || resp["ok"] != true {
			t.Fatalf("machine exec %v returned invalid/failed JSON: %v\n%s", req["op"], err, stdout.String())
		}
	}
}
