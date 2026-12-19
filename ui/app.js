'use strict';
const $=id=>document.getElementById(id);
const key=location.hash.slice(1);
let items=[], path=[], share=null, logged=false, pending=null, loginVersion=0, busy=false, active='', resume={}, lastNotice='', lastStatus=0;
let sessionState='checking', restoring=null, restoreError='';
let tasks=[], taskFilter='all', downloadPlaying=false, homeScroll=0;
const taskStates={running:'下载中',paused:'已暂停',complete:'已完成',failed:'下载失败'};
function node(tag,cls,text){const el=document.createElement(tag);if(cls) el.className=cls;if(text!=null)el.textContent=text;return el}
function icon(id){const ns='http://www.w3.org/2000/svg',svg=document.createElementNS(ns,'svg'),use=document.createElementNS(ns,'use');use.setAttribute('href','#i-'+id);svg.append(use);return svg}
function action(cls,label,glyph,fn,tip){const el=node('button',cls);el.type='button';if(glyph)el.append(icon(glyph));if(label)el.append(document.createTextNode(label));if(tip){el.title=tip;el.setAttribute('aria-label',tip)}el.onclick=fn;return el}
function paint(){
 let seed=151;
 function random(){seed=seed*16807%2147483647;return seed/2147483647}
 for(const [group,count] of [['forest',190],['trees',110]]){
  for(let i=0;i<count;i++){
   const x=345+random()*625, dx=(x-700)/300;
   const h=group==='trees'?206-75*dx*dx-25*dx:184-61*dx*dx-18*dx;
   const s=(.15+random()*.65)*(group==='trees'?1.5:1)*(.4+Math.abs(dx));
   const tree=document.createElementNS('http://www.w3.org/2000/svg','use');
   tree.setAttribute('href','#pine');tree.setAttribute('transform','translate('+x+' '+(h-s*26)+') scale('+s+')');$(group).append(tree);
  }
 }
}
paint();
function message(text=''){$('error').hidden=!text;$('error').querySelector('span').textContent=text}
async function api(name,body={},signal){
 let data,res;
 try{
  res=await fetch('/api/'+name,{method:'POST',headers:{'X-QPlay':key,'Content-Type':'application/json'},body:JSON.stringify(body),cache:'no-store',signal});
  data=await res.json();
 }catch{throw new Error('无法连接本机播放服务，请重新打开原映')}
 if(!res.ok||data.error){const error=new Error(data.error||'操作未完成，请重试');error.code=data.code;throw error}
 return data
}
function time(sec){sec=Math.max(0,Math.floor(sec||0));const v=[Math.floor(sec/60)%60,sec%60];if(sec>=3600)v.unshift(Math.floor(sec/3600));return v.map(n=>String(n).padStart(2,'0')).join(':')}
function bytes(n){if(!n)return '';const u=['B','KiB','MiB','GiB','TiB'];let k=0;while(k<u.length-1&&n>=1024){n/=1024;k++}return Number(n.toFixed(k>=3?2:1))+' '+u[k]}
function setBusy(v){
 busy=v;
 for(const id of ['local','resolve','link','pass','back','clearInput','paste','chooseFolder'])$(id).disabled=v;
 $('account').disabled=v&&!restoring;
 for(const b of document.querySelectorAll('#taskList button,#files button'))b.disabled=v
}
function setLogin(v,state=''){
 sessionState=state==='checking'||state==='retry'?state:'';
 logged=!!v&&!sessionState;
 if(restoreError&&sessionState!=='retry'){
  if($('error').querySelector('span').textContent===restoreError)message();
  restoreError=''
 }
 const btn=$('account'),checking=sessionState==='checking';
 btn.dataset.state=sessionState;
 btn.querySelector('span').textContent=checking?'登录验证中':sessionState?'重试登录':logged?'已登录':'扫码登录';
 btn.querySelector('use').setAttribute('href',logged||sessionState?'#i-user':'#i-scan');
 btn.title=sessionState?'验证已保存的登录或退出登录':logged?'退出登录':'使用夸克 App 扫码';
 const hint=checking?'正在验证已保存的登录信息。验证通过后无需扫码。':
  sessionState?restoreError||'暂时无法确认登录状态。已保留本机登录信息，请检查网络后重试。':
  logged?'登录已恢复，可直接播放或继续下载。':'登录已失效，请重新扫码登录。';
 if($('sessionHint').textContent!==hint)$('sessionHint').textContent=hint;
 $('retryLogin').textContent=restoring?'验证中…':sessionState?'重试登录':logged?'完成':'扫码登录';
 $('retryLogin').disabled=!!restoring;
 $('clearLogin').hidden=!sessionState&&!logged
}
function render(){
 const filter=$('filter').value.trim().toLowerCase();
 const shown=items.filter(f=>f.name.toLowerCase().includes(filter));
 $('count').hidden=!share;$('count').textContent=shown.length;$('folder').textContent=path[path.length-1]?.name||'分享文件';
 $('listMark').hidden=!!path.length;$('back').hidden=!path.length;$('filter').hidden=items.length<6;
 $('empty').hidden=!!shown.length;
 $('empty').querySelector('strong').textContent=share?(filter?'未找到匹配文件':'目录为空'):'等待分享链接';
 $('empty').querySelector('p').textContent=share?(filter?'试试其他文件名':'可返回上一级或解析其他分享'):'解析后，在这里选择视频在线播放或边下边看';
 const frag=document.createDocumentFragment();
 for(const f of shown){
  const row=node('article','row'+(active===f.id?' isPlaying':''));
  const tile=node('div','tile'+(f.dir?' folder':''));
  tile.append(icon(f.dir?'folder':'movie'));
  if(f.playable)tile.append(node('span','',f.name.split('.').pop().toUpperCase()));
  const box=node('div','text'),title=node('div','title',f.name);title.title=f.name;
  const meta=node('div','meta'),start=resume[f.id]||0;
  const info=f.dir?['文件夹']:[f.width&&f.height?f.width+' × '+f.height:'',f.duration?time(f.duration):'',bytes(f.size)];
  for(const t of info.filter(Boolean))meta.append(node('span','',t));
  if(start&&active!==f.id)meta.append(node('span','progress','上次看到 '+time(start)));
  box.append(title,meta);row.append(tile,box);
  if(f.dir)row.append(action('secondary','打开文件夹','folder',()=>load([...path,f])));
  else if(!f.playable)row.append(node('small','','非音视频文件'));
  else{
   const group=node('div','rowActions');
   const task=tasks.find(t=>t.id===f.id);
   if(active===f.id){
    if(downloadPlaying)group.append(action('primary','下载管理','download',()=>showDownloads(true)))
   }else{
    if(start)group.append(action('icon','','replay',()=>play(f,true),'从头在线播放'));
    const online=action('primary',start?'继续在线播放':'在线播放','play',()=>play(f,false));
    online.dataset.file=f.id;
    online.title=start?'从 '+time(start)+' 继续在线播放':'按需读取原片';
    group.append(online)
   }
   if(active!==f.id||!downloadPlaying){
    const label=task?.state==='complete'?'播放已下载':'边下边看';
    const save=action('secondary save',label,task?.state==='complete'?'check':'download',()=>play(f,false,false,true));
    save.dataset.download=f.id;
    save.title=task?.state==='complete'?'从本地打开已下载的原片':'播放时保存原文件，关闭播放窗口后继续下载';
    group.append(save)
   }
   row.append(group)
  }
  frag.append(row);
 }
 $('files').replaceChildren(frag)
}
async function load(next,root){
 if(busy)return;
 const source=root||share;
 setBusy(true);message();$('resolve').querySelector('span').textContent='解析中…';
 try{
  const data=await api('list',{...source,parent:next[next.length-1]?.id||''});
  share=source;path=next;items=data.items;resume=Object.fromEntries(items.map(f=>[f.id,f.start]));$('filter').value='';render()
 }catch(e){message(e.message);if(e.code==='passcode')setTimeout(()=>$('pass').focus(),50)}
 finally{setBusy(false);$('resolve').querySelector('span').textContent='解析链接'}
}
$('parse').onsubmit=e=>{e.preventDefault();load([],{link:$('link').value.trim(),passcode:$('pass').value.trim()})};
$('back').onclick=()=>load(path.slice(0,-1));
$('filter').oninput=render;
$('link').oninput=()=>{$('clearInput').hidden=!$('link').value;$('paste').hidden=!!$('link').value};
$('paste').onclick=async()=>{
 try{
  const text=await navigator.clipboard.readText();
  if(!text.trim()){message('剪贴板为空，请先复制夸克分享链接');return}
  $('link').value=text.slice(0,8192);$('link').oninput();message()
 }catch{message('无法读取剪贴板，请用 Ctrl + V 粘贴分享链接')}
 $('link').focus()
};
$('clearInput').onclick=()=>{$('link').value='';$('pass').value='';$('link').focus();$('link').oninput();message()};
$('dismiss').onclick=()=>{message();api('dismiss').catch(()=>{})};
function dialog(view){for(const id of ['loginView','restoreView','helpView','signoutView','confirmView'])$(id).hidden=id!==view;if(!$('modal').open)$('modal').showModal()}
$('help').onclick=()=>{$('forget').textContent='清除本机播放进度';dialog('helpView')};
$('close').onclick=()=>$('modal').close();
$('modal').addEventListener('close',()=>{if(!$('modal').open){loginVersion++;pending=null;$('qr').removeAttribute('src')}});
$('modal').addEventListener('click',e=>{if(e.target===$('modal')){const b=$('modal').getBoundingClientRect();if(e.clientX<b.left||e.clientX>b.right||e.clientY<b.top||e.clientY>b.bottom)$('modal').close()}});
$('account').onclick=()=>sessionState?dialog('restoreView'):logged?dialog('signoutView'):login();
$('clearLogin').onclick=()=>dialog('signoutView');
$('retryLogin').onclick=()=>sessionState?restoreLogin():logged?$('modal').close():login();
$('local').onclick=async()=>{
 if(busy)return;
 setBusy(true);
 try{
  const r=await api('local');
  if(!r.cancelled){message();lastNotice='';await sync()}
 }catch(e){message(e.message)}
 finally{setBusy(false)}
};
$('logout').onclick=async()=>{
 // Signing out must not wait for a network check or resume its pending action.
 restoring?.abort();restoring=null;pending=null;
 $('logout').disabled=true;setBusy(true);
 try{await api('logout');$('modal').close();setLogin(false);items=[];share=null;path=[];resume={};$('link').value='';$('pass').value='';$('filter').value='';$('link').oninput();message();render()}
 catch(e){$('modal').close();message(e.message)}
 finally{$('logout').disabled=false;setBusy(false);sync()}
};
$('forget').onclick=async()=>{
 if($('forget').textContent!=='确认清除'){$('forget').textContent='确认清除';return}
 try{await api('clear');resume={};render();$('forget').textContent='已清除'}catch(e){$('forget').textContent=e.message}
};
async function login(){
 const version=++loginVersion;dialog('loginView');$('qr').hidden=true;$('refresh').hidden=true;$('qrState').textContent='正在获取二维码…';
 try{
  const {qr}=await api('login');if(version!==loginVersion)return;
  $('qr').src=qr;$('qr').hidden=false;$('qrState').textContent='等待扫码';
  while(version===loginVersion && $('modal').open){
   await new Promise(resolve=>setTimeout(resolve,1800));
   if(version!==loginVersion)return;
   const {state}=await api('poll');if(version!==loginVersion)return;
   if(state==='expired')throw new Error('二维码已过期，请刷新');
   if(state==='scanned')$('qrState').textContent='已扫码，请在手机上确认';
   if(state==='success'){
    lastStatus++;setLogin(true);const next=pending;pending=null;$('modal').close();
    if(next)await next();return
   }
  }
 }catch(e){if(version===loginVersion){$('qrState').textContent=e.message;$('qr').hidden=true;$('refresh').hidden=false}}
}
$('refresh').onclick=login;
async function restoreLogin(retry){
 if(restoring)return;
 const check=new AbortController();
 restoring=check;setBusy(true);message();setLogin(false,'checking');
 let result,error;
 try{result=await api('restore',{},check.signal)}
 catch(e){error=e}
 if(restoring!==check)return;
 restoring=null;lastStatus++;setBusy(false);
 const accountOpen=$('modal').open&&!$('restoreView').hidden;
 if(error||typeof result?.logged!=='boolean'){
  restoreError=error?.message||'暂时无法确认登录状态，请稍后重试。';
  setLogin(false,'retry');
  if(!accountOpen)message(restoreError);
  return
 }
 setLogin(result.logged);
 // A dismissed account dialog or a different confirmation must not open a QR code.
 if(!accountOpen&&(!retry||$('modal').open))return;
 if(!logged)return requireLogin(retry);
 if(accountOpen)$('modal').close();
 if(retry)return retry(false)
}
function requireLogin(retry){
 if(sessionState)return restoreLogin(retry);
 setLogin(false);pending=retry?()=>retry(true):null;return login()
}
async function play(f,restart=false,confirmed=false,download=false){
 if(busy)return;
 message();
 const task=download&&tasks.find(t=>t.id===f.id);
 const retry=scanned=>play(f,restart,scanned,download);
 if(!logged&&!confirmed&&task?.state!=='complete'&&(sessionState||task?.state!=='running'))return requireLogin(retry);
 setBusy(true);
 const b=Array.from($('files').querySelectorAll(download?'[data-download]':'[data-file]')).find(el=>(el.dataset.download||el.dataset.file)===f.id);
 if(b)b.textContent='连接中…';
 try{
  await api(download?'download':'play',{id:f.id,restart});
  if(download&&$('downloads').hidden){taskFilter='all';showDownloads(true)}
  lastNotice='';await sync()
 }catch(e){
  if(e.code==='login'&&!confirmed)requireLogin(retry);
  else message(e.message)
 }finally{setBusy(false);render()}
}

