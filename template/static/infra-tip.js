// One delegated tooltip for dynamically mounted pages, tables and teleported dialogs.
;(() => {
  // Rich tips preserve the caller's slots and placement, including interactive content.
  window.InfraTip={
    inheritAttrs:false,
    setup(_, {attrs,slots}){
      return ()=>Vue.h(ElementPlus.ElTooltip,{showAfter:260,...attrs,popperClass:'infra-rich-tip'},slots)
    }
  }
  const selector='[data-infra-tip],[data-infra-value],[title],td.infra-overflow .cell'
  const tip=document.createElement('div')
  tip.id='infra-tip'
  tip.setAttribute('role','tooltip')
  let anchor,timer
  const observer=new MutationObserver(()=>{
    if(!anchor?.isConnected||!anchor.getClientRects().length)hide()
  })
  function hide(){
    clearTimeout(timer)
    observer.disconnect()
    if(anchor){
      const ids=(anchor.getAttribute('aria-describedby')||'').split(/\s+/).filter(id=>id&&id!==tip.id)
      if(ids.length)anchor.setAttribute('aria-describedby',ids.join(' '))
      else anchor.removeAttribute('aria-describedby')
    }
    anchor=null
    tip.remove()
    tip.textContent=''
  }
  function show(el){
    if(!el.isConnected||!el.getClientRects().length)return hide()
    const text=el.getAttribute('data-infra-value')||el.getAttribute('data-infra-tip')||
      (el.matches('td.infra-overflow .cell')&&el.scrollWidth>el.clientWidth?el.innerText:'')
    if(!text?.trim())return hide()
    tip.textContent=text
    document.body.append(tip)
    observer.observe(document.body,{childList:true,subtree:true})
    const r=el.getBoundingClientRect(),w=tip.offsetWidth,h=tip.offsetHeight
    const x=Math.max(10,Math.min(innerWidth-w-10,r.left+(r.width-w)/2))
    const y=r.top>=h+16?r.top-h-8:Math.max(8,Math.min(r.bottom+8,innerHeight-h-8))
    tip.style.left=x+'px'
    tip.style.top=y+'px'
    el.setAttribute('aria-describedby',[el.getAttribute('aria-describedby'),tip.id].filter(Boolean).join(' '))
  }
  function enter(e){
    if(e.pointerType==='touch'||e.buttons)return
    const el=e.target.closest?.(selector)
    // Some third-party controls generate title attributes at runtime.
    if(el?.hasAttribute('title')){
      el.setAttribute('data-infra-tip',el.getAttribute('title'))
      el.removeAttribute('title')
    }
    if(el===anchor)return
    hide()
    if(!el||e.type==='focusin'&&!el.matches(':focus-visible'))return
    anchor=el
    timer=setTimeout(()=>show(el),260)
  }
  function leave(e){
    if(anchor&&!anchor.contains(e.relatedTarget))hide()
  }
  document.addEventListener('pointerover',enter,true)
  document.addEventListener('pointerout',leave,true)
  document.addEventListener('focusin',enter,true)
  document.addEventListener('focusout',leave,true)
  document.addEventListener('dblclick',e=>{
    if(e.defaultPrevented||e.target.closest('input,textarea,select,[contenteditable=true],.el-button'))return
    const el=e.target.closest(selector)
    if(!el||el.matches('button,[role=button]'))return
    const text=el.getAttribute('data-infra-value')||
      (el.matches('td.infra-overflow .cell')&&el.scrollWidth>el.clientWidth?el.innerText:'')
    if(!text||!window.copyText)return
    e.preventDefault()
    window.copyText(text,'已复制')
  })
  document.addEventListener('keydown',e=>{if(e.key==='Escape')hide()},true)
  for(const name of ['pointerdown','scroll','resize','blur'])window.addEventListener(name,hide,true)
})()
