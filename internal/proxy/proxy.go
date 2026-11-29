// Package proxy is the pass-through recording proxy (SPEC §6).
package proxy

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"hash"
	"io"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/devrdias/ambermoth/internal/ledger"
)

const (
	maxReqCapture  = 1 << 20 // bytes of request body kept for parsing model/stream
	maxRespCapture = 4 << 20 // bytes of non-streaming response kept for usage parsing
	maxNoteBytes   = 512     // X-Provenance-Note is truncated to this
	maxGitRefBytes = 256     // X-Provenance-Git-Ref is truncated to this

	truncMarker       = "…[truncated]"
	invalidPurposeMsg = "invalid purpose header: "

	// refusedBody is the answer to a call whose intent could not be written (SPEC §6.4).
	refusedBody = `{"error":"ambermoth: write-ahead failed, call not sent"}`
)

// Proxy records every call it forwards.
type Proxy struct {
	cfg    Config
	store  *ledger.Store
	writer *Writer
	rps    map[string]*httputil.ReverseProxy
	ups    map[string]*url.URL

	mu       sync.Mutex
	known    map[string]bool // enrolled key fingerprints
	upgrades map[*upgradeConn]struct{}
	open     int // intents in the ledger at start that no call completes
	log      *slog.Logger
}

type ctxKey struct{}

// call carries per-request recording state.
type call struct {
	upstream, style, path, method string
	transport                     string // "" for HTTP, "websocket" for upgrades
	start                         time.Time
	purpose, note, gitRef, keyFP  string
	saltID                        string
	entryKey                      []byte
	callID                        string // write-ahead mode: the id of the intent,
	intentSeq                     int64  // and its seq

	reqMAC   hash.Hash
	reqBytes int64
	reqCap   []byte
	reqDone  bool

	once sync.Once
}

// New builds a proxy. Known key fingerprints are loaded from the ledger.
func New(cfg Config, s *ledger.Store, w *Writer, transport http.RoundTripper, log *slog.Logger) (*Proxy, error) {
	p := &Proxy{cfg: cfg, store: s, writer: w, rps: map[string]*httputil.ReverseProxy{},
		ups: map[string]*url.URL{}, known: map[string]bool{}, upgrades: map[*upgradeConn]struct{}{}, log: log}
	entries, err := s.Entries()
	if err != nil {
		return nil, err
	}
	p.scanLedger(entries)
	for name, u := range cfg.Upstreams {
		target, err := url.Parse(u.BaseURL)
		if err != nil {
			return nil, err
		}
		p.ups[name] = target
		rp := &httputil.ReverseProxy{
			FlushInterval: -1, // stream every write immediately
			Transport:     transport,
			Rewrite: func(pr *httputil.ProxyRequest) {
				c := pr.In.Context().Value(ctxKey{}).(*call)
				pr.Out.URL.Scheme, pr.Out.URL.Host = target.Scheme, target.Host
				pr.Out.URL.Path = strings.TrimRight(target.Path, "/") + c.path
				pr.Out.URL.RawPath = ""
				pr.Out.Host = target.Host
			},
			ModifyResponse: p.modifyResponse,
			ErrorHandler:   p.errorHandler,
		}
		p.rps[name] = rp
	}
	return p, nil
}

// scanLedger learns the enrolled keys, and counts the intents that no call
// completes, from the entries the proxy already reads at start.
func (p *Proxy) scanLedger(entries []ledger.Entry) {
	open := map[string]int64{} // call_id to intent seq
	for _, e := range entries {
		switch {
		case e == nil:
		case e.Type() == ledger.TypeKeyEvent:
			p.known[e.Str("key_fp")] = e.Str("action") != "revoke"
		case e.Type() == ledger.TypeIntent:
			open[e.Str("call_id")] = e.Seq()
		case e.Type() == ledger.TypeCall:
			if seq, ok := open[e.Str("call_id")]; ok && seq == e.Int("intent_seq") {
				delete(open, e.Str("call_id"))
			}
		}
	}
	p.open = len(open)
}

