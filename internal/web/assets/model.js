import {deleteButton} from './delete.js'
import {h,icon,main,api,button,row,muted,pill,line,link,title,heading,size,compact,count,badge,url,technical,fileRow} from './ui.js'

function summary(page) {
  const a=page.Analysis, t=a.Transformer, l=a.LoRA
  const values=[...new Set((a.Choices||[]).map(c=>c.Family))]
  if (!values.length) values.push(a.Revision.library_name||'Manual selection')
  if (a.Pipeline) values.push(a.Pipeline)
  if (t) {
    if (t.Architectures?.length) values.push(t.Architectures.join(', '))
    else if (t.model_type) values.push(t.model_type)
    if (page.Parameters) values.push(compact(page.Parameters)+' parameters')
    if (t.max_position_embeddings) values.push(t.max_position_embeddings.toLocaleString('en')+' token context')
    if (t.vocab_size) values.push(compact(t.vocab_size)+' vocabulary')
    if (t.quantization_config) {
      const q=t.quantization_config
      if(q.Bits) values.push(q.Bits+'-bit')
      if(q.group_size) values.push('Group size '+q.group_size)
    }
  }
  if(l) {
    if(l.base_model_name_or_path) values.push('Base: '+l.base_model_name_or_path)
    if(l.r) values.push('Rank '+l.r)
    if(l.lora_alpha) values.push('Alpha '+l.lora_alpha)
    if(page.Targets?.length) values.push('Targets: '+page.Targets.join(', '))
  }
  return h('div','facts',values.map(v=>pill(v)),muted(count(a.Files?.length||0,'file')))
}

function revisionPicker(page) {
  const r=page.Analysis.Revision
  if (page.Installed) return row(icon('branch'),r.Ref,pill('Installed revision','green'))
  const choose=h('select',{'aria-label':'Branch or revision'})
  const refs=page.Refs
  for (const [label,options] of [['Branches',refs.Branches],['Tags',refs.Tags]]) {
    if (options?.length) choose.append(h('optgroup',{label},options.map(x=>h('option',{value:x.Name},x.Name))))
  }
  if (![...choose.options].some(o=>o.value===r.Ref)) choose.append(h('option',{value:r.Ref},r.Ref))
  choose.value=r.Ref
  choose.append(h('option',{value:''},'Other revision…'))
  choose.onchange=()=>{
    const ref=choose.value || prompt('Enter a branch, tag or full commit ID')
    if (ref) location.assign(url('/model',{repo:r.Repo,ref}))
    else choose.value=r.Ref
  }
  return row(icon('branch'),choose)
}

function modelCard(id) {
  const d=h('details','panel card',h('summary',null,icon('file'),'Model card',icon('right')))
  d.ontoggle=async()=>{
    if (!d.open||d.childElementCount>1) return
    const body=h('pre',null,'Loading card…')
    d.append(body)
    try {body.textContent=(await api(url('card',{id})))||'This model has an empty card.'}
    catch(e){body.textContent=e.message}
  }
  return d
}

function choiceMessage(c) {
  const other=c.Quant?'quant':c.Component?'variant':'file'
  const cause=c.MissingParts ? 'Missing '+c.MissingParts+' of '+c.TotalParts+' parts.' :
    'Some required files are missing or could not be checked.'
  return cause+' Choose another '+other+' or try again later.'
}

