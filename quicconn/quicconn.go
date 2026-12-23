// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package quicconn carries Tsubasa stream sessions over HTTP/3 DATAGRAM.
package quicconn

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
)

const (
	path         = "/.well-known/masque/udp/tsubasa/0/"
	chunkPayload = 1200
	// total (the frame's byte length) is a uint16, so a frame carries at most
	// 65535 bytes = ceil(65535 / chunkPayload) fragments. 55 is that ceiling for
	// a 1200-byte chunk; anything larger is a corrupt/oversized frame.
	maxFragments = 55
)

// ackTimeoutDefault is the retransmit timer (RTO) floor. It must comfortably
// exceed the round-trip time of realistic paths (a 90 ms RTT is ~180 ms round
// trip), otherwise every fragment is retransmitted before its ACK can return and
// the link collapses into a retransmit storm. The old 150 ms value sat below a
// trans-oceanic round trip and systematically re-sent every fragment.
const ackTimeoutDefault = 500 * time.Millisecond

// ackWindowDefault bounds the number of in-flight (unacknowledged) datagrams. A
// larger window fills more of the bandwidth-delay product on high-RTT paths: 512
// fragments of 1200 bytes (~600 KB) sustains ~27 Mbps at an 87 ms RTT. Memory and
// the underlying QUIC datagram send queue (hard limit 32) provide natural
// backpressure beyond it.
const ackWindowDefault = 1024

type datagramStream interface {
	SendDatagram([]byte) error
	ReceiveDatagram(context.Context) ([]byte, error)
	Context() context.Context
	Close() error
}

type fragment struct {
	count     uint16
	parts     [][]byte
	got, size int
}
type fragKey struct {
	id    uint32
	index uint16
}

// Conn adapts one HTTP/3 CONNECT-UDP association to net.Conn. Frames are split
// into QUIC datagrams and individually acknowledged/retried because QUIC DATAGRAM
// is intentionally lossy while the existing Tsubasa stream framing is reliable.
//
// The write side is a persistent, bounded sliding-window sender shared across
// Write calls. Write does not wait for its fragments to be acknowledged; it
// enqueues them and returns, and a single sender loop fills the in-flight window,
// retransmits on timeout, and retires fragments as ACKs arrive. This lets the
// many small Writes the upper layer issues pipeline into one continuous window
// instead of each one stalling for a full round trip before the next begins.
type Conn struct {
	stream      datagramStream
	closeFn     func() error
	readMu      sync.Mutex
	mu          sync.Mutex
	id          uint32
	frags       map[uint32]*fragment
	acks        map[fragKey]chan struct{}
	sendWake    chan struct{}
	completed   map[uint32]bool
	completedOrder []uint32
	frames      chan []byte
	readBuf     []byte
	readDeadline, writeDeadline time.Time

	// send queue and sender state
	sendQueue   chan *outFrag
	sendErr     error
	sendClosed  bool

	// Tunable sliding-window parameters (per-connection so tests can shorten
	// them without racing the package globals).
	ackWindow  int
	ackTimeout time.Duration
}

// outFrag is one fragment queued for sending.
type outFrag struct {
	data     []byte
	ack      chan struct{}
	attempts int
	next     time.Time
	done     bool
}

func newConn(stream datagramStream, closeFn func() error) *Conn {
	c := &Conn{
		stream:     stream,
		closeFn:    closeFn,
		frags:      make(map[uint32]*fragment),
		acks:       make(map[fragKey]chan struct{}),
		sendWake:   make(chan struct{}, 1),
		frames:     make(chan []byte, 64),
		completed:  make(map[uint32]bool),
		ackWindow:  ackWindowDefault,
		ackTimeout: ackTimeoutDefault,
	}
	c.sendQueue = make(chan *outFrag, c.ackWindow)
	go c.receiveLoop()
	go c.sendLoop()
	return c
}

