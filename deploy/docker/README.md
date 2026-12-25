# Run the tsubasa VPN exit with Docker Compose

This runs `tsubasa-tun` as an internet gateway for yamabiko clients. The
container uses Docker's ordinary bridge network, with its own network
namespace. Its TUN, forwarding switch and NAT rules stay in that namespace;
the host only publishes the UDP listener and performs Docker's normal bridge
NAT. Do not switch this example to host networking or `privileged` mode.

## Start

### One-command deployment

On a Linux server with Docker installed, run this from the repository root:

```sh
bash deploy/docker/deploy.sh \
  --server-address YOUR_SERVER_IP \
  --password 'YOUR_LONG_RANDOM_PASSWORD' \
  --copy-config
```

`--password` is optional. The deploy script uses Python 3 to write an escaped
`tsubasa://` share link. Without a password argument, it generates a random
secret on the first run. If `server.env` already exists, its password is always retained;
the supplied password must match it. It then builds and starts the service,
waits for the container to remain running, and creates a ready-to-use client
file at `deploy/docker/generated/yamabiko.toml` with mode 600. The generated
file has the matching FEC, obfuscation, routing, and streams settings. It also
creates `deploy/docker/generated/tsubasa.share-link`; paste that `tsubasa://...`
link into the yamabiko GUI to add this server as a node.

For a one-line deployment after cloning the repository:

```sh
git clone YOUR_TSUBASA_REPOSITORY
cd tsubasa
TSUBASA_PASSWORD='YOUR_LONG_RANDOM_PASSWORD' \
  bash deploy/docker/deploy.sh --server-address YOUR_SERVER_IP --copy-config
```

If the client network may block UDP, add `--tcp-fallback`. The server then
publishes both UDP and TCP on the port, and the generated `yamabiko.toml` uses
`transport = "auto"` to try UDP first and fall back to TCP. The TCP listener
remains plain TCP unless REALITY is configured.

```sh
bash deploy/docker/deploy.sh --server-address YOUR_SERVER_IP --tcp-fallback --copy-config
```

The share link generated for this mode uses TCP directly so it can be pasted
into the GUI without editing advanced settings.

### UDP reachability checks

The deploy script checks whether UDP actually works before and after it starts
the service. A cloud provider that blocks UDP, or a host firewall that drops
the port, otherwise looks like a client stuck in "handshake timeout":

1. **Outbound UDP from the server** — a STUN request to a public server must
   receive a reply. This fails when the provider blocks UDP egress.
2. **Inbound UDP to the server** — before Compose starts the container, the
   script binds the chosen UDP port with a temporary echo and asks
   `check-host.net` to probe it from three locations. A reply proves the
   cloud security group, host firewall and provider inbound rules pass that
   port. This step is skipped when the port is already in use, which is the
   normal case on a redeploy.
3. **Real Tsubasa handshake** — after the container is running, the script runs
   `tsubasa-tun -mode probe` inside the built image over UDP and, with
   `--tcp-fallback`, over TCP. This checks the deployed listener, password and
   obfuscation settings end to end. REALITY deployments skip the TCP probe
   because that listener needs client-side node parameters.

If a check reports that UDP is blocked, either allow the UDP port in the cloud
security group and host firewall, or redeploy with `--tcp-fallback` so clients
can fall back to TCP. Pass `--no-udp-check` to skip all three checks, or
`--udp-check` to force them back on.

The same handshake check is available by hand, for example to test a remote
server from your own machine:

```sh
TSUBASA_PASSWORD='YOUR_PASSWORD' tsubasa-tun \
  -mode probe -server SERVER_IP:15300 -obfs -obfs-prefix tls
```

`-mode probe` prints `handshake OK (udp) -> SERVER_IP:15300, round trip ...`
and exits non-zero on a wrong password, a blocked port or a missing reply. It
does not create a TUN device or open a tunnel, so it needs no administrator
rights; add `-transport tcp` to test the TCP listener.

To deploy a persistent REALITY stream listener, provide the public TLS site's
SNI and fallback address. `--reality` implies `--tcp-fallback`, generates an
X25519 key pair and short ID on first use, and saves all REALITY values in the
private `server.env` file so restarts keep the same client credentials:

