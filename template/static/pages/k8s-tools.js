window.KubeServiceView={
  props:['service','services','slices','pending','error','pods'],
  emits:['pod','runtime','refresh','select'],
  data:()=>({query:'',chosen:'',issues:false}),
  computed:{
    spec(){return this.service.spec},
    meta(){return this.service.metadata},
    dns(){return this.meta.name+'.'+this.meta.namespace+'.svc'},
    external(){
      return [...new Set([...(this.spec.externalIPs||[]),this.spec.loadBalancerIP,this.spec.externalName,
        ...(this.service.status?.loadBalancer?.ingress||[]).map(x=>x.ip||x.hostname)].filter(Boolean))]
    },
    endpoints(){
      const rows=new Map()
      for(const slice of this.slices||[]){
        if(slice.metadata.namespace!==this.meta.namespace||slice.metadata.labels?.['kubernetes.io/service-name']!==this.meta.name)continue
        const owner=slice.metadata.ownerReferences?.find(o=>o.kind==='Service')
        if(owner&&owner.uid!==this.meta.uid)continue
        for(const endpoint of slice.endpoints||[])for(const addr of endpoint.addresses||[]){
          const ref=endpoint.targetRef,c=endpoint.conditions||{}
          const key=[addr,ref?.uid||ref?.name].join('/')
          const state=c.terminating?'终止中':c.ready==null?'未知':c.ready?'就绪':'未就绪'
          const row=rows.get(key)||{key,addr,ref,node:endpoint.nodeName,state,ports:new Set()}
          if(state!=='就绪')row.state=state
          for(const port of slice.ports||[])row.ports.add((port.protocol||'TCP')+' '+(port.port??'全部'))
          rows.set(key,row)
        }
      }
      return [...rows.values()].sort((a,b)=>Number(a.state==='就绪')-Number(b.state==='就绪'))
    },
    ready(){return this.endpoints.filter(e=>e.state==='就绪').length},
    visible(){
      const q=this.query.trim().toLowerCase()
      return this.endpoints.filter(e=>(!this.issues||e.state!=='就绪')&&[e.addr,e.ref?.name,e.node,...e.ports].join(' ').toLowerCase().includes(q))
    },
    current(){return this.visible.find(e=>e.key===this.chosen)||this.visible[0]},
    backendPod(){
      const ref=this.current?.ref
      if(ref?.kind!=='Pod'||ref.namespace&&ref.namespace!==this.meta.namespace)return null
      return this.pods?.find(p=>p.metadata.name===ref.name&&(!ref.uid||p.metadata.uid===ref.uid))
    }
  },
  methods:{
    async copy(text){
      try{await navigator.clipboard.writeText(text);ElMessage.success('地址已复制')}
      catch{ElMessage.warning('复制失败，请选中地址手动复制')}
    }
  },
  template:`<div class="ksv" :class="{'kr-grid':services,'ksv-single':services?.length===1}">
    <section v-if="services?.length>1" class="kr-rail kr-rail-pods">
      <h3>关联服务 <em>{{services.length}}</em></h3>
      <div class="kr-list">
        <button v-for="s in services" :key="s.metadata.uid" class="ksv-choice" :class="{on:s===service}" :aria-pressed="s===service" @click="$emit('select',s.metadata.uid)">
          <strong>{{s.metadata.name}}</strong>
          <span><em>{{s.spec.type||'ClusterIP'}}</em> {{s.spec.clusterIP==='None'?'Headless':s.spec.clusterIP}}</span>
          <small>{{s.spec.ports?.length||0}} 个端口 · {{s.metadata.namespace}}</small>
        </button>
      </div>
    </section>
    <section v-if="services" class="kr-rail kr-rail-pods ksv-list">
      <h3>实际后端 <em v-if="slices&&!error">{{ready}} / {{endpoints.length}} 就绪</em></h3>
      <div v-if="error" class="ksv-empty">后端读取失败 · {{error}}</div>
      <div v-else-if="!slices" class="ksv-empty">正在读取后端…</div>
      <div v-else-if="!endpoints.length" class="ksv-empty">{{spec.type==='ExternalName'?'通过外部域名解析':'暂无后端地址'}}</div>
      <template v-else>
        <input v-if="endpoints.length>5||query" class="ksv-search" type="search" placeholder="搜索 Pod、IP 或节点" aria-label="筛选后端" v-model="query"/>
        <div class="kr-list kr-pod-list">
          <button v-for="e in visible" :key="e.key" class="kr-pod" :class="[e.state==='就绪'?'ok':'warn',{on:e===current}]" :aria-pressed="e===current" @click="chosen=e.key">
            <span class="kr-pod-dot"></span><span class="kr-pod-body">
              <strong>{{e.ref?.name||e.addr}}</strong>
              <span class="kr-pod-meta"><em>{{e.state}}</em><code>{{e.addr}}</code></span>
              <span v-if="e.node" class="kr-pod-node">{{e.node}}</span>
            </span>
          </button>
          <div class="ksv-empty" v-if="!visible.length">没有匹配的后端</div>
        </div>
      </template>
    </section>
    <div class="kr-detail ksv-detail">
      <div class="ksv-box">
        <div class="ksv-title">
          <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M8 3h8v6H8zM3 16h7v5H3zM14 16h7v5h-7zM12 9v4M6.5 16v-3h11v3"/></svg>
          <div v-if="services"><strong>{{meta.name}}</strong><small>{{meta.namespace}}　/　{{spec.clusterIP==='None'?'Headless':spec.type||'ClusterIP'}}</small></div>
          <strong v-else>访问地址与端口</strong>
          <button v-if="services" :disabled="pending" @click="$emit('refresh')">{{pending?'刷新中…':'刷新'}}</button>
          <slot/>
        </div>
        <div class="ksv-facts">
          <div><small>集群内 DNS</small><button class="ksv-copy" @click="copy(dns)">{{dns}} ⧉</button></div>
          <div v-if="spec.clusterIP && spec.clusterIP!=='None'"><small>集群 IP</small><button class="ksv-copy" v-for="ip in spec.clusterIPs?.length?spec.clusterIPs:[spec.clusterIP]" :key="ip" @click="copy(ip)">{{ip}} ⧉</button></div>
          <div v-if="external.length"><small>外部地址</small><button class="ksv-copy" v-for="ip in external" :key="ip" @click="copy(ip)">{{ip}} ⧉</button></div>
          <div v-if="meta.creationTimestamp"><small>创建时间</small>{{new Date(meta.creationTimestamp).toLocaleString()}}</div>
        </div>
        <div class="ksv-tags"><small>选择器</small><em v-for="(v,k) in spec.selector" :key="k">{{k}}={{v}}</em><small v-if="!Object.keys(spec.selector||{}).length">无选择器</small></div>
        <div class="ksv-port" v-for="p in spec.ports" :key="[p.port,p.protocol,p.name].join('/')"><em>{{p.protocol||'TCP'}}</em> 服务端口 <b>{{p.port}}</b> → 目标端口 <b>{{p.targetPort??p.port}}</b><small>{{p.name}}</small><small v-if="p.nodePort">NodePort {{p.nodePort}}</small></div>
      </div>
      <div v-if="!services" class="ksv-box ksv-backends">
        <div class="ksv-title">
          <strong>实际后端</strong>
          <span v-if="slices&&!error&&endpoints.length" class="ksv-state" :class="{ok:ready===endpoints.length}">{{ready}} / {{endpoints.length}} 就绪</span>
          <button v-if="ready!==endpoints.length||issues" :class="{on:issues}" :aria-pressed="issues" @click="issues=!issues">仅看异常</button>
          <input v-if="endpoints.length" class="ksv-search" type="search" placeholder="搜索 Pod、IP、节点或端口" aria-label="筛选后端" v-model="query"/>
        </div>
        <div v-if="error" class="ksv-empty">后端读取失败 · {{error}}</div>
        <div v-else-if="!slices" class="ksv-empty">正在读取后端…</div>
        <div v-else-if="!endpoints.length" class="ksv-empty">{{spec.type==='ExternalName'?'通过外部域名解析':'暂无后端地址'}}</div>
        <div v-else-if="!visible.length" class="ksv-empty">没有匹配的后端 <button @click="issues=false;query=''">重置筛选</button></div>
        <div v-else class="ksv-table">
          <div class="ksv-row"><span>状态</span><span>后端 / 节点</span><span>地址</span><span>端口</span></div>
          <div class="ksv-row" v-for="e in visible" :key="e.key">
            <span class="ksv-state" :class="{ok:e.state==='就绪'}">{{e.state}}</span>
            <div><button v-if="e.ref?.kind==='Pod'&&(!e.ref.namespace||e.ref.namespace===meta.namespace)" @click="$emit('pod',e.ref)">{{e.ref.name}} ↗</button><b v-else>{{e.ref?.name||'外部地址'}}</b><small>{{e.node||'—'}}</small></div>
            <button @click="copy(e.addr)">{{e.addr}} ⧉</button>
            <div><code v-for="port in e.ports" :key="port">{{port}}</code><span v-if="!e.ports.size">—</span></div>
          </div>
        </div>
      </div>
      <div v-else-if="current&&!error" class="ksv-box" :key="current.key">
        <div class="ksv-title"><strong>{{current.ref?.name||current.addr}}</strong><span class="ksv-state" :class="{ok:current.state==='就绪'}">{{current.state}}</span>
          <button v-if="backendPod" @click="$emit('runtime',backendPod)">查看运行时 →</button>
        </div>
        <div class="ksv-facts">
          <div><small>后端地址</small>{{current.addr}}</div><div><small>后端端口</small>{{[...current.ports].join(' · ')||'—'}}</div>
          <div><small>所在节点</small>{{current.node||backendPod?.spec.nodeName||'—'}}</div>
          <div v-if="backendPod"><small>节点 IP</small>{{backendPod.status?.hostIP||'—'}}</div>
        </div>
        <div class="ksv-port" v-for="c in backendPod?.spec.containers||[]" :key="c.name"><b>{{c.name}}</b><code>{{c.image}}</code></div>
      </div>
    </div>
  </div>`
}


