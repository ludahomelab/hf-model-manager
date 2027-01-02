import {scheduledTime,h,icon,main,api,button,row,muted,pill,link,title,heading,size,count,badge,technical,errorBox,empty} from './ui.js'

const time = stamp=>new Date(stamp).toLocaleString(undefined,{dateStyle:'medium',timeStyle:'short'})
const commit = sha=>h('code',{title:sha},sha.slice(0,10))
const metric = (label,value)=>h('div',null,muted(label),h('strong',null,value))
const interrupted = m=>['swapping','cleaning'].includes(m.State)
let reminder

export function showStorage(info) {
  document.querySelector('#storage').replaceChildren(icon('drive'),size(info.Mount.Available)+' free')
  alerts(info.Dashboard)
}

export function alerts(d) {
  clearTimeout(reminder)
  const box=document.querySelector('#alerts')
  box.replaceChildren()
  const tab=document.querySelector('nav a[href="/updates"]')
  tab.querySelector('.pill')?.remove()
  const total=d.Available+d.StagedCount
  if (total) tab.append(pill(total,'blue'))
  if (d.Deleting?.length) {
    box.append(link('Deletion incomplete. Keep clients closed and review Library — '+d.Deleting.join(', '),'/library','alert error'))
  }
  if (d.Attention?.length) {
    box.append(link('Maintenance in progress. Keep these models closed and review Updates — '+d.Attention.join(', '),'/updates','alert error'))
  }
  if (!d.StagedCount) return
  function remind() {
    const wait=Date.parse(d.ReminderAt)-Date.now()
    if (wait>0) reminder=setTimeout(remind,Math.min(wait,2147483647))
    else box.append(link('Staged updates are waiting · '+size(d.StagedBytes)+' on disk. Review, swap or discard them.','/updates','alert notice'))
  }
  remind()
}

function diff(changes) {
  return h('div','diff',changes.map(c=>h('div','change',
    pill(c.Kind,c.Kind==='New'?'green':c.Kind==='Removed'?'amber':'blue'),
    h('span','break',c.Path),
    h('span','size',c.Kind==='Changed'?size(c.Before)+' → '+size(c.After):size(c.Kind==='Removed'?c.Before:c.After)))))
}

async function review(models,action,label) {
  const ticket=await api('update',{Action:action,IDs:models.map(m=>m.JobID)})
  const checked=h('input',{type:'checkbox'})
  const confirm=button(label,async()=>{
    checked.disabled=true
    cancel.disabled=true
    confirm.textContent='Working…'
    dialog.querySelector('.check').replaceChildren('Keep the affected models closed while maintenance finishes.')
    dialog.oncancel=e=>e.preventDefault()
    try {
      const results=await api('swap',{Token:ticket.Token,ClientsClosed:true})
      dialog.close()
      showStorage(await api('state'))
      await updates(results)
    } catch(e) {
      dialog.close()
      main.replaceChildren(errorBox(e),link('Reload Updates','/updates'))
    }
  },'button primary')
  const cancel=button('Cancel',()=>dialog.close())
  confirm.disabled=true
  checked.onchange=()=>{confirm.disabled=!checked.checked}
  const dialog=h('dialog',{'aria-labelledby':'swapTitle'},
    h('h2',{id:'swapTitle'},label),
    h('div','notice','Unload or close the affected models in LM Studio, MLX and llama.cpp-style runtimes on every machine first. Stop automatic reloads and keep the models closed until maintenance finishes.'),
    h('div','affected',ticket.Models.map(m=>h('section',null,h('h3',null,m.Folder),
      m.Repair?row(pill(m.Adopt?'Repair and adopt':'Repair','amber'),commit(m.Revision.SHA)):row(commit(m.Revision.SHA),'→',commit(m.Candidate.SHA)),
      m.Candidate.Changes?.length?diff(m.Candidate.Changes):null,muted('Library manifest · .hfmm.json')))),
    h('label','check',checked,'I confirm all clients have unloaded these models on every machine.'),
    h('div','controls',cancel,confirm))
  dialog.onclose=()=>dialog.remove()
  document.body.append(dialog)
  dialog.showModal()
}

