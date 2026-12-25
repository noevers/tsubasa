# UDP 检测工具

这里放独立的 UDP 连通性检测工具，用来回答“这台机器能不能收发 UDP”。
一键部署脚本 `deploy/docker/deploy.sh` 已经内置了同样的检测（出站 STUN、
外部节点入站回显、部署后真实握手），一般部署不需要单独运行这些工具；
它们适合排查、手工验证或测试非 TSUBASA 的 UDP 服务。

| 文件 | 用途 |
| --- | --- |
| `udpcheck.sh` | Linux：向公共 STUN 服务发一个 UDP 请求，要求收到有效回包，判断本机出站 UDP 是否被限制。只依赖 Python 3，不改系统设置。 |
| `main.go` | 通用 UDP 往返工具：一台机器 `-mode server` 回显，另一台 `-mode client -target host:port` 探测。适合验证云安全组或防火墙是否放行指定 UDP 端口。 |
| `一键测试UDP.ps1` | Windows 版同样的回显/探测工具，交互式选择运行哪一种。 |

## 用法

Linux 出站检测：

```sh
chmod +x udpcheck.sh
./udpcheck.sh
```

两台机器验证指定端口（默认 39399）：

```sh
# 服务器：启动回显，放行 UDP/39399
go run ./tools/udpcheck -mode server -listen :39399

# 客户端：要求收到回包
go run ./tools/udpcheck -mode client -target SERVER_IP:39399
```

Windows：

```powershell
powershell -ExecutionPolicy Bypass -File .\一键测试UDP.ps1
```

显示“UDP 可用”或客户端收到回复，表示 UDP 数据报确实完成了往返。只发送
成功不能证明端口可达；失败可能是出站受限、回包被拦截、安全组或防火墙
未放行，或对端没有监听。

## 与一键部署的关系

`deploy/docker/deploy.sh` 默认在部署前后各做一次检测：

- 出站 STUN，判断服务商是否拦截 UDP；
- 启动容器前用临时回显 + `check-host.net` 外部节点探测入站 UDP；
- 启动后用 `tsubasa-tun -mode probe` 验证真实握手。

只有需要单独测试某个 UDP 端口、或者想在不部署的情况下确认网络时，才需要
这里的工具。`deploy.sh --no-udp-check` 可以跳过部署脚本里的检测。
