import {execFileSync} from 'node:child_process';
const PORT=9335, B='http://127.0.0.1:8765';
const sleep=ms=>new Promise(r=>setTimeout(r,ms));
let tab;
for(let i=0;i<25;i++){
  try{tab=await (await fetch('http://127.0.0.1:'+PORT+'/json/new?'+encodeURIComponent('about:blank'),{method:'PUT'})).json();if(tab.webSocketDebuggerUrl)break}catch(e){}
  await sleep(300);
}
if(!tab||!tab.webSocketDebuggerUrl){console.error('chrome not ready');process.exit(2)}
const ws=new WebSocket(tab.webSocketDebuggerUrl);
let id=0;const pending=new Map();const events=[];const dialogs=[];
ws.onmessage=e=>{
  const m=JSON.parse(e.data);
  if(m.method==='Page.javascriptDialogOpening'){
    dialogs.push({type:m.params.type,message:m.params.message});
    ws.send(JSON.stringify({id:++id,method:'Page.handleJavaScriptDialog',params:{accept:true}}));
  }
  if(m.id&&pending.has(m.id)){const {res,rej}=pending.get(m.id);pending.delete(m.id);m.error?rej(new Error(JSON.stringify(m.error))):res(m.result)}
  else if(m.method)events.push(m);
};
await new Promise(r=>ws.onopen=r);
function send(method,params={}){return new Promise((res,rej)=>{const i=++id;pending.set(i,{res,rej});ws.send(JSON.stringify({id:i,method,params}))})}
async function ev(expr){const r=await send('Runtime.evaluate',{expression:expr,returnByValue:true,awaitPromise:true});if(r.exceptionDetails)throw new Error(JSON.stringify(r.exceptionDetails).slice(0,400));return r.result.value}
await send('Page.enable');await send('Runtime.enable');await send('Log.enable');await send('Network.enable');
await send('Emulation.setDeviceMetricsOverride',{width:1200,height:1100,deviceScaleFactor:1,mobile:false});
await send('Page.navigate',{url:B+'/'});await sleep(1500);

const FAILS=[];
function check(name,cond,extra=''){console.log((cond?'PASS ':'FAIL ')+name+(extra?'  '+extra:''));if(!cond)FAILS.push(name)}
const getStatus=async()=>{const r=await fetch(B+'/api/status',{cache:'no-store'});return r.json()};
const projOf=(d,pid)=>d.projects.find(p=>p.id===pid);
const toast=()=>ev(`document.querySelector('.toast')?.textContent||''`);
const click=sel=>ev(`(()=>{const el=document.querySelector(${JSON.stringify(sel)});if(!el)return 'NOELEM';if(el.disabled)return 'DISABLED';el.click();return 'OK'})()`);
async function waitFor(fn,timeout=12000,interval=150){
  const end=Date.now()+timeout;let last=null;
  while(Date.now()<end){try{last=await fn();if(last&&last.ok)return last}catch(e){last={err:String(e)}}await sleep(interval)}
  return last||{ok:false};
}
function http(url){
  try{return execFileSync('curl',['-s','-o','/dev/null','-m','4','-w','%{http_code}',url],{encoding:'utf8'}).trim()||'000'}
  catch(e){return (e.stdout||'').trim()||'000'}
}
const ids=['service:mangago','service:manga-caddy','site:blog.local','site:main.local','site:manga.local'];
const expHttp={'blog.local':'200','main.local':'200','manga.local':'302'};
const d0=await getStatus();
const init={};for(const pid of ids)init[pid]=projOf(d0,pid);
console.log('version',d0.version,'initial',JSON.stringify(Object.fromEntries(ids.map(i=>[i,{st:init[i].status,auto:init[i].autostart,ka:init[i].keep_alive,canAuto:init[i].can_autostart,canKa:init[i].can_keep_alive}]))));

// 卡片与开关可用性（5 个项目都具备 LaunchAgent，所以应全部可用）
for(const pid of ids){
  const info=await ev(`(()=>{const c=document.querySelector('.proj[data-proj-id="${pid}"]');if(!c)return null;
    return {buttons:[...c.querySelectorAll('.proj-controls button')].map(b=>b.textContent.trim()),
      switches:[...c.querySelectorAll('.switches input[type=checkbox]')].map(x=>({label:x.getAttribute('aria-label'),checked:x.checked,disabled:x.disabled})),
      grey:c.querySelectorAll('.switch.is-disabled').length}})()`);
  check(`${pid} 卡片含 重启/停止/日志 与 两个开关且均可用`, !!info && info.buttons.join(',')==='重启,停止,日志' && info.switches.length===2 && info.switches.every(s=>!s.disabled) && info.grey===0, JSON.stringify(info));
}

