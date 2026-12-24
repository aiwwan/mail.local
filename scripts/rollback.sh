#!/bin/bash
# 回滚到上一版二进制（install.sh 每次安装前会把旧版保留为 macmini-panel.prev），并重启面板。
set -euo pipefail
DEST="$HOME/macmini-panel"
LABEL="com.macmini.panel"
PLIST="$HOME/Library/LaunchAgents/$LABEL.plist"
PORT="${PANEL_PORT:-8765}"
BIN="$DEST/macmini-panel"
PREV="$DEST/macmini-panel.prev"

if [[ ! -x "$PREV" ]]; then
  echo "找不到上一版二进制：$PREV（尚未升级过或已被清理）" >&2
  exit 1
fi
[[ -f "$PLIST" ]] || { echo "找不到 LaunchAgent：$PLIST" >&2; exit 1; }

# 出问题的当前版本留一份，方便再换回来
[[ -x "$BIN" ]] && cp "$BIN" "$DEST/macmini-panel.failed"
cp "$PREV" "$BIN"
chmod +x "$BIN"
xattr -d com.apple.quarantine "$BIN" 2>/dev/null || true

launchctl bootout "gui/$(id -u)/$LABEL" 2>/dev/null || true
for i in {1..30}; do
  launchctl print "gui/$(id -u)/$LABEL" >/dev/null 2>&1 || break
  sleep 0.2
done
BOOTED=0
for i in {1..8}; do
  if launchctl bootstrap "gui/$(id -u)" "$PLIST" 2>/dev/null; then BOOTED=1; break; fi
  sleep 0.3
done
[[ "$BOOTED" == "1" ]] || launchctl bootstrap "gui/$(id -u)" "$PLIST"

for i in {1..15}; do
  curl -fsS -m 1 "http://127.0.0.1:$PORT/api/status" >/dev/null 2>&1 && break
  sleep 0.2
done
echo "已回滚到：$("$BIN" version)"
