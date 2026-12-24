// 已有 LaunchAgent 的解析、展示与纳入管理。
//
// 本机已有的 ~/Library/LaunchAgents/*.plist（如 local.mangago、local.manga.caddy、
// local.blog.mdns、com.wxcli.* 等）不需要重写一遍配置：面板直接读取它们，
// 纳入管理时保留原 label、原日志路径，只把登记写进 services.json，
// 之后启停/编辑都是操作同一份 plist。
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type LaunchAgent struct {
	Label     string            `json:"label"`
	Plist     string            `json:"plist"`
	Command   string            `json:"command"`
	Cwd       string            `json:"cwd,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	Autostart bool              `json:"autostart"`
	KeepAlive bool              `json:"keep_alive"`
	LogPath   string            `json:"log_path,omitempty"`
	Loaded    bool              `json:"loaded"`
	Running   bool              `json:"running"`
	PID       int               `json:"pid,omitempty"`
	Imported  bool              `json:"imported"`
	CPU       float64           `json:"cpu"`
	MemMB     float64           `json:"mem_mb"`
	NProc     int               `json:"nproc"`
}

func (a *App) launchAgentsDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Library", "LaunchAgents")
}

// shellQuote 给单个参数加引号，保证 shellJoin 的结果能被 splitCommand 还原。
func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	if !strings.ContainsAny(s, " \t\n'\"\\$&|;<>()*?[]{}`~#!") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func shellJoin(args []string) string {
	parts := make([]string, len(args))
	for i, s := range args {
		parts[i] = shellQuote(s)
	}
	return strings.Join(parts, " ")
}

// parseLaunchAgentPlist 用系统自带的 plutil 把 plist 转成 JSON 再解析，
// 兼容 XML 与二进制 plist。
func parseLaunchAgentPlist(ex commandRunner, path string) (LaunchAgent, bool) {
	out, err := ex.Output("plutil", "-convert", "json", "-o", "-", path)
	if err != nil || len(out) == 0 {
		return LaunchAgent{}, false
	}
	var p struct {
		Label                string            `json:"Label"`
		ProgramArguments     []string          `json:"ProgramArguments"`
		Program              string            `json:"Program"`
		WorkingDirectory     string            `json:"WorkingDirectory"`
		EnvironmentVariables map[string]string `json:"EnvironmentVariables"`
		RunAtLoad            bool              `json:"RunAtLoad"`
		KeepAlive            json.RawMessage   `json:"KeepAlive"`
		StandardOutPath      string            `json:"StandardOutPath"`
		StandardErrorPath    string            `json:"StandardErrorPath"`
	}
	if json.Unmarshal(out, &p) != nil || p.Label == "" {
		return LaunchAgent{}, false
	}
	args := p.ProgramArguments
	if len(args) == 0 && p.Program != "" {
		args = []string{p.Program}
	}
	if len(args) == 0 {
		return LaunchAgent{}, false
	}
	keep := false
	switch strings.TrimSpace(string(p.KeepAlive)) {
	case "", "null", "false", "{}":
		keep = false
	default:
		keep = true // true 或 {SuccessfulExit:false} 等字典形式都视为崩溃拉起
	}
	logPath := p.StandardOutPath
	if logPath == "" {
		logPath = p.StandardErrorPath
	}
	env := p.EnvironmentVariables
	if len(env) == 0 {
		env = nil
	}
	return LaunchAgent{
		Label:     p.Label,
		Plist:     path,
		Command:   shellJoin(args),
		Cwd:       p.WorkingDirectory,
		Env:       env,
		Autostart: p.RunAtLoad,
		KeepAlive: keep,
		LogPath:   logPath,
	}, true
}

// nameFromLabel 把 launchd label 变成面板里的服务名：
//
//	local.mangago          -> mangago
//	local.manga.caddy      -> manga-caddy
//	com.wxcli.watch-bark   -> wxcli-watch-bark
//	sh.brew.sunshine       -> sh-brew-sunshine
func nameFromLabel(label string) string {
	s := strings.TrimSpace(label)
	for _, p := range []string{"local.", "com.macmini.panel."} {
		if strings.HasPrefix(s, p) {
			s = strings.TrimPrefix(s, p)
			break
		}
	}
	if strings.HasPrefix(s, "com.") {
		s = strings.TrimPrefix(s, "com.")
	}
	s = strings.ReplaceAll(s, ".", "-")
	s = slugify(s)
	if s == "" {
		s = "service"
	}
	return s
}

// loadedAgents 一次 `launchctl list` 拿到全部已加载 agent 的 (label -> pid)，
// pid 为 0 表示已加载但当前没有进程。
func (a *App) loadedAgents() map[string]int {
	res := map[string]int{}
	out, err := a.runner().Output("launchctl", "list")
	if err != nil {
		return res
	}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		pid, _ := atoiSafe(f[0])
		label := strings.Join(f[2:], " ")
		res[label] = pid
	}
	return res
}

