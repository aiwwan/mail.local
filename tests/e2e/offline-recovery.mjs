import fs from 'node:fs';
const PORT=9336;
const sleep=ms=>new Promise(r=>setTimeout(r,ms));
const tab=await (await fetch('http://127.0.0.1:'+PORT+'/json/new?'+encodeURIComponent('about:blank'),{method:'PUT'})).json();
const ws=new WebSocket(tab.webSocketDebuggerUrl);
let id=0;const pending=new Map();const events=[];const dialogs=[];
ws.onmessage=e=>{
  const m=JSON.parse(e.data);
  if(m.method==='Page.javascriptDialogOpening'){dialogs.push(m.params.message);ws.send(JSON.stringify({id:++id,method:'Page.handleJavaScriptDialog',params:{accept:true}}));}
  if(m.id&&pending.has(m.id)){const {res,rej}=pending.get(m.id);pending.delete(m.id);m.error?rej(new Error(JSON.stringify(m.error))):res(m.result)}
  else if(m.method)events.push(m);
};
await new Promise(r=>ws.onopen=r);
function send(method,params={}){return new Promise((res,rej)=>{const i=++id;pending.set(i,{res,rej});ws.send(JSON.stringify({id:i,method,params}))})}
async function ev(expr){const r=await send('Runtime.evaluate',{expression:expr,returnByValue:true,awaitPromise:true});if(r.exceptionDetails)return {exc:JSON.stringify(r.exceptionDetails).slice(0,260)};return r.result.value}
async function shot(p){const r=await send('Page.captureScreenshot',{format:'png'});fs.writeFileSync(p,Buffer.from(r.data,'base64'))}
await send('Page.enable');await send('Runtime.enable');await send('Log.enable');await send('Network.enable');
await send('Emulation.setDeviceMetricsOverride',{width:1440,height:900,deviceScaleFactor:1,mobile:false});
const FAILS=[];
function check(n,c,x=''){console.log((c?'PASS ':'FAIL ')+n+(x?'  '+x:''));if(!c)FAILS.push(n)}
async function waitFor(fn,t=9000,i=150){const e=Date.now()+t;let l=null;while(Date.now()<e){try{l=await fn();if(l&&l.ok)return l}catch(err){l={err:String(err)}}await sleep(i)}return l||{ok:false}}
const startCaddy=()=>fetch('http://127.0.0.1:8765/api/action',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({name:'manga-caddy',action:'start'})}).then(r=>r.json());

// ===== A. 正常（127.0.0.1）日志按钮 =====
await send('Page.navigate',{url:'http://127.0.0.1:8765/'});await sleep(1600);
await ev(`document.querySelector('.proj[data-proj-id="service:mangago"] [data-proj-log]').click()`);
await waitFor(async()=>({ok:await ev(`!!document.querySelector('#log .log-pre')`)}),6000);
let a=await ev(`(()=>{const p=document.querySelector('#log .log-pre');return {len:p?p.textContent.length:0,title:document.querySelector('.log-title')?.textContent,hidden:document.getElementById('offline').hidden}})()`);
check('本机页面日志按钮正常打开且有内容', a.len>0&&a.title==='日志 · mangago'&&a.hidden===true, JSON.stringify(a));
await ev(`document.querySelector('#log [data-close-log]').click()`);await sleep(300);
await shot('/tmp/v172-normal.png');

