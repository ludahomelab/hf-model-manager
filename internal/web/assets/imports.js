import {api,h,heading,link,main,button,muted,row,pill,size,title,icon} from './ui.js'

export async function imports(scan=false){
  title('Imports','library')
  const list=await (scan?api('imports/scan',{}):api('imports'))
  main.replaceChildren(link('← Library','/library','textlink'),
    h('div','between pagehead',heading('Imports','Finish writing to /models/_import and close all clients before identifying files.'),
      button('Scan imports',()=>imports(true),'button primary','search')))
  if(list.Problem)main.append(h('div','message error',list.Problem))
  if(!list.Items?.length)main.append(muted('Scan to find folders, individual files and Hub cache snapshots.'))
  for(const item of list.Items||[]){
    const repo=h('input',{placeholder:'owner/model',value:item.Repo,required:true})
    const ref=h('input',{value:'main'})
    const snapshot=h('select',null,(item.Snapshots||[]).map(s=>h('option',{value:s},s)))
    const local=h('input',{type:'checkbox'})
    const preview=h('div')
    function show(r){
      const adopt=button(r.Commit?'Adopt model':'Adopt as Local',async()=>{
        if(!confirm('All clients closed? Move the reviewed files into '+r.Repo+' ('+r.Ref+')'+(r.Commit?'?':' without Hub updates?')))return
        await api('imports/adopt',{Name:r.Name,Token:r.Token,Local:!r.Commit,ClientsClosed:true})
        location.assign('/library')
      },'button primary')
      const group=(label,paths)=>h('div','faults',h('strong',null,label+' · '+(paths?.length||0)),
        (paths||[]).map(p=>h('div','between',h('span','break',p),muted(sizeMap.get(p)||''))))
      const sizeMap=new Map(r.Files.map(f=>[f.Path,size(f.Size)]))
      preview.replaceChildren(h('hr'),row(pill(r.Commit?'Match found':'Local',r.Commit?'green':'amber'),
        h('strong',null,r.Repo),r.Commit?h('code','break',r.Commit):muted('No tracked commit. Verify locally without updates.')),
        group('Matched files',r.Matched),group('Unmatched files',r.Unmatched),group('Only in commit',r.Extra),
        h('div','between',muted('Existing identical files stay in place. No model files are copied.'),adopt))
    }
    const identify=button('Identify',async()=>{
      if(!repo.reportValidity())return
      preview.replaceChildren(muted('Reading files…'))
      try{show(await api('imports/identify',{Name:item.Name,Repo:repo.value,Ref:ref.value,Snapshot:snapshot.value,Local:local.checked}))}
      catch(e){preview.replaceChildren();throw e}
    })
    main.append(h('article','panel recoveryCard',row(icon('folder'),h('h3','break',item.Name)),
      row(h('label','notifyField','Repository ID',repo),h('label','notifyField','Branch',ref),
      item.Snapshots?.length?h('label','notifyField','Snapshot',snapshot):null,
      h('label','check',local,'Local only'),identify),preview))
    const result=list.Results[item.Name]
    if(result){
      repo.value=result.Repo
      ref.value=result.Ref
      snapshot.value=result.Snapshot
      show(result)
    }
    for(const input of [repo,ref,snapshot,local])input.oninput=()=>preview.replaceChildren()
  }
}
