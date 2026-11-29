package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/devrdias/ambermoth/internal/cli"
	"github.com/devrdias/ambermoth/internal/ledger"
	"github.com/devrdias/ambermoth/internal/ops"
)

type runCase struct {
	name     string
	args     []string
	wantCode int
	wantOut  string // substring of stdout
	wantErr  string // substring of stderr
}

type harness struct {
	t      *testing.T
	dir    string
	env    map[string]string
	secret string
	http   *http.Client // what the commands fetch with; nil is the default
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	return &harness{t: t, dir: filepath.Join(t.TempDir(), "ledger"), env: map[string]string{}}
}

func fixedClock() time.Time { return time.Date(2026, 3, 4, 12, 0, 0, 0, time.UTC) }

// run executes the CLI with --dir pointing at the harness ledger.
func (h *harness) run(args ...string) (code int, stdout, stderr string) {
	h.t.Helper()
	var out, errOut bytes.Buffer
	app := cli.New(cli.Env{
		Stdin:      strings.NewReader(""),
		Stdout:     &out,
		Stderr:     &errOut,
		Getenv:     func(k string) string { return h.env[k] },
		Clock:      fixedClock,
		Logger:     discardLogger(),
		Version:    "test",
		ReadSecret: func() (string, error) { return h.secret, nil },
		HTTP:       h.http,
	})
	code = app.Run(context.Background(), append(args, "--dir", h.dir))
	return code, out.String(), errOut.String()
}

func (h *harness) check(t *testing.T, c runCase) {
	t.Helper()
	code, out, errOut := h.run(c.args...)
	if code != c.wantCode {
		t.Fatalf("exit code = %d, want %d\nstdout:\n%s\nstderr:\n%s", code, c.wantCode, out, errOut)
	}
	if !strings.Contains(out, c.wantOut) {
		t.Errorf("stdout does not contain %q:\n%s", c.wantOut, out)
	}
	if !strings.Contains(errOut, c.wantErr) {
		t.Errorf("stderr does not contain %q:\n%s", c.wantErr, errOut)
	}
}

func TestRunWithoutLedger(t *testing.T) {
	t.Parallel()
	cases := []runCase{
		{name: "prints usage with no command", args: nil, wantCode: cli.ExitUsage, wantErr: "Usage: ambermoth"},
		{name: "prints the version", args: []string{"version"}, wantCode: cli.ExitOK, wantOut: "ambermoth test"},
		{name: "prints help on stdout", args: []string{"help"}, wantCode: cli.ExitOK, wantOut: "verify-pack"},
		{name: "rejects an unknown command", args: []string{"frobnicate"}, wantCode: cli.ExitUsage, wantErr: `unknown command "frobnicate"`},
		{name: "rejects an unknown flag", args: []string{"report", "--nope"}, wantCode: cli.ExitUsage, wantErr: "flag provided but not defined"},
		{name: "explains a missing ledger", args: []string{"report"}, wantCode: cli.ExitFail, wantErr: "run 'ambermoth init'"},
		{name: "requires pack dates", args: []string{"pack"}, wantCode: cli.ExitFail, wantErr: "--from and --to are required"},
		{name: "rejects a malformed day", args: []string{"pack", "--from", "2026-13-01", "--to", "2026-01-02"}, wantCode: cli.ExitFail, wantErr: "want YYYY-MM-DD"},
		{name: "rejects a bad disclose list", args: []string{"pack", "--from", "2026-01-01", "--to", "2026-01-02", "--disclose", "1,x"}, wantCode: cli.ExitFail, wantErr: "--disclose"},
		{name: "requires a link purpose", args: []string{"link"}, wantCode: cli.ExitFail, wantErr: "--purpose is required"},
		{name: "requires a key action", args: []string{"key"}, wantCode: cli.ExitFail, wantErr: "usage: ambermoth key"},
		{name: "requires reconcile inputs", args: []string{"reconcile"}, wantCode: cli.ExitFail, wantErr: "--provider and --csv are required"},
		{name: "rejects an invalid amend purpose", args: []string{"amend", "--seq", "1", "--purpose", "Not Valid"}, wantCode: cli.ExitFail, wantErr: "invalid purpose"},
		{name: "needs one pack path", args: []string{"verify-pack"}, wantCode: cli.ExitFail, wantErr: "usage: ambermoth verify-pack"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			newHarness(t).check(t, c)
		})
	}
}