// ===== B. main.local 页面 → 停止 manga-caddy → 断连提示 =====
await send('Page.navigate',{url:'http://main.local/'});await sleep(1700);
check('经 main.local 打开面板正常（5 张卡片）', await ev(`document.querySelectorAll('.proj').length`)===5);
dialogs.length=0;
await ev(`document.querySelector('.proj[data-proj-id="service:manga-caddy"] [data-proj-action="stop"]').click()`);
await sleep(300);
check('停止 80 端口入口服务前有确认弹窗', dialogs.length>=1&&/manga-caddy/.test(dialogs[0])&&/所有经它转发的网站/.test(dialogs[0]), dialogs[0]?dialogs[0].split('\n')[0]:'');
let w=await waitFor(async()=>({ok:await ev(`!document.getElementById('offline').hidden`)}),6000);
check('Caddy 停止后出现断连提示条', w.ok);
let off=await ev(`(()=>{const o=document.getElementById('offline');const r=o.getBoundingClientRect();const a=document.getElementById('offlineLink');return {hidden:o.hidden,detail:document.getElementById('offlineDetail').textContent,link:a.textContent,href:a.getAttribute('href'),bodyOff:document.body.classList.contains('is-offline'),top:Math.round(r.top),w:Math.round(r.width),vh:innerHeight,listOpacity:getComputedStyle(document.getElementById('sys')).opacity}})()`);
check('断连提示说明原因并给出 127.0.0.1:8765 入口、旧数据置灰', /main\.local/.test(off.detail)&&/127\.0\.0\.1:8765/.test(off.detail)&&off.link==='改用 127.0.0.1:8765'&&off.bodyOff&&Number(off.listOpacity)<1, JSON.stringify(off));
await shot('/tmp/v172-offline.png');
// 断连时点日志
const errsBefore=events.length;
await ev(`document.querySelector('.proj[data-proj-id="service:mangago"] [data-proj-log]').click()`);
await waitFor(async()=>({ok:await ev(`!!document.querySelector('#log .log-pre')`)}),5000);
let ol=await ev(`(()=>{const p=document.querySelector('#log .log-pre');return {toast:document.querySelector('.ap-toast')?.textContent||'',title:document.querySelector('.log-title')?.textContent||'',text:p?p.textContent.slice(0,140):''}})()`);
check('断连时点日志不再静默：有 toast 提示且日志区显示原因', /日志加载失败/.test(ol.toast)&&/断开|127\.0\.0\.1:8765|入口服务/.test(ol.text), JSON.stringify(ol).slice(0,240));
await shot('/tmp/v172-offline-log.png');

// ===== C. 通过本机地址恢复 Caddy → 页面应自动重连 =====
const r=await startCaddy();console.log('start caddy:',JSON.stringify(r));
w=await waitFor(async()=>{const s=await ev(`(()=>{const o=document.getElementById('offline');const c=document.querySelector('.proj[data-proj-id="service:manga-caddy"] .proj-status')?.textContent;return {hidden:o.hidden,bodyOff:document.body.classList.contains('is-offline'),status:c,offline:typeof offline!=='undefined'?offline:null}})()`);return {ok:s.hidden&&!s.bodyOff&&s.status==='运行中',s}},9000);
check('Caddy 恢复后页面自动重连（提示条消失、卡片回到运行中）', w.ok, JSON.stringify(w.s));
check('恢复后旧数据不再置灰', await ev(`getComputedStyle(document.getElementById('sys')).opacity`)==='1');
await ev(`document.querySelector('#log [data-close-log]').click()`);await sleep(300);
await ev(`document.querySelector('.proj[data-proj-id="service:mangago"] [data-proj-log]').click()`);
w=await waitFor(async()=>({ok:await ev(`!!document.querySelector('#log .log-pre')&&document.querySelector('#log .log-pre').textContent.length>0`)}),6000);
const rec=await ev(`(()=>{const p=document.querySelector('#log .log-pre');return {len:p?p.textContent.length:0,toast:document.querySelector('.ap-toast')?.textContent||''}})()`);
check('恢复后日志按钮恢复正常', w.ok&&rec.len>0, JSON.stringify(rec));
await shot('/tmp/v172-recovered.png');

// 控制台错误（断连时的 fetch 已被捕获，不应有 uncaught）
const errs=events.filter(e=>e.method==='Runtime.exceptionThrown').map(e=>JSON.stringify(e.params).slice(0,200));
console.log('uncaught exceptions:',JSON.stringify(errs));
if(errs.length)FAILS.push('uncaught exceptions');
console.log('\nFAILS:',FAILS.length?JSON.stringify(FAILS):'none');
ws.close();process.exit(FAILS.length?1:0);
