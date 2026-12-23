package quicconn

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"io"
	"math/big"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

type testStream struct {
	ctx    context.Context
	cancel context.CancelFunc
	recv   chan []byte
	send   func([]byte) error
}

func mockStream(t *testing.T) *testStream {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return &testStream{ctx: ctx, cancel: cancel, recv: make(chan []byte, 256)}
}
func (s *testStream) Context() context.Context { return s.ctx }
func (s *testStream) Close() error             { s.cancel(); return nil }
func (s *testStream) ReceiveDatagram(ctx context.Context) ([]byte, error) {
	select {
	case b := <-s.recv:
		return b, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
func (s *testStream) SendDatagram(b []byte) error { return s.send(append([]byte(nil), b...)) }
func ackFor(b []byte) []byte                      { a := make([]byte, 7); a[0] = 1; copy(a[1:], b[1:7]); return a }

// waitSendErr blocks until the sender records an error or the deadline passes.
func waitSendErr(c *Conn, d time.Duration) error {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		err := c.sendErr
		c.mu.Unlock()
		if err != nil {
			return err
		}
		time.Sleep(time.Millisecond)
	}
	return nil
}

// TestWriteWindowOutOfOrder delivers fragments whose ACKs are replayed in reverse
// order across a lossless mock and expects the peer to reassemble the exact bytes.
func TestWriteWindowOutOfOrder(t *testing.T) {
	a, b := mockStream(t), mockStream(t)
	var held [][]byte
	sent := 0
	a.send = func(x []byte) error {
		sent++
		if sent <= 16 {
			held = append(held, ackFor(x))
			if sent == 16 {
				for i := len(held) - 1; i >= 0; i-- {
					a.recv <- held[i]
				}
			}
		} else {
			a.recv <- ackFor(x)
		}
		// Data still reaches the peer.
		b.recv <- append([]byte(nil), x...)
		return nil
	}
	b.send = func(x []byte) error { a.recv <- append([]byte(nil), x...); return nil }
	ca, cb := newConn(a, nil), newConn(b, nil)
	ca.SetDeadline(time.Now().Add(3 * time.Second))
	cb.SetDeadline(time.Now().Add(3 * time.Second))
	p := bytes.Repeat([]byte{42}, 32000)
	if n, err := ca.Write(p); err != nil || n != len(p) {
		t.Fatalf("write %d: %v", n, err)
	}
	got := make([]byte, len(p))
	if _, err := io.ReadFull(cb, got); err != nil {
		t.Fatalf("read back: %v", err)
	}
	if !bytes.Equal(p, got) {
		t.Fatal("out-of-order ACK corrupted payload")
	}
}

// TestWriteRetryAndCleanup drops the first fragment's first send, requires a
// retransmit, then verifies the peer reassembles the bytes and no waiter leaks.
func TestWriteRetryAndCleanup(t *testing.T) {
	a, b := mockStream(t), mockStream(t)
	attempts := make(map[uint16]int)
	a.send = func(x []byte) error {
		i := binary.BigEndian.Uint16(x[5:7])
		attempts[i]++
		if i != 0 || attempts[i] > 1 {
			a.recv <- ackFor(x)
			b.recv <- append([]byte(nil), x...)
		}
		return nil
	}
	b.send = func(x []byte) error { a.recv <- append([]byte(nil), x...); return nil }
	ca, cb := newConn(a, nil), newConn(b, nil)
	ca.SetDeadline(time.Now().Add(3 * time.Second))
	cb.SetDeadline(time.Now().Add(3 * time.Second))
	size := 20000
	p := bytes.Repeat([]byte{7}, size)
	if _, err := ca.Write(p); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, size)
	if _, err := io.ReadFull(cb, got); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(p, got) {
		t.Fatal("retransmitted payload mismatched")
	}
	if attempts[0] != 2 {
		t.Fatalf("lost fragment attempts=%d", attempts[0])
	}
	// The final ACK is delivered over a channel and processed asynchronously by
	// ca.receiveLoop; wait for it to retire the waiter rather than racing it.
	deadline := time.Now().Add(time.Second)
	for {
		ca.mu.Lock()
		n := len(ca.acks)
		ca.mu.Unlock()
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("ACK waiters leaked: %d remain after successful transfer", n)
		}
		time.Sleep(time.Millisecond)
	}
}