func (c *Conn) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	count := (len(p) + chunkPayload - 1) / chunkPayload
	if len(p) > 65535 || count > maxFragments {
		return 0, fmt.Errorf("quicconn: frame %d bytes exceeds datagram limit", len(p))
	}
	c.mu.Lock()
	if c.sendErr != nil {
		err := c.sendErr
		c.mu.Unlock()
		return 0, err
	}
	c.id++
	id := c.id
	c.mu.Unlock()

	parts := make([]*outFrag, count)
	c.mu.Lock()
	for i := range parts {
		lo, hi := i*chunkPayload, (i+1)*chunkPayload
		if hi > len(p) {
			hi = len(p)
		}
		b := make([]byte, 11+hi-lo)
		binary.BigEndian.PutUint32(b[1:5], id)
		binary.BigEndian.PutUint16(b[5:7], uint16(i))
		binary.BigEndian.PutUint16(b[7:9], uint16(count))
		binary.BigEndian.PutUint16(b[9:11], uint16(len(p)))
		copy(b[11:], p[lo:hi])
		parts[i] = &outFrag{data: b, ack: make(chan struct{})}
		c.acks[fragKey{id, uint16(i)}] = parts[i].ack
	}
	c.mu.Unlock()

	// Enqueue all fragments. If the sender has died, surface its error.
	for i := range parts {
		if err := c.enqueue(parts[i]); err != nil {
			// Clean up the waiters we registered but never sent.
			c.mu.Lock()
			for j := i; j < len(parts); j++ {
				delete(c.acks, fragKey{id, uint16(j)})
			}
			c.mu.Unlock()
			return 0, err
		}
	}
	return len(p), nil
}

// enqueue hands one fragment to the sender, blocking when the queue is full and
// honoring the write deadline and stream context.
func (c *Conn) enqueue(f *outFrag) error {
	for {
		c.mu.Lock()
		sendErr := c.sendErr
		deadline := c.writeDeadline
		closed := c.sendClosed
		c.mu.Unlock()
		if sendErr != nil {
			return sendErr
		}
		if closed {
			return c.stream.Context().Err()
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			return timeoutError{}
		}
		select {
		case c.sendQueue <- f:
			c.wakeSender()
			return nil
		default:
		}
		// Queue full: wait for the sender to make space or a deadline to pass.
		var t *time.Timer
		var tc <-chan time.Time
		if !deadline.IsZero() {
			d := time.Until(deadline)
			if d < 0 {
				d = 0
			}
			t = time.NewTimer(d)
			tc = t.C
		}
		select {
		case c.sendQueue <- f:
			c.wakeSender()
			if t != nil {
				t.Stop()
			}
			return nil
		case <-c.sendWake:
			if t != nil {
				t.Stop()
			}
		case <-tc:
			return timeoutError{}
		case <-c.stream.Context().Done():
			if t != nil {
				t.Stop()
			}
			return c.stream.Context().Err()
		}
	}
}

