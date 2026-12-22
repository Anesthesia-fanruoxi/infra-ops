window.KubeEnvView={
  props:['container','owner','templateMode'],
  data:()=>({open:false,query:'',shown:new Set()}),
  computed:{
    rows(){
      const direct=(this.container.env||[]).map(({name,value,valueFrom:f})=>{
        const ref=f?.configMapKeyRef||f?.secretKeyRef
        if(ref)return {name,type:f.secretKeyRef?'Secret':'ConfigMap',value:ref.name+' / '+ref.key,optional:ref.optional}
        if(f?.fieldRef)return {name,type:'Pod 字段',value:f.fieldRef.fieldPath}
        if(f?.resourceFieldRef){
          const r=f.resourceFieldRef
          return {name,type:'资源字段',value:(r.containerName||this.container.name)+' / '+r.resource+' ÷ '+(r.divisor||'1')}
        }
        if(f)return {name,type:'其他引用',value:Object.keys(f).join('、')}
        return {name,type:'直接赋值',value:value??'',masked:/pass(word|wd)?|secret|token|credential|key|auth|dsn|connection.?string/i.test(name)}
      })
      const imports=(this.container.envFrom||[]).map(e=>{
        const ref=e.configMapRef||e.secretRef
        return {name:e.prefix?e.prefix+'*':'全部键',prefix:e.prefix,type:e.secretRef?'Secret':'ConfigMap',value:ref?.name,optional:ref?.optional,bulk:true}
      })
      return [...direct,...imports]
    },
    visible(){
      const q=this.query.trim().toLowerCase()
      return this.rows.filter(r=>[r.name,r.type,r.bulk?'批量导入':'',r.masked?'':r.value].join(' ').toLowerCase().includes(q))
    }
  },
  methods:{
    reset(){this.shown.clear();this.query=''},
    async copy(value){
      if(window.copyText)return window.copyText(value,'已复制')
      try{await navigator.clipboard.writeText(value);ElMessage.success('已复制')}
      catch{ElMessage.warning('请选中文本手动复制')}
    }
  },
  template:`<el-button size="small" class="kenv-open" @click="reset();open=true">环境变量{{rows.length?' · '+rows.length:''}}</el-button>
    <el-dialog v-if="open" :model-value="true" append-to-body align-center width="75%" class="kenv" title="环境变量" @close="open=false;reset()">
      <div class="kenv-head"><div><strong>{{container.name}}</strong><small>{{templateMode?'工作负载模板':'Pod'}} · {{owner}}</small></div>
        <el-input v-model="query" clearable placeholder="搜索变量名、值或引用来源" aria-label="搜索环境变量"/>
      </div>
      <div class="kenv-note">直接声明 {{container.env?.length||0}} 项 · 批量导入 {{container.envFrom?.length||0}} 项。引用显示配置来源，未读取容器进程或 Secret 内容。</div>
      <div v-if="visible.length" class="kenv-list">
        <div class="kenv-row"><span>变量名 / 前缀</span><span>来源</span><span>声明值 / 引用位置</span><span></span></div>
        <div class="kenv-row" v-for="(r,i) in visible" :key="i">
          <div><b v-if="r.bulk&&!r.prefix">{{r.name}}</b>
            <b v-else class="kenv-name" role="button" tabindex="0" :data-infra-tip="r.name"
              @dblclick.prevent="copy(r.prefix||r.name)" @keydown.enter.prevent="copy(r.prefix||r.name)" @keydown.space.prevent="copy(r.prefix||r.name)">{{r.name}}</b>
            <small v-if="r.bulk">批量导入</small></div>
          <div><em :class="{secret:r.type==='Secret'}">{{r.type}}</em><small v-if="r.optional">可选</small></div>
          <code>{{r.masked&&!shown.has(r.name)?'••••••••':r.value||'（空字符串）'}}</code>
          <div><el-button v-if="r.masked" link type="primary" @click="shown.has(r.name)?shown.delete(r.name):shown.add(r.name)">{{shown.has(r.name)?'隐藏':'显示'}}</el-button>
            <el-button :disabled="!r.value||(r.masked&&!shown.has(r.name))" link type="primary" @click="copy(r.value)">复制</el-button></div>
        </div>
      </div>
      <el-empty v-else :image-size="66" :description="rows.length?'没有匹配的环境变量':'此容器未声明环境变量或批量导入来源'"/>
    </el-dialog>`
}

