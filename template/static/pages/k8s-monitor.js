window.KubeHistoryPlot={
    props:['rows','unit','label','color','end','minutes','step','events'],
    mounted(){
      this.chart=Vue.markRaw(echarts.init(this.$el))
      this.resize=new ResizeObserver(()=>this.chart.resize())
      this.resize.observe(this.$el)
      this.paint()
    },
    beforeUnmount(){this.resize.disconnect();this.chart.dispose()},
    watch:{rows:'paint',events:'paint'},
    methods:{
      paint(){
        const min=this.end-this.minutes*60, points=[]
        for(const [time,value] of this.rows){
          if(points.length&&time*1000-points.at(-1)[0]>this.step*1500)points.push([(time-this.step)*1000,null])
          points.push([time*1000,Number.isFinite(+value)?+value:null])
        }
        this.chart.setOption({
          animation:false,color:[this.color],grid:{top:32,left:8,right:24,bottom:6,containLabel:true},
          title:{text:this.label,textStyle:{fontSize:12,color:'#486080'}},
          tooltip:{trigger:'axis',renderMode:'richText',valueFormatter:v=>window.KubeMonitorUtil.fmtUnit(v,this.unit)},
          xAxis:{type:'time',min:min*1000,max:this.end*1000,splitNumber:4,axisLabel:{fontSize:10,formatter:'{HH}:{mm}',hideOverlap:true}},
          yAxis:{type:'value',min:0,splitNumber:3,axisLabel:{fontSize:10,formatter:v=>window.KubeMonitorUtil.formatAxis(v,this.unit)},splitLine:{lineStyle:{color:'#e6edf7'}}},
          series:[{type:'line',name:this.label,data:points,showSymbol:points.length===1,areaStyle:{opacity:.09},
            markLine:{silent:true,symbol:'none',lineStyle:{color:'#d46139'},label:{show:false},
              data:this.events.filter(e=>e.warn&&e.time>=min*1000&&e.time<=this.end*1000).map(e=>({xAxis:e.time}))}}]
        },true)
      }
    },
    template:'<div class="kr-plot"></div>'
  }