try{
  for(const pid of ids){
    const isSite=pid.startsWith('site:');
    const host=isSite?pid.slice(5):null;
    const name=pid.split(':')[1];
    const url=host?('http://'+host+'/'):null;
    console.log('\n===== '+name+' ('+pid+') =====');

    // 1. 重启
    let oldPid=projOf(await getStatus(),pid).pid||0;
    let r=await click(`.proj[data-proj-id="${pid}"] [data-proj-action="restart"]`);
    await sleep(350);const tRe=await toast();
    check(`${name} 重启按钮可点击`, r==='OK', `toast="${tRe}"`);
    let w=await waitFor(async()=>{const p=projOf(await getStatus(),pid);const ok=p.running&&p.tone==='on'&&(p.pid!==oldPid||!isSite);return {ok,p}},12000);
    await sleep(150);
    let p=projOf(await getStatus(),pid);
    check(`${name} 重启后运行中且 PID 变化`, p.running&&p.tone==='on'&&(isSite||p.pid!==oldPid), `pid ${oldPid} -> ${p.pid} status=${p.status}`);
    if(url){const c=await waitFor(async()=>({ok:http(url)===expHttp[host],c:http(url)}),8000);check(`${name} 重启后可访问`, c.ok, `HTTP ${c.c}`)}

    if(pid==='site:manga.local'){var mangagoPidBefore=projOf(await getStatus(),'service:mangago').pid}

    // 2. 停止
    r=await click(`.proj[data-proj-id="${pid}"] [data-proj-action="stop"]`);
    await sleep(350);const tStop=await toast();
    check(`${name} 停止按钮可点击`, r==='OK', `toast="${tStop}"`);
    w=await waitFor(async()=>{const pp=projOf(await getStatus(),pid);return {ok:!pp.running&&pp.tone==='off'&&pp.status==='已停止',pp}},10000);
    check(`${name} 停止后状态为已停止`, w.ok&&(isSite||!(projOf(await getStatus(),pid).pid)), `status=${w.pp&&w.pp.status}`);
    if(url){const c=http(url);check(`${name} 停止后不可访问`, c!==expHttp[host], `HTTP ${c}`)}
    if(pid==='site:main.local'){
      const alive=http('http://127.0.0.1:8765/')==='200';
      check('main.local 停止后面板自身仍在运行', alive, `panel ${http('http://127.0.0.1:8765/')}`);
    }
    if(pid==='site:manga.local'){
      const d=await getStatus();const g=projOf(d,'service:mangago');
      check('manga.local 停止不影响后端 mangago', g.running&&g.pid===mangagoPidBefore, `mangago pid=${g.pid} (${mangagoPidBefore})`);
    }
    const hasStart=await ev(`!!document.querySelector('.proj[data-proj-id="${pid}"] [data-proj-action="start"]')`);
    check(`${name} 停止后按钮变为启动`, hasStart);

    // 3. 启动
    r=await click(`.proj[data-proj-id="${pid}"] [data-proj-action="start"]`);
    await sleep(350);const tStart=await toast();
    check(`${name} 启动按钮可点击`, r==='OK', `toast="${tStart}"`);
    w=await waitFor(async()=>{const pp=projOf(await getStatus(),pid);return {ok:pp.running&&pp.tone==='on'&&!!pp.pid,pp}},12000);
    p=projOf(await getStatus(),pid);
    check(`${name} 启动后恢复运行中`, p.running&&p.tone==='on'&&!!p.pid, `status=${p.status} pid=${p.pid||'-'}`);
    if(url){const c=await waitFor(async()=>({ok:http(url)===expHttp[host],c:http(url)}),8000);check(`${name} 启动后可访问`, c.ok, `HTTP ${c.c}`)}

    // 4. 日志
    r=await click(`.proj[data-proj-id="${pid}"] [data-proj-log="${pid}"]`);
    await sleep(700);
    const logInfo=await ev(`(()=>{const dlg=document.getElementById('logDialog');const pre=document.getElementById('logPre');return {visible:!!dlg&&dlg.open,title:document.getElementById('logTitle')?.textContent||'',len:pre?pre.textContent.length:0}})()`);
    check(`${name} 日志按钮打开日志且有内容`, r==='OK'&&logInfo.visible&&logInfo.len>0, JSON.stringify(logInfo));
    await ev(`document.getElementById('logClose')?.click()`);await sleep(350);
    const closed=await ev(`(()=>{const dlg=document.getElementById('logDialog');const pre=document.getElementById('logPre');return !!dlg&&!dlg.open&&pre.textContent.trim().length===0})()`);
    check(`${name} 日志可关闭`, closed);

    // 5. 开机自启：切换 -> 校验 DOM/后端/plist -> 还原
    const initAuto=init[pid].autostart;
    r=await click(`[data-pauto="${pid}"]`);
    check(`${name} 开机自启开关可点击`, r==='OK');
    w=await waitFor(async()=>{const pp=projOf(await getStatus(),pid);return {ok:pp.autostart===!initAuto&&pp.running,pp}},8000);
    await sleep(250);
    let domChk=await ev(`document.querySelector('[data-pauto="${pid}"]').checked`);
    p=projOf(await getStatus(),pid);
    check(`${name} 开机自启切换生效`, p.autostart===!initAuto&&p.running&&domChk===p.autostart, `autostart=${p.autostart} running=${p.running} dom=${domChk}`);
    r=await click(`[data-pauto="${pid}"]`);
    w=await waitFor(async()=>{const pp=projOf(await getStatus(),pid);return {ok:pp.autostart===initAuto&&pp.running,pp}},8000);
    await sleep(250);
    p=projOf(await getStatus(),pid);
    check(`${name} 开机自启还原`, p.autostart===initAuto&&p.running, `autostart=${p.autostart} running=${p.running}`);
    if(url){const c=await waitFor(async()=>({ok:http(url)===expHttp[host],c:http(url)}),8000);if(!c.ok)check(`${name} 自启切换后仍可访问`, false, `HTTP ${c.c}`)}

    // 6. 崩溃拉起：切换 -> 校验 -> 还原
    const initKa=init[pid].keep_alive;
    r=await click(`[data-pka="${pid}"]`);
    check(`${name} 崩溃拉起开关可点击`, r==='OK');
    w=await waitFor(async()=>{const pp=projOf(await getStatus(),pid);return {ok:pp.keep_alive===!initKa&&pp.running&&pp.tone==='on',pp}},12000);
    await sleep(250);
    domChk=await ev(`document.querySelector('[data-pka="${pid}"]').checked`);
    p=projOf(await getStatus(),pid);
    check(`${name} 崩溃拉起切换生效`, p.keep_alive===!initKa&&p.running&&p.tone==='on'&&domChk===p.keep_alive, `keep_alive=${p.keep_alive} running=${p.running} status=${p.status} dom=${domChk}`);
    if(url){const c=await waitFor(async()=>({ok:http(url)===expHttp[host],c:http(url)}),8000);check(`${name} 崩溃拉起切换后仍可访问`, c.ok, `HTTP ${c.c}`)}
    r=await click(`[data-pka="${pid}"]`);
    w=await waitFor(async()=>{const pp=projOf(await getStatus(),pid);return {ok:pp.keep_alive===initKa&&pp.running&&pp.tone==='on',pp}},12000);
    await sleep(250);
    p=projOf(await getStatus(),pid);
    check(`${name} 崩溃拉起还原`, p.keep_alive===initKa&&p.running&&p.tone==='on', `keep_alive=${p.keep_alive} running=${p.running} status=${p.status}`);
    if(url){const c=await waitFor(async()=>({ok:http(url)===expHttp[host],c:http(url)}),8000);if(!c.ok)check(`${name} 还原后可访问`, false, `HTTP ${c.c}`)}
  }
}finally{
  console.log('\n--- 兜底恢复 ---');
  for(let k=0;k<2;k++){
    const cur=await getStatus();
    let fixed=false;
    for(const pid of ids){
      const ip=init[pid], p=projOf(cur,pid), isSite=pid.startsWith('site:');
      for(const field of ['autostart','keep_alive']){
        if(p[field]!==ip[field]){
          fixed=true;
          const path=isSite?(field==='autostart'?'/api/site/toggle':'/api/site/keepalive'):'/api/service/toggle';
          const body=isSite?{host:pid.slice(5),value:ip[field]}:{name:pid.split(':')[1],field,value:ip[field]};
          await ev(`fetch(${JSON.stringify(path)},{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(${JSON.stringify(body)})}).then(r=>r.text())`);
          await sleep(1200);
        }
      }
      const p2=projOf(await getStatus(),pid);
      if(!p2.running){
        fixed=true;
        const body=isSite?{host:pid.slice(5),action:'start'}:{name:pid.split(':')[1],action:'start'};
        await ev(`fetch(${JSON.stringify(isSite?'/api/site/action':'/api/action')},{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(${JSON.stringify(body)})}).then(r=>r.text())`);
        await sleep(1200);
      }
    }
    if(!fixed)break;
  }
  await sleep(800);
  const fin=await getStatus();
  console.log('final', JSON.stringify(Object.fromEntries(ids.map(i=>[i,{st:projOf(fin,i).status,auto:projOf(fin,i).autostart,ka:projOf(fin,i).keep_alive,running:projOf(fin,i).running}]))));
  console.log('http', JSON.stringify({main:http('http://main.local/'),blog:http('http://blog.local/'),manga:http('http://manga.local/')}));
  const errs=events.filter(e=>e.method==='Runtime.exceptionThrown'||(e.method==='Log.entryAdded'&&e.params.entry.level==='error')||(e.method==='Runtime.consoleAPICalled'&&e.params.type==='error')).map(e=>JSON.stringify(e.params).slice(0,200));
  const bad=events.filter(e=>e.method==='Network.responseReceived'&&e.params.response.status>=400).map(e=>e.params.response.status+' '+e.params.response.url);
  console.log('console errors:',JSON.stringify(errs));
  console.log('http errors:',JSON.stringify(bad));
  console.log('confirm dialogs:',JSON.stringify(dialogs.map(x=>x.type)));
  if(errs.length||bad.length)FAILS.push('console/http errors');
  console.log('\nFAILS:',FAILS.length?JSON.stringify(FAILS):'none');
  ws.close();
  process.exit(FAILS.length?1:0);
}
