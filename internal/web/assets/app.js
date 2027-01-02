import {imports} from './imports.js'
import {deleteButton} from './delete.js'
import {h,icon,main,api,button,row,muted,pill,line,link,title,heading,size,compact,count,badge,url,empty,errorBox,fileRow,setMount,technical} from './ui.js'
import {updates,showStorage} from './updates.js'
import {recovery,restore,notifications} from './recovery.js'
import {settings,login} from './settings.js'
import {model} from './model.js'

const page = location.pathname.slice(1) || 'search'
const params = new URLSearchParams(location.search)
const storage = document.querySelector('#storage')
const nav = document.querySelector('nav')
for (const [path,label] of [['search','Search'],['downloads','Downloads'],['library','Library'],['updates','Updates'],['recovery','Recovery'],['settings','Settings']]) {
  nav.append(h('a',{href:'/'+path},icon(path),label))
}

function setup(info) {
  const adopt = info.Action==='adopt'
  const replace=info.Action==='replace'
  const label = replace?'Initialize replacement library':adopt ? 'Adopt existing library' : 'Initialize library'
  title(label)
  nav.hidden=true
  storage.replaceChildren(pill('Setup required','amber'))
  const m = info.Mount
  const verify = h('input',{type:'checkbox'})
  const checked = h('input',{type:'checkbox'})
  const submit = button(label,async () => {
    const report = await api('confirm',{Action:info.Action,Confirmation:info.Confirmation,Verify:verify.checked})
    if (replace) {location.replace('/restore');return}
    if (!adopt) {location.replace('/search');return}
    main.replaceChildren(h('section','panel setup',
      h('span','emblem success',icon('check')),
      heading('Library adopted',count(report.Models,'model')+' imported · '+count(report.FilesChecked,'file')+' checked · '+report.HashesChecked+' hashes checked'),
      report.Skipped?.length ? h('div','skipped',h('h2',null,'Skipped models'),
        h('p',null,'These models need repair or a new download. Their files were left untouched.'),
        report.Skipped.map(s=>h('div','notice',h('strong',null,s.Folder),h('div',null,s.Reason)))) : null,
      row(link('Open library','/library','button primary'),report.Skipped?.length?link('Repair or adopt skipped models','/recovery','button'):null)))
    storage.replaceChildren(pill('Connected','green'))
    window.scrollTo(0,0)
  },'button primary','check')
  submit.disabled=true
  checked.onchange=()=>{submit.disabled=!checked.checked}
  main.replaceChildren(h('section','panel setup',
    h('span','emblem',icon('drive')),
    heading(label,replace?'The paired library is missing. Only continue if you replaced the failed pool with this empty mount. This creates a new library ID and retires the old download jobs. Your recorded models and picks stay in the catalog.':adopt ? 'A library marker was found. Confirm the ID to rebuild the catalog from the models on this drive.' :
      'Check the storage below. Initialization writes a small marker to identify this library on future starts.'),
    h('div','inset',line('Models mount',m.Path),line('Source',m.Source),line('Device',m.Device),
      line('Mount ID',m.ID),line('File system',m.Filesystem),line('Root',m.Root),
      line('Free space',size(m.Available)+' of '+size(m.Capacity)),
      (adopt||replace) && line(replace?'Previous library ID':'Library ID',h('code',null,info.LibraryID))),
    adopt && h('label','check',verify,'Also verify file hashes. This reads every model file.'),
    h('label','check',checked,replace?'I confirm the old pool is lost and this is the empty replacement.':adopt?'I confirm this is my existing library.':'I confirm this is the correct models drive.'),
    h('div','actions',submit)))
}

function storageError(e) {
  storage.replaceChildren(pill('Offline','amber'))
  main.replaceChildren(h('section','panel setup',h('span','emblem',icon('drive')),
    heading('Check your storage',e.message),
    h('div','actions',button('Retry storage',async()=>{await api('connect',{});location.reload()},'button primary'),link('Notifications','/notifications'))))
}

