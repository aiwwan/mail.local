import json, urllib.request, urllib.error, time, subprocess, sys, os, signal

B = 'http://127.0.0.1:8765'
FAILS = []

def api(path, body=None, method=None):
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(B + path, data=data, headers={'Content-Type': 'application/json'}, method=method)
    try:
        with urllib.request.urlopen(req, timeout=40) as r:
            return r.status, json.loads(r.read())
    except urllib.error.HTTPError as e:
        raw = e.read()
        try:
            return e.code, json.loads(raw)
        except Exception:
            return e.code, {'raw': raw.decode(errors='replace')}

def status():
    return api('/api/status')[1]

def proj(d, pid):
    return next((p for p in d['projects'] if p['id'] == pid), None)

def check(name, cond, extra=''):
    tag = 'PASS' if cond else 'FAIL'
    print(f"{tag} {name} {extra}")
    if not cond:
        FAILS.append(name)

def http(url):
    r = subprocess.run(['curl', '-s', '-o', '/dev/null', '-m', '5', '-w', '%{http_code}', url], capture_output=True, text=True)
    return r.stdout.strip()

EXPECT = {'http://blog.local/': '200', 'http://main.local/': '200', 'http://manga.local/': '302'}

def all_http_ok():
    return all(http(u) == c for u, c in EXPECT.items())

def plist_bool(path, key):
    r = subprocess.run(['plutil', '-extract', key, 'raw', '-o', '-', path], capture_output=True, text=True)
    return r.stdout.strip()

def wait_until(fn, timeout=8.0, interval=0.3):
    end = time.time() + timeout
    last = None
    while time.time() < end:
        try:
            last = fn()
            if last:
                return last
        except Exception as e:
            last = e
        time.sleep(interval)
    return last

initial = status()
initial_projects = {p['id']: p for p in initial['projects']}
print('initial:', {k: (v['status'], v['autostart'], v['keep_alive']) for k, v in initial_projects.items()})

P = lambda pid: proj(status(), pid)

