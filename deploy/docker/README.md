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

`--password` is optional. Without it, the script generates a random password on
the first run. If `server.env` already exists, its password is always retained;
the supplied password must match it. It then builds and starts the service,
waits for the container to remain running, and creates a ready-to-use client
file at `deploy/docker/generated/yamabiko.toml` with mode 600. The generated
file has the matching FEC, obfuscation, routing, and streams settings.

For a one-line deployment after cloning the repository:

```sh
git clone YOUR_TSUBASA_REPOSITORY
cd tsubasa
TSUBASA_PASSWORD='YOUR_LONG_RANDOM_PASSWORD' \
  bash deploy/docker/deploy.sh --server-address YOUR_SERVER_IP --copy-config
```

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
later develops loss. The TCP listener uses tsubasa's encrypted protocol; adding
TLS wrapping requires a certificate and key and is a separate deployment
choice.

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
