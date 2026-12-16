window.makeWorkPanel=({call,status,quantity,kinds})=>{
  const owns=(r,parent)=>!!parent?.metadata.uid&&r.metadata.ownerReferences?.some(o=>o.controller&&o.uid===parent.metadata.uid)
  const rev=r=>Number(r.revision||r.metadata.annotations?.['deployment.kubernetes.io/revision']||0)
  const date=v=>v?new Date(v).toLocaleString():'—'
  return {
    props:['cluster','resource','kind'],emits:['back','change','pod','exec','files'],
    data:()=>({kinds,data:{},errors:{},tab:'run',version:null,selected:'',loading:true,
      cmKey:'',cmQuery:'',cmWrap:true,cmDialog:null,cmData:null,cmLoading:false,cmError:''}),
    computed:{
      deploy(){return this.kind==='deployments'},
      history(){return this.deploy?'replicasets':'controllerrevisions'},
      versions(){return (this.data[this.history]||[]).filter(r=>owns(r,this.resource)).sort((a,b)=>rev(b)-rev(a))},
      allPods(){
        const ids=new Set(this.versions.map(r=>r.metadata.uid))
        return (this.data.pods||[]).filter(p=>this.deploy?p.metadata.ownerReferences?.some(o=>o.controller&&ids.has(o.uid)):owns(p,this.resource))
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
      pods(){
        const r=this.versions.find(v=>v.metadata.uid===this.currentVersion)
        return r?this.allPods.filter(p=>this.matches(p,r)):this.allPods
      },
      pod(){
        return this.pods.find(p=>p.metadata.uid===this.selected)
          ||this.pods.find(p=>!p.metadata.deletionTimestamp&&p.status?.conditions?.some(c=>c.type==='Ready'&&c.status==='True'))
          ||this.pods.find(p=>!p.metadata.deletionTimestamp&&!['Succeeded','Failed'].includes(p.status?.phase))
          ||this.pods[0]
      },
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
        const add=(type,name,source)=>{if(name)out.push({type,name,source})}
        for(const v of spec.volumes||[]){
          add('PVC',v.persistentVolumeClaim?.claimName,v.name)
          add('Secret',v.secret?.secretName,v.name)
          add('ConfigMap',v.configMap?.name,v.name)
          for(const s of v.projected?.sources||[]){add('Secret',s.secret?.name,v.name);add('ConfigMap',s.configMap?.name,v.name)}
        }
        for(const c of [...spec.containers,...(spec.initContainers||[])]){
          for(const e of c.envFrom||[]){add('ConfigMap',e.configMapRef?.name,c.name);add('Secret',e.secretRef?.name,c.name)}
          for(const e of c.env||[]){add('ConfigMap',e.valueFrom?.configMapKeyRef?.name,c.name+' / '+e.name);add('Secret',e.valueFrom?.secretKeyRef?.name,c.name+' / '+e.name)}
        }
        for(const s of spec.imagePullSecrets||[])add('Secret',s.name,'镜像拉取')
        for(const t of this.resource.spec.volumeClaimTemplates||[])add('PVC 模板',t.metadata.name,t.spec.storageClassName||'默认存储类')
        return out
      },
      storeSections(){
        const defs=[
          {type:'ConfigMap',label:'配置 ConfigMap',hint:'点击卡片查看配置内容',icon:'CM',kind:'cm',viewable:true},
          {type:'PVC',label:'存储卷 PVC',hint:'仅展示挂载关系，不支持查看卷内容',icon:'PVC',kind:'pvc',viewable:false},
          {type:'PVC 模板',label:'PVC 模板',hint:'StatefulSet 卷声明模板，不支持查看',icon:'TPL',kind:'tpl',viewable:false},
          {type:'Secret',label:'密钥 Secret',hint:'仅展示引用位置，不展示敏感内容',icon:'SEC',kind:'secret',viewable:false}
        ]
        const groups=new Map()
        for(const b of this.bindings){
          const type=b.type||'ConfigMap'
          const key=type+'\u0000'+b.name
          if(!groups.has(key))groups.set(key,{key,type,name:b.name,sources:[]})
          const g=groups.get(key)
          if(!g.sources.includes(b.source))g.sources.push(b.source)
        }
        const all=[...groups.values()]
        return defs.map(d=>({...d,items:all.filter(g=>g.type===d.type).sort((a,b)=>a.name.localeCompare(b.name))})).filter(s=>s.items.length)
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
        for(const [k,v] of Object.entries(d.data||{}))out.push({key:k,value:v,kind:'data'})
        for(const [k,v] of Object.entries(d.binaryData||{}))out.push({key:k,value:v,kind:'binary'})
        return out.sort((a,b)=>a.key.localeCompare(b.key))
      },
      usage(){
        return [['cpu','CPU','m'],['memory','内存','MiB']].map(([key,label,unit])=>{
          const monitored=this.containers.filter(c=>c.monitored)
          const values=monitored.map(c=>c.used[key])
          const total=values.length&&values.every(Number.isFinite)?values.reduce((a,b)=>a+b,0):null
          return {key,label,unit,total,parts:monitored.map((c,i)=>({
            name:c.name,value:values[i],share:total?values[i]/total*100:0
          }))}
        })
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
          return {...c,type,sidecar:field==='initContainers'&&c.restartPolicy==='Always',
            monitored:field==='containers'||!!u||!!r,state,ready:s?.ready,
            tone:t?(t.exitCode===0?'success':'danger'):r&&s.ready?'success':'warning',
            started:r?.startedAt||t?.startedAt,finished:t?.finishedAt,exitCode:t?.exitCode,
            restarts:s?.restartCount??'—',
            used:{cpu:u?.cpu?quantity(u.cpu)*1000:null,memory:u?.memory?quantity(u.memory)/1048576:null}}
        }))
      }
    },
    async mounted(){
      const ns=this.resource.metadata.namespace
      await Promise.all([this.history,'pods','services','ingresses','podmetrics'].map(async k=>{
        try{this.data[k]=(await call(this.cluster,'/'+k,{ns})).items.filter(r=>r.metadata.namespace===ns)}
        catch(e){this.errors[k]=e.message}
      }))
      this.loading=false
    },
    methods:{
      matches(p,r){
        return this.deploy?owns(p,r):[r.metadata.name,r.metadata.name.split('-').pop()].includes(p.metadata.labels?.['controller-revision-hash'])
      },
      fmt:v=>v==null?"—":Number(v.toFixed(2)),rev,date,status,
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
      images(v){return (v?.spec?.template?.spec?.containers||[]).map(c=>c.image).filter(Boolean)},
      shortImage(img){const s=String(img||''),i=s.lastIndexOf('/');return i<0?s:s.slice(i+1)},
      async openConfigMap(item){
        const name=item.name
        this.cmKey=this.cmQuery=""
        this.cmDialog={name,sources:item.sources.slice()}
        this.cmData=null;this.cmError='';this.cmLoading=true
        try{
          const ns=this.resource.metadata.namespace
          const list=(await call(this.cluster,'/configmaps',{ns})).items.filter(c=>c.metadata.namespace===ns)
          if(this.cmDialog?.name!==name)return
          const found=list.find(c=>c.metadata.name===name)
          if(!found)throw Error('命名空间内未找到该 ConfigMap，可能已被删除或改名')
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
        <el-tag>就绪 {{status(resource,kind)}}</el-tag>
        <template v-if="deploy"><el-button @click="$emit('change',resource,'scale')">扩缩容</el-button><el-button type="primary" @click="$emit('change',resource,'restart')">滚动重启</el-button></template>
      </header>
      <div class="kr-warnings" v-if="Object.keys(errors).length">
        <el-alert v-for="(msg,k) in errors" :key="k" type="warning" :closable="false" :title="(kinds[k]||({replicasets:'副本集',controllerrevisions:'版本历史',podmetrics:'容器用量'})[k])+' · '+msg"/>
      </div>
      <el-tabs v-model="tab">
        <el-tab-pane class="kr-runtime" label="运行时" name="run">
          <div class="kr-grid">
            <section class="kr-rail kr-rail-history"><h3>历史版本 <em>{{versions.length}}</em></h3>
                <button class="kr-all" :class="{on:!currentVersion}" @click="version=selected=''">
                  <span>全部版本</span><small>{{allPods.length}} 个 Pod</small>
                </button>
                <div class="kr-list kr-timeline">
                  <button v-for="v in versions" :key="v.metadata.uid" class="kr-tl" :class="{on:currentVersion===v.metadata.uid,live:activeVersions.has(v.metadata.uid)}" @click="version=v.metadata.uid;selected=''">
                    <span class="kr-tl-dot"></span>
                    <span class="kr-tl-card">
                      <span class="kr-tl-top">
                        <strong :title="v.metadata.name">{{v.metadata.name}}</strong>
                        <em class="kr-tl-rev">#{{rev(v)||'—'}}</em>
                      </span>
                      <span class="kr-tl-time" :title="date(v.metadata.creationTimestamp)">已创建 {{ago(v.metadata.creationTimestamp)}}</span>
                      <span v-if="deploy&&images(v).length" class="kr-tl-images">
                        <code v-for="img in images(v)" :key="img" :title="img">{{shortImage(img)}}</code>
                      </span>
                      <span v-if="deploy" class="kr-tl-metrics">
                        <span><small>期望</small><b>{{v.spec.replicas??0}}</b></span>
                        <span><small>当前</small><b>{{v.status?.replicas||0}}</b></span>
                        <span><small>就绪</small><b>{{v.status?.readyReplicas||0}}</b></span>
                      </span>
                      <span class="kr-tl-foot">
                        <span v-if="activeVersions.has(v.metadata.uid)" class="kr-tl-live">● 在用</span>
                        <span v-else class="kr-tl-idle">未活跃</span>
                        <span class="kr-tl-tip">{{currentVersion===v.metadata.uid?'当前查看':'查看 Pod'}}</span>
                      </span>
                    </span>
                  </button>
                  <p v-if="!versions.length" class="kr-rail-empty">{{loading?'加载中…':'暂无历史版本'}}</p>
                </div>
              </section>
              <section class="kr-rail"><h3>容器组 <em>{{pods.length}}</em></h3>
                <div class="kr-list" :key="currentVersion">
                  <button v-for="p in pods" :key="p.metadata.uid" :class="{on:p===pod}" @click="selected=p.metadata.uid">
                    <b>{{p.metadata.name}}</b><small>{{status(p,'pods')}} · {{p.status?.podIP||'—'}}</small><small>{{p.spec.nodeName||'待调度'}}</small>
                  </button>
                </div>
                <p v-if="!pods.length">{{loading?'加载中…':'未找到关联 Pod'}}</p>
              </section>
            <div class="kr-detail">
            <div v-if="pod" :key="pod.metadata.uid" class="kr-focus">
              <section>
                <header><h3>{{pod.metadata.name}} <em>{{status(pod,'pods')}}</em></h3><el-button @click="$emit('pod',pod)">Pod 详情</el-button><el-button type="danger" plain :disabled="!!pod.metadata.deletionTimestamp" @click="$emit('change',pod,'delete')">删除 Pod</el-button></header>
                <div class="kr-facts">
                  <div>所在节点<b>{{pod.spec.nodeName||'待调度'}}</b></div><div>节点 IP<b>{{pod.status?.hostIP||'—'}}</b></div>
                  <div>Pod IP<b>{{pod.status?.podIP||'—'}}</b></div><div>启动时间<b>{{date(pod.status?.startTime)}}</b></div>
                </div>
                <div class="kr-steps">
                  <span v-for="c in conditions" :key="c.type" :class="{ok:c.status==='True'}" :title="[c.type,c.status,c.message].join(' · ')">
                    {{c.status==='True'?'✓':c.status==='False'?'×':'?'}} {{c.label}}
                  </span>
                </div>
              </section>
              <div class="kr-containers">
                <h3>运行容器 <em>{{containers.length}}</em></h3>
                <div class="kr-rows">
                  <article v-for="c in containers" :key="c.name">
                    <header>
                      <strong><em :class="{init:c.type==='初始化容器',temp:c.type==='临时容器'}">{{c.type}}{{c.sidecar?' · Sidecar':''}}</em>{{c.name}}</strong>
                      <span>CPU <b>{{fmt(c.used.cpu)}} m</b>　内存 <b>{{fmt(c.used.memory)}} MiB</b></span>
                      <el-tag :type="c.tone">{{c.state}}</el-tag>
                      <span class="kr-row-actions">
                        <el-button size="small" @click="$emit('pod',pod,c.name)">日志</el-button>
                        <el-button size="small" type="primary" plain @click="$emit('exec',pod,c.name)">终端</el-button>
                        <el-button size="small" @click="$emit('files',pod,c.name)">文件</el-button>
                      </span>
                    </header>
                    <div class="kr-image">镜像 <code>{{c.image}}</code><span>拉取策略 {{c.imagePullPolicy||'—'}}</span></div>
                    <div class="kr-lifecycle">
                      <span>重启 {{c.restarts}}</span>
                      <span v-if="c.exitCode!=null">退出码 {{c.exitCode}}</span>
                      <span v-else-if="c.ready!=null">{{c.ready?'已就绪':'未就绪'}}</span>
                      <span v-if="c.started">启动 {{date(c.started)}}</span>
                      <span v-if="c.finished">结束 {{date(c.finished)}}</span>
                      <em v-for="port in c.ports" :key="port.containerPort+port.protocol">{{port.containerPort}} / {{port.protocol}}</em>
                    </div>
                  </article>
                </div>
              </div>
            </div>
            <section v-else><el-empty :description="loading?'正在加载容器组…':'当前版本没有关联 Pod'"/><el-button v-if="currentVersion" @click="version=selected=''">查看全部版本</el-button></section>
            <div class="kr-insights">
              <section v-if="pod">
                <h3>Pod 资源分布</h3>
                <div v-for="m in usage" :key="m.key" class="kr-meter">
                  <header><b>{{m.label}}</b><strong>{{m.total==null?'暂无数据':fmt(m.total)+' '+m.unit}}</strong></header>
                  <div class="kr-track"><i v-for="(part,i) in m.parts" :key="part.name" :style="{width:part.share+'%',background:'hsl('+(231+i*137)%360+' 65% 54%)'}"></i></div>
                  <header v-for="(part,i) in m.parts" :key="part.name"><span><i :style="{background:'hsl('+(231+i*137)%360+' 65% 54%)'}"></i>{{part.name}}</span>{{fmt(part.value)}} {{m.unit}}</header>
                </div>
              </section>
            </div>
            </div>
          </div>
        </el-tab-pane>
        <el-tab-pane :label="'服务 · '+services.length" name="svc">
          <div v-if="services.length" class="kr-svc-tab">
            <div class="kr-svc-head"><h3>关联服务 <em>{{services.length}}</em></h3><small>通过 Pod 模板标签匹配到的 Service 与端口</small></div>
            <div class="kr-svc-grid">
              <article v-for="s in services" :key="s.metadata.uid" class="kr-svc-card" :class="'type-'+String(s.spec.type||'ClusterIP').toLowerCase()">
                <header>
                  <span class="kr-svc-ico">SVC</span>
                  <div class="kr-svc-id"><strong>{{s.metadata.name}}</strong><small>{{s.metadata.namespace}} · 创建于 {{date(s.metadata.creationTimestamp)}}</small></div>
                  <span class="kr-svc-type">{{s.spec.type||'ClusterIP'}}</span>
                </header>
                <div class="kr-svc-ipo">
                  <span><small>ClusterIP</small><b>{{s.spec.clusterIP||'—'}}</b></span>
                  <span v-if="s.spec.externalIPs?.length"><small>External IP</small><b>{{s.spec.externalIPs.join(', ')}}</b></span>
                  <span v-if="s.spec.loadBalancerIP"><small>LoadBalancer IP</small><b>{{s.spec.loadBalancerIP}}</b></span>
                </div>
                <div class="kr-svc-ports">
                  <span v-for="p in s.spec.ports||[]" :key="(p.name||'')+p.port" class="kr-svc-port">
                    <em>{{p.protocol||'TCP'}}</em>
                    <b>{{p.port}}</b><i>→</i><span>{{p.targetPort??'—'}}</span>
                    <small v-if="p.name">{{p.name}}</small>
                    <small v-if="p.nodePort">NodePort {{p.nodePort}}</small>
                  </span>
                </div>
                <div v-if="Object.keys(s.spec.selector||{}).length" class="kr-svc-selector">
                  <small>选择器</small>
                  <code v-for="(v,k) in s.spec.selector" :key="k">{{k}}={{v}}</code>
                </div>
                <div v-else class="kr-svc-selector"><small>无选择器</small></div>
              </article>
            </div>
          </div>
          <el-empty v-else description="未找到匹配 Pod 模板标签的服务"/>
        </el-tab-pane>
        <el-tab-pane :label="'应用路由 · '+routes.length" name="routes">
          <el-table :data="routes"><el-table-column prop="name" label="Ingress"/><el-table-column prop="host" label="域名"/><el-table-column prop="path" label="路径"/><el-table-column prop="target" label="目标服务"/></el-table>
        </el-tab-pane>
        <el-tab-pane :label="'配置与存储 · '+bindings.length" name="bindings">
          <div v-if="storeSections.length" class="kr-store-tab">
            <div class="kr-store-intro">
              <strong>关联的配置与存储</strong>
              <span>ConfigMap 支持点击查看内容；PVC / Secret 仅展示挂载引用，不可查看</span>
            </div>
            <div class="kr-store-groups">
              <section v-for="sec in storeSections" :key="sec.type" class="kr-store-section" :class="'is-'+sec.kind">
                <header class="kr-store-sec-head">
                  <span class="kr-store-ico" :class="sec.kind">{{sec.icon}}</span>
                  <h4>{{sec.label}}</h4><em>{{sec.items.length}}</em>
                  <small>{{sec.hint}}</small>
                </header>
                <div class="kr-store-cards">
                  <template v-for="item in sec.items" :key="item.key">
                    <button v-if="sec.viewable" type="button" class="kr-store-card" :class="sec.kind" @click="openConfigMap(item)">
                      <header>
                        <span class="kr-store-ico" :class="sec.kind">{{sec.icon}}</span>
                        <div class="kr-store-name"><strong :title="item.name">{{item.name}}</strong><small>配置字典 · 点击查看内容</small></div>
                        <span class="kr-store-action">查看 ↗</span>
                      </header>
                      <div class="kr-sources">
                        <small>挂载位置 · {{item.sources.length}}</small>
                        <span v-for="src in item.sources" :key="src" :title="src">{{src}}</span>
                      </div>
                    </button>
                    <article v-else class="kr-store-card" :class="sec.kind">
                      <header>
                        <span class="kr-store-ico" :class="sec.kind">{{sec.icon}}</span>
                        <div class="kr-store-name"><strong :title="item.name">{{item.name}}</strong><small>{{sec.type==='PVC'?'持久卷声明':sec.type==='PVC 模板'?'卷声明模板':'密钥引用'}} · 不支持查看</small></div>
                        <span class="kr-store-action kr-store-lock">不可查看</span>
                      </header>
                      <div class="kr-sources">
                        <small>挂载位置 · {{item.sources.length}}</small>
                        <span v-for="src in item.sources" :key="src" :title="src">{{src}}</span>
                      </div>
                    </article>
                  </template>
                </div>
              </section>
            </div>
          </div>
          <el-empty v-else description="该工作负载未关联配置或存储"/>
        </el-tab-pane>
        <el-tab-pane label="元数据" name="meta"><section>
          <h3>控制器标签</h3><el-tag v-for="(v,k) in resource.metadata.labels" :key="k">{{k}}={{v}}</el-tag>
          <h3>Pod 模板标签</h3><el-tag v-for="(v,k) in resource.spec.template.metadata.labels" :key="k">{{k}}={{v}}</el-tag>
          <h3>容器模板</h3><p v-for="c in resource.spec.template.spec.containers" :key="c.name">{{c.name}} · {{c.image}}</p>
          <h3>运行状态</h3><p v-for="c in resource.status?.conditions" :key="c.type">{{c.type}} · {{c.status}}　{{c.message}}</p>
        </section></el-tab-pane>
      </el-tabs>
      <el-dialog v-if="cmDialog" :model-value="true" append-to-body align-center width="min(1480px,92vw)" class="kr-cm-dialog" @close="cmDialog=null">
        <template #header>
          <div class="kr-cm-head">
            <span class="kr-store-ico cm">CM</span>
            <div class="kr-store-name"><strong>{{cmDialog.name}}</strong><small>ConfigMap · {{resource.metadata.namespace}}</small></div>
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
            <div v-if="!cmEntries.length" class="kr-cm-empty">此 ConfigMap 没有数据条目</div>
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
                  <b>{{cmActive.key}}</b><small v-if="cmActive.kind==='binary'">二进制 · Base64</small>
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
