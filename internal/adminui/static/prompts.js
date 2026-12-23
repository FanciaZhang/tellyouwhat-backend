const prompts = {scope:null, page:'organize', data:null, edit:null, style:null, generation:0, draft:null};
const promptPages = {organize:'智能整理',voice:'语音整理',styles:'写作风格',illustrations:'配图'};
const promptLabels = {systemPrompt:'附加 System Prompt',prompt:'提示词',polishPrompt:'成稿附加提示词',removeRepetition:'去除口头重复',automaticPunctuation:'自动标点',normalizeNumbers:'数字规范化',entryTitlePrompt:'手记标题提示词',illustrationSuggestionPrompt:'配图场景提示词',illustrationGenerationPrompt:'图片生成提示词',defaultStyle:'默认风格',name:'名称',description:'说明',example:'示例',enabled:'启用',order:'排序'};
// Saved drafts and historical evaluations may still contain server-only fields.
function editablePromptPolicy(value){
 const policy=structuredClone(value),j=policy.journal;
 if(j){
  j.organize={prompt:j.organize.prompt};
  delete j.voice.parameters;
  delete j.voice.lightweight;
 }
 return policy;
}
function promptStorage(){return `prompt-editor:${state.user.id}:${prompts.scope}`;}
function promptPersist(){ai.dirty=true;sessionStorage.setItem(promptStorage(),JSON.stringify({base:prompts.data.editBase||prompts.data.current.id,policy:prompts.edit}));const status=$('#prompt-save-status');if(status)status.textContent='有未发布的修改 · 已暂存在本机';}
function promptRead(path){return path.split('.').reduce((v,k)=>v?.[k],prompts.edit);}
function promptWrite(path,value){const keys=path.split('.'),last=keys.pop();keys.reduce((v,k)=>v[k],prompts.edit)[last]=value;promptPersist();}
function promptEntryCards(){
 const allows=id=>!state.apps.length||state.apps.some(app=>app.id===id);
 return `<div class="prompt-entry-grid">${allows('health')?'<button class="card prompt-entry" data-prompt-open="health"><strong>健康 · 系统提示词</strong><span>按八个功能发布附加指令</span></button>':''}${allows('journal')?Object.entries(promptPages).map(([id,name])=>`<button class="card prompt-entry" data-prompt-open="${id}"><strong>手记 · ${name}</strong><span>${id==='organize'?'标题与整理提示词':id==='voice'?'编辑规则、成稿提示词与语音识别':id==='illustrations'?'场景提取与图片生成指令':'名称、示例、表达风格与默认选择'}</span></button>`).join('')+'<button class="card prompt-entry" data-prompt-open="voice-lab"><strong>手记 · 语音调试</strong><span>录音、上传音频、转写与成稿 prompt 试跑</span></button><button class="card prompt-entry" data-prompt-open="voices"><strong>手记 · 朗读音色</strong><span>声音目录、能力验证与开放范围</span></button><button class="card prompt-entry" data-prompt-open="evaluation"><strong>手记 · 效果评测</strong><span>样例、版本对比与 AI 评分</span></button>':''}</div>`;
}
function promptBindEntries(){aiClick('[data-prompt-open]',b=>b.dataset.promptOpen==='health'?promptHealthHome():b.dataset.promptOpen==='voice-lab'?openVoiceLab():b.dataset.promptOpen==='evaluation'?openEvaluations():b.dataset.promptOpen==='voices'?openVoiceCatalog():openPrompts('journal',b.dataset.promptOpen));}
function promptHealthHome(){aiNavigate('prompt-health');aiFrame('健康 · 系统提示词','仅附加到经过后端的请求；正常情况下发布后最多约一分钟生效。',`<div class="ai-list">${ai.rows.map(r=>`<article class="ai-row"><div><strong>${aiEscape(aiLabels[r.operation]||r.operation)}</strong><small>独立版本 · 默认不附加指令</small></div><button class="secondary" data-health-prompt="${aiEscape(r.operation)}">编辑提示词</button></article>`).join('')}</div>`,aiHome);aiClick('[data-health-prompt]',b=>openPrompts('health:'+b.dataset.healthPrompt,'health'));}
async function openPrompts(scope,page){
 aiNavigate('prompt');prompts.generation++;const generation=prompts.generation, navigation=ai.generation;
 prompts.scope=scope;prompts.page=page;prompts.style=null;
 aiFrame(scope==='journal'?'手记 · 配置管理':'健康 · 系统提示词','正在读取最新发布版…','',aiHome);
 await aiWork(async()=>{
 const data=await api(`/api/v1/ai/prompts?scope=${encodeURIComponent(scope)}`);if(generation!==prompts.generation||navigation!==ai.generation)return;
 prompts.data=data;prompts.edit=structuredClone(data.current.policy);let saved;try{saved=JSON.parse(sessionStorage.getItem(promptStorage()));}catch{}
 if(saved?.base===data.current.id){prompts.edit=editablePromptPolicy(saved.policy);ai.dirty=true;}
 else if(saved){prompts.edit=editablePromptPolicy(saved.policy);prompts.data.editBase=saved.base;ai.dirty=true;}
 else ai.dirty=false;
 promptForm();
 });
}
function promptField(path,label,kind='text',options={}){
 const value=promptRead(path),id='prompt-'+path.replaceAll('.','-');let control;
 if(kind==='textarea')control=`<textarea id="${id}" name="${path}" rows="${options.rows||8}" maxlength="${options.max||64000}" spellcheck="false">${aiEscape(value||'')}</textarea>`;
 else if(kind==='checkbox')control=`<input id="${id}" name="${path}" type="checkbox" ${value?'checked':''}>`;
 else control=`<input id="${id}" name="${path}" type="${kind}" value="${aiEscape(value==null?'':String(value))}" ${kind==='number'?`min="${options.min??0}" max="${options.max??65536}" step="${options.step||1}" inputmode="decimal"`:''} ${options.optional?'':'required'} ${options.placeholder?`placeholder="${aiEscape(options.placeholder)}"`:''}>`;
 return `<label class="${kind==='checkbox'?'prompt-check':''}" for="${id}">${kind==='checkbox'?control:''}<span>${aiEscape(label)}</span>${kind!=='checkbox'?control:''}</label>`;
}
function promptStyleForm(){
 const j=prompts.edit.journal;const ordered=j.styles.map((s,i)=>({...s,index:i})).sort((a,b)=>a.order-b.order||a.id.localeCompare(b.id));
 if(prompts.style==null)prompts.style=ordered[0].index;const i=prompts.style,style=j.styles[i],base=`journal.styles.${i}`;
 return `<div class="prompt-style-layout"><nav class="prompt-style-list" aria-label="写作风格">${ordered.map(s=>`<button type="button" data-prompt-style="${s.index}" class="${s.index===i?'selected':''}" aria-pressed="${s.index===i}">${aiEscape(s.name)}<small>${s.id===j.defaultStyle?'默认 · ':''}${s.enabled?'启用':'已停用'}</small></button>`).join('')}<button type="button" id="prompt-add-style">＋ 新增风格</button></nav><div class="prompt-style-editor"><p class="muted">稳定 ID：${aiEscape(style.id)}</p>${promptField(base+'.name','名称')}${promptField(base+'.description','说明','textarea',{rows:2,max:2000})}${promptField(base+'.example','示例','textarea',{rows:4,max:8000})}${promptField(base+'.prompt','风格提示词','textarea',{rows:8,max:16000})}<div class="prompt-two">${promptField(base+'.order','排序（小的在前）','number',{max:10000})}${promptField(base+'.enabled','允许新选择','checkbox')}</div><button type="button" id="prompt-set-default" ${!style.enabled||j.defaultStyle===style.id?'disabled':''}>${j.defaultStyle===style.id?'当前默认风格':'设为默认风格'}</button><p class="muted">停用后不再提供新选择，已有手记和设置中的选择继续保留。</p></div></div>`;
}
function promptForm(){aiNavigate('prompt');
 ai.screen='prompt';const journal=prompts.scope==='journal',page=prompts.page;
 let fields=journal?`<div class="ai-tabs" aria-label="手记配置页面">${Object.entries(promptPages).map(([id,name])=>`<button type="button" data-prompt-page="${id}" aria-pressed="${id===page}">${name}</button>`).join('')}</div>`:'';
 if(!journal)fields+=promptField('systemPrompt','附加 System Prompt','textarea',{rows:18});
 else if(page==='organize')fields+=promptField('journal.entryTitlePrompt','手记标题提示词（整理后）','textarea',{rows:10,max:16000})+promptField('journal.organize.prompt','智能整理提示词','textarea',{rows:10});
 else if(page==='voice')fields+=promptField('journal.voice.polishPrompt','成稿附加提示词','textarea',{rows:8,max:16000})+promptField('journal.voice.prompt','语音编辑提示词','textarea',{rows:16})+promptField('journal.voice.removeRepetition','去除口头重复（整理规则）','checkbox')+`<fieldset><legend>语音识别</legend>${promptField('journal.voice.automaticPunctuation','自动标点','checkbox')}${promptField('journal.voice.normalizeNumbers','数字规范化','checkbox')}<p class="muted">在下一次语音识别连接建立时生效。</p></fieldset>`;
 else if(page==='illustrations')fields+=promptField('journal.illustrationSuggestionPrompt','配图场景提示词','textarea',{rows:14,max:16000})+promptField('journal.illustrationGenerationPrompt','图片生成提示词','textarea',{rows:10,max:4000});
 else fields+=promptStyleForm();
 const title=journal?'手记 · '+promptPages[page]:(aiLabels[prompts.scope.slice(7)]||'健康')+' · 系统提示词';
 aiFrame(title,journal?'提示词和风格目录一起发布。正常情况下最多约一分钟生效。':'保留 App 原始提示词、媒体顺序和响应结构。',`<form id="prompt-form" class="card prompt-form">${prompts.data.editBase?'<p class="notice error">发布版已变化；本机修改已保留。请将修改合入最新版本。</p><button type="button" id="prompt-rebase">合并到最新发布版</button>':''}${fields}<div class="ai-foot"><span id="prompt-save-status" class="muted">${ai.dirty?'有未发布的修改 · 已暂存在本机':'当前为已发布版本'}</span><button type="button" class="quiet" id="prompt-history">历史版本</button><button type="submit" class="primary" ${!prompts.data.writesEnabled?'disabled':''}>保存草稿并预览</button></div></form>`,()=>journal?aiHome():promptHealthHome());
 const form=$('#prompt-form');
 // Values are copied into state without replacing any editing nodes, including during IME composition.
 form.addEventListener('input',event=>{const el=event.target;if(!el.name)return;let value=el.type==='checkbox'?el.checked:el.type==='number'?(el.value===''?null:Number(el.value)):el.value;promptWrite(el.name,value);if(el.name.endsWith('.name')&&prompts.page==='styles'){const button=$(`[data-prompt-style="${prompts.style}"]`);if(button)button.firstChild.textContent=value;}if(el.name.endsWith('.enabled')&&$('#prompt-set-default')){const style=prompts.edit.journal.styles[prompts.style];$('#prompt-set-default').disabled=!style.enabled||prompts.edit.journal.defaultStyle===style.id;}});
 form.onsubmit=event=>{event.preventDefault();promptCreateDraft();};
 aiClick('[data-prompt-page]',b=>{prompts.page=b.dataset.promptPage;promptForm();});
 aiClick('[data-prompt-style]',b=>{prompts.style=Number(b.dataset.promptStyle);promptForm();});
 $('#prompt-history').onclick=()=>promptHistory();if($('#prompt-rebase'))$('#prompt-rebase').onclick=promptRebase;
 if($('#prompt-add-style'))$('#prompt-add-style').onclick=()=>{const styles=prompts.edit.journal.styles;styles.push({id:'style-'+uuid(),name:'新风格',description:'',example:'',prompt:'',enabled:true,order:Math.max(...styles.map(s=>s.order))+1});prompts.style=styles.length-1;promptPersist();promptForm();$(`[name="journal.styles.${prompts.style}.name"]`).focus();};
 if($('#prompt-set-default'))$('#prompt-set-default').onclick=()=>{promptWrite('journal.defaultStyle',prompts.edit.journal.styles[prompts.style].id);promptForm();};
}
async function promptCommand(action,body){const slot=`prompt-command:${state.user.id}:${action}`,identity=JSON.stringify({...body,previewToken:undefined});let saved;try{saved=JSON.parse(sessionStorage.getItem(slot));}catch{}const command=saved?.identity===identity?saved:{identity,key:uuid()};sessionStorage.setItem(slot,JSON.stringify(command));const result=await api(`/api/v1/ai/prompts/${action}`,{method:'POST',csrfRequired:true,idempotencyKey:command.key,body});sessionStorage.removeItem(slot);return result;}
function promptCreateDraft(){return aiWork(async generation=>{const draft=await promptCommand('drafts',{scope:prompts.scope,baseVersion:prompts.data.editBase||prompts.data.current.id,policy:editablePromptPolicy(prompts.edit)});if(generation!==ai.generation)return;prompts.draft=draft;await promptPreview(draft.id);});}
function promptFlatten(value,path='',out={}){if(value&&typeof value==='object'){for(const [k,v]of Object.entries(value))promptFlatten(v,path?path+'.'+k:k,out);}else out[path]=value;return out;}
function promptDifference(before,after){const a=promptFlatten(before),b=promptFlatten(after);return [...new Set([...Object.keys(a),...Object.keys(b)])].filter(k=>a[k]!==b[k]).map(k=>({path:k,label:k.split('.').map(v=>promptLabels[v]||({journal:'手记',organize:'智能整理',voice:'语音整理',styles:'写作风格',illustrations:'配图'})[v]||v).join(' · '),before:a[k],after:b[k]}));}
function promptDisplay(v){return v==null?'未设置':typeof v==='boolean'?(v?'开启':'关闭'):String(v);}
async function promptPreview(id){aiNavigate('prompt-preview');const generation=ai.generation;const preview=await api(`/api/v1/ai/prompts/revisions/${id}`);if(generation!==ai.generation)return;const diff=promptDifference(preview.before,preview.after);aiFrame('确认配置变更','AI 评分仅供参考，由你决定是否发布。恢复历史内容也会生成新版本。',`<div class="prompt-version-tabs"><button data-prompt-version="before">当前发布版</button><button data-prompt-version="after" aria-pressed="true">候选版本</button></div><div class="prompt-diff" data-version="after">${diff.map(d=>`<article class="card"><h3>${aiEscape(d.label)}</h3><div class="prompt-two"><div class="prompt-before"><small>当前发布版</small><pre>${aiEscape(promptDisplay(d.before))}</pre></div><div class="prompt-after"><small>候选版本</small><pre>${aiEscape(promptDisplay(d.after))}</pre></div></div></article>`).join('')||'<p class="muted">内容没有变化。</p>'}</div>${preview.blockers?.length?`<p class="notice error">${preview.blockers.map(aiEscape).join('；')}</p>`:''}<div class="ai-foot"><button id="prompt-edit-again">继续编辑</button>${preview.revision.scope==='journal'?'<button id="prompt-evaluate">评测这个版本</button>':''}<button class="primary" data-ai-work id="prompt-publish" ${!preview.canPublish||!diff.length?'disabled':''}>确认发布</button></div>`,promptForm);$('#prompt-edit-again').onclick=promptForm;if($('#prompt-evaluate'))$('#prompt-evaluate').onclick=()=>openEvaluations(id);aiClick('[data-prompt-version]',b=>{$('.prompt-diff').dataset.version=b.dataset.promptVersion;aiView().querySelectorAll('[data-prompt-version]').forEach(el=>el.setAttribute('aria-pressed',String(el===b)));});$('#prompt-publish').onclick=()=>aiWork(async()=>{await promptCommand('publish',{scope:prompts.scope,revision:id,baseVersion:preview.revision.baseVersion,previewToken:preview.previewToken});sessionStorage.removeItem(promptStorage());ai.dirty=false;await openPrompts(prompts.scope,prompts.page);notice('配置已发布，正常情况下最多约一分钟生效。');});}
function promptHistory(cursor='',previous=[]){aiNavigate('prompt-history');return aiWork(async generation=>{const history=await api(`/api/v1/ai/prompts/history?scope=${encodeURIComponent(prompts.scope)}${cursor?'&cursor='+encodeURIComponent(cursor):''}`);if(generation!==ai.generation)return;history.revisions=[...previous,...history.revisions];aiFrame('配置历史','恢复历史内容会创建新版本，当前配置在发布前保持有效。',`<div class="ai-list">${history.revisions.map(r=>`<article class="ai-row"><div><strong>${r.id===prompts.data.current.id?'当前发布版':r.publishedAt?'历史发布版':'草稿'}</strong><small>${formatTime(r.publishedAt||r.createdAt)}</small></div><button data-prompt-history="${r.id}">查看差异</button><button data-prompt-restore="${r.id}">${r.publishedAt?'恢复为草稿':'另存为新草稿'}</button></article>`).join('')}</div>${history.nextCursor?'<button id="prompt-history-more">更早版本</button>':''}`,promptForm);if($('#prompt-history-more'))$('#prompt-history-more').onclick=()=>promptHistory(history.nextCursor,history.revisions);aiClick('[data-prompt-history]',b=>aiWork(()=>promptPreview(b.dataset.promptHistory)));aiClick('[data-prompt-restore]',b=>{prompts.edit=structuredClone(history.revisions.find(r=>r.id===b.dataset.promptRestore).policy);promptPersist();promptForm();});});}