// sendLoop is the single sender: it fills the in-flight window from the queue,
// retires fragments as ACKs arrive, and retransmits on timeout.
func (c *Conn) sendLoop() {
	// inFlight tracks fragments currently awaiting ACK, in send order.
	inFlight := make([]*outFrag, 0, c.ackWindow)
	defer func() {
		c.mu.Lock()
		if c.sendErr == nil {
			c.sendErr = errors.New("quicconn: sender stopped")
		}
		c.sendClosed = true
		c.mu.Unlock()
		c.wakeSender()
	}()

	for {
		c.mu.Lock()
		sendErr := c.sendErr
		deadline := c.writeDeadline
		c.mu.Unlock()
		if sendErr != nil {
			return
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			// A write deadline in the past tears the sender down: report it.
			c.mu.Lock()
			c.sendErr = timeoutError{}
			c.mu.Unlock()
			c.wakeSender()
			return
		}

		if err := c.stream.Context().Err(); err != nil {
			c.mu.Lock()
			c.sendErr = err
			c.mu.Unlock()
			c.wakeSender()
			return
		}

		// Retire ACKed fragments.
		retired := false
		for _, f := range inFlight {
			if f.done {
				continue
			}
			select {
			case <-f.ack:
				f.done = true
				retired = true
			default:
			}
		}
		if retired {
			compact := inFlight[:0]
			for _, f := range inFlight {
				if !f.done {
					compact = append(compact, f)
				}
			}
			inFlight = compact
		}

		now := time.Now()
		// Fill the window: send new fragments from the queue while there is room.
		for len(inFlight) < c.ackWindow {
			var f *outFrag
			select {
			case f = <-c.sendQueue:
			default:
				f = nil
			}
			if f == nil {
				break
			}
			if err := c.stream.SendDatagram(f.data); err != nil {
				c.mu.Lock()
				c.sendErr = err
				c.mu.Unlock()
				c.wakeSender()
				return
			}
			f.attempts = 1
			f.next = now.Add(c.ackTimeout)
			inFlight = append(inFlight, f)
			c.wakeSender() // signal queued encoders that space freed up
		}

		// Compute the next retransmit deadline or wake event.
		var earliest time.Time
		var hasEarliest bool
		var retry *outFrag
		for _, f := range inFlight {
			if f.done {
				continue
			}
			if now.Before(f.next) {
				if !hasEarliest || f.next.Before(earliest) {
					earliest = f.next
					hasEarliest = true
				}
				continue
			}
			// Overdue: retransmit the oldest overdue fragment.
			if retry == nil || f.next.Before(retry.next) {
				retry = f
			}
		}
		if retry != nil {
			if retry.attempts >= 12 {
				c.mu.Lock()
				c.sendErr = errors.New("quicconn: datagram acknowledgement timed out")
				c.mu.Unlock()
				c.wakeSender()
				return
			}
			if err := c.stream.SendDatagram(retry.data); err != nil {
				c.mu.Lock()
				c.sendErr = err
				c.mu.Unlock()
				c.wakeSender()
				return
			}
			retry.attempts++
			retry.next = now.Add(c.ackTimeout)
			// Recompute earliest after rescheduling.
			earliest = retry.next
			hasEarliest = true
			for _, f := range inFlight {
				if f.done {
					continue
				}
				if f.next.Before(earliest) {
					earliest = f.next
				}
			}
		}

		// Wait for an ACK, an enqueue (blocked writers releasing), the earliest
		// retransmit deadline, or the stream context ending.
		var tc <-chan time.Time
		var t *time.Timer
		if hasEarliest {
			d := time.Until(earliest)
			if d < 0 {
				d = 0
			}
			t = time.NewTimer(d)
			tc = t.C
		}
		// If no in-flight work but writers may still enqueue, wait on sendWake.
		if len(inFlight) == 0 && !hasEarliest {
			select {
			case <-c.sendWake:
				continue
			case <-c.stream.Context().Done():
				c.mu.Lock()
				c.sendErr = context.Canceled
				c.mu.Unlock()
				c.wakeSender()
				return
			}
		}
		select {
		case <-c.sendWake:
		case <-tc:
		case <-c.stream.Context().Done():
			if t != nil {
				t.Stop()
			}
			c.mu.Lock()
			c.sendErr = context.Canceled
			c.mu.Unlock()
			c.wakeSender()
			return
		}
		if t != nil {
			t.Stop()
		}
	}
}

func (c *Conn) wakeSender() {
	select {
	case c.sendWake <- struct{}{}:
	default:
	}
}

func deadlineRemaining(d time.Time) time.Duration {
	if d.IsZero() {
		return 24 * time.Hour
	}
	x := time.Until(d)
	if x < 0 {
		return 0
	}
	return x
}

type timeoutError struct{}

