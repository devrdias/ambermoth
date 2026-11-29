package cli_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/devrdias/ambermoth/internal/cli"
	"github.com/devrdias/ambermoth/internal/ledger"
)

const adminKey = "sk-admin-cli-secret"

// openAIFake answers the usage endpoints with the figures of recordedHarness's
// one call, 100 in and 20 out on 2026-03-04, and notes who asked.
type openAIFake struct {
	mu   sync.Mutex
	auth []string
	hits int
}

func (f *openAIFake) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.hits++
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	f.mu.Unlock()
	if strings.HasSuffix(r.URL.Path, "/embeddings") {
		_, _ = io.WriteString(w, `{"object":"page","data":[],"has_more":false,"next_page":null}`)
		return
	}
	_, _ = io.WriteString(w, `{"object":"page","data":[{"object":"bucket","start_time":1772582400,"end_time":1772668800,"results":[`+
		`{"object":"organization.usage.completions.result","model":"gpt-test","input_tokens":100,"output_tokens":20,"num_model_requests":1}]}],"has_more":false,"next_page":null}`)
}

// useOpenAIFake points the harness's HTTP client at a fake in place of api.openai.com.
func (h *harness) useOpenAIFake(t *testing.T) *openAIFake {
	t.Helper()
	f := &openAIFake{}
	srv := httptest.NewServer(http.HandlerFunc(f.handler))
	t.Cleanup(srv.Close)
	target, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	h.http = &http.Client{Transport: rewriteTo{target}}
	return f
}

// rewriteTo sends every request to one test server, whatever its host.
type rewriteTo struct{ target *url.URL }

func (rt rewriteTo) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host = rt.target.Scheme, rt.target.Host
	return http.DefaultTransport.RoundTrip(r)
}

func TestReconcileFromTheOpenAIAPI(t *testing.T) {
	t.Parallel()
	h := recordedHarness(t)
	fake := h.useOpenAIFake(t)
	h.env["OPENAI_ADMIN_KEY"] = adminKey
	saved := h.workFile("fetched.csv")
	code, out, errOut := h.run("reconcile", "--provider", "openai", "--from-api", "--from", "2026-03-04", "--to", "2026-03-04", "--save-export", saved)
	if code != cli.ExitOK {
		t.Fatalf("exit %d\nstdout: %s\nstderr: %s", code, out, errOut)
	}
	if !strings.Contains(out, "2026-03-04  ledger in/out 100/20  export in/out 100/20  ok") {
		t.Errorf("output:\n%s", out)
	}
	for _, a := range fake.auth {
		if a != "Bearer "+adminKey {
			t.Errorf("Authorization = %q", a)
		}
	}
	if strings.Contains(out+errOut, adminKey) {
		t.Error("the key is in the output")
	}
	raw, err := os.ReadFile(saved)
	if err != nil {
		t.Fatal(err)
	}
	if want := "date,model,input_tokens,output_tokens\n2026-03-04,gpt-test,100,20\n"; string(raw) != want {
		t.Errorf("saved export = %q, want %q", raw, want)
	}
	recs := entriesOfType(t, h.dir, ledger.TypeReconciliation)
	if len(recs) != 1 || recs[0].Str("source_sha256") != ledger.SHA256Bytes(raw) || recs[0].Str("result") != "match" {
		t.Errorf("recorded %v, want one match hashing the saved export", recs)
	}
}

func TestReconcileFromTheOpenAIAPIReadsTheKeyFromTheSecretReader(t *testing.T) {
	t.Parallel()
	h := recordedHarness(t)
	fake := h.useOpenAIFake(t)
	h.secret = adminKey
	h.check(t, runCase{args: []string{"reconcile", "--provider", "openai", "--from-api", "--from", "2026-03-04", "--to", "2026-03-04"}, wantCode: cli.ExitOK, wantOut: "reconciliation MATCH"})
	if len(fake.auth) == 0 || fake.auth[0] != "Bearer "+adminKey {
		t.Errorf("Authorization = %v", fake.auth)
	}
}

