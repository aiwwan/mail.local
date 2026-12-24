// 外部命令执行边界：系统控制命令（launchctl/plutil/dns-sd 等）统一经
// commandRunner 执行，生产用 os/exec，测试注入 fakeRunner 不触碰真实 launchd。
package main

import "os/exec"

type commandRunner interface {
	Output(name string, args ...string) ([]byte, error)
	CombinedOutput(name string, args ...string) ([]byte, error)
}

type realRunner struct{}

func (realRunner) Output(name string, args ...string) ([]byte, error) {
	return exec.Command(name, args...).Output()
}

func (realRunner) CombinedOutput(name string, args ...string) ([]byte, error) {
	return exec.Command(name, args...).CombinedOutput()
}

// runner 返回 App 绑定的执行器；零值 App 回退到真实系统命令。
func (a *App) runner() commandRunner {
	if a.cmd != nil {
		return a.cmd
	}
	return realRunner{}
}
