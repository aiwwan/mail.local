// 配置存储：services.json / ignored.json / sites.json 统一走同一套原子写与写锁，
// 文件里带 schema_version，旧文件（无该字段）按 v1 兼容读取。
package main

import (
	"encoding/json"
	"os"
)

const configSchemaVersion = 1

// writeJSONFile 在进程内写锁保护下序列化到临时文件再 rename，避免半截文件与并发写交错。
func (a *App) writeJSONFile(path string, v any) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
