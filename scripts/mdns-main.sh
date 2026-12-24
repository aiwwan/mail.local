#!/bin/bash
# 动态获取当前局域网 IP 并注册 main.local 的 mDNS A 记录（指向本机 80 端口的 Caddy -> 面板 127.0.0.1:8765）
# IP 变化时重启此服务即可刷新，或由面板「刷新 mDNS」处理

HOST="main.local"

# 依次尝试常见网卡，取第一个有 IPv4 的
IP=""
for iface in en0 en1 en2 bridge0; do
    candidate=$(ipconfig getifaddr "$iface" 2>/dev/null)
    if [ -n "$candidate" ]; then
        IP="$candidate"
        break
    fi
done

if [ -z "$IP" ]; then
    echo "[main-mdns] 未找到局域网 IP，退出" >&2
    exit 1
fi

echo "[main-mdns] 注册 $HOST -> $IP"
exec /usr/bin/dns-sd -P main _http._tcp local 80 "$HOST" "$IP"
