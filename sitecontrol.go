// 网站站点的启停与开机自启管理。
//
// 网站项目只代表「域名本身」：Caddy 路由 + mDNS 域名注册（LaunchAgent 里的
// dns-sd）。上游后端（如 mangago）是独立的服务项目，由服务卡片单独启停，
// 这里不再联动它：
//   - 启动：注册域名（需要时加载对应的 mDNS LaunchAgent）
//   - 停止：卸载该域名的 mDNS LaunchAgent / 终止残留 dns-sd（不影响后端）
//   - 重启：kickstart -k 重新注册域名
//   - 开机自启：launchctl disable/enable 持久化控制该 mDNS agent 的登录自启
//   - 崩溃拉起：改写该 mDNS agent plist 的 KeepAlive（改前备份 .panel.bak）
//
// 没有 mDNS LaunchAgent 的域名（手工 dns-sd 注册、或 agent 已被删除）原项目
// 不具备开机自启/崩溃拉起能力：对应开关在项目视图里置灰禁用，API 也会拒绝。
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type SitePrefs struct {
	Agents map[string]string `json:"agents,omitempty"` // host -> 托管该域名 mDNS 的 LaunchAgent label
	// 旧版本给「没有 LaunchAgent 的域名」保存的兜底标记，现已废弃：
	// 没有 agent 的域名不具备开机自启/崩溃拉起能力，开关会置灰禁用。
	Autostart map[string]bool `json:"autostart,omitempty"`
	KeepAlive map[string]bool `json:"keep_alive,omitempty"`
}

// capabilityError 表示该项目/域名本身不具备这项能力（如没有 LaunchAgent），
// HTTP 层据此返回 409 而不是 500。
type capabilityError struct{ msg string }

func (e capabilityError) Error() string { return e.msg }

func unsupported(format string, args ...any) error {
	return capabilityError{msg: fmt.Sprintf(format, args...)}
}

func (a *App) sitePrefsPath() string { return filepath.Join(a.dataDir, "sites.json") }

func (a *App) loadSitePrefs() SitePrefs {
	p := SitePrefs{}
	if b, err := os.ReadFile(a.sitePrefsPath()); err == nil {
		_ = json.Unmarshal(b, &p)
	}
	if p.Agents == nil {
		p.Agents = map[string]string{}
	}
	if p.Autostart == nil {
		p.Autostart = map[string]bool{}
	}
	if p.KeepAlive == nil {
		p.KeepAlive = map[string]bool{}
	}
	return p
}

func (a *App) saveSitePrefs(p SitePrefs) error {
	b, _ := json.MarshalIndent(p, "", "  ")
	tmp := a.sitePrefsPath() + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, a.sitePrefsPath())
}

// parseDisabledAgents 解析 `launchctl print-disabled gui/<uid>` 的 disabled services 段。
func parseDisabledAgents(out string) map[string]bool {
	res := map[string]bool{}
	re := regexp.MustCompile(`"([^"]+)"\s*=>\s*(disabled|enabled|true|false)`)
	for _, m := range re.FindAllStringSubmatch(out, -1) {
		res[m[1]] = m[2] == "disabled" || m[2] == "true"
	}
	return res
}

func disabledAgents() map[string]bool {
	out, err := exec.Command("launchctl", "print-disabled", guiDomain()).Output()
	if err != nil {
		return map[string]bool{}
	}
	return parseDisabledAgents(string(out))
}

// resolveSiteAgent 找出域名对应的 mDNS LaunchAgent label：
// 运行中的进程归属 → 已保存映射 → 按约定 local.<实例>.mdns 在 LaunchAgents 目录里找。
func (a *App) resolveSiteAgent(host, runningLabel string, saved map[string]string) string {
	if runningLabel != "" {
		return runningLabel
	}
	if l := saved[host]; l != "" {
		return l
	}
	inst := host
	if i := strings.Index(inst, "."); i > 0 {
		inst = inst[:i]
	}
	for _, c := range []string{"local." + inst + ".mdns", inst + ".mdns", "local." + host + ".mdns"} {
		if st, err := os.Stat(filepath.Join(a.launchAgentsDir(), c+".plist")); err == nil && !st.IsDir() {
			return c
		}
	}
	return ""
}

