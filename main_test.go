package main

import (
	"strings"
	"testing"
)

func TestParseEtime(t *testing.T) {
	cases := map[string]int{"00:05": 5, "01:02:03": 3723, "2-03:04:05": 2*86400 + 3*3600 + 4*60 + 5, "bad": 0}
	for in, want := range cases {
		if got := parseEtime(in); got != want {
			t.Errorf("parseEtime(%q)=%d want %d", in, got, want)
		}
	}
}

func TestSplitCommand(t *testing.T) {
	args, err := splitCommand(`python3 "/path/with space/app.py" --name 'a b'`)
	if err != nil || len(args) != 4 || args[1] != "/path/with space/app.py" || args[3] != "a b" {
		t.Errorf("splitCommand = %v, %v", args, err)
	}
	if _, err := splitCommand(`python3 "unclosed`); err == nil {
		t.Error("unclosed quote should error")
	}
}

func TestNeedsShell(t *testing.T) {
	if needsShell("python3 app.py --port 8899") {
		t.Error("plain command should not need shell")
	}
	if !needsShell("cd /x && python3 app.py") {
		t.Error("&& should need shell")
	}
}

func TestGuessNameMatch(t *testing.T) {
	if got := guessName("/usr/bin/python3 /Users/x/scripts/wechat_monitor.py", nil); got != "wechat_monitor" {
		t.Errorf("guessName=%q", got)
	}
	if got := guessMatch("/usr/bin/python3 /Users/x/scripts/wechat_monitor.py", nil); got != "/Users/x/scripts/wechat_monitor.py" {
		t.Errorf("guessMatch=%q", got)
	}
	if got := guessName("python3 -m http.server 8899", []int{8899}); got != "http-server-8899" {
		t.Errorf("guessName http=%q", got)
	}
}

func TestCandidateReason(t *testing.T) {
	web := Proc{PID: 999001, User: "x", Etime: 5, Command: "python3 -m http.server 8899"}
	if candidateReason(web, []int{8899}) == "" {
		t.Error("listening process should be candidate immediately")
	}
	young := Proc{PID: 999002, User: "x", Etime: 5, Command: "python3 /x/agent.py"}
	if candidateReason(young, nil) != "" {
		t.Error("young script should be filtered")
	}
	old := Proc{PID: 999003, User: "x", Etime: 600, Command: "python3 /x/agent.py"}
	if candidateReason(old, nil) == "" {
		t.Error("old script should be candidate")
	}
	sys := Proc{PID: 999004, User: "x", Etime: 600, Command: "/System/Library/CoreServices/Finder.app/Contents/MacOS/Finder"}
	if candidateReason(sys, nil) != "" {
		t.Error("system process should be excluded")
	}
}

func TestPlistXML(t *testing.T) {
	app := &App{dataDir: "/tmp/panel"}
	svc := Service{Name: "my web", Command: "python3 /x/app.py --a '<b>'", Cwd: "/x",
		Autostart: true, KeepAlive: true, Env: map[string]string{"FOO": "bar&baz"}}
	xml := app.plistXML(svc)
	for _, want := range []string{"com.macmini.panel.my-web", "<key>RunAtLoad</key><true/>",
		"SuccessfulExit", "bar&amp;baz", "&lt;b&gt;", "/tmp/panel/logs/my web.log"} {
		if !strings.Contains(xml, want) {
			t.Errorf("plist missing %q\n%s", want, xml)
		}
	}
}