async function discard(models) {
  if (!confirm('Discard staged files for '+models.map(m=>m.Folder).join(', ')+'? Installed files will stay in place.')) return
  await api('update',{Action:'discard',IDs:models.map(m=>m.JobID)})
  showStorage(await api('state'))
  await updates()
}

function modelRow(m) {
  const c=m.Candidate, r=m.Revision, staged=m.State==='staged'
  const trouble=interrupted(m)
  const available=c && !c.Problem && !m.State
  const status=trouble?pill(m.State==='cleaning'?'Cleanup required':'Swap interrupted','error'):
    staged?pill('Ready to swap','green'):m.State?pill('See Downloads','blue'):
    r.RefKind==='local'?pill('Local'):m.Fixed?pill('Fixed revision'):m.Pinned?pill('Pinned'):c?.Problem?pill('Needs review','amber'):
    available?pill('Update available','blue'):m.Ignored?pill('Ignoring '+m.Ignored.slice(0,10)):pill('Tracking '+r.Ref)
  const controls=h('div','controls')
  function action(label,verb,style='') {
    controls.append(button(label,async()=>{
      await api('update',{Action:verb,Folder:m.Folder,Installed:r.SHA,SHA:c?.SHA,Candidate:c?.ID})
      if (verb==='stage') location.assign('/downloads')
      else await updates()
    },'button small '+style))
  }
  function swap(label,verb,style='primary') {
    controls.append(button(label,()=>review([m],verb,label),'button small '+style))
  }
  if (trouble) {
    if (m.State==='cleaning') swap('Finish cleanup','cleanup')
    else {
      if (!m.Reversing) swap('Resume swap','resume')
      swap(m.Reversing?'Continue rollback':'Roll back','rollback','danger')
    }
  } else if (staged) {
    swap(m.Repair?'Swap repair':'Swap staged','swap')
    controls.append(button('Discard staged',()=>discard([m]),'button small danger'))
  } else if (m.State) controls.append(link('View download','/downloads','button small'))
  else if (!m.Fixed) {
    if (available) action('Stage update','stage','primary')
    if (c?.SHA) action('Ignore this commit','ignore')
    if (m.Ignored||m.Pinned) action('Track '+r.Ref,'track')
    if (!m.Pinned) action('Pin installed commit','pin')
  }
  const card=h('article','panel update'+(trouble?' inconsistent':''),
    h('div','between',row(badge(r.Repo.split('/')[0]),h('div','break',h('h3',null,r.Repo),
      h('div','sub',icon('branch'),r.Ref,commit(r.SHA),m.Repair?pill(m.Adopt?'Repair and adopt':'Repair','amber'):c?.SHA&&['→',commit(c.SHA)]))),status))
  if (trouble) card.append(h('div','message error',icon('info'),'Keep this model closed on every machine. Resolve maintenance before using it.'))
  if (c?.Problem) card.append(h('div','notice',c.Problem,technical(c.Detail)))
  if (c&&!c.Problem) {
    card.append(h('div','totals',
      metric(m.State?'Update size':'To download',size(c.Bytes)),
      metric('After swap',(c.Delta<0?'−':c.Delta>0?'+':'')+size(Math.abs(c.Delta))),
      metric('Peak extra space',size(c.Bytes))))
    if (c.Changes?.length) card.append(diff(c.Changes))
    else card.append(h('p',null,'Only the recorded revision changes. No model files need downloading.'))
    if (c.Outside?.length) card.append(h('details','outside',
      h('summary',null,icon('right'),count(c.Outside.length,'change')+' outside your selection · excluded'),diff(c.Outside)))
  }
  if (staged) card.append(h('small',null,'Staged '+time(m.StagedAt)+(m.Repair?' · Keep this model closed until the repair finishes.':' · Installed files remain in use until you swap.')))
  if (controls.childElementCount) card.append(controls)
  return card
}

