#!/usr/bin/env python3
"""Create or validate a DNS-only Cloudflare A record for Tsubasa QUIC."""

import json
import os
import re
import sys
import urllib.error
import urllib.parse
import urllib.request

API = "https://api.cloudflare.com/client/v4"


def request(token: str, method: str, path: str, payload=None):
    body = None if payload is None else json.dumps(payload).encode()
    req = urllib.request.Request(
        API + path,
        data=body,
        method=method,
        headers={
            "Authorization": f"Bearer {token}",
            "Content-Type": "application/json",
            "User-Agent": "tsubasa-deploy",
        },
    )
    try:
        with urllib.request.urlopen(req, timeout=20) as response:
            result = json.load(response)
    except urllib.error.HTTPError as exc:
        detail = exc.read(2048).decode("utf-8", "replace")
        raise RuntimeError(f"Cloudflare API HTTP {exc.code}: {detail}") from exc
    if not result.get("success"):
        errors = "; ".join(item.get("message", "unknown error") for item in result.get("errors", []))
        raise RuntimeError(f"Cloudflare API rejected request: {errors or 'unknown error'}")
    return result.get("result", [])


def main():
    if len(sys.argv) != 4:
        raise RuntimeError("usage: cloudflare_dns.py ZONE FQDN IPV4")
    zone, name, address = (item.strip().rstrip(".").lower() for item in sys.argv[1:])
    token = os.environ.get("CF_DNS_API_TOKEN", "")
    if not token:
        raise RuntimeError("CF_DNS_API_TOKEN is required")
    if not re.fullmatch(r"[a-z0-9.-]+", zone) or not re.fullmatch(r"[a-z0-9.-]+", name):
        raise RuntimeError("zone and domain must be DNS names")
    if name != zone and not name.endswith("." + zone):
        raise RuntimeError(f"domain {name} is outside Cloudflare zone {zone}")
    parts = address.split(".")
    if len(parts) != 4 or any(not p.isdigit() or int(p) > 255 for p in parts):
        raise RuntimeError(f"server address is not an IPv4 address: {address}")

    zones = request(token, "GET", "/zones?" + urllib.parse.urlencode({"name": zone, "status": "active", "per_page": 50}))
    zones = [item for item in zones if item.get("name", "").lower() == zone]
    if len(zones) != 1:
        raise RuntimeError(f"expected one active Cloudflare zone named {zone}; found {len(zones)}")
    zone_id = zones[0]["id"]
    query = urllib.parse.urlencode({"type": "A", "name": name, "per_page": 100})
    records = request(token, "GET", f"/zones/{zone_id}/dns_records?{query}")
    if not records:
        request(token, "POST", f"/zones/{zone_id}/dns_records", {"type": "A", "name": name, "content": address, "ttl": 1, "proxied": False})
        print(f"Created DNS-only A record {name} -> {address}")
        return
    for record in records:
        if record.get("content") != address:
            raise RuntimeError(
                f"{name} already has A record {record.get('content')}; refusing to overwrite existing DNS"
            )
    for record in records:
        if record.get("proxied"):
            request(token, "PATCH", f"/zones/{zone_id}/dns_records/{record['id']}", {"proxied": False})
    print(f"Verified DNS-only A record {name} -> {address}")


if __name__ == "__main__":
    try:
        main()
    except Exception as exc:
        print(f"Cloudflare DNS: {exc}", file=sys.stderr)
        sys.exit(1)
