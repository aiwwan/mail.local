package main

import (
	"path/filepath"
	"testing"
)

func TestParseDisabledAgents(t *testing.T) {
	out := `
	disabled services = {
		"local.main.mdns" => disabled
		"local.blog.mdns" => enabled
		"com.example.legacy" => true
		"com.example.on" => false
	}
`
	m := parseDisabledAgents(out)
	if !m["local.main.mdns"] {
		t.Errorf("local.main.mdns should be disabled: %v", m)
	}
	if m["local.blog.mdns"] {
		t.Errorf("local.blog.mdns should be enabled: %v", m)
	}
	if !m["com.example.legacy"] || m["com.example.on"] {
		t.Errorf("legacy bool mapping wrong: %v", m)
	}
}

func TestSitePrefsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	a := &App{dataDir: dir}
	prefs := a.loadSitePrefs()
	if prefs.Agents == nil || prefs.Autostart == nil {
		t.Fatalf("maps should be initialized: %+v", prefs)
	}
	prefs.Agents["main.local"] = "local.main.mdns"
	prefs.Autostart["foo.local"] = false
	if err := a.saveSitePrefs(prefs); err != nil {
		t.Fatal(err)
	}
	got := a.loadSitePrefs()
	if got.Agents["main.local"] != "local.main.mdns" {
		t.Errorf("agent mapping lost: %+v", got.Agents)
	}
	if v, ok := got.Autostart["foo.local"]; !ok || v {
		t.Errorf("autostart pref lost: %+v", got.Autostart)
	}
	if filepath.Base(a.sitePrefsPath()) != "sites.json" {
		t.Errorf("unexpected prefs path %q", a.sitePrefsPath())
	}
}
