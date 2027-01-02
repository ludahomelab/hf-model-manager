import {scheduledTime,h,icon,main,api,button,row,muted,pill,line,link,title,heading,size,count,badge,empty,errorBox,technical} from './ui.js'

const date=stamp=>new Date(stamp).toLocaleString(undefined,{dateStyle:'medium',timeStyle:'short'})
const back=()=>link([icon('back'),'Recovery'],'/recovery','back')
const cap=(label,value)=>h('div',null,muted(label),h('strong',null,value))
const notice=text=>h('div','message success',icon('check'),text)
const running=s=>s.State==='Running'||s.State==='Paused'
let stream

export function timing(settings,zone,done=()=>recovery('Verification schedule saved.')){
  const enabled=h('input',{type:'checkbox',checked:settings.Enabled})
  const number=(max,value)=>h('input',{type:'number',min:1,max,value,required:true})
  const days=number(365,settings.Days)
  const at=h('input',{type:'time',value:settings.At,required:true})
  const rate=number(128,settings.MiB)
  const save=button('Save schedule',async()=>{
    for(const field of [days,at,rate]) if(!field.reportValidity())return
    await api('verify',{Action:'schedule',Config:{Enabled:enabled.checked,Days:days.valueAsNumber,At:at.value,MiB:rate.valueAsNumber}})
    await done()
  },'button small primary')
  return h('details','panel timing',h('summary',null,icon('right'),'Verification schedule',
    muted(settings.Enabled?'Every '+count(settings.Days,'day')+' at '+settings.At+' '+zone:'Off'),
    muted('Read limit · '+settings.MiB+' MiB/s')),
    h('div','schedule',h('label','check',enabled,'Automatic verification'),
      h('label','row','Interval',days,'days'),h('label','row','At',at,zone),
      h('label','row','Read limit',rate,'MiB/s'),save),
    h('p','scheduleHint','One file at a time. Lower the read limit if other machines are loading models. Busy models are skipped.'))
}
function watch(s,element){
  const draw=status=>{
    const text=[status.State,status.Folder,size(status.Bytes)+' read',count(status.Checked,'model')+' checked']
    if(status.Skipped) text.push(status.Skipped+' busy')
    element.textContent=text.filter(Boolean).join(' · ')
  }
  draw(s)
  if(!running(s))return
  const source=new EventSource('/ui/verification')
  stream=source
  source.onmessage=ev=>{
    if(stream!==source)return
    const status=JSON.parse(ev.data)
    draw(status)
    if(status.State!==s.State){
      source.close()
      recovery().catch(e=>main.prepend(errorBox(e)))
    }
  }
  source.onerror=()=>{
    source.close()
    if(stream===source)element.textContent='Live status disconnected. Reload to check progress.'
  }
}
window.addEventListener('pagehide',()=>stream?.close())