window.makeKubeTools=({call,kinds,status,matches})=>{
  const date=t=>t?new Date(t).toLocaleString():'—'
  const owner=(p,id)=>p.metadata.ownerReferences?.some(o=>o.controller&&o.uid===id)
  const eventTime=e=>e.series?.lastObservedTime||e.lastTimestamp||e.eventTime||e.metadata.creationTimestamp
  const taintText={NoSchedule:'未配置对应容忍度的 Pod 不会被调度到该节点',NoExecute:'未配置对应容忍度的 Pod 不会被调度，且现有未容忍 Pod 会被驱逐',PreferNoSchedule:'调度器尽量避开该节点，但不会强制阻止调度'}
  const decodeBase64Text=v=>{
    try{
      const bin=atob(v||'')
      const bytes=Uint8Array.from(bin,c=>c.charCodeAt(0))
      return new TextDecoder('utf-8',{fatal:true}).decode(bytes)
    }catch{return null}
  }
  // 节点是否可调度需同时看 cordon（spec.unschedulable）与污点：NoSchedule / NoExecute 会拦截未容忍 Pod。
  function nodeSched(r){
    const spec=r?.spec||{},taints=spec.taints||[]
    const hard=taints.filter(t=>t.effect==='NoSchedule'||t.effect==='NoExecute')
    const soft=taints.filter(t=>t.effect==='PreferNoSchedule')
    if(spec.unschedulable)return {label:'已封锁 · 不可调度',short:'已封锁',tone:'bad',detail:'节点已 cordon（spec.unschedulable=true）：普通 Pod 不会被调度到该节点。'}
    if(hard.length)return {label:'受限调度',short:'受限调度',tone:'warn',detail:'存在 '+hard.length+' 个阻止调度污点（'+hard.map(t=>t.key+(t.value?'='+t.value:'')+':'+t.effect).join('、')+'）：未配置对应容忍度的 Pod 不会被调度到该节点。'}
    if(soft.length)return {label:'软限制调度',short:'软限制',tone:'soft',detail:'仅有 PreferNoSchedule 污点：调度器尽量避开该节点，但不会强制阻止调度。'}
    return {label:'可调度',short:'可调度',tone:'ok',detail:'节点未封锁且没有阻止调度的污点；仍受亲和性、资源等调度条件约束。'}
  }
  const byKind={Pod:'pods',Service:'services',Ingress:'ingresses',Deployment:'deployments',StatefulSet:'statefulsets',DaemonSet:'daemonsets',Job:'jobs',CronJob:'cronjobs',PersistentVolumeClaim:'persistentvolumeclaims',ConfigMap:'configmaps'}
  function summary(r,k){
    const s=r.status||{},p=r.spec||{}
    switch(k){
      case 'jobs':return [s.conditions?.find(c=>c.status==='True')?.type||(p.suspend?'暂停':'执行中'),'成功 '+(s.succeeded||0)+' / '+(p.completions??'不限'),'失败 '+(s.failed||0),'并行度 '+(p.parallelism??1)]
      case 'cronjobs':return [p.suspend?'已暂停':'调度中',p.schedule,p.timeZone||'控制器时区','活跃 '+(s.active?.length||0)]
      case 'ingresses':return [p.ingressClassName||'默认类',...(p.rules||[]).map(x=>x.host||'*'),'TLS '+(p.tls?.length||0)]
      case 'persistentvolumeclaims':return [s.phase,p.storageClassName||'无存储类',p.resources?.requests?.storage+' → '+(s.capacity?.storage||'待分配'),...(p.accessModes||[])]
      case 'configmaps':return [status(r,k),...Object.keys(r.data||{}).slice(0,3)]
      case 'secrets':return [r.type||'Secret',r.keyCount+' 个键',...Object.keys(r.data||{}).slice(0,3)]
      case 'events':return [r.type,r.reason,'× '+(r.series?.count||r.count||1)]
      case 'nodes':{
        const sc=nodeSched(r),n=r.spec?.taints?.length||0
        return [status(r,'nodes'),sc.label,...(n?[n+' 个污点']:[])]
      }
      default:return [status(r,k)]
    }
  }
  const configKeys=r=>[...Object.keys(r.data||{}),...Object.keys(r.binaryData||{})].sort((a,b)=>a.localeCompare(b))
  const configReader={
    props:['resource','query'],emits:['edit','refs'],
    data:()=>({chosen:'',find:'',wrap:true}),
    computed:{
      keys(){return configKeys(this.resource)},
      key(){
        const q=this.query?.trim().toLowerCase()
        return this.keys.includes(this.chosen)?this.chosen:(q&&this.keys.find(k=>k.toLowerCase().includes(q)))||this.keys[0]
      },
      binary(){return Object.hasOwn(this.resource.binaryData||{},this.key)},
      value(){return this.binary?'':this.resource.data?.[this.key]??''},
      lines(){return this.value.split('\n')},
      hits(){
        const q=this.find.trim().toLowerCase()
        return new Set(q?this.lines.flatMap((s,i)=>s.toLowerCase().includes(q)?[i]:[]):[])
      }
    },
    watch:{
      query(){this.chosen=''},
      key(){this.find=''},
      find(){this.go(0)}
    },
    methods:{
      date,
      go(offset){
        this.$nextTick(()=>{
          const el=this.$refs.code
          if(!el)return
          const rows=el.querySelectorAll('.hit')
          if(!rows.length){el.querySelector('.active')?.classList.remove('active');el.scrollTop=0;return}
          const i=offset?([...rows].findIndex(r=>r.classList.contains('active'))+offset+rows.length)%rows.length:0
          el.querySelector('.active')?.classList.remove('active')
          rows[i]?.classList.add('active')
          el.scrollTop=rows[i]?rows[i].offsetTop-el.clientHeight/3:0
        })
      },
      async copy(){
        try{await navigator.clipboard.writeText(this.value);ElMessage.success('已复制 '+this.key)}
        catch{ElMessage.warning('复制失败，请手动复制')}
      }
    },
    template:`<section class="kcf-reader">
      <div class="kcf-head"><span class="kr-store-ico">CM</span><div><b>{{resource.metadata.name}}</b><small>{{resource.metadata.namespace}}　·　{{date(resource.metadata.creationTimestamp)}}</small></div>
        <em>{{resource.immutable?'不可变':'可修改'}} · {{keys.length}} 个键</em>
        <button v-if="query!=null" @click="$emit('refs')">查看引用</button>
      </div>
      <template v-if="keys.length">
        <div class="kcf-keys"><button v-for="k in keys" :key="k" :class="{on:k===key}" :aria-pressed="k===key" @click="chosen=k">{{k}}</button></div>
        <div v-if="binary" class="ksv-empty">二进制内容 · 仅显示键名</div>
        <template v-else>
          <div class="kcf-bar">
            <input v-model="find" type="search" placeholder="查找内容" aria-label="查找内容" @keydown.enter.prevent="go($event.shiftKey?-1:1)"/>
            <template v-if="find"><small>{{hits.size}} 行匹配</small><button :disabled="!hits.size" aria-label="上一处" @click="go(-1)">↑</button><button :disabled="!hits.size" aria-label="下一处" @click="go(1)">↓</button></template>
            <small v-else>{{lines.length}} 行</small>
            <button :aria-pressed="wrap" :class="{on:wrap}" @click="wrap=!wrap">自动换行</button>
            <button @click="copy">复制内容</button>
            <button class="kcf-edit" v-if="!resource.immutable" @click="$emit('edit',key)">编辑配置</button>
          </div>
          <div class="kcf-code" ref="code" :key="key" :class="{wrap}" tabindex="0">
            <div v-for="(line,i) in lines" :key="i" :data-line="i+1" :class="{hit:hits.has(i)}">{{line}}</div>
          </div>
        </template>
      </template>
      <el-empty v-else description="此配置没有数据"/>
    </section>`
  }
  const resourceBoard={
    components:{configReader},
    props:['kind','rows','cluster','query'],emits:['open','refresh'],
    data:()=>({filter:'',paused:false,frozen:[],configUID:''}),
    computed:{
      config(){return this.rows.find(r=>r.metadata.uid===this.configUID)||this.rows[0]},
      list(){
        const items=this.paused?this.frozen:this.rows
        if(this.kind!=='events')return items.filter(r=>!this.filter||r.status?.phase===this.filter)
        const groups=new Map()
        for(const e of [...items].sort((a,b)=>String(eventTime(b)).localeCompare(eventTime(a)))){
          if(this.filter&&e.type!==this.filter)continue
          const key=[e.involvedObject?.uid||e.metadata.uid,e.reason,e.reportingComponent||e.source?.component,e.type].join('/')
          if(!groups.has(key))groups.set(key,{...e,lastTimestamp:eventTime(e),series:null,count:0})
          const g=groups.get(key);g.count+=e.series?.count||e.count||1;g.lastTimestamp ||= eventTime(e)
          g.firstTimestamp=e.firstTimestamp||e.eventTime||e.metadata.creationTimestamp
        }
        return [...groups.values()]
      }
    },
    methods:{date,eventTime,summary,copy(e){navigator.clipboard.writeText(e.message||'').then(()=>ElMessage.success('已复制')).catch(()=>ElMessage.warning('请手动复制'))}},
    template:`
      <div v-if="kind==='configmaps'" class="ko kcf">
        <template v-if="config">
          <section class="kcf-nav">
            <h3>配置列表 <em>{{rows.length}}</em></h3>
            <button v-for="r in rows" :key="r.metadata.uid" :class="{on:config===r}" :aria-pressed="config===r" @click="configUID=r.metadata.uid">
              <b>{{r.metadata.name}}</b><small>{{summary(r,kind)[0]}} · {{r.immutable?'不可变':date(r.metadata.creationTimestamp)}}</small>
            </button>
          </section>
          <config-reader :key="config.metadata.uid" :resource="config" :query="query" @refs="$emit('open',kind,config)" @edit="$emit('open',kind,config,$event)"/>
        </template>
        <el-empty v-else description="没有匹配的配置"/>
      </div>
      <div v-else class="ko">
        <div class="ko-toolbar" v-if="kind==='events'||kind==='persistentvolumeclaims'">
          <button v-for="f in (kind==='events'?['','Warning','Normal']:['','Bound','Pending','Lost'])" :class="{on:filter===f}" @click="filter=f">{{f||'全部'}}</button>
          <span>{{list.length}} 项</span>
          <button v-if="kind==='events'" @click="frozen=rows.slice();paused=!paused">{{paused?'恢复实时显示':'暂停显示更新'}}</button>
        </div>
        <div :class="kind==='events'?'ko-timeline':'ko-grid'">
          <article v-for="r in list" :key="r.metadata.uid||r.metadata.name" :class="{warn:r.type==='Warning'||r.status?.phase==='Pending'}">
            <button class="ko-open" @click="$emit('open',kind,r)">
              <b>{{kind==='events'?(r.involvedObject?.kind+' / '+r.involvedObject?.name):r.metadata.name}}</b>
              <div><em v-for="v in summary(r,kind)">{{v}}</em></div>
              <p v-if="kind==='events'">{{r.message}}</p>
              <small>{{kind==='events'?date(r.firstTimestamp)+' → '+date(eventTime(r)):date(r.metadata.creationTimestamp)}}</small>
            </button>
            <button v-if="kind==='events'" @click="copy(r)">复制消息</button>
          </article>
        </div>
        <el-empty v-if="!list.length" description="暂无匹配资源"/>
      </div>`
  }
  const inspector={
    components:{serviceView:window.KubeServiceView,configReader},
    props:['cluster','target','inline'],emits:['close','changed','pod','service','workload'],
    data:()=>({kinds,stack:[],kind:'',r:null,links:{},errors:{},serial:0,form:null,busy:false,notice:'',updated:'',pending:false,drainQuery:'',drainScope:'all',labelQuery:''}),
    computed:{
      m(){return this.r.metadata},s(){return this.r.status||{}},p(){return this.r.spec||{}},
      sched(){return nodeSched(this.r)},
      drainRows(){
        return this.pods.map(pod=>({pod,reason:this.block(pod)})).sort((a,b)=>Number(!!a.reason)-Number(!!b.reason))
      },
      candidates(){return this.drainRows.filter(x=>!x.reason).length},
      drainVisible(){
        const q=this.drainQuery.trim().toLowerCase()
        return this.drainRows.filter(({pod,reason})=>(this.drainScope==='all'||(this.drainScope==='keep')===!!reason)&&
          [pod.metadata.name,pod.metadata.namespace,pod.status?.phase,reason].join(' ').toLowerCase().includes(q))
      },
      nodeLabels(){
        const q=this.labelQuery.trim().toLowerCase()
        return Object.entries(this.m.labels||{}).filter(pair=>pair.join('=').toLowerCase().includes(q))
      },
      jobs(){return (this.links.jobs||[]).filter(j=>owner(j,this.m.uid))},
      pods(){
        return (this.links.pods||this.links.nodepods||[]).filter(x=>{
          if(this.kind==='nodes')return true
          if(this.kind==='jobs')return owner(x,this.m.uid)
          if(this.kind==='persistentvolumeclaims')return x.spec.volumes?.some(v=>v.persistentVolumeClaim?.claimName===this.m.name)
          return false
        })
      },
      secretEntries(){
        if(this.kind!=='secrets')return []
        return Object.entries(this.r?.data||{}).sort(([a],[b])=>a.localeCompare(b)).map(([key,raw])=>{
          const text=decodeBase64Text(raw)
          return {key,raw,text,binary:text===null}
        })
      },
      refs(){
        const out=[]
        for(const pod of this.links.pods||[]){
          const vols=(pod.spec.volumes||[]).filter(v=>this.kind==='configmaps'?v.configMap?.name===this.m.name||v.projected?.sources?.some(x=>x.configMap?.name===this.m.name):this.kind==='secrets'?v.secret?.secretName===this.m.name||v.projected?.sources?.some(x=>x.secret?.name===this.m.name):v.persistentVolumeClaim?.claimName===this.m.name)
          const field=this.kind==='configmaps'?'configMap':'secret'
          for(const c of [...pod.spec.containers,...(pod.spec.initContainers||[])]){
            const add=msg=>out.push({pod,text:c.name+' · '+msg})
            for(const mount of c.volumeMounts||[])if(vols.some(v=>v.name===mount.name))add(mount.mountPath+(mount.subPath?' / '+mount.subPath:'')+' · '+(mount.readOnly||this.kind!=='persistentvolumeclaims'?'只读':'读写'))
            if(this.kind==='persistentvolumeclaims')continue
            for(const e of c.envFrom||[])if(e[field+'Ref']?.name===this.m.name)add('环境变量组')
            for(const e of c.env||[])if(e.valueFrom?.[field+'KeyRef']?.name===this.m.name)add(e.name+' ← '+e.valueFrom[field+'KeyRef'].key)
          }
          if(this.kind==='secrets'&&pod.spec.imagePullSecrets?.some(x=>x.name===this.m.name))out.push({pod,text:'镜像拉取'})
        }
        return out
      },
      routes(){
        const out=[]
        for(const ing of this.kind==='ingresses'?[this.r]:this.links.ingresses||[]){
          const add=(host,path,type,b)=>{
            const svc=b?.service
            if(this.kind==='services'&&svc?.name!==this.m.name)return
            const service=this.links.services?.find(s=>s.metadata.name===svc?.name)
            const port=svc?.port?.name||svc?.port?.number
            out.push({ing,host,path,type,svc:svc?.name,port,tls:ing.spec.tls?.some(t=>t.hosts?.includes(host)),missing:!!(svc&&this.links.services&&!service?.spec.ports?.some(p=>p.name===port||p.port===port))})
          }
          if(ing.spec.defaultBackend)add('*','默认后端','',ing.spec.defaultBackend)
          for(const rule of ing.spec.rules||[])for(const x of rule.http?.paths||[])add(rule.host||'*',x.path||'/',x.pathType,x.backend)
        }
        return out
      },
      actions(){
        const k=this.kind,p=this.p
        if(k==='nodes')return [['cordon',p.unschedulable?'解除封锁':'禁止调度']]
        if(k==='jobs'||k==='cronjobs')return [['suspend',p.suspend?'恢复任务':'暂停任务'],['run',k==='jobs'?'重新执行':'执行一次']]
        if(k==='persistentvolumeclaims'&&this.s.phase==='Bound'&&p.storageClassName)return [['expand','扩容']]
        if(k==='services'&&p.type!=='ExternalName')return [['selector','更新选择器'],...(p.ports?.length?[['port','调整端口']]:[])]
        if(k==='ingresses'&&p.rules?.length)return [['host','调整域名']]
        return []
      },
      configDiff(){
        if(this.form?.action!=='config')return ''
        const before=this.form.old.split('\n'),after=this.form.value.split('\n')
        const lines=[]
        for(let i=0;i<Math.max(before.length,after.length);i++){
          if(before[i]===after[i])continue
          if(before[i]!==undefined)lines.push('- '+(i+1)+'  '+before[i])
          if(after[i]!==undefined)lines.push('+ '+(i+1)+'  '+after[i])
        }
        return lines.join('\n')
      },
      matches(){
        if(this.form?.action!=='selector')return []
        const labels={...this.p.selector,[this.form.key]:this.form.value}
        return (this.links.pods||[]).filter(p=>Object.entries(labels).every(([k,v])=>p.metadata.labels?.[k]===v)).map(p=>p.metadata.name)
      }
    },
    created(){if(this.inline){this.kind=this.target.kind;this.r=this.target.r;this.links.pods=this.inline}},
    mounted(){
      if(this.inline)return
      const {kind,r,editKey}=this.target
      this.load(kind,r)
      if(kind==='configmaps'&&editKey&&!r.immutable&&Object.hasOwn(r.data||{},editKey))this.edit('config','更新配置',editKey,r.data[editKey])
    },
    watch:{
      inline(pods){if(pods)this.links.pods=pods},
      form(v){if(!v&&this.target.editKey)this.$emit('close')}
    },
    beforeUnmount(){this.serial++},
    methods:{
      date,summary,
      taintNote(effect){return taintText[effect]||'未知污点效果'},
      copyValue(e){
        const text=e.text??e.raw??''
        navigator.clipboard.writeText(text).then(()=>ElMessage.success('已复制 '+e.key),()=>ElMessage.warning('请手动复制'))
      },
      input(r=this.r,kind=this.kind){return {kind,namespace:r.metadata.namespace||'',name:r.metadata.name,uid:r.metadata.uid,version:r.metadata.resourceVersion}},
      post(action,data){return call(this.cluster,'/operations/'+action,{},'post',data)},
      async load(kind,r){
        const seq=++this.serial
        this.kind=kind;this.r=r;this.links={};this.errors={};this.pending=true
        const ns=r.metadata.namespace,name=r.metadata.name
        const deps={nodes:['nodepods'],jobs:['pods'],cronjobs:['jobs'],services:['endpointslices','ingresses','pods'],ingresses:['services'],configmaps:['pods'],secrets:['pods'],persistentvolumeclaims:['pods']}
        const keys=deps[kind]||[]
        if(kind==='cronjobs'&&r.spec.timeZone)keys.push('schedule')
        await Promise.all(keys.map(async key=>{
          try{
            const result=key==='schedule'?await this.post('schedule',this.input()):(await call(this.cluster,'/'+key,key==='nodepods'?{name}:{ns})).items
            if(seq!==this.serial)return
            this.links[key]=result
          }catch(e){if(seq===this.serial)this.errors[key]=e.message}
        }))
        if(seq===this.serial){this.pending=false;this.updated=new Date().toLocaleTimeString()}
      },
      async jump(kind,name,uid){
        if(!kind||!name||this.busy)return
        const seq=this.serial
        try{
          const item=await call(this.cluster,'/'+kind,{ns:this.m.namespace,name})
          if(seq!==this.serial)return
          if(item.metadata.namespace!==this.m.namespace)throw Error('目标不在当前命名空间')
          if(uid&&uid!==item.metadata.uid)throw Error('原对象已删除，同名资源已重建')
          if(kind==='pods'){this.$emit('pod',item);return}
          if(['deployments','statefulsets','daemonsets'].includes(kind)){this.$emit('workload',kind,item);return}
          this.stack.push({kind:this.kind,r:this.r});this.load(kind,item)
        }catch(e){ElMessage.warning(e.message)}
      },
      back(){const x=this.stack.pop();this.load(x.kind,x.r)},
      eventTarget(){return byKind[this.r.involvedObject?.kind]},
      async refresh(){
        const seq=this.serial
        try{
          if(this.kind==='secrets'){
            const d=await call(this.cluster,'/secrets',{ns:this.m.namespace})
            if(seq!==this.serial)return
            const item=(d.items||[]).find(x=>x.metadata.name===this.m.name)
            if(!item)throw Error('Secret 已不存在')
            if(this.m.uid&&item.metadata.uid&&item.metadata.uid!==this.m.uid)throw Error('对象已重建，请返回列表')
            await this.load(this.kind,item)
            return
          }
          const r=await call(this.cluster,this.kind==='nodes'?'/nodeinfo':'/'+this.kind,{ns:this.m.namespace,name:this.m.name})
          if(seq!==this.serial)return
          if(r.metadata.uid!==this.m.uid)throw Error('对象已重建，请返回列表')
          await this.load(this.kind,r)
          return seq+1===this.serial
        }catch(e){ElMessage.error(e.message)}
      },
      block(p){
        if(p.metadata.deletionTimestamp)return '终止中'
        if(['Failed','Succeeded'].includes(p.status?.phase))return '已结束'
        const o=p.metadata.ownerReferences?.find(o=>o.controller)
        if(['DaemonSet','Node'].includes(o?.kind)||p.metadata.annotations?.['kubernetes.io/config.mirror']!=null)return '跳过 · 系统托管'
        if(!o)return '非托管'
        if(p.spec.volumes?.some(v=>v.emptyDir||v.hostPath))return '本地数据'
        return ''
      },
      edit(action,title,key='',value='',pod=null){
        if(action==='run')value=this.m.name.slice(0,42).replace(/[.-]+$/,'')+'-manual-'+Date.now()
        this.form={action,title,key,value,old:value,pdb:null,index:0,effect:'NoSchedule',remove:false,pod,review:null,error:''}
        if(pod){
          const form=this.form
          call(this.cluster,'/poddisruptionbudgets',{ns:pod.metadata.namespace}).then(d=>{
            form.pdb=d.items.filter(b=>b.spec.selector&&matches(pod,b.spec.selector)).map(b=>b.metadata.name+' · 允许中断 '+(b.status?.disruptionsAllowed??'未知')).join('，')||'无匹配预算'
          }).catch(()=>{form.pdb='无法读取预算，以服务端驱逐结果为准'})
        }
      },
      startDrain(){
        const queue=this.drainRows.filter(x=>!x.reason).map(x=>x.pod.metadata)
        this.drainStep({queue,kept:this.pods.length-queue.length,sent:0})
      },
      drainStep(plan){
        const next=plan.queue[0]
        if(!this.p.unschedulable){
          this.edit('cordon','禁止调度')
        }else{
          const pod=this.pods.find(p=>p.metadata.uid===next?.uid)
          if(!pod||this.block(pod)){
            this.form=null
            ElMessage.warning('候选 Pod 已变化，请重新核对排水范围')
            return
          }
          this.edit('evict','驱逐 Pod','',this.m.name,pod)
        }
        this.form.drain=plan
      },
      async advanceDrain(f){
        const plan=f.drain
        if(f.pod){plan.queue.shift();plan.sent++}
        this.form=null
        this.$emit('changed')
        const refreshed=await this.refresh()
        if(!refreshed||!this.links.nodepods||!this.p.unschedulable){
          ElMessage.warning('已提交本步请求，无法核实节点封锁状态或 Pod 列表，排水暂停。请刷新后核对。')
          return
        }
        this.notice='节点已禁止调度，已提交 '+plan.sent+' 个驱逐请求。请核对 Pod 终止情况及替代副本，维护结束后手动解除封锁。'
        if(plan.queue.length)this.drainStep(plan)
      },
      async apply(){
        const f=this.form
        if(!f||this.busy)return
        this.busy=true;f.error=''
        try{
          const body={...this.input(f.pod||this.r,f.pod?'pods':this.kind),key:f.key,value:String(f.value),index:f.index,effect:f.effect,remove:f.remove}
          if(!f.review){
            f.review=await this.post(f.action,{...body,preview:true})
            return
          }
          await this.post(f.action,{...body,preview:false})
          if(f.drain)return await this.advanceDrain(f)
          this.notice=f.title+' · 请求已接受，请核对实际状态'
          this.form=null
          this.$emit('changed')
          if(!this.inline&&!this.target.editKey)await this.refresh()
          else ElMessage.success(this.notice)
        }catch(e){f.error=e.message;f.review=null}
        finally{this.busy=false}
      }
    },
    template:`
    <template v-if="inline"><button v-for="a in actions" :key="a[0]" @click="edit(...a)" :disabled="busy">{{a[1]}}</button></template>
    <el-drawer v-else-if="!target.editKey" append-to-body :model-value="true" :size="'min(960px,95vw)'" class="ko-drawer" :close-on-click-modal="!busy" :close-on-press-escape="!busy" :show-close="!busy" @close="$emit('close')">
      <template #header><div v-if="r" class="ko-title">
        <el-button v-if="stack.length" :disabled="busy" @click="back">← 返回</el-button>
        <div><small>{{cluster.name}}　/　{{m.namespace||'全群集'}}　/　{{kinds[kind]}}</small><h2>{{m.name}}</h2></div>
        <el-button @click="refresh" :disabled="pending||busy">刷新 {{updated}}</el-button></div></template>
      <div class="ko" v-if="r" :class="{'knm-layout':kind==='nodes'}">
        <el-alert v-if="notice" :title="notice" type="success" @close="notice=''"/>
        <template v-for="(msg,key) in errors"><el-alert v-if="key!=='endpointslices'" :title="key+' · '+msg" type="warning" :closable="false"/></template>
        <div class="ko-toolbar" v-if="!['configmaps','nodes'].includes(kind)"><template v-if="kind!=='services'"><em v-for="v in summary(r,kind)">{{v}}</em></template><em v-else>{{p.clusterIP==='None'?'Headless':p.type||'ClusterIP'}}</em>
          <button v-for="a in actions" @click="edit(...a)" :disabled="pending||busy">{{a[1]}}</button>
        </div>
        <div v-if="pending">正在读取关联资源…</div>
        <section v-if="kind==='events'">
          <h3>{{r.reason}} · {{r.involvedObject?.kind}} / {{r.involvedObject?.name}}</h3>
          <p>{{r.message}}</p><p>{{r.reportingComponent||r.source?.component}} · {{date(r.firstTimestamp)}} → {{date(r.lastTimestamp||r.eventTime)}}</p>
          <button v-if="eventTarget()&&r.involvedObject.uid" @click="jump(eventTarget(),r.involvedObject.name,r.involvedObject.uid)">定位关联对象 ↗</button>
        </section>
        <template v-if="kind==='nodes'">
          <section class="knm">
            <div class="ko-toolbar"><h3>节点调度</h3><em>{{summary(r,kind)[0]}}</em><em class="ko-sched" :class="sched.tone">{{sched.label}}</em>
              <button :disabled="pending||busy" @click="edit(...actions[0])">{{actions[0][1]}}</button>
            </div>
            <p class="ko-note">{{sched.detail}}</p>
            <div class="knm-policy">
              <details>
                <summary>节点标签 · {{Object.keys(m.labels||{}).length}}</summary>
                <div class="ko-toolbar"><input type="search" v-model="labelQuery" placeholder="搜索键或值"/><button :disabled="busy" @click="edit('label','新增标签')">新增标签</button></div>
                <div class="knm-labels">
                  <div v-for="[k,v] in nodeLabels" :key="k" class="ko-line"><code>{{k}}</code><b>{{v||'空值'}}</b><button :disabled="busy" @click="edit('label','修改标签',k,v)">编辑</button></div>
                  <small v-if="!nodeLabels.length">暂无匹配标签</small>
                </div>
              </details>
              <details :open="!!p.taints?.length">
                <summary>污点 · {{p.taints?.length||0}}</summary>
                <div class="ko-line ko-taint" v-for="t in p.taints" :key="t.key+t.effect">
                  <b>{{t.key}}{{t.value?'='+t.value:''}}</b><em>{{t.effect}}</em><small>{{taintNote(t.effect)}}</small>
                  <button :disabled="busy" @click="edit('taint','修改污点',t.key,t.value);form.effect=t.effect">编辑</button>
                </div>
                <button :disabled="busy" @click="edit('taint','新增污点')">新增污点</button>
              </details>
            </div>
          </section>
          <section class="knm knm-drain">
            <div class="knm-heading"><h3>节点排水</h3>
              <button class="knm-start" :disabled="busy||pending||!candidates" @click="startDrain">排水{{candidates?' · '+candidates+' 个 Pod':''}}</button>
            </div>
            <div v-if="!links.nodepods" class="ksv-empty">{{pending?'正在读取 Pod…':'无法读取 Pod，请刷新后重试'}}</div>
            <template v-else>
            <div class="knm-step" :class="{ready:p.unschedulable}">
              <b>{{!candidates?'当前没有可驱逐的 Pod':p.unschedulable?'已禁止调度，可逐个预演驱逐':'点击排水，先禁止调度，再逐个预演驱逐'}}</b>
              <small>集群会检查 Pod 中断预算（PDB）。每次驱逐后，请确认替代副本已就绪。</small>
            </div>
            <div class="ko-toolbar">
              <button v-for="[id,title,count] in [['all','全部',pods.length],['candidate','候选',candidates],['keep','保留',pods.length-candidates]]" :key="id" :class="{on:drainScope===id}" :aria-pressed="drainScope===id" @click="drainScope=id">{{title}} · {{count}}</button>
              <input type="search" v-model="drainQuery" placeholder="搜索 Pod、命名空间或原因"/>
            </div>
            <div class="knm-pods">
              <div class="knm-row"><span>Pod / 命名空间</span><span>状态</span><span>处理方式</span></div>
              <div class="knm-row" v-for="{pod,reason} in drainVisible" :key="pod.metadata.uid">
                <div><button @click="$emit('pod',pod)">{{pod.metadata.name}} ↗</button><small>{{pod.metadata.namespace}}</small></div>
                <span>{{pod.status?.phase||'—'}}</span>
                <small v-if="reason">{{reason}}</small>
                <button v-else-if="p.unschedulable" :disabled="busy||pending" @click="edit('evict','驱逐 Pod','',m.name,pod)">预演驱逐</button>
                <small v-else>等待禁止调度</small>
              </div>
              <div class="ksv-empty" v-if="!drainVisible.length">{{pods.length?'没有符合筛选条件的 Pod':'该节点没有 Pod'}}</div>
            </div>
            </template>
          </section>
        </template>
        <section v-if="kind==='jobs'">
          <h3>执行进度</h3><p>开始 {{date(s.startTime)}}　结束 {{date(s.completionTime)}}　重试上限 {{p.backoffLimit??6}}　耗时 {{s.startTime?Math.max(0,Math.round((Date.parse(s.completionTime||new Date())-Date.parse(s.startTime))/1000))+' 秒':'—'}}</p>
          <p v-for="c in s.conditions">{{c.type}} · {{c.reason}}　{{c.message}}</p>
        </section>
        <section v-if="kind==='cronjobs'">
          <h3>执行日历 · {{p.concurrencyPolicy||'Allow'}}</h3>
          <p>上次调度 {{date(s.lastScheduleTime)}}　最近成功 {{date(s.lastSuccessfulTime)}}</p>
          <p v-if="!p.timeZone">控制器本地时区未知，无法推算。</p>
          <div v-else>计划时间（推算） <em v-for="v in links.schedule">{{v}}</em></div>
          <h3>执行记录 · {{jobs.length}}</h3>
          <button class="ko-line" v-for="j in jobs" @click="jump('jobs',j.metadata.name,j.metadata.uid)">{{j.metadata.name}}　{{date(j.status?.startTime)}}　{{summary(j,'jobs').join(' · ')}}</button>
        </section>
        <section v-if="kind==='jobs'">
          <div class="ko-line" v-for="x in pods">
            <button @click="$emit('pod',x)">{{x.metadata.namespace}} / {{x.metadata.name}}</button>{{x.status?.phase}}
          </div>
        </section>
        <service-view v-if="kind==='services'" :key="m.uid" :service="r" :slices="links.endpointslices" :error="errors.endpointslices"
          @pod="jump('pods',$event.name,$event.uid)"><button @click="$emit('service',r)">完整服务信息</button></service-view>
        <section v-if="kind==='ingresses'||(kind==='services'&&routes.length)">
          <h3>应用路由 · {{routes.length}}</h3>
          <div class="ko-line" v-for="x in routes">
            <button @click="kind==='services'?jump('ingresses',x.ing.metadata.name,x.ing.metadata.uid):jump('services',x.svc)" :disabled="!x.svc">{{x.host}}{{x.path}} → {{x.svc||'资源后端'}} {{x.port}}</button>
            {{x.type}} <em v-if="x.tls">TLS</em><b v-if="x.missing">未找到匹配的服务端口</b>
          </div>
        </section>
        <section v-if="kind==='secrets'">
          <h3>密钥内容 · {{secretEntries.length}} 个键</h3>
          <p v-if="!secretEntries.length" class="ko-note">此 Secret 没有数据条目</p>
          <details v-for="e in secretEntries" :key="e.key" open>
            <summary>{{e.key}} <em v-if="e.binary">二进制 · Base64</em></summary>
            <div class="ko-line">
              <button @click="copyValue(e)">复制内容</button>
              <small v-if="e.binary">该值不是 UTF-8 文本，展示原始 Base64</small>
            </div>
            <pre>{{e.text??e.raw}}</pre>
          </details>
        </section>
        <section v-if="['secrets','configmaps','persistentvolumeclaims'].includes(kind)">
          <h3>Pod 引用 · {{refs.length}}</h3>
          <small v-if="links.pods&&!refs.length">当前命名空间没有 Pod 引用此资源</small>
          <div class="ko-line" v-for="x in refs"><button @click="$emit('pod',x.pod)">{{x.pod.metadata.name}}</button>{{x.text}}</div>
        </section>
        <config-reader v-if="kind==='configmaps'" :key="m.uid" :resource="r" @edit="edit('config','更新配置',$event,r.data[$event])"/>
      </div>
    </el-drawer>
      <el-dialog v-if="form" :model-value="true" append-to-body :width="form.action==='config'?'min(980px,94vw)':'min(620px,94vw)'" class="ko-dialog" :title="(form.review?'确认':'预览')+form.title" :close-on-click-modal="false" :show-close="!busy" :close-on-press-escape="!busy" @close="form=null">
        <div class="ko">
          <h3>{{cluster.name}} / {{form.pod?.metadata.namespace||m.namespace||'全群集'}} / {{form.pod?.metadata.name||m.name}}</h3>
          <small>UID　{{form.pod?.metadata.uid||m.uid}}</small>
          <div v-if="form.drain" class="knm-step">
            <b>节点排水 · {{m.name}}</b>
            <p>全部候选中已提交 {{form.drain.sent}} 个，剩余 {{form.drain.queue.length}} 个，保留 {{form.drain.kept}} 个。列表筛选不改变排水范围。</p>
            <ol class="knm-queue"><li v-for="pod in form.drain.queue" :key="pod.uid">{{pod.namespace}} / {{pod.name}}</li></ol>
            <small>{{form.pod?'仅驱逐当前 Pod，请先确认其他副本就绪。取消后节点仍保持禁止调度。':'本步仅禁止调度，后续逐个确认驱逐。维护结束后需手动解除封锁。'}}</small>
          </div>
          <p v-if="form.action==='host'">后端校验 {{links.services?(routes.some(x=>x.missing)?'有缺失服务或端口':'未发现缺失端口'):'无法核对'}} · TLS {{(p.tls||[]).flatMap(t=>t.hosts||[]).join('、')||'未声明'}}</p>
          <p v-if="form.pod">PDB · {{form.pdb||'正在核对…'}}</p>
          <fieldset :disabled="busy||!!form.review">
            <template v-if="['label','taint','selector'].includes(form.action)">
              <input v-model.trim="form.key" placeholder="键"/>
              <select v-if="form.action==='taint'" v-model="form.effect"><option>NoSchedule</option><option>PreferNoSchedule</option><option>NoExecute</option></select>
              <label v-if="form.action!=='selector'"><input type="checkbox" v-model="form.remove"/> 删除此项</label>
              <p v-if="form.action==='selector'">当前选择器 {{Object.entries(p.selector||{}).map(x=>x.join('=')).join(' · ')}}　预计匹配 {{links.pods?matches.join('、')||'无':'未知'}}</p>
              <p v-if="form.action==='label'">当前值 {{m.labels?.[form.key]??'未设置'}}</p>
            </template>
            <select v-if="form.action==='port'||form.action==='host'" v-model.number="form.index">
              <option v-for="(v,i) in (form.action==='port'?p.ports:p.rules)" :value="i">{{v.port||v.host||'*'}}</option>
            </select>
            <template v-if="form.action==='config'"><details><summary>{{form.key}} · 查看原内容</summary><pre>{{form.old}}</pre></details><textarea style="width:100%;box-sizing:border-box" aria-label="编辑配置内容" spellcheck="false" v-model="form.value" rows="14"></textarea></template>
            <input v-else-if="!form.remove&&!['suspend','cordon','evict'].includes(form.action)" v-model="form.value" :placeholder="({expand:'目标容量，例如 20Gi',host:'新域名',port:'新服务端口'})[form.action]||'新值'"/>
          </fieldset>
          <p class="ko-risk">{{({
            suspend:p.suspend?'恢复可能触发补跑，请核对遗漏周期。':'暂停 Job 会终止活跃 Pod，暂停 CronJob 只阻止后续调度。',
            run:'将新建独立 Job，可能重复处理数据。当前活跃任务 '+(s.active?.length??s.active??0),
            config:'环境变量及 subPath 挂载需重新创建 Pod 才能读取新值。不会自动重启。',
            expand:'当前申请 '+p.resources?.requests?.storage+'，只允许扩容，实际完成取决于驱动和文件系统。',
            taint:'NoExecute 可能驱逐现有 Pod。请核对容忍度。',
            evict:'请先核对 PDB 和剩余容量。直接挂载的本地目录与非托管 Pod 将被阻止。',
            host:'核对 TLS、外部 DNS 与控制器注解。此操作仅修改规则域名。',
            cordon:p.unschedulable?'解除封锁后，符合调度条件的 Pod 可以分配到该节点。':'禁止调度不会自动驱逐现有 Pod。'
          })[form.action]||'请核对目标和业务影响，提交后由集群处理。'}}</p>
          <el-alert v-if="form.error" :title="form.error" type="error" :closable="false"/>
          <p v-if="form.action==='config'">受影响引用 {{refs.length}} 项 · {{links.pods?'可见 Pod 已核对':'无法读取 Pod'}}</p>
          <pre v-if="form.action==='config'&&configDiff">{{configDiff}}</pre>
          <p v-if="form.review">权限检查 {{form.review.access}} · 服务端预演通过</p>
        </div>
        <template #footer><el-button autofocus :disabled="busy" @click="form=null">取消</el-button>
          <el-button :loading="busy" :type="form.review?'danger':'primary'" @click="apply">{{form.review?'确认'+form.title:'服务端预演'}}</el-button></template>
      </el-dialog>
    `
  }
  return {resourceBoard,inspector}
}