window.makeKubeMonitor=call=>{
  const metricHistory={
    components:{historyPlot:window.KubeHistoryPlot},props:{cluster:Object,resource:Object,node:Boolean,overview:Boolean},
    data(){return {minutes:this.overview?15:60,result:null,error:'',serial:0}},
    watch:{minutes(){this.result=null;this.load()}},
    mounted(){this.load();this.timer=setInterval(this.load,60000)},
    beforeUnmount(){this.serial++;clearInterval(this.timer)},
    methods:{
      async load(){
        const n=++this.serial,m=this.resource.metadata
        try{
          const data=await call(this.cluster,'/vmhistory',{ns:m.namespace,name:m.name,scope:this.overview?'cluster':this.node?'node':'pod',minutes:this.minutes})
          if(n===this.serial){this.result=data;this.error=''}
        }catch(e){if(n===this.serial)this.error=e.message}
      }
    },
    template:`<div class="kvm-history">
      <div class="kvm-line"><b>历史监控</b><el-radio-group v-model="minutes" size="small"><el-radio-button v-for="n in [15,60,360]" :label="n">{{n===15?'15 分钟':n/60+' 小时'}}</el-radio-button></el-radio-group></div>
      <p v-if="error">{{error}}</p><p v-else-if="!result">正在查询监控…</p>
      <p v-else-if="!result.found">未检测到 infra-ops 监控套件，可前往「集群套件」安装。</p>
      <div class="kvm-plots" v-else><div v-for="k in ['cpu','memory']">
        <p v-if="!result[k]?.length">{{k==='cpu'?'CPU':'内存'}} 暂无采样</p>
        <history-plot v-for="r in result[k]" :key="r.metric.container||k" :rows="r.values.filter(v=>overview||!resource.metadata.creationTimestamp||v[0]*1000>=Date.parse(resource.metadata.creationTimestamp))" :end="result.end" :minutes="minutes" :step="result.step" :events="[]" :label="(r.metric.container||resource.metadata.name)+' · '+(k==='cpu'?'CPU':'内存')" :unit="overview?'%':k==='cpu'?(node?'%':'m'):'MiB'" :color="k==='cpu'?'#079883':'#4d62ce'"/>
      </div></div>
    </div>`
  }

  const panels = window.makeKubeMonitorPanels(call)
  const alertViews = window.makeKubeMonitorAlerts(call)
  const suiteViews = window.makeKubeMonitorSuite(call)
  const U = window.KubeMonitorUtil
  const presets = [
    { key: '15m', label: '15 分钟', minutes: 15 },
    { key: '1h', label: '1 小时', minutes: 60 },
    { key: '6h', label: '6 小时', minutes: 360 },
    { key: '12h', label: '12 小时', minutes: 720 },
    { key: '24h', label: '24 小时', minutes: 1440 },
    { key: '3d', label: '3 天', minutes: 4320 },
    { key: '7d', label: '7 天', minutes: 10080 },
    { key: 'custom', label: '自定义', minutes: 60 },
  ]
  const menuDefs = [
    { key: 'overview', label: '监控概览', desc: '集群 KPI、趋势与 Top 排行', icon: 'M4 13h6V4H4v9zm10 7h6V11h-6v9zM4 20h6v-4H4v4zm10-13h6V4h-6v3z' },
    { key: 'namespaces', label: '命名空间监控', desc: '资源用量、Pod 健康与重启次数', icon: 'M3 6l9-4 9 4-9 4-9-4zm0 6 9 4 9-4M3 18l9 4 9-4' },
    { key: 'nodes', label: '节点监控', desc: 'CPU、内存、磁盘、网络与压力', icon: 'M4 5h16v10H4zM9 19h6M12 15v4' },
    { key: 'workloads', label: '工作负载', desc: 'Deployment / StatefulSet / DaemonSet', icon: 'M4 4h7v7H4zM13 4h7v7h-7zM4 13h7v7H4zM13 13h7v7h-7z' },
    { key: 'containers', label: '容器监控', desc: '容器 CPU、内存、重启与等待原因', icon: 'M4 8l8-4 8 4-8 4-8-4zM4 12l8 4 8-4M4 16l8 4 8-4' },
    { key: 'storage', label: '磁盘与存储', desc: '文件系统、IOPS、await 与 PVC 容量', icon: 'M4 6h16v12H4zM7 9h10M7 13h6' },
    { key: 'network', label: '网络监控', desc: '节点网卡、Pod 网络与 TCP', icon: 'M12 4a3 3 0 100 6 3 3 0 000-6zM5 15a3 3 0 100 6 3 3 0 000-6zM19 15a3 3 0 100 6 3 3 0 000-6zM10.5 9.5L7 15M13.5 9.5L17 15M8 18h8' },
    { key: 'topology', label: '流量拓扑', desc: '服务调用与工作负载流量分布', icon: 'M6 5a2 2 0 100 4 2 2 0 000-4zM18 15a2 2 0 100 4 2 2 0 000-4zM19 5a2 2 0 100 4 2 2 0 000-4zM6 15a2 2 0 100 4 2 2 0 000-4zM8 8l9 0M8 7l8 9M8 17h8' },
    { key: 'overcommit', label: '资源超分', desc: 'Requests / Limits 与 Allocatable 比例', icon: 'M4 18V9M10 18V5M16 18v-7M21 18H3' },
    { key: 'alerts', label: '告警中心', desc: '当前告警、历史、静默与通知记录', icon: 'M12 3l9 16H3L12 3zM12 9v5M12 17h.01' },
    { key: 'rules', label: '告警规则', desc: '可视化阈值与 PromQL/MetricsQL 规则', icon: 'M5 5h14v14H5zM8 9h8M8 13h8M8 17h5' },
    { key: 'notify', label: '消息通知', desc: '钉钉、企业微信、飞书、邮件与 Webhook', icon: 'M4 6h16v12H4zM4 7l8 6 8-6' },
    { key: 'targets', label: '采集目标', desc: '抓取目标诊断与 kubelet 证书', icon: 'M12 3a9 9 0 109 9M12 12l5-5M12 12h.01' },
    { key: 'suite', label: '套件管理', desc: '安装、升级、镜像与卸载', icon: 'M12 3l8 4.5v9L12 21l-8-4.5v-9L12 3zM12 12l8-4.5M12 12v9M12 12L4 7.5' },
  ]

  const monitorPanel = {
    components: {
      metricHistory,
      'kube-monitor-pressure': suiteViews.pressure,
      'kube-monitor-preflight': suiteViews.preflight,
      'kube-monitor-overview': panels.overview,
      'kube-monitor-namespaces': panels.namespaces,
      'kube-monitor-nodes': panels.nodes,
      'kube-monitor-workloads': panels.workloads,
      'kube-monitor-containers': panels.containers,
      'kube-monitor-storage': panels.storage,
      'kube-monitor-network': panels.network,
      'kube-monitor-topology': panels.topology,
      'kube-monitor-overcommit': panels.overcommit,
      'kube-monitor-alerts': alertViews.alerts,
      'kube-monitor-rules': alertViews.rules,
      'kube-monitor-notify': alertViews.notify,
      'kube-monitor-targets': suiteViews.targets,
      'kube-monitor-suite': suiteViews.suite,
    },
    props: ['cluster','spaces','standalone'],
    emits: ['openpod','back','close'],
    data: () => ({
      win:window.__INFRA_WIN__,
      groups:{overview:'总览',namespaces:'资源监控',alerts:'告警与通知',targets:'系统管理'},
      namespace:'default', containerNS:'', storageTab:'disk', active: 'overview', report: null, stream: null, problem: '', connected: false,
      preset: '1h', customStart: null, customEnd: null, presets, menus: menuDefs,
      focusNode: '', suiteInfo: null,
      gateInfo: null, gateLoading: true, gateError: '', onboardingInstall: false,
      notifiedInstallTask: 0,
      sideCollapsed: localStorage.getItem('kmonSideCollapsed') === '1',
    }),
    computed: {
      range() {
        if (this.preset === 'custom') {
          const s = this.customStart ? new Date(this.customStart).getTime() : NaN
          const e = this.customEnd ? new Date(this.customEnd).getTime() : NaN
          if (Number.isFinite(s) && Number.isFinite(e) && e > s) {
            return { mode: 'custom', start: Math.floor(s / 1000), end: Math.floor(e / 1000), error: (e - s) > 31 * 86400 * 1000 ? '自定义时间范围不能超过 31 天，已按最近 31 天展示' : '' }
          }
          return { mode: 'custom', start: Math.floor(Date.now() / 1000) - 3600, end: Math.floor(Date.now() / 1000), error: '请选择有效的开始与结束时间（结束需晚于开始）' }
        }
        const item = presets.find(p => p.key === this.preset) || presets[1]
        return { mode: 'minutes', minutes: item.minutes, error: '' }
      },
      latest() { return Math.max(0, ...Object.values(this.report?.samples || {})) },
      failedTargets() { return (this.report?.targets || []).filter(t => !t.ok).length },
      alertCount() {
        const c = this.report?.alertCounts
        if (c && typeof c.total === 'number') return c.total
        return (this.report?.activeAlerts || []).length
      },
      currentMenu() { return this.menus.find(m => m.key === this.active) || this.menus[0] },
      showRange() { return !['topology','rules','notify','targets','suite'].includes(this.active) },
      suiteInstalled() {
        return !!(this.gateInfo?.installed || this.suiteInfo?.installed || this.report?.source || (this.report?.pods || []).length)
      },
      gateLoadingNow() { return !this.report && !this.gateInfo && !this.gateError && this.gateLoading },
      pageTitle() {
        if (this.gateLoadingNow) return '监控中心'
        if (!this.suiteInstalled) return this.onboardingInstall ? '安装监控套件' : '安装前置预检'
        return this.currentMenu.label
      },
      pageDesc() {
        if (this.gateLoadingNow) return '正在检测监控套件与前置条件'
        if (!this.suiteInstalled) return this.onboardingInstall ? '按引导配置并安装监控套件' : '安装前仅展示预检，通过后再进入安装流程'
        return this.currentMenu.desc
      },
      streamView(){return this.active==='storage'?this.storageTab:this.active},
      subscription(){
        const view=this.streamView
        const minutes=['overview','network'].includes(view)?this.range.minutes:null
        return view+'|'+(minutes||'')+'|'+(view==='namespaces'?this.namespace:'')
      },
      sameScope() {
        return this.report?.view===this.streamView && (this.streamView!=='namespaces'||this.report.namespace===this.namespace)
      },
      statusText() {
        if (this.problem) return '状态流已断开'
        if (this.active==='notify') return '按需加载'
        if (!this.report || !this.sameScope) return '正在检测'
        if (this.report.error || this.report.healthError || this.report.metricsError || this.report.stale) return '需排查'
        if (!this.report.source) return '未发现服务'
        if (!['suite','targets'].includes(this.active)) return this.report.metrics?'指标已更新':'已连接'
        if (!this.latest) return '尚无采样'
        if (this.report.sent === 0 || this.failedTargets || !(this.report.targets || []).length) return '需排查'
        return '采集正常'
      },
      statusTone() {
        return ({ '指标已更新':'ok','已连接':'ok','采集正常': 'ok', '需排查': 'warn', '未发现服务': 'idle', '尚无采样': 'warn', '状态流已断开': 'bad', '正在检测': 'info' }[this.statusText] || 'info')
      },
      showInstallCta() { return this.sameScope && this.report.checked && !this.report.source && this.active !== 'suite' && this.active !== 'rules' && this.active !== 'notify' },
    },
    provide(){return {refreshMonitor:()=>this.connect()}},
    watch:{
      active(key){if(key!=='storage')this.storageTab='disk'},
      subscription(){this.connect()},
      suiteInstalled(v){ if (v) this.onboardingInstall = false },
    },
    mounted() {
      this.connect()
      this.loadGateInfo()
      window.addEventListener('pagehide', this.stop)
    },
    beforeUnmount() {
      this.stop()
      window.removeEventListener('pagehide', this.stop)
    },
    methods: {
      L(v, digits = 1) { return U.num(v, digits) },
      pct(v) { return U.pct(v) },
      time(v) { return U.time(v) },
      stop() {
        if (this.stream) { this.stream.close(); this.stream = null }
        this.connected = false
      },
      connect() {
        this.stop()
        this.problem = ''
        const [view,minutes,namespace]=this.subscription.split('|')
        if(view==='notify')return
        const args = new URLSearchParams({ rev: this.cluster.revision, resource: 'monitor',view })
        if(minutes)args.set('minutes',minutes)
        if(namespace)args.set('namespace',namespace)
        const es = Vue.markRaw(new EventSource('/api/k8s/' + this.cluster.id + '/monitor/stream?' + args))
        this.stream = es
        es.onopen = () => { if (es === this.stream) { this.connected = true; this.problem = '' } }
        es.addEventListener('badges', e => {
          if(es!==this.stream || !this.sameScope || view!=='overview')return
          try { Object.assign(this.report,JSON.parse(e.data)) }
          catch { this.report.healthError='采集状态解析失败' }
        })
        es.addEventListener('report', e => {
          if (es !== this.stream) return
          try {
            const data = JSON.parse(e.data)
            this.problem = ''
            this.trackInstallTask(data.installTask)
            if(data.view!==view || (namespace && data.namespace!==namespace))return
            const failure = data.error || data.metricsError
            if(failure && this.sameScope && this.report.metrics?.installed) {
              this.report = {...this.report,stale:failure,delta:null,installTask:data.installTask ?? this.report.installTask}
            } else {
              if(data.metricsError) {
                data.error=data.metricsError
                delete data.metricsError
              }
              if(this.sameScope && data.healthError && this.report.samples){
                for(const key of ['samples','nodes','podCount','sent','pending'])if(data[key]==null||key==='samples')data[key]=this.report[key]
              }
              this.report = data
            }
          } catch { this.problem = '状态数据解析失败，等待下一次推送' }
        })
        es.onerror = () => { if (es === this.stream) { this.connected = false; this.problem = '状态流已断开，正在自动重连…' } }
      },
      select(key) {
        if (key === 'nodes' && this.active !== 'nodes') this.focusNode = ''
        this.active = key
        if (key === 'suite') this.refreshSuiteInfo()
      },
      toggleSide() {
        this.sideCollapsed = !this.sideCollapsed
        try { localStorage.setItem('kmonSideCollapsed', this.sideCollapsed ? '1' : '0') } catch {}
      },
      go(key) {
        if (!this.menus.some(m => m.key === key)) return
        this.active = key
        if (key === 'suite') this.refreshSuiteInfo()
      },
      checkAdapter() {
        this.go('suite')
        this.$nextTick(() => this.$refs.suite?.checkUpgrade(false, true))
      },
      openNode(node) {
        if (!node) return
        this.focusNode = ''
        this.active = 'nodes'
        this.$nextTick(() => { this.focusNode = node })
      },
      setPreset(key) {
        if (key === 'custom') {
          const now = new Date()
          const start = new Date(now.getTime() - 3600 * 1000)
          if (!this.customStart) this.customStart = start
          if (!this.customEnd) this.customEnd = now
        }
        this.preset = key
      },
      copyNamespace(event) {
        const node = event.currentTarget
        const text = 'infra-ops-addons'
        if (navigator.clipboard?.writeText) {
          navigator.clipboard.writeText(text).then(() => ElMessage.success('已复制命名空间'), () => {
            try { window.getSelection().selectAllChildren(node); ElMessage.warning('已选中命名空间，请按 Ctrl+C 复制') } catch {}
          })
        } else {
          try { window.getSelection().selectAllChildren(node); ElMessage.warning('已选中命名空间，请按 Ctrl+C 复制') } catch {}
        }
      },
      async loadGateInfo() {
        this.gateLoading = true
        this.gateError = ''
        try {
          const data = await call(this.cluster, '/monitor/suite')
          this.gateInfo = data || {}
          this.suiteInfo = data || null
        } catch (e) {
          this.gateError = e.message || '检测监控套件失败'
        } finally {
          this.gateLoading = false
        }
      },
      trackInstallTask(task) {
        if (!task || task.status === 'running' || this.notifiedInstallTask === task.startedAt) return
        const prev = this.report?.installTask
        const wasRunning = prev?.startedAt === task.startedAt && prev.status === 'running'
        this.notifiedInstallTask = task.startedAt
        if (wasRunning) {
          if (task.status === 'succeeded') ElMessage.success('监控套件后台任务已完成，正在刷新套件状态')
          else ElMessage.error('监控套件后台任务失败：' + (task.error || '未知错误'))
        }
        this.$nextTick(() => this.refreshSuiteGate())
      },
      async refreshSuiteGate() {
        await this.loadGateInfo()
        this.connect()
      },
      startOnboardingInstall() {
        this.onboardingInstall = true
        this.$nextTick(() => {
          const view = this.$refs.onboardingSuite
          if (view && typeof view.prepare === 'function') view.prepare(false)
        })
      },
      async refreshSuiteInfo() {
        try {
          const data = await call(this.cluster, '/monitor/suite')
          this.suiteInfo = data
          this.gateInfo = data
        } catch { /* 套件面板会自行提示 */ }
      },
      menuBadge(key) {
        if (key === 'alerts' && this.alertCount > 0) return { text: this.alertCount > 99 ? '99+' : String(this.alertCount), tone: 'bad' }
        if (key === 'targets' && this.failedTargets > 0) return { text: String(this.failedTargets), tone: 'warn' }
        return null
      },
    },
    template: `<div class="kmon" :class="{'kmon-compact':suiteInstalled && sideCollapsed}">
      <header class="kmon-top">
        <button class="kmon-back" type="button" data-infra-tip="返回 K8s 控制页面" aria-label="返回 K8s 控制页面" @click="$emit('back')">
          <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M20 12H4m7-7-7 7 7 7"/></svg>
          <span>返回 K8s</span>
        </button>
        <div class="kmon-top-title">
          <span class="kmon-top-logo" aria-hidden="true"><svg viewBox="0 0 24 24"><path d="M3 13h4l3-7 4 12 3-8 2 3h2"/></svg></span>
          <div class="kmon-heading">
            <h1>{{ pageTitle }}</h1>
            <small :data-infra-value="cluster.name + ' · ' + pageDesc"><b>{{ cluster.name }}</b> · <span class="kmon-copy-ns" @dblclick.stop="copyNamespace">infra-ops-addons</span> · {{ pageDesc }}</small>
          </div>
        </div>
        <div v-if="suiteInstalled" class="kmon-top-tools">
          <span class="kmon-pill kmon-live-pill" :class="statusTone"><i class="kmon-dot"></i>{{ statusText }}</span>
          <span class="kmon-samp" v-if="sameScope && latest">最近样本 {{ time(latest) }}</span>
          <template v-if="showRange">
            <el-select :model-value="preset" size="small" style="width:118px" @change="setPreset">
              <el-option v-for="p in presets" :key="p.key" :label="p.label" :value="p.key"/>
            </el-select>
            <template v-if="preset === 'custom'">
              <el-date-picker v-model="customStart" type="datetime" size="small" placeholder="开始时间" style="width:170px"/>
              <span class="kmon-range-sep">至</span>
              <el-date-picker v-model="customEnd" type="datetime" size="small" placeholder="结束时间" style="width:170px"/>
            </template>
          </template>
          <span v-else-if="active==='topology'" class="kmon-samp">实时速率 · 2 分钟窗口</span>
          <el-button v-if="active!=='notify'" size="small" @click="connect" :loading="!connected && !problem">重新检测</el-button>
        </div>
        <div v-else-if="!gateLoadingNow" class="kmon-top-tools">
          <span class="kmon-pill" :class="onboardingInstall ? 'info' : 'warn'">{{ onboardingInstall ? '安装配置中' : '安装前预检' }}</span>
          <el-button size="small" :loading="gateLoading" @click="refreshSuiteGate">重新检测套件</el-button>
        </div>
        <div class="kmon-window">
          <template v-if="!standalone">
            <button data-infra-tip="最小化" @click="win?.minimise()">─</button>
            <button data-infra-tip="最大化或还原" @click="win?.toggleMaximise()">□</button>
          </template>
          <button data-infra-tip="退出集群管理" @click="$emit('close')">✕</button>
        </div>
      </header>
      <div class="kmon-stage">
      <div v-if="suiteInstalled && showRange && range.error" class="kmon-range-error">{{ range.error }}</div>
      <div v-if="suiteInstalled && (problem || (sameScope && (report.error || report.stale || report.healthError)))" class="kmon-stream-alert">
        <span>{{ problem || report.error || report.stale || report.healthError }}<template v-if="sameScope && report.stale"> · 当前保留 {{ time(report.checked) }} 的数据，等待自动重试</template></span>
        <el-button size="small" @click="connect">重新连接</el-button>
      </div>
      <div v-if="suiteInstalled && showInstallCta" class="kmon-install-cta">
        <div><b>尚未检测到监控套件</b><small>安装 VictoriaMetrics、vmagent、vmalert、Alertmanager 与通知适配器后即可查看实时监控与告警。</small></div>
        <el-button type="primary" size="small" @click="active = 'suite'; refreshSuiteInfo()">前往套件管理</el-button>
      </div>
      <div v-if="gateLoadingNow" class="kmon-content kmon-gate-loading">
        <div class="kmon-card kmon-preflight-loading">正在检测监控套件与集群环境…</div>
      </div>
      <div v-else-if="!suiteInstalled" class="kmon-gate">
        <kube-monitor-preflight v-if="!onboardingInstall" :cluster="cluster" :report="report" @install="startOnboardingInstall" @refresh="refreshSuiteGate"/>
        <kube-monitor-suite v-else ref="onboardingSuite" :cluster="cluster" :report="report" :info="suiteInfo || gateInfo" @openpod="(pod, logs) => $emit('openpod', pod, logs)" @refresh="refreshSuiteGate" @navigate="go"/>
      </div>
      <div v-else class="kmon-body">
        <aside class="kmon-side" :class="{ collapsed: sideCollapsed }">
          <div class="kmon-side-head">
            <span class="kmon-side-title">监控中心</span>
            <infra-tip :content="sideCollapsed ? '展开侧边栏' : '收起侧边栏'" placement="right" :show-after="200">
              <button type="button" class="kmon-side-toggle" :aria-label="sideCollapsed ? '展开侧边栏' : '收起侧边栏'" :aria-expanded="!sideCollapsed" @click="toggleSide">
                <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M15 6l-6 6 6 6"/></svg>
              </button>
            </infra-tip>
          </div>
          <nav>
            <template v-for="m in menus" :key="m.key">
            <div v-if="groups[m.key]" class="kmon-group">{{ groups[m.key] }}</div>
            <infra-tip :content="m.label" placement="right" :disabled="!sideCollapsed" :show-after="150">
              <button type="button" class="kmon-nav-item" :aria-label="m.label" :aria-current="active===m.key?'page':null" :class="{ on: active === m.key }" @click="select(m.key)">
                <svg viewBox="0 0 24 24" aria-hidden="true"><path :d="m.icon"/></svg>
                <span class="kmon-nav-label">{{ m.label }}</span>
                <span v-if="menuBadge(m.key)" class="kmon-nav-badge" :class="menuBadge(m.key).tone">{{ menuBadge(m.key).text }}</span>
              </button>
            </infra-tip>
            </template>
          </nav>
          <div class="kmon-side-foot">
            <small>集群内采集与告警</small>
            <span>关闭桌面程序后继续运行</span>
          </div>
        </aside>
        <main class="kmon-content">
          <kube-monitor-overview v-if="active === 'overview'" :cluster="cluster" :range="range" :report="report" @navigate="go"/>
          <kube-monitor-namespaces :spaces="spaces" @change-namespace="namespace=$event" :namespace="namespace" :key="namespace" v-else-if="active === 'namespaces'" :cluster="cluster" :range="range" :report="report"/>
          <kube-monitor-nodes v-else-if="active === 'nodes'" :cluster="cluster" :range="range" :report="report" :focus-node="focusNode" @navigate="go"/>
          <kube-monitor-workloads v-else-if="active === 'workloads'" :cluster="cluster" :range="range" :report="report" @navigate="go"/>
          <kube-monitor-containers :namespace="containerNS" :spaces="spaces" @change-namespace="containerNS=$event || ''" v-else-if="active === 'containers'" :cluster="cluster" :range="range" :report="report" @navigate="go"/>
          <kube-monitor-storage v-else-if="active === 'storage'" :cluster="cluster" :range="range" :report="report" :initial-tab="storageTab" @tab="storageTab=$event" @navigate="go" @open-node="openNode"/>
          <kube-monitor-network v-else-if="active === 'network'" :cluster="cluster" :range="range" :report="report" @navigate="go"/>
          <kube-monitor-topology v-else-if="active === 'topology'" :cluster="cluster" :range="range" :report="report"/>
          <kube-monitor-overcommit v-else-if="active === 'overcommit'" :cluster="cluster" :range="range" :report="report" @navigate="go"/>
          <kube-monitor-alerts v-else-if="active === 'alerts'" :cluster="cluster" :range="range" :report="report" @navigate="go"/>
          <kube-monitor-rules v-else-if="active === 'rules'" :cluster="cluster" :report="report" @navigate="go"/>
          <kube-monitor-notify v-else-if="active === 'notify'" :cluster="cluster" @navigate="go" @check-adapter="checkAdapter"/>
          <kube-monitor-targets v-else-if="active === 'targets'" :cluster="cluster" :report="report" @navigate="go" @refresh="connect"/>
          <kube-monitor-suite v-else-if="active === 'suite'" ref="suite" :cluster="cluster" :report="report" :info="suiteInfo" @openpod="(pod, logs) => $emit('openpod', pod, logs)" @refresh="refreshSuiteGate" @navigate="go"/>
        </main>
      </div>
      </div>
    </div>`
  }
  return { monitorPanel, metricHistory }
}