func TestLedgerCommands(t *testing.T) {
	h := newHarness(t)
	h.env["TEST_KEY"] = "sk-from-env"
	h.secret = "sk-from-terminal"
	steps := []runCase{
		{name: "init creates the ledger", args: []string{"init"}, wantCode: cli.ExitOK, wantOut: "Ledger created in"},
		{name: "init refuses an existing ledger", args: []string{"init"}, wantCode: cli.ExitFail, wantErr: "error:"},
		{name: "enrolls a key from the environment", args: []string{"key", "enroll", "--provider", "openai", "--key-env", "TEST_KEY"}, wantCode: cli.ExitOK, wantOut: "recorded key enroll: sha256:"},
		{name: "enrolls a key from the terminal", args: []string{"key", "enroll", "--provider", "anthropic"}, wantCode: cli.ExitOK, wantErr: "API key (read from stdin, not stored)"},
		{name: "rejects an empty key variable", args: []string{"key", "enroll", "--provider", "openai", "--key-env", "UNSET"}, wantCode: cli.ExitFail, wantErr: "$UNSET is empty"},
		{name: "verifies the chain", args: []string{"verify"}, wantCode: cli.ExitOK, wantOut: "Ledger verification: OK"},
		{name: "verifies as JSON", args: []string{"verify", "--json"}, wantCode: cli.ExitOK, wantOut: `"head_hash"`},
		{name: "reports usage", args: []string{"report", "--from", "2026-03-01", "--to", "2026-03-31"}, wantCode: cli.ExitOK, wantOut: "2 key(s)"},
		{name: "lists alerts", args: []string{"alerts"}, wantCode: cli.ExitOK},
		{name: "lists alerts as JSON", args: []string{"alerts", "--json"}, wantCode: cli.ExitOK},
		{name: "refuses other-declared without an annotation", args: []string{"amend", "--seq", "1", "--purpose", "other-declared", "--reason", "setup", "--by", "rafa"}, wantCode: cli.ExitFail, wantErr: "other-declared needs an annotation"},
		{name: "refuses a blank reason", args: []string{"amend", "--seq", "1", "--annotation", "n", "--reason", " ", "--by", "rafa"}, wantCode: cli.ExitFail, wantErr: "--reason and --by are required"},
		{name: "amends only call entries", args: []string{"amend", "--seq", "1", "--annotation", "test key", "--reason", "setup", "--by", "rafa"}, wantCode: cli.ExitFail, wantErr: "no call entries in range 1..1"},
		{name: "refuses an empty pack", args: []string{"pack", "--from", "2026-03-01", "--to", "2026-03-31", "--no-tsa", "--out", filepath.Join(filepath.Dir(h.dir), "p.zip")}, wantCode: cli.ExitFail, wantErr: "no calls in the selected period"},
	}
	for _, c := range steps {
		t.Run(c.name, func(t *testing.T) { h.check(t, c) })
	}
}

func TestVerifyFailsOnTamperedLedger(t *testing.T) {
	h := newHarness(t)
	h.env["TEST_KEY"] = "sk-test"
	h.check(t, runCase{args: []string{"init"}, wantCode: cli.ExitOK})
	h.check(t, runCase{args: []string{"key", "enroll", "--provider", "openai", "--key-env", "TEST_KEY"}, wantCode: cli.ExitOK})
	path := filepath.Join(h.dir, ledger.LedgerFile)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, bytes.Replace(b, []byte(`"openai"`), []byte(`"0penai"`), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	h.check(t, runCase{args: []string{"verify"}, wantCode: cli.ExitFail, wantOut: "Ledger verification: FAILED"})
}

func TestDirFromEnvironment(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "from-env")
	var out bytes.Buffer
	app := cli.New(cli.Env{
		Stdin: strings.NewReader(""), Stdout: &out, Stderr: &out,
		Getenv: func(k string) string {
			if k == "AMBERMOTH_DIR" {
				return dir
			}
			return ""
		},
		Clock: fixedClock, Logger: discardLogger(), Version: "test",
	})
	if code := app.Run(context.Background(), []string{"init"}); code != cli.ExitOK {
		t.Fatalf("init exit %d: %s", code, out.String())
	}
	if _, err := os.Stat(filepath.Join(dir, ledger.LedgerFile)); err != nil {
		t.Fatalf("ledger not created in $AMBERMOTH_DIR: %v", err)
	}
}

// A ledger file that is valid JSON but not an object is an error for every
// command that reads it, not a crash.
func TestCommandsOnLedgerLinesThatAreNotObjects(t *testing.T) {
	notObjects := []string{"[1]", `"x"`, "3", "null", "true"}
	for _, line := range notObjects {
		t.Run(line, func(t *testing.T) {
			h := newHarness(t)
			h.check(t, runCase{args: []string{"init"}, wantCode: cli.ExitOK})
			path := filepath.Join(h.dir, ledger.LedgerFile)
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, append(b, []byte(line+"\n")...), 0o600); err != nil {
				t.Fatal(err)
			}
			h.check(t, runCase{args: []string{"verify"}, wantCode: cli.ExitFail, wantOut: "not valid JSON object"})
			h.check(t, runCase{args: []string{"report"}, wantCode: cli.ExitFail, wantErr: "last ledger line is not a JSON object"})
			h.check(t, runCase{args: []string{"key", "enroll", "--provider", "openai", "--key-env", "K"}, wantCode: cli.ExitFail, wantErr: "last ledger line is not a JSON object"})
		})
	}
}

