// Caddy 站点解析与 mDNS 域名管理。
//
// 站点来源：正在运行的 caddy 进程、已有 LaunchAgent 里引用的 Caddyfile、
// 约定的 ~/WorkBuddy/gateway/Caddyfile、以及环境变量 PANEL_CADDYFILES。
// 解析 Caddyfile（含 import 通配）得到 host / 静态目录 / 反代上游，
// 再和已登记服务、mDNS 注册情况（dns-sd -P 进程）对齐，给出：
//   - 每个站点的域名、类型、目标、对应服务、是否生效
//   - 每个 *.local 域名的 mDNS 是否注册、注册 IP 是否与当前局域网 IP 一致、解析结果
//   - 一键刷新：补齐缺失 / 修正 IP 漂移的 dns-sd 注册
package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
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

type Site struct {
	Hosts       []string `json:"hosts"`
	Kind        string   `json:"kind"` // static / reverse_proxy / unknown
	Upstream    string   `json:"upstream,omitempty"`
	Root        string   `json:"root,omitempty"`
	Source      string   `json:"source"`
	URL         string   `json:"url,omitempty"`
	Served      bool     `json:"served"`                 // 有 caddy 进程正在用这份配置
	TargetOK    bool     `json:"target_ok"`              // 静态目录存在 / 上游端口在监听
	Service     string   `json:"service,omitempty"`      // 上游对应的面板服务名（也是站点后端）
	BackendSelf bool     `json:"backend_self,omitempty"` // 上游就是面板自身
	Agent       string   `json:"agent,omitempty"`        // 托管该域名 mDNS 的 LaunchAgent label
	Autostart   bool     `json:"autostart"`              // 开机自启（域名 mDNS 与后端综合）
}

type MdnsRecord struct {
	Host       string   `json:"host"`
	InConfig   bool     `json:"in_config"`
	Registered bool     `json:"registered"`
	IP         string   `json:"ip,omitempty"`
	PID        int      `json:"pid,omitempty"`
	Instance   string   `json:"instance,omitempty"`    // dns-sd -P 的实例名
	Service    string   `json:"service,omitempty"`     // 如 _http._tcp
	Port       string   `json:"port,omitempty"`        // dns-sd 声明的端口
	Command    string   `json:"command,omitempty"`     // 完整 dns-sd 命令
	AgentLabel string   `json:"agent_label,omitempty"` // 托管该 dns-sd 的 LaunchAgent
	Resolved   []string `json:"resolved,omitempty"`
	OK         bool     `json:"ok"`
	Stale      bool     `json:"stale,omitempty"`
}

// ---------- Caddyfile 解析 ----------

type caddySite struct {
	hosts    []string
	upstream string
	root     string
	static   bool
	source   string
}

