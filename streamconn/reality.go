// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package streamconn carries Tsubasa stream sessions over TCP/TLS-like
// connections. This file adapts the maintained XTLS REALITY implementation to
// Tsubasa's net.Conn based stream transport; it does not implement the REALITY
// handshake itself.
package streamconn

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"strings"
	"syscall"
	"time"

	utls "github.com/refraction-networking/utls"
	"github.com/xtls/reality"
)

// RealityClientConfig describes a REALITY peer. PublicKey is standard or raw
// base64 for the server's 32-byte X25519 public key; ShortID is 16 hex digits.
type RealityClientConfig struct {
	ServerName  string
	PublicKey   string
	ShortID     string
	Fingerprint string
}

// RealityServerConfig configures REALITY authentication and the ordinary TLS
// destination used for unauthenticated fallback connections.
type RealityServerConfig struct {
	ServerName string
	Target     string
	PrivateKey string
	ShortID    string
	Show       bool // diagnostic logging; normally false
}

// RealityDialer opens TCP and authenticates a REALITY session using a browser
// ClientHello. It returns only after the REALITY-specific temporary certificate
// has been verified; a normal target-site certificate is rejected.
func RealityDialer(addr string, cfg RealityClientConfig, control func(network, address string, c syscall.RawConn) error) func(context.Context) (net.Conn, error) {
	d := &net.Dialer{Control: control, KeepAliveConfig: net.KeepAliveConfig{Enable: true, Idle: 15 * time.Second, Interval: 5 * time.Second, Count: 3}}
	return func(ctx context.Context) (net.Conn, error) {
		if err := validateRealityClient(cfg); err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		conn, err := d.DialContext(ctx, "tcp", addr)
		if err != nil {
			return nil, err
		}
		ok := false
		defer func() {
			if !ok {
				_ = conn.Close()
			}
		}()

		publicBytes, err := decodeFixedBase64(cfg.PublicKey, 32)
		if err != nil {
			return nil, fmt.Errorf("streamconn: REALITY public key: %w", err)
		}
		publicKey, err := ecdh.X25519().NewPublicKey(publicBytes)
		if err != nil {
			return nil, fmt.Errorf("streamconn: REALITY public key: %w", err)
		}
		shortID, err := decodeShortID(cfg.ShortID)
		if err != nil {
			return nil, err
		}

		var authKey []byte
		verified := false
		verify := func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			if len(rawCerts) != 1 || len(authKey) != 32 {
				return errors.New("streamconn: REALITY temporary certificate missing")
			}
			cert, err := x509.ParseCertificate(rawCerts[0])
			if err != nil {
				return fmt.Errorf("streamconn: REALITY certificate: %w", err)
			}
			pub, ok := cert.PublicKey.(ed25519.PublicKey)
			if !ok {
				return errors.New("streamconn: REALITY certificate has unexpected key type")
			}
			mac := hmac.New(sha512.New, authKey)
			_, _ = mac.Write(pub)
			if !hmac.Equal(mac.Sum(nil), cert.Signature) {
				return errors.New("streamconn: REALITY authentication failed")
			}
			verified = true
			return nil
		}
		tlsCfg := &utls.Config{
			ServerName: cfg.ServerName, InsecureSkipVerify: true,
			SessionTicketsDisabled: true, DynamicRecordSizingDisabled: true,
			CurvePreferences:      []utls.CurveID{utls.X25519MLKEM768, utls.X25519, utls.CurveP256, utls.CurveP384, utls.CurveP521},
			VerifyPeerCertificate: verify,
		}
		fingerprint := utls.HelloChrome_Auto
		if strings.EqualFold(strings.TrimSpace(cfg.Fingerprint), "firefox") {
			fingerprint = utls.HelloFirefox_Auto
		}
		uconn := utls.UClient(conn, tlsCfg, fingerprint)
		uconn.BuildHandshakeState()
		hello := uconn.HandshakeState.Hello
		if len(hello.SessionId) != 32 || len(hello.Raw) < 71 || uconn.HandshakeState.State13.KeyShareKeys == nil {
			return nil, errors.New("streamconn: REALITY requires a TLS 1.3 ClientHello with a session ID")
		}
		share := uconn.HandshakeState.State13.KeyShareKeys
		var ephemeral *ecdh.PrivateKey
		if share != nil {
			ephemeral = share.Ecdhe
			if ephemeral == nil && share.MlkemEcdhe != nil {
				ephemeral = share.MlkemEcdhe
			}
		}
		if ephemeral == nil {
			return nil, errors.New("streamconn: selected ClientHello fingerprint has no supported key share")
		}
		shared, err := ephemeral.ECDH(publicKey)
		if err != nil {
			return nil, fmt.Errorf("streamconn: REALITY key agreement: %w", err)
		}
		authKey, err = hkdf.Key(sha256.New, shared, hello.Random[:20], "REALITY", 32)
		if err != nil {
			return nil, fmt.Errorf("streamconn: REALITY key derivation: %w", err)
		}
		hello.SessionId = make([]byte, 32)
		copy(hello.Raw[39:], hello.SessionId) // zero session ID in the authenticated transcript
		hello.SessionId[0], hello.SessionId[1], hello.SessionId[2] = 1, 0, 0
		binary.BigEndian.PutUint32(hello.SessionId[4:8], uint32(time.Now().Unix()))
		copy(hello.SessionId[8:16], shortID[:])
		block, err := aes.NewCipher(authKey)
		if err != nil {
			return nil, err
		}
		aead, err := cipher.NewGCM(block)
		if err != nil {
			return nil, err
		}
		// XTLS REALITY encrypts the 16-byte version/time/short-ID payload into
		// the 32-byte session ID and authenticates the ClientHello with a zeroed
		// session ID as associated data.
		aead.Seal(hello.SessionId[:0], hello.Random[20:], hello.SessionId[:16], hello.Raw)
		copy(hello.Raw[39:], hello.SessionId)
		if err := uconn.HandshakeContext(ctx); err != nil {
			return nil, fmt.Errorf("streamconn: REALITY handshake: %w", err)
		}
		if !verified {
			return nil, errors.New("streamconn: REALITY peer authentication failed")
		}
		ok = true
		return uconn, nil
	}
}

