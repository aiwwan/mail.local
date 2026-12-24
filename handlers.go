// HTTP 层：路由、鉴权与请求体解析统一收口；各资源处理函数只关心业务。
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"strings"
)

// postBody 包装 JSON 请求体，取值失败返回零值（与原行为一致：宽松解析）。
type postBody struct{ raw map[string]json.RawMessage }

func (p postBody) str(k string) string {
	var s string
	_ = json.Unmarshal(p.raw[k], &s)
	return s
}

func (p postBody) int(k string) int {
	var n int
	_ = json.Unmarshal(p.raw[k], &n)
	return n
}

func (p postBody) bool(k string) bool {
	var b bool
	_ = json.Unmarshal(p.raw[k], &b)
	return b
}

func writeUnauthorized(w http.ResponseWriter) {
	writeJSON(w, http.StatusForbidden, map[string]any{"error": "unauthorized"})
}

func writeAPIError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"error": msg})
}

func writeAPIFail(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"ok": false, "message": msg})
}

func writeAPICapability(w http.ResponseWriter, code int, err error) bool {
	var ce capabilityError
	if !errors.As(err, &ce) {
		return false
	}
	writeJSON(w, code, map[string]any{"ok": false, "error": err.Error(), "message": err.Error()})
	return true
}

func writeAPIOK(w http.ResponseWriter, msg string) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg})
}

// requireAuth 包住需要登录的只读接口。
func (a *App) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.authed(r) {
			writeUnauthorized(w)
			return
		}
		next(w, r)
	}
}

func serveAsset(w http.ResponseWriter, data []byte, ctype string) {
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.Write(data)
}

func (a *App) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", a.handleIndex)
	mux.HandleFunc("/assets/glass.css", func(w http.ResponseWriter, r *http.Request) {
		serveAsset(w, glassCSS, "text/css; charset=utf-8")
	})
	mux.HandleFunc("/assets/apple.css", func(w http.ResponseWriter, r *http.Request) {
		serveAsset(w, appleCSS, "text/css; charset=utf-8")
	})
	mux.HandleFunc("/assets/apple-dark.css", func(w http.ResponseWriter, r *http.Request) {
		serveAsset(w, appleDarkCSS, "text/css; charset=utf-8")
	})
	mux.HandleFunc("/assets/app.js", func(w http.ResponseWriter, r *http.Request) {
		serveAsset(w, appJS, "application/javascript; charset=utf-8")
	})
	mux.HandleFunc("/api/status", a.requireAuth(a.handleStatus))
	mux.HandleFunc("/api/log", a.requireAuth(a.handleLog))
	mux.HandleFunc("/api/mdns/log", a.requireAuth(a.handleMdnsLog))
	mux.HandleFunc("/api/", a.handleAPI)
	return mux
}

func (a *App) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(indexHTML)
}

func (a *App) handleStatus(w http.ResponseWriter, r *http.Request) {
	svcs := a.loadServices()
	snap := a.snapshot()
	a.histMu.Lock()
	hist := append([]HistPoint{}, a.history...)
	a.histMu.Unlock()
	sites := a.siteViews(svcs, snap)
	mdns := a.mdnsRecords(sites, snap)
	sites = a.applySiteControls(sites, mdns, svcs)
	views := a.serviceViews(svcs, snap)
	writeJSON(w, http.StatusOK, map[string]any{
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
}

func (a *App) handleLog(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"log": a.tailLog(r.URL.Query().Get("name"), 80)})
}

func (a *App) handleMdnsLog(w http.ResponseWriter, r *http.Request) {
	host := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("host")))
	if host != "" && !isLocalHost(host) {
		writeAPIError(w, http.StatusBadRequest, "不是合法的 .local 域名")
		return
	}
	text, source := a.mdnsLog(host)
	writeJSON(w, http.StatusOK, map[string]any{"log": text, "source": source})
}