try:
    # ---------- 0. 日志接口（5 个项目） ----------
    for pid in ['service:mangago', 'service:manga-caddy']:
        code, j = api('/api/log?name=' + pid.split(':', 1)[1])
        check(f'日志接口 {pid}', code == 200 and len(j.get('log', '')) > 0, f'len={len(j.get("log",""))}')
    for host in ['main.local', 'blog.local', 'manga.local']:
        code, j = api('/api/mdns/log?host=' + host)
        check(f'日志接口 site:{host}', code == 200 and ('log' in j), f'len={len(j.get("log",""))}')

    # ---------- 1. mangago：重启 / 停止 / 启动 ----------
    old_pid = P('service:mangago')['pid']
    code, j = api('/api/action', {'name': 'mangago', 'action': 'restart'})
    time.sleep(1.5)
    p = P('service:mangago')
    check('mangago 重启接口成功', code == 200 and j.get('ok'), j.get('message', ''))
    check('mangago 重启后运行且 PID 变化', p['running'] and p['pid'] != old_pid, f'{old_pid} -> {p.get("pid")}')
    check('mangago 重启后端口监听', p.get('port_open') is True)
    check('mangago 重启后 manga.local 302', http('http://manga.local/') == '302')

    code, j = api('/api/action', {'name': 'mangago', 'action': 'stop'})
    time.sleep(1.0)
    p = P('service:mangago')
    check('mangago 停止接口成功', code == 200 and j.get('ok'), j.get('message', ''))
    check('mangago 停止后状态已停止', (not p['running']) and p['status'] == '已停止' and p['tone'] == 'off', str(p['status']))
    check('mangago 停止后 PID 为空', not p.get('pid'))
    check('mangago 停止后 8080 不再监听', not p.get('port_open'))
    check('mangago 停止后站点异常/不可用', http('http://manga.local/') != '302')
    check('mangago 停止不影响 Caddy', P('service:manga-caddy')['running'] and http('http://blog.local/') == '200')

    code, j = api('/api/action', {'name': 'mangago', 'action': 'start'})
    time.sleep(1.5)
    p = P('service:mangago')
    check('mangago 启动接口成功', code == 200 and j.get('ok'), j.get('message', ''))
    check('mangago 启动后运行并监听', p['running'] and p.get('port_open') is True, f'pid={p.get("pid")}')
    check('mangago 启动后 manga.local 302', http('http://manga.local/') == '302')

    # ---------- 2. manga-caddy：重启 / 停止 / 启动 ----------
    old_pid = P('service:manga-caddy')['pid']
    code, j = api('/api/action', {'name': 'manga-caddy', 'action': 'restart'})
    time.sleep(1.5)
    p = P('service:manga-caddy')
    check('manga-caddy 重启接口成功', code == 200 and j.get('ok'), j.get('message', ''))
    check('manga-caddy 重启后 PID 变化', p['running'] and p['pid'] != old_pid, f'{old_pid} -> {p.get("pid")}')
    check('manga-caddy 重启后三个站点恢复', all_http_ok(), {u: http(u) for u in EXPECT})

    code, j = api('/api/action', {'name': 'manga-caddy', 'action': 'stop'})
    time.sleep(1.0)
    p = P('service:manga-caddy')
    check('manga-caddy 停止接口成功', code == 200 and j.get('ok'), j.get('message', ''))
    check('manga-caddy 停止后状态已停止', (not p['running']) and p['tone'] == 'off')
    time.sleep(1.0)
    d = status()
    check('Caddy 停后站点显示部分异常/已停止', all(proj(d, f'site:{h}.local')['tone'] != 'on' for h in ['blog', 'main', 'manga']),
          {h: proj(d, f'site:{h}.local')['status'] for h in ['blog', 'main', 'manga']})
    check('Caddy 停后站点 HTTP 不可用', all(http(u) != c for u, c in EXPECT.items()), {u: http(u) for u in EXPECT})

    code, j = api('/api/action', {'name': 'manga-caddy', 'action': 'start'})
    time.sleep(2.0)
    p = P('service:manga-caddy')
    check('manga-caddy 启动接口成功', code == 200 and j.get('ok'), j.get('message', ''))
    check('manga-caddy 启动后恢复运行', p['running'] and p.get('port_open') is True, f'pid={p.get("pid")}')
    wait_until(all_http_ok, 6)
    check('manga-caddy 启动后三个站点恢复', all_http_ok(), {u: http(u) for u in EXPECT})

    # ---------- 3. 服务开关：开机自启 / 崩溃拉起 ----------
    for name in ['mangago', 'manga-caddy']:
        init_auto = initial_projects['service:' + name]['autostart']
        init_ka = initial_projects['service:' + name]['keep_alive']
        plist = os.path.expanduser('~/Library/LaunchAgents/' + {'mangago':'local.mangago','manga-caddy':'local.manga.caddy'}[name] + '.plist')
        for val in [not init_auto, init_auto]:
            code, j = api('/api/service/toggle', {'name': name, 'field': 'autostart', 'value': val})
            time.sleep(1.0)
            p = P('service:' + name)
            raw = plist_bool(plist, 'RunAtLoad')
            check(f'{name} 开机自启 -> {val}', code == 200 and p['autostart'] == val and raw == ('true' if val else 'false') and p['running'],
                  f"plist={raw} running={p['running']} msg={j.get('message','')}")
        for val in [not init_ka, init_ka]:
            code, j = api('/api/service/toggle', {'name': name, 'field': 'keep_alive', 'value': val})
            time.sleep(2.0)
            p = P('service:' + name)
            raw = plist_bool(plist, 'KeepAlive')
            ok_raw = (raw == 'false') if not val else (raw != 'false' and raw != '')
            check(f'{name} 崩溃拉起 -> {val}', code == 200 and p['keep_alive'] == val and ok_raw and p['running'],
                  f"plist={raw} running={p['running']} msg={j.get('message','')}")
            # 重载后功能恢复
            if name == 'mangago':
                wait_until(lambda: http('http://manga.local/') == '302', 6)
                check(f'{name} 崩溃拉起切换后站点可用', http('http://manga.local/') == '302')
            else:
                wait_until(all_http_ok, 6)
                check(f'{name} 崩溃拉起切换后站点可用', all_http_ok())

    # 额外：开机自启关闭时切换崩溃拉起，仍应把进程拉起来
    plist_caddy = os.path.expanduser('~/Library/LaunchAgents/local.manga.caddy.plist')
    api('/api/service/toggle', {'name': 'manga-caddy', 'field': 'autostart', 'value': False})
    time.sleep(0.5)
    code, j = api('/api/service/toggle', {'name': 'manga-caddy', 'field': 'keep_alive', 'value': True})
    time.sleep(1.5)
    p = P('service:manga-caddy')
    check('manga-caddy 关自启后开崩溃拉起仍运行', code == 200 and p['running'] and p['keep_alive'] and not p['autostart'],
          f"msg={j.get('message','')} running={p['running']}")
    wait_until(all_http_ok, 6)
    check('manga-caddy 关自启后开崩溃拉起站点可用', all_http_ok(), {u: http(u) for u in EXPECT})
    api('/api/service/toggle', {'name': 'manga-caddy', 'field': 'keep_alive', 'value': False})
    time.sleep(1.5)
    api('/api/service/toggle', {'name': 'manga-caddy', 'field': 'autostart', 'value': True})
    time.sleep(0.8)
    check('manga-caddy 额外测试后恢复原状态', P('service:manga-caddy')['running'] and P('service:manga-caddy')['autostart'] and not P('service:manga-caddy')['keep_alive'])
    wait_until(all_http_ok, 6)

    # ---------- 4. 三个网站：重启 / 停止 / 开始 ----------
    for host in ['blog.local', 'main.local', 'manga.local']:
        pid = f'site:{host}'
        before = P(pid)
        code, j = api('/api/site/action', {'host': host, 'action': 'restart'})
        time.sleep(2.0)
        p = P(pid)
        wait_until(lambda: http('http://' + host + '/') == EXPECT['http://' + host + '/'], 5)
        check(f'{host} 重启成功并恢复', code == 200 and p['running'] and p['tone'] == 'on' and http('http://' + host + '/') == EXPECT['http://' + host + '/'],
              f"msg={j.get('message','')} pid={before.get('pid')}->{p.get('pid')}")
        code, j = api('/api/site/action', {'host': host, 'action': 'stop'})
        time.sleep(1.2)
        p = P(pid)
        check(f'{host} 停止成功', code == 200 and (not p['running']) and p['tone'] == 'off', f"msg={j.get('message','')}")
        check(f'{host} 停止后域名不可访问', http('http://' + host + '/') != EXPECT['http://' + host + '/'], http('http://' + host + '/'))
        if host == 'manga.local':
            check('manga.local 停止不影响后端 mangago', P('service:mangago')['running'] and P('service:mangago')['pid'] == before['pid'])
        code, j = api('/api/site/action', {'host': host, 'action': 'start'})
        time.sleep(2.0)
        p = P(pid)
        wait_until(lambda: http('http://' + host + '/') == EXPECT['http://' + host + '/'], 5)
        check(f'{host} 启动成功', code == 200 and p['running'] and p['tone'] == 'on' and http('http://' + host + '/') == EXPECT['http://' + host + '/'],
              f"msg={j.get('message','')} status={p['status']}")

    # ---------- 5. 网站开关：开机自启 / 崩溃拉起（三个都有 LaunchAgent） ----------
    for host, agent in [('blog.local', 'local.blog.mdns'), ('main.local', 'local.main.mdns'), ('manga.local', 'local.manga.mdns')]:
        pid = f'site:{host}'
        init_auto = initial_projects[pid]['autostart']
        init_ka = initial_projects[pid]['keep_alive']
        plist = os.path.expanduser(f'~/Library/LaunchAgents/{agent}.plist')
        for val in [not init_auto, init_auto]:
            code, j = api('/api/site/toggle', {'host': host, 'value': val})
            time.sleep(1.2)
            p = P(pid)
            out = subprocess.run(['launchctl', 'print-disabled', f'gui/{os.getuid()}'], capture_output=True, text=True).stdout
            disabled = f'"{agent}" => disabled' in out
            check(f'{host} 开机自启 -> {val}', code == 200 and p['autostart'] == val and disabled == (not val) and p['running'],
                  f'disabled={disabled} running={p["running"]} msg={j.get("message","")}')
        for val in [not init_ka, init_ka]:
            code, j = api('/api/site/keepalive', {'host': host, 'value': val})
            time.sleep(2.0)
            p = P(pid)
            raw = plist_bool(plist, 'KeepAlive')
            check(f'{host} 崩溃拉起 -> {val}', code == 200 and p['keep_alive'] == val and raw == ('true' if val else 'false') and p['running'],
                  f'plist={raw} running={p["running"]} msg={j.get("message","")}')
            wait_until(lambda: http('http://' + host + '/') == EXPECT['http://' + host + '/'], 5)
            check(f'{host} 崩溃拉起切换后仍可访问', http('http://' + host + '/') == EXPECT['http://' + host + '/'], http('http://' + host + '/'))