func TestReconcileFromAPIRefusals(t *testing.T) {
	t.Parallel()
	h := recordedHarness(t)
	fake := h.useOpenAIFake(t)
	day := []string{"--from", "2026-03-04", "--to", "2026-03-04"}
	cases := []runCase{
		{name: "a CSV and the API", args: append([]string{"reconcile", "--provider", "openai", "--from-api", "--csv", "x.csv"}, day...), wantCode: cli.ExitFail, wantErr: "--csv and --from-api cannot be used together"},
		{name: "the API without a period", args: []string{"reconcile", "--provider", "openai", "--from-api"}, wantCode: cli.ExitFail, wantErr: "--from and --to are required with --from-api"},
		{name: "a period without the API", args: []string{"reconcile", "--provider", "openai", "--csv", "x.csv", "--from", "2026-03-04"}, wantCode: cli.ExitFail, wantErr: "--from, --to and --save-export are for --from-api"},
		{name: "a provider with no usage API", args: append([]string{"reconcile", "--provider", "acme", "--from-api"}, day...), wantCode: cli.ExitFail, wantErr: `no usage API for provider "acme"`},
		{name: "a bad day", args: []string{"reconcile", "--provider", "openai", "--from-api", "--from", "soon", "--to", "2026-03-04"}, wantCode: cli.ExitFail, wantErr: `--from: want YYYY-MM-DD, got "soon"`},
		{name: "a period that runs backwards", args: []string{"reconcile", "--provider", "openai", "--from-api", "--from", "2026-03-05", "--to", "2026-03-04"}, wantCode: cli.ExitFail, wantErr: "--to is before --from"},
		{name: "no key", args: append([]string{"reconcile", "--provider", "openai", "--from-api"}, day...), wantCode: cli.ExitFail, wantErr: "no OpenAI admin key"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { h.check(t, c) })
	}
	if fake.hits != 0 {
		t.Errorf("%d requests went out, want none", fake.hits)
	}
	if n := len(entriesOfType(t, h.dir, ledger.TypeReconciliation)); n != 0 {
		t.Errorf("%d reconciliation entries recorded by refused runs", n)
	}
}

// anthropicFake answers the usage report with 100 uncached input tokens and 20
// output tokens on 2026-03-04, and notes the keys it was sent.
type anthropicFake struct {
	mu   sync.Mutex
	keys []string
}

func (f *anthropicFake) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.keys = append(f.keys, r.Header.Get("x-api-key"))
	f.mu.Unlock()
	_, _ = io.WriteString(w, `{"data":[{"starting_at":"2026-03-04T00:00:00Z","ending_at":"2026-03-05T00:00:00Z","results":[`+
		`{"model":"claude-test","uncached_input_tokens":100,"output_tokens":20,"cache_read_input_tokens":500}]}],"has_more":false,"next_page":null}`)
}

func (h *harness) useAnthropicFake(t *testing.T) *anthropicFake {
	t.Helper()
	f := &anthropicFake{}
	srv := httptest.NewServer(http.HandlerFunc(f.handler))
	t.Cleanup(srv.Close)
	target, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	h.http = &http.Client{Transport: rewriteTo{target}}
	return f
}

func TestReconcileFromTheAnthropicAPI(t *testing.T) {
	t.Parallel()
	h := recordedHarness(t)
	fake := h.useAnthropicFake(t)
	h.env["ANTHROPIC_ADMIN_KEY"] = adminKey
	saved := h.workFile("anthropic.csv")
	// The ledger holds no anthropic call, so the day is a mismatch: the point
	// is that the figures and the key arrive and the entry hashes the export.
	_, out, errOut := h.run("reconcile", "--provider", "anthropic", "--from-api", "--from", "2026-03-04", "--to", "2026-03-04", "--save-export", saved)
	if !strings.Contains(out, "2026-03-04  ledger in/out 0/0  export in/out 100/20") {
		t.Errorf("output:\n%s\nstderr: %s", out, errOut)
	}
	if len(fake.keys) == 0 || fake.keys[0] != adminKey {
		t.Errorf("x-api-key = %v", fake.keys)
	}
	if strings.Contains(out+errOut, adminKey) {
		t.Error("the key is in the output")
	}
	raw, err := os.ReadFile(saved)
	if err != nil {
		t.Fatal(err)
	}
	if want := "date,model,input_tokens,output_tokens\n2026-03-04,claude-test,100,20\n"; string(raw) != want {
		t.Errorf("saved export = %q, want %q", raw, want)
	}
	recs := entriesOfType(t, h.dir, ledger.TypeReconciliation)
	if len(recs) != 1 || recs[0].Str("provider") != "anthropic" || recs[0].Str("source_sha256") != ledger.SHA256Bytes(raw) {
		t.Errorf("recorded %v, want one anthropic entry hashing the saved export", recs)
	}
}

func TestReconcileFromTheAnthropicAPINeedsItsOwnKey(t *testing.T) {
	t.Parallel()
	h := recordedHarness(t)
	fake := h.useAnthropicFake(t)
	h.env["OPENAI_ADMIN_KEY"] = adminKey
	h.check(t, runCase{args: []string{"reconcile", "--provider", "anthropic", "--from-api", "--from", "2026-03-04", "--to", "2026-03-04"}, wantCode: cli.ExitFail, wantErr: "ANTHROPIC_ADMIN_KEY"})
	if len(fake.keys) != 0 {
		t.Errorf("%d requests went out, want none", len(fake.keys))
	}
}