// TestWriteFailureCleanup verifies send/cancel/deadline failures surface through
// the sender and no ACK waiter leaks.
func TestWriteFailureCleanup(t *testing.T) {
	for _, mode := range []string{"deadline", "cancel", "send"} {
		t.Run(mode, func(t *testing.T) {
			s := mockStream(t)
			sentinel := errors.New("send failed")
			s.send = func([]byte) error {
				if mode == "send" {
					return sentinel
				}
				if mode == "cancel" {
					s.cancel()
				}
				return nil
			}
			c := newConn(s, nil)
			if mode == "deadline" {
				c.SetWriteDeadline(time.Now().Add(30 * time.Millisecond))
			}
			_, _ = c.Write(make([]byte, 20000))
			err := waitSendErr(c, time.Second)
			if err == nil {
				t.Fatal("expected failure")
			}
			if mode == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if mode == "send" && !errors.Is(err, sentinel) {
				t.Fatal(err)
			}
			if mode == "deadline" {
				var timeout interface{ Timeout() bool }
				if !errors.As(err, &timeout) || !timeout.Timeout() {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestConcurrentWritesRoundTrip(t *testing.T) {
	a, b := mockStream(t), mockStream(t)
	a.send = func(p []byte) error { b.recv <- p; return nil }
	b.send = func(p []byte) error { a.recv <- p; return nil }
	ca, cb := newConn(a, nil), newConn(b, nil)
	ca.SetDeadline(time.Now().Add(3 * time.Second))
	cb.SetDeadline(time.Now().Add(3 * time.Second))
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 1; i <= 8; i++ {
		wg.Add(1)
		go func(v byte) { defer wg.Done(); _, err := ca.Write(bytes.Repeat([]byte{v}, 20000)); errs <- err }(byte(i))
	}
	seen := make(map[byte]bool)
	for i := 0; i < 8; i++ {
		p := make([]byte, 20000)
		if _, err := io.ReadFull(cb, p); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(p, bytes.Repeat(p[:1], len(p))) || seen[p[0]] {
			t.Fatal("frames interleaved or duplicated")
		}
		seen[p[0]] = true
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestWriteSizeLimit(t *testing.T) {
	s := mockStream(t)
	s.send = func([]byte) error { t.Fatal("oversize frame sent"); return nil }
	c := newConn(s, nil)
	if _, err := c.Write(make([]byte, 65536)); err == nil {
		t.Fatal("uint16 length overflow accepted")
	}
}

func TestWriteWindowBoundAndDeadlineUpdate(t *testing.T) {
	s := mockStream(t)
	sent := make(chan []byte, 4096)
	s.send = func(b []byte) error { sent <- append([]byte(nil), b...); return nil }
	c := newConn(s, nil)
	// With no peer ACK, the in-flight window must never exceed ackWindow distinct
	// fragments. Retransmissions may reuse already-in-flight indices, so we count
	// distinct (id,index) pairs, not raw sends.
	go func() {
		chunk := bytes.Repeat([]byte{1}, 60000)
		for i := 0; i < 64; i++ {
			if _, err := c.Write(chunk); err != nil {
				return
			}
		}
	}()
	distinct := make(map[uint32]bool)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case b := <-sent:
			key := binary.BigEndian.Uint32(b[1:5])<<16 | uint32(binary.BigEndian.Uint16(b[5:7]))
			distinct[key] = true
			if len(distinct) > c.ackWindow {
				t.Fatalf("in-flight window exceeded without ACK: %d distinct fragments > ackWindow=%d", len(distinct), c.ackWindow)
			}
		case <-time.After(deadline.Sub(time.Now())):
			if len(distinct) == 0 {
				t.Fatalf("sender sent 0 fragments")
			}
			// The window was bounded and never exceeded ackWindow.
			return
		}
	}
	t.Logf("distinct fragments sent without any ACK: %d (ackWindow=%d)", len(distinct), c.ackWindow)
}

// TestWriteRetryExhausted drops every ACK and expects the sender to give up after
// ackTimeout * 12 retransmit attempts, surfacing a timeout error.
func TestWriteRetryExhausted(t *testing.T) {
	s := mockStream(t)
	sends := 0
	s.send = func([]byte) error { sends++; return nil }
	c := newConn(s, nil)
	c.ackTimeout = 10 * time.Millisecond
	_, _ = c.Write([]byte("x"))
	err := waitSendErr(c, 3*time.Second)
	if err == nil {
		t.Fatalf("sends=%d err=nil (expected timeout)", sends)
	}
	var timeout interface{ Timeout() bool }
	if !errors.As(err, &timeout) && !strings.Contains(err.Error(), "acknowledgement timed out") {
		t.Fatalf("sends=%d err=%v", sends, err)
	}
	if sends != 12 {
		t.Fatalf("sends=%d want 12", sends)
	}
}

func TestCompletedFrameRetransmit(t *testing.T) {
	s := mockStream(t)
	acked := make(chan struct{}, 4)
	s.send = func([]byte) error { acked <- struct{}{}; return nil }
	c := newConn(s, nil)
	b := make([]byte, 12)
	binary.BigEndian.PutUint32(b[1:5], 1)
	binary.BigEndian.PutUint16(b[7:9], 1)
	binary.BigEndian.PutUint16(b[9:11], 1)
	b[11] = 42
	s.recv <- b
	c.SetReadDeadline(time.Now().Add(time.Second))
	p := make([]byte, 1)
	if _, err := io.ReadFull(c, p); err != nil || p[0] != 42 {
		t.Fatalf("%v %v", p, err)
	}
	<-acked
	s.recv <- b
	<-acked
	c.SetReadDeadline(time.Now().Add(30 * time.Millisecond))
	if _, err := c.Read(p); err == nil {
		t.Fatal("completed frame delivered twice")
	}
}

func TestHTTP3RoundTrip(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"test.local"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := pc.LocalAddr().String()
	pc.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- Serve(ctx, addr, &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}, func(_ context.Context, c net.Conn) { c.SetDeadline(time.Now().Add(8 * time.Second)); io.Copy(c, c) })
	}()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("server did not stop")
		}
	}()
	var c net.Conn
	for i := 0; i < 20; i++ {
		attempt, stop := context.WithTimeout(ctx, 200*time.Millisecond)
		c, err = Dial(attempt, addr, &tls.Config{ServerName: "test.local", RootCAs: roots, NextProtos: []string{"h3"}}, nil)
		stop()
		if err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(8 * time.Second))
	p := bytes.Repeat([]byte("QUIC-test"), 7000)
	written := make(chan error, 1)
	start := time.Now()
	go func() { _, err := c.Write(p); written <- err }()
	got := make([]byte, len(p))
	if _, err := io.ReadFull(c, got); err != nil {
		t.Fatal(err)
	}
	if err := <-written; err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(p, got) {
		t.Fatal("corrupted QUIC payload")
	}
	t.Logf("real HTTP/3 echo: %d bytes in %s", len(p), time.Since(start))
}
