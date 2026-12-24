// 统一「项目」视图：把接入的网站（.local 域名）与脚本/服务都当成一个整体对象，
// 每个项目一张卡片，统一给出：运行状态、进程与资源占用（PID/CPU/内存）、
// 开机自启、崩溃拉起、以及启停控制所需的标识（id/kind/host/service）。
package main

import (
	"os"
	"path/filepath"
	"runtime"
	"sort"
)

type Project struct {
	ID           string  `json:"id"`
	Kind         string  `json:"kind"` // site | service
	Name         string  `json:"name"`
	KindLabel    string  `json:"kind_label"` // 网站 | 服务
	Tone         string  `json:"tone"`       // on | warn | off
	Status       string  `json:"status"`
	Running      bool    `json:"running"`
	PID          int     `json:"pid,omitempty"`
	Process      string  `json:"process,omitempty"`
	CPU          float64 `json:"cpu"`
	MemMB        float64 `json:"mem_mb"`
	NProc        int     `json:"nproc,omitempty"`
	Autostart    bool    `json:"autostart"`
	KeepAlive    bool    `json:"keep_alive"`
	CanAutostart bool    `json:"can_autostart"`
	CanKeepAlive bool    `json:"can_keep_alive"`
	// 开关不可用时的原因（给前端做灰色禁用态与提示）
	AutostartHint string `json:"autostart_hint,omitempty"`
	KeepAliveHint string `json:"keepalive_hint,omitempty"`
	URL           string `json:"url,omitempty"`
	Host          string `json:"host,omitempty"`
	Service       string `json:"service,omitempty"`
	BackendSelf   bool   `json:"backend_self,omitempty"`
	Port          int    `json:"port,omitempty"`
	PortOpen      bool   `json:"port_open,omitempty"`
}

var managedLabels = map[string]string{
	"launchd":  "launchd 托管",
	"direct":   "面板拉起",
	"external": "外部进程",
}

func serviceProject(v ServiceView) Project {
	p := Project{
		ID:           "service:" + v.Name,
		Kind:         "service",
		Name:         v.Name,
		KindLabel:    "服务",
		Running:      v.Running,
		Autostart:    v.Autostart,
		KeepAlive:    v.KeepAlive,
		CanAutostart: runtime.GOOS == "darwin",
		CanKeepAlive: runtime.GOOS == "darwin",
		URL:          v.URL,
		Port:         v.Port,
		PortOpen:     v.PortOpen,
	}
	if runtime.GOOS != "darwin" {
		// 非 macOS 没有 launchd：面板只能直接拉起进程，原项目不具备自启/崩溃拉起能力
		p.Autostart, p.KeepAlive = false, false
		p.AutostartHint = "当前系统没有 launchd，不支持开机自启"
		p.KeepAliveHint = "当前系统没有 launchd，不支持崩溃拉起"
	}
	if v.Running {
		p.Tone, p.Status = "on", "运行中"
		p.PID, p.CPU, p.MemMB, p.NProc = v.PID, v.CPU, v.MemMB, v.NProc
		p.Process = managedLabels[v.ManagedBy]
		if p.Process == "" {
			p.Process = "运行中"
		}
	} else {
		p.Tone, p.Status = "off", "已停止"
		p.Process = "未运行"
	}
	return p
}