// applySiteControls 给站点补上：托管 mDNS 的 LaunchAgent、开机自启状态、上游是否为面板自身。
func (a *App) applySiteControls(sites []Site, mdns []MdnsRecord, svcs []Service) []Site {
	disabled := disabledAgents()
	prefs := a.loadSitePrefs()
	changed := false
	agentByHost := map[string]string{}
	for _, r := range mdns {
		if r.AgentLabel != "" {
			agentByHost[r.Host] = r.AgentLabel
		}
	}
	for i := range sites {
		s := &sites[i]
		host := ""
		for _, h := range s.Hosts {
			if strings.HasSuffix(h, ".local") {
				host = h
				break
			}
		}
		if host == "" {
			continue
		}
		agent := a.resolveSiteAgent(host, agentByHost[host], prefs.Agents)
		if agent != "" {
			s.Agent = agent
			if prefs.Agents[host] != agent {
				prefs.Agents[host] = agent
				changed = true
			}
		}
		// 只有存在 mDNS LaunchAgent 的域名才谈得上开机自启；没有 agent 一律视为关闭
		auto := false
		if agent != "" {
			if _, err := os.Stat(filepath.Join(a.launchAgentsDir(), agent+".plist")); err == nil {
				auto = !disabled[agent]
			}
		}
		s.Autostart = auto
	}
	if changed {
		a.mu.Lock()
		_ = a.saveSitePrefs(prefs)
		a.mu.Unlock()
	}
	return sites
}

type siteCtl struct {
	host  string
	site  *Site
	md    MdnsRecord
	svc   *Service
	agent string
	ip    string
}

// siteCtl 解析一个 .local 站点的当前控制信息（不要求域名当前在线）。
func (a *App) siteCtl(host string) (*siteCtl, error) {
	host = strings.ToLower(strings.TrimSpace(host))
	if !isLocalHost(host) {
		return nil, fmt.Errorf("不是合法的 .local 域名：%s", host)
	}
	svcs := a.loadServices()
	snap := takeSnapshot()
	sites := a.siteViews(svcs, snap)
	mdns := a.mdnsRecords(sites, snap)
	var site *Site
	for i := range sites {
		for _, h := range sites[i].Hosts {
			if h == host {
				s := sites[i]
				site = &s
				break
			}
		}
	}
	var md MdnsRecord
	found := false
	for _, r := range mdns {
		if r.Host == host {
			md = r
			found = true
			break
		}
	}
	if site == nil && !found {
		return nil, fmt.Errorf("没有这个 .local 站点：%s", host)
	}
	prefs := a.loadSitePrefs()
	agent := a.resolveSiteAgent(host, md.AgentLabel, prefs.Agents)
	if agent != "" && prefs.Agents[host] != agent {
		prefs.Agents[host] = agent
		a.mu.Lock()
		_ = a.saveSitePrefs(prefs)
		a.mu.Unlock()
	}
	c := &siteCtl{host: host, site: site, md: md, agent: agent, ip: lanIP()}
	if site != nil && site.Service != "" {
		if svc, _, ok := findService(svcs, site.Service); ok {
			c.svc = &svc
		}
	}
	return c, nil
}

