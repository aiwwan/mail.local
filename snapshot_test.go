// 合成进程快照测试：不依赖真实机器上的进程，覆盖快照/站点/mDNS 组合逻辑。
package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func snapOf(procs []Proc, ports map[int][]int) *snapshot {
	s := &snapshot{procs: procs, byPID: map[int]Proc{}, kids: map[int][]int{}, ports: ports}
	if s.ports == nil {
		s.ports = map[int][]int{}
	}
	for _, p := range procs {
		s.byPID[p.PID] = p
		s.kids[p.PPID] = append(s.kids[p.PPID], p.PID)
	}
	return s
}

func TestSnapshotTreeStatsAndPorts(t *testing.T) {
	s := snapOf([]Proc{
		{PID: 100, PPID: 1, CPU: 1.24, RSSMB: 10.04},
		{PID: 101, PPID: 100, CPU: 0.5, RSSMB: 2.5},
		{PID: 102, PPID: 101, CPU: 0.3, RSSMB: 1.25},
		{PID: 200, PPID: 1, CPU: 9, RSSMB: 99},
	}, map[int][]int{100: {8080}, 101: {80}, 102: {80, 443}})
	desc := s.descendants(100)
	if len(desc) != 2 {
		t.Fatalf("descendants(100)=%v, want 2 nodes", desc)
	}
	cpu, mem, n := s.treeStats(100)
	if cpu != 2.0 || mem != 13.8 || n != 3 { // round1(2.04)=2.0, round1(13.79)=13.8
		t.Fatalf("treeStats = (%v,%v,%d), want (2.0,13.8,3)", cpu, mem, n)
	}
	ports := treePorts(s, 100)
	if len(ports) != 3 || ports[0] != 80 || ports[1] != 443 || ports[2] != 8080 {
		t.Fatalf("treePorts = %v, want [80 443 8080]", ports)
	}
	// 真实快照可用（只读探测），应包含当前进程自身
	real := takeSnapshot()
	if _, ok := real.byPID[os.Getpid()]; !ok {
		// 在某些沙箱里 ps 可能被裁剪，至少保证结构非 nil
		if real.byPID == nil || real.kids == nil || real.ports == nil {
			t.Fatalf("takeSnapshot returned uninitialized snapshot")
		}
	}
}

