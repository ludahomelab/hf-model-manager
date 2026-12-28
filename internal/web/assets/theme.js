// Blocking head script. Resolve Auto before the stylesheet's first paint.
(() => {
  const key='hfmm-theme'
  const system=matchMedia('(prefers-color-scheme: dark)')
  let choice=document.documentElement.dataset.default||'auto'
  try {
    const stored=localStorage.getItem(key)
    if (stored==='auto'||stored==='light'||stored==='dark') choice=stored
  } catch { /* Private browsing can disable storage. */ }
  function apply() {
    document.documentElement.dataset.theme=choice==='auto'?(system.matches?'dark':'light'):choice
  }
  apply()
  system.addEventListener('change',apply)
  document.addEventListener('DOMContentLoaded',()=>{
    const picker=document.querySelector('#theme')
    picker.value=choice
    picker.onchange=()=>{
      choice=picker.value
      apply()
      try {localStorage.setItem(key,choice)} catch { /* Keep this page usable. */ }
    }
  })
})()