func atoiSafe(s string) (int, error) {
	n := 0
	neg := false
	for i, r := range s {
		if i == 0 && r == '-' {
			neg = true
			continue
		}
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("not a number: %q", s)
		}
		n = n*10 + int(r-'0')
	}
	if neg {
		n = -n
	}
	return n, nil
}

func (a *App) invalidateAgents() {
	a.agentMu.Lock()
	a.agentAt = time.Time{}
	a.agentMu.Unlock()
}

// parsedAgents 读取并缓存 ~/Library/LaunchAgents 下的 plist（静态信息，缓存 20 秒）。
func (a *App) parsedAgents() []LaunchAgent {
	a.agentMu.Lock()
	if a.agentData != nil && time.Since(a.agentAt) < 20*time.Second {
		data := a.agentData
		a.agentMu.Unlock()
		return data
	}
	a.agentMu.Unlock()

	entries, _ := filepath.Glob(filepath.Join(a.launchAgentsDir(), "*.plist"))
	sort.Strings(entries)
	out := []LaunchAgent{}
	for _, p := range entries {
		ag, ok := parseLaunchAgentPlist(a.runner(), p)
		if !ok {
			continue
		}
		// 面板自己托管的（com.macmini.panel、com.macmini.panel.*）不在这里重复展示
		if ag.Label == "com.macmini.panel" || strings.HasPrefix(ag.Label, "com.macmini.panel.") {
			continue
		}
		out = append(out, ag)
	}
	a.agentMu.Lock()
	a.agentAt = time.Now()
	a.agentData = out
	a.agentMu.Unlock()
	return out
}

// launchAgents 返回带运行状态/资源占用的 LaunchAgent 列表，并标出是否已纳入面板。
func (a *App) launchAgents(svcs []Service, snap *snapshot) []LaunchAgent {
	parsed := a.parsedAgents()
	loaded := a.loadedAgents()
	imported := map[string]bool{}
	for _, s := range svcs {
		if s.Label != "" {
			imported[s.Label] = true
		}
	}
	out := make([]LaunchAgent, 0, len(parsed))
	for _, ag := range parsed {
		pid, isLoaded := loaded[ag.Label]
		ag.Loaded = isLoaded
		if pid > 0 && pidAlive(pid) {
			ag.Running = true
			ag.PID = pid
			ag.CPU, ag.MemMB, ag.NProc = snap.treeStats(pid)
		}
		ag.Imported = imported[ag.Label]
		out = append(out, ag)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Imported != out[j].Imported {
			return !out[i].Imported
		}
		if out[i].Running != out[j].Running {
			return out[i].Running
		}
		return out[i].Label < out[j].Label
	})
	return out
}

// importLaunchAgent 把一个已有 LaunchAgent 纳入面板管理：
// 保留原 label / 原 plist / 原日志路径，只写 services.json。
func (a *App) importLaunchAgent(label string) (Service, string, error) {
	label = strings.TrimSpace(label)
	if label == "" {
		return Service{}, "缺少 label", fmt.Errorf("empty label")
	}
	svcs := a.loadServices()
	for _, s := range svcs {
		if s.Label == label {
			return Service{}, "已经纳入过了：" + s.Name, fmt.Errorf("already imported")
		}
	}
	a.invalidateAgents()
	snap := takeSnapshot()
	var ag *LaunchAgent
	for _, x := range a.launchAgents(svcs, snap) {
		if x.Label == label {
			xx := x
			ag = &xx
			break
		}
	}
	if ag == nil {
		return Service{}, "找不到这个 LaunchAgent（可能已被删除）", fmt.Errorf("not found")
	}
	name := nameFromLabel(ag.Label)
	existing := map[string]bool{}
	for _, s := range svcs {
		existing[s.Name] = true
	}
	base := name
	for i := 2; existing[name]; i++ {
		name = fmt.Sprintf("%s-%d", base, i)
	}
	svc := Service{
		Name:      name,
		Group:     "服务",
		Desc:      fmt.Sprintf("从已有 LaunchAgent 纳入（%s），保留原 label 与原日志路径", ag.Label),
		Command:   ag.Command,
		Cwd:       ag.Cwd,
		Env:       ag.Env,
		Autostart: ag.Autostart,
		KeepAlive: ag.KeepAlive,
		Label:     ag.Label,
		LogPath:   ag.LogPath,
		Source:    "launchagent",
	}
	if ag.Running {
		if ports := treePorts(snap, ag.PID); len(ports) > 0 {
			svc.Port = ports[0]
			svc.Group = "Web 服务"
		}
	}
	if svc.Port > 0 {
		if host := a.siteHostForPort(snap, svc.Port); host != "" {
			svc.URL = "http://" + host
			svc.Group = "Web 服务"
		}
	}
	svcs = append(svcs, svc)
	if err := a.saveServices(svcs); err != nil {
		return Service{}, "", err
	}
	a.invalidateDiscovery()
	return svc, fmt.Sprintf("已纳入管理：%s（label %s，可在面板里改名/改分组/启停）", name, ag.Label), nil
}
