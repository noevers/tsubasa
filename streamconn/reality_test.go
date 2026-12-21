// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package streamconn

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRealityClientServerHandshake(t *testing.T) {
	fallback := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer fallback.Close()
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	shortID := make([]byte, 8)
	if _, err := rand.Read(shortID); err != nil {
		t.Fatal(err)
	}
	serverCfg := RealityServerConfig{
		ServerName: "reality.test", Target: fallback.Listener.Addr().String(),
		PrivateKey: base64.RawURLEncoding.EncodeToString(key.Bytes()),
		ShortID:    hex.EncodeToString(shortID),
	}
	clientCfg := RealityClientConfig{
		ServerName: serverCfg.ServerName,
		PublicKey:  base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()),
		ShortID:    serverCfg.ShortID,
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	serverErr := make(chan error, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			serverErr <- err
			return
		}
		defer conn.Close()
		secure, err := RealityServerConn(context.Background(), conn, serverCfg)
		if err == nil {
			defer secure.Close()
			_ = secure.SetDeadline(time.Now().Add(2 * time.Second))
			buf := make([]byte, 4)
			_, err = secure.Read(buf)
		}
		serverErr <- err
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := RealityDialer(ln.Addr().String(), clientCfg, nil)(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("test")); err != nil {
		t.Fatal(err)
	}
	if err := <-serverErr; err != nil {
		t.Fatal(err)
	}
}