function search() {
  title('Search','search')
  const query=params.get('q')||''
  const format=params.get('format')||'all'
  const input=h('input',{name:'q',type:'search',value:query,placeholder:matchMedia('(max-width: 740px)').matches?'Name or owner/model':'Search models or enter owner/model',maxlength:512,'aria-label':'Search models'})
  const filters = h('div',{class:'segments',role:'group','aria-label':'Filter by format'})
  for (const name of ['All','GGUF','MLX','safetensors']) {
    const value=name.toLowerCase()
    const radio=h('input',{type:'radio',name:'format',value,checked:value===format})
    filters.append(h('label',null,radio,h('span',null,name)))
  }
  const form=h('form',{class:'searchbar panel',action:'/search'},
    h('label','searchinput',icon('search'),input),filters,
    h('button',{class:'button primary',type:'submit'},'Search',icon('arrow')))
  const results=h('div','results')
  const countLabel=muted('')
  const status=h('div',{class:'load',role:'status'})
  const table=h('div','panel resultsTable',h('div','result tablehead',
    h('span',null,'Model'),h('span',null,'Format'),h('span',null,'Downloads'),h('span',null,'Likes')))
  const direct=/^[\w][\w.-]*\/[\w][\w.-]*$/.test(query)
  main.replaceChildren(heading('Search models','Find models on Hugging Face and choose the files to keep locally.'),form,
    direct && link('Open '+query+' directly →',url('/model',{repo:query}),'textlink direct') || '',
    h('div','between sectionTitle',h('h2',null,query?'Results for “'+query+'”':'Browse models'),countLabel),
    results,status)
  let total=0
  async function load(cursor='') {
    status.textContent='Searching Hugging Face…'
    try {
      const res=await api(url('search',{q:query,format,cursor}))
      for (const m of res.Models||[]) {
        const [owner,name]=m.ID.split('/')
        const tags=new Set((m.Tags||[]).map(t=>t.toLowerCase()))
        const formats=['GGUF','MLX','safetensors'].filter(x=>tags.has(x.toLowerCase()))
        table.append(h('a',{class:'result',href:url('/model',{repo:m.ID})},
          h('div','identity',badge(owner),h('div','break',h('strong',null,name||owner),muted(owner))),
          h('div','formats',formats.length ? formats.map(f=>pill(f,f.toLowerCase())) : muted('—')),
          h('span',{class:'stat',title:m.Downloads+' downloads'},icon('downloads'),compact(m.Downloads)),
          h('span',{class:'stat',title:m.Likes+' likes'},icon('heart'),compact(m.Likes)),icon('right')))
        total++
      }
      results.replaceChildren(total?table:empty('search','No matches','Check the spelling or try another format.'))
      countLabel.textContent=count(total,'model')+' shown'
      status.replaceChildren(...(res.Next ? [button('Show more models',()=>load(res.Next))] : []))
    } catch(e) {status.replaceChildren(errorBox(e),button('Try again',()=>load(cursor)))}
  }
  return load()
}

function library(data,attention) {
  title('Library','library')
  const models=data.Models||[]
  const m=data.Mount
  const total=files=>files.reduce((s,f)=>s+f.Size,0)
  const bytes=models.reduce((s,v)=>s+total(v.Files),0)
  main.replaceChildren(h('div','between pagehead',heading('Library','Models installed on your local storage.'),
    row(link('Scan imports','/imports?scan=1','button'),link([icon('recovery'),'Verify or restore'],'/recovery'),link([icon('plus'),'Find models'],'/search','button primary'))),
    h('div','panel stats',
      h('div',null,muted('Installed models'),h('strong',null,models.length)),
      h('div',null,muted('Library size'),h('strong',null,size(bytes))),
      h('div','pool',h('div','between',muted('Models pool'),h('b',null,size(m.Available)+' free')),
        h('progress',{max:m.Capacity,value:m.Capacity-m.Available,'aria-label':'Used storage'}),
        muted(size(m.Capacity-m.Available)+' used of '+size(m.Capacity)))),
    h('div','sectionTitle',h('h2',null,'Installed models')))
  if (!models.length) {main.append(empty('library','Your library is empty','Search for a model to start your first download.'));return}
  for (const v of models) {
    const r=v.Revision
    const files=h('details','files',h('summary',null,icon('right'),'View '+count(v.Files.length,'file')))
    files.ontoggle=()=>{if(files.open && files.childElementCount===1) files.append(r.RefKind==='local'?muted('Local verification baseline'):h('div','sub commit','Commit',h('code',null,r.SHA)),...v.Files.map(fileRow))}
    const deleting=data.Deleting?.includes(v.Folder)
    const blocked=attention?.includes(v.Folder)
    main.append(h('article','panel libraryItem'+(blocked||deleting?' inconsistent':''),
      h('div','between',row(badge(r.Repo.split('/')[0]),h('div','break',
        h('h3',null,r.Repo),r.RefKind==='local'?pill('Local'):h('div','sub',icon('branch'),r.Ref,h('code',{title:r.SHA},r.SHA.slice(0,12))))),
        h('strong','amount',size(total(v.Files)))),
      h('div','sub path',icon('folder'),m.Path+'/'+v.Folder),
      deleting && h('div','message error','Deletion incomplete. Keep all clients closed until deletion finishes.'),
      blocked?link('Maintenance required · Keep this model closed','/updates','message error'):h('div','libraryActions',files,
        h('div','row',deleteButton(v.Folder,deleting),!deleting&&r.RefKind!=='local'&&link([icon('plus'),'Add files'],url('/model',{folder:v.Folder}),'button small')))))
  }
}