func TestSiteViewsAndMdnsFromSnapshot(t *testing.T) {
	ex := newFakeRunner()
	a := newTestApp(t, ex)
	caddyPath := filepath.Join(a.dataDir, "Caddyfile")
	content := "blog.local {\n\treverse_proxy 127.0.0.1:18080\n}\nstatic.local {\n\troot * " + a.dataDir + "\n\tfile_server\n}\n"
	if err := os.WriteFile(caddyPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PANEL_CADDYFILES", caddyPath)

	// 造一个正在运行的 caddy 进程 + dns-sd 进程；mDNS 代理映射到当前进程以便通过 pidAlive
	snap := snapOf([]Proc{
		{PID: 300, PPID: 1, User: currentUsername(), Command: "caddy run --config " + caddyPath + " --adapter caddyfile"},
		{PID: os.Getpid(), PPID: 1, User: currentUsername(), Command: "/usr/bin/dns-sd -P blog _http._tcp local 80 blog.local 192.168.5.35"},
	}, map[int][]int{300: {18090}})
	a.snapFn = func() *snapshot { return snap }
	svcs := []Service{{Name: "mangago", Command: "x", Port: 18080}}
	sites := a.siteViews(svcs, snap)
	if len(sites) != 2 {
		t.Fatalf("sites = %d, want 2: %+v", len(sites), sites)
	}
	var blog, static *Site
	for i := range sites {
		if sites[i].Hosts[0] == "blog.local" {
			blog = &sites[i]
		}
		if sites[i].Hosts[0] == "static.local" {
			static = &sites[i]
		}
	}
	if blog == nil || !blog.Served || blog.Service != "mangago" || blog.Upstream != "127.0.0.1:18080" {
		t.Fatalf("blog site view wrong: %+v", blog)
	}
	if static == nil || !static.TargetOK || static.Kind != "static" {
		t.Fatalf("static site view wrong: %+v", static)
	}

	// mDNS：dns-sd 进程 + loadedAgents(pid) 映射到 agent label
	ex.loaded["local.blog.mdns"] = os.Getpid()
	mdns := a.mdnsRecords(sites, snap)
	var blogMd *MdnsRecord
	for i := range mdns {
		if mdns[i].Host == "blog.local" {
			blogMd = &mdns[i]
		}
	}
	if blogMd == nil || !blogMd.Registered || blogMd.AgentLabel != "local.blog.mdns" || blogMd.IP != "192.168.5.35" {
		t.Fatalf("blog mdns record wrong: %+v", blogMd)
	}

	// mdnsRefresh(force)：由 LaunchAgent 托管 → kickstart -k 并等待新注册
	pid := spawnSleep(t)
	ex.nextPid = pid
	var sawOldPID int
	a.waitMdnsFn = func(host, ip string, oldPID int, timeout time.Duration) (mdnsReg, bool) {
		sawOldPID = oldPID
		return mdnsReg{PID: pid, IP: ip}, true
	}
	msg, err := a.mdnsRefresh("blog.local", true)
	if err != nil || !strings.Contains(msg, "已重新注册") || !strings.Contains(msg, "local.blog.mdns") {
		t.Fatalf("mdnsRefresh: msg=%q err=%v", msg, err)
	}
	if sawOldPID != os.Getpid() {
		t.Fatalf("waitMdns oldPID = %d, want %d", sawOldPID, os.Getpid())
	}
	if ex.countCalls("launchctl kickstart -k") < 1 {
		t.Fatalf("expected kickstart -k call: %v", ex.calls)
	}
}

func TestDiscoverAndServiceViewsFromSnapshot(t *testing.T) {
	ex := newFakeRunner()
	a := newTestApp(t, ex)
	me := currentUsername()
	snap := snapOf([]Proc{
		{PID: 400, PPID: 1, User: me, Etime: 120, CPU: 2, RSSMB: 15, Command: "/usr/bin/python3 /opt/tools/bot.py --serve"},
		{PID: 401, PPID: 400, User: me, Etime: 100, CPU: 0.5, RSSMB: 5, Command: "/bin/sh /opt/tools/wrap.sh"},
	}, nil)

	// serviceViews：按 Match 命中外部进程并汇总进程树资源
	svcs := []Service{{Name: "bot", Command: "python3 /opt/tools/bot.py", Match: "/opt/tools/bot.py", Port: 0}}
	views := a.serviceViews(svcs, snap)
	if len(views) != 1 || !views[0].Running || views[0].PID != 400 || views[0].ManagedBy != "external" || views[0].NProc != 2 {
		t.Fatalf("serviceViews wrong: %+v", views)
	}
	if views[0].CPU <= 0 || views[0].MemMB != 20 {
		t.Fatalf("serviceViews stats wrong: cpu=%v mem=%v", views[0].CPU, views[0].MemMB)
	}

	// discover：未登记脚本进程应成为候选（已登记的 bot 进程树被排除）
	got := a.discover(svcs, snap, true)
	// 顶层 bot 被登记服务 Match 排除，子 shell 因父进程也在候选被折叠或排除；结果不包含 400
	for _, c := range got {
		if c.PID == 400 || c.PID == 401 {
			t.Fatalf("registered process leaked into discovered: %+v", c)
		}
	}
	// 换一个未登记脚本进程，应被识别
	snap2 := snapOf([]Proc{
		{PID: 500, PPID: 1, User: me, Etime: 300, CPU: 1, RSSMB: 8, Command: "/usr/bin/python3 /opt/tools/other.py"},
	}, map[int][]int{500: {18090}})
	got = a.discover(svcs, snap2, true)
	if len(got) != 1 || got[0].PID != 500 || !strings.Contains(got[0].Reason, "监听端口") || got[0].Name != "other" {
		t.Fatalf("discover wrong: %+v", got)
	}
}

func TestImportLaunchAgentWithEmptySnapshot(t *testing.T) {
	ex := newFakeRunner()
	a := newTestApp(t, ex)
	plist := filepath.Join(a.launchAgentsDir(), "local.demo.plist")
	body := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>local.demo</string>
<key>ProgramArguments</key><array><string>/usr/bin/python3</string><string>/opt/demo.py</string></array>
<key>RunAtLoad</key><true/>
<key>KeepAlive</key><false/>
</dict></plist>`
	if err := os.WriteFile(plist, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	ex.loaded["local.demo"] = 0 // 已加载但未运行
	svc, msg, err := a.importLaunchAgent("local.demo")
	if err != nil || svc.Name != "demo" || svc.Label != "local.demo" || !strings.Contains(msg, "已纳入管理") {
		t.Fatalf("import: svc=%+v msg=%q err=%v", svc, msg, err)
	}
	if svcs := a.loadServices(); len(svcs) != 1 || svcs[0].Label != "local.demo" {
		t.Fatalf("services.json not updated: %+v", svcs)
	}
	if _, _, err := a.importLaunchAgent("local.demo"); err == nil {
		t.Fatalf("duplicate import should fail")
	}
	ags := a.launchAgents(a.loadServices(), &snapshot{})
	if len(ags) != 1 || !ags[0].Imported {
		t.Fatalf("launchAgents list wrong: %+v", ags)
	}
}
