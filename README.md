# Mac mini 本地服务器面板（Go 正式版 v1.8.3）

单二进制、零第三方依赖。面板只做控制面，每个服务由 macOS 自带的 **launchd** 托管：
开机（登录）自启、崩溃自动拉起都归系统管，面板自己崩了或升级重启，服务照常跑。

实测（Linux 构建，同代码）：二进制约 6 MB（macOS arm64），空闲 RSS 约 9.5 MB、CPU 约 0。

## 安装（Mac mini 上）

解压后在目录里执行：

```bash
./install.sh
# 打开 http://127.0.0.1:8765
```

安装脚本会把面板装到 `~/macmini-panel` 并注册 LaunchAgent（登录自启、崩溃拉起）。
重复执行 `install.sh` 就是升级，配置不覆盖。

局域网用手机/其他电脑访问（必须设密码）：

```bash
PANEL_HOST=0.0.0.0 PANEL_TOKEN=换成你的密码 ./install.sh
# 打开 http://macmini.local:8765/?token=换成你的密码
```

远程访问建议走 Tailscale，不要做公网端口映射。

不想安装、先试一下：`./macmini-panel serve`，打开 http://127.0.0.1:8765。
（未签名二进制若被 Gatekeeper 拦，右键打开一次，或
`xattr -d com.apple.quarantine ./macmini-panel`；install.sh 已自动处理安装目录那份。）

卸载：`./uninstall.sh`（只停面板本体，数据和各服务托管不动）。

## 功能

- **整机总览**：4 个圆形仪表盘——服务运行数（绿/橙/红）、系统负载 1 分钟（占 CPU 核数比例）、内存占用、数据盘占用；圆心显示主数值，外环按百分比填充并按阈值变色（负载 ≥70%/100% 核数、内存 ≥70%/85%、磁盘 ≥80%/90%）。
- **项目管理（统一对象视图）**：接入的网站（`.local` 域名）与脚本/服务都视为一个项目，
  每个项目一张卡片，`/api/status` 的 `projects` 字段统一给出状态、PID、CPU/内存、自启与崩溃拉起。
  卡片分三栏：
  - **左**：Apple 圆弧形（超椭圆）图标 + 名称 + 状态点/状态文字。图标底色由项目名哈希
    从 12 色 Apple 风格色板里固定取色（同名永不变化），图标文字取项目名首字母大写；
    点击图标弹出**详细设置** popover：网站显示类型、域名、目标、后端状态、mDNS 状态/注册 IP/
    系统解析/注册进程/`dns-sd` 命令，并提供打开网站、刷新 mDNS、重新注册、复制命令；
    服务显示端口、命令、目录、日志路径、说明，并提供编辑设置、复制命令、打开、删除。
  - **中**：`开机自启`、`崩溃拉起`两个开关 + `重启 / 停止 / 启动`、`日志`按钮。
    服务项目直接写该服务 LaunchAgent 的 plist；网站项目只作用于该域名的 mDNS agent
    （`launchctl disable/enable`；崩溃拉起改写 plist 的 `KeepAlive` 并重载，首次改写前备份 `.panel.bak`）。
  - **右**：PID + 承载进程说明 + CPU / 内存两个小圆形仪表盘（`viewBox 0 0 44 44`，按阈值变色）。
    承载进程：`main.local` → 面板自身；`manga.local` → 后端 `mangago`；静态站 → mDNS 注册进程；
    服务 → 该服务进程树。无进程时显示 `—` 并置灰。
  - 每个项目**各自独立启停**：网站卡片的启动/停止/重启只操作该域名的 mDNS 注册，
    不会停止后端服务；上游后端（如 `mangago`）是独立项目，在自己的卡片里控制。
- **已登记服务**：按分组显示状态、进程树 CPU/内存、端口监听、托管方式
  （launchd / 外部进程）；启动、停止、重启、看日志、编辑、删除；
  「开机自启」「崩溃自动拉起」两个开关直接写进该服务的 launchd 配置。
- **自动发现未登记进程**：扫描当前用户正在监听端口的 Web 进程、运行满 20 秒的
  脚本（.py/.js/.ts/.sh 等）与常驻解释器进程；一键**纳入管理**（自动生成登记写进
  `services.json`）或**忽略**（记入 `ignored.json`，可恢复）。已登记不重复出现，
  npm 套 node 这类套娃只显示最外层。
- **新增/编辑服务**：面板里填名称、分组、启动命令、工作目录、端口、地址、
  自启与崩溃拉起；保存即生成 `~/Library/LaunchAgents/com.macmini.panel.<服务名>.plist`。
