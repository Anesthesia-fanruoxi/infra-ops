(() => {
  const U = window.KubeMonitorUtil
  function appendSamples(history,delta){
    if(!history || !delta || history.step!==delta.step || history.end>delta.end)return history
    const start=delta.end-delta.minutes*60
    const series={}
    for(const key of new Set([...Object.keys(history.series||{}),...Object.keys(delta.series||{})])){
      const groups=new Map()
      for(const line of [...(history.series?.[key]||[]),...(delta.series?.[key]||[])]){
        const id=JSON.stringify(line.metric||{})
        if(!groups.has(id))groups.set(id,{metric:line.metric,points:new Map()})
        const group=groups.get(id)
        for(const point of line.values||[])if(point[0]>=start)group.points.set(point[0],point)
      }
      series[key]=Array.from(groups.values(),g=>({metric:g.metric,values:[...g.points.values()].sort((a,b)=>a[0]-b[0])})).filter(g=>g.values.length)
    }
    return {...history,...delta,start,series}
  }
  const mixin = {
    inject:['refreshMonitor'],
    methods: {
      readMetrics(view) {
        if (this.report?.view !== view) return null
        this.loading = false
        this.error = this.report.metricsError || ''
        return this.report.metrics || null
      },
      num: U.num, pct: U.pct, bytes: U.bytes, rate: U.rate, cores: U.cores, fmtUnit: U.fmtUnit,
      time: U.time, duration: U.duration, sevLabel: U.severityLabel, sevTone: U.severityTone,
      tone: U.toneClass, finite: U.finite,
      progressWidth(v) { const n = U.finite(v); return n === null ? 0 : Math.min(100, Math.max(0, n)) + '%' },
      barTone(v) { const n = U.finite(v); if (n === null) return 'idle'; if (n >= 90) return 'bad'; if (n >= 75) return 'warn'; return 'ok' },
      nodeObject(obj) { return obj || {} },
    },
  }
  const rangeQuery = (range) => {
    if (!range) return { minutes: 15 }
    if (range.mode === 'custom') return { start: range.start, end: range.end }
    return { minutes: range.minutes }
  }
  const chartSeries = (list, nameFn) => (list || []).map((s, i) => ({
    name: nameFn ? nameFn(s, i) : (s.metric?.phase || s.metric?.container || s.metric?.job || '系列 ' + (i + 1)),
    values: s.values || [],
  }))

  window.makeKubeMonitorPanels = (call) => {
    const charts = { KubeLineChart: window.KubeLineChart, KubeBarChart: window.KubeBarChart }
    const Overview = {
      mixins: [mixin],
      components: charts,
      props: { cluster: Object, range: Object, report: Object },
      emits: ['navigate'],
      data: () => ({ loading: true, error: '', data: null, trends: null, trendError: '', serial: 0 }),
      computed: {
        installed() { return this.data ? this.data.installed !== false : true },
        summary() { return this.data?.summary || {} },
        nodes() {
          const list = [...(this.data?.nodes || [])]
          return list.sort((a, b) => {
            const ra = a.ready === false ? 0 : 1, rb = b.ready === false ? 0 : 1
            if (ra !== rb) return ra - rb
            return (Number(b.cpu) || 0) - (Number(a.cpu) || 0)
          })
        },
        top() { return this.data?.top || {} },
        abnormal() { return this.data?.abnormal || { pods: [], nodes: [], workloads: [] } },
        warnings() { return [...(this.data?.warnings || []), ...(this.trends?.warnings || [])] },
        activeAlerts() { return this.report?.activeAlerts || [] },
        alertCounts() { return this.report?.alertCounts || {} },
        targets() { return this.report?.targets || [] },
        failedTargets() { return this.targets.filter(t => !t.ok) },
        healthText() {
          if (!this.targets.length) return '—'
          return (this.targets.length - this.failedTargets.length) + ' / ' + this.targets.length
        },
        cpuChart() { return chartSeries(this.trends?.series?.cpu, () => 'CPU 使用率') },
        memChart() { return chartSeries(this.trends?.series?.memory, () => '内存使用率') },
        diskChart() { return chartSeries(this.trends?.series?.disk, () => '磁盘使用率') },
        netChart() {
          return [
            ...chartSeries(this.trends?.series?.rx, () => '接收'),
            ...chartSeries(this.trends?.series?.tx, () => '发送'),
          ]
        },
        podChart() { return chartSeries(this.trends?.series?.pods, s => s.metric?.phase || 'Pod') },
        restartChart() { return chartSeries(this.trends?.series?.restarts, () => '近 1 小时重启') },
      },
      mounted() { this.reload() },
      beforeUnmount() { this.serial++ },
      watch: {
        range: { handler() { this.reload() }, deep: true },
        report() {
          this.loadMetrics()
          if(this.range.mode!=='custom')this.trends=appendSamples(this.trends,this.report?.delta)
        },
      },
      methods: {
        loadMetrics() {
          const data = this.readMetrics('overview')
          if (!data) return
          this.data = data
        },
        async loadTrends() {
          const n = this.serial
          try {
            const data = await call(this.cluster, '/monitor/trends', rangeQuery(this.range))
            if (n !== this.serial) return
            this.trends = data; this.trendError = ''
          } catch (e) { if (n === this.serial) this.trendError = e.message }
        },
        reload() {
          this.loading = !this.data
          this.serial++
          this.trends=null
          this.loadMetrics()
          this.loadTrends()
        },
      },
      template: `<div class="kmon-panel">
        <div class="kmon-panel-head">
          <div><h2>监控概览</h2><small>{{ cluster.name }} · 集群资源与健康状态</small></div>
          <el-button @click="refreshMonitor();reload()" :loading="loading">刷新</el-button>
        </div>
        <el-alert v-if="error" type="error" :closable="false" :title="'监控概览加载失败：' + error" class="kmon-mb">
          <el-button size="small" @click="refreshMonitor();reload()">重试</el-button>
        </el-alert>
        <div v-if="data && !installed" class="kmon-empty-card">
          <h3>尚未安装监控套件</h3>
          <p>安装后即可采集集群 CPU、内存、磁盘、网络、PVC、资源超分与告警数据。</p>
          <el-button type="primary" @click="$emit('navigate','suite')">前往套件管理</el-button>
        </div>
        <template v-else>
          <div v-if="loading && !data" class="kmon-skeleton-grid">
            <div v-for="i in 8" :key="i" class="kmon-skeleton"></div>
          </div>
          <template v-else-if="data">
            <div class="kmon-kpi-grid">
              <button class="kmon-kpi" @click="$emit('navigate','nodes')">
                <span class="kmon-kpi-label">节点就绪</span>
                <strong>{{ summary.nodes?.ready ?? '—' }} <i>/ {{ summary.nodes?.total ?? '—' }}</i></strong>
                <span class="kmon-kpi-foot" :class="summary.nodes?.notReady ? 'bad' : 'ok'">{{ summary.nodes?.notReady ? summary.nodes.notReady + ' 个节点未就绪' : '全部节点就绪' }}</span>
              </button>
              <button class="kmon-kpi" @click="$emit('navigate','workloads')">
                <span class="kmon-kpi-label">Pod 总数</span>
                <strong>{{ summary.pods?.total ?? '—' }}</strong>
                <span class="kmon-kpi-foot">运行中 {{ summary.pods?.running ?? '—' }} · 等待 {{ summary.pods?.pending ?? '—' }} · 失败 {{ summary.pods?.failed ?? '—' }}</span>
              </button>
              <button class="kmon-kpi" @click="$emit('navigate','overcommit')">
                <span class="kmon-kpi-label">CPU 使用率</span>
                <strong>{{ pct(summary.cpu?.usagePct) }}</strong>
                <span class="kmon-kpi-bar"><i :class="tone(summary.cpu?.usagePct)" :style="{width:progressWidth(summary.cpu?.usagePct)}"></i></span>
                <span class="kmon-kpi-foot">{{ summary.cpu?.hasUsage ? cores(summary.cpu?.usageCores) + ' / ' + cores(summary.cpu?.allocatable) + ' 可分配' : '暂无 CPU 采样' }}</span>
              </button>
              <button class="kmon-kpi" @click="$emit('navigate','overcommit')">
                <span class="kmon-kpi-label">内存使用率</span>
                <strong>{{ pct(summary.memory?.usagePct) }}</strong>
                <span class="kmon-kpi-bar"><i :class="tone(summary.memory?.usagePct)" :style="{width:progressWidth(summary.memory?.usagePct)}"></i></span>
                <span class="kmon-kpi-foot">{{ summary.memory?.hasUsage ? bytes(summary.memory?.usedBytes) + ' / ' + bytes(summary.memory?.totalBytes) : '暂无内存采样' }}</span>
              </button>
              <button class="kmon-kpi" @click="$emit('navigate','storage')">
                <span class="kmon-kpi-label">磁盘使用率</span>
                <strong>{{ pct(summary.disk?.usagePct) }}</strong>
                <span class="kmon-kpi-bar"><i :class="tone(summary.disk?.usagePct)" :style="{width:progressWidth(summary.disk?.usagePct)}"></i></span>
                <span class="kmon-kpi-foot">{{ summary.disk?.hasUsage ? '剩余 ' + bytes(summary.disk?.availBytes) + ' / ' + bytes(summary.disk?.totalBytes) : '暂无文件系统采样' }}</span>
              </button>
              <button class="kmon-kpi" @click="$emit('navigate','network')">
                <span class="kmon-kpi-label">网络吞吐（全集群）</span>
                <strong class="kmon-kpi-small">{{ rate(summary.network?.rxBps) }}</strong>
                <span class="kmon-kpi-foot">发送 {{ rate(summary.network?.txBps) }}</span>
              </button>
              <button class="kmon-kpi" @click="$emit('navigate','storage')">
                <span class="kmon-kpi-label">PVC 容量</span>
                <strong>{{ summary.pvc?.hasStats ? pct(summary.pvc?.usagePct) : '—' }}</strong>
                <span class="kmon-kpi-bar"><i :class="tone(summary.pvc?.usagePct)" :style="{width:progressWidth(summary.pvc?.usagePct)}"></i></span>
                <span class="kmon-kpi-foot">{{ summary.pvc?.hasStats ? summary.pvc.withStats + ' 个卷有统计 · ' + bytes(summary.pvc.used) + ' / ' + bytes(summary.pvc.capacity) : '暂无 PVC 容量统计' }}</span>
              </button>
              <button class="kmon-kpi" @click="$emit('navigate','alerts')">
                <span class="kmon-kpi-label">活跃告警</span>
                <strong :class="{ 'kmon-bad-text': (alertCounts.total || 0) > 0 }">{{ alertCounts.total ?? '—' }}</strong>
                <span class="kmon-kpi-foot">严重 {{ alertCounts.critical ?? 0 }} · 警告 {{ alertCounts.warning ?? 0 }} · 已静默 {{ alertCounts.silenced ?? 0 }}</span>
              </button>
              <button class="kmon-kpi" @click="$emit('navigate','targets')">
                <span class="kmon-kpi-label">采集健康</span>
                <strong :class="{ 'kmon-bad-text': failedTargets.length > 0 }">{{ healthText }}</strong>
                <span class="kmon-kpi-foot">{{ failedTargets.length ? failedTargets.length + ' 个目标异常' : (targets.length ? '全部目标采集正常' : '等待目标数据') }}</span>
              </button>
            </div>
            <el-alert v-if="warnings.length" type="warning" :closable="false" class="kmon-mb">
              <template #title>部分指标暂不可用</template>
              <div v-for="w in warnings" :key="w" class="kmon-warn-line">{{ w }}</div>
            </el-alert>
            <div v-if="trendError" class="kmon-note">趋势图查询失败：{{ trendError }}</div>
            <div class="kmon-chart-grid">
              <section class="kmon-card">
                <header><b>CPU 使用率</b><small>全集群平均</small></header>
                <kube-line-chart :series="cpuChart" unit="%" :height="220"/>
              </section>
              <section class="kmon-card">
                <header><b>内存使用率</b><small>全集群</small></header>
                <kube-line-chart :series="memChart" unit="%" :height="220"/>
              </section>
              <section class="kmon-card">
                <header><b>磁盘使用率</b><small>根分区加权平均</small></header>
                <kube-line-chart :series="diskChart" unit="%" :height="220"/>
              </section>
              <section class="kmon-card">
                <header><b>网络收发速率</b><small>物理/聚合网卡</small></header>
                <kube-line-chart :series="netChart" unit="B/s" :height="220"/>
              </section>
              <section class="kmon-card">
                <header><b>Pod 数量变化</b><small>按阶段</small></header>
                <kube-line-chart :series="podChart" unit="" :height="220"/>
              </section>
              <section class="kmon-card">
                <header><b>容器重启趋势</b><small>近 1 小时增量</small></header>
                <kube-line-chart :series="restartChart" unit="次" :height="220"/>
              </section>
            </div>
            <div class="kmon-grid-2">
              <section class="kmon-card">
                <header><b>节点状态</b><small>异常优先 · {{ nodes.length }} 个节点</small></header>
                <div class="kmon-table-wrap">
                  <table class="kmon-table">
                    <thead><tr><th>节点</th><th>状态</th><th>CPU</th><th>内存</th><th>磁盘</th><th>Pod</th><th>负载</th></tr></thead>
                    <tbody>
                      <tr v-for="n in nodes" :key="n.name" class="kmon-click-row" @click="$emit('navigate','nodes')">
                        <td class="kmon-mono">{{ n.name }}</td>
                        <td><span class="kmon-pill" :class="n.ready ? 'ok' : 'bad'">{{ n.ready ? 'Ready' : 'NotReady' }}</span></td>
                        <td>{{ pct(n.cpu) }}</td>
                        <td>{{ pct(n.memory) }}</td>
                        <td>{{ pct(n.diskPct) }}</td>
                        <td>{{ num(n.pods, 0) }}<small v-if="n.podsAlloc"> / {{ num(n.podsAlloc, 0) }}</small></td>
                        <td>{{ num(n.load, 2) }}</td>
                      </tr>
                      <tr v-if="!nodes.length"><td colspan="7" class="kmon-empty-cell">暂无节点采样</td></tr>
                    </tbody>
                  </table>
                </div>
              </section>
              <section class="kmon-card">
                <header><b>最近告警</b><small>当前触发</small><el-button link type="primary" @click="$emit('navigate','alerts')">全部 →</el-button></header>
                <div class="kmon-alert-list">
                  <div v-for="a in activeAlerts.slice(0, 6)" :key="a.fingerprint" class="kmon-alert-mini" :class="sevTone(a.severity)">
                    <span class="kmon-pill" :class="sevTone(a.severity)">{{ sevLabel(a.severity) }}</span>
                    <b>{{ a.ruleName || a.name }}</b>
                    <span>{{ a.object }}</span>
                    <small>{{ time(a.startsAt) }}</small>
                  </div>
                  <div v-if="!activeAlerts.length" class="kmon-empty-inline">{{report?.alertError || (report?.activeAlerts ? '当前没有活跃告警' : '正在查询告警…')}}</div>
                </div>
              </section>
            </div>
            <div class="kmon-grid-3">
              <section class="kmon-card">
                <header><b>CPU Top 10</b><small>Pod 合计</small></header>
                <div class="kmon-rank-list">
                  <div v-for="(r, i) in top.cpu" :key="r.namespace + '/' + r.pod">
                    <span class="kmon-rank-no">{{ i + 1 }}</span>
                    <span class="kmon-rank-name" :data-infra-value="r.namespace + '/' + r.pod">{{ r.pod }}<small>{{ r.namespace }}</small></span>
                    <b>{{ fmtUnit(r.value, 'm') }}</b>
                  </div>
                  <div v-if="!(top.cpu || []).length" class="kmon-empty-inline">暂无容器 CPU 采样</div>
                </div>
              </section>
              <section class="kmon-card">
                <header><b>内存 Top 10</b><small>Pod 合计</small></header>
                <div class="kmon-rank-list">
                  <div v-for="(r, i) in top.memory" :key="r.namespace + '/' + r.pod">
                    <span class="kmon-rank-no">{{ i + 1 }}</span>
                    <span class="kmon-rank-name" :data-infra-value="r.namespace + '/' + r.pod">{{ r.pod }}<small>{{ r.namespace }}</small></span>
                    <b>{{ fmtUnit(r.value, 'MiB') }}</b>
                  </div>
                  <div v-if="!(top.memory || []).length" class="kmon-empty-inline">暂无容器内存采样</div>
                </div>
              </section>
              <section class="kmon-card">
                <header><b>磁盘使用率 Top 10</b><small>挂载点</small></header>
                <div class="kmon-rank-list">
                  <div v-for="(r, i) in top.disk" :key="r.node + r.mountpoint + r.device">
                    <span class="kmon-rank-no">{{ i + 1 }}</span>
                    <span class="kmon-rank-name" :data-infra-value="r.node + ' ' + r.mountpoint">{{ r.mountpoint }}<small>{{ r.node }} · {{ r.device }}</small></span>
                    <b :class="barTone(r.value)">{{ pct(r.value) }}</b>
                  </div>
                  <div v-if="!(top.disk || []).length" class="kmon-empty-inline">暂无文件系统采样</div>
                </div>
              </section>
              <section class="kmon-card">
                <header><b>网络流量 Top 10</b><small>节点收发合计</small></header>
                <div class="kmon-rank-list">
                  <div v-for="(r, i) in top.network" :key="r.node">
                    <span class="kmon-rank-no">{{ i + 1 }}</span>
                    <span class="kmon-rank-name" :data-infra-value="r.node">{{ r.node }}<small>收 {{ rate(r.rxBps) }} · 发 {{ rate(r.txBps) }}</small></span>
                    <b>{{ rate(r.value) }}</b>
                  </div>
                  <div v-if="!(top.network || []).length" class="kmon-empty-inline">暂无网络采样</div>
                </div>
              </section>
              <section class="kmon-card">
                <header><b>异常工作负载</b><small>{{ abnormal.workloads.length }} 项</small></header>
                <div class="kmon-rank-list">
                  <div v-for="w in abnormal.workloads.slice(0, 10)" :key="w.kind + w.namespace + w.name">
                    <span class="kmon-pill" :class="w.state === 'warn' ? 'warn' : 'idle'">{{ w.kind }}</span>
                    <span class="kmon-rank-name">{{ w.name }}<small>{{ w.namespace }}</small></span>
                    <b :class="w.abnormal ? 'warn' : ''">{{ num(w.ready, 0) }} / {{ num(w.desired, 0) }}</b>
                  </div>
                  <div v-if="!abnormal.workloads.length" class="kmon-empty-inline">未发现异常工作负载</div>
                </div>
              </section>
              <section class="kmon-card">
                <header><b>异常 Pod</b><small>{{ abnormal.pods.length }} 项</small></header>
                <div class="kmon-rank-list">
                  <div v-for="p in abnormal.pods.slice(0, 10)" :key="p.namespace + '/' + p.pod">
                    <span class="kmon-pill" :class="p.reason ? 'warn' : 'bad'">{{ p.reason || p.phase }}</span>
                    <span class="kmon-rank-name" :data-infra-value="p.namespace + '/' + p.pod">{{ p.pod }}<small>{{ p.namespace }}</small></span>
                  </div>
                  <div v-if="!abnormal.pods.length" class="kmon-empty-inline">未发现异常 Pod</div>
                </div>
              </section>
            </div>
            <div v-if="(data.notes || []).length" class="kmon-note-list">
              <div v-for="n in data.notes" :key="n">{{ n }}</div>
            </div>
          </template>
        </template>
      </div>`,
    }

    const Nodes = {
      mixins: [mixin],
      components: charts,
      props: { cluster: Object, range: Object, report: Object, focusNode: String },
      emits: ['navigate'],
      data: () => ({
        loading: true, error: '', nodes: [], warnings: [], selected: '', viewMode: 'cards',
        detail: null, series: null, pods: [], events: [], detailLoading: false, detailErrors: {},
        search: '', onlyAbnormal: false, sortKey: 'cpu', serial: 0, detailSerial: 0,
      }),
      computed: {
        filtered() {
          return this.nodes.filter(n => {
            if (this.onlyAbnormal && n.ready !== false) return false
            return !this.search.trim() || n.name.toLowerCase().includes(this.search.trim().toLowerCase())
          })
        },
        sorted() {
          const key = this.sortKey
          return [...this.filtered].sort((a, b) => {
            const ra = a.ready === false ? 0 : 1, rb = b.ready === false ? 0 : 1
            if (ra !== rb) return ra - rb
            if (key === 'name') return a.name.localeCompare(b.name)
            if (key === 'disk') return (Number(b.diskPct) || 0) - (Number(a.diskPct) || 0)
            if (key === 'memory') return (Number(b.memory) || 0) - (Number(a.memory) || 0)
            if (key === 'load') return (Number(b.load1) || 0) - (Number(a.load1) || 0)
            return (Number(b.cpu) || 0) - (Number(a.cpu) || 0)
          })
        },
        cpuChart() { return chartSeries(this.series?.series?.cpu, () => 'CPU 使用率') },
        memChart() { return chartSeries(this.series?.series?.memory, () => '内存使用率') },
        diskChart() { return chartSeries(this.series?.series?.disk, () => '磁盘使用率') },
        netChart() {
          return [
            ...chartSeries(this.series?.series?.rx, () => '接收'),
            ...chartSeries(this.series?.series?.tx, () => '发送'),
          ]
        },
        loadChart() { return chartSeries(this.series?.series?.load1, () => 'Load 1m') },
        diskIChart() {
          return [
            ...chartSeries(this.series?.series?.diskRead, () => '读取'),
            ...chartSeries(this.series?.series?.diskWrite, () => '写入'),
          ]
        },
        certInfo() {
          const exp = this.detail?.summary?.certExpiry
          if (this.finite(exp) === null) return null
          const days = (exp - Date.now() / 1000) / 86400
          return { expiresAt: exp, days, expired: days < 0, expiring: days >= 0 && days < 30 }
        },
        warningEvents() {
          return [...this.events].filter(e => e.type === 'Warning').sort((a, b) => this.eventTime(b).localeCompare(this.eventTime(a)))
        },
      },
      mounted() { this.load(); if (this.focusNode) this.select(this.focusNode) },
      beforeUnmount() { this.serial++; this.detailSerial++ },
      watch: {
        range: { handler() { this.load(); if (this.selected) this.loadDetail(this.selected) }, deep: true },
        focusNode(v) { if (v) { this.select(v) } },
        report() { this.load() },
      },
      methods: {
        eventTime(e) { return e.series?.lastObservedTime || e.lastTimestamp || e.eventTime || e.metadata?.creationTimestamp || '' },
        load() {
          const data = this.readMetrics('nodes')
          if (!data) return
          this.nodes = data.nodes || []; this.warnings = data.warnings || []
          if (!this.selected || !this.nodes.some(x => x.name === this.selected)) {
            const first = this.sorted[0]
            if (first) this.select(first.name)
          }
        },
        select(name) {
          if (!name) return
          this.selected = name
          this.loadDetail(name)
          this.$nextTick(() => {
            const el = this.$el.querySelector?.('.kmon-node-card.selected')
            if (el?.scrollIntoView) el.scrollIntoView({ block: 'nearest', behavior: 'smooth' })
          })
        },
        async loadDetail(name) {
          const n = ++this.detailSerial
          this.detailLoading = true; this.detailErrors = {}
          const tasks = [
            ['detail', call(this.cluster, '/monitor/metrics', { view: 'node', node: name })],
            ['series', call(this.cluster, '/monitor/series', { view: 'node', node: name, ...rangeQuery(this.range) })],
            ['pods', call(this.cluster, '/nodepods', { name })],
            ['events', call(this.cluster, '/nodeevents', { name })],
          ]
          const results = await Promise.allSettled(tasks.map(([, p]) => p))
          if (n !== this.detailSerial) return
          results.forEach((res, i) => {
            const key = tasks[i][0]
            if (res.status === 'fulfilled') {
              if (key === 'detail') this.detail = res.value
              else if (key === 'series') this.series = res.value
              else if (key === 'pods') this.pods = res.value?.items || []
              else if (key === 'events') this.events = res.value?.items || []
            } else {
              this.detailErrors[key] = res.reason?.message || '读取失败'
            }
          })
          this.detailLoading = false
        },
      },
      template: `<div class="kmon-panel">
        <div class="kmon-panel-head">
          <div><h2>节点监控</h2><small>CPU、内存、磁盘、网络与节点压力</small></div>
          <div class="kmon-tools">
            <el-input v-model="search" clearable placeholder="搜索节点名称" style="width:180px"/>
            <el-switch v-model="onlyAbnormal" active-text="仅异常"/>
            <el-select v-model="sortKey" style="width:120px" size="small">
              <el-option label="CPU ↓" value="cpu"/><el-option label="内存 ↓" value="memory"/>
              <el-option label="磁盘 ↓" value="disk"/><el-option label="负载 ↓" value="load"/>
              <el-option label="名称" value="name"/>
            </el-select>
            <el-radio-group v-model="viewMode" size="small"><el-radio-button label="cards">卡片</el-radio-button><el-radio-button label="table">对比表</el-radio-button></el-radio-group>
            <el-button @click="refreshMonitor" :loading="loading">刷新</el-button>
          </div>
        </div>
        <el-alert v-if="error" type="error" :closable="false" :title="'节点数据加载失败：' + error" class="kmon-mb"/>
        <el-alert v-if="warnings.length" type="warning" :closable="false" class="kmon-mb">
          <template #title>部分指标缺失</template>
          <div v-for="w in warnings" :key="w">{{ w }}</div>
        </el-alert>
        <div v-if="loading && !nodes.length" class="kmon-skeleton-grid"><div v-for="i in 4" :key="i" class="kmon-skeleton"></div></div>
        <template v-else>
          <div v-if="!sorted.length" class="kmon-empty-card"><h3>暂无节点数据</h3><p>{{ nodes.length ? '当前筛选条件没有匹配节点' : '请确认 node-exporter 与 kube-state-metrics 正在采集' }}</p></div>
          <div v-else-if="viewMode === 'cards'" class="kmon-node-grid">
            <button v-for="n in sorted" :key="n.name" class="kmon-node-card" :class="{selected:selected === n.name, bad:n.ready === false}" @click="select(n.name)">
              <div class="kmon-node-head">
                <b :data-infra-value="n.name">{{ n.name }}</b>
                <span class="kmon-pill" :class="n.ready === false ? 'bad' : n.ready === true ? 'ok' : 'idle'">{{ n.ready === false ? 'NotReady' : n.ready === true ? 'Ready' : '状态未知' }}</span>
              </div>
              <div class="kmon-meter-row"><span>CPU</span><i><em :class="barTone(n.cpu)" :style="{width:progressWidth(n.cpu)}"></em></i><b>{{ pct(n.cpu) }}</b></div>
              <div class="kmon-meter-row"><span>内存</span><i><em :class="barTone(n.memory)" :style="{width:progressWidth(n.memory)}"></em></i><b>{{ pct(n.memory) }}</b></div>
              <div class="kmon-meter-row"><span>磁盘</span><i><em :class="barTone(n.diskPct)" :style="{width:progressWidth(n.diskPct)}"></em></i><b>{{ pct(n.diskPct) }}</b></div>
              <div class="kmon-node-meta">
                <span>核心 {{ num(n.cores, 0) }}</span>
                <span>负载 {{ num(n.load1, 2) }}</span>
                <span>Pod {{ num(n.pods, 0) }}<template v-if="finite(n.podsAlloc) !== null"> / {{ num(n.podsAlloc, 0) }}</template></span>
                <span v-if="n.cpuPressure > 1" class="warn">CPU 压力 {{ num(n.cpuPressure) }}%</span>
                <span v-if="n.memPressure > 1" class="warn">内存压力 {{ num(n.memPressure) }}%</span>
              </div>
            </button>
          </div>
          <div v-else class="kmon-card kmon-table-wrap">
            <table class="kmon-table">
              <thead><tr><th>节点</th><th>状态</th><th>CPU</th><th>内存</th><th>磁盘</th><th>负载 1/5/15</th><th>核心</th><th>Pod</th><th>网络收/发</th><th>证书</th></tr></thead>
              <tbody>
                <tr v-for="n in sorted" :key="n.name" class="kmon-click-row" :class="{selected:selected === n.name}" @click="select(n.name)">
                  <td class="kmon-mono">{{ n.name }}</td>
                  <td><span class="kmon-pill" :class="n.ready === false ? 'bad' : n.ready === true ? 'ok' : 'idle'">{{ n.ready === false ? 'NotReady' : n.ready === true ? 'Ready' : '未知' }}</span></td>
                  <td>{{ pct(n.cpu) }}</td><td>{{ pct(n.memory) }}</td><td>{{ pct(n.diskPct) }}</td>
                  <td>{{ num(n.load1, 2) }} / {{ num(n.load5, 2) }} / {{ num(n.load15, 2) }}</td>
                  <td>{{ num(n.cores, 0) }}</td>
                  <td>{{ num(n.pods, 0) }}{{ finite(n.podsAlloc) !== null ? ' / ' + num(n.podsAlloc, 0) : '' }}</td>
                  <td>{{ rate(n.rx) }} / {{ rate(n.tx) }}</td>
                  <td>{{ finite(n.certExpiry) === null ? '—' : (new Date(n.certExpiry * 1000).toLocaleDateString() + '（' + Math.floor((n.certExpiry - Date.now()/1000)/86400) + ' 天）') }}</td>
                </tr>
              </tbody>
            </table>
          </div>
          <div v-if="selected" class="kmon-node-detail">
            <div class="kmon-panel-head kmon-detail-head">
              <div><h3>{{ selected }}</h3><small v-if="detail?.summary">运行时间 {{ duration(detail.summary.uptime) }} · Pod {{ num(detail.summary.pods, 0) }} / {{ num(detail.summary.podsAlloc, 0) }}</small></div>
              <div class="kmon-tools">
                <span v-if="certInfo" class="kmon-pill" :class="certInfo.expired ? 'bad' : certInfo.expiring ? 'warn' : 'ok'">kubelet 证书 {{ certInfo.expired ? '已过期' : '剩余 ' + Math.floor(certInfo.days) + ' 天' }}</span>
                <el-button size="small" @click="loadDetail(selected)" :loading="detailLoading">刷新节点详情</el-button>
              </div>
            </div>
            <div v-if="detailLoading && !detail" class="kmon-skeleton"></div>
            <template v-else-if="detail">
              <div class="kmon-mini-kpis">
                <div><small>CPU 使用率</small><b>{{ pct(detail.summary?.cpu) }}</b><span>{{ num(detail.summary?.cores, 0) }} 核 · 可分配 {{ cores(detail.summary?.alloc?.cpu) }}</span></div>
                <div><small>系统负载</small><b>{{ num(detail.summary?.load1, 2) }}</b><span>{{ num(detail.summary?.load5, 2) }} / {{ num(detail.summary?.load15, 2) }}</span></div>
                <div><small>内存</small><b>{{ pct(detail.summary?.memory) }}</b><span>{{ bytes(detail.summary?.memUsed) }} / {{ bytes(detail.summary?.memTotal) }}</span></div>
                <div><small>资源 Requests</small><b>{{ cores(detail.summary?.requests?.cpu) }}</b><span>{{ bytes(detail.summary?.requests?.memory) }}</span></div>
                <div><small>资源 Limits</small><b>{{ cores(detail.summary?.limits?.cpu) }}</b><span>{{ bytes(detail.summary?.limits?.memory) }}</span></div>
                <div><small>TCP 连接</small><b>{{ num(detail.tcp, 0) }}</b><span>已建立连接 · 磁盘读 {{ rate(detail.summary?.diskRead) }}</span></div>
                <div><small>节点压力</small><b>{{ num(detail.summary?.cpuPressure) }}%</b><span>CPU · 内存 {{ num(detail.summary?.memPressure) }}% · IO {{ num(detail.summary?.ioPressure) }}%</span></div>
              </div>
              <div class="kmon-chart-grid kmon-grid-2">
                <section class="kmon-card"><header><b>CPU 与内存</b><small>历史趋势</small></header>
                  <kube-line-chart :series="cpuChart" unit="%" :height="190"/>
                  <kube-line-chart :series="memChart" unit="%" :height="190"/>
                </section>
                <section class="kmon-card"><header><b>磁盘与网络</b><small>历史趋势</small></header>
                  <kube-line-chart :series="diskChart" unit="%" :height="190"/>
                  <kube-line-chart :series="netChart" unit="B/s" :height="190"/>
                </section>
                <section class="kmon-card"><header><b>磁盘 IO</b><small>读写速率</small></header>
                  <kube-line-chart :series="diskIChart" unit="B/s" :height="190"/>
                </section>
                <section class="kmon-card"><header><b>系统负载</b><small>Load 1m</small></header>
                  <kube-line-chart :series="loadChart" unit="" :height="190"/>
                </section>
              </div>
              <div v-if="detail.errors" class="kmon-note"> </div>
              <el-alert v-if="(detail.warnings || []).length || Object.keys(detailErrors).length" type="warning" :closable="false" class="kmon-mb">
                <template #title>部分节点数据读取失败</template>
                <div v-for="w in detail.warnings" :key="w">{{ w }}</div>
                <div v-for="(msg, key) in detailErrors" :key="key">{{ key }}：{{ msg }}</div>
              </el-alert>
              <div class="kmon-grid-2">
                <section class="kmon-card">
                  <header><b>文件系统与挂载点</b><small>{{ (detail.filesystems || []).length }} 个</small></header>
                  <div class="kmon-table-wrap"><table class="kmon-table">
                    <thead><tr><th>挂载点</th><th>设备 / 类型</th><th>容量</th><th>已用</th><th>使用率</th><th>inode</th></tr></thead>
                    <tbody>
                      <tr v-for="f in detail.filesystems" :key="f.device + f.mountpoint">
                        <td class="kmon-mono">{{ f.mountpoint }}</td>
                        <td>{{ f.device }}<small class="kmon-sub"> · {{ f.fstype }}</small></td>
                        <td>{{ bytes(f.sizeBytes) }}</td><td>{{ bytes(f.usedBytes) }}</td>
                        <td><span class="kmon-inline-meter"><i><em :class="barTone(f.usedPct)" :style="{width:progressWidth(f.usedPct)}"></em></i>{{ pct(f.usedPct) }}</span></td>
                        <td>{{ pct(f.inodePct) }}</td>
                      </tr>
                      <tr v-if="!(detail.filesystems || []).length"><td colspan="6" class="kmon-empty-cell">暂无文件系统采样（请确认 node-exporter 已挂载宿主机根目录）</td></tr>
                    </tbody>
                  </table></div>
                </section>
                <section class="kmon-card">
                  <header><b>磁盘设备 IO</b><small>{{ (detail.disks || []).length }} 个设备</small></header>
                  <div class="kmon-table-wrap"><table class="kmon-table">
                    <thead><tr><th>设备</th><th>读速率</th><th>写速率</th><th>IOPS</th><th>繁忙度</th><th>平均等待</th></tr></thead>
                    <tbody>
                      <tr v-for="d in detail.disks" :key="d.device">
                        <td class="kmon-mono">{{ d.device }}</td><td>{{ rate(d.readBps) }}</td><td>{{ rate(d.writeBps) }}</td>
                        <td>{{ num(d.iops, 1) }}</td><td>{{ pct(d.utilPct) }}</td><td>{{ num(d.awaitMs, 2) }} ms</td>
                      </tr>
                      <tr v-if="!(detail.disks || []).length"><td colspan="6" class="kmon-empty-cell">暂无磁盘 IO 采样</td></tr>
                    </tbody>
                  </table></div>
                </section>
                <section class="kmon-card">
                  <header><b>网络接口</b><small>过滤常见虚拟网卡与网桥</small></header>
                  <div class="kmon-table-wrap"><table class="kmon-table">
                    <thead><tr><th>网卡</th><th>接收</th><th>发送</th><th>错误包/秒</th><th>丢包/秒</th><th>错误率</th></tr></thead>
                    <tbody>
                      <tr v-for="i in detail.interfaces" :key="i.device">
                        <td class="kmon-mono">{{ i.device }}</td><td>{{ rate(i.rxBps) }}</td><td>{{ rate(i.txBps) }}</td>
                        <td>{{ num((i.rxErrs || 0) + (i.txErrs || 0), 2) }}</td><td>{{ num((i.rxDrops || 0) + (i.txDrops || 0), 2) }}</td><td>{{ pct(i.errorPct) }}</td>
                      </tr>
                      <tr v-if="!(detail.interfaces || []).length"><td colspan="6" class="kmon-empty-cell">暂无网络接口采样</td></tr>
                    </tbody>
                  </table></div>
                </section>
                <section class="kmon-card">
                  <header><b>关联事件</b><small>Warning {{ warningEvents.length }} 条</small></header>
                  <div class="kmon-event-list">
                    <div v-for="e in warningEvents.slice(0, 8)" :key="e.metadata?.uid || e.reason + e.message" class="warn">
                      <b>{{ e.reason }}</b><small>{{ time(e.eventTime || eventTime(e)) }}</small><p>{{ e.message }}</p>
                    </div>
                    <div v-if="!warningEvents.length" class="kmon-empty-inline">{{ detailErrors.events ? '事件读取失败：' + detailErrors.events : '未发现节点异常事件' }}</div>
                  </div>
                </section>
              </div>
              <section class="kmon-card">
                <header><b>节点上的 Pod</b><small>{{ pods.length }} 个</small></header>
                <div class="kmon-table-wrap kmon-table-scroll"><table class="kmon-table">
                  <thead><tr><th>Pod</th><th>命名空间</th><th>阶段</th><th>重启</th><th>IP</th></tr></thead>
                  <tbody>
                    <tr v-for="p in pods" :key="p.metadata?.uid || p.metadata?.name">
                      <td class="kmon-mono">{{ p.metadata?.name }}</td><td>{{ p.metadata?.namespace }}</td><td>{{ p.status?.phase }}</td>
                      <td>{{ (p.status?.containerStatuses || []).reduce((a, c) => a + (c.restartCount || 0), 0) }}</td>
                      <td>{{ p.status?.podIP || '—' }}</td>
                    </tr>
                    <tr v-if="!pods.length"><td colspan="5" class="kmon-empty-cell">{{ detailErrors.pods ? 'Pod 列表读取失败：' + detailErrors.pods : '该节点暂无 Pod' }}</td></tr>
                  </tbody>
                </table></div>
              </section>
            </template>
            <div v-else-if="Object.keys(detailErrors).length" class="kmon-empty-card"><h3>节点详情读取失败</h3><p v-for="(msg, key) in detailErrors" :key="key">{{ key }}：{{ msg }}</p></div>
          </div>
        </template>
      </div>`,
    }

    const ResourceMeter = {
      props: { row:Object, kind:String, pod:Boolean, workload:Boolean },
      computed: {
        cpu(){return this.kind==='cpu'},
        usage(){return this.row[this.pod?this.kind:this.cpu?'cpuMilli':'memoryMiB']},
        request(){return this.row[this.kind+'Request']},
        limit(){return this.row[this.kind+'Limit']},
        missing(){return this.workload && this.row.activePods>(this.row[this.kind+'Samples']||0)},
        partial(){return this.pod && this.limit>0 && !(!this.row.unknownContainers && this.row.containers>0 && this.row.containers===this.row[this.kind+'Bound'])},
        bounded(){return this.limit>0 && !this.partial},
        ratio(){return this.bounded && !this.missing && this.usage!=null ? this.usage/this.limit*100 : null},
        excess(){return this.request>0 && this.usage>this.request},
        scale(){return Math.max(this.bounded?this.limit:0,this.request||0,this.usage||0)},
        values(){return [['实际用量',this.usage],['请求量',this.request],[this.partial?'部分容器上限':'上限',this.limit]]},
      },
      methods:{
        percent:U.pct,format(n){return U.fmtUnit(n,this.cpu?'m':'MiB')},
        width(n){return Math.min(100,n/this.scale*100)+'%'},
      },
      template:`<infra-tip placement="top" effect="light" :show-after="170" :hide-after="0">
        <template #content><div class="rm-tip" :class="kind">
          <strong>{{cpu?'CPU':'内存'}} · {{workload?'工作负载汇总':pod?'Pod 容器汇总':'容器'}}</strong>
          <div v-for="[label,n] in values" :key="label"><i></i>{{label}}<b>{{format(n)}}</b></div>
          <footer v-if="excess">超出请求量　{{format(usage-request)}}</footer>
          <footer v-if="workload">已采样 {{row[kind+'Samples']||0}} / {{row.activePods}} 个活跃 Pod</footer>
          <footer v-else>Pod QoS　{{ row.qos || '暂无数据' }}</footer>
          <footer v-if="partial">部分容器未返回上限，不计算占比</footer>
          <footer v-else-if="!bounded">无上限数据，有请求量时按请求量与用量较大值缩放</footer>
        </div></template>
        <div class="rm-cell" tabindex="0" data-infra-tip="" :class="[kind,{hot:ratio>=90}]">
          <div><b>{{usage==null && row.running?'未采样':format(usage)}}</b>
            <span v-if="ratio!=null">{{percent(ratio)}}</span><span v-else>{{missing?'部分缺样':partial?'部分上限':bounded?'缺样':'无上限数据'}}</span>
          </div>
          <div class="rm-track" :class="{free:!bounded,excess}">
            <i v-if="request>0" :style="{width:width(request)}"></i>
            <em v-if="usage>0 && (bounded || request>0)" :style="{width:width(excess?request:usage)}"></em>
            <span v-if="excess" :style="{left:width(request),width:width(usage-request)}"></span>
          </div>
        </div>
      </infra-tip>`,
    }

    const Workloads = {
      mixins: [mixin], components:{ResourceMeter},
      props: { cluster: Object, range: Object, report: Object },
      emits: ['navigate'],
      data: () => ({loading:true,error:'',data:null,ns:'',kind:'',state:'all',search:'',topic:'all',selectedKey:'',podSearch:'',podOrder:'state'}),
      computed: {
        selected(){return this.data?.workloads?.find(w=>this.keyOf(w)===this.selectedKey)},
        podList(){
          const q=this.podSearch.trim().toLowerCase()
          const score=p=>this.podOrder==='state'?Number(!!p.reason||p.ready===0||['Failed','Pending','Unknown'].includes(p.phase)):p[this.podOrder]??-1
          return (this.selected?.pods||[]).filter(p=>[p.pod,p.ip,p.node,p.reason,p.phase].join(' ').toLowerCase().includes(q)).sort((a,b)=>score(b)-score(a)||a.pod.localeCompare(b.pod))
        },
        signals(){
          const rows=[]
          for(const [key,group] of [['waitingTop','等待'],['abnormalPods','阶段'],['restartTop','重启']]){
            for(const p of this.data?.[key]||[])rows.push({...p,group,label:p.reason||p.phase||this.num(p.value,0)+' 次'})
          }
          return rows
        },
        spaces(){return [...new Set([...(this.data?.workloads||[]),...this.signals].map(r=>r.namespace))].sort()},
        incidents(){return this.signals.filter(r=>!this.ns||r.namespace===this.ns)},
        visible(){return this.incidents.filter(r=>this.topic==='all'||this.topic===r.group)},
        scoped(){return (this.data?.workloads||[]).filter(w=>!this.ns||w.namespace===this.ns)},
        matches(){
          const q=this.search.trim().toLowerCase()
          return this.scoped.filter(w=>(!this.kind||w.kind===this.kind)&&[w.name,w.namespace,w.kind].join(' ').toLowerCase().includes(q))
        },
        list(){return this.matches.filter(w=>this.state==='all'||this.status(w)===this.state)
          .sort((a,b)=>Number(b.abnormal)-Number(a.abnormal)||this.gap(b)-this.gap(a)||Number(a.desired===0)-Number(b.desired===0)||a.name.localeCompare(b.name))},
        cards(){
          const count=k=>this.matches.filter(w=>this.status(w)===k).length
          const deficit=this.matches.reduce((n,w)=>n+this.gap(w),0)
          return [
            ['all','工作负载',this.matches.length,'期望 '+this.matches.reduce((n,w)=>n+w.desired,0)+' 个副本','M3 3h7v7H3zM14 3h7v7h-7zM3 14h7v7H3zM14 14h7v7h-7z'],
            ['ready','就绪',count('ready'),'副本达标','M4 12l5 5L20 6'],
            ['warn','需关注',count('warn'),'缺少 '+deficit+' 个就绪副本','M12 3 2 21h20zM12 10v4m0 3v.4'],
            ['idle','零副本',count('idle'),'期望为 0','M8 5v14M16 5v14']
          ]
        },
      },
      mounted(){this.load()},
      watch:{
        report(){this.load()},
        ns(){this.topic='all';this.state='all';this.kind='';this.search=''},
      },
      methods:{
        load(){const data=this.readMetrics('workloads');if(data)this.data=data},
        keyOf(w){return [w.kind,w.namespace,w.name].join('/')},
        openPods(w){this.podSearch='';this.podOrder='state';this.selectedKey=this.keyOf(w)},
        status(w){return w.abnormal?'warn':w.state},
        gap(w){return Math.max(0,w.desired-w.ready)},
      },
      template:`<div class="kmon-panel wl-view">
        <el-alert v-if="error" type="error" :closable="false" :title="'工作负载查询失败：'+error"/>
        <el-alert v-if="data?.warnings?.length" type="warning" :closable="false" :title="data.warnings.join('；')"/>
        <div class="cm-summary">
          <button v-for="[key,title,n,desc,path] in cards" :key="key" :class="key" :aria-pressed="state===key" @click="state=state===key?'all':key">
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linejoin="round" stroke-linecap="round"><path :d="path"/></svg>
            <span>{{title}}<b>{{data?n:'—'}}</b></span><small>{{desc}}</small>
          </button>
        </div>
        <div class="wl-body" :class="{quiet:!incidents.length}">
          <section class="kmon-card wl-main">
            <header><b>工作负载状态</b><small>{{list.length}} 项 · 异常优先</small>
              <el-select v-model="ns" filterable clearable placeholder="全部命名空间" style="width:175px"><el-option v-for="n in spaces" :key="n" :value="n" :label="n"/></el-select>
              <el-input v-model="search" clearable placeholder="搜索命名空间或名称" style="width:202px"/>
              <el-button style="margin-left:0" @click="refreshMonitor" :loading="loading">刷新</el-button>
            </header>
            <div class="wl-kinds"><button v-for="k in ['','Deployment','StatefulSet','DaemonSet']" :key="k" :aria-pressed="kind===k" @click="kind=k">{{k||'全部类型'}}　{{scoped.filter(w=>!k||w.kind===k).length}}</button></div>
            <div class="wl-grid" :key="[ns,search,kind,state].join('/')">
              <article v-for="w in list" :key="w.kind+'/'+w.namespace+'/'+w.name" class="kmon-workload-item" :class="status(w)" tabindex="0" role="button" :aria-label="w.name+' 查看 Pod 明细'" @click="openPods(w)" @keydown.enter.prevent="openPods(w)" @keydown.space.prevent="openPods(w)">
                <div class="wl-title"><i :class="w.kind">{{w.kind[0]}}</i><div><b :data-infra-value="w.name">{{w.name}}</b><small>{{w.namespace}} · {{w.kind}}</small></div>
                  <span class="kmon-pill" :class="w.abnormal?'warn':w.desired?'ok':'idle'">{{gap(w)?'缺 '+gap(w)+' 个':w.paused?'已暂停':w.misscheduled?'错调度':w.desired?'就绪':'零副本'}}</span>
                </div>
                <div class="wl-progress"><span>就绪 / 期望</span><i><em :style="{width:(w.desired?Math.min(100,100*w.ready/w.desired):0)+'%'}"></em></i><b>{{w.ready}} / {{w.desired}}</b></div>
                <div class="wl-resources" v-if="w.activePods">
                  <div v-for="k in ['cpu','memory']" :key="k"><small>{{k==='cpu'?'CPU':'内存'}}</small><resource-meter :row="w" :kind="k" pod workload/></div>
                </div>
                <small class="wl-no-data" v-else>{{w.desired?'暂无关联的活跃 Pod 样本':'暂无活跃 Pod'}}</small>
                <div class="wl-meta"><span v-if="(w.current??w.replicas)!=null">当前 {{w.current??w.replicas}}</span><span v-if="w.available!=null">可用 {{w.available}}</span><span v-if="w.updated!=null">已更新 {{w.updated}}</span><b v-if="w.paused">暂停发布</b><b v-if="w.misscheduled">错调度 {{w.misscheduled}}</b><strong>Pod 明细 {{w.pods?.length||0}} ›</strong></div>
              </article>
              <div v-if="!list.length" class="kmon-empty-inline">{{loading?'正在加载…':data?.workloads?.length?'没有匹配的工作负载':'暂无工作负载样本'}}</div>
            </div>
          </section>
          <aside v-if="incidents.length" class="kmon-card wl-side">
            <header><b>Pod 动态</b><small>{{ns||'全部命名空间'}} · 重启统计近 1 小时</small></header>
            <div class="wl-kinds"><button v-for="t in ['all','等待','阶段','重启']" :key="t" :aria-pressed="topic===t" @click="topic=t">{{t==='all'?'全部':t}} {{incidents.filter(r=>t==='all'||r.group===t).length}}</button></div>
            <div class="wl-log" :key="ns+topic">
              <div v-for="r in visible" :key="[r.group,r.namespace,r.pod,r.label].join('/')"><b>{{r.pod}}</b><small>{{r.namespace}}</small><span class="kmon-pill warn">{{r.group}} · {{r.label}}</span></div>
              <div v-if="!visible.length" class="kmon-empty-inline">{{loading?'正在加载…':error||data?.warnings?.length?'采样不完整':topic==='all'?'暂无异常阶段、等待或重启记录':'暂无匹配记录'}}</div>
            </div>
          </aside>
          <div v-else class="wl-quiet">Pod 动态　·　{{ns||'全部命名空间'}}　{{loading?'加载中…':error||data?.warnings?.length?'采样不完整':'暂无异常阶段或等待记录，近 1 小时无重启记录'}}</div>
        </div>
        <el-drawer :model-value="!!selectedKey" append-to-body size="min(1160px,96vw)" title="Pod 明细" @close="selectedKey=''">
          <div class="wl-detail" v-if="selected">
            <header><b>{{selected.name}}</b><span>{{selected.namespace}} / {{selected.kind}}</span><span>就绪 {{selected.ready}} / {{selected.desired}}</span></header>
            <div class="wl-tools"><b>关联 Pod · {{podList.length}} / {{selected.pods?.length||0}}</b>
              <el-input style="width:265px" v-model="podSearch" placeholder="搜索 Pod、节点、IP 或原因" clearable/>
              <el-select style="width:140px" v-model="podOrder">
                <el-option label="异常优先" value="state"/><el-option label="CPU ↓" value="cpu"/><el-option label="内存 ↓" value="memory"/><el-option label="重启 ↓" value="restarts"/>
              </el-select>
            </div>
            <div class="kmon-table-wrap">
              <table class="kmon-table">
                <thead><tr><th>Pod / IP</th><th>状态</th><th>所在节点</th><th>CPU</th><th>内存</th><th>重启 / 1h</th></tr></thead>
                <tbody><tr v-for="p in podList" :key="p.pod">
                  <td><b>{{p.pod}}</b><small>{{p.ip||'—'}}</small></td>
                  <td><span class="kmon-pill" :class="p.ready===1?'ok':p.phase==='Succeeded'?'idle':'warn'">{{p.reason||(p.phase==='Running'&&p.ready===0?'未就绪':p.phase)}}</span><small v-if="p.lastExit">上次退出 {{p.lastExit}}</small></td>
                  <td>{{p.node||'待调度'}}</td>
                  <td v-for="k in ['cpu','memory']" :key="k"><resource-meter :row="p" :kind="k" pod/></td>
                  <td>{{p.restarts==null?'—':num(p.restarts,0)+' 次'}}</td>
                </tr></tbody>
              </table>
              <div v-if="!podList.length" class="kmon-empty-inline">{{podSearch?'没有匹配的 Pod':selected.desired?'未返回关联 Pod，请检查 Pod 和 ReplicaSet 归属指标':'当前没有关联 Pod'}}</div>
            </div>
            <small>卡片汇总活跃 Pod 的容器用量、请求量与上限。悬停查看数值，已结束的 Pod 不计入汇总。</small>
          </div>
          <div v-else class="kmon-empty-inline">当前快照中已找不到该工作负载</div>
        </el-drawer>
      </div>`,
    }

    const Containers = {
      mixins: [mixin], components: {...charts,ResourceMeter},
      props: { cluster: Object, range: Object, report: Object, namespace:String, spaces:Array },
      emits: ['navigate','change-namespace'],
      data: () => ({ loading: true, error: '', data: null, search: '', filter: '', sortKey: 'priority', rankKey: 'cpuMilli', page:1, detail:null, serial: 0 }),
      computed: {
        targetIssue() {
          const bad = (this.report?.targets || []).filter(t => t.job === 'cadvisor' && !t.ok)
          if (bad.length) return bad[0].error || bad.length + ' 个 cAdvisor 目标抓取失败'
          return ''
        },
        names() { return [...new Set([...(this.spaces || []), ...(this.data?.containers || []).map(c=>c.namespace)])].filter(Boolean).sort() },
        rows() { return (this.data?.containers || []).filter(c=>!this.namespace || c.namespace===this.namespace) },
        missingMemory() { return this.rows.filter(c=>c.running && c.memoryMiB==null).length },
        pageRows() { return this.containers.slice((this.page-1)*50,this.page*50) },
        historyCount() { return this.rows.filter(this.historical).length },
        issues() {
          const groups = new Map()
          for (const row of this.rows) {
            for (const [field, label] of [['waitingReason','当前等待'], ['currentExit','当前终止'], ['lastTerminatedReason','近 1 小时']]) {
              const reason = row[field]
              if (!reason || reason === 'Completed' || field==='lastTerminatedReason' && (!row.recentExit || row.currentExit || row.waitingReason)) continue
              const id = field + ':' + reason
              if (!groups.has(id)) groups.set(id, {id, label, reason, count:0, waiting:field !== 'lastTerminatedReason'})
              groups.get(id).count++
            }
          }
          return [...groups.values()].sort((a,b) => b.waiting-a.waiting || b.count-a.count)
        },
        cards() {
          const top = key => this.rows.reduce((best,c) => (c[key] ?? -1) > (best?.[key] ?? -1) ? c : best, null)
          const cpu = top('cpuMilli'), mem = top('memoryMiB')
          return [
            ['采样容器',this.data ? this.rows.filter(c=>c.cpuMilli!=null).length : '—',(this.namespace || '全集群')+' · CPU 采样','all','M12 2 3 7v10l9 5 9-5V7zM3 7l9 5 9-5M12 12v10'],
            ['异常容器',this.data ? this.rows.filter(this.priority).length : '—','当前异常或近 1h 异常退出','issues','M10 4 2 18q-1 2 2 2h16q3 0 2-2L14 4q-2-3-4 0M12 9v4m0 3v.2'],
            ['最高 CPU',cpu ? this.fmtUnit(cpu.cpuMilli,'m') : '—',cpu?.container || '暂无采样','cpu','M5 5h14v14H5zM9 9h6v6H9zM9 2v3m6-3v3M9 19v3m6-3v3M2 9h3m-3 6h3m14-6h3m-3 6h3'],
            ['最高内存',this.mem(mem?.memoryMiB),mem?.container || '暂无采样','memory','M2 6h20v11H2zM6 10v3m4-3v3m4-3v3m4-3v3M6 17v2m4-2v2m4-2v2m4-2v2'],
          ]
        },
        containers() {
          const kw = this.search.trim().toLowerCase()
          const field = {memory:'memoryMiB',restarts:'restarts1h'}[this.sortKey] || 'cpuMilli'
          return this.rows.filter(c => {
            if (this.filter === 'missing') {
              if (!c.running || c.memoryMiB!=null) return false
            } else if (this.filter === 'history') {
              if (!this.historical(c)) return false
            } else if (this.filter === 'issues') {
              if (!this.priority(c)) return false
            } else if (this.filter.includes(':')) {
              const [field,reason]=this.filter.split(':')
              if (c[field]!==reason || field==='lastTerminatedReason' && this.priority(c)!==1) return false
            } else if (!kw && !c.running && this.historical(c) && !this.priority(c) && c.cpuMilli==null && c.memoryMiB==null && !c.restarts1h) return false
            return [c.namespace,c.pod,c.container,c.waitingReason,c.currentExit,c.lastTerminatedReason].join(' ').toLowerCase().includes(kw)
          }).sort((a,b) => (this.sortKey === 'priority' && this.priority(b)-this.priority(a)) ||
            (b[field] ?? -1)-(a[field] ?? -1) || a.pod.localeCompare(b.pod))
        },
        ranking() {
          const k=this.rankKey
          return (this.data?.pods || []).filter(p => (!this.namespace || p.namespace===this.namespace) && p[k]!=null).sort((a,b)=>b[k]-a[k]).slice(0,20)
        },
      },
      mounted() { this.load() },
      beforeUnmount() { this.serial++ },
      watch: {
        namespace() { this.serial++; this.detail=null; this.search=''; this.filter=''; this.resetList(); if(this.$refs.ranks)this.$refs.ranks.scrollTop=0 },
        'containers.length'(n) { this.page=Math.min(this.page,Math.max(1,Math.ceil(n/50))) },
        page() { if(this.$refs.list)this.$refs.list.scrollTop=0 },
        search: 'resetList',
        filter: 'resetList',
        sortKey: 'resetList',
        rankKey() { if (this.$refs.ranks) this.$refs.ranks.scrollTop = 0 },
        range: { handler() { this.load() }, deep: true },
        report() { this.load() },
      },
      methods: {
        resetList() { this.page=1; if (this.$refs.list) this.$refs.list.scrollTop = 0 },
        historical(c) { return !!c.lastTerminatedReason && c.lastTerminatedReason!=='Completed' && !c.recentExit },
        priority(c) { return c.waitingReason || c.currentExit ? 2 : c.recentExit && c.lastTerminatedReason && c.lastTerminatedReason!=='Completed' ? 1 : 0 },
        advice(reason) {
          if (reason==='OOMKilled') return '检查退出前的内存曲线、容器内存上限和节点内存压力。'
          if (/ImagePull|ErrImage/.test(reason)) return '查看拉取事件，核对镜像标签、仓库凭据和节点网络。'
          if (reason==='CrashLoopBackOff') return '容器反复退出。先查看上次日志和退出码，再检查启动命令及探针。'
          if (reason==='Error') return 'Error 仅表示异常退出。请结合退出码、日志和同一时间的事件定位原因。'
          return '对照 Pod 事件、退出时间和资源曲线检查容器状态。'
        },
        async diagnose(c) {
          const id=++this.serial, params={ns:c.namespace,name:c.pod}
          this.detail={c,loading:true,events:[],plots:{},logs:'',errors:[]}
          const d=this.detail
          try {
            const pod=await call(this.cluster,'/pods',params)
            if(id!==this.serial)return
            if(c.uid && c.uid!==pod.metadata?.uid)throw Error('同名 Pod 已重建，已停止读取新实例的日志和事件。')
            const st=pod.status?.containerStatuses?.find(x=>x.name===c.container)
            if(!st || !pod.metadata?.uid)throw Error('当前 Pod 中没有找到该容器，可能已经重建。')
            d.current=st.state?.terminated
            d.exit=d.current || st.lastState?.terminated
            d.reason=st.state?.waiting?.reason || d.exit?.reason || c.waitingReason || c.lastTerminatedReason
            d.state=st.state?.running ? (st.ready?'运行中 · 已就绪':'运行中 · 未就绪') : d.current?'已终止':st.state?.waiting?.reason||'等待中'
            d.restarts=st.restartCount
            d.message=st.state?.waiting?.message || d.exit?.message
            const started=Date.parse(d.exit?.startedAt),ended=Date.parse(d.exit?.finishedAt)
            if(ended>=started)d.runtime=Math.round((ended-started)/1000)
            const incident=Number.isFinite(ended)&&ended<=Date.now()?Math.floor(ended/1000):undefined
            d.loading=false
            d.busy=true
            const tasks=[
              call(this.cluster,'/events',{ns:c.namespace,podUID:pod.metadata.uid}).then(r=>{
                d.events=(r.items||[]).filter(e=>e.involvedObject?.uid===pod.metadata.uid&&(!e.involvedObject.fieldPath||e.involvedObject.fieldPath==='spec.containers{'+c.container+'}')).map(e=>({...e,stamp:e.series?.lastObservedTime||e.lastTimestamp||e.eventTime||e.metadata?.creationTimestamp})).sort((a,b)=>Date.parse(b.stamp)-Date.parse(a.stamp)).slice(0,20)
              }).catch(e=>d.errors.push('事件 · '+e.message)),
              call(this.cluster,'/vmhistory',{...params,scope:'pod',minutes:60,incident}).then(r=>{
                for(const k of ['cpu','memory']){
                  const values=r[k]?.find(x=>x.metric.container===c.container)?.values?.filter(x=>!pod.metadata.creationTimestamp||x[0]*1000>=Date.parse(pod.metadata.creationTimestamp))
                  if(values?.length)d.plots[k]=[{name:c.container,values}]
                }
              }).catch(e=>d.errors.push('趋势 · '+e.message))
            ]
            if(d.current||st.restartCount>0||d.exit)tasks.push(call(this.cluster,'/logs',{...params,container:c.container,previous:!d.current}).then(text=>d.logs=text).catch(e=>d.errors.push('日志 · '+e.message)))
            await Promise.all(tasks)
            d.busy=false
          } catch(e){d.loading=false;d.errors.push(e.message)}
        },
        mem(n) { return U.fmtUnit(n,'MiB') },
        focus(key) {
          this.resetList()
          this.search=''
          this.filter = ['all','cpu','memory'].includes(key) || this.filter === key ? '' : key
          this.sortKey = ['cpu','memory'].includes(key) ? key : 'priority'
        },
        load() {
          const data = this.readMetrics('containers')
          if (!data) return
          this.data = data
          if (this.filter.includes(':') && !this.issues.some(g=>g.id===this.filter)) this.filter = 'issues'
        },
      },
      template: `<div class="kmon-panel cm-view">
        <el-alert v-if="error" type="error" :closable="false" :title="'容器指标查询失败：' + error" class="kmon-mb"/>
        <el-alert v-if="targetIssue" type="warning" :closable="false" class="kmon-mb" title="cAdvisor 采集目标异常，容器指标可能缺失">
          <div class="kmon-warn-line">{{ targetIssue }}</div>
          <el-button size="small" @click="$emit('navigate','targets')">查看采集目标诊断</el-button>
        </el-alert>
        <el-alert v-if="(data?.warnings || []).length" type="warning" :closable="false" class="kmon-mb">
          <template #title>部分指标不可用</template><div v-for="w in data.warnings" :key="w">{{ w }}</div>
        </el-alert>
        <div class="cm-summary">
          <button v-for="[name,value,caption,key,path] in cards" :key="key" :class="key" @click="focus(key)">
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-linecap="round" stroke-linejoin="round" stroke-width="1.7"><path :d="path"/></svg>
            <span>{{ name }}<b>{{ value }}</b></span><small>{{ caption }}</small>
          </button>
        </div>
        <div class="cm-layout">
          <section class="kmon-card cm-list">
            <div class="cm-tools">
              <b>容器明细 <small>{{ containers.length }}</small></b>
              <el-select style="width:190px" aria-label="容器监控命名空间" filterable clearable placeholder="全部命名空间" :model-value="namespace" @change="$emit('change-namespace',$event)">
                <el-option v-for="ns in names" :key="ns" :value="ns" :label="ns"/>
              </el-select>
              <el-input v-model="search" clearable placeholder="搜索容器、Pod 或异常原因"/>
              <button v-if="missingMemory" class="cm-history" :aria-pressed="filter==='missing'" @click="focus('missing')">内存缺样 {{ missingMemory }}</button>
              <button v-if="historyCount" class="cm-history" :aria-pressed="filter==='history'" @click="focus('history')">历史退出 {{ historyCount }}</button>
              <button v-if="filter && !['history','missing'].includes(filter)" class="cm-reset" @click="focus('all')">{{ filter.split(':')[1] || '仅异常' }} ×</button>
              <button v-else class="cm-reset" @click="focus('issues')">仅异常</button>
              <el-select v-model="sortKey" style="width:115px">
                <el-option label="异常优先" value="priority"/><el-option label="CPU ↓" value="cpu"/><el-option label="内存 ↓" value="memory"/><el-option label="重启 ↓" value="restarts"/>
              </el-select>
            </div>
            <div ref="list" class="kmon-table-wrap">
              <table class="kmon-table">
                <thead><tr><th>容器 / Pod</th><th>状态记录</th><th>CPU</th><th>内存</th><th>重启 / 1h</th></tr></thead>
                <tbody>
                  <tr v-for="c in pageRows" tabindex="0" data-infra-tip="查看容器诊断" @click="diagnose(c)" @keydown.enter="diagnose(c)" :key="c.namespace + '/' + c.pod + '/' + c.container">
                    <td><b>{{ c.container }}</b><small class="kmon-sub">{{ c.namespace }} / {{ c.pod }}</small></td>
                    <td>
                      <span v-if="c.waitingReason" class="kmon-pill bad">{{ c.waitingReason }}</span>
                      <span v-else-if="c.currentExit" class="kmon-pill bad">已终止 · {{ c.currentExit }}</span>
                      <small v-else-if="priority(c)===1" class="cm-prev">近 1h · {{ c.lastTerminatedReason }}</small>
                      <span v-else-if="filter!=='history'" class="kmon-muted">未见当前异常</span>
                      <small v-if="filter==='history' || (search && historical(c))" class="kmon-sub">历史 · {{ c.lastTerminatedReason }} · {{ c.exitTime ? time(c.exitTime) : '时间未知' }}</small>
                    </td>
                    <td v-for="kind in ['cpu','memory']" :key="kind"><resource-meter :row="c" :kind="kind"/></td>
                    <td><b v-if="c.restarts1h != null" :class="{'cm-prev': c.restarts1h > 0}">{{ num(c.restarts1h,0) }} 次</b><span v-else class="kmon-muted">—</span></td>
                  </tr>
                  <tr v-if="!containers.length"><td colspan="5" class="kmon-empty-cell">{{ loading ? '正在读取容器指标…' : rows.length ? '没有匹配的容器' : '暂无采样，请检查采集目标' }} <button v-if="search || filter" class="cm-reset" @click="focus('all')">清空筛选</button></td></tr>
                </tbody>
              </table>
            </div>
            <footer><span><span class="rm-key"><i></i>用量<i></i>超出请求量<i></i>剩余请求量<i></i>上限　·　悬停查看数值与 QoS</span></span><el-pagination v-if="containers.length>50" v-model:current-page="page" :page-size="50" :total="containers.length" layout="prev, pager, next" :pager-count="5" size="small"/></footer>
          </section>
          <aside class="cm-side">
            <section class="kmon-card">
              <header><b>异常原因</b><small>点击筛选容器</small></header>
              <div class="cm-scroll">
                <button v-for="g in issues" :key="g.id" class="cm-issue" :class="{waiting:g.waiting,chosen:filter===g.id}" @click="focus(g.id)">
                  <span>{{ g.reason }}</span><small>{{ g.label }}</small><b>{{ g.count }}</b> ›
                </button>
                <div v-if="!issues.length" class="kmon-empty-inline">{{ rows.length ? '未发现当前或近期异常' : '暂无状态记录' }}</div>
              </div>
            </section>
            <section class="kmon-card">
              <header><b>Pod 排行 <small>Top {{ ranking.length }}</small></b>
                <div class="cm-tabs"><button v-for="k in ['cpuMilli','memoryMiB']" :key="k" :aria-pressed="rankKey===k" @click="rankKey=k">{{ k==='cpuMilli'?'CPU':'内存' }}</button></div>
              </header>
              <div ref="ranks" class="cm-scroll">
                <div v-for="(p,i) in ranking" :key="p.namespace+'/'+p.pod" class="cm-rank">
                  <small>{{ i+1 }}</small><span :data-infra-value="p.pod">{{ p.pod }}</span><b>{{ rankKey==='cpuMilli'?fmtUnit(p.cpuMilli,'m'):mem(p.memoryMiB) }}</b>
                  <small>{{ p.namespace }}</small><i><em :style="{width:p[rankKey]/(ranking[0][rankKey]||1)*100+'%',background:rankKey==='cpuMilli'?'var(--brand)':'var(--ok)'}"></em></i>
                </div>
                <div v-if="!ranking.length" class="kmon-empty-inline">暂无 Pod 采样</div>
              </div>
            </section>
          </aside>
        </div>
        <el-drawer :model-value="!!detail" size="min(720px,95vw)" append-to-body title="容器诊断" @close="serial++;detail=null">
          <div class="cm-detail" v-if="detail">
            <b>{{ detail.c.container }} · {{ detail.state || '正在核对状态' }}</b>
            <small>{{ detail.c.namespace }} / {{ detail.c.pod }}</small>
            <el-alert v-for="msg in detail.errors" :key="msg" :title="msg" type="warning" :closable="false"/>
            <template v-if="detail.state">
              <section>
                <b>{{ detail.current?'本次终止':'上次终止' }} · {{ detail.exit?.reason || '无记录' }}</b>
                <p>退出码 {{ detail.exit?.exitCode ?? '—' }}　累计重启 {{ detail.restarts ?? '—' }} 次　退出前运行 {{ detail.runtime!=null ? detail.runtime+' 秒' : '—' }}</p>
                <p v-if="detail.exit">{{ time(detail.exit.startedAt) }} → {{ time(detail.exit.finishedAt) }}</p>
                <p v-if="detail.message">{{ detail.message }}</p>
                <div class="kmon-note">{{ advice(detail.reason) }}</div>
              </section>
              <b>资源趋势 · {{ detail.exit?.finishedAt?'退出前后':'最近' }} 1 小时</b>
              <div v-if="!Object.keys(detail.plots).length">{{ detail.busy?'读取中…':'暂无对应时段采样' }}</div>
              <div v-for="(series,k) in detail.plots" :key="k"><b>{{ k==='cpu'?'CPU':'内存' }}</b><kube-line-chart :series="series" :unit="k==='cpu'?'m':'MiB'" :height="145"/></div>
              <b>关联事件 · {{ detail.events.length }}</b>
              <div v-if="!detail.events.length">{{ detail.busy?'读取中…':'暂无保留事件' }}</div>
              <section v-for="e in detail.events" :key="e.metadata.uid">
                <small>{{ time(e.stamp) }} · {{ e.involvedObject.fieldPath?'容器':'Pod' }} · {{ e.reason }}</small>
                <div>{{ e.message }}</div>
              </section>
              <b>{{ detail.current?'本次':'上次' }}容器日志 · 最多 300 行</b>
              <pre>{{ detail.logs || (detail.busy?'读取中…':'暂无可用日志') }}</pre>
            </template>
          </div>
        </el-drawer>
      </div>`,
    }

    const Disk = {
      mixins: [mixin],
      components: charts,
      props: { cluster: Object, range: Object, report: Object },
      emits: ['navigate', 'open-node'],
      data: () => ({ loading: true, error: '', data: null, search: '', node: '', sortKey: 'used', historyNode: '', series: null, serial: 0 }),
      computed: {
        summary() { return this.data?.summary || {} },
        nodes() { return [...new Set((this.data?.filesystems || []).map(f => f.node))].sort() },
        filtered() {
          const kw = this.search.trim().toLowerCase()
          return [...(this.data?.filesystems || [])].filter(f => {
            if (this.node && f.node !== this.node) return false
            return !kw || [f.node, f.device, f.mountpoint, f.fstype].join(' ').toLowerCase().includes(kw)
          }).sort((a, b) => {
            if (this.sortKey === 'node') return String(a.node).localeCompare(String(b.node))
            if (this.sortKey === 'size') return (Number(b.sizeBytes) || 0) - (Number(a.sizeBytes) || 0)
            if (this.sortKey === 'inode') return (Number(b.inodePct) || 0) - (Number(a.inodePct) || 0)
            return (Number(b.usedPct) || 0) - (Number(a.usedPct) || 0)
          })
        },
        disks() {
          const kw = this.search.trim().toLowerCase()
          return (this.data?.disks || []).filter(d => (!this.node || d.node === this.node) && (!kw || [d.node, d.device].join(' ').toLowerCase().includes(kw)))
        },
        historyChart() {
          if (!this.series?.series) return []
          return [
            ...chartSeries(this.series.series.disk, () => '根分区使用率'),
            ...chartSeries(this.series.series.diskRead, () => '读取'),
            ...chartSeries(this.series.series.diskWrite, () => '写入'),
          ]
        },
        diskChart() { return chartSeries(this.series?.series?.disk, () => '根分区使用率') },
        ioChart() { return [...chartSeries(this.series?.series?.diskRead, () => '读取'), ...chartSeries(this.series?.series?.diskWrite, () => '写入')] },
      },
      mounted() { this.load() },
      beforeUnmount() { this.serial++ },
      watch: {
        range: { handler() { this.load(); if (this.historyNode) this.loadHistory(this.historyNode) }, deep: true },
        report() { this.load() },
      },
      methods: {
        load() {
          const data = this.readMetrics('disk')
          if (!data) return
          this.data = data
          if (!this.historyNode && this.nodes.length) { this.historyNode = this.nodes[0]; this.loadHistory(this.historyNode) }
        },
        async loadHistory(node) {
          if (!node) return
          this.historyNode = node
          try {
            const data = await call(this.cluster, '/monitor/series', { view: 'node', node, ...rangeQuery(this.range) })
            this.series = data
          } catch (e) { this.series = null }
        },
      },
      template: `<div class="kmon-panel">
        <div class="kmon-panel-head">
          <div><h2>磁盘与存储</h2><small>宿主机文件系统、磁盘 IO 与 inode 使用情况</small></div>
          <div class="kmon-tools">
            <el-input v-model="search" clearable placeholder="搜索挂载点、设备或节点" style="width:190px"/>
            <el-select v-model="node" clearable placeholder="全部节点" style="width:150px">
              <el-option v-for="n in nodes" :key="n" :label="n" :value="n"/>
            </el-select>
            <el-select v-model="sortKey" style="width:120px" size="small">
              <el-option label="使用率 ↓" value="used"/><el-option label="inode ↓" value="inode"/>
              <el-option label="容量 ↓" value="size"/><el-option label="节点" value="node"/>
            </el-select>
            <el-button @click="refreshMonitor" :loading="loading">刷新</el-button>
          </div>
        </div>
        <el-alert v-if="error" type="error" :closable="false" :title="'磁盘指标查询失败：' + error" class="kmon-mb"/>
        <el-alert v-if="(data?.warnings || []).length" type="warning" :closable="false" class="kmon-mb">
          <template #title>部分磁盘指标缺失</template><div v-for="w in data.warnings" :key="w">{{ w }}</div>
        </el-alert>
        <div class="kmon-mini-kpis">
          <div><small>文件系统总容量</small><b>{{ bytes(summary.totalBytes) }}</b><span>{{ (data?.filesystems || []).length }} 个挂载点</span></div>
          <div><small>已使用</small><b>{{ bytes(summary.usedBytes) }}</b><span>剩余 {{ bytes(summary.availableBytes) }}</span></div>
          <div><small>总体使用率</small><b :class="barTone(summary.usagePct)">{{ pct(summary.usagePct) }}</b><span>已过滤临时文件系统与重复挂载</span></div>
          <div><small>磁盘设备</small><b>{{ (data?.disks || []).length }}</b><span>物理盘与 NVMe</span></div>
        </div>
        <div v-if="loading && !data" class="kmon-skeleton-grid"><div v-for="i in 4" :key="i" class="kmon-skeleton"></div></div>
        <template v-else>
          <section class="kmon-card kmon-mb">
            <header><b>文件系统使用率</b><small>{{ filtered.length }} 项</small></header>
            <div class="kmon-table-wrap kmon-table-tall">
              <table class="kmon-table">
                <thead><tr><th>节点</th><th>挂载点</th><th>设备 / 类型</th><th>总容量</th><th>已使用</th><th>可用</th><th>使用率</th><th>inode</th><th></th></tr></thead>
                <tbody>
                  <tr v-for="f in filtered" :key="f.node + f.device + f.mountpoint">
                    <td class="kmon-mono">{{ f.node }}</td>
                    <td><b>{{ f.mountpoint }}</b></td>
                    <td>{{ f.device }}<small class="kmon-sub"> · {{ f.fstype }}</small></td>
                    <td>{{ bytes(f.sizeBytes) }}</td><td>{{ bytes(f.usedBytes) }}</td><td>{{ bytes(f.availableBytes) }}</td>
                    <td><span class="kmon-inline-meter"><i><em :class="barTone(f.usedPct)" :style="{width:progressWidth(f.usedPct)}"></em></i>{{ pct(f.usedPct) }}</span></td>
                    <td>{{ f.inodePct === undefined || f.inodePct === null ? '—' : pct(f.inodePct) }}</td>
                    <td><el-button link type="primary" @click="$emit('open-node', f.node)">节点详情 →</el-button></td>
                  </tr>
                  <tr v-if="!filtered.length"><td colspan="9" class="kmon-empty-cell">{{ (data?.filesystems || []).length ? '没有匹配的筛选条件' : '暂无文件系统采样，请确认 node-exporter 已挂载宿主机根目录' }}</td></tr>
                </tbody>
              </table>
            </div>
          </section>
          <div class="kmon-grid-2">
            <section class="kmon-card">
              <header><b>磁盘 IO</b><small>读写速率、IOPS、繁忙度与等待</small></header>
              <div class="kmon-table-wrap kmon-table-tall">
                <table class="kmon-table">
                  <thead><tr><th>节点 / 设备</th><th>读</th><th>写</th><th>IOPS</th><th>繁忙度</th><th>平均等待</th></tr></thead>
                  <tbody>
                    <tr v-for="d in disks" :key="d.node + d.device">
                      <td><b>{{ d.device }}</b><small class="kmon-sub">{{ d.node }}</small></td>
                      <td>{{ rate(d.readBps) }}</td><td>{{ rate(d.writeBps) }}</td>
                      <td>{{ num(d.iops, 1) }}</td><td>{{ pct(d.utilPct) }}</td><td>{{ fmtUnit(d.awaitMs,'ms') }}</td>
                    </tr>
                    <tr v-if="!disks.length"><td colspan="6" class="kmon-empty-cell">暂无磁盘 IO 采样</td></tr>
                  </tbody>
                </table>
              </div>
            </section>
            <section class="kmon-card">
              <header>
                <b>节点磁盘历史</b>
                <el-select :model-value="historyNode" @change="loadHistory" size="small" style="width:160px" placeholder="选择节点">
                  <el-option v-for="n in nodes" :key="n" :label="n" :value="n"/>
                </el-select>
              </header>
              <kube-line-chart :series="diskChart" unit="%" :height="170"/>
              <kube-line-chart :series="ioChart" unit="B/s" :height="170"/>
            </section>
          </div>
        </template>
      </div>`,
    }

    const Pvc = {
      mixins: [mixin],
      components: charts,
      props: { cluster: Object, range: Object, report: Object },
      emits: ['navigate'],
      data: () => ({ loading: true, error: '', data: null, namespace: '', search: '', onlyMissing: false, sortKey: 'usage', selected: null, series: null, seriesLoading: false, serial: 0, seriesSerial: 0 }),
      computed: {
        summary() { return this.data?.summary || {} },
        list() {
          const kw = this.search.trim().toLowerCase()
          const pctOf = r => this.finite(r.usedPct)
          return [...(this.data?.pvcs || [])].filter(r => {
            if (this.namespace && r.namespace !== this.namespace) return false
            if (this.onlyMissing && r.statsAvailable) return false
            return !kw || [r.namespace, r.name, r.storageClass, r.phase, ...(r.nodes || [])].join(' ').toLowerCase().includes(kw)
          }).sort((a, b) => {
            const pa = pctOf(a), pb = pctOf(b)
            if (this.sortKey === 'name') return String(a.name).localeCompare(String(b.name))
            if (this.sortKey === 'capacity') return (Number(b.capacityBytes) || 0) - (Number(a.capacityBytes) || 0)
            if (pa === null && pb === null) return String(a.namespace).localeCompare(String(b.namespace))
            if (pa === null) return 1
            if (pb === null) return -1
            return pb - pa
          })
        },
        selectedRow() { return (this.data?.pvcs || []).find(r => r.namespace === this.selected?.namespace && r.name === this.selected?.name) || this.selected },
        usageChart() { return chartSeries(this.series?.series?.usage, () => '使用率') },
        usedChart() { return [...chartSeries(this.series?.series?.used, () => '已用'), ...chartSeries(this.series?.series?.capacity, () => '容量')] },
        inodeChart() { return chartSeries(this.series?.series?.inode, () => 'inode 使用率') },
      },
      mounted() { this.load() },
      beforeUnmount() { this.serial++; this.seriesSerial++ },
      watch: {
        range: { handler() { this.load(); if (this.selected) this.selectPvc(this.selectedRow) }, deep: true },
        report() { this.load() },
      },
      methods: {
        load() {
          const data = this.readMetrics('pvc')
          if (!data) return
          this.data = data
        },
        async selectPvc(row) {
          if (!row) return
          this.selected = row
          if (!row.statsAvailable) { this.series = null; return }
          const n = ++this.seriesSerial
          this.seriesLoading = true
          try {
            const data = await call(this.cluster, '/monitor/series', { view: 'pvc', namespace: row.namespace, persistentvolumeclaim: row.name, ...rangeQuery(this.range) })
            if (n === this.seriesSerial) this.series = data
          } catch (e) { if (n === this.seriesSerial) this.series = { error: e.message } }
          finally { if (n === this.seriesSerial) this.seriesLoading = false }
        },
      },
      template: `<div class="kmon-panel">
        <div class="kmon-panel-head">
          <div><h2>PVC 容量</h2><small>持久卷声明使用率、inode 与挂载关系</small></div>
          <div class="kmon-tools">
            <el-input v-model="search" clearable placeholder="搜索 PVC、存储类或节点" style="width:200px"/>
            <el-select v-model="namespace" clearable placeholder="全部命名空间" style="width:160px">
              <el-option v-for="ns in data?.namespaces || []" :key="ns" :label="ns" :value="ns"/>
            </el-select>
            <el-switch v-model="onlyMissing" active-text="仅无统计"/>
            <el-select v-model="sortKey" style="width:120px" size="small">
              <el-option label="使用率 ↓" value="usage"/><el-option label="容量 ↓" value="capacity"/><el-option label="名称" value="name"/>
            </el-select>
            <el-button @click="refreshMonitor" :loading="loading">刷新</el-button>
          </div>
        </div>
        <el-alert v-if="error" type="error" :closable="false" :title="'PVC 指标查询失败：' + error" class="kmon-mb"/>
        <el-alert v-if="(data?.warnings || []).length" type="warning" :closable="false" class="kmon-mb">
          <template #title>部分 PVC 数据缺失</template><div v-for="w in data.warnings" :key="w">{{ w }}</div>
        </el-alert>
        <div class="kmon-mini-kpis">
          <div><small>PVC 总数</small><b>{{ summary.total ?? '—' }}</b><span>已绑定 {{ summary.bound ?? '—' }}</span></div>
          <div><small>有容量统计</small><b>{{ summary.withStats ?? '—' }}</b><span>kubelet volume stats</span></div>
          <div><small>已用 / 容量</small><b>{{ summary.hasStats ? pct(summary.usagePct) : '—' }}</b><span>{{ bytes(summary.usedBytes) }} / {{ bytes(summary.capacityBytes) }}</span></div>
          <div><small>暂无统计</small><b>{{ (summary.total || 0) - (summary.withStats || 0) }}</b><span>未挂载、CSI 不支持或权限不足</span></div>
        </div>
        <div v-if="loading && !data" class="kmon-skeleton-grid"><div v-for="i in 4" :key="i" class="kmon-skeleton"></div></div>
        <template v-else>
          <section class="kmon-card kmon-mb">
            <header><b>PVC 列表</b><small>{{ list.length }} 项 · 使用率排行</small></header>
            <div class="kmon-table-wrap kmon-table-tall">
              <table class="kmon-table">
                <thead><tr><th>命名空间 / 名称</th><th>StorageClass</th><th>状态</th><th>申请 / 实际容量</th><th>已用</th><th>剩余</th><th>使用率</th><th>inode</th><th>挂载 Pod / 节点</th><th></th></tr></thead>
                <tbody>
                  <tr v-for="p in list" :key="p.namespace + '/' + p.name" :class="{selected:selected && selected.namespace === p.namespace && selected.name === p.name}">
                    <td><b>{{ p.name }}</b><small class="kmon-sub">{{ p.namespace }}</small></td>
                    <td>{{ p.storageClass || '—' }}</td>
                    <td><span class="kmon-pill" :class="p.phase === 'Bound' ? 'ok' : p.phase === 'Pending' ? 'warn' : 'idle'">{{ p.phase || '未知' }}</span></td>
                    <td>{{ bytes(p.requestedBytes) }}<small class="kmon-sub"> / {{ bytes(p.capacityBytes) }}</small></td>
                    <td>{{ p.statsAvailable ? bytes(p.usedBytes) : '—' }}</td>
                    <td>{{ p.statsAvailable ? bytes(p.availableBytes) : '—' }}</td>
                    <td>
                      <template v-if="p.statsAvailable"><span class="kmon-inline-meter"><i><em :class="barTone(p.usedPct)" :style="{width:progressWidth(p.usedPct)}"></em></i>{{ pct(p.usedPct) }}</span></template>
                      <span v-else class="kmon-muted">暂无统计</span>
                    </td>
                    <td>{{ p.inodePct === null || p.inodePct === undefined ? '—' : pct(p.inodePct) }}</td>
                    <td><span v-if="(p.pods || []).length" :data-infra-value="(p.pods || []).join(', ')">{{ p.pods.length }} Pod<small class="kmon-sub"> · {{ (p.nodes || []).join(', ') || '节点未知' }}</small></span><span v-else class="kmon-muted">未挂载</span></td>
                    <td><el-button link type="primary" @click="selectPvc(p)">{{ p.statsAvailable ? '趋势' : '原因' }}</el-button></td>
                  </tr>
                  <tr v-if="!list.length"><td colspan="10" class="kmon-empty-cell">{{ (data?.pvcs || []).length ? '没有匹配的筛选条件' : '未发现 PVC 或读取失败' }}</td></tr>
                </tbody>
              </table>
            </div>
          </section>
          <section v-if="selectedRow" class="kmon-card kmon-mb">
            <header>
              <b>{{ selectedRow.namespace }} / {{ selectedRow.name }}</b>
              <small>{{ selectedRow.storageClass || '未指定存储类' }} · {{ selectedRow.volumeName || '卷名未知' }}</small>
              <el-button size="small" @click="selected=null">关闭</el-button>
            </header>
            <div v-if="!selectedRow.statsAvailable" class="kmon-note warn">
              <b>无法统计容量：</b>{{ selectedRow.reason || 'kubelet 未返回该卷统计' }}
            </div>
            <template v-else>
              <el-alert v-if="series?.error" type="warning" :closable="false" :title="'历史趋势查询失败：' + series.error" class="kmon-mb"/>
              <div v-else class="kmon-chart-grid kmon-grid-2">
                <div><kube-line-chart :series="usageChart" unit="%" :height="190"/></div>
                <div><kube-line-chart :series="usedChart" unit="MiB" :height="190"/></div>
                <div><kube-line-chart :series="inodeChart" unit="%" :height="190"/></div>
              </div>
            </template>
          </section>
          <div class="kmon-note-list">
            <div>容量统计来自 kubelet <code>kubelet_volume_stats_*</code>；未挂载的 PVC 不会显示为 0%，而是明确标注原因。</div>
            <div>使用率告警可在「告警规则」中修改阈值，相关告警会出现在「告警中心」。</div>
          </div>
        </template>
      </div>`,
    }

    const Storage = {
      components: { 'kube-monitor-disk': Disk, 'kube-monitor-pvc': Pvc },
      props: { cluster: Object, range: Object, report: Object, initialTab: { type: String, default: 'disk' } },
      emits: ['navigate', 'open-node','tab'],
      data: () => ({ tab: 'disk' }),
      mounted() { if (this.initialTab === 'pvc') this.tab = 'pvc' },
      watch: { tab(v){this.$emit('tab',v)}, initialTab(v) { if (v) this.tab = v } },
      template: `<div class="kmon-panel kmon-storage">
        <div class="kmon-subtabs">
          <button type="button" :class="{on: tab === 'disk'}" @click="tab='disk'">磁盘与文件系统</button>
          <button type="button" :class="{on: tab === 'pvc'}" @click="tab='pvc'">PVC 容量</button>
        </div>
        <kube-monitor-disk v-if="tab === 'disk'" :cluster="cluster" :range="range" :report="report" @navigate="$emit('navigate',$event)" @open-node="$emit('open-node',$event)"/>
        <kube-monitor-pvc v-else :cluster="cluster" :range="range" :report="report" @navigate="$emit('navigate',$event)"/>
      </div>`,
    }

    const Network = {
      mixins: [mixin],
      components: charts,
      props: { cluster: Object, range: Object, report: Object },
      emits: ['navigate'],
      data: () => ({ loading: true, error: '', data: null, trends: null, search:'', selected:'', rankBy:'totalBps', expanded: {}, serial: 0 }),
      computed: {
        summary() { return this.data?.summary || {} },
        nodes() {
          const kw = this.search.trim().toLowerCase()
          return (this.data?.nodes || []).filter(n => !kw || n.node.toLowerCase().includes(kw)).sort((a, b) => (Number(b.rxBps) + Number(b.txBps)) - (Number(a.rxBps) + Number(a.txBps)))
        },
        chosen(){return this.data?.nodes?.find(n=>n.node===this.selected)},
        ranked(){
          const rows=this.chosen?this.data.pods?.filter(p=>p.node===this.selected):this.data?.pods
          return (rows||[]).filter(p=>p[this.rankBy]!=null).sort((a,b)=>b[this.rankBy]-a[this.rankBy]).slice(0,20)
        },
        rankPeak(){return Math.max(1,...this.ranked.map(r=>r.totalBps))},
        peak(){return Math.max(1,...this.nodes.map(n=>(n.rxBps||0)+(n.txBps||0)))},
        netChart() {
          return [
            ...chartSeries(this.trends?.series?.rx, () => '接收'),
            ...chartSeries(this.trends?.series?.tx, () => '发送'),
          ]
        },
      },
      mounted(){ this.load();this.loadHistory() },
      beforeUnmount(){this.serial++;this.historyID++},
      watch:{
        range:{handler(){this.loadHistory()},deep:true},
        report(){this.load()},
      },
      methods:{
        splitStyle(n,max){
          return {'--rx':(n.rxBps||0)/max*100+'%', '--tx':(n.txBps||0)/max*100+'%'}
        },
        async loadHistory(){
          const id=this.historyID=(this.historyID||0)+1
          this.trends=null
          try{
            const trends=await call(this.cluster,'/monitor/trends',rangeQuery(this.range))
            if(id===this.historyID)this.trends=trends
          }catch(e){if(id===this.historyID)this.trends={error:e.message,series:{}}}
        },
        load() {
          const data = this.readMetrics('network')
          if (!data) return
          this.data = data
          if (this.range.mode !== 'custom') this.trends = appendSamples(this.trends, this.report.delta)
        },
      },
      template: `<div class="kmon-panel net-view">
        <el-alert v-if="error" type="error" :closable="false" :title="'网络指标查询失败：' + error" class="kmon-mb"/>
        <el-alert v-if="(data?.warnings || []).length" type="warning" :closable="false" class="kmon-mb">
          <template #title>部分网络指标缺失</template><div v-for="w in data.warnings" :key="w">{{ w }}</div>
        </el-alert>
        <div class="net-kpis">
          <div v-for="[label,value,desc,path] in [
            ['节点接收',rate(summary.rxBps),'近 2 分钟平均','M12 3v14m-6-6 6 6 6-6M4 20h16'],
            ['节点发送',rate(summary.txBps),(summary.nodes??0)+' 个节点','M12 17V3m-6 6 6-6 6 6M4 20h16'],
            ['纳入统计的 Pod',summary.podCount??'—','已排除 '+(summary.shared??0)+' 个共享网络 Pod','M3 7l9-5 9 5v10l-9 5-9-5zM3 7l9 5 9-5M12 12v10'],
            ['错误与丢包',summary.errorRateBps==null?'—':num(summary.errorRateBps,2)+' /s','节点网卡合计','M10 4 2 18q-1 2 2 2h16q3 0 2-2L14 4q-2-3-4 0M12 9v4m0 3v.2']
          ]" :key="label"><svg viewBox="0 0 24 24"><path :d="path"/></svg><span>{{label}}<b>{{value}}</b></span><small>{{desc}}</small></div>
        </div>
        <div v-if="loading && !data" class="kmon-skeleton-grid"><div v-for="i in 4" :key="i" class="kmon-skeleton"></div></div>
        <template v-else>
          <section class="kmon-card net-trend">
            <header><b>集群网络收发趋势</b><small>节点网卡合计</small><infra-tip content="排除 lo、veth 等常见虚拟接口。Pod 内部通信、宿主机进程与封装会导致两种口径不同。TCP 来自采集器所在网络空间。"><small class="net-help">统计说明 ⓘ</small></infra-tip><el-button size="small" @click="refreshMonitor();loadHistory()">刷新</el-button></header>
            <small v-if="trends?.error" class="cm-prev">{{trends.error}}</small>
            <kube-line-chart :series="netChart" unit="B/s" :height="180"/>
          </section>
          <div class="net-columns">
            <section class="kmon-card">
              <header><b>节点网络</b><small>{{ nodes.length }} 个节点</small><el-input v-model="search" size="small" clearable placeholder="搜索节点" style="width:150px;margin-left:auto"/></header>
              <div class="kmon-net-list">
                <div v-for="n in nodes" :key="n.node" class="kmon-net-node">
                  <div class="net-row" :class="{picked:chosen===n}">
                    <button type="button" class="net-pick" @click="selected=chosen===n?'':n.node" data-infra-tip="点击筛选右侧 Pod">
                      <b>{{ n.node }}</b><small>{{n.interfaces?.length||0}} 张网卡 · {{n.podCount||0}} 个 Pod</small>
                      <span class="net-split" :style="splitStyle(n,peak)"></span>
                    </button>
                    <div><small>节点网卡</small><span>↓ {{rate(n.rxBps)}}</span><span>↑ {{rate(n.txBps)}}</span></div>
                    <div><small>Pod 合计</small><span>↓ {{rate(n.podRxBps)}}</span><span>↑ {{rate(n.podTxBps)}}</span></div>
                    <button type="button" class="net-expand" @click="expanded[n.node]=!expanded[n.node]"><small :class="{'cm-prev':n.errorRateBps>0}">错丢 {{n.errorRateBps==null?'—':num(n.errorRateBps,2)+'/s'}}</small>{{expanded[n.node]?'收起 ▴':'网卡 ▾'}}</button>
                  </div>
                  <div v-if="expanded[n.node]" class="kmon-table-wrap">
                    <small>采集器 TCP 连接 {{num(n.tcp,0)}}　·　错误与丢包比例 {{pct(n.errorPct)}}</small>
                    <table class="kmon-table">
                      <thead><tr><th>网卡</th><th>接收</th><th>发送</th><th>错误包</th><th>丢包</th><th>错误率</th></tr></thead>
                      <tbody>
                        <tr v-for="i in n.interfaces || []" :key="i.device">
                          <td class="kmon-mono">{{ i.device }}</td><td>{{ rate(i.rxBps) }}</td><td>{{ rate(i.txBps) }}</td>
                          <td>{{ i.rxErrs==null || i.txErrs==null ? '—' : num(i.rxErrs+i.txErrs,2)+'/s' }}</td>
                          <td>{{ i.rxDrops==null || i.txDrops==null ? '—' : num(i.rxDrops+i.txDrops,2)+'/s' }}</td>
                          <td>{{ i.errorPct === null || i.errorPct === undefined ? '—' : pct(i.errorPct) }}</td>
                        </tr>
                      </tbody>
                    </table>
                  </div>
                </div>
                <div v-if="!nodes.length" class="kmon-empty-inline">暂无节点网络采样</div>
              </div>
            </section>
            <section class="kmon-card">
              <header><b>Pod 流量 Top 20</b><button v-if="chosen" class="net-reset" @click="selected=''">{{chosen.node}} ×</button><small v-else>点击节点名筛选</small>
                <div class="cm-tabs"><button v-for="[k,label] in [['totalBps','合计'],['rxBps','接收'],['txBps','发送']]" :key="k" :aria-pressed="rankBy===k" @click="rankBy=k">{{label}}</button></div>
              </header>
              <div class="kmon-rank-list">
                <div v-for="(p,i) in ranked" :key="p.node+'/'+p.namespace+'/'+p.pod">
                  <span class="kmon-rank-no">{{i+1}}</span>
                  <span class="kmon-rank-name" :data-infra-value="p.namespace+'/'+p.pod">{{p.pod}}<small>{{p.namespace}} · {{p.node}} {{p.unknownNetwork?' · 网络模式未知':''}}</small></span>
                  <div class="net-values"><b>{{rate(p[rankBy])}}</b><small>↓ {{rate(p.rxBps)}}　↑ {{rate(p.txBps)}}</small>
                  <span class="net-split" :style="splitStyle(p,rankPeak)"></span></div>
                </div>
                <div v-if="!ranked.length" class="kmon-empty-inline">当前范围暂无 Pod 网络采样</div>
              </div>
            </section>
          </div>
        </template>
      </div>`,
    }

    const Topology = {
      mixins: [mixin],
      props: { cluster: Object, range: Object, report: Object },
      data: () => ({
        loading: true, error: '', data: null, namespace: '', selectedNodeId: '',
        layoutTick: 0, chart: null, resize: null, lastRenderKey: '', serial: 0,
      }),
      computed: {
        summary() { return this.data?.summary || {} },
        namespaces() { return this.data?.namespaces || [] },
        isFlow() { return this.data?.mode === 'flow' },
        modeTitle() {
          if (this.isFlow) return (this.data?.flowLabel || '服务调用') + '拓扑'
          return '工作负载流量与节点分布'
        },
        modeBadge() {
          if (!this.isFlow) return '基础视图'
          return this.data?.flowSource === 'hubble' ? 'Cilium Hubble' : 'Istio 服务网格'
        },
        modeTone() { return this.isFlow ? 'ok' : 'warn' },
        modeSub() {
          if (this.isFlow) {
            const kind = this.data?.flowKind ? this.data.flowKind + ' · ' : ''
            return '边权重：' + kind + '当前速率（' + (this.data?.flowUnit || '') + '）'
          }
          return '基于 cAdvisor Pod 流量与 kube-state-metrics 归属关系；接入调用级数据源后自动切换'
        },
        filtered() {
          const nodes = this.data?.nodes || []
          const edges = this.data?.edges || []
          if (!this.namespace) return { nodes, edges }
          const direct = new Set(nodes.filter(n => n.namespace === this.namespace).map(n => n.id))
          if (!direct.size) return { nodes, edges }
          const keepEdges = edges.filter(e => direct.has(e.source) || direct.has(e.target))
          const keepNodes = new Set(direct)
          for (const e of keepEdges) { keepNodes.add(e.source); keepNodes.add(e.target) }
          return { nodes: nodes.filter(n => keepNodes.has(n.id)), edges: keepEdges }
        },
        hasGraph() { return this.filtered.nodes.length > 0 },
        topEdges() {
          return [...this.filtered.edges]
            .filter(e => e.kind !== 'placement')
            .sort((a, b) => (Number(b.value) || 0) - (Number(a.value) || 0))
            .slice(0, 8)
        },
        topWorkloads() {
          return this.filtered.nodes
            .filter(n => n.role === 'workload')
            .sort((a, b) => (Number(b.trafficBps) || 0) - (Number(a.trafficBps) || 0))
            .slice(0, 8)
        },
        selectedNode() { return (this.data?.nodes || []).find(n => n.id === this.selectedNodeId) || null },
        selectedIncident() {
          const id = this.selectedNodeId
          if (!id) return []
          return this.filtered.edges
            .filter(e => e.source === id || e.target === id)
            .sort((a, b) => (Number(b.value) || 0) - (Number(a.value) || 0))
            .slice(0, 6)
        },
        notice() { return this.data?.notice || '' },
      },
      mounted() { this.initChart(); this.load() },
      beforeUnmount() {
        this.serial++
        if (this.resize) this.resize.disconnect()
        if (this.chart) this.chart.dispose()
        this.chart = null
      },
      watch: {
        report() { this.load() },
        filtered: { handler() { this.paint() }, deep: true },
        selectedNodeId() { this.paint() },
        layoutTick() { this.paint() },
      },
      methods: {
        load() {
          const data = this.readMetrics('topology')
          if (!data) return
          this.data = data
          if (this.selectedNodeId && !(data.nodes || []).some(n => n.id === this.selectedNodeId)) this.selectedNodeId = ''
          if (this.namespace && !(data.namespaces || []).some(n => n.name === this.namespace)) this.namespace = ''
          this.$nextTick(() => { if (!this.chart) this.initChart(); else this.paint() })
        },
        initChart() {
          if (!this.$refs.graph || !window.echarts) return
          if (this.chart) { this.paint(); return }
          this.chart = Vue.markRaw(echarts.init(this.$refs.graph, null, { renderer: 'svg' }))
          this.resize = new ResizeObserver(() => { if (this.chart) this.chart.resize() })
          this.resize.observe(this.$refs.graph)
          this.chart.on('click', params => {
            if (params.dataType === 'node' && params.data?.id) this.selectedNodeId = params.data.id
          })
          this.paint()
        },
        nodeLabel(node) {
          if (!node) return ''
          return node.namespace ? node.namespace + '/' + node.name : node.name
        },
        nodeLabelById(id) {
          const node = (this.data?.nodes || []).find(n => n.id === id)
          return node ? this.nodeLabel(node) : id
        },
        shortLabel(text) {
          const s = String(text || '')
          return s.length > 26 ? s.slice(0, 24) + '…' : s
        },
        edgeValueText(e) {
          if (!e) return '—'
          const unit = String(e.unit || '')
          const value = Number(e.value) || 0
          if (unit === 'req/s') return this.num(value, 2) + ' req/s'
          if (unit === 'flows/s') return this.num(value, 2) + ' flows/s'
          if (unit === 'B/s') return this.rate(value)
          return this.num(value, 2) + (unit ? ' ' + unit : '')
        },
        edgeDirection(nodeId, e) {
          if (e.kind === 'placement') {
            return e.source === nodeId ? '部署到 ' + this.nodeLabelById(e.target) : this.nodeLabelById(e.source)
          }
          return e.source === nodeId ? '→ ' + this.nodeLabelById(e.target) : '← ' + this.nodeLabelById(e.source)
        },
        resetLayout() {
          this.selectedNodeId = ''
          this.layoutTick++
        },
        tooltipText(params) {
          if (params.dataType === 'edge') {
            const e = params.data?.raw
            if (!e) return ''
            const lines = [
              '拓扑关系',
              this.nodeLabelById(e.source) + ' → ' + this.nodeLabelById(e.target),
              '类型：' + (e.kind === 'placement' ? '部署关系' : (e.kind || '流量')),
              (e.kind === 'placement' ? '关联流量：' : '当前速率：') + this.edgeValueText(e),
            ]
            if (Number(e.errors) > 0) lines.push('错误速率：' + this.edgeValueText({ value: e.errors, unit: e.unit }))
            if (Number(e.bytes) > 0) lines.push('伴随流量：' + this.rate(e.bytes))
            if (e.protocol) lines.push('协议：' + e.protocol)
            return lines.join('\n')
          }
          const n = params.data?.raw
          if (!n) return ''
          const lines = [this.nodeLabel(n) + ' · ' + (n.kind || n.role)]
          if (n.namespace) lines.push('命名空间：' + n.namespace)
          if (n.role === 'workload') lines.push('Pod 数量：' + (n.pods || 0))
          if (n.role === 'workload' || n.role === 'node') {
            lines.push('接收：' + this.rate(n.rxBps) + ' · 发送：' + this.rate(n.txBps))
          }
          if (this.isFlow && Number(n.flowValue) > 0) {
            lines.push('关联流量：' + this.edgeValueText({ value: n.flowValue, unit: n.flowUnit || this.data?.flowUnit }))
          }
          if ((n.nodeList || []).length) lines.push('所在节点：' + n.nodeList.join('、'))
          if (n.role === 'external') lines.push('外部网络 / 非集群工作负载')
          return lines.join('\n')
        },
        paint() {
          const chart = this.chart
          if (!chart) return
          const { nodes, edges } = this.filtered
          if (!nodes.length) { chart.clear(); return }
          const css = (name, fallback) => U.cssVar(name, fallback || '#64748b')
          const palette = [
            css('--brand'), css('--ok'), css('--purple'), css('--warn'), css('--info'),
            css('--danger'), '#0EA5E9', '#EC4899',
          ]
          const nsNames = [...new Set(nodes.filter(n => n.role !== 'node').map(n => n.namespace || (n.role === 'external' ? '外部网络' : '其他')))]
          const nsColors = new Map(nsNames.map((name, i) => [name, palette[i % palette.length]]))
          const nodeValue = n => this.isFlow ? Number(n.flowValue) || 0 : Number(n.trafficBps) || 0
          const maxNode = Math.max(1, ...nodes.map(nodeValue))
          const maxEdge = Math.max(1, ...edges.map(e => Number(e.value) || 0))
          const selectedId = this.selectedNodeId
          const adjacent = new Set()
          if (selectedId) {
            adjacent.add(selectedId)
            for (const e of edges) {
              if (e.source === selectedId) adjacent.add(e.target)
              if (e.target === selectedId) adjacent.add(e.source)
            }
          }
          const graphNodes = nodes.map(n => {
            const ratio = Math.sqrt(Math.max(0, nodeValue(n)) / maxNode)
            let symbol = 'circle', size = 26 + 34 * ratio
            if (n.role === 'node') { symbol = 'roundRect'; size = [48 + 46 * ratio, 30 + 26 * ratio] }
            else if (n.role === 'external') { symbol = 'diamond'; size = 28 + 22 * ratio }
            const nsKey = n.namespace || (n.role === 'external' ? '外部网络' : '其他')
            let color = n.role === 'node' ? css('--text-sub') : n.role === 'external' ? css('--warn') : (nsColors.get(nsKey) || palette[0])
            const selected = n.id === selectedId
            const dim = selectedId && !adjacent.has(n.id)
            return {
              id: n.id, name: n.id, displayName: this.nodeLabel(n), shortLabel: this.shortLabel(this.nodeLabel(n)), raw: n,
              symbol, symbolSize: size,
              itemStyle: {
                color, borderColor: selected ? css('--brand') : css('--bg-card'),
                borderWidth: selected ? 3 : 1.5, opacity: dim ? 0.28 : 1,
                shadowBlur: selected ? 16 : 0, shadowColor: css('--brand'),
              },
              label: {
                show: true, position: 'bottom', distance: 6, formatter: p => p.data?.shortLabel || p.name,
                color: css('--text-main'), fontSize: 11, fontWeight: selected ? 700 : 500,
                backgroundColor: css('--bg-card'), padding: [2, 4], borderRadius: 4, opacity: dim ? 0.35 : 0.94,
              },
            }
          })
          const graphEdges = edges.map(e => {
            const ratio = Math.sqrt(Math.max(0, Number(e.value) || 0) / maxEdge)
            const placement = e.kind === 'placement'
            const errors = Number(e.errors) || 0
            const highlight = selectedId && (e.source === selectedId || e.target === selectedId)
            const dim = selectedId && !highlight
            const color = errors > 0 ? css('--danger') : placement ? css('--text-faint') : css('--brand')
            return {
              source: e.source, target: e.target, value: Number(e.value) || 0, raw: e,
              lineStyle: {
                color, width: (placement ? 1 + 2.4 * ratio : 1.3 + 4.2 * ratio) + (highlight ? 0.8 : 0),
                opacity: dim ? 0.12 : highlight ? 0.95 : placement ? 0.55 : 0.78,
                curveness: placement ? 0.05 : 0.16, type: placement ? 'dashed' : 'solid',
              },
              label: {
                show: this.isFlow && !!highlight, formatter: this.edgeValueText(e),
                color: css('--text-sub'), fontSize: 10, backgroundColor: css('--bg-card'),
                padding: [1, 3], borderRadius: 3,
              },
            }
          })
          const graphW = this.$refs.graph?.clientWidth || 1200
          const graphH = this.$refs.graph?.clientHeight || 540
          const spread = Math.max(1, Math.min(1.9, Math.sqrt((graphW * graphH) / (1200 * 540))))
          const option = {
            backgroundColor: 'transparent',
            animationDuration: 550,
            animationDurationUpdate: 320,
            tooltip: {
              trigger: 'item', confine: true, renderMode: 'richText',
              backgroundColor: css('--bg-card'), borderColor: css('--border'), borderWidth: 1, padding: [10, 12],
              textStyle: { color: css('--text-main'), fontSize: 12, lineHeight: 18 },
              formatter: params => this.tooltipText(params),
            },
            series: [{
              type: 'graph', layout: 'force', roam: true, draggable: true,
              edgeSymbol: this.isFlow ? ['none', 'arrow'] : ['none', 'none'], edgeSymbolSize: this.isFlow ? 7 : 0,
              force: {
                repulsion: (this.isFlow ? 430 : 520) * spread * spread,
                edgeLength: this.isFlow ? [125 * spread, 210 * spread] : [105 * spread, 185 * spread],
                gravity: (this.isFlow ? 0.09 : 0.12) / Math.sqrt(spread), friction: 0.2, layoutAnimation: true,
              },
              data: graphNodes, links: graphEdges,
              lineStyle: { color: css('--border'), curveness: 0.12 },
              emphasis: { focus: 'adjacency', lineStyle: { width: 3 } },
              blur: { itemStyle: { opacity: 0.25 }, lineStyle: { opacity: 0.12 }, label: { opacity: 0.35 } },
              labelLayout: { hideOverlap: true },
            }],
          }
          const key = (this.data?.mode || '') + '|' + this.data?.flowSource + '|' + this.namespace + '|' + this.layoutTick
          const reset = key !== this.lastRenderKey
          this.lastRenderKey = key
          chart.setOption(option, reset)
        },
      },
      template: `<div class="kmon-panel kmon-panel-fill kmon-topology">
        <div class="kmon-panel-head">
          <div><h2>业务流量拓扑</h2><small>有调用级数据源时展示服务间调用关系；否则展示工作负载流量与节点分布</small></div>
          <div class="kmon-tools">
            <el-select v-if="namespaces.length > 1" v-model="namespace" size="small" style="width:180px">
              <el-option label="全部命名空间" value=""/>
              <el-option v-for="ns in namespaces" :key="ns.name" :label="ns.name + ' · ' + ns.workloads + ' 个工作负载'" :value="ns.name"/>
            </el-select>
            <el-button size="small" @click="resetLayout">重排布局</el-button>
            <el-button size="small" @click="refreshMonitor" :loading="loading">刷新</el-button>
          </div>
        </div>
        <el-alert v-if="error" type="error" :closable="false" :title="'拓扑数据查询失败：' + error" class="kmon-mb"/>
        <el-alert v-if="(data?.warnings || []).length" type="warning" :closable="false" class="kmon-mb">
          <template #title>部分拓扑指标缺失</template><div v-for="w in data.warnings" :key="w">{{ w }}</div>
        </el-alert>
        <div v-if="loading && !data" class="kmon-skeleton-grid"><div v-for="i in 4" :key="i" class="kmon-skeleton"></div></div>
        <template v-else-if="data">
          <div class="kmon-mini-kpis">
            <div><small>工作负载 / Pod</small><b>{{ summary.workloads ?? 0 }} <i>/ {{ summary.pods ?? 0 }}</i></b><span>{{ summary.namespaces ?? 0 }} 个命名空间</span></div>
            <div><small>拓扑节点 / 关系</small><b>{{ summary.entities ?? 0 }} <i>/ {{ summary.edges ?? 0 }}</i></b><span>当前筛选展示 {{ filtered.nodes.length }} 个节点 · {{ filtered.edges.length }} 条关系</span></div>
            <div><small>{{ isFlow ? '调用速率' : 'Pod 网络流量' }}</small><b>{{ isFlow ? edgeValueText({ value: summary.flowTotal, unit: data.flowUnit }) : rate((summary.rxBps || 0) + (summary.txBps || 0)) }}</b><span>{{ isFlow ? (data.flowKind || '当前速率') : '收 ' + rate(summary.rxBps) + ' · 发 ' + rate(summary.txBps) }}</span></div>
            <div><small>数据来源</small><b>{{ isFlow ? modeBadge : '基础视图' }}</b><span>{{ isFlow ? '可复用现有调用级指标' : '尚未接入调用级采集' }}</span></div>
          </div>
          <div v-if="notice" class="kmon-note warn kmon-topo-notice">{{ notice }}</div>
          <div class="kmon-topo-layout">
            <section class="kmon-card kmon-topo-stage">
              <header>
                <b>{{ modeTitle }}</b><span class="kmon-pill" :class="modeTone">{{ modeBadge }}</span>
                <small>{{ modeSub }}</small>
                <span class="kmon-topo-hint">拖动节点调整位置 · 滚轮缩放</span>
              </header>
              <div class="kmon-topo-canvas">
                <div ref="graph" class="kmon-topo-graph" :class="{ empty: !hasGraph }"></div>
                <div v-if="!hasGraph" class="kmon-topo-empty">
                  <b>暂无可展示的拓扑数据</b>
                  <span>请确认监控套件已采集 kube-state-metrics 与 cAdvisor，且集群中存在运行中的 Pod。</span>
                </div>
              </div>
              <div class="kmon-topo-legend">
                <span><i class="dot workload"></i>工作负载</span>
                <span v-if="!isFlow"><i class="dot node"></i>Kubernetes 节点</span>
                <span v-if="isFlow"><i class="dot external"></i>外部网络</span>
                <span v-if="isFlow"><i class="line"></i>调用方向</span>
                <span v-else><i class="line dashed"></i>部署关系</span>
              </div>
            </section>
            <aside class="kmon-topo-side">
              <section class="kmon-card">
                <header><b>{{ isFlow ? '调用关系 Top' : '工作负载流量 Top' }}</b><small>{{ isFlow ? '按当前调用速率排序' : '按 Pod 收发合计排序' }}</small></header>
                <template v-if="isFlow">
                  <div class="kmon-topo-list">
                    <button v-for="(e, i) in topEdges" :key="e.source + '>' + e.target + i" type="button" class="kmon-topo-edge" @click="selectedNodeId = e.source">
                      <span class="kmon-rank-no">{{ i + 1 }}</span>
                      <span class="kmon-topo-edge-main">
                        <b>{{ shortLabel(nodeLabelById(e.source)) }} → {{ shortLabel(nodeLabelById(e.target)) }}</b>
                        <small>{{ e.kind }}<template v-if="e.protocol"> · {{ e.protocol }}</template><template v-if="Number(e.errors) > 0"> · 错误 {{ edgeValueText({ value: e.errors, unit: e.unit }) }}</template></small>
                      </span>
                      <b>{{ edgeValueText(e) }}</b>
                    </button>
                    <div v-if="!topEdges.length" class="kmon-empty-inline">当前筛选下暂无调用关系</div>
                  </div>
                </template>
                <template v-else>
                  <div class="kmon-topo-list">
                    <button v-for="(n, i) in topWorkloads" :key="n.id" type="button" class="kmon-topo-edge" @click="selectedNodeId = n.id">
                      <span class="kmon-rank-no">{{ i + 1 }}</span>
                      <span class="kmon-topo-edge-main"><b>{{ shortLabel(nodeLabel(n)) }}</b><small>{{ n.kind }} · {{ n.pods || 0 }} 个 Pod</small></span>
                      <b>{{ rate(n.trafficBps) }}</b>
                    </button>
                    <div v-if="!topWorkloads.length" class="kmon-empty-inline">当前筛选下暂无工作负载流量</div>
                  </div>
                </template>
              </section>
              <section v-if="selectedNode" class="kmon-card kmon-topo-selected">
                <header>
                  <b>{{ nodeLabel(selectedNode) }}</b><small>{{ selectedNode.kind }}<template v-if="selectedNode.namespace"> · {{ selectedNode.namespace }}</template></small>
                  <el-button link type="primary" size="small" @click="selectedNodeId = ''">取消选中</el-button>
                </header>
                <div class="kmon-topo-facts">
                  <span v-if="selectedNode.role === 'workload'"><small>Pod 数</small><b>{{ selectedNode.pods || 0 }}</b></span>
                  <span v-if="selectedNode.role === 'workload' || selectedNode.role === 'node'"><small>接收</small><b>{{ rate(selectedNode.rxBps) }}</b></span>
                  <span v-if="selectedNode.role === 'workload' || selectedNode.role === 'node'"><small>发送</small><b>{{ rate(selectedNode.txBps) }}</b></span>
                  <span v-if="isFlow && Number(selectedNode.flowValue) > 0"><small>关联流量</small><b>{{ edgeValueText({ value: selectedNode.flowValue, unit: selectedNode.flowUnit || data.flowUnit }) }}</b></span>
                  <span v-if="(selectedNode.nodeList || []).length"><small>所在节点</small><b>{{ (selectedNode.nodeList || []).join('、') }}</b></span>
                </div>
                <div v-if="selectedIncident.length" class="kmon-topo-incident">
                  <small>直接关系</small>
                  <div v-for="e in selectedIncident" :key="e.source + '>' + e.target">
                    <span>{{ edgeDirection(selectedNode.id, e) }}</span><b>{{ edgeValueText(e) }}</b>
                  </div>
                </div>
              </section>
            </aside>
          </div>
        </template>
      </div>`,
    }

    const Overcommit = {
      mixins: [mixin],
      components: charts,
      props: { cluster: Object, range: Object, report: Object },
      data: () => ({ loading: true, error: '', data: null, tab: 'cluster', search: '', sortKey: 'limit', serial: 0 }),
      computed: {
        oc() { return this.data?.cluster || {} },
        nodes() {
          const kw = this.search.trim().toLowerCase()
          return [...(this.data?.nodes || [])].filter(n => !kw || n.node.toLowerCase().includes(kw)).sort((a, b) => {
            if (this.sortKey === 'name') return a.node.localeCompare(b.node)
            if (this.sortKey === 'request') return this.ratioValue(b.requestRatio) - this.ratioValue(a.requestRatio)
            return this.ratioValue(b.limitRatio) - this.ratioValue(a.limitRatio)
          })
        },
        namespaces() {
          const kw = this.search.trim().toLowerCase()
          return [...(this.data?.namespaces || [])].filter(n => !kw || n.namespace.toLowerCase().includes(kw))
        },
        workloads() {
          const kw = this.search.trim().toLowerCase()
          return [...(this.data?.workloads || [])].filter(w => !kw || [w.namespace, w.kind, w.name].join(' ').toLowerCase().includes(kw))
        },
        cpuCompare() {
          return {
            categories: ['Capacity', 'Allocatable', 'Requests', 'Limits', 'Actual Usage'],
            series: [{ name: 'CPU（核）', data: [this.oc.capacity?.cpu, this.oc.allocatable?.cpu, this.oc.requests?.cpu, this.oc.limits?.cpu, this.oc.actual?.cpu] }],
          }
        },
        memCompare() {
          return {
            categories: ['Capacity', 'Allocatable', 'Requests', 'Limits', 'Actual Usage'],
            series: [{ name: '内存（Bytes）', data: [this.oc.capacity?.memory, this.oc.allocatable?.memory, this.oc.requests?.memory, this.oc.limits?.memory, this.oc.actual?.memory] }],
          }
        },
      },
      mounted() { this.load() },
      beforeUnmount() { this.serial++ },
      watch: {
        range: { handler() { this.load() }, deep: true },
        report() { this.load() },
      },
      methods: {
        ratioValue(o) {
          const a = this.finite(o?.cpu) || 0, b = this.finite(o?.memory) || 0
          return Math.max(a, b)
        },
        load() {
          const data = this.readMetrics('overcommit')
          if (!data) return
          this.data = data
        },
        ratioClass(v) { const n = this.finite(v); return n === null ? 'idle' : n > 100 ? 'bad' : n >= 90 ? 'warn' : 'ok' },
        ratioWidth(v) { const n = this.finite(v); return n === null ? 0 : Math.min(100, Math.max(0, n)) + '%' },
      },
      template: `<div class="kmon-panel">
        <div class="kmon-panel-head">
          <div><h2>资源超分</h2><small>以 Kubernetes Allocatable 为基准计算 Requests 与 Limits 占比</small></div>
          <div class="kmon-tools">
            <el-input v-model="search" clearable placeholder="搜索节点、命名空间或工作负载" style="width:230px"/>
            <el-button @click="refreshMonitor" :loading="loading">刷新</el-button>
          </div>
        </div>
        <el-alert v-if="error" type="error" :closable="false" :title="'超分数据查询失败：' + error" class="kmon-mb"/>
        <el-alert v-if="(data?.warnings || []).length" type="warning" :closable="false" class="kmon-mb">
          <template #title>部分超分指标缺失</template><div v-for="w in data.warnings" :key="w">{{ w }}</div>
        </el-alert>
        <div class="kmon-subtabs">
          <button type="button" :class="{on: tab === 'cluster'}" @click="tab='cluster'">集群</button>
          <button type="button" :class="{on: tab === 'nodes'}" @click="tab='nodes'">节点</button>
          <button type="button" :class="{on: tab === 'namespaces'}" @click="tab='namespaces'">命名空间</button>
          <button type="button" :class="{on: tab === 'workloads'}" @click="tab='workloads'">工作负载排行</button>
        </div>
        <div v-if="loading && !data" class="kmon-skeleton-grid"><div v-for="i in 4" :key="i" class="kmon-skeleton"></div></div>
        <template v-else-if="data">
          <template v-if="tab === 'cluster'">
            <div class="kmon-grid-2">
              <section class="kmon-card">
                <header><b>CPU 资源</b></header>
                <div class="kmon-oc-grid">
                  <div><small>Capacity</small><b>{{ cores(oc.capacity?.cpu) }}</b></div>
                  <div><small>Allocatable</small><b>{{ cores(oc.allocatable?.cpu) }}</b></div>
                  <div><small>Requests</small><b>{{ cores(oc.requests?.cpu) }}</b></div>
                  <div><small>Limits</small><b>{{ cores(oc.limits?.cpu) }}</b></div>
                  <div><small>Actual Usage</small><b>{{ cores(oc.actual?.cpu) }}</b></div>
                  <div><small>剩余可调度</small><b :class="(oc.remaining?.cpu || 0) < 0 ? 'kmon-bad-text' : ''">{{ cores(oc.remaining?.cpu) }}</b></div>
                </div>
                <div class="kmon-ratio-row"><span>Requests 占比</span><i><em :class="ratioClass(oc.requestRatio?.cpu)" :style="{width:ratioWidth(oc.requestRatio?.cpu)}"></em></i><b :class="ratioClass(oc.requestRatio?.cpu)">{{ pct(oc.requestRatio?.cpu) }}</b></div>
                <div class="kmon-ratio-row"><span>Limits 超分比</span><i><em :class="ratioClass(oc.limitRatio?.cpu)" :style="{width:ratioWidth(oc.limitRatio?.cpu)}"></em></i><b :class="ratioClass(oc.limitRatio?.cpu)">{{ pct(oc.limitRatio?.cpu) }}</b></div>
                <div class="kmon-ratio-row"><span>实际使用率</span><i><em :class="ratioClass(oc.usageRatio?.cpu)" :style="{width:ratioWidth(oc.usageRatio?.cpu)}"></em></i><b>{{ pct(oc.usageRatio?.cpu) }}</b></div>
              </section>
              <section class="kmon-card">
                <header><b>内存资源</b></header>
                <div class="kmon-oc-grid">
                  <div><small>Capacity</small><b>{{ bytes(oc.capacity?.memory) }}</b></div>
                  <div><small>Allocatable</small><b>{{ bytes(oc.allocatable?.memory) }}</b></div>
                  <div><small>Requests</small><b>{{ bytes(oc.requests?.memory) }}</b></div>
                  <div><small>Limits</small><b>{{ bytes(oc.limits?.memory) }}</b></div>
                  <div><small>Actual Usage</small><b>{{ bytes(oc.actual?.memory) }}</b></div>
                  <div><small>剩余可调度</small><b :class="(oc.remaining?.memory || 0) < 0 ? 'kmon-bad-text' : ''">{{ bytes(oc.remaining?.memory) }}</b></div>
                </div>
                <div class="kmon-ratio-row"><span>Requests 占比</span><i><em :class="ratioClass(oc.requestRatio?.memory)" :style="{width:ratioWidth(oc.requestRatio?.memory)}"></em></i><b :class="ratioClass(oc.requestRatio?.memory)">{{ pct(oc.requestRatio?.memory) }}</b></div>
                <div class="kmon-ratio-row"><span>Limits 超分比</span><i><em :class="ratioClass(oc.limitRatio?.memory)" :style="{width:ratioWidth(oc.limitRatio?.memory)}"></em></i><b :class="ratioClass(oc.limitRatio?.memory)">{{ pct(oc.limitRatio?.memory) }}</b></div>
                <div class="kmon-ratio-row"><span>实际使用率</span><i><em :class="ratioClass(oc.usageRatio?.memory)" :style="{width:ratioWidth(oc.usageRatio?.memory)}"></em></i><b>{{ pct(oc.usageRatio?.memory) }}</b></div>
              </section>
            </div>
            <div class="kmon-grid-2">
              <section class="kmon-card"><header><b>CPU 对比柱状图</b><small>Capacity / Requests / Limits / Actual</small></header>
                <kube-bar-chart :categories="cpuCompare.categories" :series="cpuCompare.series" unit="cores" :height="240"/>
              </section>
              <section class="kmon-card"><header><b>内存对比柱状图</b><small>Capacity / Requests / Limits / Actual</small></header>
                <kube-bar-chart :categories="memCompare.categories" :series="memCompare.series" unit="bytes" :height="240"/>
              </section>
            </div>
          </template>
          <section v-if="tab === 'nodes'" class="kmon-card">
            <header><b>节点资源超分</b><small>分母：该节点 Allocatable</small>
              <el-select v-model="sortKey" size="small" style="width:130px"><el-option label="Limits 超分比 ↓" value="limit"/><el-option label="Requests 占比 ↓" value="request"/><el-option label="节点名称" value="name"/></el-select>
            </header>
            <div class="kmon-table-wrap kmon-table-tall"><table class="kmon-table">
              <thead><tr><th>节点</th><th>CPU Alloc / Req / Lim / 实际</th><th>Requests</th><th>Limits 超分比</th><th>实际使用率</th><th>剩余可调度 CPU</th><th>内存 Alloc / Req / Lim / 实际</th><th>Requests</th><th>Limits 超分比</th><th>实际使用率</th><th>剩余可调度内存</th></tr></thead>
              <tbody>
                <tr v-for="n in nodes" :key="n.node">
                  <td class="kmon-mono">{{ n.node }}</td>
                  <td>{{ cores(n.allocatable?.cpu) }} / {{ cores(n.requests?.cpu) }} / {{ cores(n.limits?.cpu) }} / {{ cores(n.actual?.cpu) }}</td>
                  <td><span class="kmon-inline-meter"><i><em :class="ratioClass(n.requestRatio?.cpu)" :style="{width:ratioWidth(n.requestRatio?.cpu)}"></em></i>{{ pct(n.requestRatio?.cpu) }}</span></td>
                  <td><span class="kmon-inline-meter"><i><em :class="ratioClass(n.limitRatio?.cpu)" :style="{width:ratioWidth(n.limitRatio?.cpu)}"></em></i>{{ pct(n.limitRatio?.cpu) }}</span></td>
                  <td>{{ pct(n.usageRatio?.cpu) }}</td>
                  <td :class="(n.remaining?.cpu || 0) < 0 ? 'kmon-bad-text' : ''">{{ cores(n.remaining?.cpu) }}</td>
                  <td>{{ bytes(n.allocatable?.memory) }} / {{ bytes(n.requests?.memory) }} / {{ bytes(n.limits?.memory) }} / {{ bytes(n.actual?.memory) }}</td>
                  <td><span class="kmon-inline-meter"><i><em :class="ratioClass(n.requestRatio?.memory)" :style="{width:ratioWidth(n.requestRatio?.memory)}"></em></i>{{ pct(n.requestRatio?.memory) }}</span></td>
                  <td><span class="kmon-inline-meter"><i><em :class="ratioClass(n.limitRatio?.memory)" :style="{width:ratioWidth(n.limitRatio?.memory)}"></em></i>{{ pct(n.limitRatio?.memory) }}</span></td>
                  <td>{{ pct(n.usageRatio?.memory) }}</td>
                  <td :class="(n.remaining?.memory || 0) < 0 ? 'kmon-bad-text' : ''">{{ bytes(n.remaining?.memory) }}</td>
                </tr>
                <tr v-if="!nodes.length"><td colspan="11" class="kmon-empty-cell">暂无节点超分数据</td></tr>
              </tbody>
            </table></div>
          </section>
          <section v-if="tab === 'namespaces'" class="kmon-card">
            <header><b>命名空间资源超分</b><small>分母：集群 Allocatable（命名空间无独立 Allocatable）；ResourceQuota 单独展示</small></header>
            <div class="kmon-table-wrap kmon-table-tall"><table class="kmon-table">
              <thead><tr><th>命名空间</th><th>Pod</th><th>CPU Requests / Limits / 实际</th><th>Requests 占比</th><th>Limits 超分比</th><th>内存 Requests / Limits / 实际</th><th>Requests 占比</th><th>Limits 超分比</th><th>ResourceQuota（CPU / 内存）</th></tr></thead>
              <tbody>
                <tr v-for="n in namespaces" :key="n.namespace">
                  <td><b>{{ n.namespace }}</b></td><td>{{ n.pods }}</td>
                  <td>{{ cores(n.requests?.cpu) }} / {{ cores(n.limits?.cpu) }} / {{ cores(n.actual?.cpu) }}</td>
                  <td>{{ pct(n.requestRatio?.cpu) }}</td><td :class="ratioClass(n.limitRatio?.cpu)">{{ pct(n.limitRatio?.cpu) }}</td>
                  <td>{{ bytes(n.requests?.memory) }} / {{ bytes(n.limits?.memory) }} / {{ bytes(n.actual?.memory) }}</td>
                  <td>{{ pct(n.requestRatio?.memory) }}</td><td :class="ratioClass(n.limitRatio?.memory)">{{ pct(n.limitRatio?.memory) }}</td>
                  <td>
                    <template v-if="n.quota">
                      <span>CPU {{ cores(n.quota.requests?.cpu?.used) }} / {{ cores(n.quota.requests?.cpu?.hard) }}</span>
                      <small class="kmon-sub">内存 {{ bytes(n.quota.requests?.memory?.used) }} / {{ bytes(n.quota.requests?.memory?.hard) }} · Limits {{ cores(n.quota.limits?.cpu?.used) }} / {{ cores(n.quota.limits?.cpu?.hard) }}</small>
                    </template>
                    <span v-else class="kmon-muted">未配置 ResourceQuota</span>
                  </td>
                </tr>
                <tr v-if="!namespaces.length"><td colspan="9" class="kmon-empty-cell">暂无命名空间超分数据</td></tr>
              </tbody>
            </table></div>
          </section>
          <section v-if="tab === 'workloads'" class="kmon-card">
            <header><b>工作负载超分排行</b><small>分母：集群 Allocatable · 按 Limits 超分比排序</small></header>
            <div class="kmon-table-wrap kmon-table-tall"><table class="kmon-table">
              <thead><tr><th>工作负载</th><th>Pod</th><th>CPU Req / Lim / 实际</th><th>Requests 占比</th><th>Limits 超分比</th><th>内存 Req / Lim / 实际</th><th>Requests 占比</th><th>Limits 超分比</th></tr></thead>
              <tbody>
                <tr v-for="w in workloads" :key="w.namespace + '/' + w.kind + '/' + w.name">
                  <td><span class="kmon-pill info">{{ w.kind }}</span> <b>{{ w.name }}</b><small class="kmon-sub">{{ w.namespace }}</small></td>
                  <td>{{ w.pods }}</td>
                  <td>{{ cores(w.requests?.cpu) }} / {{ cores(w.limits?.cpu) }} / {{ cores(w.actual?.cpu) }}</td>
                  <td><span class="kmon-inline-meter"><i><em :class="ratioClass(w.requestRatio?.cpu)" :style="{width:ratioWidth(w.requestRatio?.cpu)}"></em></i>{{ pct(w.requestRatio?.cpu) }}</span></td>
                  <td><span class="kmon-inline-meter"><i><em :class="ratioClass(w.limitRatio?.cpu)" :style="{width:ratioWidth(w.limitRatio?.cpu)}"></em></i>{{ pct(w.limitRatio?.cpu) }}</span></td>
                  <td>{{ bytes(w.requests?.memory) }} / {{ bytes(w.limits?.memory) }} / {{ bytes(w.actual?.memory) }}</td>
                  <td><span class="kmon-inline-meter"><i><em :class="ratioClass(w.requestRatio?.memory)" :style="{width:ratioWidth(w.requestRatio?.memory)}"></em></i>{{ pct(w.requestRatio?.memory) }}</span></td>
                  <td><span class="kmon-inline-meter"><i><em :class="ratioClass(w.limitRatio?.memory)" :style="{width:ratioWidth(w.limitRatio?.memory)}"></em></i>{{ pct(w.limitRatio?.memory) }}</span></td>
                </tr>
                <tr v-if="!workloads.length"><td colspan="8" class="kmon-empty-cell">暂无工作负载超分数据</td></tr>
              </tbody>
            </table></div>
          </section>
          <div class="kmon-note-list">
            <div v-for="n in data.notes || []" :key="n">{{ n }}</div>
          </div>
        </template>
      </div>`,
    }

    const Namespaces = {
      mixins: [mixin], components: {...charts,ResourceMeter},
      props: { cluster: Object, range: Object, report: Object, namespace:String, spaces:Array },
      emits: ['change-namespace'],
      data: () => ({
        tab:'pods', onlyIssues: false, podSearch: '',
        history: null, historyError: '', serial: 0,
      }),
      computed: {
        snapshot() {
          return this.report?.view==='namespaces' && this.report.namespace===this.namespace ? this.report.metrics : null
        },
        name() { return this.namespace },
        current() {
          const g = {pods:[], workloads:[], quotas:[], volumes:[], issues:0, running:0, sampled:0, missing:0}
          for (const r of this.snapshot?.resources || []) {
            if (r.namespace !== this.name) continue
            if (r.kind === 'PVC') g.volumes.push(r)
            else if (r.kind === 'ResourceQuota') g.quotas.push(r)
            else {
              g.workloads.push(r)
              if (r.ready != null && r.desired > r.ready) g.missing += r.desired - r.ready
            }
          }
          for (const row of this.snapshot?.pods || []) {
            if (row.namespace !== this.name) continue
            const issue = ['Failed','Pending','Unknown'].includes(row.phase) || row.phase === 'Running' && (row.ready === 0 || !!row.reason)
            g.pods.push({...row, issue})
            if (issue) g.issues++
            if (row.phase === 'Running') {
              g.running++
              if (row.cpu != null && row.memory != null) g.sampled++
            }
            for (const key of ['cpu','memory','cpuRequest','memoryRequest','cpuLimit','memoryLimit','rx','tx','restarts']) {
              if (row[key] != null) g[key] = (g[key] || 0) + row[key]
            }
          }
          return g
        },
        nodeRows() {
          const nodes=new Map()
          for (const p of this.current?.pods || []) {
            if (!p.node || ['Succeeded','Failed'].includes(p.phase)) continue
            if (!nodes.has(p.node)) nodes.set(p.node,{name:p.node,count:0,issues:0})
            const n=nodes.get(p.node)
            n.count++
            if(p.issue)n.issues++
            for(const k of ['cpu','memory','rx','tx']) if(p[k]!=null)n[k]=(n[k]||0)+p[k]
          }
          return [...nodes.values()].sort((a,b)=>b.count-a.count)
        },
        tabs() {
          const g=this.current
          return {pods:'Pod · '+g.pods.length, workloads:'工作负载 · '+g.workloads.length, nodes:'节点分布 · '+this.nodeRows.length, volumes:'PVC · '+g.volumes.length, quotas:'配额 · '+g.quotas.length}
        },
        pods() {
          return (this.current?.pods || []).filter(p => (!this.onlyIssues || p.issue) && [p.pod,p.node,p.ip,p.reason,p.lastExit].some(v=>v?.includes(this.podSearch.trim())))
            .sort((a,b) => Number(b.issue)-Number(a.issue) || (b.cpu || 0)-(a.cpu || 0))
        },
      },
      watch: {
        name: { immediate: true, handler(name) {
          this.podSearch = ''; this.onlyIssues = false
          this.loadHistory()
        }},
        range: { deep:true, handler() { this.loadHistory() } },
        report() {
          if (this.report?.stale || !this.snapshot || !this.history || this.range.mode === 'custom') return
          const step = this.history.step
          if (!step) return
          const end = Math.floor(this.report.checked/step)*step
          if (end <= this.history.end) return
          const series = {}
          for (const k of ['cpu','memory','rx','tx']) {
            const value = this.current[k]
            series[k] = value == null ? [] : [{metric:{},values:[[end,value]]}]
          }
          this.history = appendSamples(this.history,{end,step,minutes:this.range.minutes,series})
        },
      },
      beforeUnmount() { this.serial++ },
      methods: {
        chartSeries,
        ratio(used,total) { return used==null || !(total>0) ? null : used*100/total },
        quotaValue(key,v) {
          if(v==null)return '—'
          if(/memory|storage|hugepages/.test(key))return this.bytes(v)
          return key.endsWith('cpu') ? this.amount(v*1000,' m') : this.amount(v)
        },
        amount(v, unit='') { return U.fmtUnit(v,unit.trim()) },
        async loadHistory() {
          const id = ++this.serial
          this.history = null
          this.historyError = ''
          if (!this.name) return
          try {
            const r = await call(this.cluster, '/monitor/series', {view:'namespace',namespace:this.name,...rangeQuery(this.range)})
            if (id === this.serial) { this.history = r; this.historyError = (r.warnings || []).join('；') }
          } catch(e) { if (id === this.serial) this.historyError = e.message }
        },
      },
      template: `<div class="kmon-panel kns">
        <div class="kmon-panel-head"><div class="kmon-tools"><h2>命名空间</h2>
          <el-select style="width:240px" aria-label="监控命名空间" filterable allow-create default-first-option :model-value="namespace" @change="$emit('change-namespace',$event)">
            <el-option v-for="ns in [...new Set([name,...(spaces||[])])]" :key="ns" :value="ns" :label="ns"/>
          </el-select></div>
          <el-button @click="refreshMonitor();loadHistory()">刷新</el-button></div>
        <div v-if="report?.view==='namespaces' && report.error"></div>
        <div v-else-if="!snapshot" class="kmon-skeleton"></div>
        <template v-else>
          <div v-if="snapshot.warnings?.length" class="kns-warning">{{snapshot.warnings.join('；')}}</div>
          <div v-if="snapshot.installed===false" class="kmon-card">请先安装监控套件</div>
          <div v-else class="kns-detail" :key="name">
              <div class="kmon-card"><header><h3>资源概况</h3><small>{{nodeRows.length}} 个节点 · 运行中 Pod 采样 {{current.sampled}} / {{current.running}}</small></header>
                <div class="kns-kpis">
                  <div>运行中 / 全部 Pod<strong>{{current.running}} / {{current.pods.length}}</strong><small :class="{bad:current.issues}">{{current.issues}} 个异常</small></div>
                  <div>CPU 用量<strong>{{amount(current.cpu,' m')}}</strong><small>请求 {{amount(current.cpuRequest,' m')}} · 限制 {{amount(current.cpuLimit,' m')}}</small></div>
                  <div>内存用量<strong>{{amount(current.memory,' MiB')}}</strong><small>请求 {{amount(current.memoryRequest,' MiB')}} · 限制 {{amount(current.memoryLimit,' MiB')}}</small></div>
                  <div>容器重启<strong>{{amount(current.restarts)}}</strong><small>近 1 小时</small></div>
                </div>
                <div class="kns-strip">
                  <button @click="tab='workloads'" :class="{bad:current.missing}">工作负载 <b>{{current.workloads.length}}</b> {{current.missing?'缺 '+current.missing+' 副本':''}}</button>
                  <button @click="tab='volumes'">存储卷 <b>{{current.volumes.length}}</b></button>
                  <button @click="tab='quotas'">配额项 <b>{{current.quotas.length}}</b></button>
                  <span>↓ 接收 <b>{{rate(current.rx)}}</b></span><span>↑ 发送 <b>{{rate(current.tx)}}</b></span>
                </div>
                <small>请求与限制按活跃 Pod 中已配置的普通容器汇总，未配置项不计入。网络为 Pod 流量合计。</small>
                <div class="kns-warning" v-if="!current.pods.length">未发现 Pod 状态采样，请核对该空间是否有 Pod 及 kube-state-metrics 采集状态。</div>
                <div class="kns-warning" v-if="current.sampled<current.running">部分运行中 Pod 缺少 CPU 或内存采样，合计仅包含已有数据。请检查 cAdvisor 采集目标。</div>
              </div>
              <div v-if="historyError" class="kns-warning">{{historyError}}</div>
              <div class="kns-plots"><section class="kmon-card" v-for="(label,key) in {cpu:'CPU 用量',memory:'内存用量',rx:'网络接收',tx:'网络发送'}">
                <header><b>{{label}}</b></header>
                <kube-line-chart v-if="history?.series?.[key]?.length" :series="chartSeries(history.series[key],()=>label)" :unit="key==='cpu'?'m':key==='memory'?'MiB':'B/s'" :height="142"/>
                <small v-else>{{history||historyError?'所选时段暂无采样':'正在加载趋势…'}}</small>
              </section></div>
              <section class="kmon-card kns-pods">
                <header><div class="kns-sort"><button v-for="(label,key) in tabs" :class="{on:tab===key}" @click="tab=key">{{label}}</button></div>
                  <template v-if="tab==='pods'"><el-checkbox v-model="onlyIssues">仅异常</el-checkbox><el-input v-model="podSearch" clearable size="small" placeholder="Pod、节点、IP 或原因" style="width:190px;margin-left:auto"/></template>
                </header>
                <div class="kmon-table-wrap" :key="tab">
                  <template v-if="tab==='pods'">
                    <table class="kmon-table"><thead><tr><th>Pod / IP</th><th>状态</th><th>节点</th><th>CPU</th><th>内存</th><th>接收 / 发送</th><th>重启 / 1h</th></tr></thead>
                      <tbody><tr v-for="p in pods" :key="p.pod"><td>{{p.pod}}<small>{{p.ip}}</small></td><td :class="{bad:p.issue}">{{p.reason||(p.phase==='Running'&&p.ready===0?'未就绪':p.phase)}}<small v-if="p.lastExit">上次退出 {{p.lastExit}}</small></td><td>{{p.node||'—'}}</td><td><resource-meter :row="p" kind="cpu" pod/></td><td><resource-meter :row="p" kind="memory" pod/></td><td>{{rate(p.rx)}} / {{rate(p.tx)}}</td><td>{{amount(p.restarts)}}</td></tr></tbody>
                    </table><small v-if="!pods.length">没有符合条件的 Pod</small>
                  </template>
                  <template v-else-if="tab==='nodes'">
                    <table class="kmon-table"><thead><tr><th>节点</th><th>活跃 Pod</th><th>异常</th><th>CPU</th><th>内存</th><th>接收 / 发送</th></tr></thead>
                      <tbody><tr v-for="n in nodeRows" :key="n.name"><td>{{n.name}}</td><td>{{n.count}}</td><td :class="{bad:n.issues}">{{n.issues}}</td><td>{{amount(n.cpu,' m')}}</td><td>{{amount(n.memory,' MiB')}}</td><td>{{rate(n.rx)}} / {{rate(n.tx)}}</td></tr></tbody>
                    </table><small v-if="!nodeRows.length">没有已调度的活跃 Pod 样本</small>
                  </template>
                  <template v-else-if="tab==='workloads'">
                    <table class="kmon-table"><thead><tr><th>工作负载</th><th>类型</th><th>就绪 / 期望</th><th>就绪率</th></tr></thead>
                      <tbody><tr v-for="w in current.workloads" :key="w.kind+w.name"><td>{{w.name}}</td><td>{{w.kind}}</td><td :class="{bad:w.ready!=null && w.ready<w.desired}">{{amount(w.ready)}} / {{amount(w.desired)}}</td><td><el-progress v-if="w.desired && w.ready!=null" :percentage="Math.min(100,Math.round(ratio(w.ready,w.desired)))" :color="w.ready<w.desired?'#de863a':'#11a58a'"/><span v-else>{{w.desired===0?'已缩至零':'—'}}</span></td></tr></tbody>
                    </table><small v-if="!current.workloads.length">暂无 Deployment、StatefulSet 或 DaemonSet 采样</small>
                  </template>
                  <template v-else>
                    <table class="kmon-table"><thead><tr><th>{{tab==='quotas'?'配额名称':'存储卷'}}</th><th>{{tab==='quotas'?'资源':'存储类 / 状态'}}</th><th>已用</th><th>{{tab==='quotas'?'配额上限':'容量 / 申请'}}</th><th>使用率</th></tr></thead>
                      <tbody><tr v-for="r in current[tab]" :key="r.name+'/'+r.resource">
                        <td>{{r.name}}</td><td>{{r.resource||((r.storageclass||'—')+' / '+(r.phase||'—'))}}</td>
                        <td>{{r.resource?quotaValue(r.resource,r.used):bytes(r.used)}}</td>
                        <td>{{r.resource?quotaValue(r.resource,r.hard):bytes(r.capacity)+' / '+bytes(r.requested)}}</td>
                        <td :class="{bad:ratio(r.used,r.hard??r.capacity)>=85}">{{amount(ratio(r.used,r.hard??r.capacity),'%')}}</td>
                      </tr></tbody>
                    </table>
                    <small v-if="!current[tab].length">暂无相关采样，请核对资源是否存在及 kube-state-metrics 采集范围。</small>
                    <small v-else-if="tab==='volumes'">未挂载、存储驱动未上报或 kubelet 采集失败时，实际容量与用量可能缺失。</small>
                  </template>
                </div>
              </section>
          </div>
        </template>
      </div>`,
    }

    return { overview: Overview, namespaces: Namespaces, nodes: Nodes, workloads: Workloads, containers: Containers, storage: Storage, network: Network, topology: Topology, overcommit: Overcommit }
  }
})()