// OpenIntents is the number of intents in the ledger when the proxy started
// that no call entry completes (SPEC §4.9).
func (p *Proxy) OpenIntents() int { return p.open }

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	trimmed := strings.TrimPrefix(r.URL.Path, "/")
	name, rest, _ := strings.Cut(trimmed, "/")
	if name == "_ambermoth" && rest == "health" {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
		return
	}
	rp, ok := p.rps[name]
	if !ok {
		http.Error(w, `{"error":"ambermoth: unknown upstream `+name+`; configure it in .ambermoth/config.json"}`, http.StatusNotFound)
		return
	}
	up := p.cfg.Upstreams[name]
	salt := ledger.NewSaltID()
	ek := ledger.EntryKey(p.store.MasterKey, salt)
	c := &call{upstream: name, style: up.Style, path: "/" + rest, method: r.Method,
		start: p.store.Now(), saltID: salt, entryKey: ek, reqMAC: hmac.New(sha256.New, ek)}

	c.readProvenance(r)
	c.keyFP = ledger.KeyFingerprint(extractKey(r))
	p.resolvePurpose(c)
	// After the intent, so a refused call does not mark its key enrolled.
	if p.cfg.WriteAhead && !p.writeIntent(w, r, c) {
		return
	}
	p.maybeEnroll(c.keyFP, name)

	if r.Body != nil && r.Body != http.NoBody {
		r.Body = &teeBody{rc: r.Body, c: c}
	} else {
		c.reqDone = true
	}
	ctx := context.WithValue(r.Context(), ctxKey{}, c)
	rp.ServeHTTP(w, r.WithContext(ctx))
}

// writeIntent records the intent of the call and waits until it is on disk. If
// it cannot be written the call is refused with 503 and not forwarded: it is
// not recorded, and not counted as dropped, since nothing was sent.
func (p *Proxy) writeIntent(w http.ResponseWriter, r *http.Request, c *call) bool {
	c.callID = ledger.NewCallID()
	seq, err := p.writer.Intent(r.Context(), intentEntry(r, c))
	if err != nil {
		p.log.ErrorContext(r.Context(), "write-ahead failed, call refused", "provider", c.upstream, "error", err)
		http.Error(w, refusedBody, http.StatusServiceUnavailable)
		return false
	}
	c.intentSeq = seq
	return true
}

// intentEntry is the intent of a call (SPEC §4.9). It holds nothing of the
// body: that is hashed while it streams, after the forward.
func intentEntry(r *http.Request, c *call) ledger.Entry {
	e := ledger.Entry{
		"type": ledger.TypeIntent, "ts": ledger.FormatTime(c.start), "call_id": c.callID,
		"provider": c.upstream, "api_style": c.style, "endpoint": intentEndpoint(r, c.path),
		"method": c.method, "path": cleanUTF8(c.path), "key_fp": c.keyFP, "purpose": c.purpose, "salt_id": c.saltID,
	}
	if n, ok := declaredBytes(r); ok {
		e["declared_bytes_in"] = n
	}
	return e
}

// intentEndpoint is the endpoint class the call entry will have. An upgrade
// request is a WebSocket session, which the call entry calls realtime.
func intentEndpoint(r *http.Request, path string) string {
	if strings.Contains(strings.ToLower(r.Header.Get("Upgrade")), "websocket") {
		return "realtime"
	}
	return endpointClass(path)
}

// declaredBytes is the Content-Length of the request, if it has one.
func declaredBytes(r *http.Request) (int64, bool) {
	if r.ContentLength > 0 {
		return r.ContentLength, true
	}
	return 0, r.ContentLength == 0 && r.Header.Get("Content-Length") != ""
}

// readProvenance reads the X-Provenance-* headers, then strips them so they are not forwarded.
func (c *call) readProvenance(r *http.Request) {
	c.purpose = strings.TrimSpace(r.Header.Get("X-Provenance-Purpose"))
	c.note = truncateUTF8(r.Header.Get("X-Provenance-Note"), maxNoteBytes)
	c.gitRef = truncateUTF8(r.Header.Get("X-Provenance-Git-Ref"), maxGitRefBytes)
	for k := range r.Header {
		if strings.HasPrefix(strings.ToLower(k), "x-provenance-") {
			r.Header.Del(k)
		}
	}
}

func extractKey(r *http.Request) string {
	if a := r.Header.Get("Authorization"); strings.HasPrefix(strings.ToLower(a), "bearer ") {
		return strings.TrimSpace(a[7:])
	}
	if v := firstHeader(r.Header, "X-Api-Key", "X-Goog-Api-Key", "Api-Key"); v != "" {
		return v
	}
	return r.URL.Query().Get("key")
}