finally:
    # 恢复初始开关与运行状态
    print('--- restoring initial state ---')
    for pid, ip in initial_projects.items():
        for field in ['autostart', 'keep_alive']:
            cur = P(pid)
            if cur and cur[field] != ip[field]:
                if ip['kind'] == 'service':
                    api('/api/service/toggle', {'name': ip['name'], 'field': field, 'value': ip[field]})
                else:
                    path = '/api/site/toggle' if field == 'autostart' else '/api/site/keepalive'
                    api(path, {'host': ip['host'], 'value': ip[field]})
                time.sleep(1.2)
    for pid, ip in initial_projects.items():
        p = P(pid)
        if p and p['running'] != ip['running']:
            if ip['kind'] == 'service':
                api('/api/action', {'name': ip['name'], 'action': 'start' if ip['running'] else 'stop'})
            else:
                api('/api/site/action', {'host': ip['host'], 'action': 'start' if ip['running'] else 'stop'})
            time.sleep(1.5)
    time.sleep(1.0)
    final = status()
    print('final:', {p['id']: (p['status'], p['autostart'], p['keep_alive']) for p in final['projects']})
    print('http:', {u: http(u) for u in EXPECT})
    if FAILS:
        print('FAILED:', FAILS)
        sys.exit(1)
    print('ALL PASS')
