# 端到端实测脚本（需真机与无头 Chrome）

这些脚本来自 v1.7.x 实测，直接操作本机 127.0.0.1:8765 的面板与真实服务，**仅在 Mac mini 生产环境手工运行**，
不进入 `make check`（单测用 fake runner，不碰真实 launchd）。

- `projects-buttons.mjs`：5 个项目的重启/停止/启动/日志/自启/崩溃拉起按钮点击与状态校验（Chrome 调试端口 9335）。
- `offline-recovery.mjs`：`main.local` 页面停掉 manga-caddy 后的断连提示、日志失败提示与自动重连（端口 9336）。
- `projects_buttons.py`：早期 Python + Chrome 版本，语义同上。

启动带调试端口的 Chrome 示例：

```bash
"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" --headless=new \
  --remote-debugging-port=9335 --user-data-dir=/tmp/chrome-panel --no-first-run about:blank &
node tests/e2e/projects-buttons.mjs
```

运行前确认面板 v1.8+ 在 8765 端口、5 个项目初始运行中；脚本结束会还原初始开关状态。