export function schedule(s,done=()=>updates([], 'Schedule saved.')) {
  const on=h('input',{type:'checkbox',checked:s.Enabled})
  const days=h('input',{type:'number',value:s.Days,min:1,max:365,required:true})
  const at=h('input',{type:'time',value:s.At,required:true})
  const remind=h('input',{type:'number',value:s.ReminderDays,min:1,max:365,required:true})
  function units(field) {
    const label=h('span')
    field.oninput=()=>{label.textContent=field.valueAsNumber===1?'day':'days'}
    field.oninput()
    return label
  }
  const form=h('div','schedule',h('label','check',on,'Automatic checks'),
    h('label','row','Every',days,units(days)),h('label','row','At',at,s.Zone),
    h('label','row','Remind after',remind,units(remind),'staged'),
    button('Save',async()=>{
      for (const field of [days,at,remind]) if (!field.reportValidity()) return
      await api('schedule',{Enabled:on.checked,Days:days.valueAsNumber,At:at.value,ReminderDays:remind.valueAsNumber})
      await done()
    },'button small primary'))
  return h('details','panel timing',h('summary',null,icon('right'),'Schedule',
    muted(s.Enabled?'Every '+count(s.Days,'day')+' at '+s.At+' '+s.Zone:'Off'),
    muted('Remind after '+count(s.ReminderDays,'day'))), form)
}

export async function updates(results=[],notice='') {
  title('Updates','updates')
  const data=await api('updates')
  const {Status:s,Dashboard:d}=data
  alerts(d)
  const models=data.Models||[]
  const staged=models.filter(m=>m.State==='staged')
  const ready=models.filter(m=>m.Candidate&&!m.Candidate.Problem&&!m.State)
  const checking=button(data.Checking?'Refresh status':'Check now',async()=>{
    if (!data.Checking) {
      const label=checking.lastChild
      label.textContent='Checking…'
      try {await api('check',{})}
      finally {label.textContent='Check now'}
    }
    await updates()
  },'button primary','updates')
  const summary=h('div','panel stats updateStats',
    metric('Available',ready.length),metric('Staged',size(d.StagedBytes)),
    h('div','controls',staged.length?[
      button('Swap all staged',()=>review(staged,'swap','Swap all staged'),'button small primary'),
      button('Discard all staged',()=>discard(staged),'button small danger')
    ]:muted(d.Attention?.length?'Resolve maintenance below before using these models.':'Stage changes first. Swaps always need your approval.')))
  const last=Date.parse(s.Last)>0?'Last checked '+time(s.Last):'No checks yet'
  const upcoming=s.Enabled?' · Next check '+scheduledTime(s.Next,s.Zone):''
  main.replaceChildren(h('div','between pagehead',heading('Updates',last+upcoming),checking),summary,schedule(s))
  if (notice) main.append(h('div','message success',notice))
  if (s.Problem && Date.parse(s.Cooldown)>Date.now()) main.append(h('div','notice',s.Problem+' Try again after '+time(s.Cooldown)+'.'))
  for (const res of results) {
    main.append(h('div','message '+(res.Problem?'error':'success'),h('div','break',h('strong',null,res.Folder),' · ',res.Problem||'Maintenance finished.',res.Detail&&technical(res.Detail))))
    if (res.DelayedSpace) main.append(h('div','notice','Free space has not risen by the expected amount. An SMB client may still have old files open. Close the model on every machine. Only measured free space is available.'))
  }
  if(!models.length) main.append(empty('updates','No installed models','Install a model from Search to track its branch.'))
  for (const [label,items] of [['Maintenance required',models.filter(interrupted)],['Staged updates',staged],['Available updates',ready],
    ['Other models',models.filter(m=>!interrupted(m)&&!staged.includes(m)&&!ready.includes(m))]]) {
    if (items.length) main.append(h('div','sectionTitle',row(h('h2',null,label),pill(items.length))),...items.map(modelRow))
  }
}
