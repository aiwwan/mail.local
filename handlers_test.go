// HTTP 层测试：路由/鉴权/契约与关键写接口（服务保存、删除、自启、崩溃拉起、站点能力 409）。
package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func doJSON(t *testing.T, h http.Handler, method, path, body string, header map[string]string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range header {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func TestStaticAssetsAndAuth(t *testing.T) {
	ex := newFakeRunner()
	a := newTestApp(t, ex)
	a.token = "s3cret"
	h := a.handler()

	for _, path := range []string{"/", "/assets/app.js", "/assets/glass.css", "/assets/apple.css", "/assets/apple-dark.css"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Errorf("%s status = %d", path, w.Code)
		}
		if path == "/" && !strings.Contains(w.Body.String(), `<script src="/assets/app.js"></script>`) {
			t.Errorf("index should load app.js")
		}
		if path == "/" && !strings.Contains(w.Body.String(), `href="/assets/glass.css"`) {
			t.Errorf("index should load glass.css")
		}
		if path == "/assets/app.js" && !strings.Contains(w.Body.String(), "refresh(true)") {
			t.Errorf("app.js content missing")
		}
	}
	if code, _ := doJSON(t, h, http.MethodGet, "/api/status", "", nil); code != 403 {
		t.Fatalf("status without token = %d, want 403", code)
	}
	if code, _ := doJSON(t, h, http.MethodGet, "/api/status?token=s3cret", "", nil); code != 200 {
		t.Fatalf("status with query token = %d, want 200", code)
	}
	// 非 POST 访问 /api/ 仍按原行为 403
	if code, _ := doJSON(t, h, http.MethodGet, "/api/action", "", map[string]string{"X-Token": "s3cret"}); code != 403 {
		t.Fatalf("GET /api/action = %d, want 403", code)
	}
}

func TestStatusShapeAndLogs(t *testing.T) {
	ex := newFakeRunner()
	a := newTestApp(t, ex)
	h := a.handler()
	code, out := doJSON(t, h, http.MethodGet, "/api/status", "", nil)
	if code != 200 {
		t.Fatalf("status = %d", code)
	}
	for _, k := range []string{"version", "system", "services", "projects", "discovered", "ignored_count", "history", "lan_ip", "sites", "mdns", "launchagents"} {
		if _, ok := out[k]; !ok {
			t.Errorf("status missing key %q", k)
		}
	}
	// 日志：未知服务名不报错、返回说明文本；非法 mdns host 返回 400
	code, out = doJSON(t, h, http.MethodGet, "/api/log?name=ghost", "", nil)
	if code != 200 || !strings.Contains(out["log"].(string), "暂无日志") {
		t.Errorf("log fallback wrong: %d %v", code, out)
	}
	code, _ = doJSON(t, h, http.MethodGet, "/api/mdns/log?host=evil.com", "", nil)
	if code != 400 {
		t.Errorf("mdns log bad host = %d, want 400", code)
	}
	code, out = doJSON(t, h, http.MethodGet, "/api/mdns/log", "", nil)
	if code != 200 || out["log"] == nil {
		t.Errorf("mdns log = %d %v", code, out)
	}
}

func TestAPIServiceCreateToggleDelete(t *testing.T) {
	ex := newFakeRunner()
	a := newTestApp(t, ex)
	h := a.handler()
	pid := spawnSleep(t)
	ex.nextPid = pid
	ex.killOnBootout = true

	// 参数校验
	code, out := doJSON(t, h, http.MethodPost, "/api/service", `{"service":{"name":""}}`, nil)
	if code != 400 || out["error"] == nil {
		t.Fatalf("bad service = %d %v", code, out)
	}
	// 新建
	body := `{"service":{"name":"demo","command":"sleep 30","autostart":true,"keep_alive":false}}`
	code, out = doJSON(t, h, http.MethodPost, "/api/service", body, nil)
	if code != 200 || out["ok"] != true {
		t.Fatalf("create = %d %v", code, out)
	}
	plist := filepath.Join(a.launchAgentsDir(), "com.macmini.panel.demo.plist")
	if _, err := os.Stat(plist); err != nil {
		t.Fatalf("plist not written: %v", err)
	}

	// 开崩溃拉起：写 plist + 重载（已加载则 bootout/bootstrap/kickstart）
	code, out = doJSON(t, h, http.MethodPost, "/api/service/toggle", `{"name":"demo","field":"keep_alive","value":true}`, nil)
	if code != 200 || out["ok"] != true {
		t.Fatalf("toggle keep_alive on = %d %v", code, out)
	}
	if !strings.Contains(readFile(t, plist), "SuccessfulExit") {
		t.Fatalf("plist KeepAlive not enabled:\n%s", readFile(t, plist))
	}
	pid2 := spawnSleep(t)
	ex.nextPid = pid2
	// 关开机自启：只改配置，不影响运行
	code, out = doJSON(t, h, http.MethodPost, "/api/service/toggle", `{"name":"demo","field":"autostart","value":false}`, nil)
	if code != 200 || !strings.Contains(out["message"].(string), "已关开机自启") {
		t.Fatalf("toggle autostart off = %d %v", code, out)
	}
	if !strings.Contains(readFile(t, plist), "<key>RunAtLoad</key><false/>") {
		t.Fatalf("plist RunAtLoad not disabled:\n%s", readFile(t, plist))
	}
	// 字段非法
	if code, _ = doJSON(t, h, http.MethodPost, "/api/service/toggle", `{"name":"demo","field":"nope","value":true}`, nil); code != 400 {
		t.Fatalf("bad toggle field = %d, want 400", code)
	}
	// 删除：停止 + 清 plist + 清登记
	code, out = doJSON(t, h, http.MethodPost, "/api/service/delete", `{"name":"demo"}`, nil)
	if code != 200 || out["ok"] != true {
		t.Fatalf("delete = %d %v", code, out)
	}
	if _, err := os.Stat(plist); !os.IsNotExist(err) {
		t.Fatalf("plist should be removed after delete")
	}
	if len(a.loadServices()) != 0 {
		t.Fatalf("services not cleared: %+v", a.loadServices())
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	return string(b)
}

func TestAPISiteToggleCapability409(t *testing.T) {
	ex := newFakeRunner()
	a, _ := setupSiteTest(t, ex, blogPlist)
	writeCaddy(t, a.dataDir, "unmanaged.local {\n\troot * /tmp\n\tfile_server\n}\n")
	// setupSiteTest 已设置 PANEL_CADDYFILES 指向 blog Caddyfile，这里改成 unmanaged 的
	t.Setenv("PANEL_CADDYFILES", filepath.Join(a.dataDir, "Caddyfile"))
	h := a.handler()
	for _, path := range []string{"/api/site/toggle", "/api/site/keepalive"} {
		code, out := doJSON(t, h, http.MethodPost, path, `{"host":"unmanaged.local","value":true}`, nil)
		if code != 409 || out["ok"] != false || !strings.Contains(out["error"].(string), "没有 mDNS LaunchAgent") {
			t.Errorf("%s unmanaged = %d %v", path, code, out)
		}
		if _, hasMsg := out["message"]; !hasMsg { // 兼容旧客户端读取 message
			t.Errorf("%s capability error should include message: %v", path, out)
		}
	}
	// 未知动作
	code, out := doJSON(t, h, http.MethodPost, "/api/site/action", `{"host":"unmanaged.local","action":"boom"}`, nil)
	if code != 500 || !strings.Contains(out["message"].(string), "未知操作") {
		t.Errorf("bad site action = %d %v", code, out)
	}
}

func TestAPISiteKeepAliveAndAutostartHTTP(t *testing.T) {
	ex := newFakeRunner()
	a, host := setupSiteTest(t, ex, blogPlist)
	agent := "local.blog.mdns"
	ex.nextPid = spawnSleep(t)
	h := a.handler()

	code, out := doJSON(t, h, http.MethodPost, "/api/site/toggle", `{"host":"`+host+`","value":true}`, nil)
	if code != 200 || out["ok"] != true {
		t.Fatalf("site autostart on = %d %v", code, out)
	}
	if ex.disabled[agent] || ex.loaded[agent] == 0 {
		t.Fatalf("autostart not applied: %+v loaded=%v", ex.disabled, ex.loaded)
	}
	code, out = doJSON(t, h, http.MethodPost, "/api/site/keepalive", `{"host":"`+host+`","value":true}`, nil)
	if code != 200 || out["ok"] != true {
		t.Fatalf("site keepalive on = %d %v", code, out)
	}
	plist := filepath.Join(a.launchAgentsDir(), agent+".plist")
	if v, ok := readAgentKeepAlive(realRunner{}, plist); !v || !ok {
		t.Fatalf("plist keepalive = (%v,%v)", v, ok)
	}
	if _, err := os.Stat(plist + ".panel.bak"); err != nil {
		t.Fatalf("backup missing: %v", err)
	}
	if ex.loaded[agent] == 0 {
		t.Fatalf("agent not reloaded/started after keepalive")
	}
}

func TestFrontendAPIEndpointsAreRouted(t *testing.T) {
	js, err := os.ReadFile("web/app.js")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`\b(?:api|post)\('(/api/[a-z/]+)`)
	seen := map[string]bool{}
	for _, m := range re.FindAllStringSubmatch(string(js), -1) {
		seen[m[1]] = true
	}
	if len(seen) < 10 {
		t.Fatalf("too few endpoints extracted from app.js: %v", seen)
	}
	ex := newFakeRunner()
	a := newTestApp(t, ex)
	h := a.handler()
	for path := range seen {
		body := ""
		method := http.MethodPost
		if path == "/api/status" || path == "/api/log" || path == "/api/mdns/log" {
			method = http.MethodGet
		} else {
			body = `{}`
		}
		code, out := doJSON(t, h, method, path, body, nil)
		if code == 404 && out["error"] == "not found" {
			t.Errorf("frontend calls %s but backend route is missing", path)
		}
	}
}
