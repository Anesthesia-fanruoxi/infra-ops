(() => {
  const U = window.KubeMonitorUtil
  const mixin = {
    methods: {
      num: U.num, pct: U.pct, bytes: U.bytes, rate: U.rate, cores: U.cores, fmtUnit: U.fmtUnit,
      time: U.time, duration: U.duration, sevLabel: U.severityLabel, sevTone: U.severityTone,
      stateLabel: U.stateLabel, stateTone: U.stateTone,
      objectText: U.objectFromLabels, finite: U.finite,
      reading(value) {
        const match=String(value??'').trim().match(/^([+-]?(?:\d+\.?\d*|\.\d+)(?:e[+-]?\d+)?)\s*(%|MiB|GiB|B\/s|bytes|cores|ms)?$/i)
        return match ? U.fmtUnit(match[1],match[2],2) : value || '—'
      },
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
  const clone = v => JSON.parse(JSON.stringify(v))
  const channelTypeLabel = t => ({ dingtalk: '钉钉机器人', wecom: '企业微信机器人', feishu: '飞书机器人', email: '邮件 SMTP', webhook: '通用 Webhook' }[t] || t)
  const labelNames = {
    alertname: '告警名称', severity: '级别', rule_id: '规则 ID', rule_name: '规则名称', node: '节点', namespace: '命名空间',
    pod: 'Pod', container: '容器', persistentvolumeclaim: 'PVC', deployment: 'Deployment', statefulset: 'StatefulSet',
    daemonset: 'DaemonSet', job: '采集任务', instance: '实例', phase: '阶段',
  }

  window.makeKubeMonitorAlerts = (call) => {
    const charts = { KubeLineChart: window.KubeLineChart }

    const AlertsCenter = {
      mixins: [mixin],
      components: charts,
      props: { cluster: Object, range: Object, report: Object },
      emits: ['navigate'],
      data: () => ({
        loading: true, error: '', activeLocal: [], countsLocal: {}, silencesLocal: [],
        history: { available: true, items: [] }, historyLoading: false, historyError: '', historyLoaded: false,
        tab: 'active', severity: 'all', state: 'all', search: '',
        detailVisible: false, selected: null, detailSeries: null, detailLoading: false, detailError: '', detailSerial: 0,
        silenceDialog: false, silenceTarget: null, silenceDuration: 30, silenceCustom: false, silenceMinutes: 60, silenceComment: '', silenceBusy: false, silenceError: '',
        serial: 0, silenceBusyId: '',
      }),
      computed: {
        active() { return Array.isArray(this.report?.activeAlerts) ? this.report.activeAlerts : this.activeLocal },
        counts() { return this.report?.alertCounts || this.countsLocal || {} },
        silences() { return this.report?.silences || this.silencesLocal || [] },
        activeSignature() { return this.active.map(a => a.fingerprint + ':' + a.state).join('|') },
        activeFiltered() {
          const kw = this.search.trim().toLowerCase()
          return this.active.filter(a => {
            if (this.severity !== 'all' && a.severity !== this.severity) return false
            if (this.state !== 'all') {
              const st = a.state === 'active' ? 'firing' : a.state
              if (st !== this.state) return false
            }
            if (!kw) return true
            return [a.ruleName, a.name, a.object, a.summary, ...Object.values(a.labels || {})].join(' ').toLowerCase().includes(kw)
          })
        },
        historyItems() { return this.history?.items || [] },
        historyFiltered() {
          const kw = this.search.trim().toLowerCase()
          return this.historyItems.filter(a => {
            if (this.severity !== 'all' && a.severity !== this.severity) return false
            if (this.state !== 'all' && a.state !== this.state) return false
            if (!kw) return true
            return [a.ruleName, a.name, a.object, a.summary, ...Object.values(a.labels || {})].join(' ').toLowerCase().includes(kw)
          })
        },
        detailCharts() {
          if (!this.selected || !this.detailSeries?.series) return []
          const view = this.selected.__view
          const s = this.detailSeries.series
          if (view === 'pod') {
            return [
              { title: '容器 CPU', unit: 'm', series: chartSeries(s.cpu) },
              { title: '容器内存', unit: 'MiB', series: chartSeries(s.memory) },
            ]
          }
          if (view === 'pvc') {
            return [
              { title: 'PVC 使用率', unit: '%', series: chartSeries(s.usage, () => '使用率') },
              { title: '容量与已用', unit: 'MiB', series: [...chartSeries(s.used, () => '已用'), ...chartSeries(s.capacity, () => '容量')] },
              { title: 'inode 使用率', unit: '%', series: chartSeries(s.inode, () => 'inode') },
            ]
          }
          if (view === 'node') {
            return [
              { title: '节点 CPU', unit: '%', series: chartSeries(s.cpu, () => 'CPU') },
              { title: '节点内存', unit: '%', series: chartSeries(s.memory, () => '内存') },
              { title: '根分区磁盘', unit: '%', series: chartSeries(s.disk, () => '磁盘') },
              { title: '网络收发', unit: 'B/s', series: [...chartSeries(s.rx, () => '接收'), ...chartSeries(s.tx, () => '发送')] },
            ]
          }
          return [
            { title: '集群 CPU', unit: '%', series: chartSeries(s.cpu, () => 'CPU') },
            { title: '集群内存', unit: '%', series: chartSeries(s.memory, () => '内存') },
            { title: '集群磁盘', unit: '%', series: chartSeries(s.disk, () => '磁盘') },
          ]
        },
        selectedLabels() {
          const labels = this.selected?.labels || {}
          return Object.entries(labels).sort(([a], [b]) => a.localeCompare(b)).map(([k, v]) => ({ key: k, label: labelNames[k] || k, value: String(v) }))
        },
      },
      inject: ['refreshMonitor'],
      mounted() { this.loadHistory() },
      beforeUnmount() { this.serial++; this.detailSerial++ },
      watch: {
        report: { immediate: true, handler(report) {
          if (report?.view !== 'alerts') return
          this.loading = false
          this.error = report.alertError || report.error || ''
          if (report.activeAlerts) this.activeLocal = report.activeAlerts
          if (report.alertCounts) this.countsLocal = report.alertCounts
          if (report.silences) this.silencesLocal = report.silences
        } },
        activeSignature(v, old) { if (this.historyLoaded && old !== undefined && v !== old) this.loadHistory() },
        range: { handler() { if (this.detailVisible && this.selected) this.loadDetail(this.selected) } },
      },
      methods: {
        loadActive() { this.refreshMonitor() },
        async loadHistory() {
          this.historyLoading = true
          try {
            const data = await call(this.cluster, '/monitor/alerts', { view: 'history', limit: 300 })
            this.history = data.history || { available: false, items: [], note: '历史告警不可用' }
            this.historyLoaded = true
            this.historyError = ''
          } catch (e) { this.historyError = e.message; this.historyLoaded = true }
          finally { this.historyLoading = false }
        },
        refreshAll() { this.loadActive(); this.loadHistory(); },
        viewForAlert(a) {
          const l = a.labels || {}
          if (l.persistentvolumeclaim && l.namespace) return { view: 'pvc', namespace: l.namespace, persistentvolumeclaim: l.persistentvolumeclaim }
          if (l.pod && l.namespace) return { view: 'pod', namespace: l.namespace, pod: l.pod }
          if (l.node) return { view: 'node', node: l.node }
          if (l.namespace && !l.pod && !l.persistentvolumeclaim && !l.node) return { view: 'cluster' }
          return { view: 'cluster' }
        },
        async openAlert(a) {
          const view = this.viewForAlert(a)
          this.selected = { ...a, __view: view.view }
          this.detailVisible = true
          this.detailSeries = null
          this.detailError = ''
          this.loadDetail(this.selected)
        },
        async loadDetail(a) {
          const n = ++this.detailSerial
          const view = a.__view || this.viewForAlert(a).view
          const params = { view, ...rangeQuery(this.range) }
          if (view === 'pod') { params.namespace = a.labels.namespace; params.pod = a.labels.pod }
          else if (view === 'node') { params.node = a.labels.node }
          else if (view === 'pvc') { params.namespace = a.labels.namespace; params.persistentvolumeclaim = a.labels.persistentvolumeclaim }
          this.detailLoading = true
          try {
            const data = await call(this.cluster, '/monitor/series', params)
            if (n === this.detailSerial) this.detailSeries = data
          } catch (e) { if (n === this.detailSerial) this.detailError = e.message }
          finally { if (n === this.detailSerial) this.detailLoading = false }
        },
        openSilence(a) {
          this.silenceTarget = a
          this.silenceDuration = 30
          this.silenceCustom = false
          this.silenceMinutes = 60
          this.silenceComment = ''
          this.silenceError = ''
          this.silenceDialog = true
        },
        silenceMatchers(a) {
          const labels = a?.labels || {}
          const keys = ['alertname', 'node', 'namespace', 'pod', 'container', 'persistentvolumeclaim', 'deployment', 'statefulset', 'daemonset', 'job', 'instance']
          const list = []
          for (const key of keys) {
            if (labels[key]) list.push({ name: key, value: labels[key], isRegex: false, isEqual: true })
          }
          if (!list.length && labels.rule_id) list.push({ name: 'rule_id', value: labels.rule_id, isRegex: false, isEqual: true })
          return list
        },
        async submitSilence() {
          if (this.silenceBusy || !this.silenceTarget) return
          const minutes = this.silenceCustom ? Number(this.silenceMinutes) : Number(this.silenceDuration)
          if (!Number.isFinite(minutes) || minutes < 1) { this.silenceError = '请输入有效的静默时长（至少 1 分钟）'; return }
          this.silenceBusy = true; this.silenceError = ''
          try {
            const res = await call(this.cluster, '/monitor/alerts/silence', {}, 'post', {
              matchers: this.silenceMatchers(this.silenceTarget),
              durationMinutes: Math.round(minutes),
              comment: this.silenceComment.trim(),
            })
            this.silenceDialog = false
            ElMessage.success('已创建静默，至 ' + this.time(res.endsAt))
            this.loadActive()
          } catch (e) { this.silenceError = e.message }
          finally { this.silenceBusy = false }
        },
        async deleteSilence(s) {
          if (this.silenceBusyId) return
          try {
            await ElMessageBox.confirm('解除该静默后，匹配的告警会恢复通知。', '解除静默', { type: 'warning', confirmButtonText: '解除静默', cancelButtonText: '取消' })
          } catch { return }
          this.silenceBusyId = s.id
          try {
            await call(this.cluster, '/monitor/silences/' + encodeURIComponent(s.id), {}, 'delete')
            ElMessage.success('静默已解除')
            this.loadActive()
          } catch (e) { ElMessage.error(e.message) }
          finally { this.silenceBusyId = '' }
        },
        matcherText(m) { return `${m.name} ${m.isEqual ? '=' : '!='} ${m.isRegex ? '~' : ''} ${m.value}` },
        alertToneClass(a) { return this.sevTone(a.severity) },
      },
      template: `<div class="kmon-panel">
        <div class="kmon-panel-head">
          <div><h2>告警中心</h2><small>当前告警、静默与持久化历史（vmalert + Alertmanager）</small></div>
          <div class="kmon-tools">
            <el-select v-model="severity" size="small" style="width:110px">
              <el-option label="全部级别" value="all"/><el-option label="严重" value="critical"/>
              <el-option label="警告" value="warning"/><el-option label="提示" value="info"/>
            </el-select>
            <el-select v-model="state" size="small" style="width:120px">
              <el-option label="全部状态" value="all"/>
              <template v-if="tab === 'history'"><el-option label="已恢复" value="resolved"/><el-option label="触发中" value="firing"/></template>
              <template v-else><el-option label="触发中" value="firing"/><el-option label="已静默" value="silenced"/><el-option label="已抑制" value="inhibited"/></template>
            </el-select>
            <el-input v-model="search" clearable placeholder="搜索告警名称或对象" style="width:200px"/>
            <el-button @click="refreshAll" :loading="loading || historyLoading">刷新</el-button>
          </div>
        </div>
        <el-alert v-if="error" type="warning" :closable="false" :title="'告警状态读取提示：' + error" class="kmon-mb"/>
        <div class="kmon-mini-kpis">
          <div><small>当前告警</small><b :class="{ 'kmon-bad-text': (counts.total || 0) > 0 }">{{ counts.total ?? active.length }}</b><span>Alertmanager 活跃告警</span></div>
          <div><small>严重 / 警告</small><b>{{ (counts.critical || 0) + ' / ' + (counts.warning || 0) }}</b><span>按规则等级统计</span></div>
          <div><small>已静默</small><b>{{ counts.silenced ?? 0 }}</b><span>{{ silences.length }} 条静默记录</span></div>
          <div><small>历史记录</small><b>{{ historyItems.length }}</b><span>{{ history.available === false ? '适配器不可用' : '持久化在套件内' }}</span></div>
        </div>
        <div class="kmon-subtabs">
          <button type="button" :class="{on: tab === 'active'}" @click="tab='active'">当前告警 · {{ active.length }}</button>
          <button type="button" :class="{on: tab === 'history'}" @click="tab='history';state='all'">历史告警 · {{ historyItems.length }}</button>
          <button type="button" :class="{on: tab === 'silences'}" @click="tab='silences'">静默记录 · {{ silences.length }}</button>
        </div>
        <template v-if="tab === 'active'">
          <div v-if="loading && !active.length" class="kmon-skeleton"></div>
          <div v-else-if="!activeFiltered.length" class="kmon-empty-card"><h3>当前没有匹配的告警</h3><p>{{ active.length ? '调整筛选条件查看其他告警' : '集群当前运行正常，或告警规则尚未启用' }}</p></div>
          <div v-else class="kmon-alert-cards">
            <article v-for="a in activeFiltered" :key="a.fingerprint" class="kmon-alert-card" :class="alertToneClass(a)">
              <div class="kmon-alert-top">
                <span class="kmon-pill" :class="sevTone(a.severity)">{{ sevLabel(a.severity) }}</span>
                <b>{{ a.ruleName || a.name }}</b>
                <span class="kmon-pill" :class="stateTone(a.state === 'active' ? 'firing' : a.state)">{{ stateLabel(a.state) }}</span>
                <small class="kmon-alert-time">持续 {{ duration(a.durationSec) }}</small>
              </div>
              <div class="kmon-alert-body">
                <div><small>告警对象</small><b>{{ a.object }}</b></div>
                <div><small>当前值</small><b>{{ reading(a.currentValue ?? a.annotations?.value) }}</b></div>
                <div><small>阈值</small><b>{{ a.threshold || a.annotations?.threshold || '—' }}</b></div>
                <div><small>首次发生</small><b>{{ time(a.startsAt) }}</b></div>
              </div>
              <p v-if="a.description || a.annotations?.description" class="kmon-alert-desc">{{ a.description || a.annotations.description }}</p>
              <div class="kmon-alert-actions">
                <el-button size="small" @click="openAlert(a)">查看详情与趋势</el-button>
                <el-button size="small" type="warning" plain @click="openSilence(a)">静默</el-button>
              </div>
            </article>
          </div>
        </template>
        <template v-else-if="tab === 'history'">
          <el-alert v-if="history.available === false" type="info" :closable="false" :title="history.note || '告警历史暂不可用'" class="kmon-mb">
            <el-button size="small" @click="$emit('navigate','suite')">前往套件管理升级</el-button>
          </el-alert>
          <el-alert v-if="historyError" type="warning" :closable="false" :title="'历史告警读取失败：' + historyError" class="kmon-mb"/>
          <div v-if="historyLoading && !historyItems.length" class="kmon-skeleton"></div>
          <div v-else-if="!historyFiltered.length" class="kmon-empty-card"><h3>暂无历史告警记录</h3><p>告警触发与恢复记录会由套件内 notify-adapter 持久化。</p></div>
          <div v-else class="kmon-card">
            <div class="kmon-table-wrap kmon-table-tall">
              <table class="kmon-table">
                <thead><tr><th>告警</th><th>等级</th><th>对象</th><th>当前值 / 阈值</th><th>首次发生</th><th>最近更新</th><th>恢复时间</th><th>持续</th><th>通知</th><th></th></tr></thead>
                <tbody>
                  <tr v-for="a in historyFiltered" :key="a.fingerprint + a.startsAt">
                    <td><b>{{ a.ruleName || a.name }}</b><small class="kmon-sub">{{ a.summary }}</small></td>
                    <td><span class="kmon-pill" :class="sevTone(a.severity)">{{ sevLabel(a.severity) }}</span></td>
                    <td>{{ a.object }}</td>
                    <td>{{ reading(a.currentValue) }}<small class="kmon-sub"> / {{ a.threshold || '—' }}</small></td>
                    <td>{{ time(a.firstSeen || a.startsAt) }}</td><td>{{ time(a.lastSeen) }}</td>
                    <td>{{ a.resolvedAt ? time(a.resolvedAt) : '—' }}</td>
                    <td>{{ duration(a.durationSec) }}</td>
                    <td>
                      <span class="kmon-pill" :class="a.state === 'resolved' ? 'ok' : 'bad'">{{ stateLabel(a.state) }}</span>
                      <small class="kmon-sub">{{ a.notifyCount || 0 }} 条记录<template v-if="a.notifyFailed"> · {{ a.notifyFailed }} 失败</template></small>
                    </td>
                    <td><el-button link type="primary" @click="openAlert(a)">详情</el-button></td>
                  </tr>
                </tbody>
              </table>
            </div>
          </div>
        </template>
        <template v-else>
          <div v-if="!silences.length" class="kmon-empty-card"><h3>暂无静默记录</h3><p>可在当前告警卡片上点击「静默」，选择 30 分钟、1 小时、6 小时、24 小时或自定义时长。</p></div>
          <div v-else class="kmon-card">
            <div class="kmon-table-wrap">
              <table class="kmon-table">
                <thead><tr><th>状态</th><th>匹配条件</th><th>开始时间</th><th>结束时间</th><th>创建人</th><th>备注</th><th></th></tr></thead>
                <tbody>
                  <tr v-for="s in silences" :key="s.id">
                    <td><span class="kmon-pill" :class="s.state === 'active' ? 'warn' : s.state === 'expired' ? 'idle' : 'info'">{{ s.state === 'active' ? '生效中' : s.state === 'expired' ? '已过期' : s.state }}</span></td>
                    <td><span v-for="m in s.matchers || []" :key="m.name + m.value" class="kmon-matcher">{{ matcherText(m) }}</span></td>
                    <td>{{ time(s.startsAt) }}</td><td>{{ time(s.endsAt) }}</td><td>{{ s.createdBy || '—' }}</td><td>{{ s.comment || '—' }}</td>
                    <td><el-button link type="danger" :loading="silenceBusyId === s.id" :disabled="!!silenceBusyId" @click="deleteSilence(s)">解除静默</el-button></td>
                  </tr>
                </tbody>
              </table>
            </div>
          </div>
        </template>

        <el-dialog v-model="detailVisible" append-to-body class="kmon-dialog" width="min(880px,94vw)" :title="selected ? (selected.ruleName || selected.name || '告警详情') : '告警详情'">
          <div v-if="selected" class="kmon-alert-detail">
            <div class="kmon-alert-top">
              <span class="kmon-pill" :class="sevTone(selected.severity)">{{ sevLabel(selected.severity) }}</span>
              <span class="kmon-pill" :class="stateTone(selected.state === 'active' ? 'firing' : selected.state)">{{ stateLabel(selected.state) }}</span>
              <b>{{ selected.ruleName || selected.name }}</b>
            </div>
            <div class="kmon-alert-body">
              <div><small>告警对象</small><b>{{ selected.object }}</b></div>
              <div><small>当前值</small><b>{{ reading(selected.currentValue ?? selected.annotations?.value) }}</b></div>
              <div><small>阈值</small><b>{{ selected.threshold || selected.annotations?.threshold || '—' }}</b></div>
              <div><small>首次发生</small><b>{{ time(selected.firstSeen || selected.startsAt) }}</b></div>
              <div v-if="selected.resolvedAt"><small>恢复时间</small><b>{{ time(selected.resolvedAt) }}</b></div>
              <div><small>持续时长</small><b>{{ duration(selected.durationSec) }}</b></div>
            </div>
            <p v-if="selected.description || selected.annotations?.description" class="kmon-alert-desc">{{ selected.description || selected.annotations.description }}</p>
            <div v-if="selected.notifications?.length" class="kmon-card kmon-mb">
              <header><b>通知记录</b><small>{{ selected.notifications.length }} 条</small></header>
              <div class="kmon-rank-list">
                <div v-for="(n, i) in selected.notifications" :key="i">
                  <span class="kmon-pill" :class="n.status === 'success' ? 'ok' : 'bad'">{{ n.status === 'success' ? '成功' : '失败' }}</span>
                  <span class="kmon-rank-name">{{ n.channelName || n.channelId }}<small>{{ time(n.time) }}<template v-if="n.messageType==='interactive'"> · 飞书卡片</template><template v-if="n.error"> · {{ n.error }}</template></small></span>
                </div>
              </div>
            </div>
            <div class="kmon-card kmon-mb">
              <header><b>关联标签</b><small>用于定位对象与静默匹配</small></header>
              <div class="kmon-label-grid">
                <span v-for="l in selectedLabels" :key="l.key"><small>{{ l.label }}</small><b>{{ l.value }}</b></span>
              </div>
            </div>
            <div class="kmon-card kmon-mb">
              <header><b>异常时间附近监控趋势</b><small>{{ selected.__view === 'cluster' ? '集群级指标' : (selected.object || '关联资源') }}</small></header>
              <el-alert v-if="detailError" type="warning" :closable="false" :title="'趋势查询失败：' + detailError" class="kmon-mb"/>
              <div v-if="detailLoading" class="kmon-skeleton"></div>
              <div v-else-if="!detailCharts.length" class="kmon-empty-inline">该告警没有可关联的时序指标</div>
              <div v-else class="kmon-chart-grid kmon-grid-2">
                <div v-for="c in detailCharts" :key="c.title">
                  <small class="kmon-sub">{{ c.title }}</small>
                  <kube-line-chart :series="c.series" :unit="c.unit" :height="180"/>
                </div>
              </div>
            </div>
          </div>
          <template #footer>
            <el-button v-if="selected && selected.labels && tab === 'active'" type="warning" plain @click="openSilence(selected)">静默此告警</el-button>
            <el-button @click="detailVisible=false">关闭</el-button>
          </template>
        </el-dialog>

        <el-dialog v-model="silenceDialog" append-to-body class="kmon-dialog" width="min(560px,94vw)" title="静默告警">
          <div v-if="silenceTarget" class="kmon-form">
            <div class="kmon-note">将对以下标签匹配的告警创建静默（仅影响通知，不影响规则计算与告警历史）：</div>
            <div class="kmon-chip-row"><span v-for="m in silenceMatchers(silenceTarget)" :key="m.name" class="kmon-matcher">{{ matcherText(m) }}</span></div>
            <div class="kmon-silence-durations">
              <button type="button" v-for="d in [{v:30,l:'30 分钟'},{v:60,l:'1 小时'},{v:360,l:'6 小时'},{v:1440,l:'24 小时'}]" :key="d.v" :class="{on:!silenceCustom && silenceDuration === d.v}" @click="silenceCustom=false;silenceDuration=d.v">{{ d.l }}</button>
              <button type="button" :class="{on:silenceCustom}" @click="silenceCustom=true">自定义</button>
            </div>
            <div v-if="silenceCustom"><el-input-number v-model="silenceMinutes" :min="1" :max="43200" :precision="0"/> 分钟</div>
            <el-input v-model="silenceComment" placeholder="静默备注（可选，例如：计划内维护）" maxlength="200"/>
            <el-alert v-if="silenceError" type="error" :closable="false" :title="silenceError"/>
          </div>
          <template #footer>
            <el-button :disabled="silenceBusy" @click="silenceDialog=false">取消</el-button>
            <el-button type="warning" :loading="silenceBusy" @click="submitSilence">创建静默</el-button>
          </template>
        </el-dialog>
      </div>`,
    }

    const RulesManager = {
      mixins: [mixin],
      props: { cluster: Object, report: Object },
      emits: ['navigate'],
      data: () => ({
        loading: true, error: '', rules: [], catalog: [], channels: [], configured: true,
        search: '', targetFilter: 'all', severityFilter: 'all', stateFilter: 'all', selection: [], batchBusy: false,
        dialog: false, form: null, formError: '', saving: false, previewing: false, preview: null, previewError: '', reloadWarning: '',
        aiLoading: false, aiSaving: false, aiRunning: false, aiError: '',
        ai: {
          enabled: false, aiReady: false, aiError: '', running: false,
          lastRunAt: '', lastStatus: '', lastSummary: '', lastError: '', lastModel: '', lastDurationMs: 0,
          lastChanges: [], lastSkipped: [], lastReloadWarning: '', history: [],
        },
      }),
      computed: {
        channelMap() { return Object.fromEntries((this.channels || []).map(c => [c.id, c.name])) },
        aiBusy() { return this.aiRunning || !!this.ai?.running },
        aiStatusLabel() { return ({ changed: '已调整规则', no_changes: '无需调整', error: '分析失败' })[this.ai.lastStatus] || '尚未分析' },
        aiStatusTone() { return ({ changed: 'ok', no_changes: 'info', error: 'bad' })[this.ai.lastStatus] || 'idle' },
        reportAIStamp() {
          const a = this.report?.ruleAI
          return a ? [a.enabled, a.aiReady, a.running, a.lastRunAt, a.lastStatus, a.lastError].join('|') : ''
        },
        metricMap() { return Object.fromEntries((this.catalog || []).map(m => [m.key, m])) },
        currentMetric() { return this.form ? this.metricMap[this.form.metric] : null },
        filtered() {
          const kw = this.search.trim().toLowerCase()
          return this.rules.filter(r => {
            if (this.targetFilter !== 'all' && r.target !== this.targetFilter) return false
            if (this.severityFilter !== 'all' && r.severity !== this.severityFilter) return false
            if (this.stateFilter === 'enabled' && !r.enabled) return false
            if (this.stateFilter === 'disabled' && r.enabled) return false
            return !kw || [r.name, r.description, r.id, r.expr, this.metricMap[r.metric]?.name].join(' ').toLowerCase().includes(kw)
          })
        },
        targets() {
          return [{ key: 'cluster', name: '集群' }, { key: 'node', name: '节点' }, { key: 'pod', name: 'Pod' }, { key: 'pvc', name: 'PVC' }, { key: 'workload', name: '工作负载' }, { key: 'component', name: '套件组件' }]
        },
        targetLabel() { return k => ({ cluster: '集群', node: '节点', pod: 'Pod', pvc: 'PVC', workload: '工作负载', component: '套件组件' }[k] || k) },
        allChecked() { return this.filtered.length > 0 && this.filtered.every(r => this.selection.includes(r.id)) },
      },
      mounted() { this.load(); this.loadAI() },
      watch: {
        targetFilter() { this.selection = [] }, severityFilter() { this.selection = [] }, stateFilter() { this.selection = [] },
        reportAIStamp(v, old) {
          if (!v || v === old) return
          this.loadAI()
          this.load()
        },
      },
      methods: {
        async refresh() { this.load(); this.loadAI() },
        async loadAI() {
          this.aiLoading = true
          try {
            const data = await call(this.cluster, '/monitor/rules/ai')
            this.ai = { ...this.ai, ...data }
            this.aiError = ''
          } catch (e) { this.aiError = e.message }
          finally { this.aiLoading = false }
        },
        async toggleAI(enabled) {
          if (this.aiSaving) return
          this.aiSaving = true
          try {
            const data = await call(this.cluster, '/monitor/rules/ai/config', {}, 'post', { enabled: !!enabled })
            this.ai = { ...this.ai, ...data }
            ElMessage.success(enabled ? '已开启每小时 AI 规则优化' : '已关闭 AI 规则优化')
          } catch (e) {
            this.aiError = e.message
            ElMessage.error(e.message)
            await this.loadAI()
          } finally { this.aiSaving = false }
        },
        async runAI() {
          if (this.aiBusy) return
          this.aiRunning = true
          this.aiError = ''
          try {
            const data = await call(this.cluster, '/monitor/rules/ai/run', {}, 'post', {})
            this.ai = { ...this.ai, ...data }
            if (data.lastStatus === 'changed') {
              ElMessage.success(data.lastSummary || 'AI 已完成规则优化')
              await this.load()
            } else if (data.lastStatus === 'no_changes') {
              ElMessage.success(data.lastSummary || 'AI 分析完成，当前规则无需调整')
            } else {
              ElMessage.info(data.lastSummary || 'AI 分析完成')
            }
          } catch (e) {
            this.aiError = e.message
            ElMessage.error(e.message)
            await this.loadAI()
          } finally { this.aiRunning = false }
        },
        historyLabel(status) { return ({ changed: '已调整', no_changes: '无需调整', error: '失败' })[status] || '—' },
        historyTone(status) { return ({ changed: 'ok', no_changes: 'info', error: 'bad' })[status] || 'idle' },
        async load() {
          this.loading = true
          try {
            const data = await call(this.cluster, '/monitor/rules')
            this.rules = data.rules || []; this.catalog = data.catalog || []
            this.channels = data.channels || []; this.configured = data.configured !== false
            this.error = ''
          } catch (e) { this.error = e.message }
          finally { this.loading = false }
        },
        conditionText(r) {
          if (r.mode === 'expr') return r.expr
          const metric = this.metricMap[r.metric]
          return (metric?.name || r.metric || '指标') + ' ' + r.operator + ' ' + (r.threshold ?? '—') + (r.unit || '')
        },
        defaultForm() {
          const first = this.catalog.find(m => m.key === 'node-cpu-high') || this.catalog[0]
          return {
            id: '', name: '', description: '', target: first?.target || 'node', mode: 'visual', metric: first?.key || '',
            scope: 'cluster', namespace: '', node: '', workload: '', operator: first?.defaultOperator || '>',
            threshold: first?.defaultThreshold ?? 80, unit: first?.unit || '', for: first?.defaultFor || '5m',
            severity: first?.defaultSeverity || 'warning', channels: [], sendResolved: true, enabled: true, expr: '', builtin: false,
          }
        },
        openCreate() {
          this.form = this.defaultForm(); this.formError = ''; this.preview = null; this.previewError = ''; this.dialog = true
        },
        openEdit(rule) {
          this.form = { ...clone(rule), channels: [...(rule.channels || [])] }
          if (this.form.mode === 'expr' && this.form.threshold === undefined) this.form.threshold = null
          this.formError = ''; this.preview = null; this.previewError = ''; this.dialog = true
        },
        openCopy(rule) {
          this.form = { ...clone(rule), id: '', name: rule.name + ' 副本', builtin: false, channels: [...(rule.channels || [])] }
          this.formError = ''; this.preview = null; this.previewError = ''; this.dialog = true
        },
        applyMetricDefaults() {
          const m = this.currentMetric
          if (!m || !this.form) return
          this.form.target = m.target
          this.form.operator = m.defaultOperator
          this.form.threshold = m.defaultThreshold
          this.form.for = m.defaultFor
          this.form.severity = m.defaultSeverity
          this.form.unit = m.unit
          if (!this.form.name) this.form.name = m.defaultName
          if (!this.form.description) this.form.description = m.defaultDescription
        },
        payload() {
          if (!this.form) return {}
          const out = {
            ...this.form,
            channels: [...(this.form.channels || [])],
            threshold: this.form.mode === 'visual' ? Number(this.form.threshold) : (this.form.threshold === null || this.form.threshold === '' ? null : Number(this.form.threshold)),
          }
          if (this.form.mode === 'visual') out.expr = ''
          return out
        },
        async runPreview() {
          if (this.previewing || !this.form) return
          this.previewing = true; this.previewError = ''; this.preview = null
          try {
            const payload = this.payload()
            const unit = payload.unit || this.currentMetric?.unit || ''
            const res = await call(this.cluster, '/monitor/rules/preview', {}, 'post', payload)
            this.preview = {...res,unit}
          } catch (e) { this.previewError = e.message }
          finally { this.previewing = false }
        },
        async save() {
          if (this.saving || !this.form) return
          if (!this.form.name.trim()) { this.formError = '请填写规则名称'; return }
          if (this.form.mode === 'visual' && !this.form.metric) { this.formError = '请选择监控指标'; return }
          if (this.form.mode === 'expr' && !this.form.expr.trim()) { this.formError = '请填写自定义表达式'; return }
          if (this.form.mode === 'visual' && (this.form.threshold === null || this.form.threshold === '' || !Number.isFinite(Number(this.form.threshold)))) { this.formError = '请填写有效阈值'; return }
          if (this.form.scope === 'namespace' && !this.form.namespace.trim()) { this.formError = '请填写命名空间'; return }
          if (this.form.scope === 'node' && !this.form.node.trim()) { this.formError = '请填写节点名称'; return }
          if (this.form.scope === 'workload' && !this.form.workload.trim()) { this.formError = '请填写工作负载名称'; return }
          this.saving = true; this.formError = ''
          try {
            const res = await call(this.cluster, '/monitor/rules', {}, 'post', this.payload())
            this.reloadWarning = res.reloadWarning || ''
            this.dialog = false
            if (this.reloadWarning) ElMessage.warning(this.reloadWarning)
            else ElMessage.success('告警规则已保存并重载')
            await this.load()
          } catch (e) { this.formError = e.message }
          finally { this.saving = false }
        },
        async toggle(rule) {
          try {
            const res = await call(this.cluster, '/monitor/rules/batch', {}, 'post', { action: rule.enabled ? 'disable' : 'enable', ids: [rule.id] })
            if (res.reloadWarning) ElMessage.warning(res.reloadWarning)
            await this.load()
          } catch (e) { ElMessage.error(e.message) }
        },
        async remove(rule) {
          try {
            await ElMessageBox.confirm('删除告警规则「' + rule.name + '」后，vmalert 将不再评估该规则；已有告警历史仍会保留。', '删除告警规则', { type: 'warning', confirmButtonText: '删除', cancelButtonText: '取消' })
          } catch { return }
          try {
            const res = await call(this.cluster, '/monitor/rules/' + encodeURIComponent(rule.id), {}, 'delete')
            if (res.reloadWarning) ElMessage.warning(res.reloadWarning)
            else ElMessage.success('规则已删除')
            await this.load()
          } catch (e) { ElMessage.error(e.message) }
        },
        toggleAll(e) { this.selection = e.target.checked ? this.filtered.map(r => r.id) : [] },
        toggleOne(id, e) {
          if (e.target.checked) { if (!this.selection.includes(id)) this.selection.push(id) }
          else this.selection = this.selection.filter(x => x !== id)
        },
        async batch(action) {
          if (this.batchBusy || !this.selection.length) return
          if (action === 'delete') {
            try {
              await ElMessageBox.confirm('确认删除选中的 ' + this.selection.length + ' 条告警规则？', '批量删除', { type: 'warning', confirmButtonText: '删除', cancelButtonText: '取消' })
            } catch { return }
          }
          this.batchBusy = true
          try {
            const res = await call(this.cluster, '/monitor/rules/batch', {}, 'post', { action, ids: this.selection.slice() })
            if (res.reloadWarning) ElMessage.warning(res.reloadWarning)
            else ElMessage.success('已处理 ' + res.changed + ' 条规则')
            this.selection = []
            await this.load()
          } catch (e) { ElMessage.error(e.message) }
          finally { this.batchBusy = false }
        },
        channelNames(list) {
          if (!list || !list.length) return '按渠道规则关联'
          return list.map(id => this.channelMap[id] || id).join('、')
        },
        ruleForLabel(r) { return r.mode === 'expr' ? '高级表达式' : (this.metricMap[r.metric]?.name || r.metric) },
        scopeText(r) {
          if (r.scope === 'namespace') return '命名空间 ' + r.namespace
          if (r.scope === 'node') return '节点 ' + r.node
          if (r.scope === 'workload') return '工作负载 ' + (r.namespace ? r.namespace + '/' : '') + r.workload
          return '集群范围'
        },
      },
      template: `<div class="kmon-panel kmon-panel-fill">
        <div class="kmon-panel-head">
          <div><h2>告警规则</h2><small>可视化配置阈值，支持高级 PromQL/MetricsQL 表达式</small></div>
          <div class="kmon-tools">
            <el-input v-model="search" clearable placeholder="搜索名称、表达式或指标" style="width:220px"/>
            <el-select v-model="targetFilter" size="small" style="width:120px">
              <el-option label="全部对象" value="all"/><el-option v-for="t in targets" :key="t.key" :label="t.name" :value="t.key"/>
            </el-select>
            <el-select v-model="severityFilter" size="small" style="width:110px">
              <el-option label="全部级别" value="all"/><el-option label="严重" value="critical"/><el-option label="警告" value="warning"/><el-option label="提示" value="info"/>
            </el-select>
            <el-select v-model="stateFilter" size="small" style="width:110px">
              <el-option label="全部状态" value="all"/><el-option label="已启用" value="enabled"/><el-option label="已禁用" value="disabled"/>
            </el-select>
            <el-button type="primary" @click="openCreate">＋ 新增规则</el-button>
            <el-button @click="refresh" :loading="loading || aiLoading">刷新</el-button>
          </div>
        </div>
        <el-alert v-if="error" type="error" :closable="false" :title="'告警规则加载失败：' + error" class="kmon-mb"/>
        <el-alert v-if="!configured && !loading" type="info" :closable="false" class="kmon-mb" title="套件升级后才会启用 vmalert 规则计算；当前展示内置默认规则，保存后会创建受管 ConfigMap alert-rules。">
          <el-button size="small" @click="$emit('navigate','suite')">前往套件管理升级</el-button>
        </el-alert>
        <div class="kmon-card kmon-ai-card">
          <div class="kmon-ai-head">
            <div class="kmon-ai-intro">
              <div class="kmon-ai-title"><b>AI 规则优化</b><span class="kmon-pill info">每小时</span></div>
              <small>桌面程序运行期间每小时分析最近 7 天指标与当前告警，自动调整阈值、持续时间、等级或补齐缺失规则；变更需通过 MetricsQL 校验后自动生效，不删除、不禁用规则。</small>
            </div>
            <div class="kmon-ai-controls">
              <span class="kmon-ai-toggle"><span>每小时自动优化</span><el-switch :model-value="ai.enabled" :disabled="aiSaving || (!ai.aiReady && !ai.enabled)" :loading="aiSaving" @change="toggleAI"/></span>
              <el-button size="small" type="primary" plain :disabled="!ai.aiReady || aiBusy" :loading="aiBusy" @click="runAI">立即分析</el-button>
            </div>
          </div>
          <el-alert v-if="!ai.aiReady" type="warning" :closable="false" class="kmon-ai-alert" :title="ai.aiError ? 'AI 模型不可用：' + ai.aiError : '尚未启用 AI 模型：请先到「设置 → AI 接入」配置并启用模型。'"/>
          <el-alert v-if="aiError" type="error" :closable="false" class="kmon-ai-alert" :title="'AI 规则状态加载失败：' + aiError"/>
          <div v-if="ai.lastRunAt" class="kmon-ai-status">
            <div class="kmon-ai-run-line">
              <span class="kmon-pill" :class="aiStatusTone">{{ aiStatusLabel }}</span>
              <small>最近分析 {{ time(ai.lastRunAt) }}<template v-if="ai.lastModel"> · {{ ai.lastModel }}</template><template v-if="ai.lastDurationMs"> · 耗时 {{ (ai.lastDurationMs / 1000).toFixed(1) }}s</template></small>
              <span v-if="ai.running" class="kmon-pill info">分析中</span>
            </div>
            <p v-if="ai.lastSummary" class="kmon-ai-summary">{{ ai.lastSummary }}</p>
            <p v-if="ai.lastError" class="kmon-ai-error">{{ ai.lastError }}</p>
            <ul v-if="ai.lastChanges?.length" class="kmon-ai-changes">
              <li v-for="(c, i) in ai.lastChanges" :key="i">
                <span class="kmon-pill" :class="c.action === 'create' ? 'ok' : 'info'">{{ c.action === 'create' ? '新增' : '调整' }}</span>
                <b>{{ c.ruleName }}</b>
                <span class="kmon-ai-diff"><template v-if="c.before">{{ c.before }} → </template>{{ c.after }}</span>
                <small v-if="c.reason">{{ c.reason }}</small>
              </li>
            </ul>
            <el-alert v-if="ai.lastReloadWarning" type="warning" :closable="false" class="kmon-ai-alert" :title="ai.lastReloadWarning"/>
            <details v-if="ai.lastSkipped?.length" class="kmon-hint kmon-ai-more">
              <summary>有 {{ ai.lastSkipped.length }} 项 AI 建议未执行</summary>
              <div class="kmon-note-list kmon-ai-skip-list"><div v-for="(s, i) in ai.lastSkipped" :key="i">{{ s }}</div></div>
            </details>
            <details v-if="ai.history?.length > 1" class="kmon-hint kmon-ai-more">
              <summary>历史分析记录（最近 {{ ai.history.length }} 次）</summary>
              <div class="kmon-ai-history">
                <div v-for="(h, i) in ai.history" :key="i" class="kmon-ai-history-item">
                  <span class="kmon-pill" :class="historyTone(h.status)">{{ historyLabel(h.status) }}</span>
                  <small>{{ time(h.at) }}<template v-if="h.model"> · {{ h.model }}</template></small>
                  <span>{{ h.summary || h.error || '—' }}</span>
                </div>
              </div>
            </details>
          </div>
          <div v-else class="kmon-ai-empty">{{ ai.enabled ? '已开启每小时自动优化；首次分析将在后台尽快执行，也可立即点击「立即分析」。' : '尚未开启自动优化。开启后每小时自动分析一次，也可随时手动触发。' }}</div>
        </div>
        <div class="kmon-batch-bar">
          <span>共 {{ filtered.length }} 条规则<template v-if="selection.length"> · 已选 {{ selection.length }} 条</template></span>
          <template v-if="selection.length">
            <el-button size="small" :disabled="batchBusy" @click="batch('enable')">批量启用</el-button>
            <el-button size="small" :disabled="batchBusy" @click="batch('disable')">批量禁用</el-button>
            <el-button size="small" type="danger" plain :disabled="batchBusy" @click="batch('delete')">批量删除</el-button>
          </template>
        </div>
        <div v-if="loading && !rules.length" class="kmon-skeleton"></div>
        <div v-else-if="!filtered.length" class="kmon-empty-card kmon-empty-fill"><h3>没有匹配的告警规则</h3><p>{{ rules.length ? '调整筛选条件查看其他规则' : '点击右上角新增规则' }}</p></div>
        <div v-else class="kmon-card kmon-rules-card">
          <div class="kmon-table-wrap kmon-rule-table-wrap">
            <table class="kmon-table kmon-rule-table">
              <thead><tr>
                <th style="width:34px"><input type="checkbox" :checked="allChecked" @change="toggleAll"/></th>
                <th>规则名称</th><th>监控对象 / 范围</th><th>条件</th><th>持续</th><th>等级</th><th>通知渠道</th><th>启用</th><th>操作</th>
              </tr></thead>
              <tbody>
                <tr v-for="r in filtered" :key="r.id" :class="{disabled: !r.enabled}">
                  <td><input type="checkbox" :checked="selection.includes(r.id)" @change="toggleOne(r.id, $event)"/></td>
                  <td><b>{{ r.name }}</b><span v-if="r.builtin" class="kmon-pill idle kmon-ml">内置</span><span v-if="r.source === 'ai'" class="kmon-pill purple kmon-ml">AI</span><span v-if="r.mode === 'expr'" class="kmon-pill purple kmon-ml">高级</span><small class="kmon-sub">{{ r.description || r.id }}</small></td>
                  <td>{{ targetLabel(r.target) }}<small class="kmon-sub">{{ scopeText(r) }}</small></td>
                  <td><code class="kmon-expr" :data-infra-value="r.expr">{{ conditionText(r) }}</code></td>
                  <td>{{ r.for && r.for !== '0s' ? r.for : '立即' }}</td>
                  <td><span class="kmon-pill" :class="sevTone(r.severity)">{{ sevLabel(r.severity) }}</span></td>
                  <td>{{ channelNames(r.channels) }}</td>
                  <td><el-switch :model-value="r.enabled" @change="toggle(r)"/></td>
                  <td class="kmon-row-actions">
                    <el-button link type="primary" @click="openEdit(r)">编辑</el-button>
                    <el-button link @click="openCopy(r)">复制</el-button>
                    <el-button link type="danger" @click="remove(r)">删除</el-button>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>

        <el-dialog v-model="dialog" append-to-body class="kmon-dialog kmon-rule-dialog" width="min(820px,94vw)" :title="form?.id ? '编辑告警规则' : '新增告警规则'">
          <div v-if="form" class="kmon-form kmon-rule-form">
            <div class="kmon-form-grid">
              <label>规则名称<el-input v-model="form.name" placeholder="例如：节点 CPU 使用率过高" maxlength="80"/></label>
              <label>监控对象<el-select v-model="form.target"><el-option v-for="t in targets" :key="t.key" :label="t.name" :value="t.key"/></el-select></label>
              <label>告警等级<el-select v-model="form.severity"><el-option label="严重 critical" value="critical"/><el-option label="警告 warning" value="warning"/><el-option label="提示 info" value="info"/></el-select></label>
              <label>持续时间<el-select v-model="form.for" filterable allow-create default-first-option placeholder="例如 5m"><el-option v-for="d in ['0s','1m','2m','5m','10m','30m','1h']" :key="d" :label="d === '0s' ? '立即触发' : d" :value="d"/></el-select></label>
            </div>
            <label>说明<el-input v-model="form.description" placeholder="告警触发时的说明与排障建议" maxlength="500"/></label>
            <div class="kmon-form-inline">
              <el-checkbox v-model="form.enabled">启用规则</el-checkbox>
              <el-checkbox v-model="form.sendResolved">恢复后发送通知</el-checkbox>
            </div>
            <div class="kmon-mode-row">
              <el-radio-group v-model="form.mode" size="small">
                <el-radio-button label="visual">可视化配置</el-radio-button>
                <el-radio-button label="expr">高级 PromQL / MetricsQL</el-radio-button>
              </el-radio-group>
            </div>
            <template v-if="form.mode === 'visual'">
              <div class="kmon-form-grid">
                <label>监控指标
                  <el-select v-model="form.metric" filterable @change="applyMetricDefaults">
                    <el-option v-for="m in catalog" :key="m.key" :label="m.name + '（' + targetLabel(m.target) + (m.unit ? ' · ' + m.unit : '') + '）'" :value="m.key"/>
                  </el-select>
                </label>
                <label>作用范围
                  <el-select v-model="form.scope">
                    <el-option label="集群范围" value="cluster"/><el-option label="命名空间" value="namespace"/>
                    <el-option label="节点" value="node"/><el-option label="工作负载" value="workload"/>
                  </el-select>
                </label>
                <label v-if="form.scope === 'namespace' || form.scope === 'workload'">命名空间<el-input v-model="form.namespace" placeholder="例如 default" :disabled="form.scope === 'namespace' && !form.namespace"/></label>
                <label v-if="form.scope === 'node'">节点<el-input v-model="form.node" placeholder="节点名称"/></label>
                <label v-if="form.scope === 'workload'">工作负载<el-input v-model="form.workload" placeholder="Pod 名称前缀，如 demo-app"/></label>
                <label>比较运算符
                  <el-select v-model="form.operator"><el-option v-for="op in ['>','>=','<','<=','==','!=']" :key="op" :label="op" :value="op"/></el-select>
                </label>
                <label>阈值<el-input-number v-model="form.threshold" :precision="3" :step="1" controls-position="right"/></label>
                <label>单位<el-input v-model="form.unit" placeholder="如 %、B/s、MiB"/></label>
              </div>
              <div v-if="currentMetric" class="kmon-note">{{ currentMetric.description }}</div>
              <div v-else class="kmon-note">选择指标后会自动填充默认阈值与持续时间，可按需修改。</div>
            </template>
            <template v-else>
              <label>PromQL / MetricsQL 表达式
                <el-input v-model="form.expr" type="textarea" :rows="6" spellcheck="false" placeholder='例如：100 * (1 - avg by(node)(rate(node_cpu_seconds_total{job="node-exporter",mode="idle"}[2m]))) > 85'/>
              </label>
              <label v-if="!form.builtin && form.unit !== undefined">展示单位<el-input v-model="form.unit" placeholder="用于界面展示与通知模板，如 %"/></label>
              <div class="kmon-note">高级模式表达式需自行包含比较条件；保存前会通过 VictoriaMetrics 校验。阈值与比较运算符在高级模式下仅用于说明与通知展示。</div>
            </template>
            <label>通知渠道
              <el-select v-model="form.channels" multiple clearable placeholder="留空表示由通知渠道的规则关联决定">
                <el-option v-for="c in channels" :key="c.id" :label="c.name + '（' + c.type + '）'" :value="c.id"/>
              </el-select>
            </label>
            <div class="kmon-preview-box">
              <div class="kmon-preview-head">
                <b>表达式校验与命中预览</b>
                <el-button size="small" :loading="previewing" @click="runPreview">校验并预览</el-button>
              </div>
              <el-alert v-if="previewError" type="error" :closable="false" :title="previewError"/>
              <template v-else-if="preview">
                <code class="kmon-expr-block">{{ preview.expr }}</code>
                <div class="kmon-sub">当前命中 {{ preview.count }} 个对象<template v-if="preview.truncated">（仅显示前 {{ preview.series.length }} 项）</template></div>
                <div class="kmon-table-wrap kmon-preview-table">
                  <table class="kmon-table">
                    <thead><tr><th>命中对象</th><th>当前值</th></tr></thead>
                    <tbody>
                      <tr v-for="(s, i) in preview.series" :key="i"><td>{{ s.object }}</td><td>{{ s.value==null?s.display:fmtUnit(s.value,preview.unit,2) }}</td></tr>
                      <tr v-if="!preview.series.length"><td colspan="2" class="kmon-empty-cell">当前没有命中对象（规则可以正常保存）</td></tr>
                    </tbody>
                  </table>
                </div>
              </template>
              <div v-else class="kmon-empty-inline">点击「校验并预览」查看表达式与当前命中对象，不需要编写 PromQL</div>
            </div>
            <el-alert v-if="formError" type="error" :closable="false" :title="formError"/>
          </div>
          <template #footer>
            <el-button :disabled="saving" @click="dialog=false">取消</el-button>
            <el-button :loading="previewing" @click="runPreview">校验预览</el-button>
            <el-button type="primary" :loading="saving" @click="save">保存规则</el-button>
          </template>
        </el-dialog>
      </div>`,
    }

    const NotifyCenter = {
      mixins: [mixin],
      props: { cluster: Object },
      emits: ['navigate', 'check-adapter'],
      data: () => ({
        loading: true, error: '', channels: [], notifications: [], notificationsAvailable: true, notificationsNote: '', feishuPreview: null, feishuCardsReady: false,
        rules: [], dialog: false, form: null, formError: '', saving: false, testingId: '', testingNew: false,
        notifyStatus: 'all', notifyChannel: 'all', notifySearch: '', serial: 0,
      }),
      computed: {
        ruleMap() { return Object.fromEntries((this.rules || []).map(r => [r.id, r])) },
        hasFeishu() {
          return this.channels.some(c => c.type === 'feishu') || this.notifications.some(n => n.channelType === 'feishu')
        },
        feishuHint() {
          if (this.loading) return ''
          if (!this.notificationsAvailable) return '无法确认集群是否支持飞书卡片，请检查 notify-adapter 的运行状态。'
          if (!this.feishuCardsReady) return '集群通知适配器尚未更新，实际告警可能与折叠卡片预览不同。请在「套件管理 → 增量升级 → 配置与脚本」更新 notify-adapter。'
          return ''
        },
        failedCount() { return this.notifications.filter(n => n.status === 'failed').length },
        filteredNotifications() {
          const kw = this.notifySearch.trim().toLowerCase()
          return this.notifications.filter(n => {
            if (this.notifyStatus !== 'all' && n.status !== this.notifyStatus) return false
            if (this.notifyChannel !== 'all' && n.channelId !== this.notifyChannel) return false
            return !kw || [n.title, n.ruleName, n.channelName, n.object, n.error, ...(n.members || []).map(m => m.object)].join(' ').toLowerCase().includes(kw)
          })
        },
        defaultName(){
          if(!this.form)return ''
          const base=channelTypeLabel(this.form.type)
          const names=new Set(this.channels.filter(c=>c.id!==this.form.id).map(c=>c.name))
          let name=base
          for(let i=2;names.has(name);i++)name=base+' '+i
          return name
        },
        hookHint(){
          return {dingtalk:'https://oapi.dingtalk.com/robot/send?access_token=…',wecom:'https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=…',feishu:'https://open.feishu.cn/open-apis/bot/v2/hook/…',webhook:'https://example.com/webhook'}[this.form?.type]
        },
      },
      mounted() { this.load() },
      beforeUnmount() { this.serial++ },
      methods: {
        typeLabel: channelTypeLabel,
        async load() {
          const n = ++this.serial
          this.loading = true
          const results = await Promise.allSettled([
            call(this.cluster, '/monitor/channels'),
            call(this.cluster, '/monitor/notifications', { limit: 200 }),
            call(this.cluster, '/monitor/rules'),
          ])
          if (n !== this.serial) return
          if (results[0].status === 'fulfilled') {
            this.error = ''
            this.channels = results[0].value.channels || []
            this.feishuPreview = results[0].value.feishuPreview
          }
          else this.error = results[0].reason?.message || '读取通知渠道失败'
          if (results[1].status === 'fulfilled') {
            this.feishuCardsReady = results[1].value.feishuCardsReady === true
            this.notifications = [...(results[1].value.items || [])].reverse().sort((a,b) => Date.parse(b.time) - Date.parse(a.time))
            this.notificationsAvailable = results[1].value.available !== false
            this.notificationsNote = results[1].value.note || ''
          } else { this.notifications = []; this.notificationsAvailable = false; this.feishuCardsReady = false }
          if (results[2].status === 'fulfilled') this.rules = results[2].value.rules || []
          this.loading = false
        },
        blankForm() {
          return {
            id: '', name: '', type: 'dingtalk', enabled: true, minSeverity: 'warning', ruleIds: [], timeStart: '00:00', timeEnd: '23:59',
            repeatMinutes: 60, sendResolved: true, retries: 1, template: '', webhook: '', secret: '',
            smtpHost: '', smtpPort: 587, smtpUser: '', smtpPass: '', from: '', toText: '', useTLS: true,
            hasWebhook: false, hasSecret: false, hasSmtpPass: false, webhookMasked: '',
          }
        },
        pickChannel(type){
          if(this.form.id || this.form.type===type)return
          this.form.type=type
          this.form.webhook='';this.form.secret='';this.formError=''
        },
        openCreate() {
          this.form = this.blankForm(); this.formError = ''; this.dialog = true
        },
        openEdit(ch) {
          this.form = {
            ...clone(ch),
            ruleIds: [...(ch.ruleIds || [])],
            toText: (ch.to || []).join('\n'),
            webhook: '', secret: '', smtpPass: '',
          }
          this.formError = ''; this.dialog = true
        },
        toList(text) {
          return String(text || '').split(/[\n,;，；]+/).map(s => s.trim()).filter(Boolean)
        },
        buildPayload(source) {
          const f = source || this.form
          const out = {
            id: f.id || '', name: (f.name || '').trim() || this.defaultName, type: f.type, enabled: !!f.enabled, minSeverity: f.minSeverity || 'warning',
            ruleIds: [...(f.ruleIds || [])], timeStart: f.timeStart || '00:00', timeEnd: f.timeEnd || '23:59',
            repeatMinutes: Number(f.repeatMinutes) || 60, sendResolved: !!f.sendResolved, template: f.template || '', retries: Number(f.retries) || 0,
            useTLS: !!f.useTLS,
          }
          if (f.type === 'email') {
            out.smtpHost = (f.smtpHost || '').trim(); out.smtpPort = Number(f.smtpPort) || 587
            out.smtpUser = f.smtpUser || ''; out.from = (f.from || '').trim(); out.to = this.toList(f.toText)
            if (f.smtpPass) out.smtpPass = f.smtpPass
          } else {
            if (f.webhook) out.webhook = f.webhook.trim()
            if (f.secret) out.secret = f.secret
          }
          return out
        },
        channelPayloadFromView(ch, patch = {}) {
          const base = {
            id: ch.id, name: ch.name, type: ch.type, enabled: ch.enabled, minSeverity: ch.minSeverity, ruleIds: ch.ruleIds || [],
            timeStart: ch.timeStart, timeEnd: ch.timeEnd, repeatMinutes: ch.repeatMinutes, sendResolved: ch.sendResolved,
            template: ch.template || '', retries: ch.retries, useTLS: ch.useTLS,
            smtpHost: ch.smtpHost, smtpPort: ch.smtpPort, smtpUser: ch.smtpUser, from: ch.from, to: ch.to || [],
          }
          return { ...base, ...patch }
        },
        async save() {
          if (this.saving || !this.form) return
          if (this.form.type === 'email') {
            if (!this.form.smtpHost.trim()) { this.formError = '请填写 SMTP 服务器'; return }
            if (!this.form.from.trim()) { this.formError = '请填写发件人邮箱'; return }
            if (!this.toList(this.form.toText).length) { this.formError = '请填写至少一个收件人邮箱'; return }
          } else if (!this.form.id && !this.form.webhook.trim()) {
            this.formError = '请填写 Webhook 地址'; return
          }
          this.saving = true; this.formError = ''
          try {
            await call(this.cluster, '/monitor/channels', {}, 'post', this.buildPayload())
            this.dialog = false
            ElMessage.success(this.form.id ? '通知渠道已更新' : '通知渠道已创建')
            await this.load()
          } catch (e) { this.formError = e.message }
          finally { this.saving = false }
        },
        async toggle(ch) {
          try {
            await call(this.cluster, '/monitor/channels', {}, 'post', this.channelPayloadFromView(ch, { enabled: !ch.enabled }))
            await this.load()
          } catch (e) { ElMessage.error(e.message) }
        },
        async test(ch) {
          if (this.testingId) return
          this.testingId = ch.id
          try {
            const res = await call(this.cluster, '/monitor/channels/test', {}, 'post', this.channelPayloadFromView(ch))
            ElMessage.success(res.message || '测试通知已发送')
          } catch (e) { ElMessage.error(e.message) }
          finally { this.testingId = '' }
        },
        async testForm() {
          if (this.testingNew || !this.form) return
          if (this.form.type!=='email' && !this.form.hasWebhook && !this.form.webhook.trim()) {this.formError='请填写 Webhook 地址';return}
          this.testingNew = true; this.formError = ''
          try {
            const res = await call(this.cluster, '/monitor/channels/test', {}, 'post', this.buildPayload())
            ElMessage.success(res.message || '测试通知已发送')
          } catch (e) { this.formError = e.message }
          finally { this.testingNew = false }
        },
        async remove(ch) {
          try {
            await ElMessageBox.confirm('删除通知渠道「' + ch.name + '」后，相关告警将不再通过该渠道发送。', '删除通知渠道', { type: 'warning', confirmButtonText: '删除', cancelButtonText: '取消' })
          } catch { return }
          try {
            await call(this.cluster, '/monitor/channels/' + encodeURIComponent(ch.id), {}, 'delete')
            ElMessage.success('通知渠道已删除')
            await this.load()
          } catch (e) { ElMessage.error(e.message) }
        },
        ruleNames(ids) {
          if (!ids || !ids.length) return '全部规则（由规则选择渠道）'
          return ids.map(id => this.ruleMap[id]?.name || id).join('、')
        },
        typeTone(t) { return ({ dingtalk: 'info', wecom: 'ok', feishu: 'purple', email: 'warn', webhook: 'idle' }[t] || 'idle') },
      },
      template: `<div class="kmon-panel">
        <div class="kmon-panel-head">
          <div><h2>通知渠道</h2><small>已启用 {{ channels.filter(c => c.enabled).length }} / {{ channels.length }} 个渠道 · 凭据保存在集群 Secret 中</small></div>
          <div class="kmon-tools">
            <el-button type="primary" @click="openCreate">＋ 新增渠道</el-button>
            <el-button @click="load" :loading="loading">刷新</el-button>
          </div>
        </div>
        <el-alert v-if="error" type="error" :closable="false" :title="'通知渠道加载失败：' + error" class="kmon-mb"/>
        <el-alert v-if="feishuHint && hasFeishu" type="warning" :closable="false" :title="feishuHint" class="kmon-mb">
          桌面测试只验证机器人地址和卡片格式。
          <el-button v-if="notificationsAvailable" link type="primary" @click="$emit('check-adapter')">检查通知适配器升级 →</el-button>
          <el-button v-else link type="primary" @click="$emit('navigate','suite')">查看套件状态 →</el-button>
        </el-alert>
        <div v-if="loading && !channels.length" class="kmon-skeleton-grid"><div v-for="i in 3" :key="i" class="kmon-skeleton"></div></div>
        <div v-else-if="!channels.length" class="kmon-empty-card">
          <h3>尚未配置通知渠道</h3>
          <p>告警仍会在集群内评估并记录历史；配置渠道后即可接收钉钉、企业微信、飞书、邮件或 Webhook 通知。</p>
          <el-button type="primary" @click="openCreate">新增通知渠道</el-button>
        </div>
        <div v-else class="kmon-channel-grid">
          <article v-for="ch in channels" :key="ch.id" class="kmon-channel-card" :class="{disabled: !ch.enabled}">
            <header>
              <div class="nc-identity">
                <span class="kmon-pill" :class="typeTone(ch.type)">{{ typeLabel(ch.type) }}</span>
                <b v-if="ch.name !== typeLabel(ch.type)" :data-infra-value="ch.name">{{ ch.name }}</b>
                <small>{{ ch.enabled ? '已启用' : '已停用' }}</small>
                <el-switch :aria-label="ch.name" :model-value="ch.enabled" @change="toggle(ch)"/>
              </div>
              <div class="nc-target" v-if="ch.type === 'email'">{{ ch.smtpHost }}:{{ ch.smtpPort }} · {{ ch.from }} → {{ (ch.to || []).join(', ') }} {{ ch.hasSmtpPass ? '· 凭据已保存' : '' }}</div>
              <div class="nc-target" v-else>{{ ch.webhookMasked || '未配置 Webhook' }}<template v-if="['feishu','dingtalk'].includes(ch.type)"> · {{ ch.hasSecret ? '已加签' : '未加签' }}</template></div>
              <small v-if="ch.legacyFeishu" class="kmon-bad-text">旧版机器人仅支持文本，请编辑渠道并换用 v2 Webhook。</small>
              <small v-else-if="ch.type === 'feishu' && feishuCardsReady && !loading">集群已支持飞书卡片 · {{ ch.template ? '自定义模板逐条发送' : '同批同规则合并，触发与恢复分开' }}</small>
              <small v-else-if="ch.template">自定义模板 · 逐条发送</small>
            </header>
            <div class="kmon-channel-meta">
              <div><small>最低等级</small><b>{{ sevLabel(ch.minSeverity) }}</b></div>
              <div><small>通知时间段</small><b>{{ ch.timeStart }} - {{ ch.timeEnd }}</b></div>
              <div><small>重复间隔</small><b>{{ ch.repeatMinutes }} 分钟</b></div>
              <div><small>失败重试</small><b>{{ ch.retries }} 次</b></div>
              <div><small>恢复通知</small><b>{{ ch.sendResolved ? '发送' : '不发送' }}</b></div>
              <div><small>规则关联</small><b :data-infra-value="ruleNames(ch.ruleIds)">{{ ch.ruleIds?.length ? ch.ruleIds.length+' 条规则' : '全部规则' }}</b></div>
            </div>
            <footer>
              <el-button size="small" type="primary" plain :loading="testingId === ch.id" :disabled="!!testingId || ch.legacyFeishu" @click="test(ch)">{{ ch.type==='feishu' ? '桌面测试卡片' : '测试发送' }}</el-button>
              <el-button size="small" @click="openEdit(ch)">编辑</el-button>
              <el-button size="small" type="danger" plain @click="remove(ch)">删除</el-button>
            </footer>
          </article>
        </div>

        <section class="kmon-card nc-history">
          <div class="kmon-panel-head">
            <div class="nc-total">
              <h3>发送记录</h3>
              <span>最近 {{ notifications.length }} 条</span>
              <button v-for="opt in ['success','failed']" :key="opt" :class="opt" :aria-pressed="notifyStatus===opt" @click="notifyStatus=notifyStatus===opt?'all':opt">{{ opt==='success'?'成功 '+(notifications.length-failedCount):'失败 '+failedCount }}</button>
            </div>
            <div class="kmon-tools">
              <el-input v-model="notifySearch" clearable placeholder="搜索规则、Pod、渠道或错误" style="width:225px"/>
              <el-select v-model="notifyStatus" style="width:115px"><el-option label="全部状态" value="all"/><el-option label="成功" value="success"/><el-option label="失败" value="failed"/></el-select>
              <el-select v-model="notifyChannel" style="width:150px"><el-option label="全部渠道" value="all"/><el-option v-for="c in channels" :key="c.id" :label="c.name" :value="c.id"/></el-select>
            </div>
          </div>
          <el-alert v-if="!notificationsAvailable" type="info" :closable="false" :title="notificationsNote || '未检测到通知适配器，发送记录暂不可用'"/>
          <div class="kmon-table-wrap">
            <table class="kmon-table">
              <thead><tr><th>告警规则 / 对象</th><th>通知渠道</th><th>发送时间 ↓</th><th>发送结果</th></tr></thead>
              <tbody>
                <tr v-for="(n, i) in filteredNotifications" :key="[n.time,n.channelId,n.fingerprint,n.eventStatus,i].join('/')" >
                  <td>
                    <div class="nc-rule"><span v-if="n.eventStatus" class="kmon-pill" :class="n.eventStatus==='resolved'?'ok':n.severity==='critical'?'bad':'warn'">{{ n.eventStatus==='resolved'?'已恢复':sevLabel(n.severity) }}</span><b>{{ n.ruleName || n.title || '—' }}</b></div>
                    <details v-if="n.members?.length" class="nc-members">
                      <summary>{{ n.members.length }} 个对象<span> · {{ n.members[0].object }}</span></summary>
                      <div v-for="m in n.members" :key="m.fingerprint"><span>{{ m.object }}</span><b>当前值 {{ reading(m.value) }}</b></div>
                    </details>
                    <small v-else class="kmon-sub">{{ n.object }}</small>
                  </td>
                  <td>
                    <span class="kmon-pill" :class="typeTone(n.channelType)">{{ typeLabel(n.channelType) }}</span>
                    <small v-if="n.channelType==='feishu' && n.status==='success'" class="kmon-sub">{{ n.messageType==='interactive' ? '飞书卡片' : n.messageType==='text' ? '纯文本' : '未记录消息格式' }}</small>
                    <small v-if="n.channelName && n.channelName!==typeLabel(n.channelType)" class="kmon-sub">{{ n.channelName }}</small>
                  </td>
                  <td>{{ time(n.time) }}</td>
                  <td><span class="kmon-pill" :class="n.status === 'success' ? 'ok' : 'bad'">{{ n.status === 'success' ? '成功' : '失败' }}</span><small v-if="n.error" class="kmon-sub kmon-error-cell">{{ n.error }}</small></td>
                </tr>
                <tr v-if="!filteredNotifications.length"><td colspan="4" class="kmon-empty-cell">{{ notifications.length ? '没有匹配的发送记录' : '暂无通知发送记录' }}</td></tr>
              </tbody>
            </table>
          </div>
        </section>

        <el-dialog v-model="dialog" destroy-on-close append-to-body class="kmon-dialog kmon-channel-dialog" width="min(700px,94vw)" :title="form?.id ? '编辑通知渠道' : '新增通知渠道'">
          <div v-if="form" class="kmon-form">
            <div class="nc-types">
              <button type="button" v-for="(icon,t) in {dingtalk:'钉',wecom:'企',feishu:'飞',webhook:'{ }',email:'@'}" :key="t" :class="t" :aria-pressed="form.type===t" :disabled="!!form.id || testingNew || saving" @click="pickChannel(t)">
                <i>{{icon}}</i>{{typeLabel(t).replace('机器人','').replace('通用 ','').replace(' SMTP','')}}
              </button>
            </div>
            <template v-if="form.type === 'email'">
              <div class="kmon-form-grid">
                <label>SMTP 服务器<el-input v-model="form.smtpHost" placeholder="smtp.example.com"/></label>
                <label>SMTP 端口<el-input-number v-model="form.smtpPort" :min="1" :max="65535" :precision="0"/></label>
                <label>SMTP 用户名<el-input v-model="form.smtpUser" placeholder="可选"/></label>
                <label>SMTP 密码/授权码<el-input v-model="form.smtpPass" type="password" show-password :placeholder="form.hasSmtpPass ? '已保存，留空保持不变' : 'SMTP 密码或授权码'"/></label>
                <label>发件人<el-input v-model="form.from" placeholder="alert@example.com"/></label>
              </div>
              <label>收件人（每行一个，或用逗号分隔）<el-input v-model="form.toText" type="textarea" :rows="3" placeholder="ops@example.com"/></label>
              <el-checkbox v-model="form.useTLS">启用 TLS（465 使用 SSL，其余端口使用 STARTTLS）</el-checkbox>
            </template>
            <template v-else>
              <label>Webhook 地址
                <el-input v-model="form.webhook" type="password" show-password autocomplete="off" :placeholder="form.hasWebhook ? '已保存（' + form.webhookMasked + '），留空保持不变' : hookHint" clearable/>
              </label>
              <el-alert v-if="form.hasWebhook" type="info" :closable="false" :title="'当前 Webhook：' + form.webhookMasked + '。出于安全考虑不会回显完整地址。'" class="kmon-mb"/>
            </template>
            <el-alert v-if="form.type==='feishu' && feishuHint" type="warning" :closable="false" :title="feishuHint"/>
            <el-alert v-if="form.legacyFeishu && !form.webhook.trim()" type="error" :closable="false" title="旧版机器人仅支持文本，请换用包含 /bot/v2/hook/ 的飞书机器人地址。"/>
            <div v-if="form.template" class="kmon-note">已保留自定义模板，逐条发送。<el-button link type="primary" @click="form.template=''">切换为自动生成</el-button></div>
            <div v-else class="nc-preview" :class="form.type">
              <small>{{typeLabel(form.type)}} · {{form.type==='webhook'?'JSON 字段示例':form.type==='email'?'邮件示例':'告警卡片示例'}}</small>
              <template v-if="form.type==='feishu'">
                <article v-if="feishuPreview" class="nc-sample">
                  <b :class="feishuPreview.header.template">{{ feishuPreview.header.title.content }}</b>
                  <template v-for="(el,i) in feishuPreview.elements" :key="i">
                    <hr v-if="el.tag==='hr'"/>
                    <section v-else-if="el.tag==='column_set'" class="nc-metrics">
                      <span v-for="col in el.columns" :style="{flex:col.weight}">{{ col.elements[0].content.split('**')[0] }}
                        <strong>{{ col.elements[0].content.split('**')[1] }}</strong>
                      </span>
                    </section>
                    <small v-else-if="el.tag==='note'">{{ el.elements[0].content }}</small>
                    <details v-else-if="el.tag==='collapsible_panel'" :open="el.expanded">
                      <summary>{{ el.header.title.content }}</summary>
                      <p v-for="(entry,j) in el.elements" :key="j">{{ entry.text.content }}</p>
                    </details>
                    <div v-else-if="el.fields"><span v-for="field in el.fields">{{ field.text.content }}</span></div>
                    <p v-else>{{ el.text?.content }}</p>
                  </template>
                </article>
                <p v-else>暂时无法加载飞书卡片预览，请刷新通知渠道。</p>
                <small>桌面端模拟预览 · 北京时间（UTC+8）。同批次按规则和等级合并，每张最多 10 个对象。多对象明细默认折叠，触发与恢复分开发送。</small>
              </template>
              <article v-else-if="form.type!=='webhook'">
                <b>【严重告警】节点内存使用率过高</b>
                <div><span>集群</span>{{cluster.name}}<span>对象</span>node-01</div>
                <div><span>当前值</span>92%<span>告警阈值</span>85%</div>
                <div><span>持续时间</span>5 分钟<span>状态</span>触发中</div>
              </article>
              <code v-else>title · content · text · severity · status · cluster · alerts · timestamp</code>
            </div>
            <details class="nc-options" :key="form.type">
              <summary>更多设置 · {{['dingtalk','feishu'].includes(form.type)?'加签密钥、':''}}渠道名称与通知策略</summary>
              <div class="kmon-form">
              <label v-if="form.type === 'dingtalk' || form.type === 'feishu'">加签密钥（可选）
                <el-input v-model="form.secret" type="password" show-password :placeholder="form.hasSecret ? '已保存，留空保持不变' : '机器人安全设置中的加签密钥'"/>
              </label>
            <div class="kmon-form-grid">
              <label>渠道名称（自动命名）<el-input v-model="form.name" :placeholder="defaultName" maxlength="80"/></label>
              <label>最低告警等级<el-select v-model="form.minSeverity"><el-option label="提示 info" value="info"/><el-option label="警告 warning" value="warning"/><el-option label="严重 critical" value="critical"/></el-select></label>
              <label>重复通知间隔（分钟）<el-input-number v-model="form.repeatMinutes" :min="1" :max="10080" :precision="0"/></label>
              <label>通知开始时间<el-input v-model="form.timeStart" placeholder="HH:MM"/></label>
              <label>通知结束时间<el-input v-model="form.timeEnd" placeholder="HH:MM"/></label>
              <label>失败重试次数<el-input-number v-model="form.retries" :min="0" :max="5" :precision="0"/></label>
            </div>
            <div class="kmon-form-inline">
              <el-checkbox v-model="form.enabled">启用渠道</el-checkbox>
              <el-checkbox v-model="form.sendResolved">告警恢复后发送通知</el-checkbox>
            </div>
            <label>关联告警规则<el-select v-model="form.ruleIds" multiple clearable placeholder="留空表示接收所有规则（由规则选择渠道）"><el-option v-for="r in rules" :key="r.id" :label="r.name" :value="r.id"/></el-select></label>
              </div>
            </details>
            <el-alert v-if="formError" type="error" :closable="false" :title="formError"/>
          </div>
          <template #footer>
            <el-button :disabled="saving || testingNew" @click="dialog=false">取消</el-button>
            <el-button :loading="testingNew" :disabled="saving" @click="testForm">{{ form?.type==='feishu' ? '桌面测试卡片' : '测试发送' }}</el-button>
            <el-button type="primary" :loading="saving" :disabled="testingNew" @click="save">保存渠道</el-button>
          </template>
        </el-dialog>
      </div>`,
    }

    return { alerts: AlertsCenter, rules: RulesManager, notify: NotifyCenter }
  }
})()
