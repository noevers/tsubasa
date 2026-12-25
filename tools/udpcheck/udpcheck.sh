#!/usr/bin/env bash
# Check whether this server can send UDP and receive the reply.
set -eu

python3 - <<'PY'
import secrets
import socket
import struct
import sys

host, port = "stun.l.google.com", 19302
cookie = 0x2112A442
transaction = secrets.token_bytes(12)
request = struct.pack("!HHI", 0x0001, 0, cookie) + transaction

try:
    info = socket.getaddrinfo(host, port, type=socket.SOCK_DGRAM)[0]
    family, socktype, proto, _, address = info
    with socket.socket(family, socktype, proto) as sock:
        sock.settimeout(5)
        sock.sendto(request, address)
        response, peer = sock.recvfrom(2048)
    if len(response) < 20:
        raise ValueError("回包太短")
    msg_type, _, got_cookie = struct.unpack("!HHI", response[:8])
    if msg_type != 0x0101 or got_cookie != cookie or response[8:20] != transaction:
        raise ValueError("收到的不是有效 STUN 回包")
    print(f"UDP 可用：已收到 {peer} 的有效 UDP 回包")
except Exception as exc:
    print(f"UDP 测试失败：{exc}")
    print("可能是服务器出站 UDP 被限制、回包被拦截或测试服务不可达。")
    sys.exit(1)
PY