function promptMergePolicies(base,local,remote){
 const conflicts=[];
 function merge(a,b,c,path){
  if(JSON.stringify(b)===JSON.stringify(a))return structuredClone(c);
  if(JSON.stringify(c)===JSON.stringify(a)||JSON.stringify(b)===JSON.stringify(c))return structuredClone(b);
  if(path==='journal.styles'){const map=v=>Object.fromEntries((v||[]).map(s=>[s.id,s]));const merged=merge(map(a),map(b),map(c),path+'.byID');return Object.values(merged);}
  if(b&&c&&typeof b==='object'&&typeof c==='object'&&!Array.isArray(b)&&!Array.isArray(c)){const out={};for(const key of new Set([...Object.keys(a||{}),...Object.keys(b),...Object.keys(c)])){const value=merge(a?.[key],b[key],c[key],path?path+'.'+key:key);if(value!==undefined)out[key]=value;}return out;}
  conflicts.push({path,local:b,remote:c});return structuredClone(b);
 }
 return {policy:merge(base,local,remote,''),conflicts};
}
function promptRebase(){return aiWork(async generation=>{const [old,latest]=await Promise.all([api('/api/v1/ai/prompts/revisions/'+prompts.data.editBase),api('/api/v1/ai/prompts?scope='+encodeURIComponent(prompts.scope))]);if(generation!==ai.generation)return;const result=promptMergePolicies(old.revision.policy,prompts.edit,latest.current.policy);aiNavigate('prompt-rebase');aiFrame('合并到最新发布版','未冲突的修改自动合并；冲突字段由你选择，确认后还需要查看完整差异才能发布。',`<div class="card">${result.conflicts.map((v,i)=>`<fieldset><legend>${aiEscape(v.path)}</legend><div class="prompt-two"><pre>${aiEscape(promptDisplay(v.local))}</pre><pre>${aiEscape(promptDisplay(v.remote))}</pre></div><label>采用<select data-prompt-conflict="${i}"><option value="local">本机修改</option><option value="remote">最新发布版</option></select></label></fieldset>`).join('')||'<p>没有字段冲突，本机修改可以合并。</p>'}<button class="primary" id="prompt-merge-accept">保留选择并继续编辑</button></div>`,promptForm);$('#prompt-merge-accept').onclick=()=>{aiView().querySelectorAll('[data-prompt-conflict]').forEach(el=>{if(el.value!=='remote')return;const v=result.conflicts[Number(el.dataset.promptConflict)],keys=v.path.split('.');let target=result.policy;for(let i=0;i<keys.length-1;i++){if(keys[i]==='byID'){target=target.find(s=>s.id===keys[++i]);}else target=target[keys[i]];}const last=keys.at(-1);if(v.remote===undefined)delete target[last];else target[last]=structuredClone(v.remote);});prompts.data=latest;prompts.edit=result.policy;promptPersist();promptForm();};});}
