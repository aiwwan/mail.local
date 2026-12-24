package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestParseCaddyfile(t *testing.T) {
	dir := t.TempDir()
	sitesDir := filepath.Join(dir, "sites.d")
	if err := os.MkdirAll(sitesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	main := `# 注释
{
	auto_https off
	log {
		output file /tmp/x.log
	}
}

import ` + sitesDir + `/*.caddy
`
	blog := `http://blog.local {
	encode gzip zstd
	root * /tmp/blog/dist
	file_server
	@html path *.html /
	header @html Cache-Control "no-cache"
}
`
	manga := `# manga
http://manga.local {
	encode gzip
	reverse_proxy 127.0.0.1:8080
}

http://192.168.5.2 {
	reverse_proxy 127.0.0.1:8080
}
`
	os.WriteFile(filepath.Join(dir, "Caddyfile"), []byte(main), 0o644)
	os.WriteFile(filepath.Join(sitesDir, "blog.caddy"), []byte(blog), 0o644)
	os.WriteFile(filepath.Join(sitesDir, "manga.caddy"), []byte(manga), 0o644)

	var got []caddySite
	parseCaddyfile(filepath.Join(dir, "Caddyfile"), &got, map[string]bool{}, 0)
	if len(got) != 3 {
		t.Fatalf("got %d sites, want 3: %+v", len(got), got)
	}
	byHost := map[string]caddySite{}
	for _, s := range got {
		byHost[s.hosts[0]] = s
	}
	if s := byHost["blog.local"]; len(s.hosts) != 1 || s.root != "/tmp/blog/dist" || !s.static || s.upstream != "" {
		t.Errorf("blog site parsed wrong: %+v", s)
	}
	if s := byHost["manga.local"]; s.upstream != "127.0.0.1:8080" || s.static {
		t.Errorf("manga site parsed wrong: %+v", s)
	}
	if s := byHost["192.168.5.2"]; s.upstream != "127.0.0.1:8080" {
		t.Errorf("ip site parsed wrong: %+v", s)
	}
}

func TestParseSiteHosts(t *testing.T) {
	cases := map[string][]string{
		"http://blog.local":          {"blog.local"},
		"https://Manga.Local:8443":   {"manga.local"},
		"blog.local, www.blog.local": {"blog.local", "www.blog.local"},
		"http://192.168.5.2":         {"192.168.5.2"},
	}
	for in, want := range cases {
		got := parseSiteHosts(in)
		if len(got) != len(want) {
			t.Errorf("parseSiteHosts(%q)=%v want %v", in, got, want)
			continue
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("parseSiteHosts(%q)=%v want %v", in, got, want)
			}
		}
	}
}

func TestDialPort(t *testing.T) {
	cases := map[string]int{"127.0.0.1:8080": 8080, "http://127.0.0.1:3000": 3000, "localhost:80": 80, "8080": 8080, "bad": 0}
	for in, want := range cases {
		if got := dialPort(in); got != want {
			t.Errorf("dialPort(%q)=%d want %d", in, got, want)
		}
	}
}

func TestMdnsRegistrations(t *testing.T) {
	snap := &snapshot{procs: []Proc{
		{PID: 648, User: currentUsername(), Command: "/usr/bin/dns-sd -P manga _http._tcp local 80 manga.local 192.168.5.35"},
		{PID: 663, User: currentUsername(), Command: "/usr/bin/dns-sd -P blog _http._tcp local 80 blog.local 192.168.5.2"},
	}}
	regs := mdnsRegistrations(snap)
	if r, ok := regs["manga.local"]; !ok || r.IP != "192.168.5.35" || r.PID != 648 {
		t.Errorf("manga.local reg = %+v, %v", r, ok)
	}
	if r, ok := regs["blog.local"]; !ok || r.IP != "192.168.5.2" {
		t.Errorf("blog.local reg = %+v, %v", r, ok)
	}
	if r := regs["manga.local"]; r.Instance != "manga" || r.Service != "_http._tcp" || r.Port != "80" || !strings.Contains(r.Command, "dns-sd -P manga") {
		t.Errorf("manga.local details = %+v", r)
	}
}