func (a *App) stopSiteDomain(c *siteCtl) (string, error) {
	if runtime.GOOS != "darwin" {
		return "", fmt.Errorf("仅 macOS 支持管理 mDNS")
	}
	oldPID := c.md.PID
	stopped := false
	if c.agent != "" {
		if _, loaded := loadedAgents()[c.agent]; loaded {
			if err := runCmd("launchctl", "bootout", guiDomain()+"/"+c.agent); err == nil {
				stopped = true
			}
		}
	}
	// 兜底：非 LaunchAgent 托管或 bootout 未带走进程时，终止残留的 dns-sd
	if oldPID > 0 && pidAlive(oldPID) {
		if p, err := os.FindProcess(oldPID); err == nil {
			p.Signal(syscall.SIGTERM)
		}
		for i := 0; i < 10 && pidAlive(oldPID); i++ {
			time.Sleep(100 * time.Millisecond)
		}
		if pidAlive(oldPID) {
			if p, err := os.FindProcess(oldPID); err == nil {
				p.Signal(syscall.SIGKILL)
			}
		}
		stopped = true
	}
	// 再检查一次：可能 bootout 之后又有残留
	if r, ok := mdnsRegistrations(takeSnapshot())[c.host]; ok && pidAlive(r.PID) {
		if p, err := os.FindProcess(r.PID); err == nil {
			p.Signal(syscall.SIGTERM)
		}
		stopped = true
	}
	clearResolveCache()
	a.invalidateDiscovery()
	if !stopped {
		return "域名本来就没在注册", nil
	}
	if c.agent != "" {
		return "域名已停止（已卸载 " + c.agent + "）", nil
	}
	return "域名已停止", nil
}

func (a *App) startSiteDomain(c *siteCtl) (string, error) {
	if runtime.GOOS != "darwin" {
		return "", fmt.Errorf("仅 macOS 支持管理 mDNS")
	}
	if c.ip == "" {
		return "", fmt.Errorf("找不到本机局域网 IP")
	}
	if c.md.Registered && !c.md.Stale && c.md.OK {
		return c.host + " 域名已在线", nil
	}
	oldPID := c.md.PID
	if c.agent != "" {
		plist := filepath.Join(a.launchAgentsDir(), c.agent+".plist")
		if _, err := os.Stat(plist); err != nil {
			return "", fmt.Errorf("找不到 %s 的 plist：%s", c.agent, plist)
		}
		disabled := disabledAgents()[c.agent]
		if disabled {
			_ = runCmd("launchctl", "enable", guiDomain()+"/"+c.agent)
		}
		if _, loaded := loadedAgents()[c.agent]; loaded {
			_ = runCmd("launchctl", "kickstart", "-k", guiDomain()+"/"+c.agent)
		} else {
			if err := runCmd("launchctl", "bootstrap", guiDomain(), plist); err != nil {
				if disabled {
					_ = runCmd("launchctl", "disable", guiDomain()+"/"+c.agent)
				}
				return "", fmt.Errorf("启动 %s 失败：%v", c.agent, err)
			}
			_ = runCmd("launchctl", "kickstart", guiDomain()+"/"+c.agent)
		}
		// 手动启动不改变「开机自启关闭」的状态
		if disabled {
			_ = runCmd("launchctl", "disable", guiDomain()+"/"+c.agent)
		}
		clearResolveCache()
		a.invalidateDiscovery()
		if _, ok := waitMdnsReg(c.host, c.ip, oldPID, 5*time.Second); !ok {
			return "已提交启动，但域名尚未注册成功，稍后查看状态或 mDNS 日志", nil
		}
		return "域名已注册 → " + c.ip, nil
	}
	if err := a.startMdns(c.host, c.ip); err != nil {
		return "", err
	}
	clearResolveCache()
	a.invalidateDiscovery()
	if _, ok := waitMdnsReg(c.host, c.ip, oldPID, 2*time.Second); !ok {
		return "已提交注册，稍后生效", nil
	}
	return "域名已注册 → " + c.ip, nil
}