export async function recovery(message=''){
  stream?.close()
  stream=null
  title('Recovery','recovery')
  const data=await api('recovery')
  const {Status:s}=data
  const results=new Map(data.Results?.map(r=>[r.Folder,r]))
  const folders=data.Folders||[]
  const damage=(data.Results||[]).filter(r=>r.Problem||r.Bad?.length)
  const active=running(s)
  const actions=h('div','controls')
  function control(label,Action,Folder='',primary=false){
    return button(label,async()=>{
      stream?.close()
      await api('verify',{Action,Folder})
      await recovery()
    },'button '+(primary?'primary':''))
  }
  if(active) actions.append(s.State==='Paused'?control('Resume','resume','',true):control('Pause','pause'),control('Cancel','cancel'))
  else if(folders.length) actions.append(control('Verify now','start','',true))
  const status=h('div',{class:'sub break',role:'status'})
  const next=s.Settings.Enabled?'Next verification '+scheduledTime(s.Settings.Next,s.Zone):'Automatic verification is off.'
  main.replaceChildren(
    h('div','between pagehead',heading('Recovery','Check installed files and restore damaged models.'),
      link([icon('bell'),'Notifications'],'/notifications')),
    h('section','panel recoveryHead',
      h('div','between',h('div',null,h('h2',null,'Library verification'),h('p',null,next)),actions),
      h('div','health',
        cap('Installed',folders.length),cap('Verified OK',results.size-damage.length),
        cap('Need attention',damage.length),cap('Not checked',folders.length-results.size)),status),
    timing(s.Settings,s.Zone))
  if(message)main.append(notice(message))
  if(s.Problem)main.append(h('div','notice',s.Problem))
  for(const folder of data.UnavailableLocal||[])main.append(h("section","panel recoveryCard",h("h3",null,"Local model unavailable · "+folder),muted("The previous storage is missing. Local models cannot be restored from the Hub. Recover your backup and import under a new name.")))
  if(data.Pending)main.append(h('section','panel recoveryCard between',h('div',null,h('h2',null,'Restore library'),
    h('p',null,count(data.Pending,'model')+' remaining from the previous pool. Review saved commits and picks.')),
    link('Preview restore','/restore','button primary')))
  if(data.Skipped?.length){
    main.append(h('div','sectionTitle',row(h('h2',null,'Skipped during adoption'),pill(data.Skipped.length,'amber'))))
    for(const item of data.Skipped){
      const pending=data.Repairs?.includes(item.Folder)
      main.append(h('article','panel recoveryCard',h('div','between',
        h('div','break',h('h3',null,item.Folder),technical(item.Reason)),
        pending?link('Review repair','/updates'):item.Repairable&&!active?control('Repair / adopt','adopt',item.Folder):null),
        h('small',null,item.Repairable?'Some files could not be verified. Repair checks each file and downloads only damaged or missing ones.':'Check the manifest and library ID before trying to recover this folder.')))
    }
  }
  if(folders.length)main.append(h('div','sectionTitle',h('h2',null,'Verification results')))
  for(const folder of folders){
    const r=results.get(folder)
    const pending=data.Repairs?.includes(folder)
    const bad=r?.Bad||[]
    const label=pending?pill('Repair queued','blue'):!r?pill('Not checked'):r.Problem?pill('Check failed','error'):bad.length?pill(count(bad.length,'issue'),'amber'):pill('OK','green')
    const card=h('article','panel recoveryCard',h('div','between',row(badge(folder.split('/')[0]),
      h('div','break',h('h3',null,folder),r&&h('div','sub',h('code',null,r.SHA.slice(0,10)),date(r.Checked)))),label))
    if(r?.Problem)card.append(h('p',null,r.Problem))
    if(bad.length)card.append(h('div','faults',bad.map(d=>h('div','between',h('span','break',d.Path),pill(d.Kind,'error')))))
    if(pending)card.append(link('Review repair in Updates','/updates','textlink'))
    else if(!r?.Problem&&bad.length)card.append(h('div','between repairActions',muted('Keep the model closed. Swapping requires your confirmation.'),
      !bad.some(d=>d.Kind==='Missing')&&button('Accept as local',async()=>{
        if(!confirm('Close all clients before continuing. Accept current files as the new baseline and stop updates for '+folder+'?'))return
        await api('models/local',{Folder:folder,ID:r.ID,Confirm:true,ClientsClosed:true})
        location.assign('/library')
      }),!data.Local?.includes(folder)&&button('Restore original',async()=>{
        await api('repair',{Folder:folder,ID:r.ID})
        location.assign('/downloads')
      },'button small primary')))
    main.append(card)
  }
  if(!folders.length&&!data.Pending&&!data.UnavailableLocal?.length&&!data.Skipped?.length)main.append(empty('recovery','Nothing to verify','Install a model from Search first.'))
  watch(s,status)
}

export async function restore(){
  title('Restore library','recovery')
  main.replaceChildren(back(),heading('Restore library','Checking recorded commits with Hugging Face…'))
  const p=await api('restore')
  const entries=p.Entries||[]
  main.replaceChildren(back(),heading('Restore library','Restore the exact saved commits and picks. The current branch head will never be used.'))
  if(!entries.length){main.append(empty('check','No models left to restore','All recorded models belong to this library.'));return}
  const bytes=h('strong')
  const fit=h('div',{role:'status'})
  const total=h('span')
  const picks=[]
  const submit=button('Queue restore',async()=>{
    const Folders=picks.filter(x=>x.input.checked).map(x=>x.entry.Folder)
    const result=await api('restore',{Token:p.Token,Folders})
    if(!result.Failed?.length){location.assign('/downloads');return}
    main.replaceChildren(heading('Restore library',count(result.Queued,'model')+' queued.'),
      h('div','notice','Check space and file conflicts, then preview these models again. '+result.Failed.join(', ')),
      h('div','actions',link('Preview again','/restore'),link('Downloads','/downloads')))
  },'button primary')
  function update(){
    const selected=picks.filter(x=>x.input.checked)
    const n=selected.reduce((sum,x)=>sum+x.entry.Bytes,0)
    const enough=n+p.Margin+p.Reserved<=p.Available
    total.textContent=selected.length+' of '+entries.length+' selected'
    bytes.textContent=size(n)
    fit.replaceChildren(pill(!selected.length?'Choose a model':enough?'Fits on this pool':'Select fewer models or free space',enough?'green':'error'))
    submit.disabled=!selected.length||!enough
  }
  main.append(h('div','panel recoveryCard',
    h('div','health',h('div',null,muted('To download'),bytes),cap('Pool free',size(p.Available)),cap('Reserved',size(p.Reserved)),cap('Margin',size(p.Margin))),
    h('div','between',row(total,fit),submit)))
  for(const entry of entries){
    const r=entry.Revision
    const input=h('input',{type:'checkbox',checked:!entry.Problem,disabled:!!entry.Problem,onchange:update})
    picks.push({entry,input})
    main.append(h('article','panel recoveryCard',
      h('label','check',input,h('div','break',h('h3',null,entry.Folder),h('div','sub',icon('branch'),r.Ref,h('code',null,r.SHA))),h('strong','restoreSize',size(entry.Files.reduce((s,f)=>s+f.Size,0)))),
      entry.Problem&&h('div','notice',entry.Problem),
      h('details','outside',h('summary',null,icon('right'),count(entry.Files.length,'file')+' · Saved picks'),
        entry.ChoiceIDs?.length?h('p','break','Selected variants · '+entry.ChoiceIDs.join(', ')):null,entry.Explicit?.length?h('p','break','Individual picks · '+entry.Explicit.join(', ')):null,
        entry.Files.map((f,i)=>line(f.Path,(entry.Items?.[i]?.Reused?'Reuse · ':'')+size(f.Size))))))
  }
  update()
}

