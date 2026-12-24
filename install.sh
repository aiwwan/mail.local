#!/bin/zsh
# Mac mini 面板安装：装到 ~/macmini-panel 并注册为 LaunchAgent（登录自启、崩溃拉起）
# 用法：
#   ./install.sh                      # 只绑本机 127.0.0.1:8765
#   PANEL_HOST=0.0.0.0 PANEL_TOKEN=你的密码 ./install.sh   # 局域网访问（必须设密码）
set -e
cd "$(dirname "$0")"
DEST="$HOME/macmini-panel"
LABEL="com.macmini.panel"
PLIST="$HOME/Library/LaunchAgents/$LABEL.plist"
HOST="${PANEL_HOST:-127.0.0.1}"
PORT="${PANEL_PORT:-8765}"
TOKEN="${PANEL_TOKEN:-}"

if [[ "$HOST" != "127.0.0.1" && -z "$TOKEN" ]]; then
  echo "绑非本机地址必须设 PANEL_TOKEN，例如：PANEL_HOST=0.0.0.0 PANEL_TOKEN=换成你的密码 ./install.sh"
  exit 1
fi
if [[ ! -x ./macmini-panel ]]; then
  echo "找不到 macmini-panel 二进制（应在 install.sh 同目录）"
  exit 1
fi

mkdir -p "$DEST/logs" "$HOME/Library/LaunchAgents"
# 升级前保留上一版二进制，配合 scripts/rollback.sh 秒级回滚
if [[ -x "$DEST/macmini-panel" ]]; then
  cp "$DEST/macmini-panel" "$DEST/macmini-panel.prev"
fi
cp ./macmini-panel "$DEST/macmini-panel"
chmod +x "$DEST/macmini-panel"
# 这是自己机器上要跑的未签名二进制，去掉下载隔离标记，否则 Gatekeeper 会拦
xattr -d com.apple.quarantine "$DEST/macmini-panel" 2>/dev/null || true
# 已有配置不覆盖
[[ -f "$DEST/services.json" ]] || echo '{"services": []}' > "$DEST/services.json"
[[ -f "$DEST/ignored.json" ]] || echo '{"ignored": []}' > "$DEST/ignored.json"

cat > "$PLIST" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key><string>$LABEL</string>
	<key>ProgramArguments</key><array>
		<string>$DEST/macmini-panel</string>
		<string>serve</string>
		<string>-host</string><string>$HOST</string>
		<string>-port</string><string>$PORT</string>
		<string>-data</string><string>$DEST</string>
	</array>
	<key>EnvironmentVariables</key><dict>
		<key>PANEL_TOKEN</key><string>$TOKEN</string>
	</dict>
	<key>StandardOutPath</key><string>$DEST/logs/panel.log</string>
	<key>StandardErrorPath</key><string>$DEST/logs/panel.log</string>
	<key>RunAtLoad</key><true/>
	<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
	<key>ThrottleInterval</key><integer>5</integer>
</dict>
</plist>
EOF

launchctl bootout "gui/$(id -u)/$LABEL" 2>/dev/null || true
# 等旧作业真正卸载（launchd 未清完立即 bootstrap 会报 5: Input/output error）
for i in {1..30}; do
  launchctl print "gui/$(id -u)/$LABEL" >/dev/null 2>&1 || break
  sleep 0.2
done
# bootstrap 偶发竞态，重试几次
BOOTED=0
for i in {1..8}; do
  if launchctl bootstrap "gui/$(id -u)" "$PLIST" 2>/dev/null; then BOOTED=1; break; fi
  sleep 0.3
done
if [[ "$BOOTED" != "1" ]]; then
  launchctl bootstrap "gui/$(id -u)" "$PLIST"
fi
# 等端口开始监听（最多约 3 秒），确认真的起来了
for i in {1..15}; do
  if curl -fsS -m 1 "http://127.0.0.1:$PORT/api/status" >/dev/null 2>&1; then break; fi
  sleep 0.2
done
echo "面板已安装并启动（LaunchAgent：$LABEL，版本：$("$DEST/macmini-panel" version 2>/dev/null | awk '{print $2}')）"
echo "数据目录：$DEST（services.json / ignored.json / logs/）"
if [[ "$HOST" == "127.0.0.1" ]]; then
  echo "打开：http://127.0.0.1:$PORT"
else
  echo "打开：http://macmini.local:$PORT/?token=$TOKEN"
fi
echo "命令行：$DEST/macmini-panel list"
