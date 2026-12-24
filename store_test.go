package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestConfigSchemaVersionAndLegacyRead(t *testing.T) {
	a := &App{dataDir: t.TempDir(), procs: map[string]*exec.Cmd{}}
	// 旧格式（无 schema_version）可正常读取
	if err := os.WriteFile(a.configPath(), []byte(`{"services":[{"name":"old","command":"sleep 1"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if svcs := a.loadServices(); len(svcs) != 1 || svcs[0].Name != "old" {
		t.Fatalf("legacy services load failed: %+v", svcs)
	}
	if err := os.WriteFile(a.ignoredPath(), []byte(`{"ignored":["sleep"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if items := a.loadIgnored(); len(items) != 1 || items[0] != "sleep" {
		t.Fatalf("legacy ignored load failed: %+v", items)
	}
	if err := os.WriteFile(a.sitePrefsPath(), []byte(`{"agents":{"a.local":"local.a.mdns"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if prefs := a.loadSitePrefs(); prefs.Agents["a.local"] != "local.a.mdns" {
		t.Fatalf("legacy sites load failed: %+v", prefs)
	}

	// 新写入带 schema_version
	if err := a.saveServices([]Service{{Name: "demo", Command: "sleep 2"}}); err != nil {
		t.Fatal(err)
	}
	var wrap struct {
		SchemaVersion int       `json:"schema_version"`
		Services      []Service `json:"services"`
	}
	b, _ := os.ReadFile(a.configPath())
	if err := json.Unmarshal(b, &wrap); err != nil || wrap.SchemaVersion != configSchemaVersion || len(wrap.Services) != 1 {
		t.Fatalf("services.json schema wrong: %v %s", err, b)
	}
	if err := a.saveIgnored([]string{"x"}); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(a.ignoredPath())
	if !strings.Contains(string(b), `"schema_version": 1`) {
		t.Fatalf("ignored.json missing schema_version: %s", b)
	}
	if err := a.saveSitePrefs(a.loadSitePrefs()); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(a.sitePrefsPath())
	if !strings.Contains(string(b), `"schema_version": 1`) {
		t.Fatalf("sites.json missing schema_version: %s", b)
	}
}

func TestConcurrentConfigWritesAreSerialized(t *testing.T) {
	a := &App{dataDir: t.TempDir(), procs: map[string]*exec.Cmd{}}
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_ = a.saveIgnored([]string{"item"})
			_ = a.saveSitePrefs(SitePrefs{Agents: map[string]string{}})
			_ = a.saveServices([]Service{{Name: "svc", Command: "sleep 1"}})
		}(i)
	}
	wg.Wait()
	if _, err := os.Stat(a.configPath() + ".tmp"); err == nil {
		t.Fatalf("leftover temp file after concurrent writes")
	}
	for _, p := range []string{a.configPath(), a.ignoredPath(), a.sitePrefsPath()} {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		var v any
		if err := json.Unmarshal(b, &v); err != nil {
			t.Fatalf("%s corrupted: %v\n%s", filepath.Base(p), err, b)
		}
	}
}
