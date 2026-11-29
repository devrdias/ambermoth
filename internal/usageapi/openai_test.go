package usageapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/devrdias/ambermoth/internal/usageapi"
)

const testKey = "sk-admin-secret-123"

var day = func(d int) time.Time { return time.Date(2026, 3, d, 0, 0, 0, 0, time.UTC) }

func ts(d int) int64 { return day(d).Unix() }

// fakeOpenAI serves the usage endpoints from fixed bodies and records requests.
type fakeOpenAI struct {
	mu   sync.Mutex
	seen []*http.Request
	body func(r *http.Request) (int, string)
}

func (f *fakeOpenAI) serve(t *testing.T) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.seen = append(f.seen, r.Clone(context.Background()))
		f.mu.Unlock()
		code, body := f.body(r)
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(s.Close)
	return s
}

func page(buckets, next string) string {
	more := "false"
	if next != "" {
		more = "true"
		next = `"` + next + `"`
	} else {
		next = "null"
	}
	return `{"object":"page","data":[` + buckets + `],"has_more":` + more + `,"next_page":` + next + `}`
}

func bucket(start time.Time, results string) string {
	return `{"object":"bucket","start_time":` + fmtInt(start.Unix()) + `,"end_time":` + fmtInt(start.Add(24*time.Hour).Unix()) + `,"results":[` + results + `]}`
}

func fmtInt(n int64) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

func completionsResult(model string, in, out int) string {
	return `{"object":"organization.usage.completions.result","model":"` + model + `","input_tokens":` + fmtInt(int64(in)) + `,"output_tokens":` + fmtInt(int64(out)) + `,"input_cached_tokens":5,"num_model_requests":3}`
}

func embeddingsResult(model string, in int) string {
	return `{"object":"organization.usage.embeddings.result","model":"` + model + `","input_tokens":` + fmtInt(int64(in)) + `,"num_model_requests":2}`
}

func export(t *testing.T, f *fakeOpenAI, from, to time.Time) ([]byte, error) {
	t.Helper()
	srv := f.serve(t)
	o := &usageapi.OpenAI{BaseURL: srv.URL, Key: testKey, Client: srv.Client()}
	return o.Export(context.Background(), from, to)
}

func TestOpenAIExportSumsCompletionsAndEmbeddingsAcrossPages(t *testing.T) {
	f := &fakeOpenAI{}
	f.body = func(r *http.Request) (int, string) {
		q := r.URL.Query()
		switch {
		case strings.HasSuffix(r.URL.Path, "/organization/usage/completions") && q.Get("page") == "":
			return 200, page(bucket(day(1), completionsResult("gpt-4o", 100, 20)+","+completionsResult("gpt-4o-mini", 7, 3)), "cursor-2")
		case strings.HasSuffix(r.URL.Path, "/organization/usage/completions") && q.Get("page") == "cursor-2":
			return 200, page(bucket(day(2), completionsResult("gpt-4o", 50, 10)), "")
		case strings.HasSuffix(r.URL.Path, "/organization/usage/embeddings"):
			return 200, page(bucket(day(2), embeddingsResult("text-embedding-3-small", 400)), "")
		}
		return 404, `{"error":{"message":"unexpected"}}`
	}
	got, err := export(t, f, day(1), day(3))
	if err != nil {
		t.Fatal(err)
	}
	want := "date,model,input_tokens,output_tokens\n" +
		"2026-03-01,gpt-4o,100,20\n" +
		"2026-03-01,gpt-4o-mini,7,3\n" +
		"2026-03-02,gpt-4o,50,10\n" +
		"2026-03-02,text-embedding-3-small,400,0\n"
	if string(got) != want {
		t.Errorf("export =\n%s\nwant\n%s", got, want)
	}
	if len(f.seen) != 3 {
		t.Fatalf("%d requests, want 3 (two completions pages and embeddings)", len(f.seen))
	}
	for _, r := range f.seen {
		if r.Header.Get("Authorization") != "Bearer "+testKey {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		q := r.URL.Query()
		if q.Get("start_time") != fmtInt(ts(1)) || q.Get("end_time") != fmtInt(ts(3)) || q.Get("bucket_width") != "1d" || q.Get("group_by") != "model" || q.Get("limit") != "31" {
			t.Errorf("query = %v", q)
		}
	}
}

func TestOpenAIExportMergesTheSameDayAndModel(t *testing.T) {
	f := &fakeOpenAI{}
	f.body = func(r *http.Request) (int, string) {
		if strings.HasSuffix(r.URL.Path, "/embeddings") {
			return 200, page("", "")
		}
		return 200, page(bucket(day(1), completionsResult("gpt-4o", 10, 1)+","+completionsResult("gpt-4o", 5, 2)), "")
	}
	got, err := export(t, f, day(1), day(2))
	if err != nil {
		t.Fatal(err)
	}
	if want := "date,model,input_tokens,output_tokens\n2026-03-01,gpt-4o,15,3\n"; string(got) != want {
		t.Errorf("export = %q, want %q", got, want)
	}
}

func TestOpenAIExportAnEmptyPeriodIsAnError(t *testing.T) {
	f := &fakeOpenAI{body: func(*http.Request) (int, string) { return 200, page("", "") }}
	if _, err := export(t, f, day(1), day(2)); err == nil || !strings.Contains(err.Error(), "no usage") {
		t.Errorf("error = %v, want it to say there was no usage", err)
	}
}

func TestOpenAIExportErrorsNameTheStatusAndNeverTheKey(t *testing.T) {
	f := &fakeOpenAI{body: func(r *http.Request) (int, string) {
		return 401, `{"error":{"message":"Incorrect API key provided: ` + r.Header.Get("Authorization") + `"}}`
	}}
	_, err := export(t, f, day(1), day(2))
	if err == nil {
		t.Fatal("want an error")
	}
	if !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "admin key") {
		t.Errorf("error = %v, want the status and a hint about the admin key", err)
	}
	if strings.Contains(err.Error(), testKey) {
		t.Errorf("error repeats the key: %v", err)
	}
}

func TestOpenAIExportStopsOnACursorThatRepeats(t *testing.T) {
	f := &fakeOpenAI{body: func(*http.Request) (int, string) {
		return 200, page(bucket(day(1), completionsResult("m", 1, 1)), "same")
	}}
	if _, err := export(t, f, day(1), day(2)); err == nil || !strings.Contains(err.Error(), "cursor") {
		t.Errorf("error = %v, want it to name the repeating cursor", err)
	}
}

func TestOpenAIExportRefusesBadBodies(t *testing.T) {
	bad := map[string]string{"not json": "<html>", "a bucket with no start": `{"object":"page","data":[{"results":[]}],"has_more":false}`}
	for name, body := range bad {
		f := &fakeOpenAI{body: func(*http.Request) (int, string) { return 200, body }}
		if _, err := export(t, f, day(1), day(2)); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestOpenAIExportNeedsAKey(t *testing.T) {
	o := &usageapi.OpenAI{BaseURL: "http://127.0.0.1:1", Client: http.DefaultClient}
	if _, err := o.Export(context.Background(), day(1), day(2)); err == nil || !strings.Contains(err.Error(), "key") {
		t.Errorf("error = %v", err)
	}
}
