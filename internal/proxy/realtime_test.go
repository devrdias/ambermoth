package proxy_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/devrdias/ambermoth/internal/ledger"
	"github.com/devrdias/ambermoth/internal/proxy"
)

const (
	wsContinuation = 0x0
	wsText         = 0x1
	wsBinary       = 0x2
	wsPing         = 0x9
)

// wsFrame builds one unmasked server frame.
func wsFrame(op byte, fin, rsv1 bool, payload []byte) []byte {
	b0 := op
	if fin {
		b0 |= 0x80
	}
	if rsv1 {
		b0 |= 0x40
	}
	f := []byte{b0}
	switch n := len(payload); {
	case n < 126:
		f = append(f, byte(n))
	case n < 1<<16:
		f = append(f, 126, byte(n>>8), byte(n))
	default:
		f = append(f, 127)
		f = binary.BigEndian.AppendUint64(f, uint64(n))
	}
	return append(f, payload...)
}

func wsText1(s string) []byte { return wsFrame(wsText, true, false, []byte(s)) }

func responseDone(in, out, cached int) string {
	return fmt.Sprintf(`{"type":"response.done","event_id":"evt_1","response":{"id":"resp_1","status":"completed",`+
		`"usage":{"total_tokens":%d,"input_tokens":%d,"output_tokens":%d,`+
		`"input_token_details":{"cached_tokens":%d,"text_tokens":%d,"audio_tokens":0},`+
		`"output_token_details":{"text_tokens":%d,"audio_tokens":0}}}}`, in+out, in, out, cached, in, out)
}

