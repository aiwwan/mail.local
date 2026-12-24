#!/bin/zsh
# 卸载面板本体（不删 ~/macmini-panel 数据目录，也不卸载各服务的 LaunchAgent）
set -e
LABEL="com.macmini.panel"
launchctl bootout "gui/$(id -u)/$LABEL" 2>/dev/null || true
rm -f "$HOME/Library/LaunchAgents/$LABEL.plist"
echo "面板已停止并取消自启。数据还在 ~/macmini-panel，各服务自己的 LaunchAgent（com.macmini.panel.*）未动。"
echo "如需连服务托管一起清掉，逐个执行：launchctl bootout gui/\$(id -u)/com.macmini.panel.<服务名>，再删 ~/Library/LaunchAgents/com.macmini.panel.<服务名>.plist"