func (timeoutError) Error() string   { return "quicconn: I/O timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

func (c *Conn) receiveLoop() {
	for {
		b, err := c.stream.ReceiveDatagram(c.stream.Context())
		if err != nil {
			close(c.frames)
			return
		}
		if len(b) < 1 {
			continue
		}
		switch b[0] {
		case 1: // fragment acknowledgement
			if len(b) != 7 {
				continue
			}
			key := fragKey{binary.BigEndian.Uint32(b[1:5]), binary.BigEndian.Uint16(b[5:7])}
			c.mu.Lock()
			ack := c.acks[key]
			if ack != nil {
				delete(c.acks, key)
			}
			c.mu.Unlock()
			if ack != nil {
				select {
				case <-ack:
				default:
					close(ack)
					c.wakeSender()
				}
			}
		case 0: // data fragment
			if len(b) < 12 {
				continue
			}
			id := binary.BigEndian.Uint32(b[1:5])
			index, count := binary.BigEndian.Uint16(b[5:7]), binary.BigEndian.Uint16(b[7:9])
			total := int(binary.BigEndian.Uint16(b[9:11]))
			if count == 0 || count > maxFragments || index >= count || total <= 0 || count != uint16((total+chunkPayload-1)/chunkPayload) {
				continue
			}
			want := chunkPayload
			if index == count-1 {
				want = total - int(index)*chunkPayload
			}
			if len(b)-11 != want {
				continue
			}
			ack := make([]byte, 7)
			ack[0] = 1
			binary.BigEndian.PutUint32(ack[1:5], id)
			binary.BigEndian.PutUint16(ack[5:7], index)
			_ = c.stream.SendDatagram(ack)
			c.mu.Lock()
			if c.completed[id] {
				c.mu.Unlock()
				continue
			}
			f := c.frags[id]
			if f == nil {
				if len(c.frags) >= 64 {
					for old := range c.frags {
						delete(c.frags, old)
						break
					}
				}
				f = &fragment{count: count, parts: make([][]byte, count), size: total}
				c.frags[id] = f
			}
			if f.count != count || f.size != total || f.parts[index] != nil {
				c.mu.Unlock()
				continue
			}
			f.parts[index] = append([]byte(nil), b[11:]...)
			f.got++
			if f.got == int(count) {
				out := make([]byte, 0, total)
				for _, part := range f.parts {
					out = append(out, part...)
				}
				delete(c.frags, id)
				c.completed[id] = true
				c.completedOrder = append(c.completedOrder, id)
				if len(c.completedOrder) > 64 {
					delete(c.completed, c.completedOrder[0])
					c.completedOrder = c.completedOrder[1:]
				}
				c.mu.Unlock()
				if len(out) == total {
					select {
					case c.frames <- out:
					case <-c.stream.Context().Done():
						return
					}
				}
			} else {
				c.mu.Unlock()
			}
		}
	}
}

func (c *Conn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	c.readMu.Lock()
	defer c.readMu.Unlock()
	for len(c.readBuf) == 0 {
		c.mu.Lock()
		readDeadline := c.readDeadline
		c.mu.Unlock()
		if readDeadline.IsZero() {
			frame, ok := <-c.frames
			if !ok {
				return 0, io.EOF
			}
			c.readBuf = frame
			break
		}
		t := time.NewTimer(deadlineRemaining(readDeadline))
		select {
		case frame, ok := <-c.frames:
			t.Stop()
			if !ok {
				return 0, io.EOF
			}
			c.readBuf = frame
		case <-t.C:
			return 0, timeoutError{}
		case <-c.stream.Context().Done():
			t.Stop()
			return 0, c.stream.Context().Err()
		}
	}
	n := copy(p, c.readBuf)
	c.readBuf = c.readBuf[n:]
	return n, nil
}
func (c *Conn) Close() error {
	if c.closeFn != nil {
		return c.closeFn()
	}
	return c.stream.Close()
}
func (c *Conn) LocalAddr() net.Addr  { return quicAddr("local") }
func (c *Conn) RemoteAddr() net.Addr { return quicAddr("remote") }
func (c *Conn) SetDeadline(t time.Time) error {
	c.mu.Lock()
	c.readDeadline, c.writeDeadline = t, t
	c.mu.Unlock()
	c.wakeSender()
	return nil
}
func (c *Conn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	c.readDeadline = t
	c.mu.Unlock()
	return nil
}
func (c *Conn) SetWriteDeadline(t time.Time) error {
	c.mu.Lock()
	c.writeDeadline = t
	c.mu.Unlock()
	c.wakeSender()
	return nil
}

type quicAddr string

func (a quicAddr) Network() string { return "quic" }
func (a quicAddr) String() string  { return string(a) }

// Dial opens an HTTP/3 CONNECT-UDP association. The certificate is validated
// using tlsConf's server name and trust roots.
func Dial(ctx context.Context, addr string, tlsConf *tls.Config, control func(network, address string, c syscall.RawConn) error) (net.Conn, error) {
	if tlsConf == nil || strings.TrimSpace(tlsConf.ServerName) == "" {
		return nil, errors.New("quicconn: TLS server name is required")
	}
	remote, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return nil, err
	}
	pc, err := (&net.ListenConfig{Control: control}).ListenPacket(ctx, "udp", ":0")
	if err != nil {
		return nil, err
	}
	transport := &quic.Transport{Conn: pc}
	qcfg := &quic.Config{EnableDatagrams: true, MaxIdleTimeout: 45 * time.Second, KeepAlivePeriod: 15 * time.Second}
	conn, err := transport.Dial(ctx, remote, tlsConf.Clone(), qcfg)
	if err != nil {
		_ = transport.Close()
		return nil, err
	}
	tr := &http3.Transport{EnableDatagrams: true}
	cc := tr.NewClientConn(conn)
	stream, err := cc.OpenRequestStream(ctx)
	if err != nil {
		_ = conn.CloseWithError(0, "")
		_ = tr.Close()
		_ = transport.Close()
		return nil, err
	}
	u := &url.URL{Scheme: "https", Host: addr, Path: path}
	req := &http.Request{Method: http.MethodConnect, URL: u, Host: addr, Proto: "connect-udp", Header: make(http.Header)}
	if err = stream.SendRequestHeader(req); err != nil {
		_ = conn.CloseWithError(0, "")
		_ = tr.Close()
		_ = transport.Close()
		return nil, err
	}
	resp, err := stream.ReadResponse()
	if err != nil {
		_ = conn.CloseWithError(0, "")
		_ = tr.Close()
		_ = transport.Close()
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		_ = conn.CloseWithError(0, "")
		_ = tr.Close()
		_ = transport.Close()
		return nil, fmt.Errorf("quicconn: CONNECT-UDP returned %s", resp.Status)
	}
	return newConn(stream, func() error {
		_ = stream.Close()
		err := conn.CloseWithError(0, "")
		_ = tr.Close()
		_ = transport.Close()
		return err
	}), nil
}

// Serve runs an HTTP/3 endpoint and forwards valid CONNECT-UDP streams to handler.
func Serve(ctx context.Context, addr string, tlsConf *tls.Config, handler func(context.Context, net.Conn)) error {
	if tlsConf == nil || len(tlsConf.Certificates) == 0 && tlsConf.GetCertificate == nil {
		return errors.New("quicconn: server TLS certificate is required")
	}
	srv := &http3.Server{Addr: addr, TLSConfig: tlsConf.Clone(), EnableDatagrams: true, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Proto != "connect-udp" || r.URL.Path != path {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, "<!doctype html><title>Welcome</title><h1>Welcome</h1>")
			return
		}
		streamer, ok := w.(http3.HTTPStreamer)
		if !ok {
			http.Error(w, "HTTP/3 stream unavailable", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
		if err := http.NewResponseController(w).Flush(); err != nil {
			return
		}
		stream := streamer.HTTPStream()
		c := newConn(stream, stream.Close)
		handler(r.Context(), c)
		_ = c.Close()
	})}
	stop := context.AfterFunc(ctx, func() { _ = srv.Close() })
	err := srv.ListenAndServe()
	stop()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

var _ net.Conn = (*Conn)(nil)