func TestMdnsAgentLabel(t *testing.T) {
	procs := []Proc{
		{PID: 800, PPID: 1},   // 脚本 exec dns-sd，pid 与 agent 一致
		{PID: 600, PPID: 1},   // 网关 mdns-sync 守护进程
		{PID: 700, PPID: 600}, // 它的子 dns-sd
		{PID: 900, PPID: 1},   // 面板直接拉起，无 agent
	}
	snap := &snapshot{procs: procs, byPID: map[int]Proc{}}
	for _, p := range procs {
		snap.byPID[p.PID] = p
	}
	loaded := map[string]int{"local.main.mdns": 800, "local.gateway.mdns": 600}
	if got := mdnsAgentLabel(snap, 800, loaded); got != "local.main.mdns" {
		t.Errorf("self pid -> %q", got)
	}
	if got := mdnsAgentLabel(snap, 700, loaded); got != "local.gateway.mdns" {
		t.Errorf("child pid -> %q", got)
	}
	if got := mdnsAgentLabel(snap, 900, loaded); got != "" {
		t.Errorf("unmanaged pid -> %q", got)
	}
}

func TestMdnsRecordsOKAndStale(t *testing.T) {
	self := os.Getpid()
	snap := &snapshot{procs: []Proc{
		{PID: self, User: currentUsername(), Command: "/usr/bin/dns-sd -P manga _http._tcp local 80 manga.local 10.0.0.9"},
	}}
	sites := []Site{{Hosts: []string{"manga.local"}, Kind: "reverse_proxy", Upstream: "127.0.0.1:8080"}}
	app := &App{}
	recs := app.mdnsRecords(sites, snap)
	if len(recs) != 1 {
		t.Fatalf("records = %+v", recs)
	}
	// 是否 stale 取决于本机实际局域网 IP；只要注册记录被正确读取即可
	r := recs[0]
	if !r.Registered || r.IP != "10.0.0.9" || r.PID != self || !r.InConfig {
		t.Errorf("record = %+v", r)
	}
	if r.Stale && r.OK {
		t.Errorf("stale record should never be OK: %+v", r)
	}
}

func TestParseDscache(t *testing.T) {
	out := `name: manga.local
ip_address: 192.168.5.35
ip_address: 192.168.5.35
ip_address: fe80::1
`
	ips := parseDscache([]byte(out))
	if len(ips) != 1 || ips[0] != "192.168.5.35" {
		t.Errorf("parseDscache=%v", ips)
	}
}

func TestIsLocalHost(t *testing.T) {
	for _, h := range []string{"blog.local", "manga.local"} {
		if !isLocalHost(h) {
			t.Errorf("%s should be valid", h)
		}
	}
	for _, h := range []string{"local", ".local", "../x.local", "a.b/c.local", "example.com"} {
		if isLocalHost(h) {
			t.Errorf("%s should be invalid", h)
		}
	}
}

func TestValidName(t *testing.T) {
	for _, n := range []string{"my-web", "博客 服务", "my_agent.v2", "a"} {
		if !validName(n) {
			t.Errorf("%q should be valid", n)
		}
	}
	for _, n := range []string{"", "../x", "a/b", `a\b`, "-lead", strings.Repeat("x", 65), "a..b"} {
		if validName(n) {
			t.Errorf("%q should be invalid", n)
		}
	}
}

func TestShellJoinRoundTrip(t *testing.T) {
	args := []string{"/usr/bin/python3", "/path/with space/app.py", "--name", "a b", "it's", ""}
	joined := shellJoin(args)
	if needsShell(joined) {
		t.Errorf("joined should not need shell: %s", joined)
	}
	back, err := splitCommand(joined)
	if err != nil {
		t.Fatalf("splitCommand(%q): %v", joined, err)
	}
	if len(back) != len(args) {
		t.Fatalf("roundtrip = %v", back)
	}
	for i := range args {
		if back[i] != args[i] {
			t.Errorf("arg[%d]=%q want %q (joined %q)", i, back[i], args[i], joined)
		}
	}
}

