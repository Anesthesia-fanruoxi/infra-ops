(() => {
const kinds = {
  home:'集群概览', nodes:'节点信息',
  deployments:'Deployment', statefulsets:'StatefulSet', daemonsets:'DaemonSet',
  pods:'Pod', jobs:'Job', cronjobs:'CronJob', services:'Service', ingresses:'Ingress',
  configmaps:'配置 ConfigMap', secrets:'密钥 Secret', persistentvolumeclaims:'存储卷 PVC', events:'事件'
}
const controllers = ['deployments','statefulsets','daemonsets']
const summary=['namespaces','nodes','nodemetrics','storageclasses','clusterclaims']
const captions={namespaces:'命名空间',nodes:'节点',nodemetrics:'节点用量',storageclasses:'存储类',clusterclaims:'全集群 PVC'}

function quantity(v){
  const m=/^([\d.]+)(.*)$/.exec(v)
  return m ? Number(m[1])*({'':1,n:1e-9,u:1e-6,m:1e-3,Ki:1024,Mi:1048576,Gi:1073741824,K:1e3,M:1e6,G:1e9}[m[2]]??NaN) : NaN
}
const needsAttention = p=>!['Running','Succeeded'].includes(status(p,'pods'))
const matches = (pod,selector)=>{
  const labels=pod.metadata.labels||{}
  return Object.entries(selector.matchLabels||{}).every(([k,v])=>labels[k]===v) &&
    (selector.matchExpressions||[]).every(({key,operator,values})=>{
      const has=Object.hasOwn(labels,key)
      switch(operator){
        case 'In': return has&&values.includes(labels[key])
        case 'NotIn': return !has||!values.includes(labels[key])
        case 'Exists': return has
        case 'DoesNotExist': return !has
        default:return false
      }
    })
}

async function call(x, path='', params={}, method='get', data) {
  const url = '/k8s' + (x ? '/'+x.id : '') + path
  const r = await api({url,method,data,params:{...params,rev:x?.revision},silent:true})
  if (r.code) throw Error(r.message)
  return r.data
}
function status(r,k) {
  const s=r.status||{}
  switch(k){
    case 'nodes': return s.conditions?.find(c=>c.type==='Ready')?.status==='True'?'Ready':'NotReady'
    case 'secrets': return r.type+' · '+r.keyCount+' 键'
    case 'configmaps': return Object.keys(r.data||{}).length+Object.keys(r.binaryData||{}).length+' 键'
    case 'persistentvolumeclaims': return s.phase
    case 'pods': return s.containerStatuses?.find(c=>c.state.waiting)?.state.waiting.reason || (s.phase==='Running' && !s.conditions?.some(c=>c.type==='Ready'&&c.status==='True')?'NotReady':s.phase)
    case 'deployments': case 'statefulsets': return (s.readyReplicas||0)+' / '+r.spec.replicas
    case 'daemonsets': return s.numberReady+' / '+s.desiredNumberScheduled
    case 'events': return r.type
    case 'services': return r.spec.clusterIP
    case 'jobs': return s.failed?'Failed':s.succeeded?'Succeeded':'Active'
    case 'cronjobs': return r.spec.schedule
    case 'ingresses': return r.spec.rules?.map(i=>i.host).join(', ')
    default:return s.phase
  }
}
function roles(node){
  const labels=node.metadata.labels||{}
  const names=Object.keys(labels).filter(k=>k.startsWith('node-role.kubernetes.io/')).map(k=>k.split('/')[1])
  if(labels['kubernetes.io/role'])names.push(labels['kubernetes.io/role'])
  return [...new Set(names)].join(' / ')||'未标注角色'
}
const canDelete=p=>!!p.metadata.uid&&!p.metadata.deletionTimestamp
const mutationDialog={
  props:['job','cluster'],emits:['dismiss','changed'],
  data(){return {busy:false,done:false,processed:0,failed:[],replicas:this.job.targets[0].spec.replicas??1}},
  computed:{
    removing(){return this.job.action==='delete'},
    title(){return this.removing?'删除 '+this.job.targets.length+' 个 Pod':this.job.action==='scale'?'调整副本数':'滚动重启'},
    namespaces(){return [...new Set(this.job.targets.map(r=>r.metadata.namespace))].join('、')}
  },
  methods:{
    async submit(){
      if(this.busy||this.done)return
      this.busy=true
      for(const r of this.job.targets){
        const m=r.metadata
        try{
          if(this.removing)await call(this.cluster,'/pods/'+m.namespace+'/'+m.name,{uid:m.uid},'delete')
          else await call(this.cluster,'/deployments/'+m.namespace+'/'+m.name+'/'+this.job.action,{},'patch',{version:m.resourceVersion,replicas:this.replicas})
        }catch(e){this.failed.push(m.namespace+' / '+m.name+' · '+e.message)}
        this.processed++
      }
      this.done=true;this.busy=false
      this.$emit('changed')
      if(!this.failed.length){ElMessage.success(this.title+'请求已提交');this.$emit('dismiss')}
    }
  },
  template:`
  <el-dialog :model-value="true" class="km-confirm" append-to-body width="min(540px,92vw)" :close-on-click-modal="false" :show-close="!busy" :close-on-press-escape="!busy" @close="$emit('dismiss')">
    <template #header><div class="km-heading" :class="{danger:removing}"><i>{{removing?'!':'↻'}}</i><div><strong>{{title}}</strong><small>{{cluster.name}}　/　{{namespaces}}</small></div></div></template>
    <template v-if="!done">
      <div class="km-list"><div v-for="r in job.targets" :key="r.metadata.uid"><b>{{r.metadata.name}}</b><small>{{r.metadata.namespace}} · {{removing?(r.spec.nodeName||'未调度'):'Deployment'}}</small></div></div>
      <p v-if="removing">确认删除以上 Pod？容器将终止，本地临时数据可能丢失。控制器可能自动创建替代 Pod。</p>
      <template v-else-if="job.action==='scale'"><div class="km-scale">当前 {{job.targets[0].spec.replicas}} 个副本 → <el-input-number v-model="replicas" :min="0" :precision="0" :disabled="busy"/></div><p v-if="replicas===0">缩至 0 将停止该工作负载。</p></template>
      <p v-else>将按 Deployment 的更新策略替换 Pod，请确认服务能够承受重启。</p>
    </template>
    <template v-else><b>已提交 {{processed-failed.length}} 项，失败 {{failed.length}} 项</b><div class="km-list"><div v-for="msg in failed" :key="msg">{{msg}}</div></div></template>
    <template #footer><el-button :disabled="busy" @click="$emit('dismiss')">{{done?'关闭':'取消'}}</el-button>
      <el-button v-if="!done" :type="removing?'danger':'primary'" :loading="busy" :disabled="job.action==='scale'&&!Number.isInteger(replicas)" @click="submit">{{busy?processed+' / '+job.targets.length:'确认'+title}}</el-button>
    </template>
  </el-dialog>`
}
const nodePanel={
  components:{mutationDialog},
  props:['cluster','initial','startTab'],
  emits:['tabchange','openpod'],
  data(){return {selected:[],job:null,wide:false,n:this.initial,tab:this.startTab||'pods',query:'',ns:'',mode:'active',pods:[],events:[],usage:null,busy:false,errors:{},seq:0}},
  computed:{
    meters(){
      return [['cpu','CPU'],['memory','内存'],['pods','活跃 Pod']].map(([key,label])=>{
        const raw=key==='pods'?(this.errors.nodepods||this.busy?undefined:String(this.active.length)):this.usage?.[key]
        const max=key==='pods'?this.n.status.allocatable?.pods:this.n.status.capacity?.[key]
        const pct=quantity(raw)/quantity(max)*100
        return {key,label,value:this.format(key,raw),max:this.format(key,max),pct:Number.isFinite(pct)?+pct.toFixed(1):null}
      })
    },
    conditions(){return this.n.status.conditions||[]},
    facts(){
      return ['系统','架构','内核','运行时','Pod CIDR','创建时间'].map(k=>[k,this.system[k]||'—'])
    },
    ready(){return this.conditions.find(c=>c.type==='Ready')?.status||'Unknown'},
    labels(){return this.n.metadata.labels||{}},
    taints(){return this.n.spec.taints||[]},
    spaces(){return [...new Set(this.pods.map(p=>p.metadata.namespace))].sort()},
    active(){return this.pods.filter(p=>!['Failed','Succeeded'].includes(p.status?.phase))},
    visible(){
      return this.pods.filter(p=>(!this.ns||p.metadata.namespace===this.ns)&&
        (this.mode==='all'||(this.mode==='active'?!['Failed','Succeeded'].includes(p.status?.phase):needsAttention(p)))&&
        [p.metadata.name,p.metadata.namespace,p.status?.podIP,this.owner(p),...p.spec.containers.map(c=>c.image)].join(' ').toLowerCase().includes(this.query.trim().toLowerCase()))
    },
    system(){
      const s=this.n.status,i=s.nodeInfo||{},m=this.n.metadata
      return {'节点角色':roles(this.n),'创建时间':this.date(m.creationTimestamp),'系统':i.osImage,'架构':i.architecture,'内核':i.kernelVersion,'运行时':i.containerRuntimeVersion,'Kubelet':i.kubeletVersion,'Kube Proxy':i.kubeProxyVersion,'地址':s.addresses?.map(a=>a.type+' · '+a.address).join(' / '),'Pod CIDR':this.n.spec.podCIDRs?.join(', ')||this.n.spec.podCIDR,'区域':this.labels['topology.kubernetes.io/region'],'可用区':this.labels['topology.kubernetes.io/zone'],'实例类型':this.labels['node.kubernetes.io/instance-type'],'Provider ID':this.n.spec.providerID,'节点 UID':m.uid}
    },
    resources(){
      const s=this.n.status
      return Object.keys(s.capacity||{}).map(key=>{
        const raw=key==='pods'?(this.errors.nodepods?undefined:String(this.active.length)):this.usage?.[key]
        return {key,used:this.format(key,raw),alloc:this.format(key,s.allocatable?.[key]),capacity:this.format(key,s.capacity[key])}
      })
    }
  },
  mounted(){
    this.observer=new ResizeObserver(([entry])=>{this.wide=entry.contentRect.width>=1450})
    this.observer.observe(this.$el)
    this.reload()
  },
  beforeUnmount(){this.observer.disconnect();this.seq++},
  methods:{
    roles,status,
    canDelete,
    goSection(key){this.tab=key;this.$nextTick(()=>this.$refs.sections.$el.scrollIntoView({block:"start"}))},
    conditionState(c){
      if(c.status==='Unknown')return '未知'
      if(c.type==='Ready')return c.status==='True'?'正常':'异常'
      if(['MemoryPressure','PIDPressure','DiskPressure','NetworkUnavailable'].includes(c.type))return c.status==='False'?'正常':'异常'
      return c.status
    },
    format(key,v){
      if(v==null)return '—'
      const num=quantity(v)
      if(!Number.isFinite(num))return v
      if(key==='cpu')return +num.toFixed(3)+' 核'
      if(['memory','ephemeral-storage'].includes(key))return (num/2**30).toFixed(2)+' GiB'
      return v
    },
    date(v){return v?new Date(v).toLocaleString():'—'},
    owner(p){const o=p.metadata.ownerReferences?.find(x=>x.controller);return o?o.kind+' / '+o.name:'—'},
    async reload(){
      const seq=++this.seq,name=this.n.metadata.name
      this.busy=true;this.errors={};this.pods=[];this.events=[];this.usage=null
      await Promise.all(Object.entries({nodeinfo:'节点信息（保留上次数据）',nodepods:'节点 Pod',nodeevents:'节点事件',nodeusage:'实时用量'}).map(async ([key,title])=>{
        try{
          const d=await call(this.cluster,'/'+key,{name})
          if(seq!==this.seq)return
          if(key==='nodeinfo')this.n=d
          if(key==='nodeusage')this.usage=d.usage
          if(key==='nodepods')this.pods=d.items.filter(p=>p.spec.nodeName===name)
          if(key==='nodeevents')this.events=d.items.filter(e=>e.involvedObject?.kind==='Node'&&e.involvedObject.name===name)
            .sort((a,b)=>this.eventTime(b).localeCompare(this.eventTime(a)))
        }catch(e){if(seq===this.seq)this.errors[key]=title+' · '+e.message}
      }))
      if(seq===this.seq)this.busy=false
    },
    eventTime(e){return e.series?.lastObservedTime||e.lastTimestamp||e.eventTime||e.metadata.creationTimestamp}
  },
  template:`
  <section class="kn">
    <div class="kn-banner">
      <div class="kn-identity">
        <small>{{cluster.name}}　/　{{roles(n)}}</small>
        <h2>{{n.metadata.name}}</h2>
        <div>{{n.status.addresses?.find(a=>a.type==='InternalIP')?.address}}　·　{{n.status.nodeInfo?.kubeletVersion}}</div>
        <div class="kn-badges">
          <button :class="{bad:ready!=='True'}" @click="tab='health'">{{ready==='True'?'● Ready':ready==='False'?'● NotReady':'状态未知'}}</button>
          <button :class="{bad:n.spec.unschedulable}" @click="tab='labels'">{{n.spec.unschedulable?'已封锁':'未封锁'}} · {{taints.length}} 污点</button>
        </div>
      </div>
      <button class="kn-dial" v-for="m in meters" :key="m.key" @click="tab=m.key==='pods'?'pods':'system'">
        <svg viewBox="0 0 84 84"><circle cx="42" cy="42" r="35"/><circle cx="42" cy="42" r="35" pathLength="100" :stroke-dasharray="Math.min(100,m.pct||0)+' 100'"/><text x="42" y="47" text-anchor="middle">{{m.pct==null?'—':m.pct+'%'}}</text></svg>
        <span>{{m.label}}<b>{{m.value}}</b><small>/ {{m.max}}</small></span>
      </button>
    </div>
    <el-alert v-for="msg in errors" :key="msg" :title="msg" type="warning" :closable="false"/>
    <details class="kn-summary" open>
      <summary>节点概况</summary>
      <div class="kn-overview">
        <section class="kn-state">
          <header>节点状态 <button @click="goSection('health')">健康详情 ↗</button></header>
          <table>
            <thead><tr><th>检查项</th><th>状态</th><th>原因</th><th>说明</th><th>最近心跳</th><th>状态变更</th></tr></thead>
            <tbody><tr v-for="c in conditions" :key="c.type">
              <td>{{c.type}}</td><td><b :data-state="conditionState(c)">{{conditionState(c)}}</b></td>
              <td>{{c.reason}}</td><td>{{c.message}}</td><td>{{date(c.lastHeartbeatTime)}}</td><td>{{date(c.lastTransitionTime)}}</td>
            </tr></tbody>
          </table>
        </section>
        <section>
          <header>最近事件 <button @click="goSection('events')">全部事件 ↗</button></header>
          <div v-if="!events.length">{{errors.nodeevents?'读取失败':busy?'读取中…':'暂无节点事件'}}</div>
          <div v-for="e in events.slice(0,3)" :key="e.metadata.uid"><strong>{{e.reason}}</strong> · {{date(eventTime(e))}}<br>{{e.message}}</div>
        </section>
        <section>
          <header>系统与网络 <button @click="goSection('system')">资源详情 ↗</button></header>
          <div v-for="[key,value] in facts" :key="key"><label>{{key}}</label>{{value}}</div>
        </section>
        <section>
          <header>调度策略 <button @click="goSection('labels')">标签 {{Object.keys(labels).length}} ↗</button></header>
          <div>{{n.spec.unschedulable?'已封锁':'未封锁'}} · {{taints.length}} 个污点</div>
          <div v-for="t in taints" :key="t.key+t.effect">{{t.key}}{{t.value?' = '+t.value:''}}　<b>{{t.effect}}</b></div>
        </section>
      </div>
    </details>
    <el-tabs ref="sections" v-model="tab" @tab-change="$emit('tabchange',$event)">
      <el-tab-pane label="容器组 Pod" name="pods">
        <div class="kn-tools">
          <el-input v-model="query" clearable placeholder="名称、IP、镜像或控制器"/>
          <el-select v-model="ns" clearable filterable placeholder="全部命名空间"><el-option v-for="s in spaces" :key="s" :value="s"/></el-select>
          <el-radio-group v-model="mode"><el-radio-button label="active">活跃</el-radio-button><el-radio-button label="alerts">异常</el-radio-button><el-radio-button label="all">全部</el-radio-button></el-radio-group>
          <span v-if="!busy&&!errors.nodepods">{{visible.length}} 个</span>
          <el-button type="danger" plain :disabled="!selected.length" @click="job={action:'delete',targets:selected.slice()}">批量删除 ({{selected.length}})</el-button>
        </div>
        <el-table v-loading="busy" :data="visible" @selection-change="selected=$event" :empty-text="errors.nodepods?'读取失败':'暂无匹配 Pod'" stripe>
          <el-table-column type="selection" width="42" :selectable="canDelete"/>
          <el-table-column type="expand"><template #default="{row:p}">
            <div class="kn-extra">所属控制器　{{owner(p)}}<p v-for="c in p.spec.containers" :key="c.name">{{c.name}}　{{c.image}}</p>
              <p>{{p.status?.message}}</p>
              <el-button type="primary" plain @click="$emit('openpod',p,true)">容器日志</el-button>
              <el-button @click="$emit('openpod',p,false)">进入 Pod 详情</el-button>
            </div>
          </template></el-table-column>
          <el-table-column label="Pod" min-width="225"><template #default="{row:p}"><el-link type="primary" @click="$emit('openpod',p,false)">{{p.metadata.name}}</el-link></template></el-table-column>
          <el-table-column label="命名空间" prop="metadata.namespace" min-width="125" sortable/>
          <el-table-column v-if="wide" label="所属控制器" min-width="200" show-overflow-tooltip><template #default="{row:p}">{{owner(p)}}</template></el-table-column>
          <el-table-column v-if="wide" label="容器镜像" min-width="230" show-overflow-tooltip><template #default="{row:p}">{{p.spec.containers.map(c=>c.image).join(', ')}}</template></el-table-column>
          <el-table-column label="状态" min-width="135"><template #default="{row:p}"><el-tag :type="['Running','Succeeded'].includes(status(p,'pods'))?'success':'warning'">{{p.metadata.deletionTimestamp?'Terminating':status(p,'pods')}}</el-tag></template></el-table-column>
          <el-table-column label="就绪" width="65"><template #default="{row:p}">{{p.status?.containerStatuses?.filter(c=>c.ready).length||0}}/{{p.spec.containers.length}}</template></el-table-column>
          <el-table-column label="重启" width="70"><template #default="{row:p}">{{p.status?.containerStatuses?.reduce((a,c)=>a+c.restartCount,0)||0}}</template></el-table-column>
          <el-table-column label="Pod IP" prop="status.podIP" min-width="130"/>
          <el-table-column label="操作" width="80" fixed="right"><template #default="{row:p}"><el-button type="danger" link :disabled="!canDelete(p)" @click="job={action:'delete',targets:[p]}">删除</el-button></template></el-table-column>
        </el-table>
        <mutation-dialog v-if="job" :cluster="cluster" :job="job" @dismiss="job=null" @changed="reload"/>
      </el-tab-pane>
      <el-tab-pane label="调度与标签" name="labels">
        <h3>{{n.spec.unschedulable?'不可调度 · 已封锁':'未封锁 · 调度仍受污点、亲和性和资源限制'}}</h3>
        <h4>污点 · {{taints.length}}</h4>
        <el-table :data="taints" empty-text="无污点">
          <el-table-column prop="key" label="键"/><el-table-column prop="value" label="值"/>
          <el-table-column prop="effect" label="效果"/>
          <el-table-column label="作用"><template #default="{row:t}">{{({NoSchedule:'阻止未容忍的 Pod 调度',PreferNoSchedule:'尽量避免调度',NoExecute:'阻止调度并驱逐未容忍的 Pod'})[t.effect]}}</template></el-table-column>
        </el-table>
        <h4>标签 · {{Object.keys(labels).length}}</h4>
        <dl><template v-for="(v,k) in labels" :key="k"><dt>{{k}}</dt><dd>{{v||'（空值）'}}</dd></template></dl>
      </el-tab-pane>
      <el-tab-pane label="资源与系统" name="system">
        <el-table :data="resources"><el-table-column prop="key" label="资源"/><el-table-column prop="used" label="当前用量"/><el-table-column prop="alloc" label="可分配总量"/><el-table-column prop="capacity" label="容量"/></el-table>
        <dl><template v-for="(v,k) in system" :key="k"><dt>{{k}}</dt><dd>{{v||'—'}}</dd></template></dl>
      </el-tab-pane>
      <el-tab-pane label="健康状况" name="health">
        <div class="kn-health">
        <article v-for="c in conditions" :key="c.type">
          <h4>{{({Ready:'节点就绪',MemoryPressure:'内存压力',DiskPressure:'磁盘压力',PIDPressure:'进程压力',NetworkUnavailable:'网络不可用'})[c.type]||c.type}}</h4>
          <strong>{{c.type}}</strong>　<el-tag :type="c.status==='Unknown'?'warning':(c.type==='Ready'?c.status==='True':c.status==='False')?'success':'danger'">{{c.status}}</el-tag>
          <p>{{c.reason}} · {{c.message}}</p>最近心跳 {{date(c.lastHeartbeatTime)}}　状态变更 {{date(c.lastTransitionTime)}}
        </article></div>
      </el-tab-pane>
      <el-tab-pane label="节点事件" name="events">
        <el-empty v-if="!busy&&!errors.nodeevents&&!events.length" description="暂无节点事件"/>
        <article v-for="e in events" :key="e.metadata.uid"><el-tag :type="e.type==='Warning'?'warning':'info'">{{e.type}}</el-tag>　<b>{{e.reason}}</b>　{{date(eventTime(e))}}　× {{e.series?.count||e.count||1}}<p>{{e.message}}</p></article>
      </el-tab-pane>
    </el-tabs>
  </section>`
}
function logTimestamp(text){
  return text.match(/^\s*\[?(?:\d{4}[-/]\d{2}[-/]\d{2}[T ]|\d{2}-\d{2} )?\d{2}:\d{2}:\d{2}(?:[.,]\d{1,9})?(?:Z|[+-]\d{2}:?\d{2})?\]?/)?.[0]||''
}
const podTerminal={
  props:['cluster','pod','initialContainer'],
  emits:['fullscreen'],
  data(){return {eye:localStorage.getItem('k8s.log.eye')!=='off',name:this.initialContainer||this.pod.spec.containers[0].name,tail:300,lines:[],queue:[],serial:0,stream:null,
    paused:false,reading:false,full:false,query:'',word:'',index:0,state:'连接中',draining:false}},
  computed:{
    held(){return this.paused||this.reading||!!this.word},
    hits(){return this.word?this.lines.filter(l=>l.text.toLowerCase().includes(this.word.toLowerCase())):[]},
    current(){return this.hits[this.index]?.id}
  },
  mounted(){
    this.connect()
    this.timer=setInterval(this.flush,100)
    window.addEventListener('keydown',this.key,true)
  },
  beforeUnmount(){
    clearInterval(this.timer)
    window.removeEventListener('keydown',this.key,true)
    this.stop()
  },
  methods:{
    stop(){this.stream?.close();this.stream=null},
    clear(){
      this.lines=[];this.queue=[];this.query=this.word='';this.index=0
      this.reading=this.paused=this.draining=false
    },
    connect(){
      this.stop();this.clear();this.state='连接中'
      const m=this.pod.metadata
      const args=new URLSearchParams({rev:this.cluster.revision,ns:m.namespace,name:m.name,container:this.name,tail:this.tail})
      const es=Vue.markRaw(new EventSource('/api/k8s/'+this.cluster.id+'/logs/stream?'+args))
      this.stream=es
      const end=msg=>{if(this.stream===es){this.stop();this.state=msg}}
      es.addEventListener('connected',()=>{if(this.stream===es)this.state='实时追踪'})
      es.addEventListener('lines',e=>{
        if(this.stream!==es)return
        for(const raw of JSON.parse(e.data)){
          const text=raw.replace(/\r?\n$/,'')
          const tone=/\b(error|fatal|panic|exception)\b/i.test(text)?'err':/\bwarn(ing)?\b/i.test(text)?'warn':''
          this.queue.push({id:++this.serial,text,tone,time:logTimestamp(text)})
          if(this.held&&this.queue.length>=500){end('已积压 500 行，请重连');break}
          if(this.queue.length>=2000){end('日志过快，请重连');break}
        }
      })
      es.addEventListener('ended',()=>end('日志已结束'))
      es.addEventListener('fault',e=>end(JSON.parse(e.data)))
      es.onerror=()=>end('连接中断，请重连')
    },
    flush(){
      if(this.held){this.draining=this.queue.length>0;return}
      if(!this.queue.length){this.draining=false;return}
      const count=this.draining?Math.max(4,Math.ceil(this.queue.length/40)):500
      this.lines.push(...this.queue.splice(0,count))
      if(this.lines.length>2000)this.lines.splice(0,this.lines.length-2000)
      this.bottom()
    },
    bottom(){this.$nextTick(()=>{const box=this.$refs.box;if(box&&!this.held)box.scrollTop=box.scrollHeight})},
    live(){this.query=this.word='';this.paused=this.reading=false;this.bottom()},
    scroll({target:b}){if(!this.word)this.reading=b.scrollHeight-b.scrollTop-b.clientHeight>8},
    search(dir=1){
      if(!this.query){this.live();return}
      if(this.query!==this.word){this.word=this.query;this.index=0}
      else if(this.hits.length)this.index=(this.index+dir+this.hits.length)%this.hits.length
      this.$nextTick(()=>this.$refs.box?.querySelector('.kl-current')?.scrollIntoView({block:'center'}))
    },
    saveEye(value){localStorage.setItem('k8s.log.eye',value?'on':'off')},
    tokens(line){
      const out=[]
      let offset=0
      this.parts(line.text).forEach((part,i)=>{
        const cut=Math.max(0,line.time.length-offset)
        if(i%2)out.push({text:part,style:'hit'})
        else {
          if(cut)out.push({text:part.slice(0,cut),style:'kl-time'})
          if(part.length>cut)out.push({text:part.slice(cut),style:''})
        }
        offset+=part.length
      })
      return out
    },
    parts(line){
      if(!this.word)return [line]
      const escaped=this.word.replace(/[.*+?^${}()|[\]\\]/g,'\\$&')
      return line.split(new RegExp('('+escaped+')','ig'))
    },
    fullscreen(){this.full=!this.full;this.$emit('fullscreen',this.full);this.bottom()},
    key(e){
      if((e.ctrlKey||e.metaKey)&&e.key.toLowerCase()==='f'){
        e.preventDefault();e.stopPropagation();this.$refs.search.focus()
      }else if(e.key==='Escape'&&this.full){
        e.preventDefault();e.stopImmediatePropagation();this.fullscreen()
      }
    }
  },
  template:`
    <div class="kw-log" :class="{'kl-eye':eye}">
      <div class="kc-bar kl-tools">
        <el-select style="width:165px" v-model="name" @change="connect"><el-option v-for="c in [...pod.spec.containers,...(pod.spec.initContainers||[]),...(pod.spec.ephemeralContainers||[])]" :key="c.name" :value="c.name"/></el-select>
        <el-select style="width:115px" v-model="tail" @change="connect"><el-option v-for="n in [100,300,500,1000]" :key="n" :label="'最近 '+n+' 行'" :value="n"/></el-select>
        <span :class="{offline:!stream}">{{state}} · {{lines.length}} 行</span>
        <el-input ref="search" style="width:205px" v-model="query" clearable @clear="live" placeholder="Ctrl+F 搜索，回车定位" @keydown.enter.prevent="search()" @keydown.up.prevent="search(-1)" @keydown.down.prevent="search()"/>
        <template v-if="word"><span>{{hits.length?index+1:0}} / {{hits.length}}</span><el-button @click="search(-1)">↑</el-button><el-button @click="search()">↓</el-button></template>
        <el-button v-if="held||draining" type="primary" @click="live">回到最新 · {{queue.length}}</el-button>
        <el-button @click="paused?live():paused=true">{{paused?'恢复追踪':'暂停追踪'}}</el-button>
        <el-button @click="connect">重连</el-button><el-button @click="clear">清屏</el-button>
        <el-switch v-model="eye" active-text="护眼模式" @change="saveEye"/>
        <el-button @click="fullscreen">{{full?'退出全屏':'全屏'}}</el-button>
      </div>
      <div ref="box" class="kw-code kl-box" @scroll="scroll">
        <div v-for="l in lines" :key="l.id" :class="[l.tone,{'kl-current':l.id===current}]"><template v-if="word"><span v-for="(part,i) in tokens(l)" :key="i" :class="part.style">{{part.text}}</span></template><template v-else><span class="kl-time">{{l.time}}</span>{{l.text.slice(l.time.length)}}</template></div>
        <span v-if="!lines.length">{{state}} · 暂无日志</span>
      </div>
    </div>`
}
window.ClusterPage = {
  components:{nodePanel,podTerminal,mutationDialog,containerTerminal:window.K8sContainerTerminal,containerFiles:window.K8sContainerFiles,workPanel:window.makeWorkPanel({call,status,quantity,kinds})},
  props:{standalone:Number},
  data:()=>({clusters:[],q:'',editing:null,busy:false,active:null,mode:localStorage.k8sMode||'inline',
    kinds,summary,controllers,captions,storageDetail:null,storageTab:'sc',kind:'home',ns:'default',spaces:[],filter:'',rows:[],cards:{},error:'',loading:false,
    controller:null,job:null,selected:[],workView:'cards',workFilter:'all',rank:'all',claimFilter:'',inventory:{},order:'name',failures:{},onlyAlerts:false,source:null,detailKind:'',
    seq:0,nodeView:'split',nodeTab:'pods',nodeDetail:null,detail:null,container:'',logFull:false,execTarget:null,filesTarget:null,win:window.__INFRA_WIN__}),
  computed:{
    visible(){return this.clusters.filter(x=>x.name.toLowerCase().includes(this.q.toLowerCase()))},
    clusterView(){return ['home','nodes'].includes(this.kind)},
    isPod(){return this.kind==='pods'},
    spacesShown(){
      const list=(this.inventory.namespaces||[]).filter(x=>x.metadata.name.includes(this.filter.trim().toLowerCase()))
      return list.sort((a,b)=>this.order==='name'?a.metadata.name.localeCompare(b.metadata.name):Date.parse(b.metadata.creationTimestamp)-Date.parse(a.metadata.creationTimestamp))
    },
    ranked(){
      const key=this.rank
      return key==='all'?this.compute:[...this.compute].sort((a,b)=>(b[key]??-1)-(a[key]??-1))
    },
    gauges(){
      const nodes=this.compute
      const ratio=(a,b)=>b?+(100*a/b).toFixed(1):null
      const load=k=>nodes.some(n=>n[k]==null)?null:ratio(nodes.reduce((a,n)=>a+n[k]*n[k+'Cap']/100,0),nodes.reduce((a,n)=>a+n[k+'Cap'],0))
      const ready=nodes.filter(n=>n.ready==='Ready').length
      const claims=this.inventory.clusterclaims||[]
      const bound=claims.filter(c=>c.status.phase==='Bound').length
      return [
        ['节点就绪',ratio(ready,nodes.length),this.cards.nodes==null?'—':ready+' / '+nodes.length,'#55f2cf','nodes'],
        ['CPU 使用率',load('cpuPct'),'按负载排序','#6ddfff','cpuPct'],
        ['内存使用率',load('memPct'),'按负载排序','#c1a2ff','memPct'],
        ['PVC 已绑定',ratio(bound,claims.length),this.cards.clusterclaims==null?'—':bound+' / '+claims.length,'#ffbf88','pvc']
      ]
    },
    distribution(){
      const groups=new Map()
      for(const c of this.inventory.clusterclaims||[]){
        const key=c.spec.storageClassName||'未指定'
        groups.set(key,(groups.get(key)||0)+1)
      }
      return [...groups].sort((a,b)=>b[1]-a[1])
    },
    compute(){
      const metrics=new Map((this.inventory.nodemetrics||[]).map(m=>[m.metadata.name,m.usage]))
      return (this.inventory.nodes||[]).map(node=>{
        const name=node.metadata.name, usage=metrics.get(name),cap=node.status.capacity||{}
        const fmt=(v,unit)=>Number.isFinite(v)?v.toFixed(2)+unit:'—'
        const pct=k=>Number.isFinite(quantity(usage?.[k]))&&quantity(cap[k])>0?100*quantity(usage[k])/quantity(cap[k]):null
        return {name,node,ip:this.ip(node),ready:status(node,'nodes'),
          cpuPct:pct('cpu'),memPct:pct('memory'),cpuPctCap:quantity(cap.cpu),memPctCap:quantity(cap.memory),
          cpu:fmt(quantity(usage?.cpu),'')+' / '+(cap.cpu||'—')+' 核',
          mem:fmt(quantity(usage?.memory)/2**30,'')+' / '+fmt(quantity(cap.memory)/2**30,' GiB')}
      })
    },
    workload(){return controllers.includes(this.kind)},
    workStats(){
      const counts={all:this.rows.length,ready:0,warn:0,idle:0}
      for(const r of this.rows)counts[this.health(r)]++
      return Object.entries({all:'全部',ready:'已就绪',warn:'副本未就绪',idle:'期望为零'}).map(([key,label])=>({key,label,count:counts[key]}))
    },
    results(){return this.rows.filter(r=>{
      if(this.workload&&this.workFilter!=='all'&&this.health(r)!==this.workFilter)return false
      if(this.onlyAlerts&&!needsAttention(r))return false
      if(this.source&&!matches(r,this.source.spec.selector))return false
      return [this.workload?r.spec.template.spec.containers.map(c=>c.name+' '+c.image).join(' '):'',this.kind==='nodes'?this.ip(r)+' '+roles(r):'',this.kind==='services'?this.svcSearch(r):'',r.metadata.name,r.metadata.namespace,r.message,r.spec?.nodeName,status(r,this.kind)].join(' ').toLowerCase().includes(this.filter.toLowerCase())
    })},
    svcSummary(){
      const counts=new Map()
      for(const r of this.results){const t=this.svcType(r);counts.set(t,(counts.get(t)||0)+1)}
      return [...counts].map(([type,count])=>({type,count})).sort((a,b)=>b.count-a.count)
    }
  },
  mounted(){this.list()},
  beforeUnmount(){this.seq++;this.logFull=false},
  methods:{
    jump(key){
      if(key==='nodes')return this.select('nodes')
      if(key==='pvc'){this.storageTab='pvc';this.claimFilter=''}
      else this.rank=key
      const panel=this.$refs[key==='pvc'?'storage':'compute']
      panel.scrollTop=0
      panel.scrollIntoView({block:'nearest',behavior:matchMedia('(prefers-reduced-motion: reduce)').matches?'instant':'smooth'})
      panel.focus({preventScroll:true})
    },
    tint(name){
      return { '--h': [218,167,260,332,194,28][Array.from(name).reduce((a,c)=>a+c.charCodeAt(0),0)%6] }
    },
    status,
    svcType(r){return r.spec?.type||'ClusterIP'},
    svcExtraAddresses(r){
      const out=[],s=r.spec||{}
      for(const ip of s.externalIPs||[])out.push({label:'External IP',value:ip})
      if(s.loadBalancerIP)out.push({label:'LoadBalancer IP',value:s.loadBalancerIP})
      if(s.externalName)out.push({label:'ExternalName',value:s.externalName})
      for(const i of r.status?.loadBalancer?.ingress||[]){const value=i.ip||i.hostname;if(value)out.push({label:'Ingress',value})}
      return out
    },
    svcSearch(r){
      const s=r.spec||{}
      return [this.svcType(r),s.clusterIP,s.externalName,...(s.externalIPs||[]),
        ...(s.ports||[]).map(p=>[p.name,p.protocol,p.port,p.targetPort,p.nodePort].filter(v=>v!=null).join(' ')),
        ...Object.entries(s.selector||{}).map(([k,v])=>k+'='+v),
        ...(r.status?.loadBalancer?.ingress||[]).map(i=>i.ip||i.hostname||'')].join(' ')
    },
    async list(){
      try{
        this.clusters=await call()
        if(this.standalone){
          const x=this.clusters.find(x=>x.id===this.standalone)
          if(!x)throw Error('连接已删除，请关闭窗口')
          this.enter(x)
        }else this.clusters.forEach(x=>this.test(x))
      }catch(e){ElMessage.error(e.message)}
    },
    async test(x){
      x.info=null;x.failure=''
      try{x.info=await call(x,'/version')}
      catch(e){x.failure=e.message}
    },
    async importConfig(event){
      const file=event.target.files[0], form=this.editing
      if(!file)return
      event.target.value=''
      if(file.size>2097152)return ElMessage.error('配置文件不能超过 2 MB')
      try{
        form.config=await file.text()
        form.filename=file.name
      }catch{ElMessage.error('无法读取配置文件')}
    },
    async save(){
      this.busy=true
      try{
        const x=this.editing
        await call(null,'',{rev:x.revision},'post',{id:x.id,name:x.name.trim(),config:x.config.trim()})
        this.editing=null;await this.list()
      }catch(e){ElMessage.error(e.message)}finally{this.busy=false}
    },
    async remove(x){
      if(!await ElMessageBox.confirm('仅移除本地连接「'+x.name+'」，远端集群不受影响。','移除连接').then(()=>true,()=>false))return
      try{await call(x,'',{},'delete');await this.list()}catch(e){ElMessage.error(e.message)}
    },
    async openCluster(x,mode){
      try{
        if(mode==='external')await window.wails.Call.ByName('infra-ops/desktop.ClusterWindows.Open',x.id)
        else this.enter(x)
        localStorage.k8sMode=this.mode=mode
      }catch(e){ElMessage.error('打开失败：'+e.message)}
    },
    enter(x){
      this.nodeDetail=null;this.nodeTab='pods';this.claimFilter='';this.active=x;this.ns='default';this.spaces=[];this.select('home')
      this.test(x)
    },
    close(){
      if(this.standalone)return window.__INFRA_WIN__?.close()
      this.seq++;this.logFull=false;this.active=null;this.detail=null;this.rows=[]
    },
    select(k){this.controller=null;this.selected=[];this.workFilter='all';this.logFull=false;this.kind=k;this.filter='';this.onlyAlerts=false;this.source=null;this.detail=null;this.refresh()},
    scope(ns,k='deployments',alerts=false){
      this.ns=ns||'default';this.select(k);this.onlyAlerts=alerts
    },
    showPods(r){
      this.scope(r.metadata.namespace,'pods');this.source=r
    },
    quantity,
    ip(r){return r.status.addresses?.find(a=>a.type==='InternalIP')?.address||'—'},
    tone(r){
      if(this.isPod)return needsAttention(r)?'danger':'success'
      if(controllers.includes(this.kind)){
        const [a,b]=status(r,this.kind).split(' / ')
        return a===b?'success':'warning'
      }
      const s=status(r,this.kind)
      return ['Ready','Active','Normal','Succeeded'].includes(s)?'success':['NotReady','Failed','Warning','Terminating'].includes(s)?'danger':'info'
    },
    restarts(r){return (r.status?.containerStatuses||[]).reduce((n,c)=>n+c.restartCount,0)},
    async refresh(){
      const seq=++this.seq, k=this.kind
      this.error='';this.loading=true;this.rows=[];this.cards={};this.inventory={};this.failures={}
      const ns=this.ns||'default'
      const fetchRows=async key=>{
        const global=summary.includes(key)
        const items=(await call(this.active,'/'+key,global?{}:{ns})).items
        return global?items:items.filter(x=>x.metadata.namespace===ns)
      }
      try{
        if(k==='home'){
          await Promise.all(summary.map(async key=>{
            try{
              const items=await fetchRows(key)
              if(seq!==this.seq)return
              this.cards[key]=items.length
              this.inventory[key]=items
              if(key==='namespaces')this.spaces=items.map(i=>i.metadata.name)

            }catch(e){
              if(seq!==this.seq)return
              this.failures[key]=e.message
              if(key==='pods')this.onlyAlerts=false
            }
          }))
        }else{
          const items=await fetchRows(k)
          if(seq===this.seq){
            this.rows=items
            if(this.controller)this.controller=items.find(r=>r.metadata.uid===this.controller.metadata.uid)||null
            if(k==='nodes')this.nodeDetail=items.find(r=>r.metadata.name===this.nodeDetail?.metadata.name)||items[0]||null
          }
        }
      }catch(e){if(seq===this.seq)this.error=e.message}
      finally{if(seq===this.seq)this.loading=false}
    },
    roles,
    openNodePod(p,logs){
      this.openDetail(p,logs,'pods')
    },
    inspect(r,logs){
      if(this.workload){this.controller=r;return}
      if(this.kind==='nodes'){this.nodeView='split';this.nodeDetail=r;return}
      this.openDetail(r,logs,this.kind)
    },
    openDetail(r,logs,kind){
      this.detailKind=kind;this.detail=r;this.container=logs?r.spec.containers[0].name:''
    },
    openExec(pod,container){this.execTarget={key:(pod.metadata.uid||pod.metadata.name)+'-'+container+'-'+Date.now(),pod,container}},
    openFiles(pod,container){this.filesTarget={key:(pod.metadata.uid||pod.metadata.name)+'-'+container+'-'+Date.now(),pod,container}},
    canDelete,
    change(r,action){this.job={action,targets:[r]}},
    replicas(r){
      const s=r.status||{}
      return this.kind==='daemonsets'?[s.numberReady||0,s.desiredNumberScheduled??null]:[s.readyReplicas||0,r.spec.replicas??1]
    },
    health(r){
      const [ready,total]=this.replicas(r)
      return total===0?'idle':ready===total?'ready':'warn'
    },
    progress(r){
      const [ready,total]=this.replicas(r)
      return total?Math.min(100,100*ready/total):0
    }
  },
  template:`
  <div class="kc" v-if="!standalone">
    <div class="kc-bar"><h2>集群连接</h2><el-input v-model="q" clearable placeholder="搜索集群" style="width:220px"/>
      <el-button @click="list">刷新</el-button><el-button type="primary" @click="editing={name:'',config:''}">＋ 添加集群</el-button>
    </div>
    <div class="kc-grid">
      <article v-for="x in visible" :key="x.id">
        <div class="kc-bar"><b>☸ {{x.name}}</b><el-tag :type="x.info?'success':x.failure?'danger':'info'">{{x.info?'已连接':x.failure?'连接失败':'检测中'}}</el-tag></div>
        <p>{{x.info?.version}} {{x.info?.server || x.failure || '正在检测 API Server…'}}</p>
        <el-dropdown split-button type="primary" @click="openCluster(x,mode)" @command="openCluster(x,$event)">
          {{mode==='external'?'独立窗口进入':'进入集群'}}
          <template #dropdown><el-dropdown-menu><el-dropdown-item command="inline">当前窗口全屏打开</el-dropdown-item><el-dropdown-item command="external">独立窗口打开 ↗</el-dropdown-item></el-dropdown-menu></template>
        </el-dropdown>
        <el-button link @click="test(x)">测试</el-button>
        <el-button link @click="editing={...x,config:''}">编辑</el-button>
        <el-button link type="danger" @click="remove(x)">移除</el-button>
      </article>
      <button class="kc-add" @click="editing={name:'',config:''}">＋ 添加 Kubernetes 集群</button>
    </div>
    <el-dialog v-if="editing" :model-value="true" append-to-body :title="editing.id?'编辑连接':'添加集群'" @close="editing=null" width="560px">
      <div class="kc-form">
        <label for="kc-name">集群名称</label>
        <el-input id="kc-name" v-model="editing.name" placeholder="例如：生产环境" maxlength="60" clearable/>
        <div class="kc-source">
          <label for="kc-config">Kubeconfig</label>
          <span :title="editing.filename">{{editing.filename}}</span>
          <input ref="configFile" type="file" hidden @change="importConfig"/>
          <el-button type="primary" plain size="small" @click="$refs.configFile.click()">从文件导入</el-button>
        </div>
        <el-input id="kc-config" type="textarea" v-model="editing.config" @input="editing.filename=''" :rows="9" placeholder="在这里粘贴 kubeconfig 内容，或从文件导入" spellcheck="false"/>
        <div class="kc-hint">仅导入可信配置的 current-context，支持内嵌证书或令牌。{{editing.id?'留空保留原凭据。':''}}</div>
      </div>
      <template #footer><el-button @click="editing=null" :disabled="busy">取消</el-button><el-button type="primary" @click="save" :loading="busy" :disabled="!editing.name.trim()||(!editing.id&&!editing.config.trim())">测试并保存</el-button></template>
    </el-dialog>
  </div>
  <teleport to="body">
    <div class="kw" v-if="active">
      <div class="kc-bar kw-top">
        <strong>☸ Kubernetes</strong>
        <b class="kw-fixed">{{active.name}}</b>
        <span v-if="clusterView">全集群</span><span v-else>命名空间 · {{ns}}</span>
        <div style="flex:1;--wails-draggable:drag;height:100%"></div>
        <el-button :loading="loading" @click="refresh">刷新</el-button>
        <template v-if="!standalone"><button @click="win?.minimise()">─</button><button @click="win?.toggleMaximise()">□</button></template>
        <button title="退出集群管理" @click="close">✕</button>
      </div>
      <div class="kw-nav">
        <small>集群管理</small>
        <template v-for="(label,k) in kinds" :key="k">
          <template v-if="k==='deployments'">
            <small class="kns-caption">命名空间 <span v-if="spaces.length">{{spaces.length}}</span></small>
            <el-select class="kns-select" popper-class="kns-menu" :title="ns" aria-label="搜索或输入命名空间" filterable allow-create default-first-option :model-value="ns" @change="scope($event,clusterView?'deployments':kind)">
              <template #prefix>
                <svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linejoin="round"><path d="M12 2 3 7v10l9 5 9-5V7zM3 7l9 5 9-5M12 12v10"/></svg>
              </template>
              <template #header><div class="kns-head">选择命名空间 <span>输入名称筛选</span></div></template>
              <el-option v-for="s in spaces" :key="s" :value="s" :label="s">
                <div class="kns-option" :title="s"><i :style="tint(s)">{{s[0].toUpperCase()}}</i><span>{{s}}</span>
                  <svg v-if="s===ns" width="16" height="16" viewBox="0 0 20 20" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round"><path d="m4 10 4 4 8-9"/></svg>
                </div>
              </el-option>
            </el-select>
            <small>工作负载</small>
          </template>
          <small v-if="k==='services'">网络与服务</small>
          <small v-if="k==='configmaps'">配置与存储</small>
          <small v-if="k==='events'">命名空间事件</small>
          <button :class="{selected:kind===k}" @click="select(k)"><i>{{k==='home'?'◈':k==='namespaces'?'▦':k==='events'?'◷':k==='nodes'?'▤':k==='pods'?'⬡':label[0]}}</i>{{label}}</button>
        </template>
      </div>
      <work-panel v-if="controller" :key="seq" :cluster="active" :resource="controller" :kind="kind" @back="controller=null" @change="change" @pod="(p,c)=>{openDetail(p,!!c,'pods');container=c||''}" @exec="openExec" @files="openFiles"/>
      <div v-show="!controller" class="kw-main" :key="kind">
        <div v-if="kind==='home'" class="kd-hero">
          <div class="kd-title"><small>CLUSTER OVERVIEW</small><h2>{{active.name}}</h2><span>Kubernetes {{active.info?.version}}</span></div>
          <svg class="kd-orbit" viewBox="0 0 240 140" aria-hidden="true">
            <g v-for="a in [0,60,120]" :key="a" :transform="'rotate('+a+' 120 70)'">
              <ellipse cx="120" cy="70" rx="76" ry="30"/>
              <circle r="3"><animateMotion :dur="(6+a/30)+'s'" repeatCount="indefinite" path="M44 70a76 30 0 1 0 152 0a76 30 0 1 0 -152 0"/></circle>
            </g>
            <path d="M120 46l22 12v24l-22 12-22-12V58z" fill="#607fff"/>
            <path d="M98 58l22 12 22-12-22-12z" fill="#9cffff"/><path d="M120 70v24l22-12V58z" fill="#354ade"/>
          </svg>
          <button v-for="[label,p,sub,color,key] in gauges" :key="key" :style="{'--accent':color}" @click="jump(key)">
            <svg viewBox="0 0 80 80"><circle cx="40" cy="40" r="34"/><circle cx="40" cy="40" r="34" pathLength="100" :stroke-dasharray="Math.min(100,p||0)+' 100'"/></svg>
            <span>{{label}}<strong>{{p==null?'—':p+'%'}}</strong><small>{{sub}} ↗</small></span>
          </button>
        </div>
        <div v-else class="kw-crumb"><button @click="select('home')">集群概览</button> / {{clusterView?"全集群":ns}} / {{kinds[kind]}}
          <span v-if="active.info">Kubernetes {{active.info.version}}</span>
        </div>
        <div class="kc-bar"><h2>{{kind==='home'?'命名空间':kinds[kind]}} <small>{{kind==='home'?spacesShown.length:results.length}}</small></h2>
          <el-button v-if="isPod" type="danger" plain :disabled="!selected.length" @click="job={action:'delete',targets:selected.slice()}">批量删除 ({{selected.length}})</el-button>
          <el-radio-group v-if="workload" v-model="workView"><el-radio-button label="cards">卡片</el-radio-button><el-radio-button label="table">列表</el-radio-button></el-radio-group>
          <el-switch v-if="kind==='pods'" v-model="onlyAlerts" active-text="只看异常 Pod"/>
          <el-radio-group v-if="kind==='nodes'" v-model="nodeView"><el-radio-button label="split">分栏详情</el-radio-button><el-radio-button label="table">列表对比</el-radio-button></el-radio-group>
          <el-input style="width:220px" clearable v-model="filter" :placeholder="kind==='home'?'筛选命名空间':workload?'搜索名称、容器或镜像':kind==='services'?'搜索名称、类型、IP 或端口':'搜索名称、节点或状态'"/>
          <el-radio-group v-if="kind==='home'" v-model="order" size="small"><el-radio-button label="name">名称 ↑</el-radio-button><el-radio-button label="date">创建时间 ↓</el-radio-button></el-radio-group>
        </div>
        <el-alert v-for="(msg,key) in failures"  :key="key" type="warning" :closable="false" :title="captions[key]+' · '+msg"/>
        <el-tag v-if="source" closable @close="source=null">匹配 {{source.metadata.name}} 的标签选择器</el-tag>
        <template v-if="kind==='home'">
          <transition-group tag="div" name="ks" class="kd-spaces">
            <button v-for="{metadata:m,status:s} in spacesShown" :key="m.name" :style="tint(m.name)" :class="{chosen:m.name===ns}" @click="scope(m.name)">
              <strong><i>{{m.name[0].toUpperCase()}}</i>{{m.name}}</strong>
              <small>{{new Date(m.creationTimestamp).toLocaleString()}}</small>
              <span :class="{live:s.phase==='Active'}">{{s.phase}} <b v-if="m.name===ns">✓ 当前</b></span>
            </button>
            <small key="_empty" v-if="!spacesShown.length">{{loading?'正在加载…':'没有匹配的命名空间'}}</small>
          </transition-group>
          <div class="kd-grid" style="margin-top:16px">
            <section ref="compute" tabindex="-1">
              <header>计算资源 <small>就绪 {{compute.filter(g=>g.ready==='Ready').length}} / {{cards.nodes??'—'}}</small>
                <button @click="select('nodes')">节点信息 ↗</button></header>
              <el-radio-group v-model="rank" size="small"><el-radio-button label="all">默认顺序</el-radio-button><el-radio-button label="cpuPct">CPU ↓</el-radio-button><el-radio-button label="memPct">内存 ↓</el-radio-button></el-radio-group>
              <transition-group tag="div" name="ks" class="kd-items">
                <button v-for="g in ranked" :key="g.name" @click="nodeView='split';nodeDetail=g.node;select('nodes')">
                  <strong>{{g.name}}</strong><span>{{g.ip}} · {{g.ready}}</span>
                  <span>CPU　<b>{{g.cpu}}</b></span>
                  <i class="kd-meter"><em :style="{width:Math.min(g.cpuPct||0,100)+'%'}"></em></i>
                  <span>内存　<b>{{g.mem}}</b></span>
                  <i class="kd-meter ram"><em :style="{width:Math.min(g.memPct||0,100)+'%'}"></em></i>
                </button>
              </transition-group>
              <p v-if="cards.nodes===0">暂无节点</p>
            </section>
            <section ref="storage" tabindex="-1">
              <header>存储资源 <small>全集群</small></header>
              <div class="kd-dist" v-if="distribution.length">
                <button v-for="[name,n] in distribution" :key="name" :style="tint(name)" @click="claimFilter=name;storageTab='pvc'">
                  <span>{{name}}</span><i class="kd-meter"><em :style="{width:100*n/cards.clusterclaims+'%'}"></em></i>{{n}} PVC
                </button>
              </div>
              <el-tabs v-model="storageTab">
                <el-tab-pane :label="'存储类 SC · '+(cards.storageclasses??'—')" name="sc">
                  <div class="kd-items"><button v-for="c in inventory.storageclasses" :key="c.metadata.name" @click="storageDetail=c">
                    <strong>{{c.metadata.name}}</strong><span>{{c.provisioner}}</span>
                    <span>{{c.reclaimPolicy}} · {{c.volumeBindingMode}}</span>
                  </button></div>
                  <p v-if="cards.storageclasses===0">暂无存储类</p>
                </el-tab-pane>
                <el-tab-pane :label="'存储卷声明 PVC · '+(cards.clusterclaims??'—')" name="pvc">
                  <el-tag v-if="claimFilter" closable @close="claimFilter=''">{{claimFilter}}</el-tag>
                  <div class="kd-items"><button v-for="c in (inventory.clusterclaims||[]).filter(x=>!claimFilter||(x.spec.storageClassName||'未指定')===claimFilter)" :key="c.metadata.uid" @click="scope(c.metadata.namespace,'persistentvolumeclaims');inspect(c,false)">
                    <strong>{{c.metadata.name}}</strong><span>{{c.metadata.namespace}} · {{c.spec.storageClassName||'未指定存储类'}}</span>
                    <span>{{c.status.capacity?.storage||c.spec.resources?.requests?.storage}} · {{c.status.phase}}</span>
                  </button></div>
                  <p v-if="cards.clusterclaims===0">暂无存储卷声明</p>
                </el-tab-pane>
              </el-tabs>
            </section>
          </div>
        </template>
        <div v-if="workload" class="km-filters">
          <button v-for="f in workStats" :key="f.key" :class="[f.key,{chosen:workFilter===f.key}]" @click="workFilter=f.key">{{f.label}} <b>{{f.count}}</b></button>
        </div>
        <el-alert v-if="error" :title="error" type="error" :closable="false"/>
        <div v-else-if="kind==='nodes'&&nodeView==='split'" class="kn-layout" v-loading="loading">
          <div class="kn-list">
            <button v-for="r in results" :key="r.metadata.name" :class="{current:r.metadata.name===nodeDetail?.metadata.name}" @click="nodeDetail=r">
              <svg viewBox="0 0 24 24"><rect x="3" y="3" width="18" height="8" rx="2"/><rect x="3" y="13" width="18" height="8" rx="2"/><path d="M6 7h3M6 17h3M16 7h2M16 17h2"/></svg>
              <span><b>{{r.metadata.name}}</b><small>{{ip(r)}} · {{roles(r)}}</small></span>
              <i :title="status(r,'nodes')" :class="{down:status(r,'nodes')!=='Ready'}"></i>
            </button>
            <el-empty v-if="!results.length&&!loading" description="无匹配节点"/>
          </div>
          <node-panel v-if="nodeDetail&&!loading" :key="nodeDetail.metadata.name" :start-tab="nodeTab" :cluster="active" :initial="nodeDetail" @tabchange="nodeTab=$event" @openpod="openNodePod"/>
        </div>
        <section v-else-if="workload&&workView==='cards'" class="km-cards" v-loading="loading">
          <article v-for="r in results" :key="r.metadata.uid" :class="health(r)" role="button" tabindex="0" :aria-label="kinds[kind]+' '+r.metadata.name" @click="inspect(r,false)" @keydown.enter.prevent="inspect(r,false)" @keydown.space.prevent="inspect(r,false)">
            <header><strong><svg viewBox="0 0 24 24"><path d="M2 7 12 2 22 7 12 12Z M2 12 12 17 22 12 M2 17 12 22 22 17"/></svg>{{r.metadata.name}}</strong>
              <span>{{health(r)==='ready'?'已就绪':health(r)==='idle'?'期望为零':'未就绪'}}</span>
            </header>
            <div class="km-meta">{{r.metadata.namespace}} · {{r.spec.strategy?.type||r.spec.updateStrategy?.type||kinds[kind]}} · {{new Date(r.metadata.creationTimestamp).toLocaleDateString()}}</div>
            <div class="km-ready">就绪副本 <i><em :style="{width:progress(r)+'%'}"></em></i><b>{{replicas(r)[0]}} / {{replicas(r)[1]??'—'}}</b></div>
            <div class="km-images"><div v-for="c in r.spec.template.spec.containers" :key="c.name"><b :title="c.name">{{c.name}}</b><code :title="c.image">{{c.image}}</code></div></div>
          </article>
          <el-empty v-if="!loading&&!results.length" description="暂无匹配的工作负载"/>
        </section>
        <section v-else-if="kind==='services'" class="km-svc-section" v-loading="loading">
          <div v-if="results.length" class="km-svc-summary">
            <span class="km-svc-total"><b>{{results.length}}</b> 个 Service</span>
            <span v-for="s in svcSummary" :key="s.type" class="km-svc-stat" :class="'svc-'+s.type.toLowerCase()">{{s.type}} <b>{{s.count}}</b></span>
            <em>点击卡片查看服务详情</em>
          </div>
          <div class="km-svc-grid">
            <article v-for="r in results" :key="r.metadata.uid" class="km-svc-card" :class="['svc-'+svcType(r).toLowerCase(),{headless:r.spec.clusterIP==='None'}]" role="button" tabindex="0" :aria-label="'Service '+r.metadata.name" @click="inspect(r,false)" @keydown.enter.prevent="inspect(r,false)" @keydown.space.prevent="inspect(r,false)">
              <header>
                <span class="km-svc-ico">SVC</span>
                <div class="km-svc-id"><strong>{{r.metadata.name}}</strong><small>{{r.metadata.namespace}} · 创建于 {{new Date(r.metadata.creationTimestamp).toLocaleDateString()}}</small></div>
                <span class="km-svc-type">{{svcType(r)}}</span>
              </header>
              <div class="km-svc-addr">
                <span :class="{headless:r.spec.clusterIP==='None'}"><small>{{r.spec.clusterIP==='None'?'Headless':'ClusterIP'}}</small><b>{{r.spec.clusterIP||'—'}}</b></span>
                <span v-for="a in svcExtraAddresses(r)" :key="a.label+a.value"><small>{{a.label}}</small><b>{{a.value}}</b></span>
              </div>
              <div v-if="(r.spec.ports||[]).length" class="km-svc-ports">
                <span v-for="p in r.spec.ports" :key="(p.name||'')+'-'+p.port+'-'+(p.protocol||'TCP')" class="km-svc-port">
                  <em>{{p.protocol||'TCP'}}</em>
                  <b>{{p.port}}</b><i>→</i><span>{{p.targetPort??'—'}}</span>
                  <small v-if="p.name">{{p.name}}</small>
                  <small v-if="p.nodePort" class="nodeport">NodePort {{p.nodePort}}</small>
                </span>
              </div>
              <div v-else class="km-svc-noports">未声明端口</div>
              <div class="km-svc-selector">
                <small>选择器</small>
                <template v-if="Object.keys(r.spec.selector||{}).length"><code v-for="(v,k) in r.spec.selector" :key="k">{{k}}={{v}}</code></template>
                <span v-else class="none">未指定选择器</span>
              </div>
              <div v-if="(r.spec.sessionAffinity&&r.spec.sessionAffinity!=='None')||(r.spec.externalTrafficPolicy&&r.spec.type!=='ClusterIP')||(r.spec.ipFamilies&&r.spec.ipFamilies.length)" class="km-svc-meta">
                <span v-if="r.spec.sessionAffinity&&r.spec.sessionAffinity!=='None'">会话保持 {{r.spec.sessionAffinity}}</span>
                <span v-if="r.spec.externalTrafficPolicy&&r.spec.type!=='ClusterIP'">外部流量 {{r.spec.externalTrafficPolicy}}</span>
                <span v-if="r.spec.ipFamilies&&r.spec.ipFamilies.length">{{r.spec.ipFamilies.join(' / ')}}</span>
              </div>
              <footer><span>{{(r.spec.ports||[]).length}} 个端口</span><b>查看详情 ↗</b></footer>
            </article>
          </div>
          <el-empty v-if="!loading&&!results.length" description="暂无匹配的 Service"/>
        </section>
        <el-table v-else-if="kind!=='home'" v-loading="loading" :data="results" @selection-change="selected=$event" empty-text="暂无匹配资源">
          <el-table-column v-if="isPod" type="selection" width="46" :selectable="canDelete"/>
          <el-table-column label="名称" min-width="200"><template #default="{row:r}"><el-link type="primary" @click="inspect(r,false)">{{r.metadata.name}}</el-link></template></el-table-column>
          <el-table-column v-if="kind!=='nodes'" label="命名空间" prop="metadata.namespace"/>
          <template v-if="kind==='nodes'">
            <el-table-column label="角色 / 调度" min-width="156"><template #default="{row:r}">{{roles(r)}}<br><el-tag size="small" :type="r.spec.unschedulable?'warning':'info'">{{r.spec.unschedulable?'不可调度':'未封锁'}} · {{r.spec.taints?.length||0}} 污点</el-tag></template></el-table-column>
            <el-table-column label="内部 IP" min-width="130"><template #default="{row:r}">{{ip(r)}}</template></el-table-column>
            <el-table-column label="CPU 核" prop="status.capacity.cpu"/>
            <el-table-column label="内存 GiB"><template #default="{row:r}">{{(quantity(r.status.capacity.memory)/2**30).toFixed(1)}}</template></el-table-column>
            <el-table-column label="Kubelet" prop="status.nodeInfo.kubeletVersion" min-width="120"/>
            <el-table-column label="操作系统" prop="status.nodeInfo.osImage" min-width="140"/>
          </template>
          <el-table-column v-if="kind==='persistentvolumeclaims'" label="存储类" prop="spec.storageClassName"/>
          <el-table-column v-if="kind==='persistentvolumeclaims'" label="容量" prop="status.capacity.storage"/>
          <el-table-column v-if="kind==='events'" label="关联对象" prop="involvedObject.name"/>
          <el-table-column :label="controllers.includes(kind)?'就绪 / 期望':'状态 / 信息'" min-width="132"><template #default="{row:r}"><el-tag size="small" :type="tone(r)">{{status(r,isPod?'pods':kind)}}</el-tag></template></el-table-column>
          <el-table-column v-if="isPod" label="重启" width="70"><template #default="{row:r}">{{restarts(r)}}</template></el-table-column>
          <el-table-column v-if="isPod" label="Pod IP" prop="status.podIP" width="134"/>
          <el-table-column v-if="isPod" label="节点" prop="spec.nodeName" min-width="120"/>
          <el-table-column v-if="controllers.includes(kind)" label="容器镜像" min-width="170"><template #default="{row:r}"><div v-for="c in r.spec.template.spec.containers" :key="c.name">{{c.image}}</div></template></el-table-column>
          <el-table-column v-if="kind==='events'" label="事件" prop="message" min-width="240"/>
          <el-table-column v-else label="创建时间" width="185"><template #default="{row:r}">{{new Date(r.metadata.creationTimestamp).toLocaleString()}}</template></el-table-column>
          <el-table-column v-if="isPod||controllers.includes(kind)" label="操作" :width="kind==='deployments'?246:158" fixed="right"><template #default="{row:r}">
            <el-button v-if="controllers.includes(kind)" link type="primary" @click="showPods(r)">Pod</el-button>
            <template v-if="kind==='deployments'"><el-button link type="primary" @click="change(r,'scale')">扩缩容</el-button><el-button link type="primary" @click="change(r,'restart')">滚动重启</el-button></template>
            <el-button v-if="isPod" link type="primary" @click="inspect(r,true)">容器日志</el-button>
            <el-button v-if="isPod" link type="danger" :disabled="!canDelete(r)" @click="change(r,'delete')">{{r.metadata.deletionTimestamp?'终止中':'删除'}}</el-button>
          </template></el-table-column>
        </el-table>
      </div>
    </div>
  </teleport>

  <mutation-dialog v-if="job" :cluster="active" :job="job" @dismiss="job=null" @changed="refresh"/>
  <el-drawer v-if="storageDetail" :model-value="true" append-to-body size="55%" :title="storageDetail.metadata.name" @close="storageDetail=null">
    <div class="kw-info">
      <b>存储驱动</b><span>{{storageDetail.provisioner}}</span>
      <b>回收策略</b><span>{{storageDetail.reclaimPolicy||'Delete'}}</span>
      <b>绑定模式</b><span>{{storageDetail.volumeBindingMode||'Immediate'}}</span>
      <b>允许扩容</b><span>{{storageDetail.allowVolumeExpansion?'是':'否'}}</span>
      <b>创建时间</b><span>{{new Date(storageDetail.metadata.creationTimestamp).toLocaleString()}}</span>
      <template v-for="(value,key) in storageDetail.parameters" :key="key"><b>{{key}}</b><span>{{value}}</span></template>
    </div>
  </el-drawer>
  <el-drawer v-if="detail" :model-value="true" append-to-body :size="logFull?'100%':'65%'" :close-on-press-escape="!logFull" :title="[detail.metadata.namespace,detail.metadata.name].filter(Boolean).join(' / ')" @close="logFull=false;detail=null">
    <pod-terminal v-if="container" :initial-container="container" :cluster="active" :pod="detail" @fullscreen="logFull=$event"/>
    <template v-else>
      <div v-if="detailKind==='services'" class="kw-info">
        <b>资源类型</b><span><span class="km-svc-type" :class="'svc-'+svcType(detail).toLowerCase()">{{svcType(detail)}}</span><span v-if="detail.spec.clusterIP==='None'" class="km-svc-type svc-headless">Headless</span></span>
        <b>创建时间</b><span>{{new Date(detail.metadata.creationTimestamp).toLocaleString()}}</span>
        <b>ClusterIP</b><span>{{detail.spec.clusterIP||'—'}}</span>
        <template v-for="a in svcExtraAddresses(detail)" :key="a.label+a.value"><b>{{a.label}}</b><span>{{a.value}}</span></template>
        <b>端口</b><div class="km-svc-detail-ports">
          <span v-for="p in detail.spec.ports||[]" :key="(p.name||'')+'-'+p.port+'-'+(p.protocol||'TCP')">
            <em>{{p.protocol||'TCP'}}</em><code>{{p.port}}</code><i>→</i><span>{{p.targetPort??'—'}}</span>
            <small v-if="p.name">{{p.name}}</small><small v-if="p.nodePort" class="nodeport">NodePort {{p.nodePort}}</small>
          </span>
          <span v-if="!(detail.spec.ports||[]).length" class="none">未声明端口</span>
        </div>
        <b>选择器</b><div v-if="Object.keys(detail.spec.selector||{}).length"><el-tag v-for="(v,k) in detail.spec.selector" :key="k">{{k}} = {{v}}</el-tag></div><span v-else>未指定选择器</span>
        <template v-if="detail.spec.sessionAffinity"><b>会话保持</b><span>{{detail.spec.sessionAffinity}}{{detail.spec.sessionAffinityConfig?.clientIP?.timeoutSeconds?' · '+detail.spec.sessionAffinityConfig.clientIP.timeoutSeconds+'s':''}}</span></template>
        <template v-if="detail.spec.externalTrafficPolicy&&detail.spec.type!=='ClusterIP'"><b>外部流量策略</b><span>{{detail.spec.externalTrafficPolicy}}</span></template>
        <template v-if="detail.spec.ipFamilies?.length"><b>IP 族</b><span>{{detail.spec.ipFamilies.join(' / ')}}{{detail.spec.ipFamilyPolicy?' · '+detail.spec.ipFamilyPolicy:''}}</span></template>
        <template v-if="detail.spec.publishNotReadyAddresses"><b>发布未就绪地址</b><span>是</span></template>
        <b>标签</b><div><el-tag v-for="(v,k) in detail.metadata.labels" :key="k">{{k}} = {{v}}</el-tag></div>
      </div>
      <div v-else class="kw-info">
        <b>资源类型</b><span>{{detail.kind||kinds[detailKind]}}</span>
        <b>创建时间</b><span>{{new Date(detail.metadata.creationTimestamp).toLocaleString()}}</span>
        <b>状态 / 信息</b><span>{{status(detail,detailKind)}}</span>
        <b>标签</b><div><el-tag v-for="(v,k) in detail.metadata.labels" :key="k">{{k}} = {{v}}</el-tag></div>
        <template v-if="detailKind==='pods'"><b>节点</b><span>{{detail.spec.nodeName}}</span><b>Pod IP</b><span>{{detail.status?.podIP}}</span></template>
        <template v-if="detailKind==='pods'||controllers.includes(detailKind)">
          <template v-if="detailKind==='pods'">
            <b>容器</b>
            <div class="kc-pod-containers">
              <div v-for="c in detail.spec.containers" :key="c.name" class="kc-pod-container">
                <span class="kc-pod-cid"><b>{{c.name}}</b><code :title="c.image">{{c.image}}</code></span>
                <span class="kc-pod-cbtns">
                  <el-button size="small" @click="openDetail(detail,true,'pods');container=c.name">日志</el-button>
                  <el-button size="small" type="primary" plain @click="openExec(detail,c.name)">终端</el-button>
                  <el-button size="small" @click="openFiles(detail,c.name)">文件</el-button>
                </span>
              </div>
            </div>
          </template>
          <template v-else><b>容器</b><div><p v-for="c in detail.spec.template.spec.containers" :key="c.name">{{c.name}} · {{c.image}}</p></div></template>
          <b>运行状态</b><div><p v-for="c in detail.status?.conditions" :key="c.type">{{c.type}} · {{c.status}} {{c.message}}</p></div>
          <el-button v-if="detailKind!=='pods'" type="primary" @click="showPods(detail);detail=null">查看 Pod</el-button>
        </template>
      </div>
    </template>
  </el-drawer>
  <container-terminal v-if="execTarget" :key="execTarget.key" :cluster="active" :pod="execTarget.pod" :container="execTarget.container" @close="execTarget=null"/>
  <container-files v-if="filesTarget" :key="filesTarget.key" :cluster="active" :pod="filesTarget.pod" :container="filesTarget.container" @close="filesTarget=null"/>`
}
})()
