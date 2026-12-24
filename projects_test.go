package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestServiceProject(t *testing.T) {
	run := serviceProject(ServiceView{
		Service: Service{Name: "demo", Autostart: true, KeepAlive: true, Port: 8080},
		Running: true, PID: 4321, ManagedBy: "launchd", CPU: 1.5, MemMB: 12.25,
	})
	if run.ID != "service:demo" || run.Tone != "on" || !run.Running || run.PID != 4321 || run.Process != "launchd 托管" {
		t.Fatalf("running service project wrong: %+v", run)
	}
	if !run.Autostart || !run.KeepAlive || !run.CanAutostart || !run.CanKeepAlive {
		t.Fatalf("service toggles should be editable: %+v", run)
	}
	stop := serviceProject(ServiceView{Service: Service{Name: "demo"}})
	if stop.Tone != "off" || stop.Running || stop.PID != 0 || stop.Status != "已停止" {
		t.Fatalf("stopped service project wrong: %+v", stop)
	}
}

func TestReadAgentKeepAlive(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name     string
		body     string
		value    bool
		editable bool
	}{
		{"missing", `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>Label</key><string>x</string></dict></plist>`, false, true},
		{"true", `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>Label</key><string>x</string><key>KeepAlive</key><true/></dict></plist>`, true, true},
		{"false", `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>Label</key><string>x</string><key>KeepAlive</key><false/></dict></plist>`, false, true},
		{"dict", `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>Label</key><string>x</string><key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict></dict></plist>`, true, false},
	}
	for _, c := range cases {
		p := filepath.Join(dir, c.name+".plist")
		if err := os.WriteFile(p, []byte(c.body), 0o644); err != nil {
			t.Fatal(err)
		}
		v, ok := readAgentKeepAlive(realRunner{}, p)
		if v != c.value || ok != c.editable {
			t.Errorf("%s: got (%v,%v), want (%v,%v)", c.name, v, ok, c.value, c.editable)
		}
	}
}

func TestSiteProjectCapability(t *testing.T) {
	a := &App{dataDir: t.TempDir()}
	host := "demo-unmanaged.local"
	prefs := SitePrefs{Agents: map[string]string{}, Autostart: map[string]bool{host: true}, KeepAlive: map[string]bool{host: true}}
	// 没有 mDNS LaunchAgent：旧的兜底标记也不能让开关变为可用
	p := a.siteProject(Site{Hosts: []string{host}, Kind: "mdns_only"}, host, MdnsRecord{Host: host, Registered: true}, nil, nil, prefs)
	if p.CanAutostart || p.CanKeepAlive || p.Autostart || p.KeepAlive {
		t.Fatalf("no-agent site must not expose autostart/keepalive: %+v", p)
	}
	if p.AutostartHint == "" || p.KeepAliveHint == "" {
		t.Fatalf("disabled toggles need hints: %+v", p)
	}
	// 映射的 agent plist 不存在：同样视为不可用
	prefs.Agents[host] = "ghost.agent"
	p = a.siteProject(Site{Hosts: []string{host}, Kind: "mdns_only"}, host, MdnsRecord{Host: host, Registered: true}, nil, nil, prefs)
	if p.CanAutostart || p.CanKeepAlive {
		t.Fatalf("missing plist agent must not expose autostart/keepalive: %+v", p)
	}
}