// firstHeader returns the first non-empty value among names.
func firstHeader(h http.Header, names ...string) string {
	for _, n := range names {
		if v := h.Get(n); v != "" {
			return v
		}
	}
	return ""
}

func (p *Proxy) resolvePurpose(c *call) {
	if c.purpose != "" {
		c.checkHeaderPurpose()
		return
	}
	if purpose, ok := p.routePurpose(c); ok {
		c.purpose = purpose
		return
	}
	c.purpose = p.defaultPurpose(c.keyFP)
}

// checkHeaderPurpose keeps a valid header tag and replaces an invalid one with
// untagged and a note, so a bad header never rejects the call.
func (c *call) checkHeaderPurpose() {
	if !ValidPurpose(c.purpose) {
		c.note = invalidPurposeNote(c.note, c.purpose)
		c.purpose = "untagged"
		return
	}
	if c.purpose == otherDeclared && c.note == "" {
		c.note = "other-declared without a note"
	}
}

// routePurpose returns the purpose of the first route rule that matches the call.
func (p *Proxy) routePurpose(c *call) (string, bool) {
	for _, rr := range p.cfg.Routes {
		if (rr.Upstream == "" || rr.Upstream == c.upstream) && strings.HasPrefix(c.path, rr.Prefix) {
			return rr.Purpose, true
		}
	}
	return "", false
}

// defaultPurpose is the per-key default, else the config default, else untagged.
func (p *Proxy) defaultPurpose(keyFP string) string {
	if d, ok := p.cfg.KeyDefaults[keyFP]; ok {
		return d
	}
	if p.cfg.DefaultPurpose == "" {
		return "untagged"
	}
	return p.cfg.DefaultPurpose
}

func (p *Proxy) maybeEnroll(fp, upstream string) {
	if fp == "" || !p.cfg.AutoEnroll {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, seen := p.known[fp]; seen {
		return
	}
	// Mark the key known only if the enrolment was accepted, so a dropped one
	// is retried on the key's next call.
	if p.writer.Enqueue(ledger.Entry{"type": ledger.TypeKeyEvent, "action": "auto_enroll",
		"key_fp": fp, "provider": upstream, "label": "auto-enrolled by proxy", "reason": "first call seen"}) {
		p.known[fp] = true
	}
}

// cleanUTF8 replaces invalid UTF-8 with U+FFFD. The canonical writer refuses
// an invalid string, and a failed batch write drops every entry in the batch.
func cleanUTF8(s string) string { return strings.ToValidUTF8(s, "\uFFFD") }

// truncateUTF8 returns s as valid UTF-8 of at most n bytes, cut on a character
// boundary. The truncation marker counts towards n.
func truncateUTF8(s string, n int) string {
	s = cleanUTF8(s)
	if len(s) <= n {
		return s
	}
	i := max(n-len(truncMarker), 0)
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i] + truncMarker
}

// Notes added to a call whose usage could not be taken whole.
const (
	outOfRangeNote = "usage count out of range, ignored"
	compressedNote = "compressed frames, usage not read"
	oversizeNote   = "message too long, usage not read"
)

// usageNote is what the proxy says about a usage it could not take whole.
func (u *usage) usageNote() string {
	var notes []string
	if u.OutOfRange {
		notes = append(notes, outOfRangeNote)
	}
	if u.Compressed {
		notes = append(notes, compressedNote)
	}
	if u.Oversize {
		notes = append(notes, oversizeNote)
	}
	return strings.Join(notes, " ")
}

// recordedNote is the caller's note, followed by the usage note when there is
// one. The result stays within maxNoteBytes.
func (c *call) recordedNote(u *usage) string {
	extra := u.usageNote()
	if extra == "" {
		return c.note
	}
	if c.note == "" {
		return extra
	}
	return truncateUTF8(c.note, maxNoteBytes-1-len(extra)) + " " + extra
}

// invalidPurposeNote adds the rejected header value to the caller's note. The
// result stays within maxNoteBytes. The text about the purpose keeps up to half
// of that, the caller's note the rest, so neither can push the other out.
func invalidPurposeNote(note, value string) string {
	msg := invalidPurposeMsg + cleanUTF8(value)
	if note == "" {
		return truncateUTF8(msg, maxNoteBytes)
	}
	const sep = 1
	note = truncateUTF8(note, maxNoteBytes-sep-min(len(msg), maxNoteBytes/2))
	return note + " " + truncateUTF8(msg, maxNoteBytes-sep-len(note))
}

