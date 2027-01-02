import {api,button,h,heading,icon,link,line,main,muted,pill,row,title} from './ui.js'
import {schedule} from './updates.js'
import {timing} from './recovery.js'

const success=text=>h('div',{class:'message success',role:'status'},icon('check'),text)
const field=(label,input)=>h('label','notifyField',label,input)
const password=(kind,placeholder)=>h('input',{type:'password',autocomplete:kind,placeholder,required:true})
const panel=(...items)=>h('section','panel preferences',items)
const actions=(...items)=>h('div','actions',items)
const safety='Use HTTPS on a trusted network when entering credentials.'

function form(title,fn,...items){
  const submit=button(title,fn,'button primary')
  const node=h('form',null,items,actions(submit))
  node.onsubmit=event=>{event.preventDefault();submit.click()}
  return node
}

export function login(){
  title('Sign in')
  document.querySelector('nav').hidden=true
  const input=password('current-password','Web UI password')
  main.replaceChildren(h('section','panel setup signIn',h('span','emblem',icon('lock')),
    heading('Sign in','Enter the password for this library.'),
    form('Sign in',async()=>{
      if(!input.reportValidity())return
      const Password=input.value
      input.value=''
      await api('login',{Password})
      location.replace(location.pathname+location.search)
    },field('Password',input)),
    h('details','outside',h('summary',null,icon('right'),'Forgot your password?'),
      h('p',null,'In the Unraid template, set RESET_PASSWORD to 1 and restart the container. Set a new password, remove the variable and restart again. Keep access restricted during recovery.'))))
  input.focus()
}

function security(d){
  const current=password('current-password','Current password')
  const next=password('new-password','At least 12 characters')
  const repeat=password('new-password','Repeat the new password')
  const token=password('off','Enter a Hugging Face read token')
  const account=h('div',{role:'status'})
  async function test(Action){
    account.replaceChildren()
    if((Action==='save'||!d.HasToken)&&!token.reportValidity())return
    const result=await api('token',{Action,Token:token.value.trim()})
    const msg='Account '+result.Name+' · Token role '+result.Role
    if(Action==='save'){
      token.value=''
      await settings('Token saved. '+msg)
    }else account.replaceChildren(success(msg))
  }
  return [
    panel(h('div','between',h('h2',null,'Web UI password'),d.PasswordSet?pill('Protected','green'):pill('Recommended','amber')),
      h('p',null,d.PasswordSet?'Changing the password signs out other browsers.':'Anyone who can reach this server can manage your library until you set a password.'),
      form(d.PasswordSet?'Change password':'Set password',async()=>{
        if(d.PasswordSet&&!current.reportValidity()||!next.reportValidity()||!repeat.reportValidity())return
        if(next.value!==repeat.value)throw new Error('Passwords do not match. Enter the same password twice.')
        await api('password',{Current:current.value,Password:next.value})
        location.reload()
      },d.PasswordSet&&field('Current password',current),
      h('div','fieldRow',field('New password',next),field('Confirm password',repeat)))),
    panel(h('div','between',h('h2',null,'Hugging Face token'),d.HasToken?pill('Saved','green'):pill('Optional')),
      h('p',null,'Use a read token for private models and gated models you have permission to download. '+safety),
      field('Access token',token),
      h('small',null,d.HasToken?'Leave blank to test the saved token. Enter a new one to replace it.':'Saving tests the token first. Saved tokens stay hidden.'),
      actions(button('Test token',()=>test('test')),button('Save token',()=>test('save'),'button primary'),
        d.HasToken&&button('Remove token',async()=>{
          if(!confirm('Remove the saved Hugging Face token? Private downloads may stop.'))return
          await api('token',{Action:'clear'})
          await settings('Token removed.')
        },'button danger')),account)
  ]
}

function apiKeys(d){
  const name=h('input',{placeholder:'For example, Library agent',required:true,maxlength:100,autocomplete:'off'})
  const scope=h('select',null,h('option',{value:'read'},'Read'),h('option',{value:'manage'},'Manage'))
  const swap=h('input',{type:'checkbox'})
  const del=h('input',{type:'checkbox'})
  const imports=h('input',{type:'checkbox'})
  const warning=h('div','notice',h('label','check',imports,'Allow imports and Accept as local'),h('label','check',swap,'Allow swaps'),
    'This lets a script replace installed files. Confirm all clients have unloaded the model first.',
    h('label','check',del,'Allow delete'),
    'This lets a script permanently delete model files and their restore entry. Only enable it for trusted clients that can confirm shutdown.')
  warning.hidden=true
  scope.onchange=()=>{warning.hidden=scope.value!=='manage';swap.checked=del.checked=imports.checked=false}
  const table=h('div','keyList')
  for(const k of d.Keys){
    table.append(h('div','between keyRow',
      h('div','break',row(h('strong',null,k.Name),pill(k.Scope==='read'?'Read':'Manage','blue'),k.Swaps&&pill('Swap','amber'),k.Imports&&pill('Imports','amber'),k.Deletes&&pill('Delete','amber')),
        h('small',null,k.LastUsed?'Last used '+new Date(k.LastUsed).toLocaleString():'Never used')),
      button('Revoke',async()=>{
        if(!confirm('Revoke the key for '+k.Name+'? Any script using it will lose access.'))return
        await api('keys',{Action:'revoke',ID:k.ID})
        await settings('Key revoked.')
      },'button danger small')))
  }
  return [
    panel(h('div','between',h('h2',null,'API keys'),pill(d.Keys.length+' active')),
      h('p',null,'Use a separate key for each script. On a trusted LAN, send it as a Bearer token to http://<unraid-ip>:18473/api/v1. HTTP sends keys in clear text. For HTTPS, use a reverse proxy.'),
      d.Keys.length?table:h('p',null,'No keys have been created.')),
    panel(h('h2',null,'Create a key'),
      h('div','fieldRow',field('Name',name),field('Scope',scope)),
      h('small',null,'Read lists models, jobs, updates and verification results. Manage also allows searches, downloads, checks and staging.'),warning,
      actions(button('Create key',async()=>{
        if(!name.reportValidity())return
        const {Key}=await api('keys',{Action:'create',Name:name.value,Scope:scope.value,Swaps:swap.checked,Deletes:del.checked,Imports:imports.checked})
        const value=h('input',{readonly:true,value:Key,autocomplete:'off'})
        const dialog=h('dialog',null,h('h2',null,'Save your API key now'),
          h('p',null,'This is the only time you can see this key. Store it in a password manager or a secret store.'),
          field('New key',value),
          actions(button('Select key',()=>{value.focus();value.select()}),button('Done',()=>dialog.close(),'button primary')))
        dialog.onclose=()=>{dialog.remove();location.reload()}
        main.append(dialog)
        dialog.showModal()
        value.select()
      },'button primary')))
  ]
}

