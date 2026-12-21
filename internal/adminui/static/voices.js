const voices = {data:null,edit:null,proofs:new Map(),query:'',language:'',page:0,audio:null,audioURL:null};
const voiceBase = '/api/v1/journal/read-aloud/catalog';
const voiceIDPattern = /^(?:multi_(?:male|female)_(?:[A-Za-z0-9_]|-){1,94}_v3|[a-z]{2}_(?:male|female)_(?:[A-Za-z0-9_]|-){1,94})_uranus_bigtts$/;
function voiceResource(id){
 if(!voiceIDPattern.test(id))return '';
 return id.startsWith('multi_')?'doubao-seed-tts-3.0':'seed-tts-2.0';
}
const voiceStyles = {natural:'自然',calm:'舒缓',storytelling:'讲述'};
const voiceDialects = {beijing:'北京',dongbei:'东北',henan:'河南',shaanxi:'陕西',shanghai:'上海',sichuan:'四川',tianjin:'天津',yue:'粤语'};
const voiceBilling = {unreviewed:'尚未核对',standard:'标准公共音色',premium:'额外收费', 'voice-slot':'复刻槽位',unavailable:'账号不可用'};
function voiceConfiguration(v){
 return {id:v.id,name:v.name,description:v.description||'',languages:[...(v.languages||[])],styles:[...(v.styles||['natural'])],dialects:[...(v.dialects||[])],supportsPitch:!!v.supportsPitch,previewURL:v.previewURL||'',billingClass:v.billingClass||'unreviewed',enabled:!!v.enabled,rank:v.rank??100,probeText:v.probeText||''};
}
function voicePolicy(v){return JSON.stringify([v.id,v.billingClass,v.probeText,v.languages,v.styles,v.dialects,v.supportsPitch]);}
function voiceRememberProof(v){if(v.verification)voices.proofs.set(v.id,{policy:voicePolicy(v),value:v.verification});}
function voiceProof(v){const p=voices.proofs.get(v.id);return p?.policy===voicePolicy(v)?p.value:null;}
function voiceApproved(v){return !!voiceProof(v)||(voices.data.current?.voices||[]).some(old=>old.id===v.id&&old.approvedPolicySHA256&&voicePolicy(old)===voicePolicy(v));}
function voiceStorage(){return 'voice-editor-v3:'+state.user.id;}
function voicePersist(){
 ai.dirty=true;
 sessionStorage.setItem(voiceStorage(),JSON.stringify({edit:voices.edit,proofs:[...voices.proofs]}));
 const status=$('#voice-save-status');if(status)status.textContent='有未发布的修改 · 已暂存在本机';
}
function voiceStopPreview(){
 if(voices.audio){voices.audio.pause();voices.audio.removeAttribute('src');voices.audio.load();voices.audio=null;}
 if(voices.audioURL){URL.revokeObjectURL(voices.audioURL);voices.audioURL=null;}
}
function voiceBack(){if(!ai.dirty||confirm('修改已暂存在本机，离开音色管理？'))aiHome();}
async function openVoiceCatalog(){
 aiNavigate('voices');
 aiFrame('手记 · 朗读音色','正在读取已发布目录…','',voiceBack);
 await aiWork(async generation=>{
  const data=await api(voiceBase);if(generation!==ai.generation)return;
  voices.data=data;
  let saved;try{saved=JSON.parse(sessionStorage.getItem(voiceStorage()));}catch{}
  voices.proofs=new Map(Array.isArray(saved?.proofs)?saved.proofs.filter(p=>Array.isArray(p)&&p.length===2):[]);
  (data.current?.voices||[]).forEach(voiceRememberProof);
  voices.edit=Array.isArray(saved?.edit?.voices)?saved.edit:{baseVersion:data.current?.version||'',defaultVoiceID:data.current?.defaultVoiceID||'',voices:(data.current?.voices||[]).map(voiceConfiguration)};
  ai.dirty=Array.isArray(saved?.edit?.voices);voices.page=0;voiceList();
 });
}
function voiceControls(){return '<div class="ai-actions"><button id="voice-sync" data-ai-work '+(!voices.data.writesEnabled||!voices.data.syncEnabled?'disabled':'')+'>挑选豆包音色</button><button id="voice-add" '+(!voices.data.writesEnabled?'disabled':'')+'>添加音色</button><button id="voice-import" '+(!voices.data.writesEnabled?'disabled':'')+'>导入候选</button><input id="voice-import-file" type="file" accept="application/json,.json" hidden><button id="voice-batch" '+(!voices.data.writesEnabled||!voices.data.probesEnabled?'disabled':'')+'>批量验证候选</button><button id="voice-direct" data-ai-work '+(!voices.data.writesEnabled?'disabled':'')+'>直接开放已选音色</button><button id="voice-history">历史版本</button><button id="voice-discard" class="quiet">放弃本机草稿并刷新</button></div>';}
function voiceList(){
 aiNavigate('voices');
 const current=voices.data.current,stale=voices.edit.baseVersion!==(current?.version||'');
 aiFrame('手记 · 朗读音色','可搭配使用豆包 2.0 和 3.0 音色。App 只显示已启用并发布的声音。',
  '<div class="card voice-catalog">'+(stale?'<p class="notice error">本机草稿基于较早版本，请先合并最新目录。</p><button id="voice-rebase" data-ai-work>合并最新发布版</button>':'')+
  voiceControls()+'<div class="prompt-two voice-filters"><label>搜索音色<input id="voice-search" type="search" value="'+aiEscape(voices.query)+'" placeholder="名称、说明或 ID"></label><label>语言<select id="voice-language"><option value="">全部语言</option>'+[...new Set(voices.edit.voices.flatMap(v=>v.languages))].sort().map(v=>'<option value="'+aiEscape(v)+'" '+(v===voices.language?'selected':'')+'>'+aiEscape(v)+'</option>').join('')+'</select></label></div><p id="voice-count" class="muted"></p><div id="voice-rows" class="ai-list"></div><div id="voice-pages" class="ai-actions"></div><div class="ai-foot"><span class="muted" id="voice-save-status">'+(ai.dirty?'有未发布的修改 · 已暂存在本机':'当前为已发布目录')+'</span><button id="voice-save" class="primary" data-ai-work '+(!voices.data.writesEnabled||stale?'disabled':'')+'>保存草稿并预览</button></div></div>',voiceBack);
 const render=()=>{
  const q=voices.query.toLowerCase(),rows=voices.edit.voices.map((v,i)=>({v,i})).filter(({v})=>(!voices.language||v.languages.includes(voices.language))&&(v.name+' '+v.description+' '+v.id).toLowerCase().includes(q)).sort((a,b)=>a.v.rank-b.v.rank||a.v.name.localeCompare(b.v.name,'zh-CN'));
  const start=voices.page*50;$('#voice-count').textContent='共 '+rows.length+' 个声音 · 已启用 '+voices.edit.voices.filter(v=>v.enabled).length+' 个';
  $('#voice-rows').innerHTML=rows.slice(start,start+50).map(({v,i})=>'<article class="ai-row voice-row"><div><strong>'+aiEscape(v.name)+'</strong><small>'+aiEscape(v.id)+'</small><small>'+aiEscape(v.languages.join('、'))+'</small></div><div class="ai-modelcell"><span>'+aiEscape(v.description)+'</span><small>'+aiEscape(voiceBilling[v.billingClass]||v.billingClass)+' · '+(voiceProof(v)?'已验证':voiceApproved(v)?'管理员已确认 · 未合成验证':'待验证')+' · '+(v.enabled?'已启用':'未启用')+(voices.edit.defaultVoiceID===v.id?' · 默认声音':'')+'</small></div><button data-voice-edit="'+i+'">管理</button></article>').join('')||'<p class="empty">没有匹配的声音。可以同步官方候选或手动添加。</p>';
  $('#voice-pages').innerHTML=(voices.page?'<button id="voice-prev">上一页</button>':'')+(start+50<rows.length?'<button id="voice-next">下一页</button>':'');
  aiClick('[data-voice-edit]',b=>voiceEditor(Number(b.dataset.voiceEdit)));
  if($('#voice-prev'))$('#voice-prev').onclick=()=>{voices.page--;render();};
  if($('#voice-next'))$('#voice-next').onclick=()=>{voices.page++;render();};
 };
 $('#voice-search').oninput=e=>{if(!e.isComposing){voices.query=e.target.value;voices.page=0;render();}};
 $('#voice-search').oncompositionend=e=>{voices.query=e.target.value;voices.page=0;render();};
 $('#voice-language').onchange=e=>{voices.language=e.target.value;voices.page=0;render();};
 $('#voice-sync').onclick=()=>aiWork(async generation=>{
  const result=await api(voiceBase+'/sync',{method:'POST',csrfRequired:true});if(generation!==ai.generation)return;
  voicePicker(result);
 });
 $('#voice-add').onclick=()=>{voices.edit.voices.push({id:'',name:'新音色',description:'',languages:['zh-cn'],styles:['natural'],dialects:[],supportsPitch:false,previewURL:'',billingClass:'unreviewed',enabled:false,rank:100,probeText:'今天沿着河边散步，微风吹过树梢。'});voicePersist();voiceEditor(voices.edit.voices.length-1,true);};
 $('#voice-import').onclick=()=>$('#voice-import-file').click();
 $('#voice-import-file').onchange=e=>aiWork(async generation=>{
  const file=e.target.files[0];e.target.value='';if(!file)return;
  if(file.size>32*1024*1024)throw new Error('候选文件不能超过 32 MB');
  const input=JSON.parse(await file.text());if(generation!==ai.generation)return;
  const count=voiceImportCandidates(input);voiceList();notice('已导入 '+count+' 个未启用候选，费用类别仍需核对；已有声音保持不变。');
 });
 $('#voice-batch').onclick=voiceBatch;
 $('#voice-direct').onclick=voiceDirectPublication;
 $('#voice-history').onclick=()=>voiceHistory();
 $('#voice-discard').onclick=()=>{if(confirm('放弃本机未发布修改，重新读取最新目录？')){sessionStorage.removeItem(voiceStorage());ai.dirty=false;openVoiceCatalog();}};
 $('#voice-save').onclick=()=>voiceSaveDraft();render();
 if($('#voice-rebase'))$('#voice-rebase').onclick=voiceRebase;
}
function voicePicker(inventory){
 const existing=new Set(voices.edit.voices.map(v=>v.id)),suggested=new Set(inventory.suggestedIDs||[]);
 const choices=inventory.voices.filter(v=>!existing.has(v.id)).sort((a,b)=>Number(suggested.has(b.id))-Number(suggested.has(a.id)));
 const selected=new Set(choices.filter(v=>suggested.has(v.id)).map(v=>v.id));
 aiNavigate('voice-picker');clearNotice();
 aiFrame('挑选豆包音色','勾选要添加的声音。加入草稿后，已有音色和默认声音保持不变。',
  '<div class="card prompt-form voice-catalog"><label>搜索音色<input id="voice-picker-search" type="search" placeholder="名称、版本或类别"></label>'+
  '<div class="ai-foot"><span class="muted" id="voice-picker-count" role="status"></span><button class="primary" id="voice-picker-add">加入草稿</button></div>'+
  '<div id="voice-options"></div></div>',voiceList);
 const add=$('#voice-picker-add'),options=$('#voice-options');
 const languages=new Intl.DisplayNames(['zh-CN'],{type:'language'});
 function count(){
  add.disabled=!selected.size;
  $('#voice-picker-count').textContent='已选 '+selected.size+' 个 · 可选 '+choices.length+' 个';
 }
 function render(){
  const query=$('#voice-picker-search').value.trim().toLowerCase();
  options.innerHTML=choices.filter(v=>(v.name+' '+v.description+' '+v.id).toLowerCase().includes(query)).map(v=>
   '<label class="prompt-check"><input type="checkbox" value="'+aiEscape(v.id)+'" '+(selected.has(v.id)?'checked':'')+'><span>'+aiEscape(v.name)+'<small>'+aiEscape(v.description)+' · '+aiEscape(languages.of(v.languages[0]))+'</small></span></label>'
  ).join('')||'<p class="muted">'+(choices.length?'没有匹配的音色。':'所有候选都已在目录中。')+'</p>';
 }
 $('#voice-picker-search').oninput=render;
 options.onchange=e=>{
  if(e.target.checked)selected.add(e.target.value);else selected.delete(e.target.value);
  count();
 };
 add.onclick=()=>{
  if(voices.edit.voices.length+selected.size>5000)return aiError(new Error('合并后的目录不能超过 5000 个声音'));
  let lastRank=Math.max(0,...voices.edit.voices.map(v=>v.rank));
  for(const candidate of choices){
   if(!selected.has(candidate.id))continue;
   const v=voiceConfiguration(candidate);
   v.enabled=true;v.billingClass='unreviewed';v.rank=Math.min(10000,Math.max(v.rank,lastRank+1));lastRank=v.rank;
   voices.edit.voices.push(v);
   if(!voices.edit.defaultVoiceID)voices.edit.defaultVoiceID=v.id;
  }
  voices.query='';voices.language='';voices.page=0;
  voicePersist();voiceList();notice('已将 '+selected.size+' 个声音加入草稿，请核对计费后发布。');
 };
 render();count();
}
function voiceField(v,key,label,type='text',extra=''){
 const value=aiEscape(v[key]??'');
 return '<label>'+label+(type==='textarea'?'<textarea name="'+key+'" rows="3" '+extra+'>'+value+'</textarea>':'<input name="'+key+'" type="'+type+'" value="'+value+'" '+extra+'>')+'</label>';
}
function voiceChecks(v,key,options){return Object.entries(options).map(([value,label])=>'<label class="prompt-check"><input type="checkbox" name="'+key+'" value="'+value+'" '+(v[key].includes(value)?'checked':'')+' '+(key==='styles'&&value==='natural'?'disabled':'')+'>'+label+'</label>').join('');}
function voiceEditor(index,newVoice=false){
 aiNavigate('voice-editor');const v=voices.edit.voices[index],proof=voiceProof(v),writable=voices.data.writesEnabled;
 aiFrame(v.name||'新音色','能力变更后需要重新验证或由管理员确认。名称和排序不影响已有确认。',
  '<form class="card prompt-form" id="voice-form"><fieldset '+(!writable?'disabled':'')+'><legend>展示与调用</legend>'+
  voiceField(v,'id','稳定音色 ID','text','required pattern="'+voiceIDPattern.source+'" '+(!newVoice&&voices.data.current?.voices.some(old=>old.id===v.id)?'readonly':''))+
  voiceField(v,'name','名称','text','required maxlength="80"')+voiceField(v,'description','说明','textarea','maxlength="500"')+
  '<div class="prompt-two">'+voiceField(v,'rank','排序（小的在前）','number','required min="0" max="10000" step="1"')+'<label>计费类别<select name="billingClass">'+Object.entries(voiceBilling).map(([id,name])=>'<option value="'+id+'" '+(v.billingClass===id?'selected':'')+'>'+name+'</option>').join('')+'</select></label></div>'+
  voiceField({...v,languages:v.languages.join(', ')},'languages','语言代码（逗号分隔，例如 zh-cn, en）','text','required')+
  voiceField(v,'previewURL','官方示例音频 HTTPS 地址','url','maxlength="2048" pattern="https://.+"')+
  voiceField(v,'probeText','验证与个性化试听短句','textarea','required')+'<p class="muted">最多 180 个 UTF-8 字节。使用公开短句，不填私人手记。</p></fieldset>'+
  '<fieldset '+(!writable?'disabled':'')+'><legend>需要验证的能力</legend><div class="voice-checks">'+voiceChecks(v,'styles',voiceStyles)+'</div><div class="voice-checks">'+voiceChecks(v,'dialects',voiceDialects)+'</div><label class="prompt-check"><input type="checkbox" name="supportsPitch" '+(v.supportsPitch?'checked':'')+'>支持音调调整</label></fieldset>'+
  '<p class="muted" id="voice-proof">'+(proof?'验证完成于 '+formatTime(proof.verifiedAt)+'，共 '+proof.cases+' 项。':voiceApproved(v)?'管理员已确认开放，尚未合成验证。':'尚无匹配当前能力的验证记录。')+'</p>'+
  '<div class="ai-actions"><button type="button" id="voice-official-preview" '+(!v.previewURL?'disabled':'')+'>试听官方示例</button><button type="button" id="voice-probe" data-ai-work '+(!writable||!voices.data.probesEnabled?'disabled':'')+'>验证并试听（消耗字符）</button><button type="button" id="voice-probe-check" class="hidden" data-ai-work>检查上次验证结果</button></div><div id="voice-audio"></div>'+
  '<fieldset '+(!writable?'disabled':'')+'><legend>开放范围</legend><label class="prompt-check"><input type="checkbox" name="enabled" '+(v.enabled?'checked':'')+'>向 App 开放这个声音</label><button type="button" id="voice-default" '+(!v.enabled||v.id===voices.edit.defaultVoiceID?'disabled':'')+'>'+(v.id===voices.edit.defaultVoiceID?'当前默认声音':'设为默认声音')+'</button><p class="muted">发布时会再次校验费用、验证结果和默认声音。</p></fieldset><div class="ai-foot"><button type="submit">返回音色目录</button><button type="button" class="quiet" id="voice-remove" '+(!writable?'disabled':'')+'>从草稿移除</button></div></form>',voiceList);
 const form=$('#voice-form');
 function changed(event){
  const el=event.target;if(!el.name||el.disabled)return;
  v[el.name]=el.name==='languages'?[...new Set(el.value.split(/[,，\s]+/).filter(Boolean))]:el.name==='styles'||el.name==='dialects'?[...form.querySelectorAll('[name="'+el.name+'"]:checked')].map(e=>e.value):el.type==='checkbox'?el.checked:el.type==='number'?Number(el.value):el.value;
  voicePersist();$('#voice-proof').textContent=voiceProof(v)?'当前能力已验证。':voiceApproved(v)?'管理员已确认开放，尚未合成验证。':'发布前需要合成验证或管理员确认。';
  $('#voice-default').disabled=!v.enabled||!v.id||v.id===voices.edit.defaultVoiceID;
  $('#voice-official-preview').disabled=!v.previewURL;
 }
 form.addEventListener('input',changed);form.addEventListener('change',changed);
 form.onsubmit=e=>{e.preventDefault();voiceList();};
 $('#voice-default').onclick=()=>{voices.edit.defaultVoiceID=v.id;voicePersist();voiceEditor(index);};
 $('#voice-remove').onclick=()=>{if(confirm('从未发布草稿移除这个声音？')){voices.edit.voices.splice(index,1);if(voices.edit.defaultVoiceID===v.id)voices.edit.defaultVoiceID='';voicePersist();voiceList();}};
 $('#voice-official-preview').onclick=()=>{try{const u=new URL(v.previewURL);if(u.protocol!=='https:'||u.username||u.password||u.hash)throw new Error('请填写有效的 HTTPS 示例地址');voicePlay(u.href);}catch(error){aiError(error);}};
 const pendingKey=voicePendingKey(v);
 let pending;try{pending=JSON.parse(sessionStorage.getItem(pendingKey));}catch{}
 const check=$('#voice-probe-check');check.classList.toggle('hidden',!pending);
 async function probe(replay){
  if(!form.reportValidity())return;
  const body=voiceConfiguration(v);
  if(!replay){
   if(!confirm('验证会对所选语言、风格、方言和音调发起真实合成，消耗测试字符。'+(pending?'上次结果仍需核对；本次将创建新的付费验证。':'')))return;
   pending={key:uuid(),body};sessionStorage.setItem(pendingKey,JSON.stringify(pending));check.classList.remove('hidden');
  }
  if(!pending)return;
  await aiWork(async generation=>{
   const result=await api(voiceBase+'/probe',{method:'POST',csrfRequired:true,idempotencyKey:pending.key,body:pending.body});
   voiceRememberProof(result.voice);voicePersist();sessionStorage.removeItem(pendingKey);pending=null;
   if(generation!==ai.generation)return;
   voiceEditor(index);
   if(result.audio)voicePlay(voiceWAV(result.audio,result.sampleRate),true);
   notice(result.replayed?'原验证已完成，没有再次合成；可试听官方示例。':'验证成功，请试听样音，确认效果后再启用发布。');
  });
 }
 $('#voice-probe').onclick=()=>probe(false);check.onclick=()=>probe(true);
}
function voiceWAV(encoded,rate){
 const raw=atob(encoded);if(!raw.length||raw.length%2||rate!==24000||raw.length>1048576)throw new Error('试听音频格式不正确');
 const bytes=new Uint8Array(44+raw.length),view=new DataView(bytes.buffer);
 function label(at,text){for(let i=0;i<text.length;i++)bytes[at+i]=text.charCodeAt(i);}
 label(0,'RIFF');view.setUint32(4,36+raw.length,true);label(8,'WAVE');label(12,'fmt ');view.setUint32(16,16,true);view.setUint16(20,1,true);view.setUint16(22,1,true);view.setUint32(24,rate,true);view.setUint32(28,rate*2,true);view.setUint16(32,2,true);view.setUint16(34,16,true);label(36,'data');view.setUint32(40,raw.length,true);
 for(let i=0;i<raw.length;i++)bytes[44+i]=raw.charCodeAt(i);
 return new Blob([bytes],{type:'audio/wav'});
}
function voicePlay(source,blob=false){
 voiceStopPreview();const host=$('#voice-audio');host.replaceChildren();
 const audio=document.createElement('audio');audio.controls=true;audio.preload='none';audio.setAttribute('aria-label','音色试听');audio.referrerPolicy='no-referrer';
 if(blob){voices.audioURL=URL.createObjectURL(source);audio.src=voices.audioURL;}else audio.src=source;
 voices.audio=audio;host.append(audio);audio.onerror=()=>aiError(new Error('示例音频暂不可播放，请检查地址或重新试听。'));
 audio.play().catch(()=>notice('样音已准备好，点击播放即可试听。'));
}
async function voiceCommand(action,body){
 const slot='voice-command:'+state.user.id+':'+action,identity=JSON.stringify(body);let saved;try{saved=JSON.parse(sessionStorage.getItem(slot));}catch{}
 const command=saved?.identity===identity?saved:{identity,key:uuid()};sessionStorage.setItem(slot,JSON.stringify(command));
 const result=await api(voiceBase+'/'+action,{method:'POST',csrfRequired:true,idempotencyKey:command.key,body});sessionStorage.removeItem(slot);return result;
}
function voiceSaveDraft(skipSynthesisVerification=false){return aiWork(async generation=>{const draft=await voiceCommand('drafts',voices.edit);if(generation!==ai.generation)return;draft.voices.forEach(voiceRememberProof);voiceReview(draft,skipSynthesisVerification);});}
function voiceDirectPublication(){
 const candidates=voices.edit.voices.filter(v=>v.enabled);
 if(!candidates.length)return aiError(new Error('请先挑选或启用音色。'));
 if(candidates.some(v=>!['unreviewed','standard'].includes(v.billingClass)))return aiError(new Error('只能直接开放标准公共音色，请先核对已启用的声音。'));
 if(!confirm('确认已启用的 '+candidates.length+' 个声音均为标准公共音色，并跳过付费合成验证？下一步预览变更。'))return;
 candidates.forEach(v=>{v.billingClass='standard';});
 if(!candidates.some(v=>v.id===voices.edit.defaultVoiceID))voices.edit.defaultVoiceID=candidates.sort((a,b)=>a.rank-b.rank)[0].id;
 voicePersist();return voiceSaveDraft(true);
}
function voiceBlockers(draft,skipSynthesisVerification=false){
 const enabled=draft.voices.filter(v=>v.enabled),reasons=[];
 if(!enabled.length)reasons.push('至少启用一个声音');
 if(!enabled.some(v=>v.id===draft.defaultVoiceID))reasons.push('默认声音必须已启用');
 for(const v of enabled)if(v.billingClass!=='standard'||(!skipSynthesisVerification&&!voiceApproved(v)))reasons.push(v.name+'：需要标准计费及合成验证或管理员确认');
 return reasons;
}
function voiceReview(draft,skipSynthesisVerification=false){
 aiNavigate('voice-review');
 const before=voices.data.current?.voices||[],old=new Map(before.map(v=>[v.id,v])),after=new Map(draft.voices.map(v=>[v.id,v])),changes=[];
 const summaries=v=>v?JSON.stringify(voiceConfiguration(v)):'未配置';
 for(const id of new Set([...old.keys(),...after.keys()]))if(summaries(old.get(id))!==summaries(after.get(id)))changes.push({id,before:old.get(id),after:after.get(id)});
 const blockers=voiceBlockers(draft,skipSynthesisVerification);
 aiFrame('确认音色目录变更','发布后 App 最多约四小时刷新；服务端立即执行停用限制。',
  '<div class="card">'+(skipSynthesisVerification?'<p class="notice" id="voice-direct-notice">管理员确认直接开放：跳过付费合成验证，不会生成试听费用。未验证的声音会如实保留未合成验证状态。</p>':'')+'<p>默认声音：'+aiEscape(voices.data.current?.defaultVoiceID||'未设置')+' → '+aiEscape(draft.defaultVoiceID||'未设置')+'</p><p>启用声音：'+before.filter(v=>v.enabled).length+' → '+draft.voices.filter(v=>v.enabled).length+'</p>'+blockers.map(r=>'<p class="notice error">'+aiEscape(r)+'</p>').join('')+'</div><div class="prompt-diff">'+changes.map(c=>'<article class="card"><h3>'+aiEscape(c.after?.name||c.before?.name||c.id)+'</h3><div class="prompt-two"><div><small>当前发布版</small>'+voiceSummary(c.before)+'</div><div><small>候选版本</small>'+voiceSummary(c.after)+'</div></div></article>').join('')+'</div><div class="ai-foot"><button id="voice-edit-again">继续编辑</button><button id="voice-publish" class="primary" data-ai-work '+(blockers.length?'disabled':'')+'>确认发布</button></div>',voiceList);
 $('#voice-edit-again').onclick=voiceList;
 $('#voice-publish').onclick=()=>aiWork(async generation=>{
  await voiceCommand('publish',{revision:draft.version,baseVersion:draft.baseVersion,...(skipSynthesisVerification?{skipSynthesisVerification:true}:{})});
  sessionStorage.removeItem(voiceStorage());ai.dirty=false;if(generation!==ai.generation)return;
  await openVoiceCatalog();notice('音色目录已发布。');
 });
}
function voiceSummary(v){
 if(!v)return '<p>未配置</p>';
 const rows=[['稳定 ID',v.id],['名称',v.name],['说明',v.description],['语言',v.languages.join('、')],['风格',v.styles.map(s=>voiceStyles[s]||s).join('、')],['方言',v.dialects.map(d=>voiceDialects[d]||d).join('、')||'默认发音'],['音调',v.supportsPitch?'支持调整':'原声'],['计费',voiceBilling[v.billingClass]],['开放',v.enabled?'启用':'停用'],['排序',v.rank],['试听短句',v.probeText],['示例地址',v.previewURL||'未设置']];
 return '<dl class="voice-summary">'+rows.map(([key,value])=>'<dt>'+aiEscape(key)+'</dt><dd>'+aiEscape(value)+'</dd>').join('')+'</dl>';
}
function voiceRebase(){return aiWork(async generation=>{
 const baseVersion=voices.edit.baseVersion;
 const [base,latest]=await Promise.all([baseVersion?api(voiceBase+'/revisions/'+encodeURIComponent(baseVersion)):Promise.resolve({voices:[],defaultVoiceID:''}),api(voiceBase)]);
 if(generation!==ai.generation)return;
 const keyed=v=>({defaultVoiceID:v?.defaultVoiceID||'',voices:Object.fromEntries((v?.voices||[]).map(row=>[row.id,voiceConfiguration(row)]))});
 const merged=promptMergePolicies(keyed(base),keyed(voices.edit),keyed(latest.current));
 aiNavigate('voice-rebase');
 aiFrame('合并最新音色目录','未冲突的修改已合并。冲突项由你选择，之后仍需预览和确认发布。',
  '<div class="card prompt-form">'+merged.conflicts.map((c,i)=>'<label>'+aiEscape(c.path)+'<select data-voice-conflict="'+i+'"><option value="local">保留本机：'+aiEscape(promptDisplay(c.local))+'</option><option value="remote">采用最新：'+aiEscape(promptDisplay(c.remote))+'</option></select></label>').join('')+(merged.conflicts.length?'':'<p>没有字段冲突，可以继续编辑。</p>')+'<button id="voice-merge">保留选择并继续编辑</button></div>',voiceList);
 $('#voice-merge').onclick=()=>{
  aiView().querySelectorAll('[data-voice-conflict]').forEach(el=>{
   if(el.value!=='remote')return;const c=merged.conflicts[Number(el.dataset.voiceConflict)],keys=c.path.split('.'),last=keys.pop(),target=keys.reduce((value,key)=>value[key],merged.policy);
   if(c.remote===undefined)delete target[last];else target[last]=structuredClone(c.remote);
  });
  voices.data=latest;(latest.current?.voices||[]).forEach(voiceRememberProof);
  voices.edit={baseVersion:latest.current?.version||'',defaultVoiceID:merged.policy.defaultVoiceID,voices:Object.values(merged.policy.voices)};
  voicePersist();voiceList();
 };
});}
function voiceHistory(cursor='',previous=[]){
 aiNavigate('voice-history');return aiWork(async generation=>{
  const data=await api(voiceBase+'/history'+(cursor?'?cursor='+encodeURIComponent(cursor):''));if(generation!==ai.generation)return;
  const rows=[...previous,...data.revisions];
  aiFrame('音色目录历史','恢复会生成新草稿，确认发布前当前目录保持有效。','<div class="ai-list">'+rows.map((r,i)=>'<article class="ai-row voice-row"><div><strong>'+(r.version===voices.data.current?.version?'当前发布版':r.publishedAt?'历史发布版':'草稿')+'</strong><small>'+formatTime(r.publishedAt||r.createdAt)+'</small></div><span>'+r.enabledCount+' 个开放声音</span><button data-voice-restore="'+i+'" '+(!voices.data.writesEnabled?'disabled':'')+'>载入为草稿</button></article>').join('')+'</div>'+(data.nextCursor?'<button id="voice-more">更早版本</button>':''),voiceList);
  aiClick('[data-voice-restore]',b=>{
   if(ai.dirty&&!confirm('用历史内容替换本机未发布草稿？'))return;
   aiWork(async generation=>{
    const r=await api(voiceBase+'/revisions/'+encodeURIComponent(rows[Number(b.dataset.voiceRestore)].version));if(generation!==ai.generation)return;
    if(!r.voices.every(v=>v.resourceID&&v.resourceID===voiceResource(v.id)))throw new Error('当前模型不支持此版本的音色');
    r.voices.forEach(voiceRememberProof);
    voices.edit={baseVersion:voices.data.current?.version||'',defaultVoiceID:r.defaultVoiceID,voices:r.voices.map(voiceConfiguration)};
    voicePersist();voiceList();notice('历史内容已载入草稿，仍需预览和确认发布。');
   });
  });
  if($('#voice-more'))$('#voice-more').onclick=()=>voiceHistory(data.nextCursor,rows);
 });
}

