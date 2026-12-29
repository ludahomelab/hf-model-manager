// Render the instant in the scheduler's zone even on remote clients.
export function scheduledTime(stamp,zone) {
  const d=new Date(stamp)
  try {
    return d.toLocaleString(undefined,{timeZone:zone,dateStyle:'medium',timeStyle:'short'})+' '+zone
  } catch {
    // Some browsers lack newer IANA names. Keep the server's UTC offset.
    return stamp+' ('+zone+')'
  }
}

// Text nodes only for Hub and filesystem content, including model cards.
export function h(tag, attrs, ...children) {
  const el = document.createElement(tag)
  if (typeof attrs === 'string') el.className = attrs
  else for (const [key, value] of Object.entries(attrs || {})) {
    if (key.startsWith('on')) el.addEventListener(key.slice(2), value)
    else if (value != null && value !== false) el.setAttribute(key, value)
  }
  el.append(...children.flat(Infinity).filter(child => child != null && child !== false))
  return el
}

const icons = {
  recovery:'M4 5l8-3 8 3v6q0 7-8 11-8-4-8-11zM8 12l3 3 5-6',
  bell:'M4 17h16l-2-4V9a6 6 0 0 0-12 0v4zM10 21h4',
  lock:'M5 10h14v11H5z M8 10V7a4 4 0 0 1 8 0v3 M12 14v3',
  settings:'M3 6h5m4 0h9M3 12h10m4 0h4M3 18h3m4 0h11M8 4h4v4H8zM13 10h4v4h-4zM6 16h4v4H6z',
  search: 'M20.5 20.5 16 16 M18 10.5a7.5 7.5 0 1 1-15 0 7.5 7.5 0 1 1 15 0',
  updates:'M3 10a9 9 0 0 1 15-5l3 3m0-6v6h-6M21 14a9 9 0 0 1-15 5l-3-3m0 6v-6h6',
  downloads: 'M12 3v12m-5-5 5 5 5-5M3 15v4a2 2 0 0 0 2 2h14a2 2 0 0 0 2-2v-4',
  library: 'M4 4v16M8 4v16M12 5v15M16 4l5 15',
  folder: 'M3 19V5h7l2 3h9v11z',
  drive: 'M3 13l3-9h12l3 9v6H3v-6h18M6 16h.1m3 0h.1',
  right: 'm9 6 6 6-6 6',
  back: 'M20 12H4m7-7-7 7 7 7',
  arrow: 'M4 12h16m-7-7 7 7-7 7',
  check: 'm4 12 5 5L20 6',
  plus: 'M12 5v14M5 12h14',
  heart: 'M12 21 3.5 12C-2 5 7 0 12 6c5-6 14-1 8.5 6z',
  branch: 'M6 3v12m0 0c8 0 12-3 12-7M9 18a3 3 0 1 1-6 0 3 3 0 1 1 6 0m12-13a3 3 0 1 1-6 0 3 3 0 1 1 6 0',
  file: 'M5 2h9l5 5v15H5zM14 2v6h5M9 12h6m-6 4h6',
  pause: 'M8 5v14m8-14v14',
  resume: 'M6 4v16l13-8z',
  cancel: 'm6 6 12 12M6 18 18 6',
  box:'m12 2 9 5v10l-9 5-9-5V7zM3 7l9 5 9-5m-9 5v10M7.5 4.5l9 5',
  info:'M22 12a10 10 0 1 1-20 0 10 10 0 1 1 20 0M12 11v6m0-10v.2',
  layers:'m12 2 10 5-10 5L2 7zM2 12l10 5 10-5M2 17l10 5 10-5',
}
export function icon(name) {
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg')
  svg.setAttribute('aria-hidden', 'true')
  svg.setAttribute('viewBox', '0 0 24 24')
  const path = document.createElementNS(svg.namespaceURI, 'path')
  path.setAttribute('d', icons[name])
  svg.append(path)
  return svg
}

export const main = document.querySelector('main')
export function title(text,tab) {
  document.title = text + ' · HF Model Manager'
  for (const a of document.querySelectorAll('nav a')) {
    if (a.pathname==='/'+tab) a.setAttribute('aria-current','page')
    else a.removeAttribute('aria-current')
  }
}

export function technical(detail) {
  return h('details','technical',h('summary',null,icon('right'),'Technical details'),h('code',null,detail))
}
export const url = (path, params) => path + '?' + new URLSearchParams(params)
export const compact = n => Intl.NumberFormat('en',{notation:'compact',maximumFractionDigits:1}).format(n)
export const count = (n,word) => n.toLocaleString('en')+' '+word+(n===1?'':'s')
export function size(n) {
  if (n < 1000) return n + ' B'
  const [scale, unit] = n>=1e9 ? [1e9,'GB'] : n>=1e6 ? [1e6,'MB'] : [1000,'KB']
  return (n/scale).toLocaleString('en',{maximumFractionDigits:2})+' '+unit
}
export const row = (...children) => h('div','row',children)
export const muted = text => h('span','muted',text)
export const pill = (text,tone='') => h('span','pill '+tone,text)
export const line = (key,value) => h('div','between metric',muted(key),h('strong',null,value))
export const link = (text,href,cls='button') => h('a',{href,class:cls},text)
export const heading = (name,description) => h('div','heading',h('h1',null,name),description && h('p',null,description))
export const badge = name => {
  let seed = 0
  for (const c of name) seed = (seed*31+c.codePointAt(0))>>>0
  return h('span','avatar tone'+(seed%7),name.slice(0,1).toUpperCase())
}
export const empty = (symbol,label,description,...actions) =>
  h('div','panel empty',icon(symbol),h('h2',null,label),h('p',null,description),actions)

export async function api(path, body) {
  const opts = body === undefined ? {} : {
    method:'POST',body:JSON.stringify(body),
    headers:{'Content-Type':'application/json','X-HFMM-CSRF':document.querySelector('meta[name=csrf]').content}
  }
  let response,data
  try {
    response = await fetch('/ui/'+path,opts)
    data = await response.json()
  } catch {
    throw new Error('Cannot reach HF Model Manager. Check your connection, then try again.')
  }
  if (response.headers.has('X-HFMM-Login')) location.reload()
  if (!response.ok) throw new Error(data.error)
  return data
}

export function errorBox(e) {
  return h('div',{class:'message error',role:'alert'},icon('info'),h('span',null,e.message))
}

export function button(label, action, cls='button', symbol) {
  const b = h('button',{class:cls,type:'button'},symbol && icon(symbol),label)
  b.onclick = async () => {
    document.querySelector('.actionError')?.remove()
    b.disabled = true
    b.setAttribute('aria-busy','true')
    try { await action() }
    catch (e) {
      const box = errorBox(e)
      box.classList.add('actionError')
      b.closest('.actions, .controls, .load')?.after(box)
      if (!box.isConnected) main.prepend(box)
      box.scrollIntoView({block:'nearest'})
    } finally {
      b.disabled = false
      b.removeAttribute('aria-busy')
    }
  }
  return b
}

let mountPath
export function setMount(path) { mountPath=path }
export function fileRow(mapping) {
  const f = mapping.File || mapping
  return h('details','file',
    h('summary',null,icon('file'),h('span','break',f.Path,h('small',null,mountPath+'/'+mapping.Destination)),
      h('strong','size',size(f.Size)),icon('right')),
    h('div','filemeta',h('span',null,f.Algorithm),h('code',null,f.Hash),h('span',null,'Exact size'),h('code',null,f.Size+' bytes')))
}