```sh
bash deploy/docker/deploy.sh \
  --server-address YOUR_SERVER_IP \
  --reality \
  --reality-server-name www.example.com \
  --reality-target www.example.com:443
```

The script generates `deploy/docker/generated/yamabiko.toml` with a REALITY
node and `deploy/docker/generated/tsubasa.share-link` for the GUI. Keep both
private because they contain client credentials. Allow TCP and UDP on the
chosen port in the host and cloud firewalls. The fallback target must accept
TLS and match the configured SNI. REALITY uses the TCP stream listener; the
normal UDP listener stays available to ordinary nodes.

## Optional QUIC / HTTP/3 transport

The `quic` transport carries the authenticated Tsubasa session over HTTP/3
Extended CONNECT and HTTP Datagram frames on UDP. It needs a TLS certificate
and matching private key on the server. Use a certificate issued for a domain
that points to the server; the existing REALITY TCP configuration cannot be
reused for QUIC.

```sh
bash deploy/docker/deploy.sh \
  --server-address quic.example.com \
  --quic \
  --quic-server-name quic.example.com \
  --quic-cert /etc/letsencrypt/live/quic.example.com/fullchain.pem \
  --quic-key /etc/letsencrypt/live/quic.example.com/privkey.pem \
  --quic-port 443
```

The QUIC overlay publishes UDP 443 and mounts the certificate files read-only.
The script writes their paths and server name into the private `server.env`,
then generates a Yamabiko `nodes` entry with `transport=quic`. Import the
`tsubasa.share-link` into Yamabiko's TUN mode. QUIC nodes use normal TLS
certificate validation, and `sni` is the certificate name. The current
share-link format does not carry a custom trust root or certificate pin, so use
a certificate trusted by the client.

This is HTTP/3 CONNECT-UDP with Tsubasa-specific datagram payload framing; it is
not a general-purpose MASQUE UDP proxy. A successful QUIC/TLS connection alone
does not establish resistance to network identification or blocking. The
existing UDP listener remains available on its original port.

### Automatic certificate with Cloudflare DNS-01

If the domain is already hosted in your Cloudflare account, `deploy.sh` can
create a DNS-only A record and issue a Let's Encrypt certificate automatically.
Create a Cloudflare API token scoped to the target zone with `Zone:Read` and
`DNS:Edit`, then run:

```sh
CF_DNS_API_TOKEN='YOUR_SCOPED_TOKEN' \
  bash deploy/docker/deploy.sh \
    --quic-cloudflare \
    --quic-domain quic.example.com \
    --cloudflare-zone example.com \
    --acme-email admin@example.com \
    --copy-config
```

The script detects the server's public IPv4 address; use `--server-ip ADDRESS`
when detection is unavailable. It creates `quic.example.com` as DNS only because
Cloudflare's ordinary proxy does not forward this QUIC UDP service. The token
is stored in `deploy/docker/generated/cloudflare.ini` with mode 600; the
certificate account and files are stored under `deploy/docker/generated/letsencrypt/`.
Keep both directories private and out of source control.

For several servers, use the same zone and token on each server but give each
server its own QUIC subdomain and IP. You can omit `--quic-domain`; the script
then generates a random `quic-<10 hex chars>.zone` name and saves it in that
server's `server.env`, so later deploys keep the same name. Each generated
Yamabiko config/share link points to its own server.

The Compose overlay starts a Certbot renewal container that checks every 12
hours. Tsubasa reads the certificate files for each new QUIC TLS handshake, so
renewed files are picked up without restarting the service. Existing open QUIC
connections keep their current TLS session. Certificate issuance and Cloudflare
API operations require outbound internet access from the deployment host.

`--quic` does not enable TCP fallback. Allow UDP on the selected QUIC port in
both host and cloud firewalls. Docker must be able to read the certificate and
private key files on the host; the key is mounted read-only and should remain
private.

Using `TSUBASA_PASSWORD` avoids putting the password in the command history.

