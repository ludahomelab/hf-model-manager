import {api,button,count,errorBox,h,heading,icon,link,main,muted,row,size,title} from './ui.js'
import {showStorage} from './updates.js'

function retained(paths) {
  if (!paths?.length) return null
  return h('section',null,h('h3',null,'Kept in the folder'),
    muted('These files and folders are outside the installation.'),
    h('div','deleteFiles',paths.map(path=>h('div','filename break',path))))
}

function result(data) {
  if(data.Restored){
    title('File restored','library')
    main.replaceChildren(heading('File restored',data.Restored),
      h('div','notice','Deletion is still paused. Keep clients closed and back up the restored file before reviewing the installation.'),
      link('Back to Library','/library','button primary'))
    return
  }
  title('Model deleted','library')
  main.replaceChildren(heading('Model deleted',data.Folder),
    h('div','panel',row(icon('check'),'Removed from the library.'),
      data.DelayedSpace && h('div','notice','Free space has not increased by the full amount yet. Close any open SMB files on all clients. Refresh Library to check again.'),
      retained(data.Unknown),link('Back to Library','/library','button primary')))
}

export function deleteButton(folder,resume=false) {
  return button(resume?'Resume deletion':'Delete model',async()=>{
    const plan=await api('delete/preview',{Folder:folder})
    const files=plan.Files||[]
    const closed=h('input',{type:'checkbox'})
    const cancel=button('Cancel',()=>dialog.close())
    const recovery=plan.Recovery
    const label=recovery?'Restore file only':plan.Resume?'Resume deletion':'Delete model'
    const confirm=button(label,async()=>{
      if (!closed.checked) return
      cancel.disabled=true
      dialog.oncancel=e=>e.preventDefault()
      dialog.querySelector('.check').replaceChildren(recovery?'Checking and restoring the file. Keep clients closed.':'Checking files and deleting the model. Keep clients closed until this finishes.')
      confirm.textContent='Working…'
      try {
        result(await api('delete',{Token:plan.Token,ClientsClosed:true,RestoreOnly:!!recovery}))
      } catch(e) {
        main.replaceChildren(errorBox(e),link('Review Library','/library'))
      } finally {
        dialog.close()
        try {showStorage(await api('state'))} catch(e) {main.append(errorBox(e))}
      }
    },'button danger')
    confirm.disabled=true
    closed.onchange=()=>{confirm.disabled=!closed.checked}
    const dialog=h('dialog',{'aria-labelledby':'deleteTitle'},
      h('h2',{id:'deleteTitle'},label),h('h3','break',plan.Folder),
      h('p','sub','Installed commit ',h('code',null,plan.SHA.slice(0,12))),
      recovery?h('section','notice',
        h('p',null,'A quarantined file changed. Close every client before restoring it. This only restores the file and leaves deletion paused.'),
        h('strong',null,'From'),h('div','filename break',recovery.Hidden),
        h('strong',null,'To'),h('div','filename break',recovery.Original)):
      h('div','notice','This is permanent. Unload the model in LM Studio, MLX and llama.cpp-style runtimes on every client first. Stop automatic reloads.'),
      !recovery && h('div','affected',h('section',null,
        h('div','between',h('h3',null,count(files.length,'file')+' to remove'),h('strong',null,size(plan.Bytes)+' to free')),
        h('div','deleteFiles',files.map(f=>h('div','between metric',h('span','filename',f.Path),h('strong',null,size(f.Size))))),
        muted('The folder is removed only if empty. Open SMB files can delay free space.')),
        retained(plan.Unknown)),
      h('label','check',closed,'I confirm the model is unloaded on every client.'),
      h('div','controls',cancel,confirm))
    dialog.onclose=()=>dialog.remove()
    document.body.append(dialog)
    dialog.showModal()
  },'button small danger')
}