func (a *App) handleAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !a.authed(r) {
		writeUnauthorized(w)
		return
	}
	var raw map[string]json.RawMessage
	_ = json.NewDecoder(r.Body).Decode(&raw)
	body := postBody{raw: raw}
	switch r.URL.Path {
	case "/api/action":
		a.apiServiceAction(w, body)
	case "/api/adopt":
		svc, msg, err := a.adopt(body.int("pid"))
		if err != nil {
			writeAPIFail(w, http.StatusConflict, msg)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg, "service": svc})
	case "/api/import":
		svc, msg, err := a.importLaunchAgent(body.str("label"))
		if err != nil {
			writeAPIFail(w, http.StatusConflict, msg)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg, "service": svc})
	case "/api/mdns/refresh":
		msg, err := a.mdnsRefresh(body.str("host"), body.bool("force"))
		if err != nil {
			writeAPIFail(w, http.StatusInternalServerError, err.Error())
			return
		}
		clearResolveCache()
		writeAPIOK(w, msg)
	case "/api/site/action":
		msg, err := a.siteAction(body.str("host"), body.str("action"))
		if err != nil {
			writeAPIFail(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeAPIOK(w, msg)
	case "/api/site/toggle":
		msg, err := a.setSiteAutostart(body.str("host"), body.bool("value"))
		if err != nil {
			if !writeAPICapability(w, http.StatusConflict, err) {
				writeAPIFail(w, http.StatusInternalServerError, err.Error())
			}
			return
		}
		writeAPIOK(w, msg)
	case "/api/site/keepalive":
		msg, err := a.setSiteKeepAlive(body.str("host"), body.bool("value"))
		if err != nil {
			if !writeAPICapability(w, http.StatusConflict, err) {
				writeAPIFail(w, http.StatusInternalServerError, err.Error())
			}
			return
		}
		writeAPIOK(w, msg)
	case "/api/ignore":
		writeAPIOK(w, a.ignore(body.int("pid")))
	case "/api/unignore":
		_ = a.saveIgnored(nil)
		a.invalidateDiscovery()
		writeAPIOK(w, "已恢复显示全部被忽略的进程")
	case "/api/service":
		a.apiServiceSave(w, body)
	case "/api/service/delete":
		a.apiServiceDelete(w, body)
	case "/api/service/toggle":
		a.apiServiceToggle(w, body)
	default:
		writeAPIError(w, http.StatusNotFound, "not found")
	}
}