func parseSiteHosts(addr string) []string {
	var out []string
	for _, part := range strings.Split(addr, ",") {
		p := strings.TrimSpace(part)
		if p == "" {
			continue
		}
		p = strings.TrimPrefix(p, "http://")
		p = strings.TrimPrefix(p, "https://")
		if i := strings.Index(p, "/"); i >= 0 {
			p = p[:i]
		}
		if h, _, err := net.SplitHostPort(p); err == nil {
			p = h
		}
		p = strings.ToLower(strings.TrimSpace(p))
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func parseCaddyDirective(cur *caddySite, line string) {
	if cur == nil {
		return
	}
	f := strings.Fields(line)
	if len(f) == 0 {
		return
	}
	switch f[0] {
	case "reverse_proxy":
		for _, t := range f[1:] {
			if strings.HasPrefix(t, "@") || strings.HasPrefix(t, "/") {
				continue
			}
			if strings.Contains(t, ":") || strings.Contains(t, ".") {
				if cur.upstream == "" {
					cur.upstream = strings.Trim(t, `"'`)
				}
				break
			}
		}
	case "root":
		if len(f) >= 2 {
			cur.root = strings.Trim(f[len(f)-1], `"'`)
		}
	case "file_server":
		cur.static = true
	}
}

// parseCaddyfile 逐行解析 Caddyfile：支持全局选项块、站点块、嵌套块、
// 顶层 import（含通配符，相对路径基于当前文件所在目录）。
func parseCaddyfile(path string, out *[]caddySite, seen map[string]bool, depth int) {
	if depth > 4 {
		return
	}
	abs, err := filepath.Abs(path)
	if err != nil || seen[abs] {
		return
	}
	b, err := os.ReadFile(abs)
	if err != nil {
		return
	}
	seen[abs] = true
	dir := filepath.Dir(abs)

	var cur *caddySite
	brace := 0
	inGlobal := false

	for _, rawLine := range strings.Split(string(b), "\n") {
		line := rawLine
		if i := strings.Index(line, "#"); i >= 0 {
			line = line[:i]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		if inGlobal {
			brace += strings.Count(line, "{") - strings.Count(line, "}")
			if brace <= 0 {
				inGlobal = false
				brace = 0
			}
			continue
		}

		if cur == nil {
			// 顶层
			if strings.HasPrefix(line, "import ") {
				pat := strings.Trim(strings.TrimSpace(strings.TrimPrefix(line, "import ")), `"'`)
				if !filepath.IsAbs(pat) {
					pat = filepath.Join(dir, pat)
				}
				if strings.ContainsAny(pat, "*?[") {
					matches, _ := filepath.Glob(pat)
					sort.Strings(matches)
					for _, m := range matches {
						parseCaddyfile(m, out, seen, depth+1)
					}
				} else {
					parseCaddyfile(pat, out, seen, depth+1)
				}
				continue
			}
			if strings.HasSuffix(line, "{") {
				addr := strings.TrimSpace(strings.TrimSuffix(line, "{"))
				if addr == "" {
					inGlobal = true
					brace = 1
				} else {
					cur = &caddySite{hosts: parseSiteHosts(addr), source: abs}
					brace = 1
				}
			}
			continue
		}

		// 站点块内
		open := strings.Count(line, "{")
		close := strings.Count(line, "}")
		if open > 0 && strings.HasSuffix(line, "{") {
			brace += open - close
			continue
		}
		if close > 0 && open == 0 {
			brace -= close
			if brace <= 0 {
				if len(cur.hosts) > 0 {
					*out = append(*out, *cur)
				}
				cur = nil
				brace = 0
			}
			continue
		}
		parseCaddyDirective(cur, line)
	}
	if cur != nil && len(cur.hosts) > 0 {
		*out = append(*out, *cur)
	}
}

// flagValue 从命令行字符串里取 `--config <path>` / `--config=<path>`。
func flagValue(cmd, flag string) string {
	toks, err := splitCommand(cmd)
	if err != nil {
		toks = strings.Fields(cmd)
	}
	for i, t := range toks {
		if t == flag && i+1 < len(toks) {
			return toks[i+1]
		}
		if strings.HasPrefix(t, flag+"=") {
			return strings.TrimPrefix(t, flag+"=")
		}
	}
	return ""
}

// caddyConfigFiles 汇总本机所有值得解析的 Caddyfile。
func (a *App) caddyConfigFiles(snap *snapshot) []string {
	seen := map[string]bool{}
	var files []string
	add := func(p string) {
		p = strings.TrimSpace(strings.Trim(p, `"'`))
		if p == "" {
			return
		}
		if strings.HasPrefix(p, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				p = filepath.Join(home, p[2:])
			}
		}
		if !filepath.IsAbs(p) {
			return
		}
		if st, err := os.Stat(p); err != nil || st.IsDir() {
			return
		}
		if seen[p] {
			return
		}
		seen[p] = true
		files = append(files, p)
	}
	// 1) 运行中的 caddy 进程
	for _, p := range snap.procs {
		if exeBase(p.Command) == "caddy" {
			add(flagValue(p.Command, "--config"))
			add(flagValue(p.Command, "-config"))
		}
	}
	// 2) 已有 LaunchAgent 里引用的 Caddyfile（网关没跑时也能看到）
	for _, ag := range a.parsedAgents() {
		if strings.Contains(ag.Command, "caddy") {
			add(flagValue(ag.Command, "--config"))
			add(flagValue(ag.Command, "-config"))
		}
	}
	// 3) 约定的统一网关位置
	if home, err := os.UserHomeDir(); err == nil {
		add(filepath.Join(home, "WorkBuddy", "gateway", "Caddyfile"))
		add(filepath.Join(home, "gateway", "Caddyfile"))
	}
	// 4) 环境变量 PANEL_CADDYFILES（冒号分隔）
	for _, p := range filepath.SplitList(os.Getenv("PANEL_CADDYFILES")) {
		add(p)
	}
	sort.Strings(files)
	return files
}

// buildSites 解析全部 Caddyfile，按 host 去重（同一域名多份配置时优先正在生效的那份）。
func (a *App) buildSites(snap *snapshot) []Site {
	var raw []caddySite
	seen := map[string]bool{}
	for _, f := range a.caddyConfigFiles(snap) {
		parseCaddyfile(f, &raw, seen, 0)
	}
	var caddyCmds []string
	for _, p := range snap.procs {
		if exeBase(p.Command) == "caddy" {
			caddyCmds = append(caddyCmds, p.Command)
		}
	}
	served := func(source string) bool {
		for _, c := range caddyCmds {
			if strings.Contains(c, source) {
				return true
			}
		}
		return false
	}
	var out []Site
	idxByHost := map[string]int{}
	for _, cs := range raw {
		kind := "unknown"
		if cs.upstream != "" {
			kind = "reverse_proxy"
		} else if cs.static || cs.root != "" {
			kind = "static"
		}
		s := Site{Hosts: cs.hosts, Kind: kind, Upstream: cs.upstream, Root: cs.root, Source: cs.source, Served: served(cs.source)}
		if len(s.Hosts) > 0 {
			s.URL = "http://" + s.Hosts[0]
		}
		dup := -1
		for _, h := range s.Hosts {
			if i, ok := idxByHost[h]; ok {
				dup = i
				break
			}
		}
		if dup >= 0 {
			if s.Served && !out[dup].Served {
				out[dup] = s
			}
			continue
		}
		idx := len(out)
		out = append(out, s)
		for _, h := range s.Hosts {
			idxByHost[h] = idx
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if len(out[i].Hosts) == 0 || len(out[j].Hosts) == 0 {
			return false
		}
		return out[i].Hosts[0] < out[j].Hosts[0]
	})
	return out
}

func dialPort(addr string) int {
	addr = strings.TrimPrefix(addr, "http://")
	addr = strings.TrimPrefix(addr, "https://")
	if i := strings.LastIndex(addr, ":"); i >= 0 {
		p, _ := strconv.Atoi(addr[i+1:])
		return p
	}
	if p, err := strconv.Atoi(addr); err == nil {
		return p
	}
	return 0
}

// siteViews 给站点补上对应服务与目标可用性。
func (a *App) siteViews(svcs []Service, snap *snapshot) []Site {
	sites := a.buildSites(snap)
	byPort := map[int]string{}
	for _, svc := range svcs {
		if svc.Port > 0 {
			if _, ok := byPort[svc.Port]; !ok {
				byPort[svc.Port] = svc.Name
			}
		}
		pid, _ := a.findPID(svc, snap)
		if pid > 0 {
			for _, port := range treePorts(snap, pid) {
				if _, ok := byPort[port]; !ok {
					byPort[port] = svc.Name
				}
			}
		}
	}
	for i := range sites {
		s := &sites[i]
		switch s.Kind {
		case "reverse_proxy":
			port := dialPort(s.Upstream)
			if name, ok := byPort[port]; ok {
				s.Service = name
			}
			if port > 0 && port == a.port {
				s.BackendSelf = true
			}
			s.TargetOK = port > 0 && portOpen(port)
		case "static":
			if s.Root != "" {
				if st, err := os.Stat(s.Root); err == nil && st.IsDir() {
					s.TargetOK = true
				}
			}
		default:
			s.TargetOK = s.Served
		}
	}
	return sites
}

// siteHostForPort 找到反代到某端口（或静态站不适用）的 .local 域名，用于纳入服务时补 URL。
func (a *App) siteHostForPort(snap *snapshot, port int) string {
	if port <= 0 {
		return ""
	}
	for _, s := range a.buildSites(snap) {
		if s.Kind == "reverse_proxy" && dialPort(s.Upstream) == port {
			for _, h := range s.Hosts {
				if strings.HasSuffix(h, ".local") {
					return h
				}
			}
		}
	}
	return ""
}

// ---------- 局域网 IP 与 mDNS ----------

func lanIP() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	best, bestScore := "", -1
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		n := ifc.Name
		skip := false
		for _, pre := range []string{"utun", "awdl", "llw", "anpi", "lo", "ap", "gif", "stf", "vmenet", "XHC"} {
			if strings.HasPrefix(n, pre) {
				skip = true
				break
			}
		}
		if skip {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, ad := range addrs {
			ipnet, ok := ad.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipnet.IP.To4()
			if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() {
				continue
			}
			score := 10
			if ip4.IsPrivate() {
				score += 50
			}
			switch {
			case n == "en0":
				score += 100
			case n == "en1":
				score += 90
			case n == "en2":
				score += 80
			case n == "en3":
				score += 70
			case strings.HasPrefix(n, "en"):
				score += 60
			case n == "bridge0":
				score += 20
			}
			if score > bestScore {
				best, bestScore = ip4.String(), score
			}
		}
	}
	return best
}

type mdnsReg struct {
	PID      int
	IP       string
	Instance string
	Service  string
	Port     string
	Command  string
}

// /usr/bin/dns-sd -P <实例> _http._tcp local 80 <host> <ip>
var dnsSdRe = regexp.MustCompile(`\bdns-sd\s+-P\s+(\S+)\s+(\S+)\s+(\S+)\s+(\S+)\s+(\S+)\s+(\S+)`)

func mdnsRegistrations(snap *snapshot) map[string]mdnsReg {
	out := map[string]mdnsReg{}
	me := currentUsername()
	for _, p := range snap.procs {
		if p.User != me {
			continue
		}
		m := dnsSdRe.FindStringSubmatch(p.Command)
		if m == nil {
			continue
		}
		out[strings.ToLower(m[5])] = mdnsReg{
			PID: p.PID, IP: m[6], Instance: m[1], Service: m[2], Port: m[4], Command: p.Command,
		}
	}
	return out
}

// mdnsAgentLabel 找出托管某个 dns-sd 进程的 LaunchAgent（pid 相同或沿父进程链向上找）。
func mdnsAgentLabel(snap *snapshot, pid int, loaded map[string]int) string {
	if pid <= 0 || snap == nil {
		return ""
	}
	byPID := map[int]string{}
	for label, p := range loaded {
		if p <= 0 {
			continue
		}
		if old, ok := byPID[p]; ok && strings.Contains(old, "mdns") && !strings.Contains(label, "mdns") {
			continue
		}
		byPID[p] = label
	}
	seen := map[int]bool{}
	for cur := pid; cur > 0 && !seen[cur]; {
		if l, ok := byPID[cur]; ok {
			return l
		}
		seen[cur] = true
		p, ok := snap.byPID[cur]
		if !ok {
			break
		}
		cur = p.PPID
	}
	return ""
}

var (
	resolveMu    sync.Mutex
	resolveCache = map[string]resolveEntry{}
)

type resolveEntry struct {
	ips []string
	at  time.Time
}

func clearResolveCache() {
	resolveMu.Lock()
	resolveCache = map[string]resolveEntry{}
	resolveMu.Unlock()
}

func (a *App) resolveLocal(host string, fresh bool) []string {
	resolveMu.Lock()
	if e, ok := resolveCache[host]; ok && !fresh && time.Since(e.at) < 6*time.Second {
		ips := e.ips
		resolveMu.Unlock()
		return ips
	}
	resolveMu.Unlock()
	ips := a.lookupHostSystem(host)
	resolveMu.Lock()
	resolveCache[host] = resolveEntry{ips: ips, at: time.Now()}
	resolveMu.Unlock()
	return ips
}

func (a *App) lookupHostSystem(host string) []string {
	if runtime.GOOS == "darwin" {
		// 生产走带 2s 超时的 dscacheutil；注入 runner 时留给测试替身处理。
		var (
			out []byte
			err error
		)
		if a.cmd == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			out, err = exec.CommandContext(ctx, "dscacheutil", "-q", "host", "-a", "name", host).Output()
		} else {
			out, err = a.runner().Output("dscacheutil", "-q", "host", "-a", "name", host)
		}
		if err != nil {
			return nil
		}
		return parseDscache(out)
	}
	ips, err := net.LookupHost(host)
	if err != nil {
		return nil
	}
	return dedupeStrings(ips)
}