function voiceImportCandidates(input){
 if(!input||typeof input!=='object'||Array.isArray(input)||Object.keys(input).some(k=>!['voices','defaultVoiceID','baseVersion'].includes(k))||!Array.isArray(input.voices)||!input.voices.length||input.voices.length>5000)throw new Error('请导入包含 voices 数组的候选 JSON，最多 5000 个声音');
 const keys=Object.keys(voiceConfiguration({})),seen=new Set();
 const candidates=input.voices.map(value=>{
  if(!value||typeof value!=='object'||Array.isArray(value)||Object.keys(value).some(k=>!keys.includes(k))||typeof value.id!=='string'||!voiceIDPattern.test(value.id)||seen.has(value.id)||typeof value.name!=='string'||!value.name.trim()||[...value.name].length>80||!Array.isArray(value.languages)||!value.languages.length||value.languages.some(v=>typeof v!=='string'||!v))throw new Error('候选包含无效或重复的音色，或夹带验证证据；尚未导入任何修改');
  seen.add(value.id);
  for(const key of ['styles','dialects'])if(value[key]!==undefined&&(!Array.isArray(value[key])||value[key].some(v=>typeof v!=='string')))throw new Error('候选能力列表格式无效');
  if(value.description!==undefined&&(typeof value.description!=='string'||[...value.description].length>500)||typeof value.probeText!=='string'||!value.probeText.trim()||new TextEncoder().encode(value.probeText).length>180||value.supportsPitch!==undefined&&typeof value.supportsPitch!=='boolean'||!Number.isInteger(value.rank)||value.rank<0||value.rank>10000||value.billingClass!==undefined&&!Object.hasOwn(voiceBilling,value.billingClass))throw new Error('候选名称、短句、费用或排序格式无效');
  const v=voiceConfiguration(value);
  if(!v.styles.includes('natural')||v.styles.some(k=>!Object.hasOwn(voiceStyles,k))||v.dialects.some(k=>!Object.hasOwn(voiceDialects,k)))throw new Error('候选包含当前不支持的能力');
  if(v.previewURL){const u=new URL(v.previewURL);if(typeof v.previewURL!=='string'||v.previewURL.length>2048||u.protocol!=='https:'||u.username||u.password||u.hash)throw new Error('候选示例必须是有效的公开 HTTPS 地址');}
  v.enabled=false;if(!['premium','voice-slot','unavailable'].includes(v.billingClass))v.billingClass='unreviewed';return v;
 });
 const ids=new Set(voices.edit.voices.map(v=>v.id)),added=candidates.filter(v=>!ids.has(v.id));
 if(ids.size+added.length>5000)throw new Error('合并后的目录不能超过 5000 个声音');
 voices.edit.voices.push(...added);
 if(!voices.edit.defaultVoiceID&&seen.has(input.defaultVoiceID))voices.edit.defaultVoiceID=input.defaultVoiceID;
 voicePersist();return added.length;
}
function voicePendingKey(v){return 'voice-probe:'+state.user.id+':'+v.id;}
function voiceBatch(){
 aiNavigate('voice-batch');const generation=ai.generation;
 const available=voices.edit.voices.filter(v=>['unreviewed','standard'].includes(v.billingClass)&&!voiceProof(v)&&!sessionStorage.getItem(voicePendingKey(v))).sort((a,b)=>a.rank-b.rank);
 const candidates=()=>available.filter(v=>v.enabled||include.checked);
 const checked=()=>available.filter(v=>!v.enabled&&v.billingClass==='standard'&&voiceProof(v));
 aiFrame('批量验证候选','逐个真实合成，沿用项目预算和每日字符额度。失败项保留原请求，不会自动重新购买验证，也不会自动启用或发布。',
  '<form id="voice-batch-form" class="card prompt-form"><label class="prompt-check '+(available.every(v=>v.enabled)?'hidden':'')+'"><input type="checkbox" id="voice-batch-include">同时验证未启用的候选（'+available.filter(v=>!v.enabled).length+' 个）</label><p>本次可验证 <span id="voice-batch-count"></span> 个声音。尚待核对的历史请求请进入单个声音管理页检查。</p><label class="prompt-check"><input type="checkbox" id="voice-batch-price" required>我已核对这些候选属于标准公共音色，不包含复刻槽位或需单独授权的声音</label><div class="ai-actions"><button id="voice-batch-start" class="primary">确认计费并开始验证</button><button id="voice-batch-stop" type="button" class="hidden">停止后续验证</button></div><p id="voice-batch-status" role="status">尚未开始</p><ul id="voice-batch-errors"></ul></form><div class="ai-foot"><button id="voice-batch-enable">启用本轮验证通过的音色</button><button id="voice-batch-back">返回音色目录</button></div>',voiceList);
 const form=$('#voice-batch-form'),start=$('#voice-batch-start'),stop=$('#voice-batch-stop'),price=$('#voice-batch-price'),status=$('#voice-batch-status'),errors=$('#voice-batch-errors'),enable=$('#voice-batch-enable');
 const include=$('#voice-batch-include');
 function updateCount(){
  $('#voice-batch-count').textContent=candidates().length;
  start.disabled=!candidates().length;price.checked=false;
 }
 include.onchange=updateCount;updateCount();
 enable.disabled=!checked().length;
 let stopped=false,running=false;
 stop.onclick=()=>{stopped=true;status.textContent='正在完成当前请求，不再验证下一个声音。';};
 $('#voice-batch-back').onclick=voiceList;
 enable.onclick=()=>{
  if(running||!confirm('将 '+checked().length+' 个已验证的标准音色加入开放草稿？发布前仍可检查差异。'))return;
  const verified=checked();
  verified.forEach(v=>v.enabled=true);
  if(!voices.edit.voices.some(v=>v.enabled&&v.id===voices.edit.defaultVoiceID))voices.edit.defaultVoiceID=verified.sort((a,b)=>a.rank-b.rank)[0]?.id||'';
  voicePersist();voiceList();
 };
 form.onsubmit=async event=>{
  event.preventDefault();if(running||!form.reportValidity())return;
  const batch=candidates();include.disabled=true;running=true;start.disabled=true;price.disabled=true;enable.disabled=true;stop.classList.remove('hidden');
  let success=0,processed=0,consecutive=0;
  try{
   for(const v of batch){
    if(stopped||generation!==ai.generation)break;
    v.billingClass='standard';voicePersist();
    const pending={key:uuid(),body:voiceConfiguration(v)},key=voicePendingKey(v);sessionStorage.setItem(key,JSON.stringify(pending));
    try{
     const result=await api(voiceBase+'/probe',{method:'POST',csrfRequired:true,idempotencyKey:pending.key,body:pending.body});
     if(generation!==ai.generation)return;
     voiceRememberProof(result.voice);voicePersist();sessionStorage.removeItem(key);success++;consecutive=0;
    }catch(error){
     consecutive++;const item=document.createElement('li');item.textContent=v.name+'：'+error.message+'（保留原请求待核对）';errors.append(item);
     if(error.status===401||error.status===403||['voice_probe_quota_exceeded','voice_budget_protected','voice_service_busy',
      'voice_provider_access_denied','voice_provider_credits_exhausted'].includes(error.code))stopped=true;
    }
    processed++;status.textContent='已处理 '+processed+' / '+batch.length+'，成功 '+success+'，待核对 '+(processed-success)+'。';
    if(consecutive>=3){status.textContent+='连续三项失败，已停止后续验证。';break;}
   }
  }catch(error){if(generation===ai.generation)aiError(error);}
  finally{
   running=false;if(generation!==ai.generation)return;
   stop.classList.add('hidden');enable.disabled=!checked().length;
   status.textContent+=' 本轮已结束；返回后可继续尚未验证的声音，原失败请求不会自动重试。';
  }
 };
}
