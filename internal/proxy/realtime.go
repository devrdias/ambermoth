package proxy

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
)

// maxWSMessage is the longest text message kept to look for usage. A
// response.done is a few kilobytes; a longer message is skipped.
const maxWSMessage = 1 << 20

// WebSocket opcodes (RFC 6455 §5.2).
const (
	wsOpContinuation = 0x0
	wsOpText         = 0x1
	wsOpBinary       = 0x2
	wsOpClose        = 0x8
	wsOpPing         = 0x9
	wsOpPong         = 0xa
)

// wsParser reads the frames an upstream sends over an upgraded connection and
// adds up the usage of the Realtime API's response.done events (SPEC §6.5). It
// only looks: the bytes reach the client as they came. Reads can end anywhere,
// so it keeps its place between calls to Write. After a frame that breaks the
// protocol, or one it cannot read, it stops and keeps what it has.
type wsParser struct {
	u *usage

	hdr  []byte // header bytes of the frame being read
	left int64  // payload bytes of the current frame still to come
	data bool   // the current frame is a data frame
	fin  bool   // the current frame ends its message

	inMsg   bool   // a message has started and has not ended
	text    bool   // the message in progress is text that is being kept
	msg     []byte // that text so far
	stopped bool
}

// Write feeds the parser the next bytes from the upstream.
func (p *wsParser) Write(b []byte) {
	for len(b) > 0 && !p.stopped {
		if p.left > 0 {
			b = p.payload(b)
		} else {
			b = p.header(b)
		}
	}
}

// header takes bytes until the frame header is whole, then starts the frame.
func (p *wsParser) header(b []byte) []byte {
	for len(b) > 0 && !p.stopped {
		p.hdr = append(p.hdr, b[0])
		b = b[1:]
		if len(p.hdr) == 2 && !p.checkFlags() {
			return nil
		}
		if len(p.hdr) >= 2 && len(p.hdr) == 2+lengthBytes(p.hdr[1]&0x7f) {
			p.begin()
			return b
		}
	}
	return b
}

// checkFlags stops the parser on a header it cannot or must not read. A server
// frame is never masked. RSV1 means the frame is compressed (permessage-deflate),
// which is negotiated for the whole connection, so nothing after it can be read.
func (p *wsParser) checkFlags() bool {
	b0, b1 := p.hdr[0], p.hdr[1]
	switch {
	case b0&0x40 != 0:
		p.u.Compressed = true
	case b0&0x30 != 0, b1&0x80 != 0:
	default:
		return true
	}
	p.stopped = true
	return false
}

// lengthBytes is how many bytes follow the first two of a header for the 7-bit length field.
func lengthBytes(l7 byte) int {
	switch l7 {
	case 126:
		return 2
	case 127:
		return 8
	}
	return 0
}

// payloadLen reads the frame length from a whole header.
func (p *wsParser) payloadLen() (int64, bool) {
	switch l7 := int64(p.hdr[1] & 0x7f); l7 {
	case 126:
		return int64(binary.BigEndian.Uint16(p.hdr[2:])), true
	case 127:
		n := binary.BigEndian.Uint64(p.hdr[2:])
		return int64(n), n>>62 == 0 // the top bit must be 0; anything this long is not real
	default:
		return l7, true
	}
}

// begin starts the frame whose header is whole.
func (p *wsParser) begin() {
	n, ok := p.payloadLen()
	op, fin := p.hdr[0]&0x0f, p.hdr[0]&0x80 != 0
	if !ok || !p.accept(op, fin, n) {
		p.stopped = true
		return
	}
	p.left, p.fin = n, fin
	if n == 0 {
		p.end()
	}
}

// accept updates the message state for a frame and reports whether the frame is legal here.
func (p *wsParser) accept(op byte, fin bool, n int64) bool {
	p.data = false
	wasInMsg := p.inMsg
	switch op {
	case wsOpClose, wsOpPing, wsOpPong:
		return fin && n <= 125
	case wsOpContinuation:
		p.data = true
		return p.inMsg
	case wsOpText, wsOpBinary:
		p.data = true
		p.inMsg, p.text, p.msg = true, op == wsOpText, p.msg[:0]
		return !wasInMsg
	}
	return false
}

// payload takes the frame's payload bytes from b and returns the rest.
func (p *wsParser) payload(b []byte) []byte {
	n := min(p.left, int64(len(b)))
	if p.data && p.text {
		p.keep(b[:n])
	}
	p.left -= n
	if p.left == 0 {
		p.end()
	}
	return b[n:]
}

// keep adds payload bytes to the message. One that grows past maxWSMessage is dropped.
func (p *wsParser) keep(b []byte) {
	if len(p.msg)+len(b) > maxWSMessage {
		p.text, p.msg = false, nil
		p.u.Oversize = true
		return
	}
	p.msg = append(p.msg, b...)
}

// end finishes a frame, and the message too when this was its last frame.
func (p *wsParser) end() {
	p.hdr = p.hdr[:0]
	if !p.data || !p.fin {
		return
	}
	if p.text {
		p.handle(p.msg)
	}
	p.inMsg, p.text = false, false
	if cap(p.msg) > 64<<10 {
		p.msg = nil
	}
}

// handle adds the usage of a response.done event. Other messages are ignored.
func (p *wsParser) handle(msg []byte) {
	if !bytes.Contains(msg, []byte("response.done")) {
		return
	}
	var m map[string]any
	if json.Unmarshal(msg, &m) != nil || m["type"] != "response.done" {
		return
	}
	p.u.addUsage(sub(sub(m, "response"), "usage"))
}