// teeBody hashes and partially captures the request body as it is forwarded.
type teeBody struct {
	rc io.ReadCloser
	c  *call
}

// Read reports EOF again once the body has ended. The transport reads once more
// after Content-Length bytes, by when the server may have closed the body for
// an early reply, and the error from that would drop the upstream connection.
func (t *teeBody) Read(b []byte) (int, error) {
	if t.c.reqDone {
		return 0, io.EOF
	}
	n, err := t.rc.Read(b)
	if n > 0 {
		t.c.reqMAC.Write(b[:n])
		t.c.reqBytes += int64(n)
		if room := maxReqCapture - len(t.c.reqCap); room > 0 {
			k := n
			if k > room {
				k = room
			}
			t.c.reqCap = append(t.c.reqCap, b[:k]...)
		}
	}
	if err == io.EOF {
		t.c.reqDone = true
	}
	return n, err
}

func (t *teeBody) Close() error { return t.rc.Close() }

// respBody hashes the response as it streams to the client and records the
// entry when the body ends (EOF) or is closed early.
type respBody struct {
	rc     io.ReadCloser
	p      *Proxy
	c      *call
	status int
	stream bool
	mac    hash.Hash
	n      int64
	buf    []byte
	sse    *sseParser
	u      usage
	sawEOF bool
}

func (rb *respBody) Read(b []byte) (int, error) {
	n, err := rb.rc.Read(b)
	if n > 0 {
		rb.mac.Write(b[:n])
		rb.n += int64(n)
		if rb.stream {
			rb.sse.Write(b[:n])
		} else if len(rb.buf)+n <= maxRespCapture {
			rb.buf = append(rb.buf, b[:n]...)
		}
	}
	if err == io.EOF {
		rb.sawEOF = true
		rb.finish(false)
	}
	return n, err
}

func (rb *respBody) Close() error {
	err := rb.rc.Close()
	rb.finish(!rb.sawEOF)
	return err
}

func (rb *respBody) finish(aborted bool) {
	rb.c.once.Do(func() {
		if rb.stream {
			rb.sse.Flush()
		} else if rb.n <= maxRespCapture {
			rb.u.absorbJSON(rb.buf)
		}
		rb.p.record(rb.c, rb.status, rb.stream, &rb.u, rb.mac.Sum(nil), rb.n, aborted)
	})
}

func (p *Proxy) modifyResponse(resp *http.Response) error {
	c, ok := resp.Request.Context().Value(ctxKey{}).(*call)
	if !ok {
		return nil
	}
	if resp.StatusCode == http.StatusSwitchingProtocols {
		// ReverseProxy uses the body as the raw backend connection. Wrap it so
		// both directions are counted and HMACed, and record on close.
		rwc, ok := resp.Body.(io.ReadWriteCloser)
		if !ok {
			return nil // ReverseProxy will reject this response itself
		}
		c.transport = "websocket"
		uc := newUpgradeConn(rwc, p, c)
		p.mu.Lock()
		p.upgrades[uc] = struct{}{}
		p.mu.Unlock()
		resp.Body = uc
		return nil
	}
	stream := strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream")
	rb := &respBody{rc: resp.Body, p: p, c: c, status: resp.StatusCode, stream: stream,
		mac: hmac.New(sha256.New, c.entryKey)}
	rb.sse = &sseParser{u: &rb.u}
	resp.Body = rb
	return nil
}

// upgradeConn wraps the backend side of an upgraded (WebSocket) connection.
// Reads are upstream→client (output); writes are client→upstream (input).
type upgradeConn struct {
	rwc io.ReadWriteCloser
	p   *Proxy
	c   *call

	mu       sync.Mutex
	idle     *sync.Cond // signalled when inflight drops
	inflight int        // Read and Write calls that have not counted their bytes yet
	out      hash.Hash
	n        int64
	ws       wsParser // reads the upstream frames for usage; the bytes pass on as they are
	used     usage
}

func newUpgradeConn(rwc io.ReadWriteCloser, p *Proxy, c *call) *upgradeConn {
	u := &upgradeConn{rwc: rwc, p: p, c: c, out: hmac.New(sha256.New, c.entryKey)}
	u.ws.u = &u.used
	u.idle = sync.NewCond(&u.mu)
	return u
}

func (u *upgradeConn) begin() {
	u.mu.Lock()
	u.inflight++
	u.mu.Unlock()
}