func (a *App) siteProject(s Site, host string, md MdnsRecord, views map[string]ServiceView, snap *snapshot, prefs SitePrefs) Project {
	p := Project{
		ID:        "site:" + host,
		Kind:      "site",
		Name:      host,
		KindLabel: "网站",
		Host:      host,
		URL:       s.URL,
		Autostart: s.Autostart,
	}
	if p.URL == "" {
		p.URL = "http://" + host
	}
	agent := s.Agent
	if agent == "" {
		agent = a.resolveSiteAgent(host, md.AgentLabel, prefs.Agents)
	}
	plist := ""
	if agent != "" {
		plist = filepath.Join(a.launchAgentsDir(), agent+".plist")
	}
	switch {
	case runtime.GOOS != "darwin":
		// 非 macOS 无法用 launchd 托管 mDNS 域名
		p.Autostart, p.KeepAlive = false, false
		p.AutostartHint = "当前系统没有 launchd，不支持开机自启"
		p.KeepAliveHint = "当前系统没有 launchd，不支持崩溃拉起"
	case plist == "" || fileMissing(plist):
		// 没有 mDNS LaunchAgent（例如手工 dns-sd 注册、或 agent 文件已删除）：
		// 原项目不具备自启/崩溃拉起能力，两个开关置灰禁用
		p.Autostart, p.KeepAlive = false, false
		p.AutostartHint = "该域名没有 mDNS LaunchAgent，不支持开机自启"
		p.KeepAliveHint = "该域名没有 mDNS LaunchAgent，不支持崩溃拉起"
	default:
		p.CanAutostart = true
		keep, editable := readAgentKeepAlive(a.runner(), plist)
		p.KeepAlive, p.CanKeepAlive = keep, editable
		if !editable {
			p.KeepAliveHint = "该 mDNS LaunchAgent 的 KeepAlive 是条件配置，面板不支持直接改写"
		}
	}

	var beView *ServiceView
	if s.BackendSelf {
		p.BackendSelf = true
	} else if s.Service != "" {
		p.Service = s.Service
		if v, ok := views[s.Service]; ok {
			vv := v
			beView = &vv
		}
	}

	// 站点健康：Caddy 加载配置 + 目标可用（静态目录存在 / 上游后端在跑）+ 域名已注册。
	healthy := true
	if s.Kind != "mdns_only" {
		if !s.Served {
			healthy = false
		}
		switch {
		case p.BackendSelf:
		case p.Service != "":
			if beView == nil || !beView.Running {
				healthy = false
			}
		default:
			if !s.TargetOK {
				healthy = false
			}
		}
	}
	mdUp := md.Registered
	p.Running = mdUp
	up := mdUp && healthy
	switch {
	case s.Kind == "mdns_only":
		switch {
		case md.OK:
			p.Tone, p.Status = "on", "运行中"
		case mdUp:
			p.Tone, p.Status = "warn", "域名异常"
		default:
			p.Tone, p.Status = "off", "已停止"
		}
	case up && md.OK:
		p.Tone, p.Status = "on", "运行中"
	case up:
		p.Tone, p.Status = "warn", "域名解析异常"
	case mdUp:
		p.Tone, p.Status = "warn", "部分异常"
	default:
		p.Tone, p.Status = "off", "已停止"
	}

	// 右侧 PID 与 CPU/内存仪表盘显示实际承载该项目的进程：
	// 面板自身（main.local）→ 后端服务进程（manga.local）→ mDNS 注册进程（静态站）。
	switch {
	case p.BackendSelf:
		pid := os.Getpid()
		p.PID = pid
		p.Process = "面板自身"
		p.CPU, p.MemMB, p.NProc = snap.treeStats(pid)
	case beView != nil:
		p.Process = "后端 " + p.Service
		if beView.Running {
			p.PID = beView.PID
			p.CPU, p.MemMB, p.NProc = beView.CPU, beView.MemMB, beView.NProc
		}
	default:
		p.Process = "mDNS 注册"
		if md.PID > 0 && pidAlive(md.PID) {
			p.PID = md.PID
			p.CPU, p.MemMB, p.NProc = snap.treeStats(md.PID)
		}
	}
	return p
}

// buildProjects 汇总所有项目：网站（.local 站点 + 仅 mDNS 注册的域名）在前，服务在后，各自按名称排序。
func (a *App) buildProjects(views []ServiceView, sites []Site, mdns []MdnsRecord, snap *snapshot) []Project {
	prefs := a.loadSitePrefs()
	viewByName := map[string]ServiceView{}
	for _, v := range views {
		viewByName[v.Name] = v
	}
	mdByHost := map[string]MdnsRecord{}
	for _, m := range mdns {
		mdByHost[m.Host] = m
	}
	siteProjects := []Project{}
	seen := map[string]bool{}
	for _, s := range sites {
		host := ""
		for _, h := range s.Hosts {
			if isLocalHost(h) {
				host = h
				break
			}
		}
		if host == "" {
			continue // 仅 IP 直连配置不进项目列表，保留在折叠区
		}
		seen[host] = true
		siteProjects = append(siteProjects, a.siteProject(s, host, mdByHost[host], viewByName, snap, prefs))
	}
	for _, m := range mdns {
		if seen[m.Host] || !isLocalHost(m.Host) {
			continue
		}
		seen[m.Host] = true
		s := Site{Hosts: []string{m.Host}, Kind: "mdns_only", URL: "http://" + m.Host}
		siteProjects = append(siteProjects, a.siteProject(s, m.Host, m, viewByName, snap, prefs))
	}
	sort.SliceStable(siteProjects, func(i, j int) bool { return siteProjects[i].Name < siteProjects[j].Name })

	svcProjects := make([]Project, 0, len(views))
	for _, v := range views {
		svcProjects = append(svcProjects, serviceProject(v))
	}
	sort.SliceStable(svcProjects, func(i, j int) bool { return svcProjects[i].Name < svcProjects[j].Name })
	return append(siteProjects, svcProjects...)
}

// fileMissing 判断路径是否存在（不存在或不可读都视为缺失）。
func fileMissing(path string) bool {
	_, err := os.Stat(path)
	return err != nil
}
