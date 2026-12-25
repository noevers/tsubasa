// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/AFK-in-RL/tsubasa/crypto"
	"github.com/AFK-in-RL/tsubasa/relay"
)

// probeTimeout bounds one probe: dialing, handshake and the reply. It is a
// little longer than relay.Probe's own budget so the timeout reported is
// Probe's and not an outer cancellation.
const probeTimeout = 8 * time.Second

type probeOptions struct {
	server     string
	password   string
	transport  string
	obfs       bool
	obfsPrefix string
	look       string
	lookName   string
	mtu        int
}

// runProbe dials a running server and completes a real handshake, with the
// configured obfuscation or look, then prints the round trip. It opens no TUN
// device and changes no route, so it can run in a container or without root to
// answer "is the service reachable and does it accept this password".
func runProbe(parent context.Context, opts probeOptions) error {
	if opts.server == "" {
		return errors.New("-server is required")
	}
	if opts.look != "" && opts.obfs {
		return errors.New("-look and -obfs are alternatives")
	}
	transport := "udp"
	switch opts.transport {
	case "", "udp":
	case "tcp":
		transport = "tcp"
	default:
		return fmt.Errorf("unsupported probe transport %q", opts.transport)
	}
	cfg := relay.Config{
		PSK: crypto.DerivePSK(opts.password), MaxWire: opts.mtu,
		Obfs: opts.obfs, ObfsPrefix: opts.obfsPrefix,
		Look: opts.look, LookName: opts.lookName,
	}
	ctx, cancel := context.WithTimeout(parent, probeTimeout)
	defer cancel()
	rtt, err := relay.Probe(ctx, opts.server, cfg, transport, nil)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stdout, "tsubasa-tun probe: handshake OK (%s) -> %s, round trip %v\n",
		transport, opts.server, rtt.Round(time.Microsecond))
	return nil
}