export async function notifications(message=''){
  title('Notifications','recovery')
  const d=await api('notifications')
  function option(label,checked){
    const input=h('input',{type:'checkbox',checked})
    return {input,label:h('label','check',input,label)}
  }
  function field(label,placeholder,secret=false){
    const input=h('input',{type:secret?'password':'text',autocomplete:'off',spellcheck:'false',placeholder})
    return {input,label:h('label','notifyField',label,input)}
  }
  function httpWarning(option,field,saved,text){
    const warning=h('div',{class:'notice',role:'alert'},text)
    function update(){
      const value=field.input.value.trim()
      const http=value?value.toLowerCase().startsWith('http://'):saved
      warning.hidden=!option.input.checked||!http
    }
    option.input.addEventListener('change',update)
    field.input.addEventListener('input',update)
    update()
    return warning
  }
  const ntfy=option('Send to ntfy',d.Ntfy)
  const webhook=option('Send a JSON webhook',d.Webhook)
  const server=field('Server URL',d.Ntfy?'Saved server':'https://ntfy.sh')
  const topic=field('Topic',d.Ntfy?'Saved topic':'Your private topic')
  const token=field('Access token (optional)',d.HasToken?'Token saved':'Bearer token',true)
  const clear=option('Remove saved token',false)
  const url=field('Webhook URL',d.Webhook?'Webhook saved':'https://example.org/events',true)
  const save=button('Save notifications',async()=>{
    await api('notifications',{Action:'save',ClearToken:clear.input.checked,Settings:{
      Ntfy:ntfy.input.checked,Server:server.input.value.trim(),Topic:topic.input.value.trim(),Token:token.input.value.trim(),
      Webhook:webhook.input.checked,URL:url.input.value.trim()}})
    await notifications('Notification settings saved.')
  },'button primary')
  const test=button('Send test',async()=>{
    await api('notifications',{Action:'test'})
    await notifications('Test delivered to all saved destinations.')
  })
  test.disabled=!d.Webhook&&!d.Ntfy
  // A test uses the saved scheme, which may differ from the edited URL.
  for(const field of [ntfy,webhook,server,topic,token,clear,url]){
    field.input.addEventListener('input',()=>{test.disabled=true})
  }
  main.replaceChildren(back(),heading('Notifications','Get alerts for updates, downloads, verification failures, staged reminders, interrupted swaps and missing storage.'),
    h('p',null,'Public destinations require HTTPS. HTTP is available for private and link-local IP addresses and names ending in .local, .lan or .home.arpa.'),
    h('div','notificationGrid',
      h('section','panel recoveryCard',ntfy.label,server.label,
        httpWarning(ntfy,server,d.NtfyHTTP,'HTTP sends your ntfy access token unencrypted over the LAN. Use HTTPS to protect it.'),
        topic.label,token.label,d.HasToken&&clear.label,
        h('small',null,'When changing destinations, enter both server and topic. Re-enter the token if required.')),
      h('section','panel recoveryCard',webhook.label,url.label,
        httpWarning(webhook,url,d.WebhookHTTP,'HTTP sends the webhook path and message unencrypted over the LAN. Use HTTPS to protect them.'),
        h('small',null,'Choose a URL that accepts JSON by POST. Redirects are blocked. The ntfy token is never sent here.'),
        h('div','inset',line('Dropped since startup',d.Dropped),h('small',null,'Delivery retries run in the background. Downloads continue if an endpoint is down.')))),
    h('p',null,'Saved values stay hidden. Leave fields blank to keep them. Disabling a destination removes its settings.'),
    h('div','actions',save,test),h('p',null,'Send test uses saved settings. Save changes first.'))
  if(message)main.append(notice(message))
}