func (a *App) restartSiteDomain(c *siteCtl) (string, error) {
	if runtime.GOOS != "darwin" {
		return "", fmt.Errorf("仅 macOS 支持管理 mDNS")
	}
	if c.agent != "" {
		if _, loaded := loadedAgents()[c.agent]; loaded {
			oldPID := c.md.PID
			if err := runCmd("launchctl", "kickstart", "-k", guiDomain()+"/"+c.agent); err != nil {
				return "", err
			}
			clearResolveCache()
			a.invalidateDiscovery()
			if _, ok := waitMdnsReg(c.host, c.ip, oldPID, 5*time.Second); !ok {
				return "域名已重载，但尚未重新注册，稍后查看状态", nil
			}
			return "域名已重新注册 → " + c.ip, nil
		}
	}
	// 没有 LaunchAgent 的域名（面板直接拉起的 dns-sd）：先结束当前注册进程，
	// 再重新注册，重启才是真的重来一遍，而不是直接返回「已在线」。
	if c.md.PID > 0 && pidAlive(c.md.PID) {
		if p, err := os.FindProcess(c.md.PID); err == nil {
			p.Signal(syscall.SIGTERM)
			for i := 0; i < 12 && pidAlive(c.md.PID); i++ {
				time.Sleep(100 * time.Millisecond)
			}
			if pidAlive(c.md.PID) {
				p.Signal(syscall.SIGKILL)
			}
		}
		clearResolveCache()
		a.invalidateDiscovery()
		time.Sleep(150 * time.Millisecond)
	}
	fresh, err := a.siteCtl(c.host)
	if err == nil {
		c = fresh
	}
	return a.startSiteDomain(c)
}

// siteAction 对网站项目执行 start / stop / restart：只操作域名与 mDNS 注册，
// 上游后端是独立的服务项目，由服务卡片单独控制。
func (a *App) siteAction(host, action string) (string, error) {
	c, err := a.siteCtl(host)
	if err != nil {
		return "", err
	}
	switch action {
	case "start":
		return a.startSiteDomain(c)
	case "stop":
		m, err := a.stopSiteDomain(c)
		if err != nil {
			return "", err
		}
		if c.site != nil && c.site.BackendSelf {
			if m != "" {
				m += "；"
			}
			m += "面板自身保持运行（127.0.0.1:" + strconv.Itoa(a.port) + "）"
		}
		return m, nil
	case "restart":
		return a.restartSiteDomain(c)
	default:
		return "", fmt.Errorf("未知操作：%s", action)
	}
}

// setSiteAutostart 打开/关闭网站项目的开机自启：只作用于域名 mDNS 的 LaunchAgent，
// 不联动上游后端服务（后端作为独立项目有自己的自启开关）。
func (a *App) setSiteAutostart(host string, value bool) (string, error) {
	c, err := a.siteCtl(host)
	if err != nil {
		return "", err
	}
	if runtime.GOOS != "darwin" {
		return "", unsupported("仅 macOS 支持管理 mDNS")
	}
	if c.agent == "" || fileMissing(filepath.Join(a.launchAgentsDir(), c.agent+".plist")) {
		return "", unsupported("%s 没有 mDNS LaunchAgent，不支持开机自启", c.host)
	}
	if value {
		if err := runCmd("launchctl", "enable", guiDomain()+"/"+c.agent); err != nil {
			return "", err
		}
		if _, loaded := loadedAgents()[c.agent]; !loaded {
			plist := filepath.Join(a.launchAgentsDir(), c.agent+".plist")
			if err := runCmd("launchctl", "bootstrap", guiDomain(), plist); err != nil {
				a.invalidateDiscovery()
				return c.host + " 已开启开机自启，但立即启动失败：" + err.Error(), nil
			}
			_ = runCmd("launchctl", "kickstart", guiDomain()+"/"+c.agent)
			clearResolveCache()
			a.invalidateDiscovery()
			return c.host + " 已开启开机自启并启动", nil
		}
		a.invalidateDiscovery()
		return c.host + " 已开启开机自启", nil
	}
	if err := runCmd("launchctl", "disable", guiDomain()+"/"+c.agent); err != nil {
		return "", err
	}
	a.invalidateDiscovery()
	return c.host + " 已关闭开机自启（当前运行不受影响）", nil
}

