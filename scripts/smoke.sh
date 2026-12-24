#!/bin/bash
# 只读冒烟：校验面板 API 与前端资源可用，不修改任何服务状态。
set -euo pipefail
BASE="${PANEL_URL:-http://127.0.0.1:${PANEL_PORT:-8765}}"
TOKEN="${PANEL_TOKEN:-}"

fetch() {
  if [[ -n "$TOKEN" ]]; then
    curl -fsS -m 5 -H "X-Token: $TOKEN" "$@"
  else
    curl -fsS -m 5 "$@"
  fi
}

fetch "$BASE/api/status" | python3 -c '
import json,sys
d=json.load(sys.stdin)
assert d.get("version"), "missing version"
assert isinstance(d.get("system"), dict), "missing system"
ps=d.get("projects")
assert isinstance(ps,list) and ps, "no projects returned"
for p in ps:
    for k in ("id","kind","name","status","running","autostart","keep_alive","can_autostart","can_keep_alive"):
        assert k in p, "project %r missing %s" % (p.get("id"), k)
print("smoke: version=%s projects=%d" % (d["version"], len(ps)))
'

fetch "$BASE/" | grep '/assets/app.js' >/dev/null
fetch "$BASE/" | grep '/assets/glass.css' >/dev/null
fetch "$BASE/assets/app.js" | grep 'refresh(true)' >/dev/null
fetch "$BASE/assets/glass.css" | grep '\.glass' >/dev/null
fetch "$BASE/assets/apple.css" >/dev/null
echo "smoke OK: $BASE"