- **已有 LaunchAgent 纳入管理**：自动扫描 `~/Library/LaunchAgents/*.plist`
  （排除面板自身 `com.macmini.panel*`），列出本机已有的 launchd 服务
  （如 `local.mangago`、`local.manga.caddy`、`local.blog.mdns`、`com.wxcli.*`），
  一键**纳入管理**：保留原 label、原 plist 路径、原日志路径和环境变量，只把登记写进
  `services.json`；之后面板的启动/停止/重启/编辑/日志操作的就是同一份 plist。
  首次改写原 plist 前自动留备份 `<plist>.panel.bak`。
- **网站解析与 mDNS 管理**：解析 Caddy 配置（运行中的 `caddy run --config …`、
  LaunchAgent 引用的 Caddyfile、约定的 `~/WorkBuddy/gateway/Caddyfile`、
  以及 `PANEL_CADDYFILES` 环境变量，冒号分隔；支持 `import sites.d/*.caddy`）。
  已分配 `.local` 域名的站点，以及只有 mDNS 注册、尚未写进 Caddy 配置的域名，都会成为项目卡片；
  仅 IP 直连配置、未登记进程、未纳入的 LaunchAgent 放在下方折叠区，减少干扰。
  mDNS 状态（正常 / IP 漂移 / 已注册但解析异常 / 未注册）、注册进程、`dns-sd` 命令、
  刷新 / 重新注册 / 日志 / 复制命令都在图标详情中；由 LaunchAgent 托管的注册统一用
  `launchctl kickstart -k` 重启整个作业，避免重复记录；`main.local` 停止域名有二次确认，
  面板自身保持运行（本机 `http://127.0.0.1:8765` 可恢复）。
## 前端（apple-ui 三档改造）

界面按已安装的 `apple-ui` skill 三档口径重做，资源文件随二进制内嵌：

- `web/assets/apple.css` / `apple-dark.css` 原样来自 skill（`--ap-*` token + `.ap-*` 组件），
  由 Go 以 `/assets/apple.css`、`/assets/apple-dark.css` 提供；`web/index.html` 只写
  host 层样式与主题引导（仅引用 `--ap-*`，无 `!important`、无硬编码色值）；
  前端逻辑在 `web/app.js`（`go:embed` 进二进制，由 `/assets/app.js` 提供，`node --check` 入质量门）。
- 数值只取 token 口径：11 档字号（34/28/22/20/17/16/15/13/12/11）、8pt 栅格间距
  （4/8/12/16/20/24/32/40/48/64/96）、圆角阶梯、时长 100/160/200/260/320/400ms、
  主缓动 `cubic-bezier(0.32,0.72,0,1)`、按压 `scale(.97)`、触控目标 44px。
- 主题：`html[data-theme]` 跟随系统（也读取 `localStorage['ap-theme']`），浅/深两套。
- 交互（三档）：
  - **底部 sheet**：新增/编辑服务改用 `.ap-sheet`，支持把手/头部拖拽（8px 容差才捕获、
    位移 > 40px 或速度 > 0.5px/ms 关闭、`pointercancel` 回弹、body 滚动锁与还原、Esc 关闭）。
  - **项目卡片**：左（超椭圆图标 + 名称 + 状态）/ 中（开关与操作按钮）/ 右（PID + CPU/内存小圆环仪表盘）；
    窄屏（≤720px）变为上行「左 + 右」、下行操作区，44px 触控高度，无横向溢出。
  - **popover**：项目图标打开的详细设置改用 `position: fixed` 气泡，按 `offsetWidth/offsetHeight`
    定位（不受入场缩放影响）、下方放不下自动翻到上方、8px 视口安全边、`transform-origin`
    指向触发边，内容超高时内部滚动，外部 `pointerdown` / Esc / 滚动 / resize 关闭并归还焦点。
  - **stagger 入场**：首屏卡片按 40ms 错位、累计封顶 400ms 淡入上移；后续 3 秒轮询重渲染不再动画。
  - **断连反馈**：经 `.local` 域名访问时，若入口服务（如 `manga-caddy`，80 端口）被停，面板后端不可达。
    页面顶部出现粘性提示条说明原因并给「改用 127.0.0.1:8765」入口（已在本机访问时是「刷新重试」），
    总览与卡片置灰、每 2.5s 自动重试，后端恢复后提示条自动消失；日志按钮请求失败会 toast 并在日志区说明原因，
    不再静默无反应。停止 80 端口服务前会确认「所有经它转发的网站都会无法访问」。
  - 其余：折叠区 44px 行、iOS 开关（原生 checkbox）、Toast 单条 2s 自动消失。
