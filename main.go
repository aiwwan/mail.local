// Mac mini 本地服务器面板 —— Go 正式版 v1
//
// 单二进制、零第三方依赖。macOS 上由 launchd 托管每个服务（开机自启/崩溃拉起），
// 面板只做控制面：状态、资源、启停、日志、自动发现未登记进程、给 agent 的 API/CLI。
// 非 macOS 平台退化为面板直接拉起进程（便于开发测试）。
package main

import (
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed web/index.html
var indexHTML []byte

//go:embed web/assets/apple.css
var appleCSS []byte

//go:embed web/assets/apple-dark.css
var appleDarkCSS []byte

const version = "1.7.2"

// ---------- 配置 ----------

type Service struct {
	Name      string            `json:"name"`
	Group     string            `json:"group"`
	Desc      string            `json:"desc,omitempty"`
	Command   string            `json:"command"`
	Cwd       string            `json:"cwd,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	Port      int               `json:"port,omitempty"`
	URL       string            `json:"url,omitempty"`
	Autostart bool              `json:"autostart"`
	KeepAlive bool              `json:"keep_alive"`
	Match     string            `json:"match,omitempty"`
	// 纳入已有 LaunchAgent 时保留原 label / 原日志路径（新建服务留空即可）
	Label   string `json:"label,omitempty"`
	LogPath string `json:"log_path,omitempty"`
	Source  string `json:"source,omitempty"`
}

type App struct {
	dataDir string
	host    string
	port    int
	token   string

	mu       sync.Mutex // 配置文件写锁
	procs    map[string]*exec.Cmd
	procMu   sync.Mutex
	discMu   sync.Mutex
	discAt   time.Time
	discKey  string
	discData []Discovered
	histMu   sync.Mutex
	history  []HistPoint
	lastHist time.Time

	agentMu   sync.Mutex // 已有 LaunchAgent 解析缓存
	agentAt   time.Time
	agentData []LaunchAgent
}

type HistPoint struct {
	T       int64   `json:"t"`
	Load1   float64 `json:"load1"`
	MemUsed float64 `json:"mem_used_gb"`
}

func (a *App) configPath() string  { return filepath.Join(a.dataDir, "services.json") }
func (a *App) ignoredPath() string { return filepath.Join(a.dataDir, "ignored.json") }
func (a *App) logDir() string      { return filepath.Join(a.dataDir, "logs") }
func (a *App) logPath(name string) string {
	return filepath.Join(a.logDir(), name+".log")
}

func (a *App) loadServices() []Service {
	b, err := os.ReadFile(a.configPath())
	if err != nil {
		return nil
	}
	var wrap struct {
		Services []Service `json:"services"`
	}
	if json.Unmarshal(b, &wrap) != nil {
		return nil
	}
	return wrap.Services
}

func (a *App) saveServices(svcs []Service) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if svcs == nil {
		svcs = []Service{}
	}
	b, _ := json.MarshalIndent(map[string]any{"services": svcs}, "", "  ")
	tmp := a.configPath() + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, a.configPath())
}

func (a *App) loadIgnored() []string {
	b, err := os.ReadFile(a.ignoredPath())
	if err != nil {
		return nil
	}
	var wrap struct {
		Ignored []string `json:"ignored"`
	}
	if json.Unmarshal(b, &wrap) != nil {
		return nil
	}
	return wrap.Ignored
}

func (a *App) saveIgnored(items []string) error {
	if items == nil {
		items = []string{}
	}
	b, _ := json.MarshalIndent(map[string]any{"ignored": items}, "", "  ")
	tmp := a.ignoredPath() + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, a.ignoredPath())
}

func findService(svcs []Service, name string) (Service, int, bool) {
	for i, s := range svcs {
		if s.Name == name {
			return s, i, true
		}
	}
	return Service{}, -1, false
}

// ---------- 进程快照（一次 ps 全量，后续都查表） ----------

type Proc struct {
	PID, PPID int
	User      string
	Etime     int // 秒
	CPU       float64
	RSSMB     float64
	Command   string
}

var psRe = regexp.MustCompile(`^\s*(\d+)\s+(\d+)\s+(\S+)\s+(\S+)\s+([\d.]+)\s+(\d+)\s+(.*)$`)

func processTable() []Proc {
	out, err := exec.Command("ps", "-axo", "pid=,ppid=,user=,etime=,%cpu=,rss=,command=").Output()
	if err != nil {
		return nil
	}
	var rows []Proc
	for _, line := range strings.Split(string(out), "\n") {
		m := psRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		pid, _ := strconv.Atoi(m[1])
		ppid, _ := strconv.Atoi(m[2])
		cpu, _ := strconv.ParseFloat(m[5], 64)
		rss, _ := strconv.ParseFloat(m[6], 64)
		rows = append(rows, Proc{PID: pid, PPID: ppid, User: m[3],
			Etime: parseEtime(m[4]), CPU: cpu, RSSMB: rss / 1024, Command: strings.TrimSpace(m[7])})
	}
	return rows
}

func parseEtime(s string) int {
	days := 0
	if i := strings.Index(s, "-"); i >= 0 {
		days, _ = strconv.Atoi(s[:i])
		s = s[i+1:]
	}
	parts := strings.Split(s, ":")
	nums := make([]int, 0, 3)
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return 0
		}
		nums = append(nums, n)
	}
	for len(nums) < 3 {
		nums = append([]int{0}, nums...)
	}
	return days*86400 + nums[0]*3600 + nums[1]*60 + nums[2]
}

type snapshot struct {
	procs []Proc
	byPID map[int]Proc
	kids  map[int][]int
	ports map[int][]int // pid -> 监听端口
}

func takeSnapshot() *snapshot {
	procs := processTable()
	s := &snapshot{procs: procs, byPID: map[int]Proc{}, kids: map[int][]int{}, ports: listeningPorts()}
	for _, p := range procs {
		s.byPID[p.PID] = p
		s.kids[p.PPID] = append(s.kids[p.PPID], p.PID)
	}
	return s
}

func (s *snapshot) descendants(pid int) []int {
	var out []int
	stack := append([]int{}, s.kids[pid]...)
	for len(stack) > 0 {
		x := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		out = append(out, x)
		stack = append(stack, s.kids[x]...)
	}
	return out
}

// treeStats 进程树 CPU%/内存MB/进程数
func (s *snapshot) treeStats(pid int) (float64, float64, int) {
	pids := append([]int{pid}, s.descendants(pid)...)
	var cpu, mem float64
	n := 0
	for _, id := range pids {
		if p, ok := s.byPID[id]; ok {
			cpu += p.CPU
			mem += p.RSSMB
			n++
		}
	}
	return round1(cpu), round1(mem), n
}

func round1(f float64) float64 { return float64(int(f*10+0.5)) / 10 }

// treePorts 进程树（自身+后代）监听的端口，升序去重。
func treePorts(snap *snapshot, pid int) []int {
	seen := map[int]bool{}
	var ports []int
	for _, id := range append([]int{pid}, snap.descendants(pid)...) {
		for _, p := range snap.ports[id] {
			if !seen[p] {
				seen[p] = true
				ports = append(ports, p)
			}
		}
	}
	sort.Ints(ports)
	return ports
}

func listeningPorts() map[int][]int {
	ports := map[int][]int{}
	add := func(pid, port int) {
		for _, p := range ports[pid] {
			if p == port {
				return
			}
		}
		ports[pid] = append(ports[pid], port)
	}
	if out, err := exec.Command("lsof", "-nP", "-iTCP", "-sTCP:LISTEN", "-Fpn").Output(); err == nil {
		pid := 0
		portRe := regexp.MustCompile(`:(\d+)$`)
		for _, line := range strings.Split(string(out), "\n") {
			if strings.HasPrefix(line, "p") {
				pid, _ = strconv.Atoi(line[1:])
			} else if strings.HasPrefix(line, "n") && pid > 0 {
				if m := portRe.FindStringSubmatch(strings.TrimSpace(line[1:])); m != nil {
					port, _ := strconv.Atoi(m[1])
					add(pid, port)
				}
			}
		}
		if len(ports) > 0 {
			return ports
		}
	}
	// Linux 兜底
	if out, err := exec.Command("ss", "-ltnp").Output(); err == nil {
		pidRe := regexp.MustCompile(`pid=(\d+)`)
		addrRe := regexp.MustCompile(`[:.](\d+)\s+\S+\s+users:`)
		for _, line := range strings.Split(string(out), "\n") {
			pm, am := pidRe.FindStringSubmatch(line), addrRe.FindStringSubmatch(line)
			if pm != nil && am != nil {
				pid, _ := strconv.Atoi(pm[1])
				port, _ := strconv.Atoi(am[1])
				add(pid, port)
			}
		}
	}
	return ports
}

func portOpen(port int) bool {
	if port <= 0 {
		return false
	}
	c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 400*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	return err == nil && p.Signal(syscall.Signal(0)) == nil
}

func currentUsername() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return os.Getenv("USER")
}

// ---------- 整机状态 ----------

type SystemView struct {
	Load1       float64 `json:"load1"`
	Load5       float64 `json:"load5"`
	CPUs        int     `json:"cpus"`
	MemTotalGB  float64 `json:"mem_total_gb"`
	MemUsedGB   float64 `json:"mem_used_gb"`
	DiskFreeGB  float64 `json:"disk_free_gb"`
	DiskTotalGB float64 `json:"disk_total_gb"`
	Platform    string  `json:"platform"`
}

func (a *App) systemView() SystemView {
	v := SystemView{CPUs: runtime.NumCPU(), Platform: runtime.GOOS + "/" + runtime.GOARCH}
	if runtime.GOOS == "darwin" {
		if out, err := exec.Command("sysctl", "-n", "vm.loadavg").Output(); err == nil {
			f := strings.Fields(strings.Trim(string(out), "{}\n "))
			if len(f) >= 2 {
				v.Load1, _ = strconv.ParseFloat(f[0], 64)
				v.Load5, _ = strconv.ParseFloat(f[1], 64)
			}
		}
		if out, err := exec.Command("sysctl", "-n", "hw.memsize").Output(); err == nil {
			n, _ := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
			v.MemTotalGB = round1(n / (1 << 30))
		}
		if out, err := exec.Command("vm_stat").Output(); err == nil {
			// 页大小以 vm_stat 首行输出为准（Apple Silicon 16K，Intel 4K）
			pageSize := 16384.0
			if m := regexp.MustCompile(`page size of (\d+) bytes`).FindSubmatch(out); m != nil {
				if n, err := strconv.ParseFloat(string(m[1]), 64); err == nil && n > 0 {
					pageSize = n
				}
			}
			stats := map[string]float64{}
			for _, line := range strings.Split(string(out), "\n") {
				if i := strings.Index(line, ":"); i > 0 {
					n, _ := strconv.ParseFloat(strings.Trim(strings.TrimSpace(line[i+1:]), "."), 64)
					stats[strings.TrimSpace(line[:i])] = n
				}
			}
			used := stats["Pages active"] + stats["Pages wired down"] + stats["Pages occupied by compressor"]
			v.MemUsedGB = round1(used * pageSize / (1 << 30))
		}
	} else {
		if b, err := os.ReadFile("/proc/loadavg"); err == nil {
			f := strings.Fields(string(b))
			if len(f) >= 2 {
				v.Load1, _ = strconv.ParseFloat(f[0], 64)
				v.Load5, _ = strconv.ParseFloat(f[1], 64)
			}
		}
		if b, err := os.ReadFile("/proc/meminfo"); err == nil {
			var total, avail float64
			for _, line := range strings.Split(string(b), "\n") {
				f := strings.Fields(line)
				if len(f) >= 2 {
					n, _ := strconv.ParseFloat(f[1], 64)
					if f[0] == "MemTotal:" {
						total = n
					}
					if f[0] == "MemAvailable:" {
						avail = n
					}
				}
			}
			v.MemTotalGB = round1(total / (1 << 20))
			v.MemUsedGB = round1((total - avail) / (1 << 20))
		}
	}
	v.DiskFreeGB = round1(float64(diskFreeBytes(a.dataDir)) / (1 << 30))
	v.DiskTotalGB = round1(float64(diskTotalBytes(a.dataDir)) / (1 << 30))
	// 历史点（内存环形缓冲，供前端小曲线）
	a.histMu.Lock()
	if time.Since(a.lastHist) > 2*time.Second {
		a.lastHist = time.Now()
		a.history = append(a.history, HistPoint{T: time.Now().Unix(), Load1: v.Load1, MemUsed: v.MemUsedGB})
		if len(a.history) > 180 {
			a.history = a.history[len(a.history)-180:]
		}
	}
	a.histMu.Unlock()
	return v
}

// ---------- launchd 托管（macOS） ----------

func slugify(name string) string {
	s := regexp.MustCompile(`[^\p{L}\p{N}_-]+`).ReplaceAllString(strings.TrimSpace(name), "-")
	return strings.Trim(s, "-")
}

func (a *App) label(svc Service) string {
	if svc.Label != "" {
		return svc.Label
	}
	return "com.macmini.panel." + slugify(svc.Name)
}

// svcLogPath 服务日志路径：自定义 LogPath 优先，否则 dataDir/logs/<name>.log。
func (a *App) svcLogPath(svc Service) string {
	if svc.LogPath != "" {
		return svc.LogPath
	}
	return a.logPath(svc.Name)
}

var serviceNameRe = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N} _.-]*$`)

// validName 服务名只允许中英文、数字、空格和 _ . -，避免被拼进文件路径时越界。
func validName(name string) bool {
	return len(name) > 0 && len(name) <= 64 && !strings.Contains(name, "..") && serviceNameRe.MatchString(name)
}

func (a *App) plistPath(svc Service) string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Library", "LaunchAgents", a.label(svc)+".plist")
}

func xmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	return r.Replace(s)
}

// splitCommand 简单 shell 分词（处理单/双引号与反斜杠）
func splitCommand(cmd string) ([]string, error) {
	var args []string
	var cur strings.Builder
	var quote rune
	escaped := false
	has := false // 是否已开始当前参数（用于保留空字符串参数 ''）
	for _, r := range cmd {
		switch {
		case escaped:
			cur.WriteRune(r)
			has = true
			escaped = false
		case r == '\\' && quote != '\'':
			escaped = true
			has = true
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote = r
			has = true
		case r == ' ' || r == '\t':
			if has {
				args = append(args, cur.String())
				cur.Reset()
				has = false
			}
		default:
			cur.WriteRune(r)
			has = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("引号不配对")
	}
	if has {
		args = append(args, cur.String())
	}
	return args, nil
}

func needsShell(cmd string) bool {
	return strings.ContainsAny(cmd, "|&;<>$`\n") || strings.Contains(cmd, "&&") || strings.Contains(cmd, "||")
}

func (a *App) programArguments(svc Service) []string {
	if needsShell(svc.Command) {
		return []string{"/bin/zsh", "-lc", svc.Command}
	}
	args, err := splitCommand(svc.Command)
	if err != nil || len(args) == 0 {
		return []string{"/bin/zsh", "-lc", svc.Command}
	}
	return args
}

func (a *App) plistXML(svc Service) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
`)
	fmt.Fprintf(&b, "\t<key>Label</key><string>%s</string>\n", xmlEscape(a.label(svc)))
	b.WriteString("\t<key>ProgramArguments</key><array>\n")
	for _, arg := range a.programArguments(svc) {
		fmt.Fprintf(&b, "\t\t<string>%s</string>\n", xmlEscape(arg))
	}
	b.WriteString("\t</array>\n")
	cwd := svc.Cwd
	if cwd == "" {
		cwd = a.dataDir
	}
	fmt.Fprintf(&b, "\t<key>WorkingDirectory</key><string>%s</string>\n", xmlEscape(cwd))
	env := map[string]string{"PATH": "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"}
	for k, v := range svc.Env {
		env[k] = v
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	b.WriteString("\t<key>EnvironmentVariables</key><dict>\n")
	for _, k := range keys {
		fmt.Fprintf(&b, "\t\t<key>%s</key><string>%s</string>\n", xmlEscape(k), xmlEscape(env[k]))
	}
	b.WriteString("\t</dict>\n")
	fmt.Fprintf(&b, "\t<key>StandardOutPath</key><string>%s</string>\n", xmlEscape(a.svcLogPath(svc)))
	fmt.Fprintf(&b, "\t<key>StandardErrorPath</key><string>%s</string>\n", xmlEscape(a.svcLogPath(svc)))
	fmt.Fprintf(&b, "\t<key>RunAtLoad</key><%v/>\n", svc.Autostart)
	if svc.KeepAlive {
		b.WriteString("\t<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>\n")
	} else {
		b.WriteString("\t<key>KeepAlive</key><false/>\n")
	}
	b.WriteString("\t<key>ThrottleInterval</key><integer>5</integer>\n")
	b.WriteString("</dict>\n</plist>\n")
	return b.String()
}

func (a *App) writePlist(svc Service) error {
	if runtime.GOOS != "darwin" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(a.plistPath(svc)), 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(a.logDir(), 0o755); err != nil {
		return err
	}
	if dir := filepath.Dir(a.svcLogPath(svc)); dir != "" {
		os.MkdirAll(dir, 0o755)
	}
	xml := []byte(a.plistXML(svc))
	p := a.plistPath(svc)
	// 纳管的已有 LaunchAgent：首次改写前留一份原 plist 备份（复制重命名，便于回滚）
	if old, err := os.ReadFile(p); err == nil && string(old) != string(xml) && svc.Label != "" {
		bak := p + ".panel.bak"
		if _, e := os.Stat(bak); os.IsNotExist(e) {
			os.WriteFile(bak, old, 0o644)
		}
	}
	return os.WriteFile(p, xml, 0o644)
}

func guiDomain() string { return fmt.Sprintf("gui/%d", os.Getuid()) }

func launchdStateLabel(label string) (bool, int) {
	if runtime.GOOS != "darwin" || label == "" {
		return false, 0
	}
	out, err := exec.Command("launchctl", "print", guiDomain()+"/"+label).Output()
	if err != nil {
		return false, 0
	}
	pid := 0
	if m := regexp.MustCompile(`(?m)^\s*pid = (\d+)`).FindSubmatch(out); m != nil {
		pid, _ = strconv.Atoi(string(m[1]))
	}
	return true, pid
}

// launchdState 返回 (已加载, pid)
func (a *App) launchdState(svc Service) (bool, int) {
	return launchdStateLabel(a.label(svc))
}

// reloadIfLoaded 让已加载的 launchd 重新读取 plist（bootout + bootstrap，会重启进程）。
// launchd 不会自动重读磁盘上的 plist，编辑配置/切换崩溃拉起后必须走这一步才立即生效。
func (a *App) reloadIfLoaded(svc Service) (bool, error) {
	if runtime.GOOS != "darwin" {
		return false, nil
	}
	loaded, oldPID := a.launchdState(svc)
	if !loaded {
		return false, nil
	}
	label := a.label(svc)
	_ = runCmd("launchctl", "bootout", guiDomain()+"/"+label)
	// 等 launchd 真正卸载旧作业、旧进程退出：否则新进程可能因端口未释放起来就退出
	// （Caddy 这类占 80 端口的服务尤其明显）
	for i := 0; i < 25; i++ {
		l, _ := a.launchdState(svc)
		if !l && (oldPID <= 0 || !pidAlive(oldPID)) {
			break
		}
		if oldPID > 0 && pidAlive(oldPID) {
			_ = exec.Command("kill", "-TERM", strconv.Itoa(oldPID)).Run()
		}
		time.Sleep(120 * time.Millisecond)
	}
	var err error
	for i := 0; i < 5; i++ {
		if err = runCmd("launchctl", "bootstrap", guiDomain(), a.plistPath(svc)); err == nil {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if err != nil {
		return true, err
	}
	_ = runCmd("launchctl", "kickstart", guiDomain()+"/"+label)
	// 等进程真正起来（最多约 3 秒），避免调用方刚返回就读到「已停止」
	for i := 0; i < 15; i++ {
		if _, pid := a.launchdState(svc); pid > 0 && pidAlive(pid) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	a.invalidateDiscovery()
	return true, nil
}

func runCmd(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %s", name, strings.Join(args, " "), strings.TrimSpace(string(out)))
	}
	return nil
}

// ---------- 服务启停 ----------

func (a *App) findPID(svc Service, snap *snapshot) (int, string) {
	if loaded, pid := a.launchdState(svc); loaded && pid > 0 && pidAlive(pid) {
		return pid, "launchd"
	}
	a.procMu.Lock()
	if c, ok := a.procs[svc.Name]; ok && c.Process != nil && pidAlive(c.Process.Pid) {
		pid := c.Process.Pid
		a.procMu.Unlock()
		return pid, "direct"
	}
	a.procMu.Unlock()
	if svc.Match != "" {
		for _, p := range snap.procs {
			if strings.Contains(p.Command, svc.Match) && !strings.Contains(p.Command, "macmini-panel") {
				return p.PID, "external"
			}
		}
	}
	return 0, ""
}

func (a *App) startService(svc Service) (string, error) {
	snap := takeSnapshot()
	if pid, _ := a.findPID(svc, snap); pid > 0 {
		return "已在运行", nil
	}
	if runtime.GOOS == "darwin" {
		if err := a.writePlist(svc); err != nil {
			return "", err
		}
		loaded, _ := a.launchdState(svc)
		if loaded {
			// 已加载但没在跑：重载 plist 让改动生效，再 kickstart 拉起
			if _, err := a.reloadIfLoaded(svc); err != nil {
				return "", err
			}
			_ = runCmd("launchctl", "kickstart", guiDomain()+"/"+a.label(svc))
		} else {
			if err := runCmd("launchctl", "bootstrap", guiDomain(), a.plistPath(svc)); err != nil {
				return "", err
			}
			// RunAtLoad=true 时 bootstrap 已启动；kickstart 对已运行的会报错，忽略
			_ = runCmd("launchctl", "kickstart", guiDomain()+"/"+a.label(svc))
		}
		for i := 0; i < 15; i++ {
			if _, pid := a.launchdState(svc); pid > 0 && pidAlive(pid) {
				return "已启动（launchd 托管）", nil
			}
			time.Sleep(200 * time.Millisecond)
		}
		return "已提交 launchd，但进程未起来，看日志", nil
	}
	// 非 macOS：面板直接拉起
	if err := os.MkdirAll(a.logDir(), 0o755); err != nil {
		return "", err
	}
	logf, err := os.OpenFile(a.logPath(svc.Name), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return "", err
	}
	args := a.programArguments(svc)
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = svc.Cwd
	if cmd.Dir == "" {
		cmd.Dir = a.dataDir
	}
	cmd.Env = os.Environ()
	for k, v := range svc.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Stdout = logf
	cmd.Stderr = logf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		logf.Close()
		return "", err
	}
	a.procMu.Lock()
	a.procs[svc.Name] = cmd
	a.procMu.Unlock()
	go func() { cmd.Wait(); logf.Close() }()
	time.Sleep(400 * time.Millisecond)
	if !pidAlive(cmd.Process.Pid) {
		return "启动后立即退出，看日志", nil
	}
	return "已启动", nil
}

func killTree(snap *snapshot, pid int, sig syscall.Signal) {
	tree := append([]int{pid}, snap.descendants(pid)...)
	for i := len(tree) - 1; i >= 0; i-- {
		if p, err := os.FindProcess(tree[i]); err == nil {
			p.Signal(sig)
		}
	}
}

func (a *App) stopService(svc Service) (string, error) {
	snap := takeSnapshot()
	pid, how := a.findPID(svc, snap)
	loaded, _ := a.launchdState(svc)
	if runtime.GOOS == "darwin" && loaded {
		if err := runCmd("launchctl", "bootout", guiDomain()+"/"+a.label(svc)); err != nil {
			return "", err
		}
		a.invalidateDiscovery()
		return "已停止（launchd 已卸载" + map[bool]string{true: "，开机自启仍开着，下次登录会再起", false: ""}[svc.Autostart] + "）", nil
	}
	if pid == 0 {
		return "本来就没在运行", nil
	}
	if how == "direct" {
		// 面板拉起的自成进程组，整组停安全
		syscall.Kill(-pid, syscall.SIGTERM)
	} else {
		// 半路接管：只停它和子进程，不动进程组
		killTree(snap, pid, syscall.SIGTERM)
	}
	for i := 0; i < 20 && pidAlive(pid); i++ {
		time.Sleep(200 * time.Millisecond)
	}
	if pidAlive(pid) {
		killTree(takeSnapshot(), pid, syscall.SIGKILL)
	}
	a.procMu.Lock()
	delete(a.procs, svc.Name)
	a.procMu.Unlock()
	a.invalidateDiscovery()
	return "已停止", nil
}

func (a *App) restartService(svc Service) (string, error) {
	if runtime.GOOS == "darwin" {
		if loaded, _ := a.launchdState(svc); loaded {
			// 先刷新 plist（配置可能改过），再重载让 launchd 读到新配置（等同重启）
			_ = a.writePlist(svc)
			if reloaded, err := a.reloadIfLoaded(svc); err == nil && reloaded {
				return "已重启（launchd，已重新加载 plist）", nil
			}
		}
	}
	if _, err := a.stopService(svc); err != nil {
		return "", err
	}
	time.Sleep(300 * time.Millisecond)
	return a.startService(svc)
}

// ---------- 服务视图 ----------

type ServiceView struct {
	Service
	Running   bool    `json:"running"`
	PID       int     `json:"pid,omitempty"`
	ManagedBy string  `json:"managed_by,omitempty"` // launchd/direct/external
	CPU       float64 `json:"cpu"`
	MemMB     float64 `json:"mem_mb"`
	NProc     int     `json:"nproc"`
	PortOpen  bool    `json:"port_open"`
}

func (a *App) serviceViews(svcs []Service, snap *snapshot) []ServiceView {
	views := make([]ServiceView, 0, len(svcs))
	for _, svc := range svcs {
		v := ServiceView{Service: svc}
		if v.Group == "" {
			v.Group = "服务"
		}
		pid, how := a.findPID(svc, snap)
		if pid > 0 {
			v.Running = true
			v.PID = pid
			v.ManagedBy = how
			v.CPU, v.MemMB, v.NProc = snap.treeStats(pid)
			v.PortOpen = portOpen(svc.Port)
		}
		views = append(views, v)
	}
	return views
}

// tailPath 只读取文件末尾 64KB（从末尾 Seek），不会把大日志整个读进内存。
func (a *App) tailPath(path string, lines int) string {
	const maxBytes = 64 << 10
	f, err := os.Open(path)
	if err != nil {
		return "（暂无日志：这个服务不是由面板/launchd 拉起的，或还没输出）"
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		return "（日志不可读）"
	}
	size := st.Size()
	if size == 0 {
		return "（日志为空）"
	}
	start := int64(0)
	if size > maxBytes {
		start = size - maxBytes
	}
	buf := make([]byte, size-start)
	n, _ := f.ReadAt(buf, start)
	buf = buf[:n]
	if start > 0 {
		// 截取点可能落在多字节字符/半行中间，丢掉第一行残片
		if i := strings.IndexByte(string(buf), '\n'); i >= 0 && i < len(buf)-1 {
			buf = buf[i+1:]
		}
	}
	parts := strings.Split(strings.TrimRight(string(buf), "\n"), "\n")
	if len(parts) > lines {
		parts = parts[len(parts)-lines:]
	}
	return strings.Join(parts, "\n")
}

func (a *App) tailLog(name string, lines int) string {
	if svc, _, ok := findService(a.loadServices(), name); ok && svc.LogPath != "" {
		return a.tailPath(svc.LogPath, lines)
	}
	if !validName(name) {
		return "（非法的服务名）"
	}
	return a.tailPath(a.logPath(name), lines)
}

// ---------- 自动发现未登记进程 ----------

var scriptRe = regexp.MustCompile(`(?i)\.(py|js|mjs|cjs|ts|sh|rb|pl|php)([\s:;,]|$)`)

var interpreters = map[string]bool{"python": true, "python3": true, "node": true, "deno": true, "bun": true, "ruby": true, "php": true, "java": true}
var shells = map[string]bool{"zsh": true, "bash": true, "sh": true, "fish": true, "tcsh": true, "csh": true}

type Discovered struct {
	PID     int     `json:"pid"`
	Name    string  `json:"name"`
	Command string  `json:"command"`
	Reason  string  `json:"reason"`
	Ports   []int   `json:"ports"`
	Uptime  string  `json:"uptime"`
	CPU     float64 `json:"cpu"`
	MemMB   float64 `json:"mem_mb"`
	NProc   int     `json:"nproc"`
}

func signature(cmd string) string {
	s := regexp.MustCompile(`\s+`).ReplaceAllString(cmd, " ")
	s = strings.TrimSpace(s)
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

func fmtUptime(sec int) string {
	switch {
	case sec >= 86400:
		return fmt.Sprintf("%d天%d小时", sec/86400, sec%86400/3600)
	case sec >= 3600:
		return fmt.Sprintf("%d小时%d分", sec/3600, sec%3600/60)
	default:
		m := sec / 60
		if m < 1 {
			m = 1
		}
		return fmt.Sprintf("%d分钟", m)
	}
}

func exeBase(cmd string) string {
	toks, err := splitCommand(cmd)
	if err != nil || len(toks) == 0 {
		toks = strings.Fields(cmd)
	}
	if len(toks) == 0 {
		return ""
	}
	base := strings.ToLower(filepath.Base(toks[0]))
	return regexp.MustCompile(`[\d.]+$`).ReplaceAllString(base, "")
}

func candidateReason(p Proc, ports []int) string {
	cmd := p.Command
	if p.PID == os.Getpid() || strings.Contains(cmd, "macmini-panel") {
		return ""
	}
	for _, pre := range []string{"/System/", "/usr/libexec/", "/usr/sbin/", "/sbin/", "kernel_task"} {
		if strings.HasPrefix(cmd, pre) {
			return ""
		}
	}
	exe := exeBase(cmd)
	switch exe {
	case "ps", "lsof", "pgrep", "grep", "ss", "netstat", "":
		return ""
	}
	if shells[exe] && !scriptRe.MatchString(cmd) {
		return ""
	}
	if len(ports) > 0 {
		parts := make([]string, len(ports))
		for i, port := range ports {
			parts[i] = strconv.Itoa(port)
		}
		return "监听端口 " + strings.Join(parts, "/")
	}
	if p.Etime < 20 {
		return ""
	}
	if scriptRe.MatchString(cmd) {
		return "脚本进程"
	}
	if interpreters[exe] {
		return "常驻解释器进程"
	}
	home, _ := os.UserHomeDir()
	toks, _ := splitCommand(cmd)
	if home != "" && len(toks) > 0 && strings.HasPrefix(toks[0], home+"/") && !strings.Contains(toks[0], ".app/") {
		return "用户目录程序"
	}
	return ""
}

func scriptToken(cmd string) string {
	toks, err := splitCommand(cmd)
	if err != nil {
		toks = strings.Fields(cmd)
	}
	for _, t := range toks {
		clean := strings.Trim(t, "\"',;")
		if scriptRe.MatchString(clean + " ") {
			return clean
		}
	}
	return ""
}

func guessName(cmd string, ports []int) string {
	var stem string
	if s := scriptToken(cmd); s != "" {
		stem = strings.TrimSuffix(filepath.Base(s), filepath.Ext(s))
	} else if strings.Contains(cmd, "http.server") {
		stem = "http-server"
	} else {
		toks, _ := splitCommand(cmd)
		if len(toks) > 0 {
			stem = strings.TrimSuffix(filepath.Base(toks[0]), filepath.Ext(toks[0]))
		}
	}
	name := slugify(stem)
	if name == "" {
		name = "service"
	}
	if len(ports) > 0 && (name == "http-server" || name == "python" || name == "node") {
		name = fmt.Sprintf("%s-%d", name, ports[0])
	}
	return name
}

func guessMatch(cmd string, ports []int) string {
	if s := scriptToken(cmd); s != "" {
		return s
	}
	if strings.Contains(cmd, "http.server") && len(ports) > 0 {
		return fmt.Sprintf("http.server %d", ports[0])
	}
	s := signature(cmd)
	if len(s) > 90 {
		s = s[:90]
	}
	return s
}

func (a *App) invalidateDiscovery() {
	a.discMu.Lock()
	a.discAt = time.Time{}
	a.discMu.Unlock()
}

func (a *App) discover(svcs []Service, snap *snapshot, fresh bool) []Discovered {
	ignored := a.loadIgnored()
	var keyParts []string
	for _, s := range svcs {
		keyParts = append(keyParts, s.Match)
	}
	key := strings.Join(keyParts, "|") + "#" + strings.Join(ignored, "|")
	a.discMu.Lock()
	if !fresh && a.discKey == key && time.Since(a.discAt) < 5*time.Second {
		data := a.discData
		a.discMu.Unlock()
		return data
	}
	a.discMu.Unlock()

	excluded := map[int]bool{}
	for _, pid := range snap.descendants(os.Getpid()) {
		excluded[pid] = true
	}
	var matches []string
	for _, s := range svcs {
		if s.Match != "" {
			matches = append(matches, s.Match)
		}
	}
	for _, p := range snap.procs {
		for _, m := range matches {
			if strings.Contains(p.Command, m) {
				excluded[p.PID] = true
				for _, d := range snap.descendants(p.PID) {
					excluded[d] = true
				}
			}
		}
	}
	// 已登记服务的实际进程（尤其是纳管的 LaunchAgent，Match 可能为空）不算「未登记」
	for _, s := range svcs {
		if pid, _ := a.findPID(s, snap); pid > 0 {
			excluded[pid] = true
			for _, d := range snap.descendants(pid) {
				excluded[d] = true
			}
		}
	}
	a.procMu.Lock()
	for _, c := range a.procs {
		if c.Process != nil && pidAlive(c.Process.Pid) {
			excluded[c.Process.Pid] = true
			for _, d := range snap.descendants(c.Process.Pid) {
				excluded[d] = true
			}
		}
	}
	a.procMu.Unlock()

	ignoredSet := map[string]bool{}
	for _, s := range ignored {
		ignoredSet[s] = true
	}
	me := currentUsername()
	type cand struct {
		proc   Proc
		reason string
	}
	cands := map[int]cand{}
	for _, p := range snap.procs {
		if excluded[p.PID] || p.User != me || ignoredSet[signature(p.Command)] {
			continue
		}
		if reason := candidateReason(p, snap.ports[p.PID]); reason != "" {
			cands[p.PID] = cand{p, reason}
		}
	}
	// 折叠包装器套娃（npm/yarn/shell、同脚本 fork），独立子服务各自显示
	isWrapper := func(anc, child Proc) bool {
		toks, _ := splitCommand(anc.Command)
		for _, t := range toks {
			switch strings.ToLower(filepath.Base(t)) {
			case "npm", "npx", "yarn", "pnpm", "npm-cli.js":
				return true
			}
		}
		if shells[exeBase(anc.Command)] {
			return true
		}
		s := scriptToken(anc.Command)
		return s != "" && s == scriptToken(child.Command)
	}
	var result []Discovered
	for pid, c := range cands {
		folded := false
		anc, seen := c.proc.PPID, map[int]bool{}
		for {
			ap, ok := snap.byPID[anc]
			if !ok || seen[anc] {
				break
			}
			if _, isCand := cands[anc]; isCand && isWrapper(ap, c.proc) {
				folded = true
				break
			}
			seen[anc] = true
			anc = ap.PPID
		}
		if folded {
			continue
		}
		tree := append([]int{pid}, snap.descendants(pid)...)
		portSet := map[int]bool{}
		var ports []int
		for _, id := range tree {
			for _, port := range snap.ports[id] {
				if !portSet[port] {
					portSet[port] = true
					ports = append(ports, port)
				}
			}
		}
		sort.Ints(ports)
		cpu, mem, n := snap.treeStats(pid)
		result = append(result, Discovered{
			PID: pid, Name: guessName(c.proc.Command, ports), Command: c.proc.Command,
			Reason: c.reason, Ports: ports, Uptime: fmtUptime(c.proc.Etime),
			CPU: cpu, MemMB: mem, NProc: n,
		})
	}
	sort.Slice(result, func(i, j int) bool {
		if (len(result[i].Ports) > 0) != (len(result[j].Ports) > 0) {
			return len(result[i].Ports) > 0
		}
		return result[i].MemMB > result[j].MemMB
	})
	if len(result) > 50 {
		result = result[:50]
	}
	if result == nil {
		result = []Discovered{}
	}
	a.discMu.Lock()
	a.discAt, a.discKey, a.discData = time.Now(), key, result
	a.discMu.Unlock()
	return result
}

func procCwd(pid int) string {
	if target, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", pid)); err == nil {
		return target
	}
	out, err := exec.Command("lsof", "-a", "-p", strconv.Itoa(pid), "-d", "cwd", "-Fn").Output()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "n/") {
			return line[1:]
		}
	}
	return ""
}

func (a *App) adopt(pid int) (Service, string, error) {
	svcs := a.loadServices()
	snap := takeSnapshot()
	var cand *Discovered
	for _, c := range a.discover(svcs, snap, true) {
		if c.PID == pid {
			cc := c
			cand = &cc
			break
		}
	}
	if cand == nil {
		return Service{}, "这个进程已经不在候选列表里了（可能刚退出或已被登记），刷新再看", fmt.Errorf("not candidate")
	}
	name, base := cand.Name, cand.Name
	existing := map[string]bool{}
	for _, s := range svcs {
		existing[s.Name] = true
	}
	for i := 2; existing[name]; i++ {
		name = fmt.Sprintf("%s-%d", base, i)
	}
	svc := Service{
		Name:    name,
		Group:   "脚本",
		Desc:    fmt.Sprintf("自动发现纳入（原 PID %d，%s）；启动命令按当前命令行生成，重启前请核对", pid, cand.Reason),
		Command: cand.Command,
		Match:   guessMatch(cand.Command, cand.Ports),
		Cwd:     procCwd(pid),
	}
	if len(cand.Ports) > 0 {
		svc.Group = "Web 服务"
		svc.Port = cand.Ports[0]
		svc.URL = fmt.Sprintf("http://macmini.local:%d", cand.Ports[0])
	}
	svcs = append(svcs, svc)
	if err := a.saveServices(svcs); err != nil {
		return Service{}, "", err
	}
	a.invalidateDiscovery()
	return svc, fmt.Sprintf("已纳入管理：%s（写进 services.json，可在面板里改名/改分组）", name), nil
}

func (a *App) ignore(pid int) string {
	svcs := a.loadServices()
	for _, c := range a.discover(svcs, takeSnapshot(), true) {
		if c.PID == pid {
			items := a.loadIgnored()
			sig := signature(c.Command)
			found := false
			for _, s := range items {
				if s == sig {
					found = true
				}
			}
			if !found {
				items = append(items, sig)
				a.saveIgnored(items)
			}
			a.invalidateDiscovery()
			return fmt.Sprintf("已忽略：%s，以后不再出现在候选里", c.Name)
		}
	}
	return "这个进程已经不在候选列表里了，刷新再看"
}

// ---------- HTTP API ----------

func (a *App) authed(r *http.Request) bool {
	if a.token == "" {
		return true
	}
	got := r.Header.Get("X-Token")
	if got == "" {
		got = r.URL.Query().Get("token")
	}
	return subtleEqual(got, a.token)
}

func subtleEqual(x, y string) bool {
	if len(x) != len(y) {
		return false
	}
	var v byte
	for i := range x {
		v |= x[i] ^ y[i]
	}
	return v == 0
}

func writeJSON(w http.ResponseWriter, code int, obj any) {
	b, _ := json.Marshal(obj)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	w.Write(b)
}

func (a *App) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(indexHTML)
	})
	mux.HandleFunc("/assets/apple.css", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=300")
		w.Write(appleCSS)
	})
	mux.HandleFunc("/assets/apple-dark.css", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=300")
		w.Write(appleDarkCSS)
	})
	mux.HandleFunc("/api/status", func(w http.ResponseWriter, r *http.Request) {
		if !a.authed(r) {
			writeJSON(w, 403, map[string]any{"error": "unauthorized"})
			return
		}
		svcs := a.loadServices()
		snap := takeSnapshot()
		a.histMu.Lock()
		hist := append([]HistPoint{}, a.history...)
		a.histMu.Unlock()
		sites := a.siteViews(svcs, snap)
		mdns := a.mdnsRecords(sites, snap)
		sites = a.applySiteControls(sites, mdns, svcs)
		views := a.serviceViews(svcs, snap)
		writeJSON(w, 200, map[string]any{
			"version": version, "system": a.systemView(),
			"services":      views,
			"projects":      a.buildProjects(views, sites, mdns, snap),
			"discovered":    a.discover(svcs, snap, false),
			"ignored_count": len(a.loadIgnored()),
			"history":       hist,
			"lan_ip":        lanIP(),
			"sites":         sites,
			"mdns":          mdns,
			"launchagents":  a.launchAgents(svcs, snap),
		})
	})
	mux.HandleFunc("/api/log", func(w http.ResponseWriter, r *http.Request) {
		if !a.authed(r) {
			writeJSON(w, 403, map[string]any{"error": "unauthorized"})
			return
		}
		writeJSON(w, 200, map[string]any{"log": a.tailLog(r.URL.Query().Get("name"), 80)})
	})
	mux.HandleFunc("/api/mdns/log", func(w http.ResponseWriter, r *http.Request) {
		if !a.authed(r) {
			writeJSON(w, 403, map[string]any{"error": "unauthorized"})
			return
		}
		host := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("host")))
		if host != "" && !isLocalHost(host) {
			writeJSON(w, 400, map[string]any{"error": "不是合法的 .local 域名"})
			return
		}
		text, source := a.mdnsLog(host)
		writeJSON(w, 200, map[string]any{"log": text, "source": source})
	})
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !a.authed(r) {
			writeJSON(w, 403, map[string]any{"error": "unauthorized"})
			return
		}
		var body map[string]json.RawMessage
		json.NewDecoder(r.Body).Decode(&body)
		getStr := func(k string) string {
			var s string
			json.Unmarshal(body[k], &s)
			return s
		}
		getInt := func(k string) int {
			var n int
			json.Unmarshal(body[k], &n)
			return n
		}
		switch r.URL.Path {
		case "/api/action":
			svc, _, ok := findService(a.loadServices(), getStr("name"))
			if !ok {
				writeJSON(w, 404, map[string]any{"error": "unknown service"})
				return
			}
			var msg string
			var err error
			switch getStr("action") {
			case "start":
				msg, err = a.startService(svc)
			case "stop":
				msg, err = a.stopService(svc)
			case "restart":
				msg, err = a.restartService(svc)
			default:
				writeJSON(w, 400, map[string]any{"error": "bad action"})
				return
			}
			if err != nil {
				writeJSON(w, 500, map[string]any{"ok": false, "message": err.Error()})
				return
			}
			writeJSON(w, 200, map[string]any{"ok": true, "message": msg})
		case "/api/adopt":
			svc, msg, err := a.adopt(getInt("pid"))
			if err != nil {
				writeJSON(w, 409, map[string]any{"ok": false, "message": msg})
				return
			}
			writeJSON(w, 200, map[string]any{"ok": true, "message": msg, "service": svc})
		case "/api/import":
			svc, msg, err := a.importLaunchAgent(getStr("label"))
			if err != nil {
				writeJSON(w, 409, map[string]any{"ok": false, "message": msg})
				return
			}
			writeJSON(w, 200, map[string]any{"ok": true, "message": msg, "service": svc})
		case "/api/mdns/refresh":
			force := false
			if raw, ok := body["force"]; ok {
				json.Unmarshal(raw, &force)
			}
			msg, err := a.mdnsRefresh(getStr("host"), force)
			if err != nil {
				writeJSON(w, 500, map[string]any{"ok": false, "message": err.Error()})
				return
			}
			clearResolveCache()
			writeJSON(w, 200, map[string]any{"ok": true, "message": msg})
		case "/api/site/action":
			msg, err := a.siteAction(getStr("host"), getStr("action"))
			if err != nil {
				writeJSON(w, 500, map[string]any{"ok": false, "message": err.Error()})
				return
			}
			writeJSON(w, 200, map[string]any{"ok": true, "message": msg})
		case "/api/site/toggle":
			var value bool
			json.Unmarshal(body["value"], &value)
			msg, err := a.setSiteAutostart(getStr("host"), value)
			if err != nil {
				var ce capabilityError
				if errors.As(err, &ce) {
					writeJSON(w, 409, map[string]any{"ok": false, "error": err.Error(), "message": err.Error()})
					return
				}
				writeJSON(w, 500, map[string]any{"ok": false, "message": err.Error()})
				return
			}
			writeJSON(w, 200, map[string]any{"ok": true, "message": msg})
		case "/api/site/keepalive":
			var value bool
			json.Unmarshal(body["value"], &value)
			msg, err := a.setSiteKeepAlive(getStr("host"), value)
			if err != nil {
				var ce capabilityError
				if errors.As(err, &ce) {
					writeJSON(w, 409, map[string]any{"ok": false, "error": err.Error(), "message": err.Error()})
					return
				}
				writeJSON(w, 500, map[string]any{"ok": false, "message": err.Error()})
				return
			}
			writeJSON(w, 200, map[string]any{"ok": true, "message": msg})
		case "/api/ignore":
			writeJSON(w, 200, map[string]any{"ok": true, "message": a.ignore(getInt("pid"))})
		case "/api/unignore":
			a.saveIgnored(nil)
			a.invalidateDiscovery()
			writeJSON(w, 200, map[string]any{"ok": true, "message": "已恢复显示全部被忽略的进程"})
		case "/api/service":
			var svc Service
			if err := json.Unmarshal(body["service"], &svc); err != nil || svc.Name == "" || svc.Command == "" {
				writeJSON(w, 400, map[string]any{"error": "name 和 command 必填"})
				return
			}
			svc.Name = strings.TrimSpace(svc.Name)
			if !validName(svc.Name) {
				writeJSON(w, 400, map[string]any{"error": "名称只能用中英文、数字、空格和 _ . -，最长 64 字"})
				return
			}
			svcs := a.loadServices()
			orig := getStr("original_name")
			if orig == "" {
				orig = svc.Name
			}
			var oldSvc Service
			existed, renameLabel := false, false
			wasLoaded := false
			if o, idx, ok := findService(svcs, orig); ok {
				oldSvc, existed = o, true
				wasLoaded, _ = a.launchdState(o)
				// 纳管的 LaunchAgent：保留原 label / 原日志路径 / 来源，前端没传就沿用
				if svc.Label == "" {
					svc.Label = o.Label
				}
				if svc.LogPath == "" {
					svc.LogPath = o.LogPath
				}
				if svc.Source == "" {
					svc.Source = o.Source
				}
				renameLabel = o.Name != svc.Name || a.label(o) != a.label(svc)
				svcs[idx] = svc
			} else {
				svcs = append(svcs, svc)
			}
			if err := a.saveServices(svcs); err != nil {
				writeJSON(w, 500, map[string]any{"error": err.Error()})
				return
			}
			// 改名/换 label：停掉旧 launchd 登记并清理旧 plist
			if existed && renameLabel && runtime.GOOS == "darwin" {
				if loaded, _ := a.launchdState(oldSvc); loaded {
					_ = runCmd("launchctl", "bootout", guiDomain()+"/"+a.label(oldSvc))
				}
				os.Remove(a.plistPath(oldSvc))
				a.procMu.Lock()
				delete(a.procs, oldSvc.Name)
				a.procMu.Unlock()
			}
			_ = a.writePlist(svc)
			reloaded := false
			if runtime.GOOS == "darwin" {
				if renameLabel && wasLoaded {
					// 原来是运行中的托管服务：用新 plist 重新拉起
					if err := runCmd("launchctl", "bootstrap", guiDomain(), a.plistPath(svc)); err == nil {
						_ = runCmd("launchctl", "kickstart", guiDomain()+"/"+a.label(svc))
						reloaded = true
					}
				} else {
					reloaded, _ = a.reloadIfLoaded(svc)
				}
			}
			a.invalidateDiscovery()
			msg := "已保存：" + svc.Name
			if reloaded {
				msg += "（已重启，新配置已生效）"
			}
			writeJSON(w, 200, map[string]any{"ok": true, "message": msg})
		case "/api/service/delete":
			name := getStr("name")
			svcs := a.loadServices()
			svc, idx, ok := findService(svcs, name)
			if !ok {
				writeJSON(w, 404, map[string]any{"error": "unknown service"})
				return
			}
			a.stopService(svc)
			if runtime.GOOS == "darwin" {
				os.Remove(a.plistPath(svc))
			}
			svcs = append(svcs[:idx], svcs[idx+1:]...)
			a.saveServices(svcs)
			a.invalidateDiscovery()
			writeJSON(w, 200, map[string]any{"ok": true, "message": "已删除登记：" + name + "（程序文件没动）"})
		case "/api/service/toggle":
			name, field := getStr("name"), getStr("field")
			var value bool
			json.Unmarshal(body["value"], &value)
			if runtime.GOOS != "darwin" {
				writeJSON(w, 409, map[string]any{"ok": false, "error": "当前系统没有 launchd，不支持开机自启/崩溃拉起"})
				return
			}
			svcs := a.loadServices()
			svc, idx, ok := findService(svcs, name)
			if !ok {
				writeJSON(w, 404, map[string]any{"error": "unknown service"})
				return
			}
			msg := ""
			switch field {
			case "autostart":
				svc.Autostart = value
				svcs[idx] = svc
				a.saveServices(svcs)
				if err := a.writePlist(svc); err != nil {
					writeJSON(w, 500, map[string]any{"ok": false, "message": "写入 plist 失败：" + err.Error()})
					return
				}
				if value {
					msg = name + " 已开开机自启"
					if pid, _ := a.findPID(svc, takeSnapshot()); pid == 0 {
						if m, err := a.startService(svc); err == nil {
							msg += "，" + m
						}
					}
				} else {
					msg = name + " 已关开机自启（当前运行不受影响）"
				}
			case "keep_alive":
				svc.KeepAlive = value
				svcs[idx] = svc
				a.saveServices(svcs)
				if err := a.writePlist(svc); err != nil {
					writeJSON(w, 500, map[string]any{"ok": false, "message": "写入 plist 失败：" + err.Error()})
					return
				}
				word := map[bool]string{true: "开启", false: "关闭"}[value]
				reloaded, rerr := a.reloadIfLoaded(svc)
				if rerr != nil {
					// 配置已写入但重载失败：尝试直接拉起一次兜底
					if m, serr := a.startService(svc); serr == nil {
						msg = fmt.Sprintf("%s 崩溃自动拉起已%v（重载失败，已重新拉起：%s）", name, word, m)
					} else {
						writeJSON(w, 500, map[string]any{"ok": false, "message": fmt.Sprintf("%s 崩溃自动拉起已写入配置，但重载失败：%v", name, rerr)})
						return
					}
				} else if reloaded {
					// 开机自启关闭时 RunAtLoad=false，bootstrap 不会自动拉起，确认进程在跑
					if pid, _ := a.findPID(svc, takeSnapshot()); pid == 0 {
						if m, serr := a.startService(svc); serr == nil {
							msg = fmt.Sprintf("%s 崩溃自动拉起已%v（已重启生效：%s）", name, word, m)
						} else {
							msg = fmt.Sprintf("%s 崩溃自动拉起已%v（重启失败：%v）", name, word, serr)
						}
					} else {
						msg = fmt.Sprintf("%s 崩溃自动拉起已%v（已重启生效）", name, word)
					}
				} else {
					msg = fmt.Sprintf("%s 崩溃自动拉起已%v（下次启动后生效）", name, word)
				}
			default:
				writeJSON(w, 400, map[string]any{"error": "bad field"})
				return
			}
			writeJSON(w, 200, map[string]any{"ok": true, "message": msg})
		default:
			writeJSON(w, 404, map[string]any{"error": "not found"})
		}
	})
	return mux
}

// ---------- CLI（给 agent / 脚本用，走本地 API） ----------

func cliCall(method, path string, body any) (map[string]any, error) {
	base := os.Getenv("PANEL_URL")
	if base == "" {
		port := os.Getenv("PANEL_PORT")
		if port == "" {
			port = "8765"
		}
		base = "http://127.0.0.1:" + port
	}
	var req *http.Request
	var err error
	if body != nil {
		b, _ := json.Marshal(body)
		req, err = http.NewRequest(method, base+path, strings.NewReader(string(b)))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
		}
	} else {
		req, err = http.NewRequest(method, base+path, nil)
	}
	if err != nil {
		return nil, err
	}
	if tok := os.Getenv("PANEL_TOKEN"); tok != "" {
		req.Header.Set("X-Token", tok)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("连不上面板（%s），先确认面板在运行", base)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return out, nil
}

func runCLI(args []string) int {
	cmd := args[0]
	switch cmd {
	case "version":
		fmt.Println("macmini-panel", version)
		return 0
	case "status", "list", "discovered":
		out, err := cliCall("GET", "/api/status", nil)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if cmd == "status" {
			b, _ := json.MarshalIndent(out, "", "  ")
			fmt.Println(string(b))
			return 0
		}
		key := "services"
		if cmd == "discovered" {
			key = "discovered"
		}
		items, _ := out[key].([]any)
		for _, it := range items {
			m, _ := it.(map[string]any)
			if cmd == "list" {
				state := "未运行"
				if m["running"] == true {
					state = fmt.Sprintf("运行中 PID %v CPU %v%% 内存 %vMB", m["pid"], m["cpu"], m["mem_mb"])
				}
				fmt.Printf("%-24s %-10s %s\n", m["name"], m["group"], state)
			} else {
				fmt.Printf("PID %-8v %-24s %v  %v\n", m["pid"], m["name"], m["reason"], m["command"])
			}
		}
		return 0
	case "start", "stop", "restart":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "用法: macmini-panel", cmd, "<服务名>")
			return 2
		}
		out, err := cliCall("POST", "/api/action", map[string]any{"name": args[1], "action": cmd})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Println(out["message"])
		return 0
	case "agents":
		out, err := cliCall("GET", "/api/status", nil)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		items, _ := out["launchagents"].([]any)
		for _, it := range items {
			m, _ := it.(map[string]any)
			if m["imported"] == true {
				continue
			}
			state := "未运行"
			if m["running"] == true {
				state = fmt.Sprintf("运行中 PID %v", m["pid"])
			}
			fmt.Printf("%-30s %-14s %v\n", m["label"], state, m["command"])
		}
		return 0
	case "import":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "用法: macmini-panel import <LaunchAgent label>")
			return 2
		}
		out, err := cliCall("POST", "/api/import", map[string]any{"label": args[1]})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Println(out["message"])
		if out["ok"] != true {
			return 1
		}
		return 0
	case "sites":
		out, err := cliCall("GET", "/api/status", nil)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Printf("局域网 IP: %v\n", out["lan_ip"])
		mdnsByHost := map[string]map[string]any{}
		if arr, ok := out["mdns"].([]any); ok {
			for _, it := range arr {
				if m, ok := it.(map[string]any); ok {
					if h, ok := m["host"].(string); ok {
						mdnsByHost[h] = m
					}
				}
			}
		}
		items, _ := out["sites"].([]any)
		for _, it := range items {
			m, _ := it.(map[string]any)
			target := ""
			switch m["kind"] {
			case "static":
				target = "静态 " + fmt.Sprint(m["root"])
			case "reverse_proxy":
				target = "反代 → " + fmt.Sprint(m["upstream"])
			default:
				target = fmt.Sprint(m["kind"])
			}
			served := "未生效"
			if m["served"] == true {
				served = "生效中"
			}
			hosts, _ := m["hosts"].([]any)
			for _, h := range hosts {
				hs, _ := h.(string)
				ms := "mDNS 未注册"
				if md := mdnsByHost[hs]; md != nil {
					switch {
					case md["ok"] == true:
						ms = fmt.Sprintf("mDNS %v OK", md["ip"])
					case md["stale"] == true:
						ms = fmt.Sprintf("mDNS IP 漂移 %v", md["ip"])
					case md["registered"] == true:
						ms = fmt.Sprintf("mDNS 已注册 %v（解析异常）", md["ip"])
					}
				}
				fmt.Printf("%-20s %-14s %-36s %-6s %s\n", hs, m["kind"], target, served, ms)
			}
		}
		if arr, ok := out["mdns"].([]any); ok {
			for _, it := range arr {
				m, _ := it.(map[string]any)
				if m["in_config"] == false {
					fmt.Printf("%-20s 仅 dns-sd 注册（不在 Caddy 配置里） 注册 IP %v\n", m["host"], m["ip"])
				}
			}
		}
		return 0
	case "mdns":
		host, force := "", false
		for _, arg := range args[1:] {
			switch arg {
			case "refresh", "--force", "-f", "-k":
				if arg != "refresh" {
					force = true
				}
			default:
				host = arg
			}
		}
		out, err := cliCall("POST", "/api/mdns/refresh", map[string]any{"host": host, "force": force})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Println(out["message"])
		if out["ok"] != true {
			return 1
		}
		return 0
	default:
		fmt.Fprintln(os.Stderr, "用法: macmini-panel [serve|status|list|discovered|sites|mdns [host]|agents|import <label>|start|stop|restart <服务名>|version]")
		return 2
	}
}

func main() {
	args := os.Args[1:]
	if len(args) > 0 && args[0] != "serve" && !strings.HasPrefix(args[0], "-") {
		os.Exit(runCLI(args))
	}
	if len(args) > 0 && args[0] == "serve" {
		args = args[1:]
	}
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	host := fs.String("host", envOr("PANEL_HOST", "127.0.0.1"), "监听地址")
	port := fs.Int("port", envInt("PANEL_PORT", 8765), "监听端口")
	data := fs.String("data", envOr("PANEL_DATA", ""), "数据目录（默认可执行文件所在目录）")
	fs.Parse(args)

	dataDir := *data
	if dataDir == "" {
		if exe, err := os.Executable(); err == nil {
			dataDir = filepath.Dir(exe)
		} else {
			dataDir, _ = os.Getwd()
		}
	}
	os.MkdirAll(dataDir, 0o755)
	app := &App{
		dataDir: dataDir, host: *host, port: *port,
		token: os.Getenv("PANEL_TOKEN"), procs: map[string]*exec.Cmd{},
	}
	if app.host != "127.0.0.1" && app.host != "localhost" && app.token == "" {
		fmt.Fprintln(os.Stderr, "绑非本机地址必须设 PANEL_TOKEN，先设密码再启动。")
		os.Exit(1)
	}
	if _, err := os.Stat(app.configPath()); os.IsNotExist(err) {
		app.saveServices(nil)
	}
	addr := net.JoinHostPort(app.host, strconv.Itoa(app.port))
	fmt.Printf("Mac mini 面板 v%s 已启动：http://%s（数据目录 %s）\n", version, addr, dataDir)
	srv := &http.Server{Addr: addr, Handler: app.handler(),
		ReadHeaderTimeout: 5 * time.Second}
	if err := srv.ListenAndServe(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envInt(k string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(k)); err == nil {
		return n
	}
	return def
}