const states={
  staged:'Ready to swap',swapping:'Swap interrupted',cleaning:'Cleanup required',
  queued:'Queued',transferring:'Downloading',waiting_retry:'Retrying',paused:'Paused',waiting_storage:'Storage unavailable',
  waiting_space:'Waiting for space',failed:'Failed',publishing:'Publishing',recovery_required:'Publication interrupted',
  canceling:'Canceling',canceled:'Canceled',complete:'Complete'
}
function jobMessage(j) {
  // State takes priority. Once publication starts, cancel is never available.
  switch (j.State) {
    case 'recovery_required':
      return 'The files could not be installed. Check free space and file permissions, then choose Resume. This step cannot be canceled.'
    case 'canceling':
      return 'Some unfinished files could not be removed. Check the models drive and file permissions, then choose Retry cancellation.'
    case 'waiting_storage':
      return 'The library is unavailable. Reconnect the original models drive, reload this page and choose Resume.'
    case 'waiting_space':
      return 'There is not enough space. Free up space on the models drive, then choose Resume.'
    case 'waiting_retry': {
      const cause=j.ProblemCode==='rate_limit'?'Hugging Face is limiting requests.':'The connection to Hugging Face was interrupted.'
      return cause+' Wait for the automatic retry at '+new Date(j.RetryAt).toLocaleTimeString()+'.'
    }
  }
  switch (j.ProblemCode) {
    case 'range':
      return 'The server could not continue from the saved position. Cancel this download and start it again.'
    case 'verification':
      return 'The file did not match the selected revision. Cancel this download and try again later.'
    case 'conflict':
      return 'A file has changed or is in the way. Check the model folder for changes before choosing Resume.'
    case 'access':
      return 'Hugging Face denied access. Test the token in Settings and check the model’s access terms.'
    case 'missing':
      return 'Hugging Face could not find this file. Cancel this download and choose another revision.'
    case 'retry_expired':
      return 'Automatic retries have ended. Check your connection, then choose Resume.'
    default:
      return 'The download stopped. Check your connection and file permissions, then choose Resume.'
  }
}