- **总览仪表盘**：`gaugeCard()` 生成 `viewBox 0 0 120 120` 的 SVG 圆环（`r=54`、`pathLength=100`、`stroke-width=9`、圆头端点），轨道 `--ap-fill-tertiary`，弧色用 `--ap-color-blue/green/orange/red/teal/gray`；首屏用双 rAF 触发 400ms `--ap-ease-out` 填充动画（后续轮询不重放、reduced-motion 直接落位）；`role="img"` + `aria-label` 给出完整读数。
- 后端 `/api/status` 的 `system` 新增 `disk_total_gb`（`diskTotalBytes`，Darwin/Linux 由 `Statfs` 的 `Blocks × Bsize` 计算）。
- 无控制台错误、主要文字对比度 ≥ 4.5:1（`prefers-reduced-motion` / `-transparency` 已适配）。

启停语义：

- 启动 = 写 plist + 重载 launchd；停止 = `launchctl bootout`（停进程并卸载）；开机自启开着的话，下次登录还会再起，想彻底停就把「开机自启」也关掉。半路接管的外部进程停止时只停它和子进程。
- launchd 不会自动重读磁盘上的 plist：编辑已运行的服务、切换「崩溃自动拉起」、点重启时，面板会自动 `bootout` + `bootstrap` 重新加载并重启进程，配置立即生效。
- 命令带管道/`&&` 等 shell 语法时自动用 `/bin/zsh -lc` 包一层；普通命令直接 exec，
  进程身份干净。launchd 环境 PATH 已补 Homebrew 路径，`env` 字段可加环境变量。

## 给 AI agent / 脚本的接口

命令行（走本地 API，面板需在运行）：

```bash
~/macmini-panel/macmini-panel list          # 服务清单与状态
~/macmini-panel/macmini-panel discovered    # 未登记候选
~/macmini-panel/macmini-panel sites            # 站点 + mDNS 状态
~/macmini-panel/macmini-panel mdns [host]     # 刷新全部或指定 .local 域名的 mDNS
~/macmini-panel/macmini-panel mdns [host] --force  # 强制重新注册（重启 dns-sd / LaunchAgent）
~/macmini-panel/macmini-panel agents        # 未纳入面板的已有 LaunchAgent
~/macmini-panel/macmini-panel import <label>  # 把已有 LaunchAgent 纳入管理
~/macmini-panel/macmini-panel start|stop|restart <服务名>
~/macmini-panel/macmini-panel status        # 全量 JSON
```

HTTP API（设了 token 时带 `X-Token` 头）：`GET /api/status`、`GET /api/log?name=…`、
`POST /api/action {name,action}`、`/api/adopt {pid}`、`/api/ignore {pid}`、
`/api/service {service}`、`/api/service/delete {name}`、
`/api/service/toggle {name,field,value}`、`/api/import {label}`、
`/api/mdns/refresh {host, force}`（host 省略=全部，force=true 强制重新注册）、
`GET /api/mdns/log?host=…`（查看该域名的 mDNS 日志与来源路径）、
`POST /api/site/action {host, action}`（start / stop / restart 站点：只操作域名 mDNS，不联动后端）、
`POST /api/site/toggle {host, value}`（站点开机自启，只作用于该域名 mDNS agent）、
`POST /api/site/keepalive {host, value}`（站点崩溃拉起，改写该域名 mDNS agent plist 的 KeepAlive）。
`GET /api/status` 的 `projects` 数组是统一项目视图（网站 + 服务），字段含
`id/kind/name/tone/status/running/pid/process/cpu/mem_mb/autostart/keep_alive/can_autostart/can_keep_alive`。

## 配置文件

数据目录 `~/macmini-panel/`：`services.json`（登记表，可手改，刷新即生效）、
`ignored.json`、`sites.json`（域名到 mDNS LaunchAgent 的映射与无 agent 域名的自启/崩溃拉起标记）、
`logs/`（含面板补注册 mDNS 时的 `mdns.log`）。字段示例见 `services.example.json`。
三个配置文件写入统一走同一把写锁 + 临时文件原子 rename，并带 `schema_version` 字段
（旧文件无该字段时按 v1 兼容读取）。
`/api/status` 的 `sites[]` 现在额外带 `service`（上游后端服务名）、`backend_self`（上游是面板自身）、
`agent`（该域名的 mDNS LaunchAgent）、`autostart`（域名 + 后端综合自启状态）。

