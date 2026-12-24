// 控制面测试：注入 fakeRunner 与临时 HOME，不触碰真实 launchd/plist。
// 覆盖 5 个项目的核心语义：服务启停/重启、域名启停/重启、开机自启、崩溃拉起。
package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// fakeRunner 模拟 launchctl 状态机，plutil 落到临时文件上的真实实现。
type fakeRunner struct {
	mu            sync.Mutex
	calls         []string
	loaded        map[string]int // label -> pid（0 表示已加载但未运行）
	disabled      map[string]bool
	nextPid       int
	killOnBootout bool
}

func newFakeRunner() *fakeRunner {
	return &fakeRunner{loaded: map[string]int{}, disabled: map[string]bool{}}
}

func (f *fakeRunner) logCall(name string, args []string) {
	f.calls = append(f.calls, strings.TrimSpace(name+" "+strings.Join(args, " ")))
}

func (f *fakeRunner) countCalls(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func labelOf(arg string) string {
	if i := strings.LastIndex(arg, "/"); i >= 0 {
		return arg[i+1:]
	}
	return arg
}

func (f *fakeRunner) Output(name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	f.logCall(name, args)
	f.mu.Unlock()
	switch name {
	case "launchctl":
		if len(args) == 0 {
			return nil, fmt.Errorf("launchctl: no args")
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		switch args[0] {
		case "print":
			if len(args) < 2 {
				return nil, fmt.Errorf("print: no label")
			}
			label := labelOf(args[1])
			pid, ok := f.loaded[label]
			if !ok {
				return nil, fmt.Errorf("Could not find service %q", label)
			}
			out := "state = running\n"
			if pid > 0 {
				out += fmt.Sprintf("pid = %d\n", pid)
			}
			return []byte(out), nil
		case "list":
			labels := make([]string, 0, len(f.loaded))
			for l := range f.loaded {
				labels = append(labels, l)
			}
			sort.Strings(labels)
			var b strings.Builder
			for _, l := range labels {
				fmt.Fprintf(&b, "%d\t0\t%s\n", f.loaded[l], l)
			}
			return []byte(b.String()), nil
		case "print-disabled":
			var b strings.Builder
			b.WriteString("disabled services = {\n")
			labels := make([]string, 0, len(f.disabled))
			for l := range f.disabled {
				labels = append(labels, l)
			}
			sort.Strings(labels)
			for _, l := range labels {
				state := "enabled"
				if f.disabled[l] {
					state = "disabled"
				}
				fmt.Fprintf(&b, "\t%q => %s\n", l, state)
			}
			b.WriteString("}\n")
			return []byte(b.String()), nil
		}
	case "plutil":
		return exec.Command("/usr/bin/plutil", args...).Output()
	}
	return nil, fmt.Errorf("fakeRunner: unexpected Output %s %v", name, args)
}

func (f *fakeRunner) CombinedOutput(name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	f.logCall(name, args)
	f.mu.Unlock()
	switch name {
	case "launchctl":
		if len(args) == 0 {
			return nil, fmt.Errorf("launchctl: no args")
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		switch args[0] {
		case "bootout":
			label := labelOf(args[len(args)-1])
			pid, ok := f.loaded[label]
			if !ok {
				return []byte("Boot-out failed: 3: No such process"), fmt.Errorf("not loaded")
			}
			delete(f.loaded, label)
			if f.killOnBootout && pid > 0 {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
			return nil, nil
		case "bootstrap":
			if len(args) < 3 {
				return nil, fmt.Errorf("bootstrap: bad args")
			}
			label := strings.TrimSuffix(filepath.Base(args[len(args)-1]), ".plist")
			if _, exists := f.loaded[label]; exists {
				return []byte("Bootstrap failed: 5: Input/output error"), fmt.Errorf("already loaded")
			}
			f.loaded[label] = 0
			return nil, nil
		case "kickstart":
			label := labelOf(args[len(args)-1])
			if _, ok := f.loaded[label]; !ok {
				return []byte("Could not find service"), fmt.Errorf("not loaded")
			}
			if f.nextPid > 0 {
				f.loaded[label] = f.nextPid
			}
			return nil, nil
		case "enable":
			label := labelOf(args[len(args)-1])
			f.disabled[label] = false
			return nil, nil
		case "disable":
			label := labelOf(args[len(args)-1])
			f.disabled[label] = true
			return nil, nil
		}
	case "kill":
		// 只允许对测试里创建的 sleep 子进程发信号
		pid, err := strconv.Atoi(args[len(args)-1])
		if err != nil {
			return nil, err
		}
		return nil, syscall.Kill(pid, syscall.SIGTERM)
	case "plutil":
		return exec.Command("/usr/bin/plutil", args...).CombinedOutput()
	}
	return nil, fmt.Errorf("fakeRunner: unexpected CombinedOutput %s %v", name, args)
}

func spawnSleep(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("/bin/sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleep: %v", err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		select {
		case <-done:
		case <-time.After(time.Second):
		}
	})
	return cmd.Process.Pid
}

func newTestApp(t *testing.T, ex *fakeRunner) *App {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("launchd 控制面测试需要 macOS")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, "Library", "LaunchAgents"), 0o755); err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(home, "panel-data")
	if err := os.MkdirAll(data, 0o755); err != nil {
		t.Fatal(err)
	}
	return &App{dataDir: data, port: 8765, procs: map[string]*exec.Cmd{}, cmd: ex,
		snapFn: func() *snapshot {
			return &snapshot{byPID: map[int]Proc{}, kids: map[int][]int{}, ports: map[int][]int{}}
		}}
}

func waitPID(t *testing.T, f func() int, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if got := f(); got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("pid did not become %d (last %d)", want, f())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// --- 服务项目（mangago / manga-caddy 同类语义） ---

func TestServiceLifecycleWithLaunchd(t *testing.T) {
	ex := newFakeRunner()
	a := newTestApp(t, ex)
	pid := spawnSleep(t)
	ex.nextPid = pid
	svc := Service{Name: "demo", Command: "sleep 30", Autostart: true, KeepAlive: true}
	label := a.label(svc)

	msg, err := a.startService(svc)
	if err != nil || !strings.Contains(msg, "已启动（launchd 托管）") {
		t.Fatalf("start: msg=%q err=%v", msg, err)
	}
	if _, err := os.Stat(a.plistPath(svc)); err != nil {
		t.Fatalf("plist not written: %v", err)
	}
	waitPID(t, func() int { return ex.loaded[label] }, pid)

	// 已在运行时不重复启动
	if msg, err := a.startService(svc); err != nil || msg != "已在运行" {
		t.Fatalf("start while running: msg=%q err=%v", msg, err)
	}

	msg, err = a.stopService(svc)
	if err != nil || !strings.Contains(msg, "已停止（launchd 已卸载") {
		t.Fatalf("stop: msg=%q err=%v", msg, err)
	}
	if _, ok := ex.loaded[label]; ok {
		t.Fatalf("still loaded after stop")
	}
	if msg, err := a.stopService(svc); err != nil || msg != "本来就没在运行" {
		t.Fatalf("stop twice: msg=%q err=%v", msg, err)
	}

	// 再次启动后重启：reloadIfLoaded 走 bootout→bootstrap→kickstart，PID 换新
	ex.nextPid = pid
	if _, err := a.startService(svc); err != nil {
		t.Fatal(err)
	}
	pid2 := spawnSleep(t)
	ex.nextPid = pid2
	msg, err = a.restartService(svc)
	if err != nil || !strings.Contains(msg, "已重启（launchd") {
		t.Fatalf("restart: msg=%q err=%v", msg, err)
	}
	waitPID(t, func() int { return ex.loaded[label] }, pid2)
	if ex.countCalls("launchctl bootout") < 1 || ex.countCalls("launchctl bootstrap") < 1 {
		t.Fatalf("restart should bootout+bootstrap: %v", ex.calls)
	}
}

func TestReloadIfLoadedRebootstrapsPlists(t *testing.T) {
	ex := newFakeRunner()
	a := newTestApp(t, ex)
	oldPID, newPID := spawnSleep(t), spawnSleep(t)
	svc := Service{Name: "caddy", Command: "sleep 30", Autostart: true, KeepAlive: true}
	ex.loaded[a.label(svc)] = oldPID
	ex.nextPid = newPID
	ex.killOnBootout = true
	reloaded, err := a.reloadIfLoaded(svc)
	if err != nil || !reloaded {
		t.Fatalf("reload: reloaded=%v err=%v", reloaded, err)
	}
	if got := ex.loaded[a.label(svc)]; got != newPID {
		t.Fatalf("pid after reload = %d, want %d", got, newPID)
	}
	// 未加载的作业不触发任何重载命令
	ex2 := newFakeRunner()
	a2 := newTestApp(t, ex2)
	reloaded, err = a2.reloadIfLoaded(Service{Name: "idle", Command: "sleep 30"})
	if err != nil || reloaded {
		t.Fatalf("idle reload: reloaded=%v err=%v", reloaded, err)
	}
	if ex2.countCalls("launchctl ") != 1 { // 只有一次 print 探测
		t.Fatalf("unexpected calls: %v", ex2.calls)
	}
}

// --- 网站项目（blog/manga/main .local 域名 mDNS 语义） ---

const blogPlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key><string>local.blog.mdns</string>
	<key>ProgramArguments</key><array>
		<string>/usr/bin/dns-sd</string>
		<string>-P</string><string>blog</string>
		<string>_http._tcp</string><string>local</string>
		<string>80</string><string>blog.local</string>
		<string>127.0.0.1</string>
	</array>
	<key>RunAtLoad</key><true/>
	<key>KeepAlive</key><false/>
</dict>
</plist>
`

func setupSiteTest(t *testing.T, ex *fakeRunner, plist string) (*App, string) {
	t.Helper()
	a := newTestApp(t, ex)
	caddy := filepath.Join(a.dataDir, "Caddyfile")
	if err := os.WriteFile(caddy, []byte("blog.local {\n\treverse_proxy 127.0.0.1:18080\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PANEL_CADDYFILES", caddy)
	if err := os.WriteFile(filepath.Join(a.launchAgentsDir(), "local.blog.mdns.plist"), []byte(plist), 0o644); err != nil {
		t.Fatal(err)
	}
	if lanIP() == "" {
		t.Skip("本机没有局域网 IP")
	}
	a.waitMdnsFn = func(host, ip string, oldPID int, timeout time.Duration) (mdnsReg, bool) {
		return mdnsReg{PID: os.Getpid(), IP: ip, Instance: "blog"}, true
	}
	return a, "blog.local"
}

func TestSiteDomainStopStartRestart(t *testing.T) {
	ex := newFakeRunner()
	a, host := setupSiteTest(t, ex, blogPlist)
	agent := "local.blog.mdns"
	oldPID, newPID := spawnSleep(t), spawnSleep(t)

	// 停止：卸载 mDNS LaunchAgent
	ex.loaded[agent] = oldPID
	c, err := a.siteCtl(host)
	if err != nil {
		t.Fatalf("siteCtl: %v", err)
	}
	if c.agent != agent {
		t.Fatalf("agent = %q, want %q", c.agent, agent)
	}
	msg, err := a.siteAction(host, "stop")
	if err != nil || !strings.Contains(msg, "域名已停止（已卸载 "+agent+"）") {
		t.Fatalf("stop site: msg=%q err=%v", msg, err)
	}
	if _, ok := ex.loaded[agent]; ok {
		t.Fatalf("agent still loaded after stop")
	}

	// 启动（未加载）：bootstrap + kickstart 注册，且不改变崩溃拉起
	ex.nextPid = oldPID
	msg, err = a.siteAction(host, "start")
	if err != nil || !strings.Contains(msg, "域名已注册 → ") {
		t.Fatalf("start site: msg=%q err=%v", msg, err)
	}
	if ex.loaded[agent] != oldPID {
		t.Fatalf("agent pid = %d, want %d", ex.loaded[agent], oldPID)
	}
	if ex.countCalls("launchctl bootstrap") != 1 || ex.countCalls("launchctl kickstart") != 1 {
		t.Fatalf("start calls wrong: %v", ex.calls)
	}

	// 重启（已加载）：kickstart -k，PID 换新
	ex.nextPid = newPID
	msg, err = a.siteAction(host, "restart")
	if err != nil || !strings.Contains(msg, "域名已重新注册 → ") {
		t.Fatalf("restart site: msg=%q err=%v", msg, err)
	}
	if ex.loaded[agent] != newPID {
		t.Fatalf("agent pid after restart = %d, want %d", ex.loaded[agent], newPID)
	}
	if ex.countCalls("launchctl kickstart -k") != 1 {
		t.Fatalf("restart should kickstart -k: %v", ex.calls)
	}
}

func TestSiteStartWhenAutostartDisabledKeepsDisabled(t *testing.T) {
	ex := newFakeRunner()
	a, host := setupSiteTest(t, ex, blogPlist)
	agent := "local.blog.mdns"
	pid := spawnSleep(t)
	ex.nextPid = pid
	ex.disabled[agent] = true

	msg, err := a.siteAction(host, "start")
	if err != nil || !strings.Contains(msg, "域名已注册 → ") {
		t.Fatalf("start: msg=%q err=%v", msg, err)
	}
	if !ex.disabled[agent] {
		t.Fatalf("autostart disabled flag must stay disabled after manual start")
	}
	if ex.countCalls("launchctl enable") != 1 || ex.countCalls("launchctl disable") < 1 {
		t.Fatalf("expected enable then disable: %v", ex.calls)
	}
	if ex.loaded[agent] != pid {
		t.Fatalf("agent pid = %d, want %d", ex.loaded[agent], pid)
	}
}

func TestSiteAutostartToggle(t *testing.T) {
	ex := newFakeRunner()
	a, host := setupSiteTest(t, ex, blogPlist)
	agent := "local.blog.mdns"
	pid := spawnSleep(t)
	ex.nextPid = pid

	msg, err := a.setSiteAutostart(host, true)
	if err != nil || !strings.Contains(msg, "已开启开机自启并启动") {
		t.Fatalf("enable autostart: msg=%q err=%v", msg, err)
	}
	if ex.disabled[agent] {
		t.Fatalf("agent should be enabled")
	}
	if ex.loaded[agent] != pid {
		t.Fatalf("enabling autostart should bootstrap+kickstart: %v", ex.calls)
	}
	msg, err = a.setSiteAutostart(host, true)
	if err != nil || msg != host+" 已开启开机自启" {
		t.Fatalf("enable again: msg=%q err=%v", msg, err)
	}
	msg, err = a.setSiteAutostart(host, false)
	if err != nil || !strings.Contains(msg, "已关闭开机自启") {
		t.Fatalf("disable autostart: msg=%q err=%v", msg, err)
	}
	if !ex.disabled[agent] {
		t.Fatalf("agent should be disabled")
	}

	// 没有 mDNS LaunchAgent 的域名：返回能力错误（HTTP 409），不下发 launchctl
	ex2 := newFakeRunner()
	a2, host2 := setupSiteTest(t, ex2, blogPlist)
	t.Setenv("PANEL_CADDYFILES", writeCaddy(t, a2.dataDir, "unmanaged.local {\n\troot * /tmp\n\tfile_server\n}\n"))
	if _, err := a2.setSiteAutostart("unmanaged.local", true); err == nil {
		t.Fatalf("unmanaged host should be rejected")
	} else {
		var ce capabilityError
		if !errors.As(err, &ce) {
			t.Fatalf("want capabilityError, got %T %v", err, err)
		}
	}
	if len(ex2.calls) == 0 { // 只探测 print-disabled，不应有 enable/bootstrap
		t.Fatalf("unexpected calls: %v", ex2.calls)
	}
	if ex2.countCalls("launchctl enable")+ex2.countCalls("launchctl bootstrap") != 0 {
		t.Fatalf("capability error must not issue control commands: %v", ex2.calls)
	}
	_ = host2
}

func writeCaddy(t *testing.T, dir, body string) string {
	t.Helper()
	p := filepath.Join(dir, "Caddyfile")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSiteKeepAliveToggleBackupAndReload(t *testing.T) {
	ex := newFakeRunner()
	a, host := setupSiteTest(t, ex, blogPlist)
	agent := "local.blog.mdns"
	plistPath := filepath.Join(a.launchAgentsDir(), agent+".plist")
	oldPID, newPID := spawnSleep(t), spawnSleep(t)
	ex.loaded[agent] = oldPID
	ex.nextPid = newPID
	ex.killOnBootout = true

	msg, err := a.setSiteKeepAlive(host, true)
	if err != nil || !strings.Contains(msg, "已开启崩溃拉起") {
		t.Fatalf("enable keepalive: msg=%q err=%v", msg, err)
	}
	if v, editable := readAgentKeepAlive(realRunner{}, plistPath); !v || !editable {
		t.Fatalf("plist KeepAlive = (%v,%v), want (true,true)", v, editable)
	}
	bak := plistPath + ".panel.bak"
	old, err := os.ReadFile(bak)
	if err != nil || !strings.Contains(string(old), "<key>KeepAlive</key><false/>") {
		t.Fatalf("backup before rewrite missing/wrong: %v", err)
	}
	if ex.loaded[agent] != newPID {
		t.Fatalf("keepalive toggle should reload agent: pid=%d want %d", ex.loaded[agent], newPID)
	}

	if msg, err := a.setSiteKeepAlive(host, true); err != nil || !strings.Contains(msg, "已经是开启状态") {
		t.Fatalf("idempotent enable: msg=%q err=%v", msg, err)
	}
	if msg, err := a.setSiteKeepAlive(host, false); err != nil || !strings.Contains(msg, "已关闭崩溃拉起") {
		t.Fatalf("disable keepalive: msg=%q err=%v", msg, err)
	}
	if v, editable := readAgentKeepAlive(realRunner{}, plistPath); v || !editable {
		t.Fatalf("after disable KeepAlive = (%v,%v), want (false,true)", v, editable)
	}
}

func TestSiteKeepAliveConditionalAndNoAgent(t *testing.T) {
	cond := strings.Replace(blogPlist, "<key>KeepAlive</key><false/>",
		"<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>", 1)
	ex := newFakeRunner()
	a, host := setupSiteTest(t, ex, cond)
	if _, err := a.setSiteKeepAlive(host, false); err == nil {
		t.Fatalf("conditional KeepAlive should be rejected")
	} else {
		var ce capabilityError
		if !errors.As(err, &ce) {
			t.Fatalf("want capabilityError, got %v", err)
		}
	}
	// 不存在的域名同样拒绝
	if _, err := a.setSiteKeepAlive("none.local", true); err == nil {
		t.Fatalf("unknown host should be rejected")
	}
}
