$ErrorActionPreference = 'Stop'
$port = 39399

Write-Host ''
Write-Host '选择运行方式：'
Write-Host '  1. 本机启动 UDP 回显服务（用于另一台机器探测本机）'
Write-Host '  2. 探测远端 UDP 服务'
$choice = Read-Host '输入 1 或 2'

if ($choice -eq '1') {
    $udp = [System.Net.Sockets.UdpClient]::new($port)
    try {
        Write-Host "UDP 回显服务已监听本机 UDP/$port。请允许云安全组和系统防火墙入站 UDP/$port；按 Ctrl+C 停止。"
        while ($true) {
            $peer = [System.Net.IPEndPoint]::new([System.Net.IPAddress]::Any, 0)
            $bytes = $udp.Receive([ref]$peer)
            $text = [System.Text.Encoding]::UTF8.GetString($bytes)
            if ($text.StartsWith('UDPCHK:')) {
                [void]$udp.Send($bytes, $bytes.Length, $peer)
                Write-Host "已回复 $peer"
            }
        }
    } finally {
        $udp.Dispose()
    }
    exit 0
}

if ($choice -eq '2') {
    $hostName = Read-Host '输入远端服务器 IP 或域名'
    if ([string]::IsNullOrWhiteSpace($hostName)) {
        Write-Host '地址不能为空。' -ForegroundColor Red
        exit 2
    }
    try {
        $addresses = [System.Net.Dns]::GetHostAddresses($hostName)
        $address = $addresses | Where-Object {
            $_.AddressFamily -eq [System.Net.Sockets.AddressFamily]::InterNetwork -or
            $_.AddressFamily -eq [System.Net.Sockets.AddressFamily]::InterNetworkV6
        } | Select-Object -First 1
        if ($null -eq $address) { throw "无法解析到可用 IP：$hostName" }

        $udp = [System.Net.Sockets.UdpClient]::new($address.AddressFamily)
        try {
            $udp.Connect($address, $port)
            $token = [guid]::NewGuid().ToString('N')
            $message = [System.Text.Encoding]::UTF8.GetBytes("UDPCHK:$token")
            [void]$udp.Send($message, $message.Length)
            $udp.Client.ReceiveTimeout = 4000
            $peer = [System.Net.IPEndPoint]::new([System.Net.IPAddress]::Any, 0)
            $reply = $udp.Receive([ref]$peer)
            if ([System.Text.Encoding]::UTF8.GetString($reply) -cne "UDPCHK:$token") {
                throw '收到内容不匹配的 UDP 回包'
            }
            Write-Host "UDP 双向可达：$($udp.Client.LocalEndPoint) ↔ $($peer)" -ForegroundColor Green
        } finally {
            $udp.Dispose()
        }
    } catch {
        Write-Host "UDP 检测失败：$($_.Exception.Message)" -ForegroundColor Red
        Write-Host "未收到匹配回包。可能是端口未监听、防火墙/安全组拦截或网络丢包；仅发送成功不代表 UDP 可达。"
        exit 1
    }
    exit 0
}

Write-Host '请输入 1 或 2。' -ForegroundColor Yellow
exit 2