window.makeWorkPanel=({call,status,quantity,kinds,podMatch})=>{
  const awaitingSample=e=>/\bHTTP\s+404\b/.test(e.message)
  const registryKey=host=>['docker.io','index.docker.io','registry-1.docker.io'].includes(host)?'docker.io':host
  function imageParts(image){
    const base=image.split('@')[0].replace(/:[^/:]+$/,'')
    const parts=base.split('/')
    const explicit=parts.length>1&&(/[.:]/.test(parts[0])||parts[0]==='localhost')
    const host=explicit?registryKey(parts.shift().toLowerCase()):'docker.io'
    if(host==='docker.io'&&parts.length===1)parts.unshift('library')
    return {host,repo:parts.join('/'),base}
  }
  async function registryGet(path,params,signal){
    const result=await api({url:'/registry'+path,params,signal,method:'get',silent:true,timeout:60000})
    if(result.code)throw Error(result.message||'读取仓库失败')
    return result.data
  }
  const historyPlot=window.KubeHistoryPlot
  const eventStamp=e=>e.series?.lastObservedTime||e.lastTimestamp||e.eventTime||e.metadata.creationTimestamp
  function timeline(c,events){
    const rows=events.map(e=>({time:Date.parse(eventStamp(e)),title:e.reason,message:e.message,count:e.series?.count||e.count,warn:e.type==='Warning'}))
    for(const t of [c.last,c.terminated]){
      if(!t)continue
      rows.push({time:Date.parse(t.finishedAt),title:(t===c.last?'上次退出':'已退出')+' · '+(t.reason||'')+' ('+t.exitCode+')',message:t.message,warn:t.exitCode!==0})
    }
    if(c.started)rows.push({time:Date.parse(c.started),title:'容器启动',message:c.name})
    return rows.filter(e=>Number.isFinite(e.time)).sort((a,b)=>b.time-a.time)
  }
  const owns=(r,parent)=>!!parent?.metadata.uid&&r.metadata.ownerReferences?.some(o=>o.controller&&o.uid===parent.metadata.uid)
  const rev=r=>Number(r.revision||r.metadata.annotations?.['deployment.kubernetes.io/revision']||0)
  const date=v=>v?new Date(v).toLocaleString():'—'
  return {
    components:{historyPlot,envView:window.KubeEnvView,serviceView:window.KubeServiceView,workTab:{
      props:['icon','count'],
      template:'<span class="kr-tab"><svg viewBox="0 0 24 24" aria-hidden="true"><path :d="icon"/></svg><slot/><span v-if="count!=null" class="kr-tab-count">{{count}}</span></span>'
    }},
    props:['cluster','resource','kind','trackInfo'],emits:['monitor','sync','track','tools','back','change','pod','exec','files'],
    data:()=>({kinds,feeds:{},disposed:false,data:{},errors:{},tab:'run',version:null,selected:'',loading:true,rolling:'',loadId:0,vm:null,vmBusy:false,vmError:'',vmID:0,minutes:60,vmTimer:null,
      serviceID:'',slices:null,svcBusy:false,svcError:'',svcSeq:0,podQuery:'',
      storeKey:'',storeQuery:'',claims:new Map(),claimStats:new Map(),claimSeq:0,claimBusy:false,claimError:false,statsBusy:false,
      imageEdit:null,cmKey:'',cmQuery:'',cmWrap:true,cmDialog:null,cmData:null,cmLoading:false,cmError:''}),
    computed:{
      deploy(){return this.kind==='deployments'},
      labelRows(){
        const a=this.resource.metadata.labels||{},b=this.resource.spec.template.metadata?.labels||{}
        return [...new Set([...Object.keys(a),...Object.keys(b)])].sort().map(key=>({
          key,controller:Object.hasOwn(a,key)?a[key]:null,pod:Object.hasOwn(b,key)?b[key]:null
        }))
      },
      history(){return this.deploy?'replicasets':'controllerrevisions'},
      versions(){return (this.data[this.history]||[]).filter(r=>owns(r,this.resource)).sort((a,b)=>rev(b)-rev(a))},
      allPods(){
        const ids=new Set(this.versions.map(r=>r.metadata.uid))
        const linked=(this.data.pods||[]).filter(p=>this.deploy?p.metadata.ownerReferences?.some(o=>o.controller&&ids.has(o.uid)):owns(p,this.resource))
        return this.kind==='statefulsets'?linked.sort((a,b)=>a.metadata.name.localeCompare(b.metadata.name,undefined,{numeric:true})):linked
      },
      activeVersions(){
        const ids=new Set()
        for(const p of this.allPods){
          if(p.metadata.deletionTimestamp||['Succeeded','Failed'].includes(p.status?.phase))continue
          const v=this.versions.find(v=>this.matches(p,v))
          if(v)ids.add(v.metadata.uid)
        }
        return ids
      },
      currentVersion(){
        return this.version??this.versions.find(v=>this.activeVersions.has(v.metadata.uid))?.metadata.uid??''
      },
      versionPods(){
        const r=this.versions.find(v=>v.metadata.uid===this.currentVersion)
        return r?this.allPods.filter(p=>this.matches(p,r)):this.allPods
      },
      pods(){return this.versionPods.filter(p=>podMatch(p,this.podQuery))},
      unhealthy(){return this.pods.filter(p=>!p.status?.conditions?.some(c=>c.type==='Ready'&&c.status==='True'))},
      pod(){
        return this.pods.find(p=>p.metadata.uid===this.selected)
          ||this.pods.find(p=>!p.metadata.deletionTimestamp&&p.status?.conditions?.some(c=>c.type==='Ready'&&c.status==='True'))
          ||this.pods.find(p=>!p.metadata.deletionTimestamp&&!['Succeeded','Failed'].includes(p.status?.phase))
          ||this.pods[0]
      },
      service(){return this.services.find(s=>s.metadata.uid===this.serviceID)||this.services[0]},
      services(){
        const labels=this.resource.spec.template.metadata.labels||{}
        return (this.data.services||[]).filter(s=>{
          const pairs=Object.entries(s.spec.selector||{})
          return pairs.length&&pairs.every(([k,v])=>labels[k]===v)
        })
      },
      routes(){
        const names=new Set(this.services.map(s=>s.metadata.name)),out=[]
        for(const r of this.data.ingresses||[]){
          const add=(host,path,b)=>{
            const svc=b?.service
            if(names.has(svc?.name))out.push({name:r.metadata.name,host,path,target:svc.name+':'+(svc.port.name||svc.port.number)})
          }
          add('*','默认后端',r.spec.defaultBackend)
          for(const rule of r.spec.rules||[])for(const p of rule.http?.paths||[])add(rule.host||'*',p.path||'/',p.backend)
        }
        return out
      },
      bindings(){
        const spec=this.resource.spec.template.spec,out=[]
        const add=(type,name,source,volume=false)=>{
          if(!name)return
          const mounts=[]
          if(volume)for(const c of [...(spec.initContainers||[]),...spec.containers]){
            for(const m of [...(c.volumeMounts||[]),...(c.volumeDevices||[])])if(m.name===source){
              const readonly=type==='Secret'||type==='ConfigMap'||m.readOnly||spec.volumes?.find(v=>v.name===source)?.persistentVolumeClaim?.readOnly
              mounts.push({source,container:c.name,init:spec.initContainers?.includes(c),readonly:!!readonly,path:m.mountPath||m.devicePath,device:!!m.devicePath,sub:m.subPath||m.subPathExpr})
            }
          }
          out.push({type,name,source,mounts,volume})
        }
        for(const v of spec.volumes||[]){
          add('PVC',v.persistentVolumeClaim?.claimName,v.name,true)
          add('Secret',v.secret?.secretName,v.name,true)
          add('ConfigMap',v.configMap?.name,v.name,true)
          for(const s of v.projected?.sources||[]){add('Secret',s.secret?.name,v.name,true);add('ConfigMap',s.configMap?.name,v.name,true)}
        }
        for(const c of [...spec.containers,...(spec.initContainers||[])]){
          for(const e of c.envFrom||[]){add('ConfigMap',e.configMapRef?.name,c.name);add('Secret',e.secretRef?.name,c.name)}
          for(const e of c.env||[]){add('ConfigMap',e.valueFrom?.configMapKeyRef?.name,c.name+' / '+e.name);add('Secret',e.valueFrom?.secretKeyRef?.name,c.name+' / '+e.name)}
        }
        for(const s of spec.imagePullSecrets||[])add('Secret',s.name,'镜像拉取')
        for(const t of this.resource.spec.volumeClaimTemplates||[]){
          const source=t.metadata.name
          add('PVC 模板',source,source,true)
          for(const p of this.allPods){
            const claim=p.spec?.volumes?.find(v=>v.name===source)?.persistentVolumeClaim
            if(claim)add('PVC',claim.claimName,source,true)
          }
        }
        return out
      },
      storeItems(){
        const groups=new Map()
        for(const b of this.bindings){
          const {type,name,source}=b,key=type+'/'+name
          if(!groups.has(key))groups.set(key,{key,type,name,sources:[],mounts:[],refs:[]})
          const g=groups.get(key)
          if(!g.sources.includes(source))g.sources.push(source)
          for(const m of b.mounts)if(!g.mounts.some(x=>x.container===m.container&&x.path===m.path&&x.source===source))g.mounts.push(m)
          if(!b.mounts.length){
            const label=b.volume?'未挂载的卷':source==='镜像拉取'?'镜像凭据':'环境变量'
            if(!g.refs.some(r=>r.label===label&&r.source===source))g.refs.push({label,source})
          }
        }
        return [...groups.values()].sort((a,b)=>a.name.localeCompare(b.name,undefined,{numeric:true}))
      },
      storeSections(){
        const q=this.storeQuery.trim().toLowerCase()
        return [['PVC','持久卷声明','pvc','PVC'],['PVC 模板','卷声明模板','tpl','TPL'],['ConfigMap','配置字典','cm','CM'],['Secret','密钥','secret','SEC']]
          .map(([type,label,kind,icon])=>({type,label,kind,icon,items:this.storeItems.filter(i=>i.type===type&&
            [i.name,i.type,...i.sources,...i.mounts.flatMap(m=>[m.container,m.path])].some(s=>s?.toLowerCase().includes(q)))}))
          .filter(s=>s.items.length)
      },
      storeItem(){
        const items=this.storeSections.flatMap(s=>s.items)
        return items.find(i=>i.key===this.storeKey)||items[0]
      },
      storeGroup(){return this.storeSections.find(s=>s.type===this.storeItem?.type)},
      claim(){
        const i=this.storeItem
        if(i?.type==='PVC 模板')return this.resource.spec.volumeClaimTemplates.find(t=>t.metadata.name===i.name)
        if(i?.type==='PVC')return this.claims.get(i.name)
      },
      claimUsage(){
        if(this.claim?.status?.phase!=='Bound')return
        const row=this.claimStats.get(this.claim.metadata.name)
        if(row?.statsAvailable&&(!row.volumeName||row.volumeName===this.claim.spec.volumeName))return row
      },
      claimPods(){
        const i=this.storeItem
        if(!i?.type.startsWith('PVC'))return []
        return this.allPods.flatMap(p=>(p.spec?.volumes||[]).filter(v=>v.persistentVolumeClaim&&
          (i.type==='PVC'?v.persistentVolumeClaim.claimName===i.name:v.name===i.name))
          .map(v=>({pod:p.metadata.name,node:p.spec.nodeName,name:v.persistentVolumeClaim.claimName})))
          .filter((p,index,rows)=>rows.findIndex(r=>r.pod===p.pod&&r.name===p.name)===index)
      },
      cmMatches(){
        const q=this.cmQuery.trim().toLowerCase()
        return this.cmEntries.filter(e=>e.key.toLowerCase().includes(q))
      },
      cmActive(){return this.cmMatches.find(e=>e.key===this.cmKey)||this.cmMatches[0]},
      cmTokens(){
        const e=this.cmActive
        if(!e)return []
        const text=e.value
        if(e.kind==='binary'||text.length>120000)return [{text}]
        const tokens=[],pattern=/^[ \t]*(#[^\n]*|[A-Za-z0-9_.-]+[ \t]*[:=])|<\/?[\w:.-]+/gm
        let pos=0
        for(const m of text.matchAll(pattern)){
          tokens.push({text:text.slice(pos,m.index)},{text:m[0],tone:m[1]?.startsWith('#')?'comment':'key'})
          pos=m.index+m[0].length
          if(tokens.length>=5000)break
        }
        tokens.push({text:text.slice(pos)})
        return tokens
      },
      cmEntries(){
        const d=this.cmData
        if(!d)return []
        const out=[]
        if(this.cmDialog?.kind==='secrets'){
          for(const [k,v] of Object.entries(d.data||{})){
            let text=null
            try{
              const bin=atob(v||'')
              text=new TextDecoder('utf-8',{fatal:true}).decode(Uint8Array.from(bin,c=>c.charCodeAt(0)))
            }catch{}
            out.push({key:k,value:text??v,kind:text===null?'secret-binary':'data'})
          }
        }else{
          for(const [k,v] of Object.entries(d.data||{}))out.push({key:k,value:v,kind:'data'})
          for(const [k,v] of Object.entries(d.binaryData||{}))out.push({key:k,value:v,kind:'binary'})
        }
        return out.sort((a,b)=>a.key.localeCompare(b.key))
      },
      podEvents(){
        return (this.data.events||[]).filter(e=>e.involvedObject?.uid===this.pod?.metadata.uid)
      },
      podWarnings(){
        return this.podEvents.filter(e=>e.type==='Warning'&&!e.involvedObject.fieldPath).sort((a,b)=>Date.parse(eventStamp(b))-Date.parse(eventStamp(a)))
      },
      conditions(){
        const labels={PodScheduled:'调度',PodReadyToStartContainers:'网络就绪',Initialized:'初始化',ContainersReady:'容器就绪',Ready:'Pod 就绪'}
        const order=Object.keys(labels)
        return (this.pod?.status?.conditions||[]).map(c=>({...c,label:labels[c.type]||c.type}))
          .sort((a,b)=>order.indexOf(a.type)-order.indexOf(b.type))
      },
      containers(){
        const p=this.pod
        if(!p)return []
        const metrics=this.data.podmetrics?.find(m=>m.metadata.name===p.metadata.name)
        const groups=[
          ['containers','containerStatuses','普通容器'],
          ['initContainers','initContainerStatuses','初始化容器'],
          ['ephemeralContainers','ephemeralContainerStatuses','临时容器']
        ]
        return groups.flatMap(([field,statusField,type])=>(p.spec[field]||[]).map(c=>{
          const s=p.status?.[statusField]?.find(i=>i.name===c.name)
          const u=metrics?.containers?.find(i=>i.name===c.name)?.usage
          const t=s?.state?.terminated,r=s?.state?.running
          const state=t?(t.reason||'已退出'):s?.state?.waiting?.reason||(r?'运行中':'等待启动')
          const row={...c,type,running:!!r,sidecar:field==='initContainers'&&c.restartPolicy==='Always',
            last:s?.lastState?.terminated,terminated:t,issue:s?.state?.waiting?.message||t?.message,
            state:r&&!s.ready?'运行中 · 未就绪':state,ready:s?.ready,
            tone:t?(t.exitCode===0?'success':'danger'):r&&s.ready?'success':'warning',
            started:r?.startedAt||t?.startedAt,finished:t?.finishedAt,exitCode:t?.exitCode,
            restarts:s?.restartCount??'—',
            used:{cpu:u?.cpu?quantity(u.cpu)*1000:null,memory:u?.memory?quantity(u.memory)/1048576:null}}
          row.events=timeline(row,this.podEvents.filter(e=>e.involvedObject.fieldPath==='spec.'+field+'{'+c.name+'}'))
          row.warning=row.events.find(e=>e.warn)
          const reason=[state,row.warning?.title,row.issue,row.warning?.message].join(' ')
          row.hint=/OOMKilled/.test(reason)?'检查退出前的内存峰值和内存限制，结合上次日志排查。':
            /ImagePull|ErrImage|InvalidImage/.test(reason)?'核对镜像地址、标签和 imagePullSecrets，检查节点到仓库的网络。':
            /Unhealthy|probe failed/i.test(reason)?'检查探针路径、端口、超时和应用启动耗时。':
            /CrashLoopBackOff|BackOff/.test(reason)?'查看上次退出码和上次日志，核对启动命令及挂载配置。':
            /FailedMount|CreateContainerConfigError/.test(reason)?'检查挂载路径及关联的 ConfigMap、Secret 和 PVC。':''
          return row
        })).sort((a,b)=>Number(a.tone==='success')-Number(b.tone==='success'))
      }
    },
    watch:{
      'pod.metadata.uid'(){this.vm=null;this.vmError='';delete this.errors.podmetrics;this.loadVM()},
      minutes(){this.vm=null;this.loadVM()},
      tab(v){
        this.$nextTick(this.positionTab)
        if(v==='run')this.loadVM()
        if(v==='svc')this.loadServices()
        if(v==='bindings')this.loadClaims()
      }
    },
    mounted(){
      this.tabObserver=new ResizeObserver(this.positionTab)
      this.$el.querySelectorAll('.kr-tab').forEach(label=>this.tabObserver.observe(label.parentElement))
      this.positionTab()
      window.addEventListener("pagehide",this.stopFeeds)
      this.timer=setInterval(this.sample,20000)
      this.vmTimer=setInterval(()=>{if(!this.vmBusy&&!document.hidden)this.loadVM()},60000)
      this.reload()
    },
    beforeUnmount(){
      this.tabObserver.disconnect()
      window.removeEventListener("pagehide",this.stopFeeds)
      this.imageEdit?.request?.abort()
      this.vmID++;clearInterval(this.vmTimer)
      this.disposed=true
      this.loadId++
      this.stopFeeds()
      clearInterval(this.timer)
    },
    methods:{
      async loadServices(){
        const ns=this.resource.metadata.namespace,seq=++this.svcSeq
        this.svcBusy=true
        try{
          const [services,slices]=await Promise.allSettled(['services','endpointslices'].map(key=>call(this.cluster,'/'+key,{ns})))
          if(this.disposed||seq!==this.svcSeq)return
          if(services.status==='fulfilled'){
            this.data.services=services.value.items.filter(s=>s.metadata.namespace===ns)
            delete this.errors.services
          }else this.errors.services=services.reason.message
          this.slices=slices.value?.items
          this.svcError=slices.reason?.message||''
        }finally{if(seq===this.svcSeq)this.svcBusy=false}
      },
      showRuntime(pod){
        this.podQuery=''
        this.version=''
        this.selected=pod.metadata.uid
        this.tab='run'
        this.$nextTick(()=>this.$el.querySelector('.kr-runtime .kr-pod.on')?.scrollIntoView({block:'nearest'}))
      },
      positionTab(){
        const active=this.$el.querySelector('.el-tabs__item.is-active')
        const nav=active?.closest('.el-tabs__nav')
        if(!nav||!active.offsetWidth)return
        nav.style.setProperty('--kr-left',active.offsetLeft+'px')
        nav.style.setProperty('--kr-width',active.offsetWidth+'px')
      },
      editImage(){
        const {metadata,spec}=this.resource
        const choices=['containers','initContainers'].flatMap(field=>
          (spec.template.spec[field]||[]).map((c,index)=>({
            field,index,container:c.name,previous:c.image,
            label:(field==='containers'?'普通容器':c.restartPolicy==='Always'?'边车容器':'初始化容器')+' · '+c.name
          })))
        this.imageEdit={choices,pick:0,image:'',registries:null,registry:null,options:[],tag:'',notice:'',fetching:false,uid:metadata.uid,version:metadata.resourceVersion,busy:false,review:false,error:''}
        this.loadImageTags(true)
      },
      async loadImageTags(reset=false,refresh=false){
        const e=this.imageEdit
        e.request?.abort()
        const req=Vue.markRaw(new AbortController())
        e.request=req
        const current=()=>this.imageEdit===e&&!req.signal.aborted
        const ref=imageParts(e.choices[e.pick].previous)
        if(reset||(!refresh&&e.tag))e.image=''
        e.options=[];e.tag='';e.notice='';e.error='';e.fetching=true
        try{
          if(!e.registries||refresh){
            const rows=[]
            for(let page=1;;page++){
              const d=await registryGet('',{page,page_size:100},req.signal)
              if(!current())return
              rows.push(...(d.list||[]))
              if(!d.list?.length||rows.length>=d.total)break
            }
            e.registries=rows.flatMap(r=>{
              try{
                const url=new URL(r.url.includes('://')?r.url:(r.insecure?'http://':'https://')+r.url)
                return [{id:r.id,name:r.name,host:registryKey(url.host)}]
              }catch{return []}
            })
            if(!e.registries.some(r=>r.id===e.registry))e.registry=null
          }
          if(reset||!e.registry)e.registry=e.registries.find(r=>r.host===ref.host)?.id
          const conn=e.registries.find(r=>r.id===e.registry)
          if(!conn){
            e.notice=e.registries.length?'未匹配到 '+ref.host+'，可选择其他仓库或手动填写。':'请先在「镜像仓库」添加连接，或直接填写新镜像。'
            return
          }
          if(!ref.repo.split('/').every(segment=>/^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*$/.test(segment))){
            e.notice='无法识别当前镜像路径，请手动填写。'
            return
          }
          e.base=conn.host===ref.host?ref.base:conn.host+'/'+ref.repo
          const d=await registryGet('/'+conn.id+'/tags',{name:ref.repo},req.signal)
          if(!current())return
          const sorted=(d.tags||[]).slice().sort(new Intl.Collator('en',{numeric:true}).compare).reverse()
          e.options=Vue.markRaw(sorted.map(tag=>({label:tag,value:tag})))
          if(!sorted.length)e.notice='仓库中没有可选标签，可手动填写。'
        }catch(err){
          if(current())e.notice=(err.response?.data?.message||err.message)+'，可手动填写。'
        }finally{if(current())e.fetching=false}
      },
      chooseTag(tag){
        const e=this.imageEdit
        e.image=tag?e.base+':'+tag:''
        e.error=''
      },
      async submitImage(){
        const e=this.imageEdit
        if(!e||e.busy)return
        const m=this.resource.metadata,target=e.choices[e.pick],preview=!e.review
        if(m.uid!==e.uid||m.resourceVersion!==e.version){e.error='控制器已更新，请关闭弹窗后重新选择容器';return}
        e.busy=true;e.error=''
        try{
          await call(this.cluster,'/'+this.kind+'/'+m.namespace+'/'+m.name+'/image',{},'patch',{
            uid:e.uid,version:e.version,field:target.field,index:target.index,container:target.container,
            previous:target.previous,image:e.image.trim(),preview
          })
          if(this.disposed)return
          if(preview){e.review=true;return}
          e.request?.abort()
          this.imageEdit=null
          ElMessage.success('镜像更新已提交')
          if(!this.resource.spec.paused&&this.resource.spec.updateStrategy?.type!=='OnDelete'&&!this.resource.spec.updateStrategy?.rollingUpdate?.partition)
            this.$emit('track',{kind:this.kind,targets:[this.resource]})
        }catch(err){e.error=err.message;e.review=false}
        finally{e.busy=false}
      },
      nextIssue(){
        this.selected=this.unhealthy[(this.unhealthy.indexOf(this.pod)+1)%this.unhealthy.length].metadata.uid
        this.$nextTick(()=>this.$el.querySelector('.kr-pod.on')?.scrollIntoView({block:'nearest'}))
      },
      async loadVM(){
        const id=++this.vmID
        if(this.disposed||!this.pod||this.tab!=='run'){this.vmBusy=false;return}
        const {namespace:ns,name}=this.pod.metadata
        this.vmBusy=true
        try{
          const result=await call(this.cluster,'/vmhistory',{ns,name,minutes:this.minutes})
          if(this.vmID!==id)return
          this.vm=result
          this.vmError=''
        }catch(e){if(this.vmID===id){this.vm=null;this.vmError=awaitingSample(e)?'':e.message}}
        finally{if(this.vmID===id)this.vmBusy=false}
      },
      historyRows(key,c){
        const created=Date.parse(this.pod.metadata.creationTimestamp)
        return (this.vm?.[key]?.find(r=>r.metric.container===c.name)?.values||[]).filter(([t])=>!Number.isFinite(created)||t*1000>=created)
      },
      async sample(){
        if(!this.pod||this.tab!=='run'||document.hidden||this.sampling||this.loading)return
        this.sampling=true
        const {name,namespace:ns,uid}=this.pod.metadata
        try{
          const metric=await call(this.cluster,'/podmetrics',{ns,name})
          if(uid!==this.pod?.metadata.uid||metric.metadata?.name!==name)return
          this.data.podmetrics=[...(this.data.podmetrics||[]).filter(m=>m.metadata.name!==name),metric]
          delete this.errors.podmetrics

        }catch(e){
          if(uid!==this.pod?.metadata.uid)return
          if(awaitingSample(e)){
            delete this.errors.podmetrics
            this.data.podmetrics=(this.data.podmetrics||[]).filter(m=>m.metadata.name!==name)
          }else this.errors.podmetrics=e.message
        }
        finally{this.sampling=false}
      },
      stopFeeds(){
        for(const f of Object.values(this.feeds)){
          clearTimeout(f.retry)
          f.source?.close()
        }
        this.feeds={}
      },
      async subscribe(k,id){
        if(this.disposed||id!==this.loadId)return
        const {namespace:ns,name,uid}=this.resource.metadata
        const controller=k===this.kind
        this.feeds[k]={state:'connecting'}
        const f=this.feeds[k]
        const retry=(message,delay=5000)=>{
          if(this.feeds[k]!==f||f.retry)return
          f.source?.close()
          f.state='retry'
          f.message=message
          f.retry=setTimeout(()=>this.subscribe(k,id),delay)
        }
        try{
          const list=await call(this.cluster,'/'+k,{ns})
          if(this.feeds[k]!==f)return
          const items=list.items.filter(r=>r.metadata.namespace===ns)
          delete this.errors[k]
          if(controller){
            const current=items.find(r=>r.metadata.uid===uid)
            if(!current&&list.metadata?.resourceVersion){this.$emit('sync',null);return}
            if(current)this.$emit('sync',current)
          }else this.data[k]=items
          const rv=list.metadata?.resourceVersion
          if(!rv){retry('未返回资源版本');return}
          const args=new URLSearchParams({ns,name:controller?name:"",rv,resource:k,rev:this.cluster.revision})
          const es=Vue.markRaw(new EventSource('/api/k8s/'+this.cluster.id+'/watch/stream?'+args))
          f.source=es
          es.addEventListener('connected',()=>{f.state='live'})
          es.addEventListener('delta',e=>{
            if(this.feeds[k]!==f||f.retry)return
            const {type,object:r}=JSON.parse(e.data)
            if(r?.metadata?.namespace!==ns||!r.metadata.uid)return
            const removed=type==='DELETED'
            if(controller){
              if(r.metadata.uid===uid)this.$emit('sync',removed?null:r)
              return
            }
            const rows=this.data[k]
            const index=rows.findIndex(x=>x.metadata.uid===r.metadata.uid)
            if(removed){
              if(index>=0)rows.splice(index,1)
              if(k===this.history&&this.version===r.metadata.uid)this.version=null
            }else if(index<0)rows.push(r)
            else rows[index]=r
          })
          es.addEventListener('fault',e=>retry(JSON.parse(e.data)))
          es.addEventListener('ended',()=>retry('重新同步',1000))
          es.onerror=()=>retry('连接中断')
        }catch(e){
          if(this.feeds[k]===f)this.errors[k]=e.message
          retry(e.message)
        }
      },
      async reload(){
        if(this.disposed)return
        this.stopFeeds()
        const ns=this.resource.metadata.namespace
        this.errors={}
        const requestId=++this.loadId
        await Promise.all([this.kind,this.history,'events','pods','services','ingresses','podmetrics'].map(async k=>{
          if([this.kind,this.history,'events','pods'].includes(k))return this.subscribe(k,requestId)
          try{
            const items=(await call(this.cluster,'/'+k,{ns})).items.filter(r=>r.metadata.namespace===ns)
            if(requestId===this.loadId)this.data[k]=items
          }
          catch(e){if(requestId===this.loadId&&!(k==='podmetrics'&&awaitingSample(e)))this.errors[k]=e.message}
        }))
        if(requestId===this.loadId)this.loading=false
      },
      async rollback(v){
        if(this.rolling)return
        const revision=rev(v)
        if(!revision){ElMessage.warning('该历史版本缺少修订号，无法切换');return}
        const m=this.resource.metadata
        const request=preview=>call(this.cluster,'/'+this.kind+'/'+m.namespace+'/'+m.name+'/rollback',{},'patch',{version:m.resourceVersion,uid:m.uid,revision,preview})
        this.rolling=v.metadata.uid
        try{await request(true)}catch(e){this.rolling='';ElMessage.error(e.message);return}
        try{
          await ElMessageBox.confirm(
            '将把 '+this.resource.metadata.name+' 的 Pod 模板切换回版本 #'+revision+'（'+v.metadata.name+'）。仅恢复模板，外部配置和数据不会恢复。OnDelete 策略需手动替换旧 Pod。',
            '切换历史版本',
            {type:'warning',confirmButtonText:'确认切换',cancelButtonText:'取消'}
          )
        }catch(e){this.rolling='';return}
        this.rolling=v.metadata.uid
        try{
          await request(false)
          this.$emit('track',{kind:this.kind,targets:[this.resource]})
          ElMessage.success('已提交切换请求，请核对发布状态')
          this.version=v.metadata.uid
          this.selected=''
          setTimeout(()=>{if(this.rolling==='')this.reload()},1500)
          setTimeout(()=>{if(this.rolling==='')this.reload()},5000)
        }catch(e){
          ElMessage.error((e&&e.message)||'切换历史版本失败')
        }finally{
          this.rolling=''
        }
      },
      podTone(p){
        if(p.metadata.deletionTimestamp)return 'warn'
        const phase=p.status?.phase
        if(phase==='Running')return p.status?.conditions?.some(c=>c.type==='Ready'&&c.status==='True')?'ok':'warn'
        if(phase==='Succeeded')return 'ok'
        if(phase==='Failed')return 'err'
        return 'warn'
      },
      restartsOf(p){
        return (p.status?.containerStatuses||[]).reduce((n,c)=>n+(c.restartCount||0),0)
      },
      matches(p,r){
        return this.deploy?owns(p,r):[r.metadata.name,r.metadata.name.split('-').pop()].includes(p.metadata.labels?.['controller-revision-hash'])
      },
      fmt:window.KubeMonitorUtil.fmtUnit,rev,date,status,
      ago(v){
        if(!v)return '—'
        const t=new Date(v).getTime()
        if(!Number.isFinite(t))return '—'
        const s=Math.max(0,(Date.now()-t)/1000)
        if(s<60)return '刚刚'
        if(s<3600)return Math.floor(s/60)+' 分钟前'
        if(s<86400)return Math.floor(s/3600)+' 小时前'
        if(s<86400*30)return Math.floor(s/86400)+' 天前'
        return new Date(v).toLocaleDateString()
      },
      images(v){
        const spec=v.spec?.template?.spec||v.data?.spec?.template?.spec
        return [...new Set([...(spec?.containers||[]),...(spec?.initContainers||[])].map(c=>c.image).filter(Boolean))]
      },
      shortImage(img){const s=String(img||''),i=s.lastIndexOf('/');return i<0?s:s.slice(i+1)},
      storeBytes:window.KubeMonitorUtil.bytes,
      mountReadonly(m){
        const v=this.pod?.spec.volumes?.find(v=>v.name===m.name)
        return !!(m.readOnly||v?.persistentVolumeClaim?.readOnly||v?.configMap||v?.secret||v?.projected||v?.downwardAPI||v?.csi?.readOnly||v?.nfs?.readOnly)
      },
      resourceSize(key,raw){
        if(raw==null)return '未设置'
        const n=quantity(raw)
        return Number.isFinite(n)?(key==='cpu'?window.KubeMonitorUtil.cores(n):this.storeBytes(n)):raw
      },
      storageSize(raw){
        const n=quantity(raw)
        return Number.isFinite(n)?this.storeBytes(n):raw||'—'
      },
      claimPhase(name){
        const pvc=this.claims.get(name)
        if(!pvc)return this.claimBusy?'读取中':this.claimError?'读取失败':'未找到'
        if(pvc.metadata.deletionTimestamp)return '删除中'
        const phase=pvc.status?.phase
        return ({Bound:'已绑定',Pending:'待绑定',Lost:'已丢失'})[phase]||phase||'未知'
      },
      async loadClaims(){
        if(!this.storeItems.some(i=>i.type.startsWith('PVC')))return
        const seq=++this.claimSeq,ns=this.resource.metadata.namespace
        this.claimBusy=true
        this.statsBusy=false
        this.claimError=false
        this.claimStats=new Map()
        try{
          const list=await call(this.cluster,'/persistentvolumeclaims',{ns})
          if(this.disposed||seq!==this.claimSeq)return
          this.claims=new Map((list.items||[]).filter(p=>p.metadata.namespace===ns).map(p=>[p.metadata.name,p]))
        }catch{
          if(seq===this.claimSeq){this.claims=new Map();this.claimError=true}
          return
        }finally{if(seq===this.claimSeq)this.claimBusy=false}
        if(!this.storeItems.some(i=>i.type==='PVC 模板'||(i.type==='PVC'&&this.claims.get(i.name)?.status?.phase==='Bound')))return
        this.statsBusy=true
        try{
          const data=await call(this.cluster,'/monitor/metrics',{view:'pvc'})
          if(!this.disposed&&seq===this.claimSeq)this.claimStats=new Map((data.pvcs||[]).filter(p=>p.namespace===ns).map(p=>[p.name,p]))
        }catch{/* 监控未安装时仍可查看声明和挂载关系 */}
        finally{if(seq===this.claimSeq)this.statsBusy=false}
      },
      async openStoreItem(item,type){
        const name=item.name
        const kind=type==='Secret'?'secrets':'configmaps'
        this.cmKey=this.cmQuery=""
        this.cmDialog={name,kind,sources:item.sources.slice()}
        this.cmData=null;this.cmError='';this.cmLoading=true
        try{
          const ns=this.resource.metadata.namespace
          let found
          if(kind==='secrets'){
            const list=await call(this.cluster,'/secrets',{ns})
            found=(list.items||[]).find(x=>x.metadata.name===name)
          }else{
            found=await call(this.cluster,'/configmaps',{ns,name})
          }
          if(this.cmDialog?.name!==name)return
          if(!found)throw Error('命名空间内未找到该 '+(kind==='secrets'?'Secret':'ConfigMap')+'，可能已被删除或改名')
          this.cmData=found
        }catch(e){
          if(this.cmDialog?.name===name)this.cmError=e.message
        }finally{
          if(this.cmDialog?.name===name)this.cmLoading=false
        }
      },
      copyText(text,okMsg){
        if(window.copyText){window.copyText(text,okMsg);return}
        navigator.clipboard?.writeText(text).then(()=>ElMessage.success(okMsg||'复制成功'),()=>ElMessage.error('复制失败'))
      },
    },
    template:`
    <div class="kw-main kr">
      <header><el-button @click="$emit('back')">← 返回列表</el-button><div><small>{{cluster.name}} / {{resource.metadata.namespace}} / {{kinds[kind]}}</small><h2>{{resource.metadata.name}}</h2></div>
        <small v-if="Object.values(feeds).some(f=>f.state==='retry')" :data-infra-value="Object.values(feeds).map(f=>f.message).filter(Boolean).join(' · ')">状态同步重试中</small>
        <small v-else-if="Object.values(feeds).filter(f=>f.state==='live').length===4" style="color:#91f5d0">● 实时同步</small>
        <small v-else>连接中…</small>
        <el-tag>就绪 {{status(resource,kind)}}</el-tag>
        <el-button class="kr-edit-image" @click="editImage">替换镜像</el-button>
        <el-button v-if="kind!=='daemonsets'" @click="$emit('change',resource,'scale')">扩缩容</el-button>
        <el-button type="primary" :disabled="resource.spec.paused||resource.spec.updateStrategy?.type==='OnDelete'" @click="$emit('change',resource,'restart')">滚动重启</el-button>
      </header>
      <el-alert v-if="trackInfo" :title="trackInfo" :closable="false"/>
      <div class="kr-warnings" v-if="Object.keys(errors).length">
        <el-button size="small" @click="reload">重新读取关联资源</el-button>
        <el-alert v-for="(msg,k) in errors" :key="k" type="warning" :closable="false" :title="(kinds[k]||({replicasets:'副本集',controllerrevisions:'版本历史',podmetrics:'容器用量'})[k])+' · '+msg"/>
      </div>
      <el-tabs v-model="tab">
        <el-tab-pane class="kr-runtime" label="运行时" name="run">
          <template #label><work-tab icon="M2 12h5l3-8 4 16 3-8h5">运行时</work-tab></template>
          <div class="kr-grid">
            <section class="kr-rail kr-rail-history"><h3>历史版本 <em>{{versions.length}}</em></h3>
                <button class="kr-all" :class="{on:!currentVersion}" @click="version=selected=''">
                  <span>全部版本</span><small>{{allPods.length}} 个 Pod</small>
                </button>
                <div class="kr-list kr-timeline">
                  <div v-for="v in versions" :key="v.metadata.uid" class="kr-tl" :class="{on:currentVersion===v.metadata.uid,live:activeVersions.has(v.metadata.uid)}" role="button" tabindex="0" :aria-label="'查看版本 #'+(rev(v)||'')" @click="version=v.metadata.uid;selected=''" @keydown.enter.prevent="version=v.metadata.uid;selected=''" @keydown.space.prevent="version=v.metadata.uid;selected=''">
                    <span class="kr-tl-dot"></span>
                    <div class="kr-tl-card">
                      <div class="kr-tl-top">
                        <span class="kr-tl-rev">#{{rev(v)||'—'}}</span>
                        <strong :data-infra-value="v.metadata.name">{{v.metadata.name}}</strong>
                      </div>
                      <div class="kr-tl-meta">
                        <span :data-infra-value="date(v.metadata.creationTimestamp)">{{ago(v.metadata.creationTimestamp)}}创建</span>
                        <code v-for="img in images(v)" :key="img" :data-infra-tip="img"
                          role="button" tabindex="0" :aria-label="'复制完整镜像地址 '+img"
                          @click.stop @dblclick.stop.prevent="copyText(img,'已复制完整镜像地址')"
                          @keydown.enter.stop.prevent="copyText(img,'已复制完整镜像地址')"
                          @keydown.space.stop.prevent="copyText(img,'已复制完整镜像地址')">{{shortImage(img)}}</code>
                      </div>
                      <div v-if="deploy" class="kr-tl-metrics">
                        <span><small>期望</small><b>{{v.spec.replicas??0}}</b></span>
                        <span><small>当前</small><b>{{v.status?.replicas||0}}</b></span>
                        <span><small>就绪</small><b>{{v.status?.readyReplicas||0}}</b></span>
                      </div>
                      <div class="kr-tl-foot">
                        <div class="kr-tl-state">
                          <span v-if="activeVersions.has(v.metadata.uid)" class="kr-tl-live"><i></i>当前在用</span>
                          <span v-else class="kr-tl-idle">历史版本</span>
                          <span class="kr-tl-tip">{{currentVersion===v.metadata.uid?'正在查看':'查看 Pod'}}</span>
                        </div>
                        <button v-if="!activeVersions.has(v.metadata.uid)" type="button" class="kr-tl-rollback" :disabled="!!rolling" @click.stop="rollback(v)">{{rolling===v.metadata.uid?'切换中…':'切换到此版本'}}</button>
                      </div>
                    </div>
                  </div>
                  <p v-if="!versions.length" class="kr-rail-empty">{{loading?'加载中…':'暂无历史版本'}}</p>
                </div>
              </section>
              <section class="kr-rail kr-rail-pods"><h3>容器组 <em>{{pods.length}}{{podQuery.trim()?' / '+versionPods.length:''}}</em></h3>
                <input class="kr-pod-search" type="search" v-model="podQuery" placeholder="搜索 Pod、IP 或节点" aria-label="过滤容器组" @keydown.esc.stop="podQuery=''"/>
                <button v-if="unhealthy.length" @click="nextIssue">未就绪 {{unhealthy.length}} · 定位下一项 ↓</button>
                <div class="kr-list kr-pod-list" :key="currentVersion">
                  <button v-for="p in pods" :key="p.metadata.uid" type="button" class="kr-pod" :class="[podTone(p),{on:p===pod}]" :aria-pressed="p===pod" @click="selected=p.metadata.uid">
                    <span class="kr-pod-dot"></span>
                    <span class="kr-pod-body">
                      <strong :data-infra-value="p.metadata.name">{{p.metadata.name}}</strong>
                      <span class="kr-pod-meta">
                        <em>{{status(p,'pods')}}</em>
                        <code>{{p.status?.podIP||'—'}}</code>
                        <i v-if="restartsOf(p)" class="kr-pod-restarts" :data-infra-tip="'容器累计重启 '+restartsOf(p)+' 次'">↻ {{restartsOf(p)}}</i>
                      </span>
                      <span class="kr-pod-node">{{p.spec.nodeName||'待调度'}}</span>
                    </span>
                  </button>
                  <p v-if="!pods.length" class="kr-pod-empty">{{loading?'加载中…':podQuery.trim()?'没有匹配的 Pod':'未找到关联 Pod'}}</p>
                </div>
              </section>
            <div class="kr-detail">
            <div v-if="pod" :key="pod.metadata.uid" class="kr-focus">
              <section>
                <header><h3>{{pod.metadata.name}} <em>{{status(pod,'pods')}}</em></h3><el-button @click="$emit('pod',pod)">Pod 详情</el-button><el-button type="danger" plain :disabled="!!pod.metadata.deletionTimestamp" @click="$emit('change',pod,'delete')">删除 Pod</el-button></header>
                <div class="kr-facts">
                  <div>所在节点<b>{{pod.spec.nodeName||'待调度'}}</b></div><div>节点 IP<b>{{pod.status?.hostIP||'—'}}</b></div>
                  <div>Pod IP<b>{{pod.status?.podIP||'—'}}</b></div><div>启动时间<b>{{date(pod.status?.startTime)}}</b></div>
                </div>
                <div v-if="kind==='statefulsets'" class="kr-image-line">
                  <code>{{pod.metadata.name}}.{{resource.spec.serviceName}}.{{resource.metadata.namespace}}.svc</code>
                  <span v-for="v in pod.spec.volumes?.filter(x=>x.persistentVolumeClaim)">PVC · {{v.persistentVolumeClaim.claimName}}</span>
                </div>
                <div v-for="e in podWarnings.slice(0,2)" class="kr-issue"><b>{{e.reason}}</b> · {{e.message}}</div>
                <div v-for="c in conditions.filter(x=>x.status!=='True'&&x.message&&x.type!=='ContainersReady')" class="kr-issue">{{c.reason}} · {{c.message}}</div>
                <div class="kr-steps" v-if="conditions.some(c=>c.status!=='True')">
                  <span v-for="c in conditions" :key="c.type" :class="{ok:c.status==='True'}" :data-infra-value="[c.type,c.status,c.message].join(' · ')">
                    {{c.status==='True'?'✓':c.status==='False'?'×':'?'}} {{c.label}}
                  </span>
                </div>
              </section>
              <div class="kr-containers">
                <div class="kr-diag-head">
                  <b>容器诊断 · {{containers.length}}</b>
                  <small v-if="vm?.found">{{vm.source}} · 橙线标记异常时间</small>
                  <el-radio-group v-if="vm?.found" v-model="minutes" size="small">
                    <el-radio-button :label="15">15 分钟</el-radio-button><el-radio-button :label="60">1 小时</el-radio-button><el-radio-button :label="360">6 小时</el-radio-button>
                  </el-radio-group>
                  <el-button size="small" link :loading="vmBusy" @click="loadVM">刷新监控</el-button>
                </div>
                <div class="kr-rows">
                  <div v-if="vmError" class="kr-issue">{{vmError}}</div>
                  <div v-else-if="vm?.found===false" class="kr-vm-help">未检测到历史监控服务　<el-button size="small" @click="$emit('monitor')">前往集群套件</el-button></div>
                  <article v-for="c in containers" :key="c.name">
                    <header>
                      <strong><em :class="{init:c.type==='初始化容器',temp:c.type==='临时容器'}">{{c.type}}{{c.sidecar?' · Sidecar':''}}</em>{{c.name}}</strong>
                      <span v-if="c.used.cpu!=null||c.used.memory!=null">CPU <b>{{fmt(c.used.cpu,'m')}}</b>　内存 <b>{{fmt(c.used.memory,'MiB')}}</b></span>
                      <span>重启 {{c.restarts}}</span>
                      <el-tag :type="c.tone">{{c.state}}</el-tag>
                      <span class="kr-row-actions">
                        <env-view :key="pod.metadata.uid" :container="c" :owner="pod.metadata.name"/>
                        <el-button size="small" @click="$emit('pod',pod,c.name)">日志</el-button>
                        <el-button size="small" type="primary" plain :disabled="!c.running" @click="$emit('exec',pod,c.name)">终端</el-button>
                        <el-button size="small" :disabled="!c.running" @click="$emit('files',pod,c.name)">文件</el-button>
                      </span>
                    </header>
                    <div class="kr-issue" v-if="c.issue||c.warning">
                      <b>{{c.issue?'当前异常':'最近异常 · '+c.warning.title}}</b>　{{c.issue}}
                      <time v-if="!c.issue">{{date(c.warning.time)}}</time>
                      <div v-if="c.hint">{{c.hint}}</div>
                    </div>
                    <div class="kr-evidence">
                      <div class="kr-incident-list">
                        <b>容器时间线</b>
                        <div v-for="e in c.events" :class="{warn:e.warn}">
                          <time :data-infra-value="date(e.time)">{{date(e.time)}}</time>
                          <b>{{e.title}} {{e.count>1?'× '+e.count:''}}</b>
                          <small v-if="e.message!==c.name">{{e.message}}</small>
                        </div>
                        <p v-if="!c.events.length">暂无容器级事件</p>
                      </div>
                      <template v-if="vm?.found">
                        <template v-for="m in ['cpu','memory']" :key="m">
                          <history-plot v-if="historyRows(m,c).length" :events="c.events" :rows="historyRows(m,c)" :end="vm.end" :minutes="minutes" :step="vm.step" :label="m==='cpu'?'CPU':'工作集内存'" :unit="m==='cpu'?'m':'MiB'" :color="m==='cpu'?'#009e89':'#4b67d9'"/>
                        </template>
                      </template>
                    </div>
                    <details class="kr-spec">
                      <summary><b>配置与资源</b><code>{{c.image}}</code><span>{{(c.volumeMounts?.length||0)+(c.volumeDevices?.length||0)}} 个挂载</span></summary>
                      <div class="krs-grid">
                        <div class="krs-base">
                          <div class="krs-head">资源配额</div>
                          <div class="krs-quota"><small>资源</small><small>请求</small><small>限制</small>
                            <template v-for="(label,key) in {cpu:'CPU',memory:'内存'}" :key="key">
                              <b>{{label}}</b>
                              <span v-for="scope in ['requests','limits']" :key="scope">{{resourceSize(key,c.resources?.[scope]?.[key])}}</span>
                            </template>
                          </div>
                          <div class="krs-info"><small>拉取策略</small><span>{{c.imagePullPolicy||'—'}}</span></div>
                          <div class="krs-info"><small>容器端口</small><div><em v-for="port in c.ports" :key="port.containerPort+port.protocol">{{port.containerPort}} / {{port.protocol||'TCP'}} {{port.name}}</em><span v-if="!c.ports?.length">未声明</span></div></div>
                          <template v-for="(probe,title) in {就绪:c.readinessProbe,存活:c.livenessProbe,启动:c.startupProbe}">
                            <div v-if="probe" class="krs-info"><small>{{title}}探针</small><span>{{probe.httpGet?('HTTP '+(probe.httpGet.path||'/')+' · '+probe.httpGet.port):probe.tcpSocket?'TCP '+probe.tcpSocket.port:probe.exec?'Exec':'gRPC '+probe.grpc?.port}} · 每 {{probe.periodSeconds??10}} 秒</span></div>
                          </template>
                        </div>
                        <div v-if="c.volumeMounts?.length||c.volumeDevices?.length" class="krs-volumes">
                          <div class="krs-head">存储挂载</div>
                          <div class="krs-mount"><small>卷名</small><small>容器路径</small><small>权限</small></div>
                          <div class="krs-mount" v-for="v in [...(c.volumeMounts||[]),...(c.volumeDevices||[])]" :key="v.mountPath||v.devicePath">
                            <b>{{v.name}}</b>
                            <div><code>{{v.mountPath||v.devicePath}}</code><small v-if="v.subPath||v.subPathExpr">子路径 · {{v.subPath||v.subPathExpr}}</small><small v-if="v.devicePath">块设备</small></div>
                            <span class="kst-state" :class="{bound:!mountReadonly(v)}">{{mountReadonly(v)?'只读':'读写'}}</span>
                          </div>
                        </div>
                      </div>
                    </details>
                  </article>
                </div>
              </div>
            </div>
            <section v-else-if="podQuery.trim()"><el-empty description="没有匹配的容器组"><el-button @click="podQuery=''">清空筛选</el-button></el-empty></section>
            <section v-else><el-empty :description="loading?'正在加载容器组…':'当前版本没有关联 Pod'"/><el-button v-if="currentVersion" @click="version=selected=''">查看全部版本</el-button></section>
            </div>
          </div>
        </el-tab-pane>
        <el-tab-pane label="服务" name="svc">
          <template #label><work-tab icon="M8 3h8v6H8zM3 16h7v5H3zM14 16h7v5h-7zM12 9v4M6.5 16v-3h11v3" :count="services.length">服务</work-tab></template>
          <service-view v-if="service&&tab==='svc'" :key="service.metadata.uid" :services="services" :service="service" :slices="slices" :pending="svcBusy" :error="svcError" :pods="allPods"
            @select="serviceID=$event" @refresh="loadServices" @runtime="showRuntime">
            <slot name="serviceActions" :service="service" :refresh="loadServices" :pods="data.pods||[]"/>
          </service-view>
          <el-empty v-else description="未找到匹配 Pod 模板标签的服务"/>
        </el-tab-pane>
        <el-tab-pane label="应用路由" name="routes">
          <template #label><work-tab icon="M4 20v-5a3 3 0 013-3h10a3 3 0 003-3V4m-4 4 4-4 3 4M4 4v3m16 10v3" :count="routes.length">应用路由</work-tab></template>
          <el-table :data="routes"><el-table-column label="关联" width="110"><template #default="{row}"><el-button link type="primary" @click="$emit('tools','ingresses',data.ingresses.find(i=>i.metadata.name===row.name))">路由详情 ↗</el-button></template></el-table-column><el-table-column prop="name" label="Ingress"/><el-table-column prop="host" label="域名"/><el-table-column prop="path" label="路径"/><el-table-column prop="target" label="目标服务"/></el-table>
        </el-tab-pane>
        <el-tab-pane label="配置与存储" name="bindings">
          <template #label><work-tab icon="M3 4h18v7H3zM3 13h18v7H3zM7 7.5h2M7 16.5h2" :count="storeItems.length">配置与存储</work-tab></template>
          <div v-if="storeItems.length" class="kr-store-tab">
            <section class="kr-rail">
              <el-input v-model="storeQuery" clearable placeholder="搜索资源、容器或路径"/>
              <div class="kr-list">
                <div v-for="s in storeSections" :key="s.type">
                  <div class="kst-group"><span class="kr-store-ico" :class="s.kind">{{s.icon}}</span>{{s.label}} · {{s.items.length}}</div>
                  <button v-for="i in s.items" :key="i.key" :class="{on:i===storeItem}" :aria-pressed="i===storeItem" @click="storeKey=i.key">
                    <b>{{i.name}}</b>
                    <small v-if="s.kind==='pvc'"><span :class="{bound:claimPhase(i.name)==='已绑定'}">{{claimPhase(i.name)}}</span> · {{storageSize(claims.get(i.name)?.status?.capacity?.storage||claims.get(i.name)?.spec?.resources?.requests?.storage)}} · {{i.mounts.length}} 处挂载</small>
                    <small v-else>{{i.mounts.length}} 处挂载<span v-if="i.refs.length"> · {{i.refs.length}} 项引用</span></small>
                  </button>
                </div>
              </div>
            </section>
            <div v-if="storeItem" :key="storeItem.key" class="kst-detail">
              <section>
                <div class="kst-head">
                  <span class="kr-store-ico" :class="storeGroup.kind">{{storeGroup.icon}}</span>
                  <div class="kr-store-name"><strong>{{storeItem.name}}</strong><small>{{resource.metadata.namespace}} / {{storeItem.type}}</small></div>
                  <template v-if="storeItem.type.startsWith('PVC')">
                    <span v-if="storeItem.type==='PVC'" class="kst-state" :class="{bound:claimPhase(storeItem.name)==='已绑定'}">{{claimPhase(storeItem.name)}}</span>
                    <el-button size="small" :loading="claimBusy" @click="loadClaims">刷新</el-button>
                  </template>
                  <el-button v-else type="primary" plain size="small" @click="openStoreItem(storeItem,storeItem.type)">{{storeItem.type==='Secret'?'查看密钥':'查看配置'}}</el-button>
                </div>
                <template v-if="claim">
                  <div class="kst-metrics">
                    <div><small>申请容量</small><b>{{storageSize(claim.spec.resources?.requests?.storage)}}</b></div>
                    <template v-if="storeItem.type==='PVC'">
                      <div><small>绑定容量</small><b>{{storageSize(claim.status?.capacity?.storage)}}</b></div>
                      <div><small>已用空间</small><b>{{storeBytes(claimUsage?.usedBytes)}}</b></div>
                      <div><small>可用空间</small><b>{{storeBytes(claimUsage?.availableBytes)}}</b></div>
                    </template>
                  </div>
                  <div v-if="claimUsage" class="kst-usage">
                    <small>使用率</small><div><i :style="{width:Math.min(100,claimUsage.usedPct)+'%',background:claimUsage.usedPct>=90?'#e48141':''}"></i></div>
                    <b>{{Number(claimUsage.usedPct.toFixed(1))}}%</b>
                  </div>
                  <small v-else-if="storeItem.type==='PVC'">{{claim.status?.phase==='Bound'?(statsBusy?'正在获取用量…':'暂无用量采样'):'尚无可用的卷统计'}}</small>
                  <dl class="kst-info">
                    <div><dt>存储类</dt><dd>{{claim.spec.storageClassName===''?'无':claim.spec.storageClassName||'未指定'}}</dd></div>
                    <div><dt>访问模式</dt><dd>{{claim.spec.accessModes?.join('、')||'—'}}</dd></div>
                    <div><dt>卷模式</dt><dd>{{claim.spec.volumeMode==='Block'?'块设备':'文件系统'}}</dd></div>
                    <template v-if="storeItem.type==='PVC'">
                      <div><dt>创建时间</dt><dd>{{date(claim.metadata.creationTimestamp)}}</dd></div>
                      <div class="wide"><dt>绑定 PV</dt><dd>{{claim.spec.volumeName||'—'}}</dd></div>
                    </template>
                  </dl>
                  <div v-for="c in (claim.status?.conditions||[]).filter(c=>c.status==='True')" :key="c.type" class="kst-note">{{c.type}} · {{c.message||c.reason}}</div>
                </template>
                <div v-else-if="storeItem.type==='PVC'" class="kst-note">{{claimBusy?'正在读取卷声明…':claimError?'卷声明读取失败，可刷新重试。':'当前命名空间未找到此卷声明。'}}</div>
              </section>
              <section v-if="storeItem.mounts.length">
                <h3>容器挂载 <em>{{storeItem.mounts.length}}</em></h3>
                <div class="kst-row labels"><span>容器 / 卷名</span><span>挂载路径</span><span>权限</span></div>
                <div v-for="m in storeItem.mounts" :key="m.container+m.path" class="kst-row">
                  <div><b>{{m.container}}</b> {{m.init?'· Init':''}}<small>{{m.source}}</small></div>
                  <div><code>{{m.path}}</code><small v-if="m.sub">子路径 · {{m.sub}}</small><small v-if="m.device">块设备</small></div>
                  <span class="kst-state" :class="{bound:!m.readonly}">{{m.readonly?'只读':'读写'}}</span>
                </div>
              </section>
              <section v-if="storeItem.refs.length">
                <h3>其他引用 <em>{{storeItem.refs.length}}</em></h3>
                <div v-for="r in storeItem.refs" class="kst-ref"><em>{{r.label}}</em>{{r.source}}</div>
              </section>
              <section v-if="claimPods.length">
                <h3>关联容器组 <em>{{claimPods.length}}</em></h3>
                <div v-for="p in claimPods" class="kst-ref"><b>{{p.pod}}</b><span>{{p.node||'待调度'}}</span><button v-if="storeItem.type==='PVC 模板'" @click="storeQuery='';storeKey='PVC/'+p.name">{{p.name}} · {{claimPhase(p.name)}} →</button></div>
              </section>
            </div>
            <el-empty v-else description="没有匹配的资源"><el-button @click="storeQuery=''">清空搜索</el-button></el-empty>
          </div>
          <el-empty v-else description="该工作负载未关联配置或存储"/>
        </el-tab-pane>
        <el-tab-pane label="元数据" name="meta">
          <template #label><work-tab icon="M9 4H6v6l-3 2 3 2v6h3M15 4h3v6l3 2-3 2v6h-3">元数据</work-tab></template>
          <div class="kmd">
            <section>
              <h3>资源信息</h3>
              <dl class="kst-info">
                <div><dt>命名空间</dt><dd>{{resource.metadata.namespace}}</dd></div>
                <div><dt>创建时间</dt><dd>{{date(resource.metadata.creationTimestamp)}}</dd></div>
                <div><dt>资源版本</dt><dd>{{resource.metadata.resourceVersion}}</dd></div>
                <div><dt>配置代次</dt><dd>{{resource.metadata.generation??'—'}}</dd></div>
                <div class="wide"><dt>UID</dt><dd>{{resource.metadata.uid}} <el-button link type="primary" @click="copyText(resource.metadata.uid,'已复制 UID')">复制</el-button></dd></div>
              </dl>
            </section>
            <section>
              <h3>运行状态 <em>{{resource.status?.conditions?.length||0}}</em></h3>
              <div v-for="c in resource.status?.conditions" :key="c.type" class="kmd-line">
                <b>{{c.type}}</b> <em>{{c.status}}</em> <small>{{c.reason}}</small>
                <div>{{c.message}}</div><small v-if="c.lastTransitionTime">最近变化 · {{date(c.lastTransitionTime)}}</small>
              </div>
              <small v-if="!resource.status?.conditions?.length">暂无状态记录</small>
            </section>
            <section class="kmd-wide">
              <h3>标签对照 <em>{{labelRows.length}}</em></h3>
              <div class="kmd-label"><span>标签键</span><span>控制器标签</span><span>Pod 模板标签</span></div>
              <div class="kmd-label" v-for="row in labelRows" :key="row.key">
                <code>{{row.key}}</code>
                <span v-for="side in ['controller','pod']" :key="side" :class="{diff:row.controller!==row.pod}">{{row[side]===null?'—':row[side]||'空值'}}</span>
              </div>
              <small v-if="!labelRows.length">暂无标签</small>
            </section>
            <section class="kmd-wide">
              <h3>容器模板</h3>
              <div v-for="c in [...(resource.spec.template.spec.initContainers||[]),...resource.spec.template.spec.containers]" :key="c.name" class="kmd-image">
                <b>{{c.name}} <em v-if="resource.spec.template.spec.initContainers?.includes(c)">Init</em></b>
                <code>{{c.image}}</code><div><env-view :container="c" :owner="resource.metadata.name" :template-mode="true"/><el-button link type="primary" @click="copyText(c.image,'已复制镜像地址')">复制镜像</el-button></div>
              </div>
            </section>
          </div>
        </el-tab-pane>
      </el-tabs>
      <el-dialog v-if="imageEdit" :model-value="true" append-to-body align-center class="kr-image" width="min(760px,94vw)"
        :title="imageEdit.review?'确认替换镜像':'替换镜像'" :close-on-click-modal="false" :show-close="!imageEdit.busy"
        :close-on-press-escape="!imageEdit.busy" @close="imageEdit.request?.abort();imageEdit=null">
        <div class="kr-target">{{cluster.name}}　/　{{resource.metadata.namespace}}　/　{{kinds[kind]}}　/　<b>{{resource.metadata.name}}</b></div>
        <label>目标容器</label>
        <el-select v-model="imageEdit.pick" :disabled="imageEdit.review||imageEdit.busy" @change="loadImageTags(true)">
          <el-option v-for="(c,i) in imageEdit.choices" :key="c.container" :label="c.label" :value="i"/>
        </el-select>
        <label>当前模板镜像</label>
        <code>{{imageEdit.choices[imageEdit.pick].previous}}</code>
        <div v-if="!imageEdit.review" class="kr-tags">
          <div><label>关联镜像仓库</label>
            <el-select v-model="imageEdit.registry" filterable placeholder="选择已配置的仓库" :disabled="imageEdit.busy" @change="loadImageTags()">
              <el-option v-for="r in imageEdit.registries||[]" :key="r.id" :value="r.id" :label="r.name+' · '+r.host"/>
            </el-select>
          </div>
          <div><label>镜像标签 · {{imageEdit.options.length}}</label>
            <el-select-v2 class="kr-tag-picker" v-model="imageEdit.tag" :options="imageEdit.options" filterable clearable :loading="imageEdit.fetching"
              :disabled="imageEdit.busy||!imageEdit.registry" placeholder="搜索或选择 Tag" no-match-text="无匹配标签" @change="chooseTag"/>
          </div>
          <el-button :loading="imageEdit.fetching" :disabled="imageEdit.busy" @click="loadImageTags(false,true)">刷新</el-button>
          <small v-if="imageEdit.notice">{{imageEdit.notice}}</small>
        </div>
        <label>{{imageEdit.review?'新镜像':'新镜像 · 也可手动输入完整地址'}}</label>
        <code class="next" v-if="imageEdit.review">{{imageEdit.image.trim()}}</code>
        <el-input class="kr-image-address" v-else v-model="imageEdit.image" clearable :disabled="imageEdit.busy" placeholder="registry.example.com/team/app:v2" @input="imageEdit.tag='';imageEdit.error=''"/>
        <small v-if="resource.spec.paused">发布已暂停，恢复发布后才会更新 Pod。</small>
        <small v-else-if="resource.spec.updateStrategy?.type==='OnDelete'">OnDelete 策略只更新模板，已有 Pod 需要手动重建。</small>
        <small v-else-if="resource.spec.updateStrategy?.rollingUpdate?.partition">分区更新，仅序号不小于 {{resource.spec.updateStrategy.rollingUpdate.partition}} 的 Pod 会自动更新。</small>
        <small v-else>提交后将按控制器的 {{resource.spec.strategy?.type||resource.spec.updateStrategy?.type||'RollingUpdate'}} 策略更新 Pod。</small>
        <el-alert v-if="imageEdit.error" type="error" :title="imageEdit.error" :closable="false"/>
        <el-alert v-else-if="imageEdit.review" type="success" title="集群试运行已通过，尚未验证镜像能否拉取。" :closable="false"/>
        <template #footer>
          <el-button :disabled="imageEdit.busy" @click="imageEdit.review?imageEdit.review=false:imageEdit=null">{{imageEdit.review?'返回修改':'取消'}}</el-button>
          <el-button type="primary" :loading="imageEdit.busy" :disabled="!imageEdit.image.trim()||imageEdit.image.trim()===imageEdit.choices[imageEdit.pick].previous" @click="submitImage">{{imageEdit.review?'确认替换':'预检并继续'}}</el-button>
        </template>
      </el-dialog>
      <el-dialog v-if="cmDialog" :model-value="true" append-to-body align-center width="min(1480px,92vw)" class="kr-cm-dialog" @close="cmDialog=null">
        <template #header>
          <div class="kr-cm-head">
            <span class="kr-store-ico" :class="cmDialog.kind==='secrets'?'secret':'cm'">{{cmDialog.kind==='secrets'?'SEC':'CM'}}</span>
            <div class="kr-store-name"><strong>{{cmDialog.name}}</strong><small>{{cmDialog.kind==='secrets'?'Secret':'ConfigMap'}} · {{resource.metadata.namespace}}</small></div>
            <el-button v-if="cmData" size="small" @click="$emit('tools',cmDialog.kind,cmData)">{{cmDialog.kind==='secrets'?'引用信息':'引用与编辑'}}</el-button>
            <span v-if="cmData" class="kr-store-action">{{cmEntries.length}} 个键</span>
          </div>
        </template>
        <div v-if="cmDialog.sources?.length" class="kr-cm-sources">
          <small>挂载位置</small>
          <span v-for="src in cmDialog.sources" :key="src">{{src}}</span>
        </div>
        <div v-loading="cmLoading" class="kr-cm-body">
          <el-alert v-if="cmError" :title="cmError" type="error" :closable="false" show-icon/>
          <template v-else-if="cmData">
            <div v-if="!cmEntries.length" class="kr-cm-empty">此 {{cmDialog.kind==='secrets'?'Secret':'ConfigMap'}} 没有数据条目</div>
            <div v-else class="kr-cm-view">
              <div class="kr-cm-side">
                <el-input v-model="cmQuery" clearable placeholder="筛选配置键" aria-label="筛选配置键"/>
                <div class="kr-cm-keys">
                  <button v-for="e in cmMatches" :key="e.key" :aria-pressed="cmActive?.key===e.key" @click="cmKey=e.key">
                    <svg viewBox="0 0 24 24" width="18" height="18" fill="none" stroke="currentColor" stroke-width="1.6"><path d="M5 3h9l5 5v13H5zM14 3v6h5M8 13h8M8 17h6"/></svg>{{e.key}}
                  </button>
                </div>
              </div>
              <div v-if="cmActive" class="kr-cm-reader">
                <div class="kr-cm-tools">
                  <b>{{cmActive.key}}</b><small v-if="cmActive.kind==='binary'||cmActive.kind==='secret-binary'">二进制 · Base64</small>
                  <button :aria-pressed="cmWrap" @click="cmWrap=!cmWrap">自动换行</button>
                  <button @click="copyText(cmActive.value,'已复制 '+cmActive.key)">复制内容</button>
                </div>
                <pre :key="cmActive.key" :class="{wrap:cmWrap}" tabindex="0"><span v-for="(token,i) in cmTokens" :key="i" :class="token.tone">{{token.text}}</span></pre>
              </div>
              <div v-else class="kr-cm-empty">没有匹配的配置键</div>
            </div>
          </template>
        </div>
      </el-dialog>
    </div>`
  }
}