// readAgentKeepAlive 读取 mDNS LaunchAgent plist 的 KeepAlive：
// 返回 (是否开启, 是否可编辑)。字典形式的条件 KeepAlive 视为开启但不可直接改写。
func readAgentKeepAlive(plist string) (value bool, editable bool) {
	out, err := exec.Command("plutil", "-convert", "json", "-o", "-", plist).Output()
	if err != nil || len(out) == 0 {
		return false, false
	}
	var m map[string]any
	if json.Unmarshal(out, &m) != nil {
		return false, false
	}
	raw, ok := m["KeepAlive"]
	if !ok || raw == nil {
		return false, true
	}
	if b, isBool := raw.(bool); isBool {
		return b, true
	}
	return true, false
}

// setSiteKeepAlive 打开/关闭网站项目的崩溃拉起：改写该域名 mDNS agent 的
// KeepAlive 并重载 agent；首次改写前保留 <plist>.panel.bak 备份。
func (a *App) setSiteKeepAlive(host string, value bool) (string, error) {
	c, err := a.siteCtl(host)
	if err != nil {
		return "", err
	}
	if runtime.GOOS != "darwin" {
		return "", unsupported("仅 macOS 支持管理 mDNS")
	}
	if c.agent == "" || fileMissing(filepath.Join(a.launchAgentsDir(), c.agent+".plist")) {
		return "", unsupported("%s 没有 mDNS LaunchAgent，不支持崩溃拉起", c.host)
	}
	plist := filepath.Join(a.launchAgentsDir(), c.agent+".plist")
	cur, editable := readAgentKeepAlive(plist)
	if !editable {
		return "", unsupported("%s 的 KeepAlive 是条件配置，面板不支持直接改写", c.agent)
	}
	if cur == value {
		if value {
			return c.host + " 的崩溃拉起已经是开启状态", nil
		}
		return c.host + " 的崩溃拉起已经是关闭状态", nil
	}
	old, err := os.ReadFile(plist)
	if err != nil {
		return "", err
	}
	bak := plist + ".panel.bak"
	if _, e := os.Stat(bak); os.IsNotExist(e) {
		if err := os.WriteFile(bak, old, 0o644); err != nil {
			return "", fmt.Errorf("备份 %s 失败：%v", plist, err)
		}
	}
	flag := "NO"
	if value {
		flag = "YES"
	}
	if err := runCmd("plutil", "-replace", "KeepAlive", "-bool", flag, plist); err != nil {
		if err2 := runCmd("plutil", "-insert", "KeepAlive", "-bool", flag, plist); err2 != nil {
			os.WriteFile(plist, old, 0o644)
			return "", fmt.Errorf("改写 %s 失败：%v", c.agent, err)
		}
	}
	if err := runCmd("plutil", "-lint", plist); err != nil {
		os.WriteFile(plist, old, 0o644)
		return "", fmt.Errorf("改写后 plist 校验失败，已还原：%v", err)
	}
	if _, loaded := loadedAgents()[c.agent]; loaded {
		_ = runCmd("launchctl", "bootout", guiDomain()+"/"+c.agent)
		if err := runCmd("launchctl", "bootstrap", guiDomain(), plist); err != nil {
			return "", fmt.Errorf("配置已写入，但重新加载 %s 失败：%v", c.agent, err)
		}
		_ = runCmd("launchctl", "kickstart", guiDomain()+"/"+c.agent)
		clearResolveCache()
	}
	a.invalidateDiscovery()
	if value {
		return c.host + " 已开启崩溃拉起（" + c.agent + "）", nil
	}
	return c.host + " 已关闭崩溃拉起（" + c.agent + "）", nil
}