`--server-address` can be omitted when the server has outbound access to
`api.ipify.org`; the script then detects its public IPv4 address. To use a
domain name, pass that name instead. `--copy-config` uses `wl-copy`, `xclip`,
`xsel`, `pbcopy`, or `clip.exe` when one is available. A headless SSH server
cannot write to the Windows clipboard directly, so the script prints the file
path. Download that file to Windows and run:

```powershell
Get-Content .\yamabiko.toml -Raw | Set-Clipboard
```

Other useful commands:

```sh
bash deploy/docker/deploy.sh --help
bash deploy/docker/deploy.sh --show-config
bash deploy/docker/deploy.sh --copy-config
```

The generated configuration contains the server password. Treat it like a
private key and do not commit or paste it into a public channel.

From this directory:

```sh
cp server.env.example server.env
chmod 600 server.env
# Edit server.env and set a long, unique TSUBASA_PASSWORD.
docker compose up -d --build
docker compose logs -f
```

Open UDP port 15300 in the cloud firewall and any host firewall. Point the
yamabiko client's `exits` entry at the server's public address and port; use
the same password, and enable FEC and obfuscation on both ends. The example
also enables streams on the exit for yamabiko TCP traffic.

The published UDP port binds to `127.0.0.1` by default, for local testing. On
a server that should accept remote clients, set `TSUBASA_HOST_IP=0.0.0.0` when
running Compose (or replace the bind address with the server's specific public
interface address), then allow UDP 15300 in the host and cloud firewalls.

## Optional TCP fallback

For a network that blocks UDP, an optional plain TCP listener can share the same
TUN and port number:

```sh
docker compose -f compose.yaml -f compose.tcp-fallback.yaml up -d --build
```

Allow TCP 15300 in the host and cloud firewalls. The existing Windows endpoint
can then use `transport = "tcp"` to test the TCP path, or `transport = "auto"`
to try UDP first and fall back to TCP when the UDP handshake cannot establish.
`auto` does not switch away from a UDP session that is already established but
later develops loss. The TCP listener uses tsubasa's encrypted protocol. REALITY is an optional
TLS-shaped wrapper for the stream transport; clients still need matching
REALITY node fields in their share link. REALITY does not change the UDP
transport.

To stop or update, use `docker compose down` or `docker compose up -d --build`.
Compose sends SIGTERM and waits up to 30 seconds; tsubasa handles SIGTERM and
removes its TUN and gateway rules before exiting. A forced kill or host power
loss skips process cleanup, but destroying the container's network namespace
also removes its TUN and namespace-local firewall state.

## Permissions and scope

The service needs `/dev/net/tun` and `CAP_NET_ADMIN` to create/configure TUN,
enable forwarding and install its namespace-local NAT rules. The image includes
`iproute2` and `iptables`, which tsubasa invokes when `-gateway` is enabled.
The container runs as root with all other Linux capabilities dropped because
the current gateway setup writes the namespaced `ip_forward` sysctl and manages
network interfaces. It does not need `CAP_SYS_ADMIN`, host networking, or
`privileged` mode. Docker's bridge must allow outbound internet traffic; the
host firewall must allow the published UDP port and forwarding from the Docker
bridge.

The password is supplied as an environment variable from `server.env`. Keep
that file mode 600 and out of source control and backups shared with clients.
Environment variables can be read by host administrators and may be visible
through Docker inspection, so this is suitable for a self-managed host, not a
secret-isolation boundary against its operator.

## Performance and security

The bridge adds a network-namespace/bridge/conntrack/NAT path compared with a
process on the host. On a typical Linux host this is usually a small cost; the
tunnel's user-space packet handling, encryption and optional FEC also consume
CPU. Actual throughput and latency depend on the host, kernel, Docker firewall
backend and traffic, so measure on the intended server. Host networking can
reduce the bridge path but exposes host networking directly and is not needed
for this setup.

Encryption and authentication come from tsubasa's protocol and password, not
from Docker. Use a unique high-entropy password and keep `-obfs` enabled on both
ends. A single exit can see destination addresses and unencrypted application
traffic; it can observe DNS requests it resolves. The protocol's threat model
also documents traffic-correlation, DNS and IPv6 limitations in
`../../THREAT-MODEL.md`. This setup is for networks and uses where operating a
tunnel is lawful; check the rules that apply to your server and connection.