func (u *upgradeConn) end() {
	u.inflight--
	if u.inflight == 0 {
		u.idle.Broadcast()
	}
	u.mu.Unlock()
}

func (u *upgradeConn) Read(b []byte) (int, error) {
	u.begin()
	n, err := u.rwc.Read(b)
	u.mu.Lock()
	if n > 0 {
		u.out.Write(b[:n])
		u.n += int64(n)
		u.ws.Write(b[:n])
	}
	u.end()
	return n, err
}

func (u *upgradeConn) Write(b []byte) (int, error) {
	u.begin()
	n, err := u.rwc.Write(b)
	u.mu.Lock()
	if n > 0 {
		u.c.reqMAC.Write(b[:n])
		u.c.reqBytes += int64(n)
	}
	u.end()
	return n, err
}

// Close records the session once Read and Write calls that were already in
// progress have counted their bytes. Closing rwc first is what ends them, so
// this does not wait on a quiet connection.
func (u *upgradeConn) Close() error {
	err := u.rwc.Close()
	u.mu.Lock()
	for u.inflight > 0 {
		u.idle.Wait()
	}
	u.mu.Unlock()
	u.c.once.Do(func() {
		u.mu.Lock()
		defer u.mu.Unlock()
		u.c.reqDone = true
		u.p.record(u.c, http.StatusSwitchingProtocols, false, &u.used, u.out.Sum(nil), u.n, false)
	})
	u.p.mu.Lock()
	delete(u.p.upgrades, u)
	u.p.mu.Unlock()
	return err
}

// CloseUpgrades closes every open upgraded connection, which records them.
// http.Server.Shutdown does not track hijacked connections, so call this from
// RegisterOnShutdown.
func (p *Proxy) CloseUpgrades() {
	p.mu.Lock()
	open := make([]*upgradeConn, 0, len(p.upgrades))
	for u := range p.upgrades {
		open = append(open, u)
	}
	p.mu.Unlock()
	for _, u := range open {
		_ = u.Close() // already recorded by Close; the socket error has no one to act on it
	}
}

func (p *Proxy) errorHandler(w http.ResponseWriter, r *http.Request, err error) {
	c, _ := r.Context().Value(ctxKey{}).(*call)
	if c != nil {
		empty := hmac.New(sha256.New, c.entryKey).Sum(nil)
		c.once.Do(func() { p.record(c, 0, false, &usage{}, empty, 0, false) })
	}
	p.log.ErrorContext(r.Context(), "upstream error", "error", err)
	w.WriteHeader(http.StatusBadGateway)
}

func (p *Proxy) record(c *call, status int, stream bool, u *usage, outMAC []byte, outBytes int64, aborted bool) {
	ri := parseRequest(c.reqCap, c.reqDone && int64(len(c.reqCap)) == c.reqBytes)
	model := ri.Model
	if model == "" {
		model = u.Model
	}
	e := ledger.Entry{
		"type": ledger.TypeCall, "ts": ledger.FormatTime(c.start),
		"provider": c.upstream, "api_style": c.style, "endpoint": endpointClass(c.path),
		"method": c.method, "path": cleanUTF8(c.path), "model": model, "stream": stream || ri.Stream,
		"status": status, "tokens_in": u.In, "tokens_out": u.Out, "cached_in": u.Cached,
		"usage_reported": u.Reported, "latency_ms": p.store.Now().Sub(c.start).Milliseconds(),
		"key_fp": c.keyFP, "purpose": c.purpose, "salt_id": c.saltID,
		"prompt_hmac": ledger.FormatHMAC(c.reqMAC.Sum(nil)), "output_hmac": ledger.FormatHMAC(outMAC),
		"bytes_in": c.reqBytes, "bytes_out": outBytes, "client_aborted": aborted,
	}
	if note := c.recordedNote(u); note != "" {
		e["note"] = note
	}
	if c.gitRef != "" {
		e["git_ref"] = c.gitRef
	}
	if c.transport != "" {
		e["transport"] = c.transport
		e["endpoint"] = "realtime"
	}
	if c.callID != "" {
		e["call_id"], e["intent_seq"] = c.callID, c.intentSeq
	}
	p.writer.Enqueue(e)
}

// MarshalConfig is a helper for `ambermoth init`.
func MarshalConfig(c Config) []byte {
	b, _ := json.MarshalIndent(c, "", "  ")
	return append(b, '\n')
}
