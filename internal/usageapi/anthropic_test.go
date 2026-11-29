package usageapi_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/devrdias/ambermoth/internal/usageapi"
)

const anthropicKey = "sk-ant-admin01-secret"

func dayRFC(d int) string { return day(d).Format(time.RFC3339) }

func anthropicBucket(d int, results string) string {
	return `{"starting_at":"` + dayRFC(d) + `","ending_at":"` + dayRFC(d+1) + `","results":[` + results + `]}`
}

func anthropicResult(model string, uncached, out int) string {
	return `{"model":"` + model + `","uncached_input_tokens":` + fmtInt(int64(uncached)) + `,"output_tokens":` + fmtInt(int64(out)) +
		`,"cache_read_input_tokens":900,"cache_creation":{"ephemeral_1h_input_tokens":40,"ephemeral_5m_input_tokens":60},"server_tool_use":{"web_search_requests":1}}`
}

func anthropicPage(buckets, next string) string {
	if next == "" {
		return `{"data":[` + buckets + `],"has_more":false,"next_page":null}`
	}
	return `{"data":[` + buckets + `],"has_more":true,"next_page":"` + next + `"}`
}

func anthropicExport(t *testing.T, f *fakeOpenAI, from, to time.Time) ([]byte, error) {
	t.Helper()
	srv := f.serve(t)
	a := &usageapi.Anthropic{BaseURL: srv.URL, Key: anthropicKey, Client: srv.Client()}
	return a.Export(context.Background(), from, to)
}

func TestAnthropicExportCountsUncachedInputAcrossPages(t *testing.T) {
	f := &fakeOpenAI{}
	f.body = func(r *http.Request) (int, string) {
		switch r.URL.Query().Get("page") {
		case "":
			return 200, anthropicPage(anthropicBucket(1, anthropicResult("claude-a", 100, 20)+","+anthropicResult("claude-b", 7, 3)), "page_2")
		case "page_2":
			return 200, anthropicPage(anthropicBucket(2, anthropicResult("claude-a", 50, 10)), "")
		}
		return 404, `{"error":{"message":"unexpected"}}`
	}
	got, err := anthropicExport(t, f, day(1), day(3))
	if err != nil {
		t.Fatal(err)
	}
	want := "date,model,input_tokens,output_tokens\n" +
		"2026-03-01,claude-a,100,20\n" +
		"2026-03-01,claude-b,7,3\n" +
		"2026-03-02,claude-a,50,10\n"
	if string(got) != want {
		t.Errorf("export =\n%s\nwant\n%s", got, want)
	}
	if len(f.seen) != 2 {
		t.Fatalf("%d requests, want 2", len(f.seen))
	}
	for _, r := range f.seen {
		if r.Header.Get("x-api-key") != anthropicKey || r.Header.Get("Authorization") != "" {
			t.Errorf("key headers: x-api-key %q, Authorization %q", r.Header.Get("x-api-key"), r.Header.Get("Authorization"))
		}
		if r.Header.Get("anthropic-version") == "" {
			t.Error("no anthropic-version header")
		}
		if !strings.HasSuffix(r.URL.Path, "/v1/organizations/usage_report/messages") {
			t.Errorf("path = %s", r.URL.Path)
		}
		q := r.URL.Query()
		if q.Get("starting_at") != dayRFC(1) || q.Get("ending_at") != dayRFC(3) || q.Get("bucket_width") != "1d" || q.Get("limit") != "31" || q.Get("group_by[]") != "model" {
			t.Errorf("query = %v", q)
		}
	}
}

func TestAnthropicExportMergesTheSameDayAndModel(t *testing.T) {
	f := &fakeOpenAI{body: func(*http.Request) (int, string) {
		return 200, anthropicPage(anthropicBucket(1, anthropicResult("m", 10, 1)+","+anthropicResult("m", 5, 2)), "")
	}}
	got, err := anthropicExport(t, f, day(1), day(2))
	if err != nil {
		t.Fatal(err)
	}
	if want := "date,model,input_tokens,output_tokens\n2026-03-01,m,15,3\n"; string(got) != want {
		t.Errorf("export = %q, want %q", got, want)
	}
}

func TestAnthropicExportAnEmptyPeriodIsAnError(t *testing.T) {
	f := &fakeOpenAI{body: func(*http.Request) (int, string) { return 200, anthropicPage("", "") }}
	if _, err := anthropicExport(t, f, day(1), day(2)); err == nil || !strings.Contains(err.Error(), "no usage") {
		t.Errorf("error = %v, want it to say there was no usage", err)
	}
}

func TestAnthropicExportErrorsNameTheStatusAndNeverTheKey(t *testing.T) {
	f := &fakeOpenAI{body: func(r *http.Request) (int, string) {
		return 401, `{"error":{"message":"invalid x-api-key ` + r.Header.Get("x-api-key") + `"}}`
	}}
	_, err := anthropicExport(t, f, day(1), day(2))
	if err == nil {
		t.Fatal("want an error")
	}
	if !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "admin key") {
		t.Errorf("error = %v, want the status and a hint about the admin key", err)
	}
	if strings.Contains(err.Error(), anthropicKey) {
		t.Errorf("error repeats the key: %v", err)
	}
}

func TestAnthropicExportStopsOnACursorThatRepeats(t *testing.T) {
	f := &fakeOpenAI{body: func(*http.Request) (int, string) {
		return 200, anthropicPage(anthropicBucket(1, anthropicResult("m", 1, 1)), "same")
	}}
	if _, err := anthropicExport(t, f, day(1), day(2)); err == nil || !strings.Contains(err.Error(), "cursor") {
		t.Errorf("error = %v, want it to name the repeating cursor", err)
	}
}

func TestAnthropicExportRefusesBadBodies(t *testing.T) {
	bad := map[string]string{
		"not json":                 "<html>",
		"a bucket with no time":    `{"data":[{"results":[]}],"has_more":false}`,
		"a bucket with a bad time": `{"data":[{"starting_at":"yesterday","results":[]}],"has_more":false}`,
	}
	for name, body := range bad {
		f := &fakeOpenAI{body: func(*http.Request) (int, string) { return 200, body }}
		if _, err := anthropicExport(t, f, day(1), day(2)); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestAnthropicExportNeedsAKey(t *testing.T) {
	a := &usageapi.Anthropic{BaseURL: "http://127.0.0.1:1", Client: http.DefaultClient}
	if _, err := a.Export(context.Background(), day(1), day(2)); err == nil || !strings.Contains(err.Error(), "key") {
		t.Errorf("error = %v", err)
	}
}