async function downloads() {
  title('Downloads','downloads')
  const list=h('div','jobList')
  const samples=new Map()
  const meters=new Map()
  let previousLayout
  let stream
  main.replaceChildren(h('div','between pagehead',heading('Downloads','Track transfers and manage your queue.'),
    link([icon('search'),'Find models'],'/search')),list)
  function updateMeter(j) {
    const done=j.State==='complete'
    const now=performance.now()
    const prev=samples.get(j.ID)
    let speed=''
    if (j.State==='transferring') {
      if (!prev) samples.set(j.ID,{time:now,n:j.Received})
      else {
        speed=prev.speed||''
        if (now-prev.time>=500) {
          const delta=Math.max(0,j.Received-prev.n)
          speed=size(delta*1000/(now-prev.time))+'/s'
          samples.set(j.ID,{time:now,n:j.Received,speed})
        }
      }
    } else samples.delete(j.ID)
    const percent=done||j.State==='staged'?100:Math.min(100,Math.floor(100*j.Received/(j.Bytes||1)))
    const meter=meters.get(j.ID)
    meter.bar.value=percent
    meter.percent.textContent=percent+'%'
    meter.amount.textContent=size(j.Received)+' of '+size(j.Bytes)
    meter.speed.textContent=speed
  }
  function job(j) {
    const done=j.State==='complete'
    const meter={bar:h('progress',{max:100,'aria-label':j.Repo+' progress'}),
      percent:h('b'),amount:muted(''),speed:h('b','accent')}
    meters.set(j.ID,meter)
    updateMeter(j)
    const controls=h('div','controls')
    function action(verb,label) {
      controls.append(button(label,async()=>{
        if (verb==='cancel' && !confirm('Cancel this download and remove its unfinished files? Installed files will stay in place.')) return
        stream?.close()
        try { watch(await api('control',{ID:j.ID,Action:verb})) }
        catch(e) {watch(await api('jobs'));list.prepend(errorBox(e))}
      },'button small '+(verb==='cancel'?'danger':''),verb))
    }
    const staged=['staged','swapping','cleaning'].includes(j.State)
    if (staged) controls.append(link('Review in Updates','/updates','button small'))
    if (['queued','transferring','waiting_retry'].includes(j.State)) action('pause','Pause')
    if (!staged && !j.Running && !['complete','canceled','canceling'].includes(j.State)) action('resume','Resume')
    if (!staged && !['complete','canceled','publishing','recovery_required','canceling'].includes(j.State)) action('cancel','Cancel')
    if (j.State==='canceling' && !j.Running) action('cancel','Retry cancellation')
    if (done) controls.append(link('Open library','/library','textlink'))
    const tone=done||j.State==='staged'?'green':staged?'error':j.State==='transferring'?'blue':j.Problem?'amber':''
    return h('article','panel job',
      h('div','between',row(badge(j.Repo.split('/')[0]),h('div','break',h('h3',null,j.Repo),
        h('div','sub',icon('branch'),j.Ref+' · '+count(j.Files,'file')))),pill(states[j.State],tone)),
      meter.bar,
      h('div','between',row(meter.percent,meter.amount,meter.speed),controls),
      j.State==='publishing' && h('p',null,'Publishing verified files. This step cannot be canceled.'),
      j.Problem && h('div','notice',jobMessage(j),technical(j.Problem)))
  }
  function draw(data) {
    const jobs=data.Jobs||[]
    jobs.sort((a,b)=>Number(b.Running)-Number(a.Running)||b.CreatedAt.localeCompare(a.CreatedAt)||a.ID.localeCompare(b.ID))
    // Keep control buttons and keyboard focus intact during progress events.
    const layout=JSON.stringify(jobs.map(j=>[j.ID,j.State,j.Running,j.Problem,j.ProblemCode,j.RetryAt]))
    if (layout===previousLayout) {
      for(const j of jobs) if (j.Running) updateMeter(j)
      return
    }
    previousLayout=layout
    meters.clear()
    const active=jobs.filter(j=>!['complete','canceled'].includes(j.State))
    const history=jobs.filter(j=>['complete','canceled'].includes(j.State))
    list.replaceChildren()
    if(!jobs.length) list.append(empty('downloads','No downloads yet','Choose files on a model page and review the download to get started.'))
    for (const [label,items] of [['Queue',active],['History',history]]) {
      if(items.length) list.append(h('div','sectionTitle',row(h('h2',null,label),pill(items.length))),...items.map(job))
    }
  }
  function watch(data) {
    draw(data)
    if (!data.Active) return
    const source=new EventSource('/ui/events')
    stream=source
    source.onmessage=e=>{
      if (source!==stream) return
      const data=JSON.parse(e.data)
      draw(data)
      if (!data.Active) {
        stream.close()
        api('state').then(showStorage).catch(e=>list.prepend(errorBox(e)))
      }
    }
    source.onerror=()=>{
      if (source!==stream) return
      source.close()
      list.prepend(errorBox(new Error('Live progress disconnected. Reload to reconnect.')))
    }
  }
  window.addEventListener('pagehide',()=>stream?.close())
  watch(await api('jobs'))
}

async function start() {
  if(document.documentElement.dataset.locked==='true'){login();return}
  document.querySelector('#logout')?.addEventListener('click',async()=>{
    try{await api('logout',{});location.reload()}catch(e){main.prepend(errorBox(e))}
  })
  if(page==='settings'){
    try{await settings()}catch(e){storageError(e)}
    return
  }
  if (page==='notifications') {
    try {await notifications()} catch(e){storageError(e)}
    return
  }
  let info
  try {info=await api('state')} catch(e){storageError(e);return}
  setMount(info.Mount.Path)
  if(info.Action) { setup(info);return }
  showStorage(info)
  if(info.Dashboard?.InterruptedImports?.length && page!=='imports')main.before(link('Interrupted import · Review reserved files','/imports','message error'))
  try {
    if (page==='recovery') await recovery()
    if (page==='restore') await restore()
    if (page==='search') await search()
    if (page==='model') {
      main.replaceChildren(h('p',{role:'status'},'Analyzing model files…'))
      await model(params)
    }
    if (page==='imports') await imports(params.get('scan')==='1')
    if (page==='library') library(await api('library'),info.Dashboard.Attention)
    if (page==='updates') await updates()
    if (page==='downloads') await downloads()
  } catch(e) {
    main.replaceChildren(errorBox(e),h('div','actions',button('Try again',()=>location.reload()),link('Back to search','/search','textlink')))
  }
}
start()