// RealityServerConn authenticates a REALITY client. Invalid/non-REALITY
// ClientHellos are handled by the configured target fallback in the library.
func RealityServerConn(ctx context.Context, conn net.Conn, cfg RealityServerConfig) (net.Conn, error) {
	if err := validateRealityServer(cfg); err != nil {
		return nil, err
	}
	privateBytes, err := decodeFixedBase64(cfg.PrivateKey, 32)
	if err != nil {
		return nil, fmt.Errorf("streamconn: REALITY private key: %w", err)
	}
	privateKey, err := ecdh.X25519().NewPrivateKey(privateBytes)
	if err != nil {
		return nil, fmt.Errorf("streamconn: REALITY private key: %w", err)
	}
	shortID, err := decodeShortID(cfg.ShortID)
	if err != nil {
		return nil, err
	}
	shortIDs := make(map[[8]byte]bool)
	shortIDs[shortID] = true
	rc := &reality.Config{
		Type: "tcp", Dest: cfg.Target, Show: cfg.Show,
		ServerNames: map[string]bool{cfg.ServerName: true},
		PrivateKey:  privateKey, ShortIds: shortIDs,
		NextProtos: nil, SessionTicketsDisabled: true,
		DynamicRecordSizingDisabled: true,
	}
	var dialer net.Dialer
	rc.DialContext = dialer.DialContext
	reality.DetectPostHandshakeRecordsLens(rc)
	return reality.Server(ctx, conn, rc)
}

func validateRealityClient(cfg RealityClientConfig) error {
	if strings.TrimSpace(cfg.ServerName) == "" || strings.ContainsAny(cfg.ServerName, " \t\r\n") {
		return errors.New("streamconn: REALITY server name is required")
	}
	if _, err := decodeFixedBase64(cfg.PublicKey, 32); err != nil {
		return fmt.Errorf("streamconn: invalid REALITY public key: %w", err)
	}
	_, err := decodeShortID(cfg.ShortID)
	return err
}

func validateRealityServer(cfg RealityServerConfig) error {
	if strings.TrimSpace(cfg.ServerName) == "" || strings.ContainsAny(cfg.ServerName, " \t\r\n") {
		return errors.New("streamconn: REALITY server name is required")
	}
	if _, _, err := net.SplitHostPort(cfg.Target); err != nil {
		return fmt.Errorf("streamconn: REALITY target must be host:port: %w", err)
	}
	if _, err := decodeFixedBase64(cfg.PrivateKey, 32); err != nil {
		return fmt.Errorf("streamconn: invalid REALITY private key: %w", err)
	}
	_, err := decodeShortID(cfg.ShortID)
	return err
}

func ValidateRealityServer(cfg RealityServerConfig) error { return validateRealityServer(cfg) }

func decodeFixedBase64(s string, n int) ([]byte, error) {
	for _, enc := range []*base64.Encoding{base64.RawURLEncoding, base64.URLEncoding, base64.RawStdEncoding, base64.StdEncoding} {
		b, err := enc.DecodeString(strings.TrimSpace(s))
		if err == nil && len(b) == n {
			return b, nil
		}
	}
	return nil, fmt.Errorf("expected %d-byte base64 value", n)
}

func decodeShortID(s string) ([8]byte, error) {
	var out [8]byte
	b, err := hex.DecodeString(strings.TrimSpace(s))
	if err != nil || len(b) != len(out) {
		return out, errors.New("streamconn: REALITY short ID must be exactly 16 hex digits")
	}
	copy(out[:], b)
	return out, nil
}