func TestRealtimeOneResponseDone(t *testing.T) {
	got := proxy.WSUsage(wsText1(`{"type":"session.created"}`), wsText1(responseDone(20, 10, 8)))
	want := proxy.WSResult{In: 20, Out: 10, Cached: 8, Reported: true}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

// A session holds many responses; their usage adds up. This differs from a
// stream, where repeated usage objects are running totals and the largest wins.
func TestRealtimeResponsesAddUp(t *testing.T) {
	got := proxy.WSUsage(wsText1(responseDone(20, 10, 8)), wsText1(responseDone(5, 7, 0)), wsText1(responseDone(1, 1, 1)))
	want := proxy.WSResult{In: 26, Out: 18, Cached: 9, Reported: true}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestRealtimeNothingToReport(t *testing.T) {
	cases := map[string][]byte{
		"no frames":           nil,
		"other events":        wsText1(`{"type":"response.output_audio.delta","delta":"AAAA"}`),
		"done without usage":  wsText1(`{"type":"response.done","response":{"status":"cancelled"}}`),
		"text that says done": wsText1(`{"type":"response.output_text.delta","delta":"response.done"}`),
		"not json":            wsText1(`response.done`),
		"binary frame":        wsFrame(wsBinary, true, false, []byte(responseDone(9, 9, 9))),
		"json array":          wsText1(`["response.done"]`),
	}
	for name, in := range cases {
		if got := proxy.WSUsage(in); got != (proxy.WSResult{}) {
			t.Errorf("%s: got %+v, want nothing", name, got)
		}
	}
}

// However the stream is cut into reads, even one byte at a time, the result is the same.
func TestRealtimeCutAnywhere(t *testing.T) {
	var stream []byte
	stream = append(stream, wsText1(`{"type":"session.created"}`)...)
	stream = append(stream, wsFrame(wsPing, true, false, []byte("hi"))...)
	stream = append(stream, wsText1(responseDone(20, 10, 8))...)
	stream = append(stream, wsText1(responseDone(3, 4, 2))...)
	want := proxy.WSResult{In: 23, Out: 14, Cached: 10, Reported: true}
	if got := proxy.WSUsage(stream); got != want {
		t.Fatalf("whole: got %+v, want %+v", got, want)
	}
	var bytewise [][]byte
	for i := range stream {
		bytewise = append(bytewise, stream[i:i+1])
	}
	if got := proxy.WSUsage(bytewise...); got != want {
		t.Fatalf("one byte at a time: got %+v, want %+v", got, want)
	}
	for cut := range stream {
		if got := proxy.WSUsage(stream[:cut], stream[cut:]); got != want {
			t.Fatalf("cut at %d: got %+v, want %+v", cut, got, want)
		}
	}
}

func TestRealtimeFragmentedMessageWithControlFrameBetween(t *testing.T) {
	msg := responseDone(20, 10, 8)
	a, b, c := msg[:30], msg[30:70], msg[70:]
	got := proxy.WSUsage(
		wsFrame(wsText, false, false, []byte(a)),
		wsFrame(wsPing, true, false, nil),
		wsFrame(wsContinuation, false, false, []byte(b)),
		wsFrame(wsContinuation, true, false, []byte(c)),
	)
	want := proxy.WSResult{In: 20, Out: 10, Cached: 8, Reported: true}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

// The 16-bit and 64-bit length forms are read, and a long message still counts.
func TestRealtimeLongFrames(t *testing.T) {
	pad := strings.Repeat("x", 70_000)
	msg := strings.Replace(responseDone(20, 10, 8), `"id":"resp_1"`, `"id":"`+pad+`"`, 1)
	if len(msg) < 1<<16 {
		t.Fatal("the test message is too short to need the 64-bit form")
	}
	mid := strings.Replace(responseDone(1, 2, 0), `"id":"resp_1"`, `"id":"`+strings.Repeat("y", 300)+`"`, 1)
	got := proxy.WSUsage(wsText1(msg), wsText1(mid))
	want := proxy.WSResult{In: 21, Out: 12, Cached: 8, Reported: true}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

// Compression is negotiated for the whole connection. A compressed frame cannot be read
// here, so the session is recorded by bytes only and says so.
func TestRealtimeCompressedFramesAreNotRead(t *testing.T) {
	got := proxy.WSUsage(wsText1(responseDone(20, 10, 8)), wsFrame(wsText, true, true, []byte("\x4a\x2d\x2e")), wsText1(responseDone(5, 5, 5)))
	if !got.Compressed {
		t.Fatalf("not flagged as compressed: %+v", got)
	}
	if got.In != 20 || got.Out != 10 {
		t.Fatalf("what was read before the first compressed frame is kept, and nothing after it: %+v", got)
	}
}

func TestRealtimeFirstFrameCompressedReportsNothing(t *testing.T) {
	got := proxy.WSUsage(wsFrame(wsText, true, true, []byte("anything")), wsText1(responseDone(20, 10, 8)))
	if got.Reported || got.In != 0 || !got.Compressed {
		t.Fatalf("got %+v", got)
	}
}

func TestRealtimeOversizeMessageIsSkippedAndFlagged(t *testing.T) {
	big := strings.Replace(responseDone(100, 100, 0), `"id":"resp_1"`, `"id":"`+strings.Repeat("z", proxy.MaxRealtimeMessage)+`"`, 1)
	got := proxy.WSUsage(wsText1(big), wsText1(responseDone(20, 10, 8)))
	want := proxy.WSResult{In: 20, Out: 10, Cached: 8, Reported: true, Oversize: true}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

// A server frame is never masked and RSV2 and RSV3 are never set. Whatever follows
// such a frame cannot be trusted, so the parser stops. It must not panic.
func TestRealtimeProtocolErrorsStopTheParser(t *testing.T) {
	masked := wsText1(responseDone(1, 1, 1))
	masked[1] |= 0x80
	rsv2 := wsText1(responseDone(1, 1, 1))
	rsv2[0] |= 0x20
	hugeLen := append([]byte{0x81, 127}, bytes.Repeat([]byte{0xff}, 8)...)
	orphan := wsFrame(wsContinuation, true, false, []byte("{}"))
	nested := append(wsFrame(wsText, false, false, []byte("{")), wsFrame(wsText, true, false, []byte("}"))...)
	broken := map[string][]byte{"masked": masked, "rsv2": rsv2, "huge length": hugeLen, "orphan continuation": orphan, "text inside text": nested}
	for name, in := range broken {
		got := proxy.WSUsage(in, wsText1(responseDone(20, 10, 8)))
		if got.Reported || got.In != 0 {
			t.Errorf("%s: kept reading after a protocol error: %+v", name, got)
		}
	}
}

func TestRealtimeCountsOutOfRangeAreLeftOut(t *testing.T) {
	huge := `{"type":"response.done","response":{"usage":{"input_tokens":9007199254740993,"output_tokens":5}}}`
	got := proxy.WSUsage(wsText1(huge))
	want := proxy.WSResult{Out: 5, Reported: true, OutOf: true}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	// A sum that would not fit in an entry is left out the same way.
	near := `{"type":"response.done","response":{"usage":{"input_tokens":9007199254740991,"output_tokens":1}}}`
	got = proxy.WSUsage(wsText1(near), wsText1(near))
	if !got.OutOf || got.In != 9007199254740991 || got.Out != 2 {
		t.Fatalf("got %+v", got)
	}
}

// realtimeSession runs a session through the proxy in which the upstream sends
// frames and the client reads them, and returns the call entry. It fails if
// the client does not get the frames byte for byte.
func realtimeSession(t *testing.T, frames []byte) ledger.Entry {
	t.Helper()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, brw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		_ = brw.Flush()
		// Two writes with an odd cut, so frames arrive split across reads.
		_, _ = conn.Write(frames[:len(frames)/2+1])
		time.Sleep(5 * time.Millisecond)
		_, _ = conn.Write(frames[len(frames)/2+1:])
	}))
	defer up.Close()

	s, _ := ledger.Init(t.TempDir(), "test", time.Now)
	w := proxy.NewWriter(s, 100, discard)
	w.FlushEvery = 5 * time.Millisecond
	go func() { _ = w.Run(context.Background()) }()
	cfg := proxy.DefaultConfig()
	cfg.Upstreams = map[string]proxy.Upstream{"openai": {BaseURL: up.URL, Style: "openai"}}
	p, _ := proxy.New(cfg, s, w, nil, discard)
	srv := httptest.NewServer(p)
	defer srv.Close()

	conn, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, "GET /openai/v1/realtime?model=m HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nAuthorization: Bearer sk-rt\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	if resp, err := http.ReadResponse(br, nil); err != nil || resp.StatusCode != 101 {
		t.Fatalf("no upgrade: %v %v", resp, err)
	}
	got := make([]byte, len(frames))
	if _, err := io.ReadFull(br, got); err != nil || !bytes.Equal(got, frames) {
		t.Fatalf("the client did not get the frames unchanged: %v", err)
	}
	_ = conn.Close()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && len(calls(t, s)) == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	w.Close()
	cs := calls(t, s)
	if len(cs) != 1 {
		t.Fatalf("want 1 call entry, got %d", len(cs))
	}
	return cs[0]
}

func TestRealtimeSessionRecordsTokens(t *testing.T) {
	var frames []byte
	events := []string{`{"type":"session.created"}`, responseDone(20, 10, 8), `{"type":"input_audio_buffer.speech_started"}`, responseDone(5, 7, 0)}
	for _, m := range events {
		frames = append(frames, wsText1(m)...)
	}
	e := realtimeSession(t, frames)
	if e.Int("tokens_in") != 25 || e.Int("tokens_out") != 17 || e.Int("cached_in") != 8 || e.Bool("usage_reported") != true {
		t.Errorf("tokens %d/%d cached %d reported %v", e.Int("tokens_in"), e.Int("tokens_out"), e.Int("cached_in"), e.Bool("usage_reported"))
	}
	if e.Str("transport") != "websocket" || e.Int("bytes_out") != int64(len(frames)) {
		t.Errorf("bad entry: %v", e)
	}
	if e.Str("note") != "" {
		t.Errorf("unexpected note %q", e.Str("note"))
	}
}

func TestRealtimeSessionWithCompressedFramesSaysSo(t *testing.T) {
	frames := wsFrame(wsText, true, true, []byte("\x4a\x2d\x2e\xc9"))
	e := realtimeSession(t, frames)
	if e.Bool("usage_reported") || e.Int("tokens_in") != 0 || e.Int("bytes_out") != int64(len(frames)) {
		t.Errorf("bad entry: %v", e)
	}
	if e.Str("note") != "compressed frames, usage not read" {
		t.Errorf("note = %q", e.Str("note"))
	}
}