export async function model(params) {
  const page=await api(url('model',params))
  const a=page.Analysis, r=a.Revision, adding=page.Installed
  const tab=adding?'library':'search'
  title(r.Repo,tab)
  const files=new Map((a.Files||[]).map(f=>[f.Path,f]))
  const installed=new Set((adding?.Files||[]).map(f=>f.Path))
  const choices=a.Choices||[]
  const selected=new Set(), explicit=new Set()
  const checkboxes=[]
  const extras=new Map()
  const summaryPanel=h('aside','panel summary')
  const editor=h('div')
  const groups=h('section','pickers')
  const hasComponents=choices.some(c=>c.Component)
  const list=h('div','panel options')
  const reviewButton=button(['Review download',icon('arrow')],async()=>{
    const plan=await api('plan',{ID:page.ID,Choices:[...selected],Files:[...explicit]})
    review(plan,r,editor,tab)
  },'button primary full')
  function update() {
    const paths=new Set(explicit)
    for(const c of choices) if(selected.has(c.ID)) for(const p of c.Paths) paths.add(p)
    const newPaths=[...paths].filter(p=>!installed.has(p))
    const total=newPaths.reduce((sum,p)=>sum+(files.get(p)?.Size||0),0)
    for (const [input,p] of checkboxes) {
      input.checked=paths.has(p)
      input.disabled=paths.has(p)&&!explicit.has(p)
    }
    reviewButton.disabled=paths.size===0
    summaryPanel.replaceChildren(row(icon('layers'),h('h2',null,'Your selection')),
      h('div','total',size(total)),muted(adding?'New files selected':'Selected size'),
      h('div','metrics',line('Selected files',paths.size),adding && line('Already installed',paths.size-newPaths.length),
        line('Revision',h('code',{title:r.SHA},r.SHA.slice(0,10)))),
      reviewButton,h('small',null,'Check files and free space before downloading.'))
  }
  function pickFile(f) {
    const input=h('input',{type:'checkbox'})
    input.onchange=()=>{if(input.checked) explicit.add(f.Path); else explicit.delete(f.Path);update()}
    checkboxes.push([input,f.Path])
    return h('label','check filepick',input,h('span','break',f.Path),installed.has(f.Path)&&pill('Installed','green'),h('span','size',size(f.Size)))
  }
  for(const c of choices) {
    const paths=c.Paths||[]
    const bytes=paths.reduce((n,p)=>n+(files.get(p)?.Size||0),0)
    const present=paths.filter(p=>installed.has(p)).length
    const unavailable=c.UnavailableReason
    const input=h('input',{type:'checkbox',disabled:!!unavailable})
    input.onchange=()=>{if(input.checked) selected.add(c.ID); else selected.delete(c.ID);update()}
    const name=c.Component?c.Component+' · '+c.Variant:c.Quant||c.ID
    const estimate=c.EstimateBytes>0
    const desc=unavailable ? choiceMessage(c) : c.Hint || (c.Component?count(paths.length,'file')+' including shared files':c.Family+' · '+count(paths.length,'file'))
    const status=unavailable?pill('Unavailable'):present>0?pill(present===paths.length?'Installed':present+' shared','green'):null
    if(unavailable) input.setAttribute('aria-label',name)
    list.append(h(unavailable?'div':'label','option'+(unavailable?' unavailable':''),
      input,
      h('div','break',row(h('strong',null,name),status),h('div','description',desc),
        unavailable ? technical(unavailable) :
          (c.Quant||c.Component) && h('div','filename',c.Component?paths.join(', '):c.ID)),
      h('div','optionSize',h('strong',null,unavailable?'—':size(bytes)),
        estimate && h('small',{title:c.EstimateLabel},'≈ '+size(c.EstimateBytes)+' RAM / VRAM'))))
    if(!unavailable) for (const f of c.OptionalExtras||[]) extras.set(f.Path,f)
  }
  if(adding) groups.append(h('div','message success',icon('check'),h('span',null,'Adding files to the installed revision. '+count(installed.size,'existing file')+' will be kept.')))
  if(choices.length) {
    groups.append(h('h2',null,hasComponents?'Choose components':choices.some(c=>c.Quant)?'Choose quantizations':'Choose model files'))
    if (hasComponents) groups.append(h('p',null,'Select components and variants. A partial pipeline may need other components to run.'))
    groups.append(list)
    if(choices.some(c=>c.EstimateBytes>0)) groups.append(h('small','footnote',icon('info'),'Estimated RAM or fully offloaded VRAM includes 10% over the weights. KV cache and runtime memory are extra.'))
  } else groups.append(h('p',null,'No automatic choices found. Pick individual files below.'))
  if (extras.size) groups.append(h('h2',null,'Optional extras'),h('div','panel options',[...extras.values()].map(pickFile)))
  const raw=h('details','panel card',h('summary',null,icon('folder'),'All files',pill(files.size),icon('right')))
  raw.ontoggle=()=>{
    if(!raw.open || raw.childElementCount>1) return
    const rows=[...files.values()].map(pickFile)
    const filter=h('input',{type:'search',class:'filter',placeholder:'Filter by filename','aria-label':'Filter files'})
    filter.oninput=()=>{for(const el of rows) el.hidden=!el.textContent.toLowerCase().includes(filter.value.toLowerCase())}
    raw.append(filter,h('div','raw',rows))
    update()
  }
  if(!choices.length) raw.open=true
  groups.append(raw,modelCard(page.ID))
  editor.append(link([icon('back'),adding?'Library':'Search models'],'/'+tab,'back'),
    h('div','between modelhead',row(badge(r.Repo.split('/')[0]),h('h1',null,r.Repo)),row(revisionPicker(page),page.InstalledFolder && deleteButton(page.InstalledFolder))),
    summary(page),h('div','split',groups,summaryPanel))
  update()
  main.replaceChildren(editor)
}

function review(plan,r,editor,tab) {
  title('Review download',tab)
  const writes=plan.Items.filter(it=>!it.Reused)
  const kept=plan.Items.filter(it=>it.Reused)
  const back=button('Edit selection',()=>{main.replaceChildren(editor);title(r.Repo,tab)},'back','back')
  const start=button('Start download',async()=>{
    await api('download',{ID:plan.ID})
    location.assign('/downloads')
  },'button primary full','downloads')
  start.disabled=!plan.Fits || !writes.length
  const files=h('div','pickers')
  for (const [label,items] of [['Files to download',writes],['Files to reuse',kept]]) {
    if (!items.length) continue
    files.append(row(h('h2',null,label),pill(items.length)),h('div','panel options',items.map(fileRow)))
  }
  const ready=plan.Fits && writes.length>0
  const msg=!plan.Fits ? 'Not enough space. Select fewer files or free up storage.' :
    !writes.length?'All selected files are already installed.':'Fits on your models drive'
  const sidebar=h('aside','panel summary',row(icon('drive'),h('h2',null,'Storage check')),
    h('div','total',size(plan.Remaining)),muted(plan.Remaining.toLocaleString('en')+' bytes to download'),
    h('div','metrics',line('Free space',size(plan.Available)),line('Reserved for jobs',size(plan.Reserved)),
      line('Safety margin',size(plan.Margin))),
    h('div','message '+(plan.Fits?'success':'error'),icon(plan.Fits?'check':'info'),msg),
    ready ? start : button('Change selection',()=>back.click(),'button full'),
    h('small',null,'This preview has written no files.'))
  main.replaceChildren(back,heading('Review download',r.Repo+' · '+r.Ref),
    h('div','sub commit','Commit',h('code',null,r.SHA)),h('div','split',files,sidebar))
  window.scrollTo(0,0)
}