// Downloads are a separate view. Keep the current share, search and scroll
// position intact while a task is running or the user scans a login code.
function showDownloads(show){
 if(show&&!$('home').hidden)homeScroll=window.scrollY;
 $('home').hidden=show;$('downloads').hidden=!show;
 $('openDownloads').setAttribute('aria-pressed',String(show));
 if(show)renderTasks();
 window.scrollTo(0,show?0:homeScroll)
}
$('openDownloads').onclick=()=>showDownloads($('downloads').hidden);
$('homeButton').onclick=$('browseFiles').onclick=()=>showDownloads(false);
$('keep').onclick=()=>$('modal').close();
function confirmAction(title,name,body,label,run,destructive=false){
 $('confirmTitle').textContent=title;
 $('confirmName').textContent=name;$('confirmName').hidden=!name;
 $('confirmBody').textContent=body;
 const accept=$('accept');
 accept.textContent=label;
 accept.classList.toggle('danger',destructive);
 accept.onclick=()=>{$('modal').close();run()};
 dialog('confirmView');$('keep').focus()
}
$('exit').onclick=()=>{
 const running=tasks.some(t=>t.state==='running');
 const hint=(running?'退出将停止播放并暂停下载。若要继续下载，请关闭主窗口，让原映在系统托盘运行。':'退出将结束当前播放。')+'已下载的文件和保存的登录信息会保留。如需清除登录信息，请先选择「退出登录」。';
 confirmAction('退出原映？','',hint,'退出程序',()=>api('exit').catch(e=>message(e.message)))
};
$('chooseFolder').onclick=async()=>{
 if(busy)return;
 setBusy(true);message();
 try{await api('folder');await sync()}catch(e){message(e.message)}
 finally{setBusy(false)}
};
async function taskCommand(id,action,confirmed=false){
 if(busy)return;
 message();
 setBusy(true);
 try{
  await api('task',{id,action});await sync()
 }catch(e){
  if(e.code==='login'&&!confirmed)requireLogin(scanned=>taskCommand(id,action,scanned));
  else message(e.message)
 }finally{setBusy(false)}
}
function useTask(id,operation){
 if(busy)return;
 const t=tasks.find(task=>task.id===id);
 if(!t)return;
 if(operation==='forget'){
  confirmAction('移除下载记录？',t.name,'本地原片会保留。你仍可通过「打开本地原片」播放。','移除记录',()=>taskCommand(id,'forget'));
  return
 }
 if(operation==='cancel'){
  confirmAction('取消下载？',t.name,'将删除该任务已下载的临时文件，无法恢复。网盘里的原文件会保留。','取消并删除临时文件',()=>{
   if(tasks.find(task=>task.id===id)?.state==='complete'){message('下载已完成，已保留本地文件。');return}
   taskCommand(id,'cancel')
  },true);
  return
 }
 if((operation==='play'||operation==='resume')&&t.state!=='complete'&&t.state!=='running'&&!t.available){
  confirmAction('需要重新解析分享',t.name,'原映不会保存分享凭据。请重新粘贴并解析原分享链接，进入文件所在目录后继续。','去解析',()=>{
   showDownloads(false);$('link').focus();$('link').select()
  });
  return
 }
 if(operation==='play')return play(t,false,false,true);
 if(operation==='resume'&&!logged)return requireLogin(scanned=>taskCommand(id,'resume',scanned));
 return taskCommand(id,operation)
}
function taskCard(id){
 const row=node('article','task');
 const tile=node('div','tile');
 tile.append(icon('movie'));
 const body=node('div','taskBody'),head=node('div','taskHead');
 const name=node('b','title');name.dir='auto';
 head.append(name,node('span','taskStatus'));
 const bar=node('progress');bar.max=100;
 const info=node('div','taskInfo');
 for(const cls of ['percent','transferred','throughput','eta'])info.append(node('span',cls));
 const location=node('div','taskPath');location.append(icon('folder'),node('span'));
 body.append(head,bar,info,location,node('div','taskIssue'));
 const actions=node('div','taskActions');
 row.append(tile,body,actions);
 row.dataset.task=id;
 return row
}
function updateTask(row,t){
 const running=t.state==='running',complete=t.state==='complete',playing=active===t.id&&downloadPlaying;
 const pct=complete?100:t.size>0?clamp(t.done/t.size*100,0,99.9):0;
 row.dataset.state=t.state;
 const title=row.querySelector('.title');
 title.textContent=t.name;title.title=t.name;
 const progress=row.querySelector('progress');
 progress.value=pct;progress.setAttribute('aria-label',t.name+' 下载进度');
 row.querySelector('.taskStatus').textContent=taskStates[t.state]||'准备中';
 row.querySelector('.percent').textContent=(complete?'100':pct.toFixed(1))+'%';
 row.querySelector('.transferred').textContent=complete?bytes(t.size):(bytes(t.done)||'0 B')+' / '+bytes(t.size);
 const speed=row.querySelector('.throughput');
 speed.hidden=!running;speed.textContent=rate(t.rate);
 speed.title=t.limit?'当前 '+t.active+' 路，上限 '+t.limit+' 路':'';
 const eta=row.querySelector('.eta');
 eta.hidden=!running;
 eta.textContent=t.rate>0?'剩余 '+time(Math.ceil((t.size-t.done)/t.rate)):'正在估算时间';
 const location=row.querySelector('.taskPath span');
 location.textContent=t.folder;location.title=t.folder;
 const issue=row.querySelector('.taskIssue');
 issue.textContent=t.error||(!complete&&!running&&!t.available?'重新解析原分享后可继续下载':'');
 issue.hidden=!issue.textContent;
 // Keep focused buttons alive between status polls.
 const actions=row.querySelector('.taskActions');
 const key=t.state+':'+playing+':'+(!playing&&t.start||0);
 if(actions.dataset.key===key)return;
 actions.dataset.key=key;actions.replaceChildren();
 const button=(cmd,label,glyph,cls='secondary',tip)=>{
  const el=action(cls,label,glyph,()=>useTask(t.id,cmd),tip);
  if(cmd==='play'&&t.start)el.title='从 '+time(t.start)+' 继续播放';
  if(cmd==='pause'||cmd==='resume')el.setAttribute('aria-label',label+'下载');
  el.dataset.op=cmd;el.disabled=busy;actions.append(el)
 };
 if(!playing)button('play',complete&&!t.start?'播放':'继续播放','play','primary');
 if(complete){
  button('open','打开目录','entry');
  button('forget','','close','icon','移除记录并保留文件')
 }else{
  if(running)button('pause','暂停','pause');
  else button('resume','继续','download');
  button('cancel','','close','icon','取消下载')
 }
}
const filters=Array.from(document.querySelectorAll('#downloadFilters button'));
for(const btn of filters)btn.onclick=()=>{taskFilter=btn.dataset.filter;renderTasks()};
function renderTasks(){
 const completed=tasks.filter(t=>t.state==='complete').length;
 const counts={all:tasks.length,complete:completed,unfinished:tasks.length-completed};
 for(const b of filters){
  b.setAttribute('aria-pressed',String(taskFilter===b.dataset.filter));
  b.querySelector('span').textContent=counts[b.dataset.filter]
 }
 const shown=tasks.filter(t=>taskFilter==='all'||(t.state==='complete')===(taskFilter==='complete'));
 const list=$('taskList'),existing=new Map(Array.from(list.children,row=>[row.dataset.task,row]));
 shown.forEach((t,index)=>{
  const row=existing.get(t.id)||taskCard(t.id);existing.delete(t.id);
  updateTask(row,t);
  if(list.children[index]!==row)list.insertBefore(row,list.children[index]||null)
 });
 for(const row of existing.values())row.remove();
 const empty=$('downloadEmpty');
 empty.hidden=shown.length>0;
 empty.querySelector('strong').textContent=taskFilter==='complete'?'暂无已完成的下载':taskFilter==='unfinished'?'没有未完成的下载':'还没有下载任务';
 empty.querySelector('p').hidden=tasks.length>0
}
function updateDownloads(s){
 tasks=s.downloads||[];
 const running=tasks.filter(t=>t.state==='running');
 $('runningCount').hidden=!running.length;
 $('runningCount').textContent=running.length;
 $('totalSpeed').hidden=!running.length;
 $('totalSpeed').querySelector('b').textContent=rate(running.reduce((sum,t)=>sum+(t.rate||0),0));
 const dir=$('folderPath');
 dir.textContent=s.folder||'请选择下载目录';dir.title=s.folder||'';
 if(!$('downloads').hidden)renderTasks()
}
const clamp=(v,min,max)=>Math.min(max,Math.max(min,v));
function rate(value){
 if(!Number.isFinite(value)||value<0)return '—';
 if(!value)return '0 KB/s';
 return value<100000?Math.round(value/1000)+' KB/s':(value/1000000).toFixed(value>=10000000?1:2)+' MB/s'
}
// Keep shortcuts usable outside form fields without duplicating the video controls.
const shortcuts=new Map([
 ['ArrowUp','volume-up'],['ArrowDown','volume-down'],
 ['ArrowLeft','seek-back'],['ArrowRight','seek-forward'],[' ','pause']
]);
document.addEventListener('keydown',e=>{
 if(!active||busy||$('modal').open||e.defaultPrevented||e.isComposing||e.ctrlKey||e.altKey||e.metaKey||e.shiftKey)return;
 if(e.target.closest('input,textarea,button,select,[contenteditable]'))return;
 const action=shortcuts.get(e.key);
 if(!action)return;
 e.preventDefault();
 if(e.repeat&&action==='pause')return;
 const id=active;
 api('control',{id,action}).catch(e=>{if(active===id)message(e.message)})
});
async function sync(){
 const ticket=++lastStatus;
 try{
  const s=await api('status');if(ticket!==lastStatus)return;
  if(!restoring&&!$('logout').disabled)setLogin(s.logged,s.sessionState);
  if(s.notice&&s.notice!==lastNotice)message(s.notice);
  else if(!s.notice&&lastNotice&&$('error').querySelector('span').textContent===lastNotice)message();
  lastNotice=s.notice;
  const n=s.now;
  const changed=(n?.file.id||'')!==active||downloadPlaying!==!!n?.download;
  if(changed){active=n?.file.id||'';downloadPlaying=!!n?.download}
  const previous=tasks;
  updateDownloads(s);
  resume=s.starts||{};
  if(changed||previous.length!==tasks.length||tasks.some((t,i)=>t.state!==previous[i]?.state||t.id!==previous[i]?.id))render()
 }catch(e){message(e.message)}
}
document.addEventListener('dragover',e=>e.preventDefault());
document.addEventListener('drop',e=>{e.preventDefault();const text=e.dataTransfer.getData('text/plain');if(text&&!busy&&!$('modal').open){if($('home').hidden)showDownloads(false);$('link').value=text.slice(0,8192);$('link').oninput();$('link').focus()}});
setLogin(false,'checking');render();sync();setInterval(sync,1100);
