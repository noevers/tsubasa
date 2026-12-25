// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Command udpcheck confirms that UDP datagrams make a round trip between two
// hosts. A successful send alone cannot establish that a port is reachable.
package main

import (
	"crypto/rand"
	"encoding/hex"
	"flag"
	"fmt"
	"net"
	"os"
	"strings"
	"time"
)

func main() {
	mode := flag.String("mode", "", "server | client")
	listen := flag.String("listen", ":39399", "server: UDP listen address")
	target := flag.String("target", "", "client: server host:port")
	timeout := flag.Duration("timeout", 3*time.Second, "client: wait for reply")
	flag.Parse()

	switch *mode {
	case "server":
		if err := serve(*listen); err != nil {
			fail(err)
		}
	case "client":
		if *target == "" {
			fail(fmt.Errorf("-target is required"))
		}
		if err := probe(*target, *timeout); err != nil {
			fail(err)
		}
	default:
		fmt.Fprintln(os.Stderr, "usage: udpcheck -mode server [-listen :39399] | -mode client -target host:39399")
		os.Exit(2)
	}
}

func serve(addr string) error {
	pc, err := net.ListenPacket("udp", addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", addr, err)
	}
	defer pc.Close()
	fmt.Printf("UDP 回显服务已监听 %s；保持此窗口运行\n", pc.LocalAddr())
	buf := make([]byte, 2048)
	for {
		n, peer, err := pc.ReadFrom(buf)
		if err != nil {
			return err
		}
		if strings.HasPrefix(string(buf[:n]), "UDPCHK:") {
			if _, err := pc.WriteTo(buf[:n], peer); err != nil {
				fmt.Fprintf(os.Stderr, "回复 %v 失败: %v\n", peer, err)
				continue
			}
			fmt.Printf("已回复 %v\n", peer)
		}
	}
}

func probe(target string, timeout time.Duration) error {
	addr, err := net.ResolveUDPAddr("udp", target)
	if err != nil {
		return err
	}
	conn, err := net.DialUDP("udp", nil, addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return err
	}
	msg := []byte("UDPCHK:" + hex.EncodeToString(token[:]))
	if _, err := conn.Write(msg); err != nil {
		return fmt.Errorf("发送失败: %w", err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(timeout)); err != nil {
		return err
	}
	buf := make([]byte, 2048)
	n, err := conn.Read(buf)
	if err != nil {
		return fmt.Errorf("没有收到 UDP 回包（%s，等待 %s）。可能是端口未监听、防火墙/安全组拦截或网络丢包；仅发送成功不代表 UDP 可达", target, timeout)
	}
	if string(buf[:n]) != string(msg) {
		return fmt.Errorf("收到内容不匹配的 UDP 回包")
	}
	fmt.Printf("UDP 双向可达：%s ↔ %s（收到匹配回包）\n", conn.LocalAddr(), conn.RemoteAddr())
	return nil
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "UDP 检测失败:", err)
	os.Exit(1)
}
