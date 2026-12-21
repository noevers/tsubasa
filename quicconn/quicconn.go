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
	chunkPayload = 1000
	maxFragments = 65 // total is a uint16; each datagram leaves 11 bytes for framing
	ackTimeout   = 150 * time.Millisecond
)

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
type Conn struct {
	stream                      datagramStream
	closeFn                     func() error
	writeMu                     sync.Mutex
	readMu                      sync.Mutex
	mu                          sync.Mutex
	id                          uint32
	frags                       map[uint32]*fragment
	acks                        map[fragKey]chan struct{}
	frames                      chan []byte
	readBuf                     []byte
	readDeadline, writeDeadline time.Time
}

func newConn(stream datagramStream, closeFn func() error) *Conn {
	c := &Conn{stream: stream, closeFn: closeFn, frags: make(map[uint32]*fragment), acks: make(map[fragKey]chan struct{}), frames: make(chan []byte, 64)}
	go c.receiveLoop()
	return c
}

func (c *Conn) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	count := (len(p) + chunkPayload - 1) / chunkPayload
	if count > maxFragments {
		return 0, fmt.Errorf("quicconn: frame %d bytes exceeds datagram limit", len(p))
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	c.mu.Lock()
	c.id++
	id := c.id
	c.mu.Unlock()
	for i := 0; i < count; i++ {
		lo := i * chunkPayload
		hi := lo + chunkPayload
		if hi > len(p) {
			hi = len(p)
		}
		b := make([]byte, 11+hi-lo)
		b[0] = 0
		binary.BigEndian.PutUint32(b[1:5], id)
		binary.BigEndian.PutUint16(b[5:7], uint16(i))
		binary.BigEndian.PutUint16(b[7:9], uint16(count))
		binary.BigEndian.PutUint16(b[9:11], uint16(len(p)))
		copy(b[11:], p[lo:hi])
		key := fragKey{id, uint16(i)}
		ack := make(chan struct{})
		c.mu.Lock()
		c.acks[key] = ack
		c.mu.Unlock()
		ok := false
		for attempt := 0; attempt < 12; attempt++ {
			c.mu.Lock()
			writeDeadline := c.writeDeadline
			c.mu.Unlock()
			wait := ackTimeout
			if !writeDeadline.IsZero() {
				remaining := time.Until(writeDeadline)
				if remaining <= 0 {
					c.mu.Lock()
					delete(c.acks, key)
					c.mu.Unlock()
					return 0, timeoutError{}
				}
				if remaining < wait {
					wait = remaining
				}
			}
			if err := c.stream.SendDatagram(b); err != nil {
				c.mu.Lock()
				delete(c.acks, key)
				c.mu.Unlock()
				return 0, err
			}
			t := time.NewTimer(wait)
			select {
			case <-ack:
				ok = true
			case <-t.C:
				if !writeDeadline.IsZero() && !time.Now().Before(writeDeadline) {
					c.mu.Lock()
					delete(c.acks, key)
					c.mu.Unlock()
					return 0, timeoutError{}
				}
			case <-c.stream.Context().Done():
				t.Stop()
				c.mu.Lock()
				delete(c.acks, key)
				c.mu.Unlock()
				return 0, c.stream.Context().Err()
			}
			if !t.Stop() {
				select {
				case <-t.C:
				default:
				}
			}
			if ok {
				break
			}
		}
		c.mu.Lock()
		delete(c.acks, key)
		c.mu.Unlock()
		if !ok {
			return 0, errors.New("quicconn: datagram acknowledgement timed out")
		}
	}
	return len(p), nil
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
			c.mu.Unlock()
			if ack != nil {
				select {
				case <-ack:
				default:
					close(ack)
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