function preferences(d){
  const margin=h('input',{type:'number',min:1,max:1073741824,required:true,value:Math.ceil(d.Margin/1048576)})
  const theme=h('select',null,['Auto','Light','Dark'].map(t=>h('option',{value:t.toLowerCase()},t)))
  theme.value=d.Theme
  return [panel(h('h2',null,'Storage and appearance'),
    field('Free space to keep on the pool (MiB)',margin),
    h('small',null,'1,024 MiB equals 1 GiB. This reserve applies to new plans and space checks.'),
    field('Default theme',theme),
    h('small',null,'Auto follows the operating system. A choice in the top bar takes priority on that browser.'),
    actions(button('Save preferences',async()=>{
      if(!margin.reportValidity())return
      await api('settings',{Margin:margin.valueAsNumber*1048576,Theme:theme.value})
      location.reload()
    },'button primary')))]
}

function server(d){
  const u=d.Startup
  return [panel(h('h2',null,'Container settings'),
    h('p',null,'Read only. Change these values in the Unraid template and restart the container.'),
    h('div','inset',line('Port',u.Port),line('Bind address',u.Bind||'All interfaces'),
      line('Allowed hostnames',u.AllowedHosts||'No extra names'),line('Models path',u.Models),line('Appdata path',u.Data),
      ['TZ','PUID','PGID','UMASK'].map(k=>line(k,u[k]||'Not set'))),
    h('p',null,'IP addresses and localhost are always allowed. PUID and PGID identify the container user and group. UMASK limits permissions on new files.'),
    h('h3',null,'Password recovery'),
    h('p',null,'Set RESET_PASSWORD=1 and restart to clear the password once. Set a new password, remove the variable and restart to rearm recovery.'))]
}

export async function settings(message=''){
  title('Settings','settings')
  const d=await api('settings')
  const tab=new URLSearchParams(location.search).get('tab')||'security'
  const menu=h('aside',{class:'settingsMenu','aria-label':'Settings sections'})
  const tabs=[['security','Password and token'],['keys','API keys'],['preferences','Storage and theme'],['schedule','Schedules'],['notifications','Notifications'],['server','Container']]
  for(const [id,label] of tabs)menu.append(h('a',{href:'/settings?tab='+id,'aria-current':id===tab?'page':null},label))
  const area=h('div','settingsArea')
  main.replaceChildren(heading('Settings','Manage access, downloads and automatic checks.'),h('div','settingsGrid',menu,area))
  if(message)area.append(success(message))
  switch(tab){
    case 'keys':area.append(...apiKeys(d));break
    case 'preferences':area.append(...preferences(d));break
    case 'schedule':{
      const done=()=>settings('Schedule saved.')
      const checks=schedule(d.Updates,done)
      checks.open=true
      area.append(h('h2',null,'Update checks'),checks)
      if(d.Verify){
        const cfg=await api('imports')
        const at=h('input',{type:'time',value:cfg.At})
        const depth=h('input',{type:'number',min:1,max:200,value:cfg.Depth})
        area.append(panel(h('h2',null,'Imports'),field('Daily scan time · clear to turn off',at),field('Maximum commits per identification',depth),button('Save imports',async()=>{await api('imports/configure',{At:at.value,Depth:Number(depth.value)});await done()})))
        const verify=timing(d.Verify.Settings,d.Verify.Zone,done)
        verify.open=true
        area.append(h('h2',null,'File verification'),verify)
      }else area.append(muted('Connect a library to schedule verification.'))
      break
    }
    case 'notifications':{
      const {Ntfy,Webhook,Dropped}=d.Notifications
      area.append(panel(h('h2',null,'Notifications'),
        h('p',null,'Receive alerts when updates are available, downloads finish or fail, files need repair or storage goes offline.'),
        h('div','inset',line('ntfy',Ntfy?'Enabled':'Off'),line('JSON webhook',Webhook?'Enabled':'Off'),line('Dropped since startup',Dropped)),
        actions(link('Configure and test','/notifications','button primary'))))
      break
    }
    case 'server':area.append(...server(d));break
    default:area.append(...security(d))
  }
}
