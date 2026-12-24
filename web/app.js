'use strict';
/* Mac mini 面板前端（Atmospheric Glass 第一版移植，2026-12-24）：
   视觉为深海军蓝玻璃风，数据全部来自真实 /api/status，操作走原有 API。 */
const token=new URLSearchParams(location.search).get('token')||'';
const H=token?{'X-Token':token}:{};
const esc=s=>String(s??'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));

let statusData=null;
let servicesByName={};
const openFolds=new Set();
let firstPaint=true;
let lastInteract=0;
['pointerdown','keydown','input'].forEach(t=>document.addEventListener(t,()=>{lastInteract=Date.now()},true));

/* 筛选/搜索状态（纯前端，轮询重渲染时保留） */
let filterKind='all',searchQuery='';

const listEl=document.getElementById('list');
const auxEl=document.getElementById('aux');

/* 侧栏时钟 */
(function(){
  const el=document.getElementById('clock');
  const tick=()=>{el.textContent=new Date().toLocaleTimeString('zh-CN',{hour12:false})};
  tick();setInterval(tick,1000);
})();

/* ---------- 断连检测（经 .local 域名访问时，Caddy 被停会让面板后端不可达） ---------- */
let offline=false,offlineTimer=0;
const isLoopback=()=>['127.0.0.1','localhost','::1','[::1]'].includes(location.hostname);
function offlineHint(){
  if(isLoopback())return '本机面板进程（127.0.0.1:8765）暂时无法访问，稍后会自动重试。';
  return '当前页面经 '+location.host+' 访问，它的入口服务（如 manga-caddy）可能已停止；本机可改用 http://127.0.0.1:8765/ 打开面板并重新启动。';
}
function scheduleOfflineRetry(){clearTimeout(offlineTimer);offlineTimer=setTimeout(()=>{if(offline)refresh(true)},2500)}
function setOffline(on){
  if(offline===on)return;
  offline=on;
  document.body.classList.toggle('is-offline',on);
  const el=document.getElementById('offline');
  clearTimeout(offlineTimer);
  if(el){
    el.hidden=!on;
    if(on){
      document.getElementById('offlineDetail').textContent=offlineHint();
      const a=document.getElementById('offlineLink');
      if(isLoopback()){a.textContent='刷新重试';a.href='#';a.onclick=e=>{e.preventDefault();location.reload()}}
      else{a.textContent='改用 127.0.0.1:8765';a.href='http://127.0.0.1:8765/'+location.search;a.onclick=null}
    }
  }
  if(on)scheduleOfflineRetry();
}

/* ---------- 网络 ---------- */
async function api(path,opts){
  let r;
  try{r=await fetch(path,{headers:H,...opts})}
  catch(e){setOffline(true);throw new Error('无法连接面板后端')}
  setOffline(false);
  return r.json();
}
async function post(path,body){
  try{
    const d=await api(path,{method:'POST',headers:{...H,'Content-Type':'application/json'},body:JSON.stringify(body||{})});
    toast(d.message||d.error||'完成');
    if(document.getElementById('sheet-root').hidden)refresh(true);
    return d;
  }catch(e){toast('请求失败：'+(e&&e.message?e.message:e));return {ok:false,error:String(e)}}
}
const act=(name,action)=>post('/api/action',{name,action});
const adopt=pid=>post('/api/adopt',{pid});
const ignorePid=pid=>post('/api/ignore',{pid});
const unignore=()=>post('/api/unignore',{});
const toggle=(name,field,value)=>post('/api/service/toggle',{name,field,value});
const refreshMdns=host=>post('/api/mdns/refresh',{host:host||''});
const forceMdns=host=>post('/api/mdns/refresh',{host,force:true});
const importAgent=label=>post('/api/import',{label});
const siteToggle=(host,value)=>post('/api/site/toggle',{host,value});
const siteKeepAlive=(host,value)=>post('/api/site/keepalive',{host,value});
function siteAct(host,action){
  const sd=((statusData&&statusData.sites)||[]).find(x=>(x.hosts||[])[0]===host);
  if(action==='stop'&&sd&&sd.backend_self&&!confirm('停止 '+host+' 会注销该域名的 mDNS 注册，你将暂时无法通过 '+host+' 访问面板。\n本机仍可用 http://127.0.0.1:8765 访问并重新启动。确定继续？'))return;
  post('/api/site/action',{host,action});
}
async function delSvc(name){if(confirm('删除登记「'+name+'」？会先停止它，程序文件不动。'))post('/api/service/delete',{name})}
function projById(id){return ((statusData&&statusData.projects)||[]).find(p=>p.id===id)||null}
function projAct(id,action){
  const p=projById(id);
  if(!p)return;
  if(p.kind==='service'){
    if(action==='stop'&&Number(p.port)===80){
      const tip='停止 '+p.name+' 后，所有经它转发的网站（main.local / blog.local / manga.local 等）都会无法访问。\n'+
        (isLoopback()?'':'当前页面通过 '+location.host+' 访问，停止后本页会断开与面板的连接；')+
        '本机仍可用 http://127.0.0.1:8765 打开面板并重新启动。\n确定继续？';
      if(!confirm(tip))return;
    }
    act(p.name,action);
  } else siteAct(p.host,action);
}

/* ---------- Toast ---------- */
(function(){
  const host=document.getElementById('toast-host');
  const LIFE=2200;
  let current=null,timer=0;
  function remove(){
    if(!current)return;
    clearTimeout(timer);
    const node=current;current=null;
    node.classList.remove('show');
    window.setTimeout(()=>node.remove(),260);
  }
  window.toast=function(message){
    remove();
    const node=document.createElement('div');
    node.className='toast';
    node.setAttribute('role','status');
    node.innerHTML='<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M4 12.5l5 5L20 6.5"/></svg>';
    const msg=document.createElement('span');
    msg.textContent=String(message??'');
    node.appendChild(msg);
    host.appendChild(node);
    current=node;
    requestAnimationFrame(()=>node.classList.add('show'));
    timer=window.setTimeout(remove,LIFE);
  };
})();

/* ---------- 日志弹窗 ---------- */
const logDialog=document.getElementById('logDialog');
function renderLog(title,sub,text){
  document.getElementById('logTitle').textContent=title;
  document.getElementById('logSub').textContent=sub||'';
  const pre=document.getElementById('logPre');
  pre.textContent=text||'（暂无日志）';
  if(!logDialog.open)logDialog.showModal();
  pre.scrollTop=pre.scrollHeight;
}
document.getElementById('logClose').addEventListener('click',()=>logDialog.close());
logDialog.addEventListener('click',e=>{if(e.target===logDialog)logDialog.close()});
logDialog.addEventListener('close',()=>{
  document.getElementById('logPre').textContent='';
  refresh(true);
});
async function showLog(name){
  try{
    const d=await api('/api/log?name='+encodeURIComponent(name));
    renderLog('日志 · '+name,'',d.log||d.error);
  }catch(e){
    toast('日志加载失败：'+(e&&e.message?e.message:e));
    renderLog('日志 · '+name,'',offlineHint()+'\n\n后端恢复后这里会自动重连；也可以关闭本日志后重试。');
  }
}
async function showProjectLog(id){
  const p=projById(id);
  if(!p)return;
  if(p.kind==='service'){showLog(p.name);return}
  try{
    const d=await api('/api/mdns/log?host='+encodeURIComponent(p.host));
    renderLog('日志 · '+p.name,d.source||'',d.log||d.error);
  }catch(e){
    toast('日志加载失败：'+(e&&e.message?e.message:e));
    renderLog('日志 · '+p.name,'',offlineHint()+'\n\n后端恢复后这里会自动重连；也可以关闭本日志后重试。');
  }
}

/* ---------- 底部 Sheet（新增/编辑服务，拖拽关闭） ---------- */
const sheetRoot=document.getElementById('sheet-root');
const sheet=document.getElementById('formSheet');
const backdrop=document.getElementById('sheetBackdrop');
const sheetGrab=document.getElementById('sheetGrab');
const sheetHeader=sheet.querySelector('.sheet-header');
let sheetOpen=false,sheetOpener=null,prevOverflow='',drag=null;

function openSheet(opener){
  sheetOpener=opener||document.activeElement;
  prevOverflow=document.body.style.overflow;
  sheetRoot.hidden=false;
  sheet.style.transform='';
  sheet.classList.remove('is-dragging');
  document.body.style.overflow='hidden';
  requestAnimationFrame(()=>{
    sheet.classList.add('is-open');
    backdrop.classList.add('is-visible');
  });
  document.addEventListener('keydown',onSheetKey);
  sheet.focus({preventScroll:true});
  sheetOpen=true;
}
function closeSheet(){
  if(!sheetOpen)return;
  sheetOpen=false;
  sheet.classList.remove('is-open','is-dragging');
  sheet.style.transform='';
  backdrop.classList.remove('is-visible');
  document.removeEventListener('keydown',onSheetKey);
  document.body.style.overflow=prevOverflow;
  window.setTimeout(()=>{if(!sheet.classList.contains('is-open'))sheetRoot.hidden=true},280);
  if(sheetOpener&&sheetOpener.isConnected)sheetOpener.focus({preventScroll:true});
  refresh(true);
}
function onSheetKey(e){if(e.key==='Escape'){e.preventDefault();closeSheet()}}
backdrop.addEventListener('pointerdown',e=>{e.preventDefault();closeSheet()});

function cleanupDrag(){
  window.removeEventListener('pointermove',onGrabMove);
  window.removeEventListener('pointerup',onGrabUp);
  window.removeEventListener('pointercancel',onGrabCancel);
  if(drag){
    try{if(sheet.hasPointerCapture&&sheet.hasPointerCapture(drag.id))sheet.releasePointerCapture(drag.id)}catch(e){}
    drag=null;
  }
}
function startDrag(e){
  if(!sheetOpen||e.button!==0||drag)return;
  drag={id:e.pointerId,startX:e.clientX,startY:e.clientY,state:'tracking',dy:0,samples:[{t:performance.now(),y:e.clientY}]};
  window.addEventListener('pointermove',onGrabMove);
  window.addEventListener('pointerup',onGrabUp);
  window.addEventListener('pointercancel',onGrabCancel);
}
function onGrabMove(e){
  if(!drag||e.pointerId!==drag.id)return;
  const dx=e.clientX-drag.startX,dy=e.clientY-drag.startY;
  if(drag.state==='tracking'){
    if(Math.abs(dx)<=8&&Math.abs(dy)<=8)return;
    drag.state='dragging';
    sheet.classList.add('is-dragging');
    try{sheet.setPointerCapture(drag.id)}catch(err){}
  }
  drag.dy=dy;
  drag.samples.push({t:performance.now(),y:e.clientY});
  if(drag.samples.length>12)drag.samples.shift();
  const off=dy<0?dy*0.15:dy;
  sheet.style.transform='translate(-50%, '+off+'px)';
}
function dragVelocity(){
  if(!drag||!drag.samples.length)return 0;
  const s=drag.samples,last=s[s.length-1];
  let first=last;
  for(let i=s.length-1;i>=0;i--){if(last.t-s[i].t>=80){first=s[i];break}}
  const dt=last.t-first.t;
  return dt>0?(last.y-first.y)/dt:0;
}
function onGrabUp(e){
  if(!drag||e.pointerId!==drag.id)return;
  const wasDragging=drag.state==='dragging',dy=drag.dy,v=dragVelocity();
  cleanupDrag();
  if(!wasDragging)return;
  sheet.classList.remove('is-dragging');
  sheet.style.transform='';
  if(dy>40||v>0.5)closeSheet();
}
function onGrabCancel(e){
  if(!drag||e.pointerId!==drag.id)return;
  cleanupDrag();
  sheet.classList.remove('is-dragging');
  sheet.style.transform='';
}
sheetGrab.addEventListener('pointerdown',startDrag);
sheetHeader.addEventListener('pointerdown',startDrag);

/* 表单 */
function openForm(name,opener){
  const s=name?servicesByName[name]:null;
  document.getElementById('sheetTitle').textContent=s?'编辑服务':'新增服务';
  const set=(id,v)=>{document.getElementById(id).value=v??''};
  set('f_orig',s?s.name:'');set('f_name',s?s.name:'');set('f_group',s?(s.group||''):'Web 服务');
  set('f_port',s&&s.port?s.port:'');set('f_command',s?s.command:'');set('f_cwd',s?s.cwd:'');
  set('f_url',s?s.url:'');set('f_desc',s?s.desc:'');set('f_match',s?s.match:'');
  document.getElementById('f_autostart').checked=!!(s&&s.autostart);
  document.getElementById('f_keepalive').checked=!!(s&&s.keep_alive);
  openSheet(opener);
}
async function saveForm(){
  const v=id=>document.getElementById(id).value.trim();
  const svc={name:v('f_name'),group:v('f_group')||'服务',desc:v('f_desc'),command:v('f_command'),
    cwd:v('f_cwd'),port:parseInt(v('f_port'),10)||0,url:v('f_url'),match:v('f_match'),
    autostart:document.getElementById('f_autostart').checked,
    keep_alive:document.getElementById('f_keepalive').checked};
  if(!svc.name||!svc.command){
    toast(svc.name?'启动命令必填':'名称必填');
    document.getElementById(svc.name?'f_command':'f_name').focus();
    return;
  }
  const d=await post('/api/service',{service:svc,original_name:v('f_orig')});
  if(d&&d.ok)closeSheet();
}
document.getElementById('addBtn').addEventListener('click',e=>openForm('',e.currentTarget));
document.getElementById('sheetCancel').addEventListener('click',closeSheet);
document.getElementById('serviceForm').addEventListener('submit',e=>{e.preventDefault();saveForm()});

/* ---------- Popover（项目详细设置） ---------- */
const popEl=document.getElementById('popover');
let popState=null;

function placePop(trigger){
  const GAP=8,M=8;
  const t=trigger.getBoundingClientRect();
  const mw=popEl.offsetWidth,mh=popEl.offsetHeight;
  const below=t.bottom+GAP,above=t.top-GAP-mh;
  const useTop=window.innerHeight-M-below<mh&&above>=M;
  let top=useTop?above:below;
  let left=t.left+t.width/2-mw/2;
  top=Math.min(Math.max(top,M),Math.max(M,window.innerHeight-mh-M));
  left=Math.min(Math.max(left,M),Math.max(M,window.innerWidth-mw-M));
  popEl.style.top=top+'px';
  popEl.style.left=left+'px';
  popEl.style.transformOrigin=useTop?'bottom center':'top center';
}
function onPopOutside(e){
  if(!popState)return;
  if(popEl.contains(e.target)||popState.trigger.contains(e.target))return;
  closePopover();
}
function onPopKey(e){
  if(e.key==='Escape'){e.preventDefault();closePopover({restore:true})}
}
function onPopScroll(e){
  if(popState&&popEl.contains(e.target))return;
  closePopover();
}
function onPopResize(){if(popState)placePop(popState.trigger)}

function closePopover(opts){
  if(!popState)return;
  const trigger=popState.trigger;
  popState=null;
  popEl.classList.remove('is-visible');
  document.removeEventListener('pointerdown',onPopOutside,true);
  document.removeEventListener('keydown',onPopKey,true);
  window.removeEventListener('scroll',onPopScroll,true);
  window.removeEventListener('resize',onPopResize);
  window.setTimeout(()=>{if(!popState){popEl.hidden=true;popEl.innerHTML=''}},160);
  document.querySelectorAll('[data-proj-menu][aria-expanded="true"]').forEach(el=>el.setAttribute('aria-expanded','false'));
  if(opts&&opts.restore&&trigger&&trigger.isConnected)trigger.focus({preventScroll:true});
}
function openPopover(kind,key,trigger,html,role){
  if(popState&&popState.kind===kind&&popState.key===key){closePopover({restore:true});return}
  if(popState)closePopover();
  popState={kind,key,trigger};
  popEl.setAttribute('role',role||'dialog');
  popEl.innerHTML=html;
  popEl.hidden=false;
  trigger.setAttribute('aria-expanded','true');
  placePop(trigger);
  requestAnimationFrame(()=>{if(popState){popEl.classList.add('is-visible');placePop(trigger)}});
  document.addEventListener('pointerdown',onPopOutside,true);
  document.addEventListener('keydown',onPopKey,true);
  window.addEventListener('scroll',onPopScroll,true);
  window.addEventListener('resize',onPopResize);
}
async function copyText(t){
  try{await navigator.clipboard.writeText(t)}
  catch(e){const ta=document.createElement('textarea');ta.value=t;document.body.appendChild(ta);ta.select();document.execCommand('copy');ta.remove()}
  toast('已复制命令');
}
popEl.addEventListener('click',e=>{
  if(e.target.closest('[data-pop-close]')){closePopover();return}
  const btn=e.target.closest('[data-pop]');
  if(!btn)return;
  const val=btn.getAttribute('data-pop');
  if(val==='copy'){copyText(btn.getAttribute('data-copy')||'');closePopover({restore:true});return}
  const idx=val.indexOf(':');
  const action=idx<0?val:val.slice(0,idx),key=idx<0?'':val.slice(idx+1);
  closePopover({restore:true});
  if(action==='edit')openForm(key);
  else if(action==='delete')delSvc(key);
  else if(action==='mdns-refresh')refreshMdns(key);
  else if(action==='mdns-force')forceMdns(key);
});

/* ---------- 项目图标：名称哈希固定渐变 + 首字母 ---------- */
const ICON_GRADIENTS=[
  ['#8E44AD','#5856D6'],['#0A6CFF','#67e8f9'],['#5856D6','#60a5fa'],['#0B7285','#2dd4bf'],
  ['#D6336C','#fb7185'],['#C2410C','#fbbf24'],['#1E8E3E','#34d399'],['#0E7490','#67e8f9'],
  ['#8B5E3C','#d6a05a'],['#475569','#94a3c4'],['#0F8A7B','#34d399'],['#D92D20','#fb7185']
];
function hashName(s){
  let h=2166136261>>>0;
  for(let i=0;i<s.length;i++){h^=s.charCodeAt(i);h=Math.imul(h,131)>>>0}
  return h>>>0;
}
function iconGradient(name){return ICON_GRADIENTS[hashName(String(name).toLowerCase())%ICON_GRADIENTS.length]}
function iconInitial(name){
  const m=String(name||'').trim().match(/[A-Za-z0-9\u4e00-\u9fff]/);
  return (m?m[0]:'?').toUpperCase();
}
function iconStyle(name){
  const g=iconGradient(name);
  return 'background:linear-gradient(140deg,'+g[0]+','+g[1]+')';
}

/* ---------- 项目卡片 ---------- */
function cpuText(cpu){
  cpu=Number(cpu)||0;
  if(cpu<=0)return '0%';
  if(cpu>=10)return Math.round(cpu)+'%';
  const r=Math.round(cpu*10)/10;
  return (Number.isInteger(r)?r.toFixed(0):r.toFixed(1))+'%';
}
function memText(mb){
  mb=Number(mb)||0;
  if(mb<=0)return '0 MB';
  if(mb>=1024)return (mb/1024).toFixed(1)+' GB';
  return Math.round(mb)+' MB';
}
function switchChip(label,attrs,checked,disabled,hint){
  const tip=disabled&&hint?' title="'+esc(hint)+'"':'';
  const aria=esc(label)+(disabled&&hint?'，'+esc(hint):'');
  return '<label class="switch'+(disabled?' is-disabled':'')+'"'+tip+'><span>'+esc(label)+'</span>'+
    '<input type="checkbox" '+(checked?'checked ':'')+(disabled?'disabled ':'')+attrs+' aria-label="'+aria+'"'+tip+'></label>';
}
function meterHtml(label,value,pct){
  const p=Math.max(0,Math.min(100,pct));
  const cls=p>=85?'hot':p>=70?'warn':'';
  return '<div><div class="meter-head"><span>'+esc(label)+'</span><b>'+esc(value)+'</b></div>'+
    '<div class="meter"><i class="'+cls+'" style="width:'+p.toFixed(1)+'%"></i></div></div>';
}
function projectAddr(p){
  if(p.kind==='site')return p.host||p.name;
  const s=servicesByName[p.name]||{};
  if(s.url)return s.url.replace(/^https?:\/\//,'').replace(/\/$/,'');
  if(p.port)return '端口 '+p.port+(p.port_open?' · 监听中':'');
  return s.group||'服务';
}
function projectCard(p,d){
  const id=esc(p.id);
  const sys=d.system||{};
  const memTotalMB=(Number(sys.mem_total_gb)||0)*1024;
  const hasPid=Number(p.pid)>0;
  const cpuVal=hasPid?Math.max(0,Number(p.cpu)||0):0;
  const memMB=hasPid?Math.max(0,Number(p.mem_mb)||0):0;
  const statusCls=p.tone==='on'?'running':p.tone==='warn'?'warn':'stopped';
  let actions='';
  if(p.running){
    actions='<button type="button" class="btn-ghost" data-proj-action="restart" data-proj="'+id+'">重启</button>'+
      '<button type="button" class="btn-ghost danger" data-proj-action="stop" data-proj="'+id+'">停止</button>';
  }else{
    actions='<button type="button" class="btn-ghost go" data-proj-action="start" data-proj="'+id+'">启动</button>';
  }
  actions+='<button type="button" class="btn-ghost" data-proj-log="'+id+'">日志</button>';
  const addr=projectAddr(p);
  const addrHtml=p.url?'<a href="'+esc(p.url)+'" target="_blank" rel="noopener">'+esc(addr)+'</a>':esc(addr);
  return '<div class="proj-wrap"><article class="proj glass'+(p.running?'':' is-stopped')+'" data-proj-id="'+id+'">'+
    '<div class="proj-top">'+
      '<button type="button" class="proj-icon" style="'+iconStyle(p.name)+'" data-proj-menu="'+id+'" aria-haspopup="dialog" aria-expanded="false" aria-label="'+esc(p.name+' 详细设置')+'">'+esc(iconInitial(p.name))+'</button>'+
      '<div class="proj-ident"><h3 class="proj-name" title="'+esc(p.name)+'">'+esc(p.name)+'</h3>'+
        '<div class="proj-addr" title="'+esc(addr)+'">'+addrHtml+'</div></div>'+
      '<span class="status '+statusCls+'"><span class="dot" aria-hidden="true"></span>'+esc(p.status)+'</span>'+
    '</div>'+
    '<div class="meters">'+
      meterHtml('CPU',hasPid?cpuText(cpuVal):'—',hasPid?Math.min(100,cpuVal):0)+
      meterHtml('内存',hasPid?memText(memMB):'—',hasPid&&memTotalMB>0?memMB/memTotalMB*100:0)+
    '</div>'+
    '<div class="proj-meta">'+
      '<span>'+esc(p.kind_label||'')+'</span>'+
      '<span>PID <b>'+(p.pid>0?esc(p.pid):'—')+'</b></span>'+
      (p.process?'<span title="'+esc(p.process)+'">'+esc(p.process)+'</span>':'')+
      (p.nproc>1?'<span>'+esc(p.nproc)+' 个进程</span>':'')+
    '</div>'+
    '<div class="proj-controls">'+
      '<div class="switches">'+
        switchChip('开机自启','data-pauto="'+id+'"',!!p.autostart,!p.can_autostart,p.autostart_hint)+
        switchChip('崩溃拉起','data-pka="'+id+'"',!!p.keep_alive,!p.can_keep_alive,p.keepalive_hint)+
      '</div>'+actions+
    '</div>'+
  '</article></div>';
}

/* ---------- 项目详细设置 popover ---------- */
function mdnsState(md){
  if(md&&md.ok)return {cls:'on',text:'mDNS 正常'};
  if(md&&md.stale)return {cls:'warn',text:'mDNS 地址漂移'};
  if(md&&md.registered)return {cls:'warn',text:'mDNS 解析异常'};
  return {cls:'off',text:'mDNS 未注册'};
}
function kvRow(k,v){return v?'<div class="kv"><span>'+esc(k)+'</span><b>'+v+'</b></div>':''}
function projectDetailHtml(p){
  const head='<div class="pp-head"><div class="pp-ico" style="'+iconStyle(p.name)+'" aria-hidden="true">'+esc(iconInitial(p.name))+'</div>'+
    '<div class="pp-title"><div class="pop-title">'+esc(p.name)+'</div>'+
    '<div class="pop-sub">'+esc(p.kind_label||'')+' · '+esc(p.status)+'</div></div></div>';
  if(p.kind==='service'){
    const s=(statusData.services||[]).find(x=>x.name===p.name)||{};
    const managed={launchd:'launchd 托管',direct:'面板拉起',external:'外部进程'}[s.managed_by]||'';
    let rows='';
    rows+=kvRow('状态',esc(p.status));
    rows+=kvRow('PID',p.pid>0?esc(p.pid)+(managed?'<span class="mono"> · '+esc(managed)+'</span>':''):'—');
    if(s.port)rows+=kvRow('端口',esc(s.port)+(s.running?(s.port_open?' · 监听中':' · 未监听'):''));
    rows+=kvRow('命令',s.command?'<span class="mono">'+esc(s.command)+'</span>':'—');
    if(s.cwd)rows+=kvRow('目录','<span class="mono">'+esc(s.cwd)+'</span>');
    if(s.log_path)rows+=kvRow('日志','<span class="mono">'+esc(s.log_path)+'</span>');
    if(s.desc)rows+=kvRow('说明',esc(s.desc));
    let btns='<button type="button" class="btn-ghost" data-pop="edit:'+esc(p.name)+'">编辑设置</button>';
    if(s.command)btns+='<button type="button" class="btn-ghost" data-pop="copy" data-copy="'+esc(s.command)+'">复制命令</button>';
    if(p.url)btns+='<a class="btn-ghost" href="'+esc(p.url)+'" target="_blank" rel="noopener" data-pop-close>打开</a>';
    btns+='<button type="button" class="btn-ghost pop-danger" data-pop="delete:'+esc(p.name)+'">删除</button>';
    return '<div class="pop-detail">'+head+rows+'<div class="pop-actions">'+btns+'</div></div>';
  }
  const host=p.host||p.name;
  const site=(statusData.sites||[]).find(x=>(x.hosts||[]).includes(host));
  const md=((statusData.mdns||[]).find(r=>r.host===host))||{};
  const d=statusData||{};
  const st=mdnsState(md);
  const kindLabel=site?({static:'静态站点',reverse_proxy:'反向代理',unknown:'站点',mdns_only:'仅 mDNS 注册'}[site.kind]||'网站'):(md.host?'仅 mDNS 注册':'网站');
  const be=site&&site.service?(servicesByName[site.service]||null):null;
  let target='仅 mDNS 注册，Caddy 中无对应站点';
  if(site){
    if(site.kind==='static')target='静态目录 <span class="mono">'+esc(site.root||'')+'</span>';
    else if(site.kind==='reverse_proxy')target='→ <span class="mono">'+esc(site.upstream||'')+'</span>';
  }
  const backend=p.backend_self?'面板自身':(p.service?(esc(p.service)+(be?'（'+(be.running?'运行中':'未运行')+'）':'（未登记）')):'无');
  const resolved=(md.resolved&&md.resolved.length)?md.resolved.join(', '):'无结果';
  const aliases=site&&site.hosts&&site.hosts.length>1?site.hosts.slice(1).join('、'):'';
  let rows='';
  rows+=kvRow('类型',esc(kindLabel));
  rows+=kvRow('状态',esc(p.status));
  rows+=kvRow('域名',esc(host)+(aliases?'<span class="mono"> · 别名 '+esc(aliases)+'</span>':''));
  rows+=kvRow('目标',target);
  rows+=kvRow('后端',backend);
  rows+=kvRow('mDNS','<span class="dot '+st.cls+'" aria-hidden="true"></span> '+esc(st.text));
  rows+=kvRow('注册 IP','<span class="mono">'+esc(md.ip||'—')+'</span>'+(d.lan_ip?'<span class="mono"> · 本机 '+esc(d.lan_ip)+'</span>':''));
  rows+=kvRow('系统解析','<span class="mono">'+esc(resolved)+'</span>');
  const regPid=md.pid?('PID '+esc(md.pid)+(md.agent_label?' · '+esc(md.agent_label):'')):'—';
  rows+=kvRow('注册进程',regPid);
  if(md.command)rows+=kvRow('dns-sd','<span class="mono">'+esc(md.command)+'</span>');
  let btns='';
  if(p.url)btns+='<a class="btn-ghost" href="'+esc(p.url)+'" target="_blank" rel="noopener" data-pop-close>打开网站</a>';
  btns+='<button type="button" class="btn-ghost" data-pop="mdns-refresh:'+esc(host)+'">刷新 mDNS</button>';
  btns+='<button type="button" class="btn-ghost" data-pop="mdns-force:'+esc(host)+'">重新注册</button>';
  if(md.command)btns+='<button type="button" class="btn-ghost" data-pop="copy" data-copy="'+esc(md.command)+'">复制命令</button>';
  return '<div class="pop-detail">'+head+rows+'<div class="pop-actions">'+btns+'</div></div>';
}
function openProjectMenu(id,trigger){
  const p=projById(id);
  if(!p)return;
  openPopover('proj',id,trigger,projectDetailHtml(p),'dialog');
}

/* ---------- 辅助区（自动发现 / LaunchAgent / 仅 IP 配置） ---------- */
function discCard(x){
  return '<article class="aux glass"><div class="aux-head">'+
    '<div class="aux-main"><div class="aux-title-row"><span class="dot on" role="img" aria-label="运行中"></span>'+
      '<span class="aux-title">'+esc(x.name)+'</span><span class="tag">'+esc(x.reason)+'</span></div>'+
      '<p class="aux-sub">PID '+esc(x.pid)+' · CPU '+esc(x.cpu)+'% · 内存 '+esc(x.mem_mb)+' MB</p>'+
      '<div class="cmd" title="'+esc(x.command)+'">'+esc(x.command)+'</div></div>'+
    '<div class="actions"><button type="button" class="btn-ghost go" data-adopt="'+esc(x.pid)+'">纳入</button>'+
      '<button type="button" class="btn-ghost" data-ignore="'+esc(x.pid)+'">忽略</button></div>'+
  '</div></article>';
}
function agentCard(x){
  return '<article class="aux glass"><div class="aux-head">'+
    '<div class="aux-main"><div class="aux-title-row"><span class="dot '+(x.running?'on':'off')+'" role="img" aria-label="'+(x.running?'运行中':'未运行')+'"></span>'+
      '<span class="aux-title">'+esc(x.label)+'</span></div>'+
      '<p class="aux-sub">'+(x.running?'运行中 · PID '+esc(x.pid):'未运行')+'</p>'+
      '<div class="cmd" title="'+esc(x.command)+'">'+esc(x.command)+'</div></div>'+
    '<div class="actions"><button type="button" class="btn-ghost go" data-import="'+esc(x.label)+'">纳入</button></div>'+
  '</div></article>';
}
function foldHtml(id,title,count,body){
  return '<details class="fold" data-fold="'+id+'"'+(openFolds.has(id)?' open':'')+'>'+
    '<summary><span>'+esc(title)+'</span><span class="spacer"></span><span class="count">'+esc(count)+'</span></summary>'+
    '<div class="fold-body">'+body+'</div></details>';
}

/* ---------- 总览圆环仪表 + 趋势线（history 为后端真实采样） ---------- */
function sparkSvg(points,color){
  if(!points||points.length<2)return '';
  const vals=points.map(Number);
  const max=Math.max(...vals,0.0001),min=Math.min(...vals,0);
  const span=(max-min)||1;
  const pts=vals.map((v,i)=>{
    const x=(i/(vals.length-1)*120).toFixed(1);
    const y=(27-(v-min)/span*24).toFixed(1);
    return x+','+y;
  }).join(' ');
  return '<svg class="spark" viewBox="0 0 120 30" preserveAspectRatio="none" aria-hidden="true">'+
    '<polyline class="area" style="fill:'+color+'" points="0,30 '+pts+' 120,30"></polyline>'+
    '<polyline stroke="'+color+'" points="'+pts+'"></polyline></svg>';
}
function gaugeCard(o){
  const pct=Math.max(0,Math.min(100,Number(o.pct)||0));
  const val=String(o.value);
  return '<div class="metric glass">'+
    '<div class="ring" role="img" aria-label="'+esc(o.aria)+'">'+
      '<svg viewBox="0 0 88 88" aria-hidden="true"><circle class="track" cx="44" cy="44" r="38" pathLength="100"></circle>'+
      '<circle class="arc tone-'+o.tone+'" cx="44" cy="44" r="38" pathLength="100" style="stroke-dashoffset:'+(100-pct).toFixed(1)+'"></circle></svg>'+
      '<div class="ring-center" aria-hidden="true"><span class="ring-value'+(val.length>5?' is-text':'')+'">'+esc(val)+'</span><span class="ring-unit">'+esc(o.unit)+'</span></div>'+
    '</div>'+
    '<div class="metric-body"><div class="metric-label">'+esc(o.label)+'</div>'+
      '<div class="metric-main">'+esc(o.main)+'</div>'+
      (o.spark||(o.sub?'<div class="metric-sub">'+esc(o.sub)+'</div>':''))+
    '</div></div>';
}

function projectMatches(p){
  if(filterKind==='site'&&p.kind!=='site')return false;
  if(filterKind==='service'&&p.kind!=='service')return false;
  if(filterKind==='running'&&!p.running)return false;
  if(filterKind==='stopped'&&p.running)return false;
  if(searchQuery){
    const hay=[p.name,p.host,p.kind_label,p.status,p.port,projectAddr(p)].join(' ').toLowerCase();
    if(!hay.includes(searchQuery))return false;
  }
  return true;
}

function render(d){
  const svcs=d.services||[],sites=d.sites||[],projects=d.projects||[];
  const sys=d.system||{},hist=d.history||[];
  const runP=projects.filter(p=>p.running).length,projN=projects.length;
  const cpus=Math.max(1,Number(sys.cpus)||1);
  const load1=Number(sys.load1)||0,load5=Number(sys.load5)||0;
  const loadRatio=load1/cpus;
  const memT=Number(sys.mem_total_gb)||0,memU=Number(sys.mem_used_gb)||0;
  const memPct=memT>0?memU/memT*100:0;
  const diskT=Number(sys.disk_total_gb)||0,diskF=Number(sys.disk_free_gb)||0;
  const diskPct=diskT>0?(diskT-diskF)/diskT*100:0;

  document.getElementById('sys').innerHTML=
    gaugeCard({pct:projN?runP/projN*100:0,tone:!projN?'gray':runP===projN?'green':runP===0?'red':'orange',
      value:runP+'/'+projN,unit:'运行中',label:'项目状态',
      main:projN?runP+' 个在跑':'尚未接入项目',
      sub:projN?(runP===projN?'全部运行中':(projN-runP)+' 个未运行'):'',
      aria:'项目运行 '+runP+' / '+projN})+
    gaugeCard({pct:loadRatio*100,tone:loadRatio>=1?'red':loadRatio>=0.7?'orange':'blue',
      value:load1.toFixed(2),unit:'负载',label:'系统负载 · 1 分钟',
      main:'约占 '+Math.round(loadRatio*100)+'% · '+cpus+' 核',
      spark:sparkSvg(hist.map(h=>h.load1),'#67e8f9'),
      sub:'5 分钟 '+load5.toFixed(2),
      aria:'系统负载 '+load1.toFixed(2)+'，'+cpus+' 核'})+
    gaugeCard({pct:memPct,tone:memPct>=85?'red':memPct>=70?'orange':'green',
      value:Math.round(memPct)+'%',unit:'内存',label:'内存占用',
      main:memU+' / '+memT+' GB',
      spark:sparkSvg(hist.map(h=>h.mem_used_gb),'#34d399'),
      sub:'空闲 '+Math.max(0,memT-memU).toFixed(1)+' GB',
      aria:'内存已用 '+Math.round(memPct)+'%，'+memU+' / '+memT+' GB'})+
    gaugeCard({pct:diskPct,tone:diskT<=0?'gray':diskPct>=90?'red':diskPct>=80?'orange':'teal',
      value:diskT>0?Math.round(diskPct)+'%':String(diskF),unit:'磁盘',label:'数据盘占用',
      main:diskT>0?Math.round(diskT-diskF)+' / '+Math.round(diskT)+' GB':diskF+' GB 可用',
      sub:diskF+' GB 可用',
      aria:diskT>0?'数据盘已用 '+Math.round(diskPct)+'%，'+diskF+' GB 可用':'数据盘可用 '+diskF+' GB'});

  /* 侧栏与页头真实信息 */
  document.getElementById('machinePlatform').textContent=sys.platform||'—';
  document.getElementById('machineMem').textContent=memT?memT+' GB':'—';
  document.getElementById('machineLan').textContent=d.lan_ip||'—';
  document.getElementById('machineVersion').textContent=d.version||'—';
  document.getElementById('brandSub').textContent=location.hostname||'本地服务器面板';
  document.getElementById('topSub').textContent=projN?
    runP+' / '+projN+' 个项目运行中'+(d.lan_ip?' · 局域网 '+d.lan_ip:''):'尚未接入项目';
  document.getElementById('navProjCount').textContent=projN||'';

  servicesByName={};svcs.forEach(x=>servicesByName[x.name]=x);

  /* 项目（筛选/搜索后） */
  const shown=projects.filter(projectMatches);
  document.getElementById('projMeta').textContent=projN?
    '显示 '+shown.length+' / '+projN+' · 点击图标查看详细设置':'网站与服务统一管理';
  if(!projN){
    listEl.innerHTML='<div class="empty glass"><b>还没有接入项目</b><br>可从下方「自动发现」纳入，或点右上角「新增服务」。</div>';
  }else if(!shown.length){
    listEl.innerHTML='<div class="empty glass"><b>没有符合条件的项目</b><br>换个关键词，或切回「全部」看看。</div>';
  }else{
    listEl.innerHTML='<div class="proj-grid">'+shown.map(p=>projectCard(p,d)).join('')+'</div>';
  }

  /* 自动发现 + 折叠辅助区 */
  const disc=d.discovered||[];
  const agents=(d.launchagents||[]).filter(x=>!x.imported);
  document.getElementById('navFoundCount').textContent=(disc.length+agents.length)||'';
  let aux='';

  aux+='<section id="discovered" aria-label="自动发现"><div class="section-head"><h2>自动发现</h2>'+
    '<span class="small">正在运行但还没纳入管理的进程与 LaunchAgent</span></div>';
  // 未登记进程默认折叠（可能几十项），避免首屏被长列表占满；展开状态按折叠 id 保留
  if(disc.length){
    aux+=foldHtml('disc','可纳入的进程',disc.length,disc.map(discCard).join(''));
  }
  if(agents.length){
    aux+=foldHtml('agents','已有 LaunchAgent（可纳入）',agents.length,agents.map(agentCard).join(''));
  }
  if(d.ignored_count){
    aux+='<div class="fold-note" style="margin-top:12px">已忽略 '+esc(d.ignored_count)+' 个进程 · '+
      '<button type="button" class="btn-ghost" data-unignore>恢复显示</button></div>';
  }
  if(!disc.length&&!agents.length&&!d.ignored_count){
    aux+='<div class="empty glass"><b>没有待处理的进程</b><br>新发现的未登记进程会出现在这里。</div>';
  }
  aux+='</section>';

  const isLocal=x=>((x.hosts&&x.hosts[0])||'').endsWith('.local');
  const ipSites=sites.filter(x=>!isLocal(x));
  if(ipSites.length){
    aux+='<section aria-label="仅 IP 配置">'+
      foldHtml('ip','仅 IP 直连配置',ipSites.length,ipSites.map(x=>{
        const host=(x.hosts&&x.hosts[0])||'';
        const target=x.kind==='static'?('静态目录 '+(x.root||'')):x.kind==='reverse_proxy'?('→ '+(x.upstream||'')):'仅 mDNS 注册';
        const be=x.service&&servicesByName[x.service]?servicesByName[x.service]:null;
        return '<div class="aux glass row-line"><span class="mono">'+esc(host)+'</span>'+
          '<span>'+esc(target)+'</span>'+
          (be?'<span>后端 '+esc(be.name)+'</span>':'')+
          (x.served?'':'<span><span class="dot warn"></span> 配置未加载</span>')+'</div>';
      }).join(''))+'</section>';
  }
  auxEl.innerHTML=aux;
  firstPaint=false;
}

function busy(){
  return !document.getElementById('sheet-root').hidden||!!popState||logDialog.open;
}
let refreshSeq=0;
async function refresh(force){
  if(!force&&(busy()||Date.now()-lastInteract<1200))return;
  const seq=++refreshSeq;
  try{
    const d=await api('/api/status');
    if(seq!==refreshSeq)return;
    statusData=d;
    render(d);
  }catch(e){
    if(seq!==refreshSeq)return;
    setOffline(true);
    scheduleOfflineRetry();
    if(firstPaint){
      firstPaint=false;
      listEl.innerHTML='<div class="empty glass"><b>连不上后端</b><br>'+esc(e&&e.message?e.message:e)+'</div>';
    }
  }
}

/* ---------- 筛选 / 搜索 ---------- */
document.getElementById('filterBar').addEventListener('click',e=>{
  const btn=e.target.closest('[data-filter]');
  if(!btn)return;
  filterKind=btn.dataset.filter;
  document.querySelectorAll('#filterBar [data-filter]').forEach(b=>
    b.setAttribute('aria-pressed',String(b===btn)));
  if(statusData)render(statusData);
});
document.getElementById('searchInput').addEventListener('input',e=>{
  searchQuery=e.target.value.trim().toLowerCase();
  if(statusData)render(statusData);
});

/* ---------- 事件委托 ---------- */
function onListClick(e){
  const t=e.target.closest('button,a');
  if(!t)return;
  if(t.dataset.projMenu){openProjectMenu(t.dataset.projMenu,t);return}
  if(t.dataset.projAction){projAct(t.dataset.proj,t.dataset.projAction);return}
  if(t.dataset.projLog){showProjectLog(t.dataset.projLog);return}
  if(t.dataset.adopt){adopt(Number(t.dataset.adopt));return}
  if(t.dataset.ignore){ignorePid(Number(t.dataset.ignore));return}
  if(t.dataset.import){importAgent(t.dataset.import);return}
  if(t.hasAttribute('data-unignore')){unignore();return}
}
listEl.addEventListener('click',onListClick);
auxEl.addEventListener('click',onListClick);
listEl.addEventListener('change',e=>{
  const t=e.target;
  if(!(t instanceof HTMLInputElement))return;
  if(t.dataset.pauto){
    const p=projById(t.dataset.pauto);if(!p)return;
    if(p.kind==='service')toggle(p.name,'autostart',t.checked);
    else siteToggle(p.host,t.checked);
  }else if(t.dataset.pka){
    const p=projById(t.dataset.pka);if(!p)return;
    if(p.kind==='service')toggle(p.name,'keep_alive',t.checked);
    else siteKeepAlive(p.host,t.checked);
  }
});
auxEl.addEventListener('toggle',e=>{
  const det=e.target&&e.target.closest?e.target.closest('details[data-fold]'):null;
  if(!det)return;
  const id=det.getAttribute('data-fold');
  det.open?openFolds.add(id):openFolds.delete(id);
},true);

refresh(true);
setInterval(()=>{if(!document.hidden)refresh(false)},3000);
