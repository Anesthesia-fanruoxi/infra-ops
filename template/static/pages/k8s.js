(() => {
const kinds = {
  home:'集群概览', persistentvolumeclaims:'存储卷声明', events:'集群事件',
  deployments:'Deployment', statefulsets:'StatefulSet', daemonsets:'DaemonSet',
  pods:'Pod', jobs:'Job', cronjobs:'CronJob', services:'Service', ingresses:'Ingress'
}
const controllers = ['deployments','statefulsets','daemonsets']
const counts = [...controllers,'pods','services','ingresses']
const summary = ['namespaces','persistentvolumeclaims','podmetrics',...counts]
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
window.ClusterPage = {
  props:{standalone:Number},
  data:()=>({clusters:[],q:'',editing:null,busy:false,active:null,mode:localStorage.k8sMode||'inline',
    kinds,summary,controllers,counts,kind:'home',ns:'default',spaces:[],filter:'',rows:[],cards:{},error:'',loading:false,
    inventory:{},order:'name',nodeFilter:'',failures:{},onlyAlerts:false,source:null,raw:false,
    seq:0,detail:null,container:'',log:'',logSeq:0,win:window.__INFRA_WIN__}),
  computed:{
    visible(){return this.clusters.filter(x=>x.name.toLowerCase().includes(this.q.toLowerCase()))},
    isPod(){return ['home','pods'].includes(this.kind)},
    spacesShown(){
      const list=(this.inventory.namespaces||[]).filter(x=>x.metadata.name.includes(this.filter.trim().toLowerCase()))
      return list.sort((a,b)=>this.order==='name'?a.metadata.name.localeCompare(b.metadata.name):Date.parse(b.metadata.creationTimestamp)-Date.parse(a.metadata.creationTimestamp))
    },
    volumes(){
      const groups=new Map()
      for(const claim of this.inventory.persistentvolumeclaims||[]){
        const key=claim.spec.storageClassName||'未指定存储类'
        if(!groups.has(key))groups.set(key,[])
        groups.get(key).push(claim)
      }
      return [...groups]
    },
    compute(){
      const metrics=new Map((this.inventory.podmetrics||[]).map(m=>[m.metadata.name,m.containers]))
      const groups=new Map()
      for(const p of this.inventory.pods||[]){
        const name=p.spec.nodeName||'未调度'
        if(!groups.has(name))groups.set(name,{name,total:0,alerts:0,cpu:0,mem:0,samples:0})
        const g=groups.get(name)
        g.total++
        if(needsAttention(p))g.alerts++
        const cs=metrics.get(p.metadata.name)
        if(!cs?.length)continue
        g.cpu+=cs.reduce((n,c)=>n+quantity(c.usage.cpu),0)
        g.mem+=cs.reduce((n,c)=>n+quantity(c.usage.memory),0)
        g.samples++
      }
      return [...groups.values()]
    },
    results(){return this.rows.filter(r=>{
      if(this.nodeFilter&&(r.spec.nodeName||'未调度')!==this.nodeFilter)return false
      if(this.onlyAlerts&&!needsAttention(r))return false
      if(this.source&&!matches(r,this.source.spec.selector))return false
      return [r.metadata.name,r.metadata.namespace,r.message,r.spec?.nodeName,status(r,this.kind)].join(' ').toLowerCase().includes(this.filter.toLowerCase())
    })}
  },
  mounted(){this.list()},
  beforeUnmount(){this.seq++;this.logSeq++},
  methods:{
    status,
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
      this.active=x;this.ns='default';this.spaces=[];this.select('home')
      this.test(x)
    },
    close(){
      if(this.standalone)return window.__INFRA_WIN__?.close()
      this.seq++;this.logSeq++;this.active=null;this.detail=null;this.rows=[]
    },
    select(k){this.kind=k;this.nodeFilter='';this.filter='';this.onlyAlerts=false;this.source=null;this.detail=null;this.refresh()},
    scope(ns,k='home',alerts=false){
      this.ns=ns||'default';this.select(k);this.onlyAlerts=alerts
    },
    showPods(r){
      this.scope(r.metadata.namespace,'pods');this.source=r
    },
    needsAttention,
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
        const items=(await call(this.active,'/'+key,key==='namespaces'?{}:{ns})).items
        return key==='namespaces'?items:items.filter(x=>x.metadata.namespace===ns)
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
              if(key==='pods')this.rows=items.filter(needsAttention)
            }catch(e){
              if(seq!==this.seq)return
              this.failures[key]=e.message
              if(key==='pods')this.onlyAlerts=false
            }
          }))
        }else{
          const items=await fetchRows(k)
          if(seq===this.seq)this.rows=items
        }
      }catch(e){if(seq===this.seq)this.error=e.message}
      finally{if(seq===this.seq)this.loading=false}
    },
    inspect(r,logs){
      this.raw=false;this.detail=r;this.container=logs?r.spec.containers[0].name:''
      if(logs)this.logs()
    },
    async logs(){
      const seq=++this.logSeq,m=this.detail.metadata
      this.log='正在读取…'
      try{
        const text=await call(this.active,'/logs',{ns:m.namespace,name:m.name,container:this.container})
        if(seq===this.logSeq)this.log=text||'暂无日志'
      }catch(e){if(seq===this.logSeq)this.log=e.message}
    },
    async change(r,action){
      const x=this.active,m=r.metadata,label=x.name+' / '+m.namespace+' / '+m.name
      const data={version:m.resourceVersion}
      try{
        if(action==='scale'){
          const {value}=await ElMessageBox.prompt(label+' 当前副本数 '+r.spec.replicas,'设置目标副本数',{inputPattern:/^\d+$/,inputErrorMessage:'请输入非负整数'})
          data.replicas=Number(value)
        }
        await ElMessageBox.confirm(label+' 将'+(action==='scale'?'调整至 '+data.replicas+' 个副本':'滚动重启')+'，确认执行？','确认变更',{type:'warning'})
        await call(x,'/deployments/'+m.namespace+'/'+m.name+'/'+action,{},'patch',data)
        ElMessage.success('已提交变更');this.refresh()
      }catch(e){if(e.message)ElMessage.error(e.message)}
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
        <el-select style="width:200px" filterable allow-create default-first-option :model-value="ns" @change="scope($event,kind)">
          <el-option v-for="s in spaces" :key="s" :value="s"/>
        </el-select>
        <div style="flex:1;--wails-draggable:drag;height:100%"></div>
        <el-button @click="refresh">刷新</el-button>
        <template v-if="!standalone"><button @click="win?.minimise()">─</button><button @click="win?.toggleMaximise()">□</button></template>
        <button title="退出集群管理" @click="close">✕</button>
      </div>
      <div class="kw-nav">
        <small>集群管理</small>
        <template v-for="(label,k) in kinds" :key="k">
          <small v-if="k==='deployments'">工作负载</small><small v-if="k==='services'">网络与服务</small>
          <button :class="{selected:kind===k}" @click="select(k)"><i>{{k==='home'?'◈':k==='namespaces'?'▦':k==='events'?'◷':k==='nodes'?'▤':k==='pods'?'⬡':label[0]}}</i>{{label}}</button>
        </template>
      </div>
      <div class="kw-main">
        <div class="kw-crumb"><button @click="select('home')">集群概览</button> / {{ns}} / {{kinds[kind]}}
          <span v-if="active.info">Kubernetes {{active.info.version}}</span>
        </div>
        <div class="kc-bar"><h2>{{kind==='home'?'命名空间':kinds[kind]}} <small>{{kind==='home'?spacesShown.length:results.length}}</small></h2>
          <el-switch v-if="kind==='pods'" v-model="onlyAlerts" active-text="只看异常 Pod"/>
          <el-input style="width:220px" clearable v-model="filter" :placeholder="kind==='home'?'筛选命名空间':'搜索名称、节点或状态'"/>
          <el-radio-group v-if="kind==='home'" v-model="order" size="small"><el-radio-button label="name">名称 ↑</el-radio-button><el-radio-button label="date">创建时间 ↓</el-radio-button></el-radio-group>
        </div>
        <el-alert v-for="(msg,key) in failures" v-show="key!=='podmetrics'" :key="key" type="warning" :closable="false" :title="(kinds[key]||'命名空间')+' · '+msg"/>
        <el-tag v-if="source" closable @close="source=null">匹配 {{source.metadata.name}} 的标签选择器</el-tag>
        <template v-if="kind==='home'">
          <div class="kd-spaces">
            <button v-for="{metadata:m,status:s} in spacesShown" :key="m.name" :class="{chosen:m.name===ns}" @click="scope(m.name)">
              <strong><i>{{m.name[0].toUpperCase()}}</i>{{m.name}}</strong>
              <small>{{new Date(m.creationTimestamp).toLocaleString()}}</small>
              <span>{{s.phase}} <b v-if="m.name===ns">✓ 当前</b></span>
            </button>
            <small v-if="!spacesShown.length">{{loading?'正在加载…':'没有匹配的命名空间'}}</small>
          </div>
          <div class="kd-links"><b>{{ns}}</b><button v-for="key in counts" :key="key" @click="select(key)">{{kinds[key]}} <strong>{{cards[key]??'—'}}</strong></button></div>
          <div class="kd-grid">
            <section>
              <header>计算资源 <small>{{compute.length}} 组 · {{cards.pods??'—'}} Pods</small>
              <button @click="scope(ns,'pods',true)">异常 {{failures.pods?'—':rows.length}} ↗</button></header>
              <p>{{failures.podmetrics?'用量不可用 · '+failures.podmetrics:'按调度节点汇总当前空间内有采样的 Pod'}}</p>
              <div class="kd-items">
                <button v-for="g in compute" :key="g.name" @click="select('pods');nodeFilter=g.name">
                  <strong>{{g.name}}</strong>
                  <span>{{g.total}} Pods · {{g.alerts}} 异常 · {{g.samples}} 已采样</span>
                  <span>CPU　<b>{{g.samples?g.cpu.toFixed(3)+' 核':'—'}}</b></span>
                  <span>内存　<b>{{g.samples?(g.mem/1048576).toFixed(1)+' MiB':'—'}}</b></span>
                </button>
              </div>
              <p v-if="!compute.length">{{loading?'加载中…':failures.pods||'当前空间暂无 Pod'}}</p>
            </section>
            <section>
              <header>存储资源 <small>{{volumes.length}} 个存储类分组</small><button @click="select('persistentvolumeclaims')">PVC {{cards.persistentvolumeclaims??'—'}} ↗</button></header>
              <div v-for="[name,claims] in volumes" :key="name">
                <h4>{{name}} · {{claims.length}}</h4>
                <div class="kd-items"><button v-for="c in claims" :key="c.metadata.name" @click="select('persistentvolumeclaims');inspect(c,false)">
                  <strong>{{c.metadata.name}}</strong><span>{{c.spec.volumeName||'未绑定'}}</span>
                  <span>{{c.status.capacity?.storage||c.spec.resources?.requests?.storage}} · {{c.status.phase}}</span>
                </button></div>
              </div>
              <p v-if="!volumes.length">{{loading?'加载中…':failures.persistentvolumeclaims||'当前空间暂无存储卷声明'}}</p>
            </section>
          </div>
        </template>
        <el-tag v-if="nodeFilter" closable @close="nodeFilter=''">节点 · {{nodeFilter}}</el-tag>
        <el-alert v-if="error" :title="error" type="error" :closable="false"/>
        <el-table v-else-if="kind!=='home'" v-loading="loading" :data="results" :empty-text="kind==='home'&&typeof cards.pods!=='number'?'无法获取 Pod 列表':'暂无匹配资源'">
          <el-table-column label="名称" min-width="200"><template #default="{row:r}"><el-link type="primary" @click="inspect(r,false)">{{r.metadata.name}}</el-link></template></el-table-column>
          <el-table-column  label="命名空间" prop="metadata.namespace"/>
          <el-table-column :label="controllers.includes(kind)?'就绪 / 期望':'状态 / 信息'" min-width="132"><template #default="{row:r}"><el-tag size="small" :type="tone(r)">{{status(r,isPod?'pods':kind)}}</el-tag></template></el-table-column>
          <el-table-column v-if="isPod" label="重启" width="70"><template #default="{row:r}">{{restarts(r)}}</template></el-table-column>
          <el-table-column v-if="isPod" label="Pod IP" prop="status.podIP" width="134"/>
          <el-table-column v-if="isPod" label="节点" prop="spec.nodeName" min-width="120"/>
          <el-table-column v-if="controllers.includes(kind)" label="容器镜像" min-width="170"><template #default="{row:r}"><div v-for="c in r.spec.template.spec.containers" :key="c.name">{{c.image}}</div></template></el-table-column>
          <el-table-column v-if="kind==='events'" label="事件" prop="message" min-width="240"/>
          <el-table-column v-else label="创建时间" width="185"><template #default="{row:r}">{{new Date(r.metadata.creationTimestamp).toLocaleString()}}</template></el-table-column>
          <el-table-column v-if="isPod||controllers.includes(kind)" label="操作" :width="kind==='deployments'?190:96" fixed="right"><template #default="{row:r}">
            <el-button v-if="controllers.includes(kind)" link type="primary" @click="showPods(r)">Pod</el-button>
            <template v-if="kind==='deployments'"><el-button link type="primary" @click="change(r,'scale')">扩缩容</el-button><el-button link type="primary" @click="change(r,'restart')">滚动重启</el-button></template>
            <el-button v-if="isPod" link type="primary" @click="inspect(r,true)">容器日志</el-button>
          </template></el-table-column>
        </el-table>
      </div>
    </div>
  </teleport>
  <el-drawer v-if="detail" :model-value="true" append-to-body size="65%" :title="detail.metadata.name" @close="detail=null;logSeq++">
    <template v-if="container"><el-select style="width:240px" v-model="container" @change="logs"><el-option v-for="c in detail.spec.containers" :key="c.name" :value="c.name"/></el-select>
      <el-button @click="logs">刷新最近 300 行</el-button></template>
    <template v-else>
      <el-radio-group v-model="raw"><el-radio-button :label="false">基本信息</el-radio-button><el-radio-button :label="true">资源 JSON</el-radio-button></el-radio-group>
      <div v-if="!raw" class="kw-info">
        <b>资源类型</b><span>{{detail.kind||kinds[isPod?'pods':kind]}}</span>
        <b>创建时间</b><span>{{new Date(detail.metadata.creationTimestamp).toLocaleString()}}</span>
        <b>状态 / 信息</b><span>{{status(detail,isPod?'pods':kind)}}</span>
        <b>标签</b><div><el-tag v-for="(v,k) in detail.metadata.labels" :key="k">{{k}} = {{v}}</el-tag></div>
        <template v-if="isPod||controllers.includes(kind)">
          <b>容器</b><div><p v-for="c in (isPod?detail.spec:detail.spec.template.spec).containers" :key="c.name">{{c.name}} · {{c.image}}</p></div>
          <b>运行状态</b><div><p v-for="c in detail.status?.conditions" :key="c.type">{{c.type}} · {{c.status}} {{c.message}}</p></div>
          <el-button v-if="isPod" type="primary" @click="inspect(detail,true)">查看日志</el-button>
          <el-button v-else type="primary" @click="showPods(detail);detail=null">查看 Pod</el-button>
        </template>
      </div>
    </template>
    <pre v-if="container||raw" class="kw-code">{{container?log:JSON.stringify(detail,null,2)}}</pre>
  </el-drawer>`
}
})()
