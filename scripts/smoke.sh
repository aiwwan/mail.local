#!/bin/bash
# 只读冒烟：校验面板 API 与前端资源可用，不修改任何服务状态。
set -euo pipefail
BASE="${PANEL_URL:-http://127.0.0.1:${PANEL_PORT:-8765}}"
TOKEN="${PANEL_TOKEN:-}"
HDR=()
[[ -n "$TOKEN" ]] && HDR=(-H "X-Token: $TOKEN")

curl -fsS -m 5 "${HDR[@]}" "$BASE/api/status" | python3 -c '
import json,sys
d=json.load(sys.stdin)
assert d.get("version"), "missing version"
assert isinstance(d.get("system"), dict), "missing system"
ps=d.get("projects")
assert isinstance(ps,list) and ps, "no projects returned"
ids=set()
for p in ps:
    for k in ("id","kind","name","status","running","autostart","keep_alive","can_autostart","can_keep_alive"):
        assert k in p, f"project {p.get(\"id\")} missing {k}"
    ids.add(p["id"])
print("smoke: version=%s projects=%d" % (d["version"], len(ps)))
'

curl -fsS -m 5 "${HDR[@]}" "$BASE/" | grep -q '/assets/app.js'
curl -fsS -m 5 "${HDR[@]}" "$BASE/assets/app.js" | grep -q 'refresh(true)'
curl -fsS -m 5 "${HDR[@]}" "$BASE/assets/apple.css" >/dev/null
echo "smoke OK: $BASE"