func (a *App) apiServiceAction(w http.ResponseWriter, body postBody) {
	svc, _, ok := findService(a.loadServices(), body.str("name"))
	if !ok {
		writeAPIError(w, http.StatusNotFound, "unknown service")
		return
	}
	var msg string
	var err error
	switch body.str("action") {
	case "start":
		msg, err = a.startService(svc)
	case "stop":
		msg, err = a.stopService(svc)
	case "restart":
		msg, err = a.restartService(svc)
	default:
		writeAPIError(w, http.StatusBadRequest, "bad action")
		return
	}
	if err != nil {
		writeAPIFail(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeAPIOK(w, msg)
}

func (a *App) apiServiceSave(w http.ResponseWriter, body postBody) {
	var svc Service
	if err := json.Unmarshal(body.raw["service"], &svc); err != nil || svc.Name == "" || svc.Command == "" {
		writeAPIError(w, http.StatusBadRequest, "name 和 command 必填")
		return
	}
	svc.Name = strings.TrimSpace(svc.Name)
	if !validName(svc.Name) {
		writeAPIError(w, http.StatusBadRequest, "名称只能用中英文、数字、空格和 _ . -，最长 64 字")
		return
	}
	svcs := a.loadServices()
	orig := body.str("original_name")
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
		writeAPIError(w, http.StatusInternalServerError, err.Error())
		return
	}
	a.applyServiceRename(oldSvc, existed, renameLabel)
	reloaded := a.reloadServiceAfterSave(svc, existed, renameLabel, wasLoaded)
	a.invalidateDiscovery()
	msg := "已保存：" + svc.Name
	if reloaded {
		msg += "（已重启，新配置已生效）"
	}
	writeAPIOK(w, msg)
}

// applyServiceRename 改名/换 label 时清理旧 launchd 登记与旧 plist。
func (a *App) applyServiceRename(oldSvc Service, existed, renameLabel bool) {
	if !existed || !renameLabel || runtime.GOOS != "darwin" {
		return
	}
	if loaded, _ := a.launchdState(oldSvc); loaded {
		_ = a.run("launchctl", "bootout", guiDomain()+"/"+a.label(oldSvc))
	}
	_ = os.Remove(a.plistPath(oldSvc))
	a.procMu.Lock()
	delete(a.procs, oldSvc.Name)
	a.procMu.Unlock()
}

// reloadServiceAfterSave 按是否改名/原先是否运行，决定如何让新配置立即生效。
func (a *App) reloadServiceAfterSave(svc Service, existed, renameLabel, wasLoaded bool) bool {
	_ = a.writePlist(svc)
	if runtime.GOOS != "darwin" {
		return false
	}
	if renameLabel && wasLoaded {
		// 原来是运行中的托管服务：用新 plist 重新拉起
		if err := a.run("launchctl", "bootstrap", guiDomain(), a.plistPath(svc)); err == nil {
			_ = a.run("launchctl", "kickstart", guiDomain()+"/"+a.label(svc))
			return true
		}
		return false
	}
	reloaded, _ := a.reloadIfLoaded(svc)
	return reloaded
}

func (a *App) apiServiceDelete(w http.ResponseWriter, body postBody) {
	name := body.str("name")
	svcs := a.loadServices()
	svc, idx, ok := findService(svcs, name)
	if !ok {
		writeAPIError(w, http.StatusNotFound, "unknown service")
		return
	}
	_, _ = a.stopService(svc)
	if runtime.GOOS == "darwin" {
		_ = os.Remove(a.plistPath(svc))
	}
	svcs = append(svcs[:idx], svcs[idx+1:]...)
	_ = a.saveServices(svcs)
	a.invalidateDiscovery()
	writeAPIOK(w, "已删除登记："+name+"（程序文件没动）")
}

func (a *App) apiServiceToggle(w http.ResponseWriter, body postBody) {
	name, field := body.str("name"), body.str("field")
	value := body.bool("value")
	if runtime.GOOS != "darwin" {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": "当前系统没有 launchd，不支持开机自启/崩溃拉起"})
		return
	}
	svcs := a.loadServices()
	svc, idx, ok := findService(svcs, name)
	if !ok {
		writeAPIError(w, http.StatusNotFound, "unknown service")
		return
	}
	switch field {
	case "autostart":
		code, msg := a.toggleServiceAutostart(svc, svcs, idx, value)
		if code != http.StatusOK {
			writeAPIFail(w, code, msg)
			return
		}
		writeAPIOK(w, msg)
	case "keep_alive":
		code, msg := a.toggleServiceKeepAlive(svc, svcs, idx, value)
		if code != http.StatusOK {
			writeAPIFail(w, code, msg)
			return
		}
		writeAPIOK(w, msg)
	default:
		writeAPIError(w, http.StatusBadRequest, "bad field")
	}
}

func (a *App) toggleServiceAutostart(svc Service, svcs []Service, idx int, value bool) (int, string) {
	name := svc.Name
	svc.Autostart = value
	svcs[idx] = svc
	_ = a.saveServices(svcs)
	if err := a.writePlist(svc); err != nil {
		return http.StatusInternalServerError, "写入 plist 失败：" + err.Error()
	}
	if !value {
		return http.StatusOK, name + " 已关开机自启（当前运行不受影响）"
	}
	msg := name + " 已开开机自启"
	if pid, _ := a.findPID(svc, a.snapshot()); pid == 0 {
		if m, err := a.startService(svc); err == nil {
			msg += "，" + m
		}
	}
	return http.StatusOK, msg
}

func (a *App) toggleServiceKeepAlive(svc Service, svcs []Service, idx int, value bool) (int, string) {
	name := svc.Name
	svc.KeepAlive = value
	svcs[idx] = svc
	_ = a.saveServices(svcs)
	if err := a.writePlist(svc); err != nil {
		return http.StatusInternalServerError, "写入 plist 失败：" + err.Error()
	}
	word := map[bool]string{true: "开启", false: "关闭"}[value]
	reloaded, rerr := a.reloadIfLoaded(svc)
	if rerr != nil {
		// 配置已写入但重载失败：尝试直接拉起一次兜底
		if m, serr := a.startService(svc); serr == nil {
			return http.StatusOK, fmt.Sprintf("%s 崩溃自动拉起已%v（重载失败，已重新拉起：%s）", name, word, m)
		}
		return http.StatusInternalServerError, fmt.Sprintf("%s 崩溃自动拉起已写入配置，但重载失败：%v", name, rerr)
	}
	if !reloaded {
		return http.StatusOK, fmt.Sprintf("%s 崩溃自动拉起已%v（下次启动后生效）", name, word)
	}
	// 开机自启关闭时 RunAtLoad=false，bootstrap 不会自动拉起，确认进程在跑
	if pid, _ := a.findPID(svc, a.snapshot()); pid == 0 {
		if m, serr := a.startService(svc); serr == nil {
			return http.StatusOK, fmt.Sprintf("%s 崩溃自动拉起已%v（已重启生效：%s）", name, word, m)
		} else {
			return http.StatusOK, fmt.Sprintf("%s 崩溃自动拉起已%v（重启失败：%v）", name, word, serr)
		}
	}
	return http.StatusOK, fmt.Sprintf("%s 崩溃自动拉起已%v（已重启生效）", name, word)
}