func TestInitRefusesToReplaceAKey(t *testing.T) {
	h := newHarness(t)
	if err := os.MkdirAll(h.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(h.dir, ledger.KeyFile)
	if err := os.WriteFile(keyFile, []byte("old key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.check(t, runCase{args: []string{"init"}, wantCode: cli.ExitFail,
		wantErr: "error: secret.key already exists in " + h.dir + ": not overwriting it"})
	if b, err := os.ReadFile(keyFile); err != nil || string(b) != "old key\n" {
		t.Errorf("key file = %q, %v; want it unchanged", b, err)
	}
	if _, err := os.Stat(filepath.Join(h.dir, ledger.LedgerFile)); err == nil {
		t.Error("a ledger was created")
	}
	if _, err := os.Stat(filepath.Join(h.dir, ledger.ConfigFile)); err == nil {
		t.Error("a config was written for a refused init")
	}
}

func TestInitConfigFile(t *testing.T) {
	cfgFile := func(h *harness) string { return filepath.Join(h.dir, ledger.ConfigFile) }
	t.Run("writes the default config", func(t *testing.T) {
		h := newHarness(t)
		h.check(t, runCase{args: []string{"init"}, wantCode: cli.ExitOK})
		if b, err := os.ReadFile(cfgFile(h)); err != nil || !strings.Contains(string(b), "listen") {
			t.Errorf("config = %q, %v", b, err)
		}
	})
	t.Run("keeps a config that is already there", func(t *testing.T) {
		h := newHarness(t)
		if err := os.MkdirAll(h.dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cfgFile(h), []byte(`{"mine":true}`), 0o600); err != nil {
			t.Fatal(err)
		}
		h.check(t, runCase{args: []string{"init"}, wantCode: cli.ExitOK})
		if b, _ := os.ReadFile(cfgFile(h)); string(b) != `{"mine":true}` {
			t.Errorf("config was replaced: %q", b)
		}
	})
}

// verify reads the ledger as a stream. On a damaged file its JSON must be the
// report that reading the whole file and calling Verify gives.
func TestVerifyReportMatchesReadingTheWholeFile(t *testing.T) {
	h := newHarness(t)
	h.env["TEST_KEY"] = "sk-test"
	h.check(t, runCase{args: []string{"init"}, wantCode: cli.ExitOK})
	h.check(t, runCase{args: []string{"key", "enroll", "--provider", "openai", "--key-env", "TEST_KEY"}, wantCode: cli.ExitOK})
	h.check(t, runCase{args: []string{"key", "enroll", "--provider", "anthropic", "--key-env", "TEST_KEY"}, wantCode: cli.ExitOK})
	path := filepath.Join(h.dir, ledger.LedgerFile)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	b = bytes.Replace(b, []byte(`"openai"`), []byte(`"0penai"`), 1)
	if err := os.WriteFile(path, append(b, []byte("\n[1]\n   \nnot json\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	es, lines, err := ledger.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	roots, err := ops.TrustPool(nil)
	if err != nil {
		t.Fatal(err)
	}
	r := ledger.Verify(es, lines, ledger.VerifyOptions{AnchorDir: filepath.Join(h.dir, ledger.AnchorDir), CheckAnchor: ops.AnchorVerifier(roots, false)})
	if r.OK() {
		t.Fatal("the damaged ledger verifies")
	}
	want, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	code, out, errOut := h.run("verify", "--json")
	if code != cli.ExitFail || errOut != "" {
		t.Fatalf("exit code = %d, stderr %q", code, errOut)
	}
	if out != string(want)+"\n" {
		t.Errorf("verify --json differs from Verify over the whole file\ngot:\n%s\nwant:\n%s", out, want)
	}
}

func TestVerifyNamesALineThatIsTooLong(t *testing.T) {
	h := newHarness(t)
	h.check(t, runCase{args: []string{"init"}, wantCode: cli.ExitOK})
	f, err := os.OpenFile(filepath.Join(h.dir, ledger.LedgerFile), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(bytes.Repeat([]byte("a"), ledger.MaxLineBytes+1)); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	h.check(t, runCase{args: []string{"verify"}, wantCode: cli.ExitFail, wantErr: "error: line 2 is longer than 16 MiB"})
}