func parseDscache(out []byte) []string {
	var ips []string
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "ip_address:") {
			continue
		}
		ip := strings.TrimSpace(strings.TrimPrefix(line, "ip_address:"))
		v := net.ParseIP(ip)
		if v != nil && v.To4() != nil {
			ips = append(ips, ip)
		}
	}
	return dedupeStrings(ips)
}

func dedupeStrings(in []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// mdnsRecords 汇总「配置里的 .local 域名 ∪ 已注册的 dns-sd 域名」的 mDNS 状态。
func (a *App) mdnsRecords(sites []Site, snap *snapshot) []MdnsRecord {
	ip := lanIP()
	regs := mdnsRegistrations(snap)
	inConfig := map[string]bool{}
	seen := map[string]bool{}
	var hosts []string
	for _, s := range sites {
		for _, h := range s.Hosts {
			if strings.HasSuffix(h, ".local") {
				inConfig[h] = true
				if !seen[h] {
					seen[h] = true
					hosts = append(hosts, h)
				}
			}
		}
	}
	for h := range regs {
		if strings.HasSuffix(h, ".local") && !seen[h] {
			seen[h] = true
			hosts = append(hosts, h)
		}
	}
	sort.Strings(hosts)
	out := make([]MdnsRecord, 0, len(hosts))
	loaded := a.loadedAgents()
	for _, h := range hosts {
		rec := MdnsRecord{Host: h, InConfig: inConfig[h]}
		if r, ok := regs[h]; ok && pidAlive(r.PID) {
			rec.Registered = true
			rec.PID = r.PID
			rec.IP = r.IP
			rec.Instance = r.Instance
			rec.Service = r.Service
			rec.Port = r.Port
			rec.Command = r.Command
			rec.AgentLabel = mdnsAgentLabel(snap, r.PID, loaded)
		}
		// 未注册时不做系统解析：.local 未注册会让 dscacheutil 等上 5 秒超时，拖慢状态接口
		if rec.Registered {
			rec.Resolved = a.resolveLocal(h, false)
		}
		rec.Stale = rec.Registered && ip != "" && rec.IP != ip
		rec.OK = rec.Registered && !rec.Stale && len(rec.Resolved) > 0 && (ip == "" || containsString(rec.Resolved, rec.IP))
		out = append(out, rec)
	}
	return out
}

func isLocalHost(h string) bool {
	return strings.HasSuffix(h, ".local") && len(h) > len(".local") &&
		regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*\.local$`).MatchString(h)
}

// waitMdns 等待域名重新注册：测试可注入 waitMdnsFn，生产走 waitMdnsReg。
func (a *App) waitMdns(host, ip string, oldPID int, timeout time.Duration) (mdnsReg, bool) {
	if a.waitMdnsFn != nil {
		return a.waitMdnsFn(host, ip, oldPID, timeout)
	}
	return waitMdnsReg(host, ip, oldPID, timeout)
}

// waitMdnsReg 轮询等待 host 的 mDNS 注册生效（IP 正确、进程存活且 PID 已变化）。
func waitMdnsReg(host, ip string, oldPID int, timeout time.Duration) (mdnsReg, bool) {
	deadline := time.Now().Add(timeout)
	for {
		regs := mdnsRegistrations(takeSnapshot())
		if r, ok := regs[host]; ok && pidAlive(r.PID) && r.IP == ip && (oldPID == 0 || r.PID != oldPID) {
			return r, true
		}
		if !time.Now().Before(deadline) {
			return mdnsReg{}, false
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// kickstartAgent 让 launchd 重启指定 LaunchAgent（-k 会先结束旧实例再拉起）。
func (a *App) kickstartAgent(label string) error {
	out, err := a.runner().CombinedOutput("launchctl", "kickstart", "-k", guiDomain()+"/"+label)
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("%s", msg)
	}
	return nil
}

// mdnsRefresh 刷新 .local 域名的 mDNS 注册（host 为空表示全部）：
//   - 已注册且 IP 等于当前局域网 IP：跳过（force=true 时强制重新注册）
//   - 由 LaunchAgent 托管：用 launchctl kickstart -k 重启整个作业，等它按当前 IP 重新注册
//   - 其他情况：结束旧 dns-sd 后由面板拉起新的 dns-sd，日志写 dataDir/logs/mdns.log
func (a *App) mdnsRefresh(host string, force bool) (string, error) {
	ip := lanIP()
	if ip == "" {
		return "", fmt.Errorf("找不到本机局域网 IP")
	}
	snap := takeSnapshot()
	sites := a.buildSites(snap)
	var hosts []string
	seen := map[string]bool{}
	for _, s := range sites {
		for _, h := range s.Hosts {
			if strings.HasSuffix(h, ".local") && !seen[h] {
				seen[h] = true
				hosts = append(hosts, h)
			}
		}
	}
	sort.Strings(hosts)
	if host != "" {
		host = strings.ToLower(strings.TrimSpace(host))
		if !isLocalHost(host) {
			return "", fmt.Errorf("不是合法的 .local 域名：%s", host)
		}
		hosts = []string{host}
	}
	if len(hosts) == 0 {
		clearResolveCache()
		return "没有 .local 域名需要刷新", nil
	}

	regs := mdnsRegistrations(snap)
	loaded := a.loadedAgents()
	var msgs []string
	for _, h := range hosts {
		r, ok := regs[h]
		alive := ok && pidAlive(r.PID)
		if alive && r.IP == ip && !force {
			msgs = append(msgs, h+" 已是最新（"+ip+"）")
			continue
		}
		oldIP := ""
		if ok {
			oldIP = r.IP
		}
		agent := ""
		if alive {
			agent = mdnsAgentLabel(snap, r.PID, loaded)
		}
		if agent != "" {
			if err := a.kickstartAgent(agent); err != nil {
				msgs = append(msgs, h+" 刷新失败：launchctl kickstart "+agent+"："+err.Error())
				continue
			}
			newReg, okNew := a.waitMdns(h, ip, r.PID, 5*time.Second)
			if !okNew {
				msgs = append(msgs, h+" 刷新失败：LaunchAgent "+agent+" 未在预期时间内重新注册")
				continue
			}
			clearResolveCache()
			switch {
			case oldIP != "" && oldIP != ip:
				msgs = append(msgs, h+" 已刷新（"+oldIP+" → "+ip+"，由 "+agent+" 自动重启，新 PID "+strconv.Itoa(newReg.PID)+"）")
			case force:
				msgs = append(msgs, h+" 已重新注册（"+ip+"，由 "+agent+" 自动重启，新 PID "+strconv.Itoa(newReg.PID)+"）")
			default:
				msgs = append(msgs, h+" 已刷新（"+ip+"）")
			}
			continue
		}
		// 非 launchd 托管：结束旧进程，再由面板拉起 dns-sd
		if alive {
			if p, err := os.FindProcess(r.PID); err == nil {
				p.Signal(syscall.SIGTERM)
			}
			deadline := time.Now().Add(1 * time.Second)
			for pidAlive(r.PID) && time.Now().Before(deadline) {
				time.Sleep(100 * time.Millisecond)
			}
			if pidAlive(r.PID) {
				if p, err := os.FindProcess(r.PID); err == nil {
					p.Signal(syscall.SIGKILL)
				}
				time.Sleep(100 * time.Millisecond)
			}
		}
		if err := a.startMdns(h, ip); err != nil {
			msgs = append(msgs, h+" 刷新失败："+err.Error())
			continue
		}
		_, okNew := a.waitMdns(h, ip, 0, 2*time.Second)
		clearResolveCache()
		switch {
		case !okNew:
			msgs = append(msgs, h+" 已提交注册但尚未生效，请稍后再看状态或查看日志")
		case oldIP != "" && oldIP != ip:
			msgs = append(msgs, h+" 已刷新（"+oldIP+" → "+ip+"）")
		case force:
			msgs = append(msgs, h+" 已重新注册（"+ip+"）")
		default:
			msgs = append(msgs, h+" 已注册 → "+ip)
		}
	}
	clearResolveCache()
	regs = mdnsRegistrations(takeSnapshot())
	for _, h := range hosts {
		if r, ok := regs[h]; ok && r.IP == ip && pidAlive(r.PID) {
			msgs = append(msgs, h+" 解析："+strings.Join(a.resolveLocal(h, true), "/"))
		}
	}
	a.invalidateDiscovery()
	return strings.Join(msgs, "；"), nil
}

// mdnsLog 返回指定域名的 mDNS 日志：优先托管该 dns-sd 的 LaunchAgent 日志，
// 否则回退到面板补注册时写的 dataDir/logs/mdns.log。同时返回日志来源路径。
func (a *App) mdnsLog(host string) (string, string) {
	panelLog := filepath.Join(a.logDir(), "mdns.log")
	if host != "" {
		snap := takeSnapshot()
		if r, ok := mdnsRegistrations(snap)[host]; ok && pidAlive(r.PID) {
			label := mdnsAgentLabel(snap, r.PID, a.loadedAgents())
			if label != "" {
				for _, ag := range a.parsedAgents() {
					if ag.Label == label && ag.LogPath != "" {
						return a.tailPath(ag.LogPath, 100), ag.LogPath
					}
				}
			}
		}
	}
	return a.tailPath(panelLog, 100), panelLog
}

func (a *App) startMdns(host, ip string) error {
	if runtime.GOOS != "darwin" {
		return fmt.Errorf("仅 macOS 支持 dns-sd")
	}
	if err := os.MkdirAll(a.logDir(), 0o755); err != nil {
		return err
	}
	logf, err := os.OpenFile(filepath.Join(a.logDir(), "mdns.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	inst := host
	if i := strings.Index(inst, "."); i > 0 {
		inst = inst[:i]
	}
	cmd := exec.Command("/usr/bin/dns-sd", "-P", inst, "_http._tcp", "local", "80", host, ip)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Stdout = logf
	cmd.Stderr = logf
	if err := cmd.Start(); err != nil {
		logf.Close()
		return err
	}
	go func() {
		cmd.Wait()
		logf.Close()
	}()
	return nil
}