func TestNameFromLabel(t *testing.T) {
	cases := map[string]string{
		"local.mangago":        "mangago",
		"local.manga.caddy":    "manga-caddy",
		"local.blog.mdns":      "blog-mdns",
		"com.wxcli.watch-bark": "wxcli-watch-bark",
		"sh.brew.sunshine":     "sh-brew-sunshine",
	}
	for in, want := range cases {
		if got := nameFromLabel(in); got != want {
			t.Errorf("nameFromLabel(%q)=%q want %q", in, got, want)
		}
	}
}

func TestSlugifyUnicode(t *testing.T) {
	if got := slugify("我的 服务!"); got != "我的-服务" {
		t.Errorf("slugify chinese = %q", got)
	}
	if got := slugify("my web"); got != "my-web" {
		t.Errorf("slugify ascii = %q", got)
	}
}

func TestTailPath(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "big.log")
	var b strings.Builder
	b.WriteString("head\n")
	for i := 0; i < 20000; i++ {
		b.WriteString("line-0123456789-0123456789-0123456789\n")
	}
	b.WriteString("last-line\n")
	os.WriteFile(p, []byte(b.String()), 0o644)
	app := &App{}
	tail := app.tailPath(p, 3)
	lines := strings.Split(tail, "\n")
	if len(lines) != 3 || lines[2] != "last-line" {
		t.Errorf("tail = %q", tail)
	}
	if strings.Contains(tail, "head") {
		t.Errorf("tail should not contain head: %q", tail[:40])
	}
	if got := app.tailPath(filepath.Join(dir, "nope.log"), 5); !strings.Contains(got, "暂无日志") {
		t.Errorf("missing file = %q", got)
	}
	empty := filepath.Join(dir, "empty.log")
	os.WriteFile(empty, nil, 0o644)
	if got := app.tailPath(empty, 5); !strings.Contains(got, "为空") {
		t.Errorf("empty = %q", got)
	}
}

func TestParseLaunchAgentPlist(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("plutil 仅在 macOS 可用")
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "local.demo.plist")
	content := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key><string>local.demo</string>
	<key>ProgramArguments</key>
	<array>
		<string>/bin/bash</string>
		<string>/Users/x/my scripts/demo.sh</string>
	</array>
	<key>EnvironmentVariables</key><dict><key>FOO</key><string>bar</string></dict>
	<key>RunAtLoad</key><true/>
	<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
	<key>StandardOutPath</key><string>/tmp/demo.out.log</string>
	<key>StandardErrorPath</key><string>/tmp/demo.err.log</string>
</dict>
</plist>`
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	ag, ok := parseLaunchAgentPlist(realRunner{}, p)
	if !ok {
		t.Fatal("parse failed")
	}
	if ag.Label != "local.demo" || !ag.Autostart || !ag.KeepAlive || ag.LogPath != "/tmp/demo.out.log" {
		t.Errorf("agent = %+v", ag)
	}
	if ag.Command != "/bin/bash '/Users/x/my scripts/demo.sh'" {
		t.Errorf("command = %q", ag.Command)
	}
	args, err := splitCommand(ag.Command)
	if err != nil || len(args) != 2 || args[1] != "/Users/x/my scripts/demo.sh" {
		t.Errorf("command roundtrip = %v, %v", args, err)
	}
	if ag.Env["FOO"] != "bar" {
		t.Errorf("env = %v", ag.Env)
	}
}

func TestPlistUsesCustomLabelAndLogPath(t *testing.T) {
	app := &App{dataDir: "/tmp/panel"}
	svc := Service{Name: "mangago", Command: "/opt/x/mangago", Cwd: "/opt/x",
		Label: "local.mangago", LogPath: "/tmp/mangago.log", Autostart: true, KeepAlive: true}
	xml := app.plistXML(svc)
	for _, want := range []string{"<string>local.mangago</string>", "<string>/tmp/mangago.log</string>"} {
		if !strings.Contains(xml, want) {
			t.Errorf("plist missing %q\n%s", want, xml)
		}
	}
	if strings.Contains(xml, "com.macmini.panel.mangago") {
		t.Errorf("custom label should not be replaced by default label\n%s", xml)
	}
}