可选字段：`label`（自定义 launchd Label，纳入已有 LaunchAgent 时保留原 label）、
`log_path`（自定义日志路径）、`source`（来源标记，如 `launchagent`）。

mDNS 刷新逻辑：当前局域网 IP 取非回环私有 IPv4（优先 `en0..en3`）；
已注册且 IP 一致的域名跳过（`force` 时也重新注册）；若 `dns-sd` 由 LaunchAgent 托管，
用 `launchctl kickstart -k` 重启该 agent 并等待新进程以当前 IP 重新注册；否则结束旧进程后
由面板拉起新的 `dns-sd -P <名> _http._tcp local 80 <host> <ip>`。

## 边界（v1.6）

- 只管当前登录用户的进程；root 权限的服务发现/停止不了。
- 自启是「登录后自启」（LaunchAgent）；开机未登录就要跑需改 LaunchDaemon，后续版本再说。
- 定时任务（几点跑一次就退出）还没做，下一版加。
- 日志只追加不轮转，长期大日志的服务注意磁盘；看日志只读末尾 64KB，不会整文件读入。
- 历史曲线只在内存里（最近约 6 分钟），不落盘。
- 站点停止只停「后端 + mDNS 域名」，Caddy 进程始终保持运行；域名仍可用 IP + Host 头绕过。
- 未注册的 `.local` 域名在状态接口里跳过系统解析（避免 `dscacheutil` 5 秒 mDNS 超时拖慢刷新）。
- 站点解析是轻量文本解析（覆盖 `http://host { … }`、`root`、`file_server`、`reverse_proxy`、顶层 `import`）；
  `caddy adapt` 生成的复杂配置（多 matcher、handle 路由分支）可能识别不到上游。
- mDNS 只管理 `_http._tcp` 80 端口的 `dns-sd -P` 记录（与现有脚本一致），不做 HTTPS/TXT 记录。

## 工程化：质量门、发布与回滚（v1.8）

不再手工 `go build` + 拷贝二进制，统一用 `Makefile`：

```bash
make check     # gofmt 检查 + go vet + node --check web/app.js + go test -race -cover（约 7s）
make build     # 版本号由 git tag 经 -ldflags "-X main.version=..." 注入（不再是源码常量）
make release   # check + 版本一致性校验（干净工作区 + HEAD 有 tag）+ install.sh + smoke
make smoke     # 只读冒烟：/api/status 字段与 5 个项目契约、首页/静态资源可用
make rollback  # 秒级回滚到 ~/macmini-panel/macmini-panel.prev（install.sh 升级前自动保留）
```

- **版本单一来源**：`main.version` 默认 `dev`，构建时取 `git describe --tags`，`/api/status`、
  CLI `version`、启动日志读到的是同一个值；`make release` 会拒绝版本与 tag 不一致的构建。
- **可测试的系统边界**：`exec.go` 的 `commandRunner` 收口 launchctl/plutil/dns-sd 等控制命令，
  生产实现就是薄薄一层 `os/exec`，测试注入 `fakeRunner`（临时 `HOME`、状态机模拟 launchd），
  `control_test.go` 覆盖服务启停/重启/重载、域名启停/重启、开机自启、崩溃拉起与 `.panel.bak` 备份，
  全程不触碰真实 launchd；进程快照同样可注入（`snapFn`，测试默认空快照，看不到也不会影响真实进程），
  `snapshot_test.go` 用合成快照覆盖进程树统计、站点/mDNS 组合、自动发现与纳入 LaunchAgent；
  `handlers_test.go` 覆盖路由/鉴权/契约和关键写接口（含 409 能力拒绝），
  `store_test.go` 覆盖 `schema_version`、旧格式兼容与并发写。
- **覆盖率**：从 23.4%（控制面函数几乎全 0%）提升到约 65%，`handler`/`startService`/`stopService`/
  `reloadIfLoaded`/`siteAction`/`setSiteAutostart`/`setSiteKeepAlive` 等均已覆盖。
- **端到端脚本入库**：原先散落在 `/tmp` 的无头 Chrome 实测脚本收进 `tests/e2e/`（见其 README），
  只在生产环境手工跑；`make check` 不依赖浏览器与真实服务。
- **恢复**：git 基线（首次提交 tag `v1.7.2`、本版 `v1.8.0`）负责源码级回滚；
  `macmini-panel.prev` + `make rollback` 负责已安装二进制回滚。

手动等价命令（无 make 时）：

```bash
go build -trimpath -ldflags "-X main.version=$(git describe --tags --always --dirty)" -o macmini-panel .
go test -race -cover ./...
```
