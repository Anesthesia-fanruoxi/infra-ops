(() => {
  const U = window.KubeMonitorUtil
  const clone = v => JSON.parse(JSON.stringify(v))
  const migrationImageRef = /^(?:[a-zA-Z0-9.-]+(?::[0-9]+)?\/)?[a-z0-9]+(?:(?:[._/]|__|-+)[a-z0-9]+)*(?::[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?(?:@sha256:[a-f0-9]{64})?$/
  const scComponent = 'nfs-subdir-external-provisioner'
  const suiteImageNames = ['vmsingle', 'kube-state-metrics', 'node-exporter', 'vmagent', 'vmalert', 'alertmanager', 'notify-adapter', 'cert-prober']
  const diagnosis = (err) => {
    const text = String(err || '')
    if (!text) return ''
    if (/x509: certificate has expired|certificate has expired/i.test(text)) return '节点 kubelet 服务证书已过期（仅影响 10250 指标抓取）。请核对节点时间并续签 kubelet 证书；不要为采集默认关闭 TLS 校验。'
    if (/x509: certificate (is not yet valid|signed by unknown authority)|authority/i.test(text)) return 'kubelet 证书不受信任或尚未生效，请检查节点时间、kubelet 证书 CA 与集群 CA 是否一致。'
    if (/connection refused/i.test(text)) return '连接被拒绝：请检查目标 kubelet/端口是否运行，以及节点防火墙或安全组是否放行 10250/9100/8080 等端口。'
    if (/context deadline exceeded|timeout|timed out/i.test(text)) return '抓取超时：目标负载过高、网络不可达或端口被拦截，请检查 vmagent 与目标节点的网络连通性。'
    if (/401|unauthorized/i.test(text)) return '认证失败：请检查 ServiceAccount Token、RBAC 权限或 kubelet 认证配置。'
    if (/403|forbidden/i.test(text)) return '权限不足：请检查 ServiceAccount 的 ClusterRole 是否具有 nodes/metrics 或对应资源的读取权限。'
    if (/no such host|server misbehaving|dns/i.test(text)) return 'DNS 解析失败：请检查集群 CoreDNS 与 Service 名称。'
    if (/404|not found/i.test(text)) return '接口或路径不存在：请确认 kubelet 已开启对应 metrics 端点与套件版本匹配。'
    if (/i\/o timeout|EOF|connection reset/i.test(text)) return '连接中断：网络不稳定或服务端主动断开，请检查网络与目标状态。'
    return '抓取失败：请展开技术详情查看原始错误，并检查目标服务、证书与网络。'
  }
  const errorShort = (text) => {
    const raw = String(text || '')
    const match = raw.match(/x509: certificate has expired or is not yet valid: current time (\S+) is after ([\dT:.+-]+Z?)/i)
    if (match) return '证书已于 ' + match[2] + ' 过期'
    return raw.split(/\n/)[0].slice(0, 160)
  }

  window.makeKubeMonitorSuite = (call) => {
    const MonitorPressure = {
      props: { pressure: Object },
      computed: {
        tone() { return ({ ok: 'ok', warn: 'warn', bad: 'bad' }[this.pressure?.status] || 'idle') },
        label() { return ({ ok: '请求水位较低', warn: '需关注', bad: '压力偏高' }[this.pressure?.status] || '容量未知') },
        warnings() { return Array.isArray(this.pressure?.warnings) ? this.pressure.warnings : [] },
        advice() {
          if (this.pressure?.status === 'ok') return '预计安装后 CPU 和内存请求水位均不超过 70%。估算基于 Pod requests，不代表实时峰值，也未覆盖磁盘与网络；所有组件已设置资源上限。'
          if (this.pressure?.status === 'warn') return '安装后请求水位超过 70%，建议确认节点余量；必要时先释放资源或调整工作负载 requests。'
          if (this.pressure?.status === 'bad') return '安装后请求水位超过 90%，继续安装可能导致新 Pod 无法调度或挤占现有负载，请先扩容节点或释放资源。'
          return ''
        },
      },
      methods: {
        cores: U.cores, bytes: U.bytes, pct: U.pct,
        cpuMilli(v) {
          const n = Number(v)
          if (!Number.isFinite(n)) return '—'
          return U.millicores(v)
        },
        deltaPct(v) {
          const n = Number(v)
          if (!Number.isFinite(n)) return '—'
          if (n > 0 && n < 0.1) return '<0.1%'
          return U.pct(n)
        },
        barWidth(v) {
          const n = Number(v)
          return Math.max(0, Math.min(100, Number.isFinite(n) ? n : 0)) + '%'
        },
      },
      template: `<div class="kmon-pressure">
        <div class="kmon-pressure-head">
          <div><b>资源压力评估</b><small>按现有 Pod requests/limits 与 Linux 可调度节点 Allocatable 估算；所有组件已设置资源上限</small></div>
          <span class="kmon-pill" :class="tone">{{ label }}</span>
        </div>
        <template v-if="pressure?.available">
          <div class="kmon-pressure-grid">
            <div><small>可调度容量</small><b>{{ cores((pressure.cpu?.allocatableMilli || 0) / 1000) }}</b><span>{{ bytes(pressure.memory?.allocatableBytes) }} · {{ pressure.nodes }} 个 Linux 可调度节点</span></div>
            <div><small>现有 Pod Requests</small><b>{{ pct(pressure.cpu?.requestPct) }} / {{ pct(pressure.memory?.requestPct) }}</b><span>CPU {{ cores((pressure.cpu?.requestMilli || 0) / 1000) }} · 内存 {{ bytes(pressure.memory?.requestBytes) }}</span></div>
            <div><small>套件预计新增</small><b>{{ cpuMilli(pressure.suite?.cpuMilli) }} / {{ bytes(pressure.suite?.memoryBytes) }}</b><span>{{ pressure.suite?.pods || pressure.suitePods || 0 }} 个 Pod · CPU +{{ deltaPct(pressure.suite?.cpuPct) }} · 内存 +{{ deltaPct(pressure.suite?.memoryPct) }}</span></div>
            <div><small>安装后 Requests 水位</small><b>{{ pct(pressure.projected?.cpuRequestPct) }} / {{ pct(pressure.projected?.memoryRequestPct) }}</b><span>CPU / 内存占 Allocatable 比例</span></div>
          </div>
          <div class="kmon-pressure-bars">
            <div class="kmon-meter-row"><span>CPU</span><i><em :class="tone" :style="{ width: barWidth(pressure.projected?.cpuRequestPct) }"></em></i><b>{{ pct(pressure.projected?.cpuRequestPct) }}</b></div>
            <div class="kmon-meter-row"><span>内存</span><i><em :class="tone" :style="{ width: barWidth(pressure.projected?.memoryRequestPct) }"></em></i><b>{{ pct(pressure.projected?.memoryRequestPct) }}</b></div>
          </div>
          <div v-if="advice" class="kmon-note" :class="{ warn: pressure.status === 'warn' || pressure.status === 'bad' }">{{ advice }}</div>
        </template>
        <div v-else class="kmon-note warn">{{ warnings.join('；') || '尚未获得资源压力评估数据' }}</div>
        <div v-if="pressure?.available && warnings.length" class="kmon-note warn">{{ warnings.join('；') }}</div>
      </div>`
    }
    const MonitorNetwork = {
      props: { network: Object },
      computed: {
        levelTone() {
          return ({ full: 'ok', mesh: 'ok', partial: 'warn', basic: 'warn', unknown: 'idle' }[this.network?.level] || 'idle')
        },
        ebpfLabel() {
          const enabled = this.network?.ebpf?.enabled
          return enabled === true ? '已启用' : enabled === false ? '未启用' : '无法确认'
        },
        ebpfTone() { return this.network?.ebpf?.enabled === true ? 'ok' : this.network?.ebpf?.enabled === false ? 'idle' : 'warn' },
        hubbleLabel() {
          const h = this.network?.hubble
          if (h?.applicable === false) return '不适用'
          if (h?.enabled === true) return h.metrics ? '已启用指标' : '已启用 · 无指标'
          if (h?.enabled === false) return '未启用'
          return '无法确认'
        },
        hubbleTone() {
          const h = this.network?.hubble
          if (h?.applicable === false) return 'idle'
          if (h?.enabled === true) return h.metrics ? 'ok' : 'warn'
          if (h?.enabled === false) return 'idle'
          return 'warn'
        },
        terway() { return this.network?.terway || null },
        terwayVersion() { return this.terway?.version || '' },
        terwayModeLabel() { return this.terway?.eniModeLabel || '未识别' },
        terwayAcceleration() { return this.terway?.acceleration || '无法确认' },
        terwayDetail() {
          const t = this.terway
          if (!t) return ''
          return [t.eniModeDetail, t.networkPolicy?.detail, t.metrics?.detail].filter(Boolean).join('；')
        },
        npLabel() {
          const np = this.terway?.networkPolicy
          if (!np) return '—'
          if (np.enabled === false && np.mode === 'unsupported') return '不支持'
          if (np.enabled === false && np.mode === 'disabled') return '已关闭'
          if (np.enabled === true) {
            let text = np.mode === 'eBPF' ? '已启用 · eBPF' : np.mode === 'eBPF / iptables' ? '已启用 · 按版本推断' : np.mode === 'iptables' ? '已启用 · iptables' : '已启用'
            if (this.terway?.eniMode === 'mixed') text += '（仅共享）'
            return text
          }
          return '无法确认'
        },
        npTone() {
          const np = this.terway?.networkPolicy
          if (!np) return 'idle'
          if (np.enabled === true) return 'ok'
          if (np.enabled === false) return 'idle'
          return 'warn'
        },
        metricsLabel() {
          const m = this.terway?.metrics
          if (!m) return '—'
          if (m.applicable === false) return '不适用'
          if (m.enabled === true) return '已开启 ' + (m.endpoint || '')
          if (m.enabled === false) return '未开启（可配置）'
          return '无法确认'
        },
        metricsTone() {
          const m = this.terway?.metrics
          if (!m) return 'idle'
          if (m.applicable === false) return 'idle'
          if (m.enabled === true) return 'ok'
          if (m.enabled === false) return 'idle'
          return 'warn'
        },
        meshLabel() {
          const mesh = this.network?.serviceMesh
          return Array.isArray(mesh) && mesh.length ? mesh.join(' / ') : '未发现'
        },
        warnings() { return Array.isArray(this.network?.warnings) ? this.network.warnings : [] },
      },
      methods: { cores: U.cores, bytes: U.bytes, pct: U.pct },
      template: `<div class="kmon-pressure kmon-network">
        <div class="kmon-pressure-head">
          <div><b>网络插件与流量拓扑能力</b><small>只读检测 CNI、eBPF、Hubble、服务网格与节点内核；仅用于评估后续业务流量拓扑的数据来源，不影响监控套件安装</small></div>
          <span class="kmon-pill" :class="levelTone">{{ network?.topologyLabel || '未识别网络插件' }}</span>
        </div>
        <div class="kmon-pressure-grid">
          <div><small>网络插件</small><b>{{ network?.cni || '未识别' }}</b><span>{{ network?.cniMode || '未知' }}<template v-if="network?.cniSource"> · {{ network.cniSource }}</template><template v-if="terwayVersion"> · Terway {{ terwayVersion }}</template></span></div>
          <div><small>eBPF 数据面</small><b><span class="kmon-pill" :class="ebpfTone">{{ ebpfLabel }}</span></b><span>{{ network?.ebpf?.detail || '尚未检测' }}<template v-if="network?.kernel?.lowest"> · 内核 {{ network.kernel.lowest }}</template></span></div>
          <div><small>Hubble 指标</small><b><span class="kmon-pill" :class="hubbleTone">{{ hubbleLabel }}</span></b><span>{{ network?.hubble?.detail || '未检测到 Cilium Hubble' }}</span></div>
          <div><small>服务网格</small><b>{{ meshLabel }}</b><span>{{ network?.serviceMeshDetail || '未发现 Istio / Linkerd 数据面' }}</span></div>
        </div>
        <div v-if="terway" class="kmon-terway-row">
          <span><small>Terway ENI 模式</small><b>{{ terwayModeLabel }}</b></span>
          <span><small>加速模式</small><b>{{ terwayAcceleration }}</b></span>
          <span><small>NetworkPolicy</small><b><i class="kmon-pill" :class="npTone">{{ npLabel }}</i></b></span>
          <span><small>DataPath V2 指标</small><b><i class="kmon-pill" :class="metricsTone">{{ metricsLabel }}</i></b></span>
        </div>
        <div v-if="terwayDetail" class="kmon-note">{{ terwayDetail }}</div>
        <div class="kmon-note" :class="{ warn: ['partial', 'basic', 'unknown'].includes(network?.level) }">{{ network?.topologyDetail || '尚未获得网络观测能力评估' }}</div>
        <div v-if="warnings.length" class="kmon-note warn">{{ warnings.join('；') }}</div>
      </div>`
    }
    const MonitorTaskSteps = {
      props: { steps: Array },
      template: `<ol v-if="steps?.length" class="kmon-task-steps">
        <li v-for="(s, i) in steps" :key="s.key" :class="s.status" :aria-current="s.status === 'running' ? 'step' : null">
          <span class="kmon-step-mark">{{ s.status === 'done' ? '✓' : s.status === 'failed' ? '!' : i + 1 }}</span>
          <span>{{ s.label }}</span>
        </li>
      </ol>`
    }
    // One in-memory draft per open dialog, including credentials. Never persist it to disk.
    const wizardDraft = () => ({
      impactAccepted: false, review: null, plan: null, images: [], storage: [], secrets: [],
      sc: '', newSC: false, scName: '', scType: 'nfs', scDrafts: { nfs: { address: '', path: '' }, nas: { address: '', path: '' }, ceph: { address: '', path: '' } }, includeStorage: false, plannedSC: null, scImage: '', scPreview: null, autoGrow: false, growMax: 100, pullSecrets: [], pullSecretName: '',
      registryServer: '', registryUsername: '', registryPassword: '',
      projectCheck: null, migrationRegistry: '', migrationLoading: false, migration: null, migrationError: '',
      promptSkipped: false,
      migrateMode: 'manual', migrateModeTouched: false,
      aiStatus: null, aiStatusLoading: false,
      aiMigrating: false, aiLogs: [], aiMigrateError: '', aiMigrateSummary: '', aiMigrateModel: '',
      aiStream: null,  aiFinalReceived: false, aiImportedFromAI: false, aiRunRegistry: '',
      aiResult: '',
      step: 0,
    })
    const SuiteManage = {
      components: { 'kube-monitor-pressure': MonitorPressure, 'kube-monitor-network': MonitorNetwork, 'kube-monitor-task-steps': MonitorTaskSteps },
      props: { cluster: Object, report: Object, info: Object },
      emits: ['openpod', 'refresh', 'navigate'],
      data: () => ({
        loading: false, error: '', localInfo: null,
        upgrade: null, adapterCheck: null,
        podDrawer: false, podSearch: '', pendingPod: null,
        ...wizardDraft(), busy: false, dialog: false, repair: false,
        aiStatusSerial: 0, aiSerial: 0, draftSerial: 0,
        removal: null, uninstalling: false, submittedAt: 0,
        installTaskLocal: null, taskDismissed: 0,
      }),
      computed: {
        upgradeRows() { return this.upgrade?.rows.filter(x => x.selected) || [] },
        upgradeTargets() {
          return Object.fromEntries(this.upgradeRows.filter(x => x.private).map(x => [x.name, x.target]))
        },
        scAddress: {
          get() { return this.scDrafts[this.scType].address },
          set(value) { this.scDrafts[this.scType].address = value },
        },
        scPath: {
          get() { return this.scDrafts[this.scType].path },
          set(value) { this.scDrafts[this.scType].path = value },
        },
        // Only invalidate a reviewed plan when its inputs change, never for navigation.
        installInputs() {
          return [this.sc, this.plannedSC, this.autoGrow, this.growMax, this.includeStorage,
            this.pullSecretName, ...this.pullSecrets, this.registryServer, this.registryUsername,
            this.registryPassword, this.aiResult, this.migrationRegistry]
        },
        selectedStorage() { return this.storage.find(x => x.metadata?.name === this.sc) },
        canGrow() { return this.selectedStorage?.allowVolumeExpansion === true && this.selectedStorage?.provisioner !== 'kubernetes.io/no-provisioner' },
        infoData() { return this.info || this.localInfo || {} },
        installTask() {
          const tasks = [this.report?.installTask, this.infoData?.installTask, this.localInfo?.installTask, this.installTaskLocal].filter(Boolean)
          tasks.sort((a, b) => (b.startedAt || 0) - (a.startedAt || 0))
          return tasks[0] || null
        },
        installRunning() { return this.installTask?.status === 'running' },
        installTaskVisible() { return !!this.installTask && this.taskDismissed !== this.installTask.startedAt },
        steps() {
          if (this.repair) {
            return [
              { key: 'prompt', title: '私仓提示词', desc: '填写私仓并生成提示词（可跳过）' },
              { key: 'execute', title: '导入结果并执行', desc: '选择 AI 一键迁移或手动导入后更新镜像' },
            ]
          }
          return [
            { key: 'prompt', title: '私仓提示词', desc: '填写私有仓库并生成提示词（可跳过）' },
            { key: 'storage', title: '存储配置', desc: '选择 StorageClass 与 TLS 策略' },
            { key: 'credentials', title: '私仓凭据', desc: '选择或新建拉取凭证（可跳过）' },
            { key: 'execute', title: '导入结果并执行', desc: 'AI 一键迁移或手动导入结果，校验后安装 / 升级' },
          ]
        },
        stepKey() { return this.steps[this.step]?.key || 'prompt' },
        aiAvailable() {
          const s = this.aiStatus
          return !!(s && s.aiReady && s.runtime && !s.runtimeError)
        },
        aiBlockReason() {
          if (this.aiStatusLoading) return ''
          if (!this.aiStatus) return '尚未完成 AI 与本机容器工具检测，请稍后重试或改用手动导入'
          const s = this.aiStatus
          if (s.detectionError) return s.detectionError
          if (!s.aiReady) return '未配置可用的 AI 模型：' + (s.aiError || '请先在系统设置中配置 AI 模型')
          if (s.runtimeError || !s.runtime) return s.runtimeError || '未找到本机容器工具（docker / podman / nerdctl），请安装并启动后重试'
          return ''
        },
        canExecute() {
          if (this.busy || this.aiMigrating) return false
          if (this.aiResult.trim()) return true
          return this.repair && this.changes.length > 0 && this.changes.every(x => x.image.trim() && migrationImageRef.test(x.image.trim()))
        },
        installed() { return !!this.infoData.installed || !!this.report?.source },
        suiteComps() {
          const map = new Map()
          for (const c of this.infoData.components || []) map.set(c.name, { ...c })
          for (const p of this.report?.pods || []) {
            const name = p.app || (p.name || '').replace(/-[a-z0-9]+-[a-z0-9]+$/, '')
            const cur = map.get(name) || { name, installed: true, ready: false }
            cur.pod = p.name; cur.podReady = !!p.ready; cur.podReason = p.reason; cur.node = p.node
            if (p.ready) cur.ready = true
            map.set(name, cur)
          }
          return [...map.values()]
        },
        compsReady() { return this.suiteComps.filter(c => c.ready || c.podReady).length },
        pods() { return this.report?.pods || [] },
        visiblePods() {
          const query = this.podSearch.trim().toLowerCase()
          return query ? this.pods.filter(p => [p.name, p.app, p.node, p.reason].join(' ').toLowerCase().includes(query)) : this.pods
        },
        targets() { return this.report?.targets || [] },
        failed() { return this.targets.filter(t => !t.ok) },
        certificates() { return this.report?.certificates || [] },
        expiredCerts() { return this.certificates.filter(c => c.expired) },
        expiringCerts() { return this.certificates.filter(c => c.expiring && !c.expired) },
        checks() {
          const s = this.report?.samples || {}
          const base = [
            ['VictoriaMetrics', 'up', 'vm', '存储与查询', '检查 Service、PVC 与查询权限'],
            ['vmagent', 'vmagent_remotewrite_bytes_sent_total', 'vmagent', '采集与写入', '检查 vmagent 日志、远程写入地址和网络'],
            ['kube-state-metrics', 'kube_pod_info', 'kube-state-metrics', '工作负载状态', '检查资源读取权限和抓取配置'],
            ['node-exporter', 'node_cpu_seconds_total', 'node-exporter', '节点 CPU 与内存', '检查 Linux 节点调度和 9100 端口'],
            ['cAdvisor', 'container_cpu_usage_seconds_total', 'cadvisor', '容器 CPU', '检查 kubelet 证书、10250 端口与 nodes/metrics 权限'],
            ['cAdvisor', 'container_memory_working_set_bytes', 'cadvisor', '容器内存', '核对 kubelet 的 /metrics/cadvisor 输出'],
          ].map(([name, key, job, desc, hint]) => {
            const ts = s[key]
            const okSample = !!ts && this.report.checked - ts < 120
            const bad = this.failed.filter(t => t.job === job)
            if (bad.length) hint = bad.length + ' 个目标失败 · ' + errorShort(bad.find(t => t.error)?.error || hint)
            else if (job === 'cadvisor' && !this.targets.some(t => t.job === job)) hint = '未发现抓取目标，请检查节点发现配置和权限'
            if (job === 'cadvisor' && bad.length && this.expiredCerts.length) hint = '详见 kubelet 证书诊断'
            return { name, key, desc, hint, ts, ok: okSample && !bad.length, bad: bad.length, kind: 'metric' }
          })
          const podCheck = (label, comp, desc, hint) => {
            const pod = this.pods.find(p => p.app === comp)
            const compInfo = this.suiteComps.find(c => c.name === comp)
            const ok = !!(pod && pod.ready) || (!pod && !!compInfo?.ready)
            let detail = hint
            if (!pod) detail = this.installed ? '未发现该组件 Pod，请使用「完整修复」' : hint
            else if (!pod.ready) detail = '组件未就绪：' + (pod.reason || '检查 Pod 事件与日志')
            return { name: label, key: comp, desc, hint: detail, ts: null, ok, bad: pod && !pod.ready ? 1 : 0, kind: 'pod' }
          }
          const alertChecks = [
            podCheck('vmalert 规则评估', 'vmalert', '告警规则计算', '由套件内 vmalert 每 30 秒评估规则并发送到 Alertmanager'),
            podCheck('Alertmanager 告警路由', 'alertmanager', '去重、静默与分组', '检查 Alertmanager Pod、配置与持久卷'),
            podCheck('notify-adapter 通知适配器', 'notify-adapter', '多渠道通知与历史记录', '检查适配器 Pod 与 notify-channels Secret'),
            podCheck('cert-prober 证书探针', 'cert-prober', 'kubelet 证书有效期采集', '探针周期读取节点 10250 证书有效期并写入 VictoriaMetrics'),
          ]
          const certCheck = {
            name: 'kubelet 证书有效期', key: 'kubelet_cert', desc: '节点 10250 证书状态',
            hint: this.expiredCerts.length ? this.expiredCerts.length + ' 个节点证书已过期' : this.expiringCerts.length ? this.expiringCerts.length + ' 个节点证书 30 天内过期' : (this.certificates.length ? '全部节点证书有效' : '尚未上报证书探针数据，升级/安装套件后自动开始探测'),
            ts: null, ok: this.certificates.length > 0 && !this.expiredCerts.length && !this.expiringCerts.length,
            bad: this.expiredCerts.length + this.expiringCerts.length, kind: 'cert',
          }
          return [...base, ...alertChecks, certCheck]
        },
        latest() { return Math.max(0, ...Object.values(this.report?.samples || {})) },
        state() {
          if (this.report?.error) return '检测失败'
          if (!this.report) return '正在检测'
          if (!this.report.source) return this.pods.length ? '正在部署' : '未发现服务'
          if (!this.latest) return '尚无采样'
          if (this.report.sent === 0 || this.failed.length || !this.targets.length || this.checks.some(c => !c.ok) || this.pods.some(p => !p.ready)) return '需排查'
          return '采集正常'
        },
        stateTone() { return ({ '采集正常': 'ok', '需排查': 'warn', '检测失败': 'bad', '尚无采样': 'warn', '未发现服务': 'idle' }[this.state] || 'info') },
        activeImages() { return this.repair ? this.images.filter(x => x.previous) : this.images },
        changes() { return this.images.filter(x => x.previous && x.image.trim() !== x.previous) },
        migrationResolved() { return (this.migration?.items || []).filter(x => x.resolved).length },
        registryFilled() { return !!(this.pullSecretName.trim() || this.registryServer.trim() || this.registryUsername.trim() || this.registryPassword) },
        registryValid() { return !!(this.pullSecretName.trim() && this.registryServer.trim() && this.registryUsername.trim() && this.registryPassword) },
        needsUpgradeHint() {
          if (!this.installed) return ''
          const missing = this.suiteComps.filter(c => !c.installed)
          if (missing.length) return '检测到套件缺少组件：' + missing.map(c => c.name).join('、') + '，可通过「完整修复」原地补齐，已有 PVC 与规则配置会保留。'
          if (!this.pods.some(p => p.app === 'vmalert') || !this.pods.some(p => p.app === 'alertmanager') || !this.pods.some(p => p.app === 'notify-adapter')) {
            return '检测到旧版套件（可能缺少 vmalert / Alertmanager / notify-adapter）。升级会原地保留 vm-data 等 PVC 与已配置规则，并启用完整告警通知能力。'
          }
          return ''
        },
      },
      mounted() { this.loadInfo() },
      beforeUnmount() { this.pendingPod = null; this.stopAIMigrate(); this.stopAdapterCheck() },
      watch: {
        upgrade(v) {
          if (!v) this.resetWizard()
        },
        dialog(v) {
          if (!v) this.resetWizard()
        },
        installInputs() {
          this.plan = null
          this.review = null
        },
        migrationRegistry(v) {
          this.projectCheck = null
          const normalized = this.normalizeRegistry(v)
          if (this.migration && normalized !== this.migration.registry) {
            this.migration = null
            this.migrationError = ''
          }
          if (this.aiImportedFromAI && normalized !== this.aiRunRegistry) {
            this.aiResult = ''
            this.aiLogs = []
            this.aiMigrateError = ''
            this.aiMigrateSummary = ''
            this.aiMigrateModel = ''
            this.aiImportedFromAI = false
          }
        },
      },
      methods: {
        resetWizard() {
          this.draftSerial++
          this.aiStatusSerial++
          this.stopAIMigrate()
          Object.assign(this, wizardDraft())
          this.error = ''
        },
        time: U.time, timeShort: U.timeShort, num: U.num, bytes: U.bytes, fmtUnit: U.fmtUnit,
        normalizeRegistry(value) {
          return String(value || '').trim().replace(/^https?:\/\//i, '').replace(/\/+$/, '').toLowerCase()
        },
        async loadImageAIStatus() {
          const serial = ++this.aiStatusSerial
          this.aiStatusLoading = true; this.aiStatus = null
          try {
            const data = await call(this.cluster, '/monitor/images/ai/status')
            if (serial !== this.aiStatusSerial) return
            this.aiStatus = data
          } catch (e) {
            if (serial !== this.aiStatusSerial) return
            this.aiStatus = { detectionError: e.message || '无法获取检测结果' }
          } finally {
            if (serial === this.aiStatusSerial) {
              this.aiStatusLoading = false
            }
          }
        },
        onMigrateModeChange(value) {
          this.migrateModeTouched = true
          this.error = ''
          if (value === 'manual') this.aiMigrateError = ''
        },
        async checkUpgrade(images = false, adapterOnly = false) {
          if (this.busy || this.aiMigrating) return
          this.upgrade = { images, adapterOnly, loading: true, rows: [], error: '', plan: '', prompt: '', ready: false }
          this.clearUpgradePlan()
          const u = this.upgrade
          try {
            const rows = await call(this.cluster, '/monitor/upgrade', images ? { images: 1 } : adapterOnly ? { component: 'notify-adapter' } : {})
            u.rows = rows.map(x => ({ ...x, selected: !!(images ? x.target : x.changed) }))
          } catch (e) { u.error = e.message }
          finally { u.loading = false }
        },
        stopAdapterCheck() {
          clearTimeout(this.adapterTimer)
          this.adapterCheck = null
        },
        verifyAdapter() {
          this.stopAdapterCheck()
          this.adapterCheck = { type: 'info', text: '正在等待通知适配器重启并核对飞书卡片版本…' }
          const check = this.adapterCheck
          const deadline = Date.now() + 90000
          const poll = async () => {
            let row
            try {
              const rows = await call(this.cluster, '/monitor/upgrade', { component: 'notify-adapter' })
              row = rows.find(x => x.name === 'notify-adapter')
            } catch { /* 重启期间可能暂时不可读 */ }
            if (check !== this.adapterCheck) return
            if (row?.feishuCardsReady) {
              check.type = 'success'
              check.text = '通知适配器已就绪，已确认集群支持飞书卡片。可在「消息通知」查看后续告警的实际发送格式。'
            } else if (Date.now() >= deadline) {
              check.type = 'warning'
              check.text = '尚未确认飞书卡片生效。请检查 notify-adapter 的 Pod 状态和事件，再重新检测。'
            } else {
              this.adapterTimer = setTimeout(poll, 3000)
            }
          }
          this.adapterTimer = setTimeout(poll, 2000)
        },
        clearUpgradePlan() {
          Object.assign(this.upgrade, { ready: false, prompt: '', plan: '', error: '' })
          this.aiMigrateError = ''; this.aiMigrateSummary = ''; this.aiLogs = []
        },
        async upgradePrompt() {
          const u = this.upgrade
          this.busy = true; u.error = ''
          try {
            const result = await call(this.cluster, '/monitor/images/prompt', {}, 'post', { upgradeTargets: this.upgradeTargets })
            u.prompt = result.prompt
          } catch (e) { u.error = e.message }
          finally { this.busy = false }
        },
        async patchImages(rows, preview) {
          const done = []
          for (const x of rows) {
            try {
              await call(this.cluster, '/' + x.kind + '/infra-ops-addons/' + x.name + '/image', {}, 'patch', {
                field: 'containers', index: x.index, container: x.name, uid: x.uid, version: x.version,
                previous: x.previous, image: x.image.trim(), preview,
              })
              done.push(x.name + ' · ' + x.previous + ' → ' + x.image.trim())
            } catch (err) {
              if (!preview && done.length) this.images = []
              throw Error(x.name + ' · ' + err.message + (preview ? '' : '。已提交 ' + done.length + ' 项，请重新打开核对。'))
            }
          }
          return done
        },
        async applyUpgrade() {
          const u = this.upgrade
          if (!u || this.busy || this.aiMigrating || !this.upgradeRows.length) return
          const preview = !u.plan
          this.busy = true; u.error = ''
          try {
            if (u.images) {
              await this.patchImages(this.upgradeRows.map(x => ({ ...x, image: x.target })), preview)
              if (preview) u.plan = 'images'
            } else {
              const result = await call(this.cluster, '/monitor/upgrade', {}, 'post', {
                preview, components: this.upgradeRows.map(x => x.name), plan: u.plan, confirm: preview ? '' : 'infra-ops-addons',
              })
              if (preview) u.plan = result.plan
            }
            if (preview) return
            if (!u.images && this.upgradeRows.some(x => x.name === 'notify-adapter')) this.verifyAdapter()
            ElMessage.success('已提交 ' + this.upgradeRows.length + ' 个组件的更新，请关注 Pod 就绪状态')
            this.upgrade = null
            this.$emit('refresh')
            this.loadInfo()
          } catch (e) {
            u.error = e.message; u.plan = ''
            if (!preview) { u.stale = true; this.$emit('refresh') }
          } finally { this.busy = false }
        },
        async inspectPod(name, logs) {
          const request = Symbol()
          this.pendingPod = request
          try {
            const pod = await call(this.cluster, '/pods', { ns: 'infra-ops-addons', name })
            if (this.pendingPod === request) this.$emit('openpod', pod, logs)
          } catch (e) {
            if (this.pendingPod === request) ElMessage.error(e.message)
          } finally {
            if (this.pendingPod === request) this.pendingPod = null
          }
        },
        async loadInfo() {
          this.loading = true
          try {
            const data = await call(this.cluster, '/monitor/suite')
            this.localInfo = data; this.error = ''
          } catch (e) { this.error = e.message }
          finally { this.loading = false }
        },
        async checkProject() {
          const registry = this.migrationRegistry.trim()
          const token = Symbol()
          this.projectCheck = { token, loading: true }
          try {
            const result = await call(this.cluster, '/monitor/images/project', {}, 'post', { registry })
            if (this.projectCheck?.token === token) this.projectCheck = { message: result.message, type: 'success' }
          } catch (e) {
            if (this.projectCheck?.token === token) this.projectCheck = { message: e.message, type: 'warning' }
          }
        },
        copyMigrationLog() {
          const lines = [...this.aiLogs]
          if (this.aiMigrateSummary) lines.push('摘要：' + this.aiMigrateSummary)
          if (this.aiMigrateError) lines.push('错误：' + this.aiMigrateError)
          this.copyText(lines.join('\n'), '已复制迁移日志')
        },
        copyNamespace(event) {
          const node = event.currentTarget
          navigator.clipboard.writeText(node.textContent.trim()).then(() => ElMessage.success('已复制命名空间'), () => {
            try { window.getSelection().selectAllChildren(node); ElMessage.warning('已选中命名空间，请按 Ctrl+C 复制') } catch {}
          })
        },
        copyText(text, okMsg) {
          const value = String(text || '')
          if (!value) return
          const fallback = () => {
            try {
              const ta = document.createElement('textarea')
              ta.value = value; ta.style.position = 'fixed'; ta.style.opacity = '0'
              document.body.appendChild(ta); ta.select()
              const ok = document.execCommand('copy')
              document.body.removeChild(ta)
              if (!ok) throw Error('copy')
              ElMessage.success(okMsg)
            } catch { ElMessage.warning('复制失败，请手动选中内容复制') }
          }
          if (navigator.clipboard?.writeText) {
            navigator.clipboard.writeText(value).then(() => ElMessage.success(okMsg), fallback)
          } else fallback()
        },
        downloadFile(name, text, mime) {
          try {
            const blob = new Blob([String(text || '')], { type: mime || 'text/plain;charset=utf-8' })
            const url = URL.createObjectURL(blob)
            const a = document.createElement('a')
            a.href = url; a.download = name
            document.body.appendChild(a); a.click(); document.body.removeChild(a)
            setTimeout(() => URL.revokeObjectURL(url), 1000)
          } catch { ElMessage.warning('下载失败，请使用复制功能') }
        },
        changeStorageMigration(value) {
          this.migration = null; this.plan = null; this.promptSkipped = false
          this.scPreview = null; this.plannedSC = null; this.scImage = ''
          this.error = ''
          this.newSC = value || !this.storage.length
          if (value) this.autoGrow = false
          else this.sc = this.storage[0]?.metadata.name || ''
        },
        splitStorageAddress() {
          if (this.scType === 'ceph') return
          const pasted = this.scAddress.trim().match(/^([^:/\s]+):?(\/[^\s]*)$/)
          if (pasted) { this.scAddress = pasted[1]; this.scPath = pasted[2] }
        },
        async generateMigration() {
          if (this.migrationLoading) return
          const registry = this.migrationRegistry.trim()
          if (!registry) { this.migrationError = '请填写目标私有仓库地址，例如 registry.example.com/infra-ops'; return }
          const serial = this.draftSerial
          this.migrationLoading = true; this.migrationError = ''; this.error = ''
          try {
            const result = await call(this.cluster, '/monitor/images/prompt', {}, 'post', { registry, includeStorage: this.includeStorage })
            if (serial !== this.draftSerial || registry !== this.migrationRegistry.trim()) return
            this.migration = result
            this.promptSkipped = false
          } catch (e) { if (serial === this.draftSerial) this.migrationError = e.message }
          finally { if (serial === this.draftSerial) this.migrationLoading = false }
        },
        skipPrompt() {
          if (this.busy || this.migrationLoading) return
          this.error = ''
          this.promptSkipped = true
          if (!this.migrateModeTouched) this.migrateMode = 'ai'
          if (this.step < this.steps.length - 1) this.step++
        },
        parseSSEPayload(raw) {
          if (raw && typeof raw === 'object') return raw
          const text = String(raw || '')
          try { return JSON.parse(text) } catch { return { message: text, text } }
        },
        scrollAILog() {
          const el = this.$refs.aiLogBox
          if (el) el.scrollTop = el.scrollHeight
        },
        stopAIMigrate() {
          this.aiSerial++
          if (this.aiStream) {
            try { this.aiStream.close() } catch {}
            this.aiStream = null
          }
          this.aiMigrating = false
        },
        stopAIMigrateUser() {
          if (!this.aiMigrating) return
          this.stopAIMigrate()
          this.aiMigrateError = '已停止 AI 一键迁移；已完成的本地拉取、打标或推送不会自动回滚，请按需核对本机与私有仓库。'
          this.$nextTick(this.scrollAILog)
        },
        onAIEvent(type, raw) {
          const payload = this.parseSSEPayload(raw)
          if (type === 'log') {
            const text = payload && typeof payload.text === 'string' ? payload.text : (typeof raw === 'string' ? raw : '')
            if (!text) return
            this.aiLogs.push(text)
            this.$nextTick(this.scrollAILog)
            return
          }
          if (type === 'final') {
            this.aiFinalReceived = true
            this.aiMigrateSummary = String(payload.summary || '镜像迁移完成')
            this.aiMigrateModel = String(payload.model || '')
            if (this.upgrade) {
              this.upgrade.ready = Object.entries(this.upgradeTargets).every(([name, image]) => payload.config?.images?.[name] === image)
              if (!this.upgrade.ready) this.aiMigrateError = '迁移结果与所选目标不一致，请重新检查'
              return
            }
            if (!payload.configJSON) {
              this.aiMigrateError = 'AI 迁移返回结果缺少镜像配置 JSON'
              return
            }
            this.aiResult = String(payload.configJSON)
            this.aiImportedFromAI = true
            if (payload.config && payload.config.images) {
              try { this.applyImageMap(payload.config.images, true) } catch (e) {
                this.aiMigrateError = 'AI 迁移完成，但自动导入镜像地址失败：' + e.message
              }
            }
            if (!this.aiMigrateError) ElMessage.success('AI 镜像迁移完成，已自动导入镜像配置')
            return
          }
          if (type === 'error') {
            this.aiMigrateError = (payload && payload.message) || (typeof raw === 'string' && raw) || 'AI 镜像迁移失败'
            this.$nextTick(this.scrollAILog)
          }
        },
        finishAIMigrate() {
          if (!this.aiMigrating) return
          this.aiMigrating = false
          this.aiStream = null
          if (!this.aiFinalReceived && !this.aiMigrateError) this.aiMigrateError = 'AI 迁移流意外结束，未收到完成结果'
          this.$nextTick(this.scrollAILog)
        },
        async startAIMigrate() {
          if (this.busy || this.aiMigrating || this.aiStatusLoading) return
          this.error = ''; this.aiMigrateError = ''
          const registry = this.migrationRegistry.trim()
          const upgrade = this.upgrade
          if (!upgrade && !registry) { this.aiMigrateError = '请先填写目标私有仓库地址，例如 registry.example.com/infra-ops'; return }
          if (!this.aiAvailable) {
            const serial = this.draftSerial
            await this.loadImageAIStatus()
            if (upgrade ? this.upgrade !== upgrade : serial !== this.draftSerial || !this.dialog || this.stepKey !== 'execute' || this.migrateMode !== 'ai' || registry !== this.migrationRegistry.trim()) return
            if (!this.aiAvailable) {
              this.aiMigrateError = '迁移未启动。' + this.aiBlockReason
              return
            }
          }
          if (!window.__INFRA_SSE__ || typeof window.__INFRA_SSE__.post !== 'function') {
            this.aiMigrateError = '当前环境不支持流式迁移，请使用桌面程序或改用手动导入'
            return
          }
          const components = upgrade ? Object.keys(this.upgradeTargets) : this.activeImages.map(x => x.name)
          if (this.includeStorage) components.push(scComponent)
          if (!components.length) { this.aiMigrateError = '没有可迁移的组件'; return }
          this.stopAIMigrate()
          if (upgrade) { upgrade.ready = false; upgrade.plan = '' }
          const serial = this.aiSerial
          this.aiMigrating = true; this.aiFinalReceived = false
          this.aiLogs = []; this.aiMigrateSummary = ''; this.aiMigrateModel = ''
          this.aiImportedFromAI = false; this.aiRunRegistry = this.normalizeRegistry(registry)
          this.plan = null
          const url = '/api/k8s/' + this.cluster.id + '/monitor/images/ai?rev=' + encodeURIComponent(this.cluster.revision || '')
          try {
            const request = upgrade ? { upgradeTargets: this.upgradeTargets, components } : { registry, components, includeStorage: this.includeStorage }
            this.aiStream = window.__INFRA_SSE__.post(url, request, {
              onEvent: (type, data) => { if (serial === this.aiSerial) this.onAIEvent(type, data) },
              onEnd: () => { if (serial === this.aiSerial) this.finishAIMigrate() },
              onError: (err) => {
                if (serial !== this.aiSerial) return
                if (this.aiFinalReceived) { this.aiMigrating = false; this.aiStream = null; return }
                this.stopAIMigrate()
                this.aiMigrateError = (err && err.message) || 'AI 迁移流连接失败'
                this.$nextTick(this.scrollAILog)
              },
            })
          } catch (e) {
            this.stopAIMigrate()
            this.aiMigrateError = e.message || '启动 AI 迁移失败'
          }
        },
        validateImageMap(images) {
          if (!images || typeof images !== 'object' || Array.isArray(images)) throw Error('镜像配置缺少 images 键值对')
          const active = new Set(this.images.map(x => x.name))
          const allowed = new Set([...active, ...suiteImageNames, scComponent])
          const clean = {}
          for (const [name, raw] of Object.entries(images)) {
            if (!allowed.has(name)) throw Error('不支持的组件键名：' + name)
            const image = typeof raw === 'string' ? raw.trim() : ''
            if (!image || image.length > 1024 || !migrationImageRef.test(image)) throw Error('组件 ' + name + ' 的镜像地址无效：' + String(raw || ''))
            clean[name] = image
          }
          const missing = this.images.map(x => x.name).filter(name => !Object.prototype.hasOwnProperty.call(clean, name))
          if (this.plannedSC && !clean[scComponent]) missing.push(scComponent)
          if (missing.length) throw Error('镜像配置缺少组件：' + missing.join('、'))
          return clean
        },
        applyImageMap(images, silent = false) {
          const clean = this.validateImageMap(images)
          this.scImage = clean[scComponent] || ''
          let applied = 0
          for (const x of this.images) {
            if (Object.prototype.hasOwnProperty.call(clean, x.name)) {
              x.image = clean[x.name]
              applied++
            }
          }
          this.plan = null
          if (!silent) ElMessage.success('已应用 ' + applied + ' 个组件镜像地址')
          return applied
        },
        parseAIImport(text) {
          let data
          try { data = JSON.parse(String(text || '').trim()) } catch { throw Error('JSON 解析失败，请检查括号、逗号和引号是否完整') }
          if (!data || typeof data !== 'object' || Array.isArray(data)) throw Error('JSON 顶层必须是对象')
          if (data.version !== undefined && data.version !== 1) throw Error('不支持的镜像配置版本：' + data.version)
          const activeNames = new Set(this.images.map(x => x.name))
          let images = null
          if (data.images && typeof data.images === 'object' && !Array.isArray(data.images)) {
            images = data.images
          } else if (Object.keys(data).some(k => activeNames.has(k) || suiteImageNames.includes(k))) {
            images = data
          }
          if (!images) throw Error('JSON 缺少 images 字段（需为组件名到镜像地址的键值对）')
          if (typeof data.registry === 'string' && data.registry.trim()) {
            const registry = data.registry.trim().replace(/^https?:\/\//i, '').replace(/\/+$/, '').toLowerCase()
            for (const [name, image] of Object.entries(images)) {
              if (typeof image === 'string' && image.trim() && !image.trim().toLowerCase().startsWith(registry + '/')) {
                throw Error('组件 ' + name + ' 的镜像不在配置声明的私有仓库 ' + registry + ' 下')
              }
            }
          }
          return images
        },
        fillGeneratedConfig() {
          if (!this.migration?.configJSON) return
          this.aiResult = this.migration.configJSON
          this.aiImportedFromAI = false
          this.error = ''
        },
        onJSONFile(event) {
          const file = event.target.files && event.target.files[0]
          event.target.value = ''
          if (!file) return
          const serial = this.draftSerial
          const reader = new FileReader()
          reader.onload = () => { if (serial !== this.draftSerial) return; this.aiResult = String(reader.result || ''); this.aiImportedFromAI = false; this.error = '' }
          reader.onerror = () => { if (serial === this.draftSerial) this.error = '读取 JSON 文件失败' }
          reader.readAsText(file)
        },
        async validateAndExecute() {
          if (this.busy || this.aiMigrating) return
          this.error = ''
          const text = this.aiResult.trim()
          if (text) {
            let images
            try { images = this.parseAIImport(text) } catch (e) { this.error = e.message; return }
            try { this.applyImageMap(images, true) } catch (e) { this.error = e.message; return }
          } else if (this.repair) {
            if (!this.changes.length || !this.changes.every(x => x.image.trim() && migrationImageRef.test(x.image.trim()))) {
              this.error = '请填写 AI 生成的镜像配置 JSON，或手动修改至少一个组件镜像地址'
              return
            }
          } else {
            this.error = '请粘贴 AI 生成的镜像配置 JSON'
            return
          }
          this.plan = null
          const ok = await this.submitInstall(true)
          if (ok && this.repair) await this.submitInstall(false)
        },
        async prepare(repair = false) {
          if (this.busy) return
          if (this.dialog) return
          this.repair = repair; this.dialog = true; this.error = ''
          this.pullSecrets = [...(this.infoData.imagePullSecrets || [])]
          this.busy = true
          try {
            this.images = await call(this.cluster, '/monitorimages')
            this.images = (this.images || []).map(x => ({ ...x, image: x.image || x.defaultImage || '' }))
            if (repair) {
              this.images = this.images.filter(x => x.previous)
              if (!this.images.length) this.error = '没有可修改镜像的受管组件，请先安装或补装套件。'
              return
            }
            this.storage = (await call(this.cluster, '/storageclasses')).items || []
            const installedSC = this.infoData.storageClass || ''
            const def = this.storage.find(x => x.metadata?.annotations?.['storageclass.kubernetes.io/is-default-class'] === 'true')?.metadata?.name || ''
            this.sc = installedSC || def || this.storage[0]?.metadata?.name || ''
            this.newSC = !this.storage.length
            this.autoGrow = Number(this.infoData.expandMax) > 0
            this.growMax = Number(this.infoData.expandMax) || 100
            if (installedSC && !this.storage.some(x => x.metadata?.name === installedSC)) throw Error('未找到已使用的存储类 ' + installedSC)
          } catch (e) { this.error = e.message }
          finally { this.busy = false }
        },
        async saveSC() {
          this.busy = true
          this.error = ''
          try {
            const preview = !this.scPreview
            const name = this.scName.trim()
            if (!name) throw Error('请输入存储类名称')
            this.splitStorageAddress()
            const address = this.scAddress.trim()
            const mountPath = this.scType === 'ceph' ? '' : this.scPath.trim()
            if (this.scType !== 'ceph' && (!mountPath.startsWith('/') || /[:/]/.test(address))) throw Error('请分开填写主机和以 / 开头的挂载目录')
            const spec = { name, type: this.scType, address, mountPath }
            if (!preview && this.includeStorage && this.scType !== 'ceph') {
              this.plannedSC = spec; this.autoGrow = false; this.sc = name; this.newSC = false; this.scPreview = null
              this.autoGrow = false; return
            }
            if (!address) throw Error('请输入存储地址')
            const result = await call(this.cluster, '/monitor/storageclass', {}, 'post', {
              ...spec, preview, confirm: preview ? '' : name,
            })
            if (preview) { this.scPreview = result; return }
            this.storage.push(result.storageClass)
            this.sc = name
            this.newSC = false
            this.scPreview = null
            this.autoGrow = false
          } catch(e) { this.error = e.message } finally { this.busy = false }
        },
        async loadSecrets() {
          if (this.secrets.length) return
          try {
            const serial = this.draftSerial
            const res = await call(this.cluster, '/secrets', { ns: 'infra-ops-addons' })
            if (serial === this.draftSerial) this.secrets = (res.items || []).map(s => s.metadata.name)
          } catch { /* Keep manual entry available. */ }
        },
        prevStep() {
          if (this.busy || this.aiMigrating || this.step <= 0) return
          this.step--
          this.error = ''
        },
        jumpStep(index) {
          if (this.busy || this.aiMigrating || index < 0 || index >= this.step) return
          this.step = index
          this.error = ''
        },
        nextStep() {
          if (this.busy || this.aiMigrating) return
          this.error = ''
          const key = this.stepKey
          if (key === 'prompt') {
            if (this.promptSkipped) {
              if (this.step < this.steps.length - 1) this.step++
              return
            }
            if (!this.migration?.prompt || !this.migration?.config?.images) {
              this.error = this.repair ? '请填写私仓地址并生成提示词，或点击「跳过提示词」' : '请填写私有仓库地址并点击「生成提示词」，或点击「跳过提示词」'
              return
            }
            if (this.normalizeRegistry(this.migrationRegistry) !== this.migration.registry) {
              this.migration = null
              this.error = '私仓地址已变化，请重新生成提示词或点击「跳过提示词」'
              return
            }
          } else if (key === 'storage') {
            if (this.newSC) { this.error = '请先完成或取消存储类创建'; return }
            if (this.autoGrow && (!this.canGrow || !Number.isInteger(this.growMax))) { this.error = '请检查扩容能力及上限'; return }
            if (!this.sc) { this.error = '请选择存储类 StorageClass'; return }
          } else if (key === 'credentials') {
            if (this.registryFilled && !this.registryValid) {
              this.error = '创建仓库拉取凭证需同时填写凭据名称、仓库地址、用户名和密码或访问令牌；不需要时请全部留空'
              return
            }
          }
          if (this.step < this.steps.length - 1) this.step++
        },
        async submitInstall(preview) {
          if (this.busy) return false
          if (!preview && !this.plan) return false
          this.error = ''
          this.busy = true
          try {
            if (this.repair) {
              const rows = await this.patchImages(this.changes, preview)
              if (preview) {
                this.plan = rows
                return true
              }
              this.dialog = false
              ElMessage.success('已提交镜像变更，等待组件滚动更新完成')
              this.$emit('refresh')
              this.loadInfo()
              return true
            }
            const images = Object.fromEntries(this.images.map(x => [x.name, x.image.trim()]))
            const payload = {
              newStorage: this.plannedSC ? { ...this.plannedSC, image: this.scImage } : null,
              acceptedImpact: this.impactAccepted ? this.review?.pressure?.impact : '', storageClass: this.sc, expandMax: this.autoGrow ? this.growMax : 0, images, preview, preflight: preview, confirm: preview ? '' : 'infra-ops-addons',
              imagePullSecrets: this.pullSecrets,
              pullSecretName: this.registryFilled ? this.pullSecretName.trim() : '',
              registryServer: this.registryFilled ? this.registryServer.trim() : '',
              registryUsername: this.registryFilled ? this.registryUsername.trim() : '',
              registryPassword: this.registryFilled ? this.registryPassword : '',
            }
            const rows = await call(this.cluster, '/monitor/install', {}, 'post', payload)
            if (preview) {
              if (!rows?.plan?.length || !rows.sched) throw Error('预检报告不完整，请重试')
              this.impactAccepted = false
              this.review = rows
              this.plan = rows.plan
              return true
            }
            if (!rows?.accepted || !rows?.task) throw Error('后台安装任务未启动，请重试')
            this.installTaskLocal = rows.task
            this.taskDismissed = 0
            this.dialog = false
            this.registryPassword = ''
            ElMessage.success('安装任务已在后台执行，可关闭弹窗或继续其他操作')
            this.$emit('refresh')
            this.loadInfo()
            return true
          } catch (e) { this.error = e.message; if (preview) this.plan = null; this.$emit('refresh'); return false }
          finally { this.busy = false }
        },
        async runUninstall(preview) {
          if (this.busy) return
          if (preview) {
            this.removal = { confirm: '', plan: '', names: [], skipped: [], error: '' }
            this.uninstalling = true
          }
          const r = this.removal
          if (!r || (!preview && (!r.plan || r.confirm !== 'infra-ops-addons'))) return
          this.busy = true
          try {
            const result = await call(this.cluster, '/monitor/uninstall', {}, 'post', { preview, plan: r.plan, confirm: r.confirm })
            if (preview) { Object.assign(r, result); return }
            this.uninstalling = false
            ElMessage.success('已提交 ' + result.names.length + ' 项卸载请求，等待集群清理')
            this.$emit('refresh')
            this.loadInfo()
          } catch (e) { r.error = e.message; r.plan = ''; this.$emit('refresh') }
          finally { this.busy = false }
        },
        certText(c) {
          if (c.expired) return '已过期 ' + Math.abs(Math.round(c.daysLeft)) + ' 天'
          return '剩余 ' + Math.max(0, Math.round(c.daysLeft)) + ' 天'
        },
      },
      template: `<div class="kmon-panel">
        <div class="kmon-panel-head">
          <div><h2>套件管理</h2><small>{{ cluster.name }} / <span class="kmon-copy-ns" @dblclick.stop="copyNamespace">infra-ops-addons</span></small></div>
          <div class="kmon-tools">
            <span class="kmon-pill" :class="stateTone">{{ state }}</span>
            <el-button v-if="!installed" type="primary" :loading="installRunning" :disabled="installRunning" @click="prepare(false)">{{ installRunning ? '后台安装中…' : '一键安装监控套件' }}</el-button>
            <template v-else>
              <el-button type="primary" :loading="installRunning" :disabled="installRunning" @click="checkUpgrade(false)">{{ installRunning ? '后台安装中…' : '增量升级' }}</el-button>
              <el-button :disabled="installRunning" @click="prepare(false)">完整修复</el-button>
              <el-button @click="prepare(true)">修改镜像</el-button>
            </template>
            <el-button v-if="installed || pods.length" @click="podDrawer = true">查看套件 Pod</el-button>
            <el-button @click="$emit('refresh')" :loading="loading">重新检测</el-button>
          </div>
        </div>
        <el-alert v-if="error && !dialog && !uninstalling" type="warning" :closable="false" :title="error" class="kmon-mb"/>
        <el-alert v-if="adapterCheck" :type="adapterCheck.type" :title="adapterCheck.text" @close="stopAdapterCheck" class="kmon-mb">
          <el-button v-if="adapterCheck.type==='warning'" link type="primary" @click="verifyAdapter">重新检测</el-button>
          <el-button v-if="adapterCheck.type==='success'" link type="primary" @click="$emit('navigate','notify')">查看发送记录 →</el-button>
        </el-alert>
        <el-alert v-if="needsUpgradeHint" type="info" :closable="false" :title="needsUpgradeHint" class="kmon-mb"/>
        <div v-if="installTaskVisible" class="kmon-install-task" :class="installTask.status">
          <span class="kmon-task-dot" :class="installTask.status"></span>
          <div>
            <b>{{ installTask.status === 'running' ? '后台安装任务进行中' : installTask.status === 'succeeded' ? '后台安装任务已完成' : '后台安装任务失败' }}</b>
            <small v-if="installTask.status === 'running'">{{ installTask.message || '正在后台执行安装…' }} · 开始于 {{ time(installTask.startedAt) }}</small>
            <small v-else-if="installTask.status === 'succeeded'">{{ installTask.message || '监控套件已提交，等待组件就绪' }} · 完成于 {{ time(installTask.finishedAt) }}</small>
            <small v-else class="kmon-bad-text">{{ installTask.error || '安装失败' }}</small>
            <kube-monitor-task-steps :steps="installTask.steps"/>
          </div>
          <el-button v-if="installTask.status !== 'running'" text size="small" @click="taskDismissed = installTask.startedAt">关闭</el-button>
        </div>
        <el-alert v-if="expiredCerts.length" type="error" :closable="false" class="kmon-mb" :title="'kubelet 服务证书过期 · ' + expiredCerts.length + ' 个节点'">
          <div>证书过期会导致 cAdvisor / kubelet 指标抓取失败；请核对节点时间并续签 kubelet 服务证书。平台默认保持 TLS 校验，不会自动关闭校验，也不会修改集群证书。</div>
          <div class="kmon-chip-row"><span v-for="c in expiredCerts" :key="c.node" class="kmon-matcher">{{ c.node }} · 到期 {{ time(c.expiresAt) }}</span></div>
        </el-alert>
        <div class="kmon-mini-kpis">
          <div><small>套件状态</small><b :class="{ 'kmon-bad-text': state === '需排查' || state === '检测失败' }">{{ state }}</b><span>命名空间 infra-ops-addons</span></div>
          <div><small>组件就绪</small><b>{{ compsReady }} / {{ suiteComps.length }}</b><span>Deployment / DaemonSet</span></div>
          <div><small>采集目标</small><b>{{ targets.length ? (targets.length - failed.length) + ' / ' + targets.length : '—' }}</b><span>{{ failed.length ? failed.length + ' 个抓取失败' : '全部正常' }}</span></div>
          <div><small>最近样本</small><b>{{ latest ? time(latest) : '暂无采样' }}</b><span>SSE 每 30 秒刷新</span></div>
        </div>
        <div class="kmon-grid-2 kmon-suite-grid">
          <section class="kmon-card">
            <header><b>套件架构与采集流</b><small>关闭桌面程序后仍持续采集与告警</small></header>
            <div class="kmon-flow">
              <div><small>存储引擎</small><b>VictoriaMetrics</b><span>单节点 vmsingle · 保留 7 天 · vm-data 20Gi</span></div>
              <div><small>采集代理</small><b>vmagent</b><span>节点 / 容器 / kubelet / kube-state-metrics / 自监控</span></div>
              <div><small>告警评估与路由</small><b>vmalert + Alertmanager</b><span>规则 ConfigMap 热重载 · 去重 / 静默 / 分组</span></div>
              <div><small>通知与历史</small><b>notify-adapter</b><span>钉钉 / 企业微信 / 飞书 / SMTP / Webhook · 持久化记录</span></div>
              <div><small>证书探针</small><b>cert-prober</b><span>真实 TLS 握手读取 kubelet 10250 证书有效期</span></div>
            </div>
            <div class="kmon-flow-stats" v-if="report?.source">
              <div><small>采集范围</small><b>{{ num(report.nodes, 0) }} 节点 · {{ num(report.podCount, 0) }} Pod</b></div>
              <div><small>近 2 分钟写入速率</small><b>{{ num(report.sent, 2) }} KiB/s</b></div>
              <div><small>vmagent 待发送</small><b>{{ fmtUnit(report.pending,'MiB') }}</b></div>
              <div><small>镜像拉取凭据</small><b>{{ (infoData.imagePullSecrets || []).length ? infoData.imagePullSecrets.join('、') : '未配置 imagePullSecrets' }}</b></div>
            </div>
          </section>
          <section class="kmon-card">
            <header><b>组件与 Pod · {{ compsReady }} / {{ suiteComps.length }} 就绪</b><small>仅展示 infra-ops 受管资源</small></header>
            <div class="kmon-comp-list">
              <div v-for="c in suiteComps" :key="c.name">
                <b>{{ c.name }}</b>
                <span class="kmon-sub">{{ c.image || c.kind || '组件' }}</span>
                <span class="kmon-pill" :class="(c.ready || c.podReady) ? 'ok' : c.installed ? 'warn' : 'idle'">{{ (c.ready || c.podReady) ? '已就绪' : c.installed ? (c.podReason || '未就绪') : '未安装' }}</span>
              </div>
              <div v-if="!suiteComps.length" class="kmon-empty-inline">尚未发现受管组件，点击右上角「一键安装监控套件」。</div>
            </div>
            <div class="kmon-danger-row">
              <div><b>卸载套件</b><small>删除 infra-ops-addons 命名空间内的受管资源、PVC 与集群 RBAC</small></div>
              <el-button type="danger" plain :disabled="busy || !installed" @click="runUninstall(true)">卸载套件</el-button>
            </div>
          </section>
        </div>
        <section class="kmon-card">
          <header><b>健康检查</b><small>采集链路的样本、目标与套件组件状态</small></header>
          <div class="kmon-check-grid">
            <article v-for="c in checks" :key="c.key + c.name" :class="{bad: !c.ok}">
              <div><b>{{ c.name }}</b><span class="kmon-pill" :class="c.ok ? 'ok' : (c.bad ? 'bad' : 'idle')">{{ c.ok ? '正常' : c.bad ? (c.kind === 'cert' ? '异常' : '抓取失败') : (c.ts ? '采样滞后' : '无数据') }}</span></div>
              <small>{{ c.desc }}<template v-if="c.ts"> · 最近样本 {{ time(c.ts) }}</template></small>
              <p v-if="!c.ok && report?.source">{{ c.hint }}</p>
            </article>
          </div>
        </section>
        <section class="kmon-card" v-if="certificates.length">
          <header><b>kubelet 证书诊断</b><small>来自 cert-prober 对节点 10250 端口的真实 TLS 证书读取</small></header>
          <div class="kmon-table-wrap">
            <table class="kmon-table">
              <thead><tr><th>节点</th><th>证书到期时间</th><th>剩余有效期</th><th>状态</th></tr></thead>
              <tbody>
                <tr v-for="c in certificates" :key="c.node">
                  <td><b>{{ c.node }}</b></td><td>{{ time(c.expiresAt) }}</td><td>{{ certText(c) }}</td>
                  <td><span class="kmon-pill" :class="c.expired ? 'bad' : c.expiring ? 'warn' : 'ok'">{{ c.expired ? '已过期' : c.expiring ? '即将过期' : '有效' }}</span></td>
                </tr>
              </tbody>
            </table>
          </div>
        </section>
        <el-drawer v-model="podDrawer" append-to-body destroy-on-close size="min(900px,95vw)" title="套件 Pod" @close="pendingPod = null; podSearch = ''">
          <div class="wl-detail kmon-suite-pods">
            <header>
              <b class="kmon-copy-ns" @dblclick.stop="copyNamespace">infra-ops-addons</b>
              <span>{{ cluster.name }}</span>
              <span v-if="pods.length">就绪 {{ pods.filter(p => p.ready).length }} / {{ pods.length }}</span>
            </header>
            <el-alert v-if="report?.podError" type="error" :closable="false" :title="report.podError"/>
            <div v-else-if="!pods.length" class="kmon-empty-inline">{{ report?.view !== 'suite' ? '正在加载套件 Pod…' : (report.error || '当前没有套件 Pod') }}</div>
            <template v-else>
              <div class="wl-tools">
                <b>套件 Pod · {{ visiblePods.length }} / {{ pods.length }}</b>
                <el-input v-model="podSearch" style="width:280px" clearable placeholder="搜索 Pod、组件、节点或原因"/>
              </div>
              <div class="kmon-table-wrap" v-loading="!!pendingPod">
                <table class="kmon-table">
                  <thead><tr><th>Pod / 组件</th><th>所在节点</th><th>状态</th><th>操作</th></tr></thead>
                  <tbody>
                    <tr v-for="p in visiblePods" :key="p.name">
                      <td><b>{{ p.name }}</b><small>{{ p.app }}</small></td>
                      <td>{{ p.node || '待调度' }}</td>
                      <td>
                        <span class="kmon-pill" :class="p.ready ? 'ok' : 'warn'">{{ p.ready ? '已就绪' : '未就绪' }}</span>
                        <small v-if="!p.ready && p.reason">{{ p.reason }}</small>
                      </td>
                      <td class="kmon-row-actions">
                        <el-button link type="primary" @click="inspectPod(p.name, false)">详情</el-button>
                        <el-button link type="primary" @click="inspectPod(p.name, true)">容器日志</el-button>
                      </td>
                    </tr>
                  </tbody>
                </table>
                <div v-if="!visiblePods.length" class="kmon-empty-inline">没有匹配的 Pod</div>
              </div>
            </template>
          </div>
        </el-drawer>

        <el-dialog v-if="upgrade" :model-value="true" append-to-body class="kmon-dialog kmon-upgrade" width="min(860px,95vw)" title="增量升级" :show-close="!busy && !aiMigrating" :close-on-click-modal="false" :close-on-press-escape="!busy && !aiMigrating" @close="upgrade = null">
          <div class="kmon-form">
            <div class="kmon-tools">
              <b v-if="upgrade.adapterOnly">飞书卡片 · 仅检查通知适配器</b>
              <el-radio-group v-else :model-value="upgrade.images" :disabled="busy || aiMigrating || aiStatusLoading" @change="checkUpgrade($event)">
                <el-radio-button :label="false">配置与脚本</el-radio-button>
                <el-radio-button :label="true">镜像版本</el-radio-button>
              </el-radio-group>
              <el-button :disabled="busy || aiMigrating || aiStatusLoading" :loading="upgrade.loading" @click="checkUpgrade(upgrade.images, upgrade.adapterOnly)">重新检测</el-button>
            </div>
            <div class="kmon-note">{{ cluster.name }} / infra-ops-addons · 保留现有存储、私仓路径、拉取凭据、告警规则和通知渠道。</div>
            <div v-if="upgrade.loading" class="kmon-empty-inline">{{ upgrade.images ? '正在比较当前镜像与上游兼容版本…' : '正在检查已部署的配置和脚本…' }}</div>
            <template v-else-if="upgrade.rows.length">
              <div class="kmon-table-wrap">
                <table class="kmon-table">
                  <thead><tr><th>组件 · 已选 {{ upgradeRows.length }}</th><th>{{ upgrade.images ? '当前镜像' : '受管文件' }}</th><th>{{ upgrade.images ? '目标版本' : '变更' }}</th></tr></thead>
                  <tbody><tr v-for="x in upgrade.rows" :key="x.name" :class="{selected:x.selected}">
                    <td><el-checkbox v-model="x.selected" :disabled="!(x.changed || x.target) || busy || aiMigrating || aiStatusLoading" @change="clearUpgradePlan">{{ x.name }}</el-checkbox></td>
                    <td>{{ upgrade.images ? (x.previous || '—') : x.file }}</td>
                    <td><span v-if="x.note" class="kmon-sub">{{ x.note }}</span>
                      <span v-else-if="x.target" class="kmon-pill info" :data-infra-value="x.target">{{ x.tag }}</span>
                      <span v-else-if="x.changed" class="kmon-pill warn">{{ x.configChanged ? '更新并重启' : '重新加载' }}</span>
                      <span v-else-if="x.feishuCardsReady" class="kmon-pill ok">飞书卡片已启用</span>
                      <span v-else class="kmon-pill ok">无变化</span></td>
                  </tr></tbody>
                </table>
              </div>
              <div v-if="!upgradeRows.length" class="kmon-note">{{ upgrade.rows.some(x=>x.changed || x.target) ? '请选择要升级的组件。' : '未检测到可直接升级的项目。' }}</div>
              <template v-else-if="upgrade.images && Object.keys(upgradeTargets).length">
                <div class="kmon-tools">
                  <el-button :disabled="busy || aiMigrating || aiStatusLoading" @click="upgradePrompt">生成增量提示词</el-button>
                  <el-button v-if="upgrade.prompt" @click="copyText(upgrade.prompt,'已复制增量提示词')">复制提示词</el-button>
                  <el-button v-if="!aiMigrating" :loading="aiStatusLoading" :disabled="busy" @click="startAIMigrate">AI 迁移所选镜像</el-button>
                  <el-button v-else @click="stopAIMigrateUser">停止迁移</el-button>
                </div>
                <el-input v-if="upgrade.prompt" type="textarea" :rows="4" readonly :model-value="upgrade.prompt"/>
                <div v-if="aiLogs.length" class="kmon-plan" ref="aiLogBox"><code v-for="(line,i) in aiLogs" :key="i">{{ line }}</code></div>
                <el-alert v-if="aiMigrateError" type="warning" :closable="false" :title="aiMigrateError"/>
                <el-checkbox v-model="upgrade.ready" :disabled="busy || aiMigrating || aiStatusLoading" @change="upgrade.plan=''">已确认所选目标镜像在私仓可用，可直接升级</el-checkbox>
              </template>
              <div v-if="upgrade.plan" class="kmon-plan">
                <b>预检通过，以下组件将重新启动，可能短暂中断服务</b>
                <code v-for="x in upgradeRows" :key="x.name">{{ x.name }} · {{ x.target || x.file }}</code>
              </div>
            </template>
            <el-alert v-if="upgrade.error" type="error" :closable="false" :title="upgrade.error"/>
          </div>
          <template #footer>
            <el-button :disabled="busy || aiMigrating" @click="upgrade=null">取消</el-button>
            <el-button type="primary" :loading="busy" :disabled="upgrade.stale || !upgradeRows.length || aiMigrating || aiStatusLoading || installRunning || (Object.keys(upgradeTargets).length>0 && !upgrade.ready)" @click="applyUpgrade">{{ upgrade.plan ? '确认升级' : '预检所选组件' }}</el-button>
          </template>
        </el-dialog>

        <el-dialog v-model="dialog" append-to-body class="kmon-dialog" width="min(880px,95vw)" :title="repair ? '修改套件镜像' : (installed ? '完整修复监控套件' : '安装监控套件')" :show-close="!busy && !aiMigrating" :close-on-click-modal="false" :close-on-press-escape="!busy && !aiMigrating">
          <div class="kmon-wizard">
            <div class="kmon-wizard-steps">
              <div v-for="(s, i) in steps" :key="s.key" class="kmon-wizard-step" :class="{ active: step === i, done: i < step }" @click="jumpStep(i)">
                <span class="kmon-wizard-num">{{ i < step ? '✓' : i + 1 }}</span>
                <div class="kmon-wizard-label"><b>{{ s.title }}</b><small>{{ s.desc }}</small></div>
              </div>
            </div>
            <div class="kmon-form kmon-wizard-body">
              <div class="kmon-note">目标命名空间：<b class="kmon-copy-ns" @dblclick.stop="copyNamespace">infra-ops-addons</b></div>

              <template v-if="stepKey === 'prompt'">
                <div class="kmon-migration">
                  <div class="kmon-section-title kmon-migration-title">私有仓库镜像迁移 · 生成提示词 <small>填写目标私仓并生成提示词；把提示词交给 AI 在本机拉取、改 tag 推送并生成镜像配置 JSON</small></div>
                  <el-checkbox class="kmon-sc-include" v-if="!repair && !infoData.storageClass" v-model="includeStorage" :disabled="busy || migrationLoading" @change="changeStorageMigration">新建存储类 · 同步迁移官方 NFS / NAS 供给器镜像</el-checkbox>
                  <div v-if="includeStorage" class="kmon-note">已加入官方供给器镜像。可直接跳过提示词，在最后一步调用已接入的 AI 迁移。</div>
                  <div class="kmon-migration-row">
                    <el-input v-model="migrationRegistry" :disabled="busy || migrationLoading" placeholder="registry.example.com/infra-ops" clearable @keyup.enter="generateMigration"/>
                    <el-button :loading="projectCheck?.loading" :disabled="busy || migrationLoading || aiMigrating || !migrationRegistry.trim()" @click="checkProject">检查项目</el-button>
                    <el-button type="primary" :loading="migrationLoading" :disabled="busy || !migrationRegistry.trim()" @click="generateMigration">生成提示词</el-button>
                    <el-button :disabled="busy || migrationLoading" @click="skipPrompt">跳过提示词</el-button>
                  </div>
                  <el-alert v-if="projectCheck?.message" :type="projectCheck.type" :title="projectCheck.message" show-icon :closable="false"/>
                  <div v-if="promptSkipped" class="kmon-note">已跳过提示词：继续下一步后，可在最后一步填写私仓并使用 AI 一键生成并导入，或手动导入镜像配置 JSON。</div>
                  <el-alert v-if="migrationError" type="warning" :closable="false" :title="migrationError"/>
                  <div v-if="migration" class="kmon-migration-result">
                    <div class="kmon-migration-head">
                      <div>目标私仓：<span class="kmon-copy-ns" :data-infra-tip="migration.registry" @dblclick.stop="copyText(migration.registry, '已复制私有仓库地址')">{{ migration.registry }}</span></div>
                      <div class="kmon-migration-stats">
                        <span class="kmon-pill" :class="migrationResolved === migration.items.length ? 'ok' : 'warn'">上游版本 {{ migrationResolved }} / {{ migration.items.length }}</span>
                        <span class="kmon-pill ok">镜像配置 {{ migration.items.length }} 项</span>
                      </div>
                    </div>
                    <div v-if="migration.warnings?.length" class="kmon-migration-warnings">
                      <div v-for="(w, i) in migration.warnings" :key="i">{{ w }}</div>
                    </div>
                    <div class="kmon-migration-map">
                      <div v-for="it in migration.items" :key="it.name" class="kmon-migration-item">
                        <b>{{ it.name }}</b>
                        <span class="kmon-migration-source">{{ it.source }}</span>
                        <span class="kmon-migration-arrow">→</span>
                        <code>{{ it.target }}</code>
                        <span class="kmon-pill" :class="it.resolved ? 'ok' : 'warn'">{{ it.resolved ? 'Hub 版本' : '内置版本' }}</span>
                      </div>
                    </div>
                    <div class="kmon-migration-actions">
                      <el-button type="primary" size="small" @click="copyText(migration.prompt, '已复制提示词')">复制提示词</el-button>
                      <el-button size="small" @click="downloadFile('infra-ops-monitor-migration.md', migration.prompt, 'text/markdown;charset=utf-8')">下载提示词</el-button>
                      <el-button size="small" @click="copyText(migration.configJSON, '已复制预期 JSON')">复制预期 JSON</el-button>
                      <el-button size="small" @click="downloadFile('infra-ops-monitor-images.json', migration.configJSON, 'application/json;charset=utf-8')">下载预期 JSON</el-button>
                    </div>
                    <details class="kmon-migration-preview">
                      <summary>查看提示词内容</summary>
                      <pre>{{ migration.prompt }}</pre>
                    </details>
                    <details class="kmon-migration-preview">
                      <summary>查看预期镜像配置 JSON</summary>
                      <pre>{{ migration.configJSON }}</pre>
                    </details>
                  </div>
                  <div class="kmon-note">返回上一步会保留已填内容。关闭弹窗后清空本次草稿。</div>
                </div>
              </template>

              <template v-else-if="stepKey === 'storage'">
                <div class="kmon-note">套件独立部署 VictoriaMetrics、vmagent、kube-state-metrics、node-exporter、vmalert、Alertmanager、notify-adapter 与 cert-prober；不会干扰其他命名空间中的 Prometheus/Grafana。升级会保留已有 PVC（vm-data / alertmanager-data / notify-adapter-data）、通知渠道 Secret 与告警规则 ConfigMap。</div>
                <div v-if="plannedSC && !newSC" class="kmon-note">
                  <b>{{ plannedSC.name }} · 待创建</b>　{{ plannedSC.address }}:{{ plannedSC.mountPath }}
                  <el-button text @click="plannedSC=null;newSC=true;scPreview=null;sc=storage[0]?.metadata.name || ''">修改</el-button>
                  <div>核对安装配置后，使用迁移后的私仓镜像创建供给器与存储类。</div>
                </div>
                <div v-else-if="!newSC" class="kmon-form-grid">
                  <label>存储类 StorageClass
                    <el-select v-model="sc" filterable :disabled="busy || !!infoData.storageClass" @change="autoGrow=false" placeholder="选择动态存储类">
                      <el-option v-for="x in storage" :key="x.metadata.name" :label="x.metadata.name + (x.metadata.annotations?.['storageclass.kubernetes.io/is-default-class'] === 'true' ? '（默认）' : '')" :value="x.metadata.name"/>
                    </el-select>
                  </label>
                  <label v-if="installed">当前存储类<el-input :model-value="infoData.storageClass || '—'" disabled/></label>
                  <el-button v-if="!infoData.storageClass" style="align-self:end" :disabled="busy" @click="newSC=true;scPreview=null;error=''">＋ 新建 StorageClass</el-button>
                </div>
                <section v-else class="kmon-sc-editor">
                  <div class="kmon-section-title">新建存储类 <small>不改变集群默认存储类</small></div>
                  <div class="kmon-form-grid">
                    <label>SC 名称<el-input v-model="scName" :disabled="busy || !!scPreview" placeholder="infra-ops-storage"/></label>
                    <label>存储类型
                      <el-radio-group v-model="scType" :disabled="busy || !!scPreview" @change="error=''">
                        <el-radio-button label="nfs">NFS</el-radio-button>
                        <el-radio-button label="ceph">Ceph</el-radio-button>
                        <el-radio-button label="nas">NAS</el-radio-button>
                      </el-radio-group>
                    </label>
                  </div>
                  <template v-if="scType === 'ceph'">
                    <label>Rook 命名空间 / 块存储池<el-input v-model="scAddress" :disabled="busy || !!scPreview" placeholder="rook-ceph/replicapool"/></label>
                    <small>复用已安装的 RBD CSI 和标准 Rook 凭据，删除 PVC 后保留卷。</small>
                  </template>
                  <template v-else>
                    <div class="kmon-form-grid">
                      <label>{{ scType==='nas' ? 'NAS 挂载域名' : 'NFS 地址' }}
                        <el-input v-model="scAddress" :disabled="busy || !!scPreview" @blur="splitStorageAddress" :placeholder="scType==='nas' ? 'example.nas.aliyuncs.com' : '172.16.0.13 或主机名'"/>
                      </label>
                      <label>挂载目录
                        <el-input v-model="scPath" :disabled="busy || !!scPreview" placeholder="/data/storageclass"/>
                      </label>
                    </div>
                    <small>支持粘贴完整地址自动拆分。目录须已存在且可写，节点需支持 NFSv4。每个 PVC 分配子目录，删除时归档。</small>
                  </template>
                  <div v-if="scPreview" class="kmon-note">
                    <b>{{ scPreview.storageClass.provisioner }}</b> · 回收策略 {{ scPreview.storageClass.reclaimPolicy }}
                    <template v-if="scPreview.image">
                      <div>供给器部署到 {{ scPreview.namespace }}，新增集群级 PV 创建、删除和 PVC 更新权限。卸载套件后保留。</div>
                      <div>挂载地址 {{ scPreview.address }}</div><div>{{ includeStorage ? '官方源镜像（安装时使用迁移后的私仓地址）' : '内置镜像' }} {{ scPreview.image }}</div>
                      <div v-if="scPreview.newNamespace">命名空间尚未创建，内部资源暂未执行试运行。</div>
                      <div>尚未验证镜像拉取和节点挂载。供给器就绪后才能分配卷。</div>
                    </template>
                    <div v-else>已找到驱动和存储池。凭据可用性和实际分卷需创建 PVC 后验证。</div>
                    <details><summary>资源清单 · {{ scPreview.plan.length }} 项</summary>
                      <div v-for="row in scPreview.plan" :key="row">{{ row }}</div>
                    </details>
                  </div>
                  <div class="kmon-sc-actions">
                    <el-button :disabled="busy" @click="scPreview ? scPreview=null : newSC=false;error=''">{{ scPreview ? '返回修改' : '取消新建' }}</el-button>
                    <el-button type="primary" :disabled="!scName.trim() || !scAddress.trim()" :loading="busy" @click="saveSC">{{ scPreview ? (includeStorage && scType !== 'ceph' ? '加入安装计划' : '确认创建') : '预检存储类' }}</el-button>
                  </div>
                </section>
                <div v-if="!newSC && (plannedSC || selectedStorage?.provisioner?.startsWith('infra-ops.io/infra-ops-nfs-'))" class="kmon-note">NFS / NAS 使用共享目录，实际容量由存储端余量和配额决定，无需设置 PVC 自动扩容。</div>
                <template v-else-if="selectedStorage && !newSC">
                  <div class="kmon-note">{{ selectedStorage.provisioner }} · {{ canGrow ? '允许申请扩容，需驱动支持' : '未启用动态扩容' }}</div>
                  <el-checkbox v-model="autoGrow" :disabled="busy || (!canGrow && !autoGrow)">自动扩容 VictoriaMetrics 数据卷</el-checkbox>
                  <label v-if="autoGrow">上限（GiB） <el-input-number v-model="growMax" :min="21" :max="16384" :precision="0" :disabled="busy"/></label>
                  <div v-if="autoGrow" class="kmon-warning-box">仅 vm-data。使用率达到 80% 时申请增加 50%，每小时最多一次。依赖有效的 PVC 容量指标，扩容可能增加费用，无法自动缩容。</div>
                </template>
                <details v-if="infoData.limits" class="kmon-migration-preview">
                  <summary>组件资源上限 · 单个 Pod</summary>
                  <div class="kmon-check-grid">
                    <div v-for="(v,name) in infoData.limits" :key="name">{{ name }}<b>CPU {{ v[0] }} · 内存 {{ v[1] }}</b></div>
                  </div>
                </details>
                <div class="kmon-note">提交前会试建命名空间和集群级 RBAC；已有受管资源按清单指纹原地更新，PVC 与用户配置保留。卸载才会删除命名空间及其内全部资源。</div>
                <div class="kmon-note">Kubelet 和 cAdvisor 采集强制校验 TLS 证书。证书过期或不受信任时，相关指标将无法采集。</div>
              </template>

              <template v-else-if="stepKey === 'credentials'">
                <div class="kmon-note">选择已有镜像拉取 Secret，或填写仓库凭证由平台新建 dockerconfigjson Secret。如果集群节点可匿名或通过节点配置拉取镜像，不需要凭证时可全部留空直接进入下一步。</div>
                <div class="kmon-section-title">私有仓库与 imagePullSecrets</div>
                <div class="kmon-note" v-if="plannedSC">供给器有独立命名空间，无法直接引用套件已有 Secret。需要认证时请在下方新建凭据，将同时写入供给器命名空间，并随供给器保留。</div>
                <label>引用已有镜像拉取 Secret（可多选，仅当前命名空间内）
                  <el-select v-model="pullSecrets" multiple filterable allow-create default-first-option :disabled="busy" placeholder="例如 registry-pull-secret" @focus="loadSecrets">
                    <el-option v-for="s in Array.from(new Set([...secrets, ...pullSecrets]))" :key="s" :label="s" :value="s"/>
                  </el-select>
                </label>
                <div class="kmon-note">如需新建拉取凭证（kubernetes.io/dockerconfigjson Secret），填写以下字段；镜像仓库地址可参考私仓提示词中的地址，如不需要拉取凭证可全部留空。</div>
                <div class="kmon-form-grid">
                  <label>拉取凭证 Secret 名称<el-input v-model="pullSecretName" :disabled="busy" placeholder="请输入凭据名称"/></label>
                  <label>镜像仓库地址<el-input v-model="registryServer" :disabled="busy" :placeholder="migration?.registry ? migration.registry.split('/')[0] : 'registry.example.com'"/></label>
                  <label>仓库用户名<el-input v-model="registryUsername" :disabled="busy" placeholder="robot$infra-ops"/></label>
                  <label>仓库密码 / 访问令牌<el-input v-model="registryPassword" type="password" show-password :disabled="busy" placeholder="留空表示不新建凭证"/></label>
                </div>
                <div class="kmon-note">凭证写入集群 Secret，不写入普通 ConfigMap，也不会回显到前端或日志；不需要凭据时保持全部留空即可。</div>
              </template>

              <template v-else-if="plan && !repair && review">
                <div class="kmon-section-title">安装配置确认 · {{ cluster.name }} <el-tag type="info">未提交变更</el-tag></div>
                <section v-if="review.pressure" class="kmon-impact">
                  <div class="kmon-section-title">集群影响评估 <el-tag :type="({ok:'success',bad:'danger'})[review.pressure.impact] || 'warning'">{{ ({ok:'资源风险较低',warn:'需要关注',bad:'资源风险高',unknown:'数据不足'})[review.pressure.impact] }}</el-tag></div>
                  <div class="kmon-note">已识别 {{ review.pressure.existing }} 个套件 Pod · {{ review.pressure.sampled ? '已采样 '+review.pressure.sampled+' 个节点，CPU / 内存最高使用率 '+review.pressure.peak+'%' : '无节点实测数据，仅按资源请求估算' }}。水位不含历史峰值和临时负载。</div>
                  <kube-monitor-pressure :pressure="review.pressure"/>
                  <div class="kmon-note">套件在专用命名空间运行，不修改业务控制器。会创建集群级 RBAC、在各 Linux 节点部署采集器，持续访问 API Server 和 kubelet，共享 CPU、内存、网络与存储带宽。{{ review.newStorage ? '新增集群级存储类与供给器，卸载监控后保留。' : '' }}</div>
                  <el-checkbox v-if="review.pressure.impact !== 'ok'" v-model="impactAccepted" :disabled="busy">已核对资源风险，仍要继续</el-checkbox>
                </section>
                <div class="kmon-check-grid">
                  <div>Linux 节点就绪<b>{{ review.ready }} / {{ review.linux }}</b>就绪且未封锁 {{ review.sched }} 台</div>
                  <div>预计套件总规模<b>{{ review.pods }} 个 Pod</b>含每台 Linux 节点一个采集器</div>
                  <div>资源请求合计<b>{{ fmtUnit(review.pods * 50,'m') }} · {{ fmtUnit(review.pods * 64,'MiB') }}</b>全部组件均有 CPU、内存上限</div>
                  <div>持久化申请<b>3 个 PVC · 22 GiB</b>新装申请量，升级保留已有卷</div>
                </div>
                <div class="kmon-note" v-if="review.newStorage">新建 {{ sc }} · {{ review.newStorage.address }}<br>供给器镜像 {{ review.newStorage.image }}<br>独立命名空间 {{ review.newStorage.namespace }}{{ registryFilled ? '，同步创建拉取凭据' : '' }}。卸载监控套件时保留。</div>
                <div class="kmon-note"><b>{{ sc }}</b> · {{ review.driver }} · {{ review.binding || 'Immediate' }} · 回收策略 {{ review.reclaim || 'Delete' }}</div>
                <el-alert v-if="review.nfsSubdir || review.newStorage?.image" type="info" :closable="false" title="NFS / NAS 共享目录 · 22 GiB 是 PVC 声明总量，供给器不限制子目录大小。可写空间取决于共享存储余量和配额，请在存储端管理容量。"/>
                <el-alert v-else :closable="false" :type="review.expand ? 'info' : 'warning'" :title="autoGrow ? 'vm-data 自动扩容上限 '+growMax+' GiB，可能产生额外费用' : review.expand ? '存储类允许申请扩容，仍需驱动支持。套件不会自动扩容。' : '存储类未开启扩容，请核对容量或更换存储类。'"/>
                <div class="kmon-note"><b>{{ busy ? '正在提交后台安装任务，请稍候…' : '确认后在后台执行安装' }}</b>
                  <div v-if="review.pending">创建专用命名空间后，补验 {{ review.pending }} 项资源的权限与准入策略。</div>
                  <div>首次部署会创建 vm-data 等 PVC 并启动组件，可能产生存储费用；升级保留已有卷与配置。</div>
                  <div>任务提交后会在后台执行，可关闭弹窗继续操作；进度与结果会显示在套件页。</div>
                  <div>检查失败将停止部署，保留已创建的命名空间、存储和凭据。采集器只读挂载主机 /、/proc 和 /sys。</div>
                </div>
                <details class="kmon-migration-preview"><summary>查看变更清单 · {{ plan.length }} 项</summary>
                  <div class="kmon-plan"><code v-for="(x,i) in plan" :key="i">{{ x }}</code></div>
                </details>
              </template>
              <template v-else-if="stepKey === 'execute'">
                <div v-if="!repair" class="kmon-wizard-summary">
                  <div><small>存储类 StorageClass</small><b>{{ sc || '—' }}</b></div>
                  <div><small>TLS 校验</small><b>强制校验 Kubelet 证书</b></div>
                  <div><small>镜像拉取凭据</small><b>{{ pullSecrets.length ? pullSecrets.join('、') : (registryFilled ? '新建 ' + pullSecretName.trim() : '未配置') }}</b></div>
                </div>
                <div v-if="repair" class="kmon-note">仅替换有变动的受管组件镜像，保留数据卷、JSON 采集配置与告警规则。可使用 AI 一键生成并导入，也可手动粘贴 JSON 或在下方微调镜像。</div>
                <div class="kmon-migrate-mode-box">
                  <div class="kmon-section-title">镜像迁移方式</div>
                  <el-radio-group v-model="migrateMode" :disabled="busy || aiMigrating" @change="onMigrateModeChange">
                    <el-radio-button label="ai" :disabled="aiStatusLoading">使用已配置 AI 一键执行</el-radio-button>
                    <el-radio-button label="manual">不使用 AI（手动导入）</el-radio-button>
                  </el-radio-group>
                  <span v-if="migrateMode === 'ai' && aiStatusLoading">正在检测本机容器工具…</span>
                  <span v-else-if="migrateMode === 'ai' && aiAvailable" class="kmon-pill ok">{{ aiStatus.runtime }} 已就绪</span>
                </div>
                <template v-if="migrateMode === 'ai'">
                  <div class="kmon-ai-migrate">
                    <div class="kmon-section-title kmon-migration-title">目标私仓 <small>使用本机登录凭据拉取、打标并推送镜像，完成后自动导入配置。</small></div>
                    <span v-if="includeStorage" class="kmon-pill ok">已包含 NFS / NAS 供给器</span>
                    <div class="kmon-migration-row">
                      <el-input v-model="migrationRegistry" :disabled="busy || aiMigrating || aiStatusLoading" placeholder="registry.example.com/infra-ops" clearable @keyup.enter="startAIMigrate"/>
                      <el-button :loading="projectCheck?.loading" :disabled="busy || migrationLoading || aiMigrating || !migrationRegistry.trim()" @click="checkProject">检查项目</el-button>
                      <el-button type="primary" :loading="aiMigrating || aiStatusLoading" :disabled="busy || !migrationRegistry.trim()" @click="startAIMigrate">{{ aiStatus && !aiAvailable ? '重新检测并迁移' : 'AI 一键生成并导入' }}</el-button>
                      <el-button v-if="aiMigrating" :disabled="busy" @click="stopAIMigrateUser">停止</el-button>
                    </div>
                    <el-alert v-if="projectCheck?.message" :type="projectCheck.type" :title="projectCheck.message" show-icon :closable="false"/>
                    <div v-if="aiMigrating || aiLogs.length || aiMigrateSummary || aiMigrateError" class="kmon-ai-migrate-panel">
                      <div class="kmon-ai-migrate-head">
                        <b>{{ aiMigrating ? '正在执行本机镜像迁移…' : aiMigrateSummary ? 'AI 迁移完成' : 'AI 迁移日志' }}</b>
                        <span v-if="aiMigrateModel" class="kmon-pill ok">{{ aiMigrateModel }}</span>
                        <el-button class="kmon-copy-log" size="small" :disabled="!aiLogs.length && !aiMigrateSummary && !aiMigrateError" @click="copyMigrationLog">复制日志</el-button>
                      </div>
                      <div v-if="aiMigrating || aiLogs.length" ref="aiLogBox" class="kmon-ai-migrate-log">
                        <span v-if="!aiLogs.length" class="kmon-muted">正在连接并检索上游镜像版本…</span>
                        <code v-for="(line, i) in aiLogs.slice(-200)" :key="i">{{ line }}</code>
                      </div>
                    </div>
                    <el-alert v-if="aiMigrateError" role="alert" style="overflow-wrap:anywhere" type="error" show-icon :closable="false" :title="aiMigrateError"/>
                    <div v-if="aiImportedFromAI" class="kmon-note">{{ aiMigrateSummary }} · 配置已导入，可继续核对。</div>
                    <details v-if="aiResult.trim()" class="kmon-migration-preview"><summary>查看{{ aiImportedFromAI ? '迁移结果' : '手动导入的配置' }}</summary><pre style="max-height:200px;overflow:auto;white-space:pre-wrap;overflow-wrap:anywhere">{{ aiResult }}</pre></details>
                  </div>
                </template>
                <template v-else>
                  <div class="kmon-note">当前使用手动导入，请选择文件或粘贴镜像配置 JSON。</div>
                <div class="kmon-migration-import-actions">
                  <el-button :disabled="busy || aiMigrating" @click="$refs.jsonFileInput.click()">选择 JSON 文件</el-button>
                  <input ref="jsonFileInput" type="file" accept=".json,application/json" style="display:none" @change="onJSONFile">
                  <el-button v-if="migration?.configJSON" :disabled="busy || aiMigrating" @click="fillGeneratedConfig">使用已生成配置</el-button>
                  <el-button v-if="aiResult" :disabled="busy || aiMigrating" @click="aiResult = ''; aiImportedFromAI = false; error = ''">清空</el-button>
                  <span class="kmon-muted">仅本地解析，不上传到集群</span>
                </div>
                <el-input v-model="aiResult" :disabled="busy || aiMigrating" @input="aiImportedFromAI = false" type="textarea" :rows="11" placeholder='{"version":1,"registry":"registry.example.com/infra-ops","images":{"vmsingle":"registry.example.com/infra-ops/victoria-metrics:v1.158.0"}}'/>
                </template>
                <details v-if="repair" class="kmon-migration-preview" :open="!aiResult.trim()">
                  <summary>手动微调组件镜像（可选）</summary>
                  <div class="kmon-images" style="margin-top:6px">
                    <label v-for="x in activeImages" :key="x.name">
                      <span>{{ x.name }} <small>当前：{{ x.previous }}</small></span>
                      <el-input v-model="x.image" :disabled="busy || aiMigrating" placeholder="仓库地址/项目/镜像:标签" clearable/>
                    </label>
                  </div>
                </details>
                <div v-if="plan" class="kmon-plan">
                  <div class="kmon-note">预检结果 / 将要执行的操作（{{ plan.length }} 项）：</div>
                  <code v-for="(x, i) in plan" :key="i">{{ x }}</code>
                </div>
              </template>
              <div v-if="installTask?.status === 'running'" class="kmon-note">
          <b>后台安装任务进行中：</b>{{ installTask.message || '正在后台执行安装…' }}（开始于 {{ time(installTask.startedAt) }}）。可关闭当前页面或继续其他操作，完成后会自动刷新套件状态。
          <kube-monitor-task-steps :steps="installTask.steps"/>
        </div>
        <div v-else-if="installTask?.status === 'failed'" class="kmon-note warn">
          <b>后台安装任务失败：</b>{{ installTask.error || '安装失败' }}。可修正集群环境后重新预检并安装。
          <kube-monitor-task-steps :steps="installTask.steps"/>
        </div>
        <el-alert v-if="error" type="error" :closable="false" :title="error"/>
            </div>
          </div>
          <template #footer>
            <el-button :disabled="busy || aiMigrating" @click="dialog = false">取消</el-button>
            <el-button v-if="step > 0" :disabled="busy || aiMigrating" @click="prevStep">上一步</el-button>
            <el-button v-if="step < steps.length - 1" type="primary" :disabled="busy || aiMigrating || (stepKey === 'storage' && newSC)" @click="nextStep">下一步</el-button>
            <template v-else-if="plan && !repair">
              <el-button :disabled="busy" @click="plan = null">返回修改</el-button>
              <el-button type="primary" :disabled="!!review?.pressure && review.pressure.impact !== 'ok' && !impactAccepted" :loading="busy" @click="submitInstall(false)">{{ installed ? '确认完整修复' : '确认安装' }}</el-button>
            </template>
            <el-button v-else type="primary" :disabled="!canExecute" :loading="busy" @click="validateAndExecute">{{ repair ? '校验并更新镜像' : '核对安装配置' }}</el-button>
          </template>
        </el-dialog>

        <el-dialog v-model="uninstalling" append-to-body class="kmon-dialog" width="min(620px,94vw)" title="卸载集群监控套件" :show-close="!busy" :close-on-click-modal="false" :close-on-press-escape="!busy">
          <div v-if="removal" class="kmon-form">
            <div class="kmon-note">{{ cluster.name }} / <b class="kmon-copy-ns" @dblclick.stop="copyNamespace">infra-ops-addons</b></div>
            <el-alert type="error" :closable="false" title="将停止监控与告警，并删除专用命名空间及其中全部受管资源，包括 vm-data、alertmanager-data、notify-adapter-data 数据卷声明、告警历史、通知渠道 Secret 与集群级 RBAC。历史数据可能永久丢失，底层卷按存储回收策略处理。"/>
            <span v-if="busy">{{ removal.plan ? '正在提交卸载请求…' : '正在核对资源归属和删除权限…' }}</span>
            <el-alert v-if="removal.error" :title="removal.error" type="error" :closable="false"/>
            <template v-if="removal.plan">
              <section v-if="removal.impact && removal.names.length" class="kmon-impact">
                <div class="kmon-section-title">卸载影响评估 <el-tag type="danger">监控中断 · 数据丢失风险高</el-tag></div>
                <div class="kmon-check-grid">
                  <div>停止套件 Pod<b>{{ removal.impact.pods }} 个</b></div>
                  <div>预计释放 Requests<b>{{ fmtUnit(removal.impact.cpu,'m') }} / {{ bytes(removal.impact.memory) }}</b></div>
                  <div>移除集群级权限对象<b>{{ removal.impact.rbac }} 项</b></div>
                </div>
                <div class="kmon-note">将删除 {{ removal.impact.pvcs }} 个 PVC 和专用命名空间，停止采集、告警和通知。底层数据由回收策略决定。独立存储类和供给器保留。</div>
                <div class="kmon-note">已检查常见工作负载、服务、配置、卷和集群角色引用。命名空间内的自定义资源也会被级联删除，请核对外部系统对监控接口的依赖。</div>
              </section>
              <b>{{ removal.names.length ? '将删除 ' + removal.names.length + ' 项资源' : '未找到可卸载的受管资源' }}</b>
              <div v-if="removal.names.length" class="kmon-plan"><code v-for="n in removal.names" :key="n">{{ n }}</code></div>
              <div v-if="removal.skipped.length" class="kmon-note">跳过的资源：{{ removal.skipped.join('；') }}</div>
              <label v-if="removal.names.length">输入 <span class="kmon-copy-ns" @dblclick.stop="copyNamespace">infra-ops-addons</span> 确认卸载
                <el-input v-model="removal.confirm" :disabled="busy" placeholder="infra-ops-addons"/>
              </label>
            </template>
          </div>
          <template #footer>
            <el-button :disabled="busy" @click="uninstalling = false">取消</el-button>
            <el-button v-if="removal?.error" :loading="busy" @click="runUninstall(true)">重新预检</el-button>
            <el-button v-else type="danger" :loading="busy" :disabled="!removal?.names.length || removal.confirm !== 'infra-ops-addons'" @click="runUninstall(false)">确认卸载</el-button>
          </template>
        </el-dialog>
      </div>`,
    }

    const TargetsManage = {
      props: { cluster: Object, report: Object },
      emits: ['navigate', 'refresh'],
      data: () => ({ jobFilter: 'all', statusFilter: 'all', search: '', certTab: 'targets' }),
      computed: {
        targets() { return this.report?.targets || [] },
        failed() { return this.targets.filter(t => !t.ok) },
        jobs() { return [...new Set(this.targets.map(t => t.job))].sort() },
        filtered() {
          const kw = this.search.trim().toLowerCase()
          return this.targets.filter(t => {
            if (this.jobFilter !== 'all' && t.job !== this.jobFilter) return false
            if (this.statusFilter === 'ok' && !t.ok) return false
            if (this.statusFilter === 'failed' && t.ok) return false
            if (kw && ![t.job, t.instance, t.node, t.error].join(' ').toLowerCase().includes(kw)) return false
            return true
          }).sort((a, b) => Number(a.ok) - Number(b.ok) || String(a.job).localeCompare(String(b.job)))
        },
        certs() { return this.report?.certificates || [] },
        certSummary() {
          return { total: this.certs.length, expired: this.certs.filter(c => c.expired).length, expiring: this.certs.filter(c => c.expiring && !c.expired).length }
        },
        jobSummary() {
          const map = {}
          for (const t of this.targets) {
            if (!map[t.job]) map[t.job] = { job: t.job, ok: 0, failed: 0 }
            if (t.ok) map[t.job].ok++
            else map[t.job].failed++
          }
          return Object.values(map).sort((a, b) => b.failed - a.failed || a.job.localeCompare(b.job))
        },
      },
      methods: {
        time: U.time, timeShort: U.timeShort, num: U.num,
        diag: diagnosis,
        short: errorShort,
        certText(c) {
          if (c.expired) return '已过期 ' + Math.abs(Math.round(c.daysLeft)) + ' 天'
          return '剩余 ' + Math.max(0, Math.round(c.daysLeft)) + ' 天'
        },
      },
      template: `<div class="kmon-panel">
        <div class="kmon-panel-head">
          <div><h2>采集目标</h2><small>vmagent 抓取目标、kubelet 证书与采样健康状态</small></div>
          <div class="kmon-tools">
            <el-button @click="$emit('refresh')">刷新</el-button>
            <el-button type="primary" plain @click="$emit('navigate', 'suite')">前往套件管理</el-button>
          </div>
        </div>
        <div class="kmon-mini-kpis">
          <div><small>采集目标</small><b>{{ targets.length ? (targets.length - failed.length) + ' / ' + targets.length : '—' }}</b><span>成功 / 全部目标</span></div>
          <div><small>抓取失败</small><b :class="{ 'kmon-bad-text': failed.length > 0 }">{{ failed.length }}</b><span>异常目标优先展示</span></div>
          <div><small>kubelet 证书</small><b :class="{ 'kmon-bad-text': certSummary.expired > 0 }">{{ certs.length ? certSummary.expired + ' 过期 / ' + certSummary.expiring + ' 临期' : '—' }}</b><span>来自 cert-prober 真实探测</span></div>
          <div><small>检测时间</small><b>{{ report?.checked ? time(report.checked) : '—' }}</b><span>SSE 每 30 秒推送</span></div>
        </div>
        <div class="kmon-card kmon-mb">
          <header><b>按采集任务汇总</b><small>up 指标状态</small></header>
          <div class="kmon-job-chips">
            <button type="button" v-for="j in jobSummary" :key="j.job" :class="{on: jobFilter === j.job, bad: j.failed > 0}" @click="jobFilter = jobFilter === j.job ? 'all' : j.job">
              <b>{{ j.job }}</b><small>{{ j.ok }} 成功<template v-if="j.failed"> · {{ j.failed }} 失败</template></small>
            </button>
            <button type="button" v-if="jobFilter !== 'all'" class="on" @click="jobFilter = 'all'">清除任务筛选</button>
          </div>
        </div>
        <div class="kmon-batch-bar">
          <span>检测于 {{ report?.checked ? time(report.checked) : '—' }}</span>
          <div class="kmon-tools">
            <el-input v-model="search" clearable placeholder="搜索任务、实例或节点" style="width:200px"/>
            <el-select v-model="statusFilter" size="small" style="width:120px"><el-option label="全部状态" value="all"/><el-option label="仅异常" value="failed"/><el-option label="仅正常" value="ok"/></el-select>
          </div>
        </div>
        <div v-if="!targets.length" class="kmon-empty-card"><h3>尚未读取到 up 指标</h3><p>{{ report?.error || '请检查监控套件是否已安装、VictoriaMetrics 是否就绪，或查看套件管理中的组件状态。' }}</p></div>
        <div v-else-if="!filtered.length" class="kmon-empty-card"><h3>没有匹配的采集目标</h3><p>调整搜索或筛选条件</p></div>
        <div v-else class="kmon-card">
          <div class="kmon-table-wrap kmon-table-tall">
            <table class="kmon-table">
              <thead><tr><th>采集任务</th><th>目标 / 节点</th><th>状态</th><th>错误诊断</th><th>技术详情</th></tr></thead>
              <tbody>
                <tr v-for="t in filtered" :key="t.job + t.instance" :class="{disabled: !t.ok}">
                  <td><b>{{ t.job }}</b><small class="kmon-sub">{{ t.node || '—' }}</small></td>
                  <td>{{ t.node || t.instance || '—' }}<small class="kmon-sub">{{ t.instance || '' }}</small></td>
                  <td><span class="kmon-pill" :class="t.ok ? 'ok' : 'bad'">{{ t.ok ? '采集成功' : '抓取失败' }}</span></td>
                  <td class="kmon-diag-cell"><b v-if="!t.ok">{{ diag(t.error) }}</b><small v-if="!t.ok">{{ short(t.error) }}</small><span v-if="t.ok">—</span></td>
                  <td><details v-if="t.error" class="kmon-hint"><summary>展开</summary><code>{{ t.error }}</code></details><span v-else>—</span></td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>
        <section class="kmon-card">
          <header><b>kubelet 服务证书</b><small>cert-prober 对节点 10250 端口执行 TLS 握手读取证书有效期</small></header>
          <div v-if="!certs.length" class="kmon-empty-inline">尚未上报证书探针数据。若为旧版套件，请前往「套件管理」升级后启用 cert-prober。</div>
          <div v-else class="kmon-table-wrap">
            <table class="kmon-table">
              <thead><tr><th>节点</th><th>证书到期时间</th><th>剩余有效期</th><th>状态</th><th>诊断建议</th></tr></thead>
              <tbody>
                <tr v-for="c in certs" :key="c.node">
                  <td><b>{{ c.node }}</b></td><td>{{ time(c.expiresAt) }}</td><td>{{ certText(c) }}</td>
                  <td><span class="kmon-pill" :class="c.expired ? 'bad' : c.expiring ? 'warn' : 'ok'">{{ c.expired ? '已过期' : c.expiring ? '即将过期' : '有效' }}</span></td>
                  <td>{{ c.expired ? '请立即续签节点 kubelet 服务证书并重载 kubelet；平台不会自动关闭 TLS 校验。' : c.expiring ? '请在到期前安排 kubelet 证书续签。' : '无需处理' }}</td>
                </tr>
              </tbody>
            </table>
          </div>
        </section>
      </div>`,
    }

    const MonitorPreflight = {
      components: { 'kube-monitor-pressure': MonitorPressure, 'kube-monitor-network': MonitorNetwork, 'kube-monitor-task-steps': MonitorTaskSteps },
      props: { cluster: Object, report: Object },
      emits: ['install', 'refresh'],
      data: () => ({ loading: false, error: '', env: null, storage: [], checkedAt: 0, serial: 0, scoreOpen: false }),
      computed: {
        capacityScore() {
          const e = this.env, p = e?.pressure
          if (this.loading || this.error || !e) return null
          const cpu = p?.projected?.cpuRequestPct, mem = p?.projected?.memoryRequestPct
          if (!p?.available || !e.linux || ![cpu, mem, e.ready, e.sched].every(Number.isFinite)) {
            return { total: null, title: '数据不足', hint: '查看缺失项', rows: [] }
          }
          const capacity = pct => Math.max(0, Math.round(35 * Math.min(1, (100 - pct) / 50)))
          const rows = [
            ['CPU 余量', capacity(cpu), 35, '安装后预计请求占比 ' + cpu + '%'],
            ['内存余量', capacity(mem), 35, '安装后预计请求占比 ' + mem + '%'],
            ['节点就绪', Math.round(15 * e.ready / e.linux), 15, e.ready + ' / ' + e.linux + ' 台 Linux 节点就绪'],
            ['节点可调度', Math.round(15 * e.sched / e.linux), 15, e.sched + ' / ' + e.linux + ' 台就绪且未封锁'],
          ]
          const total = rows.reduce((n, r) => n + r[1], 0)
          const worst = rows.reduce((a,b) => a[2]-a[1] >= b[2]-b[1] ? a : b)
          const risk = !this.ready || total < 60 ? 'high' : this.warnings.length || total < 85 ? 'medium' : 'low'
          return { total, rows, risk, title: !this.ready ? '预检未通过' : ({ high:'容量风险较高', medium:'建议核对余量', low:'容量风险较低' })[risk],
            hint: total === 100 ? '各项余量充足' : '关注' + worst[0] }
        },
        suiteInstalled() { return !!(this.report?.source || (this.report?.pods || []).length) },
        envOk() { return !!(this.env && this.env.sched > 0) },
        defaultSC() {
          return this.storage.find(x => x.metadata?.annotations?.['storageclass.kubernetes.io/is-default-class'] === 'true')?.metadata?.name || ''
        },
        firstSC() { return this.storage[0]?.metadata?.name || '' },
        blockers() {
          if (this.error) return [this.error]
          if (!this.env) return ['尚未完成环境预检']
          const out = []
          if (!this.env.sched) out.push('未找到就绪且未封锁的 Linux 节点')

          if (this.env.pressure?.available && this.env.pressure?.status === 'bad') out.push('安装后资源 requests 水位超过 90%，请先确认节点容量或释放资源')
          return out
        },
        warnings() {
          const out = []
          if (this.env && this.env.ready !== this.env.linux) out.push('存在未就绪节点，部分节点指标可能无法采集')
          if (this.env?.pressure && !this.env.pressure.available) out.push('资源压力评估已降级，请查看资源压力评估中的说明')
          if (this.env?.pressure?.status === 'warn') out.push('安装后资源 requests 水位超过 70%，建议先确认节点余量')
          return out
        },
        ready() {
          return !this.loading && !this.error && this.envOk && this.env?.pressure?.status !== 'bad'
        },
        gateLabel() {
          if (this.loading) return '正在预检'
          if (this.error) return '预检失败'
          if (!this.env) return '等待预检'
          if (!this.ready) return '预检未通过'
          if (!this.suiteInstalled) return '环境预检通过 · 待安装套件'
          return '预检通过'
        },
        gateTone() {
          if (this.loading) return 'info'
          if (this.error || !this.env || !this.ready) return 'bad'
          if (this.warnings.length || !this.suiteInstalled) return 'warn'
          return 'ok'
        },
        installTask() { return this.report?.installTask || null },
        installRunning() { return this.installTask?.status === 'running' },
      },
      mounted() { this.load() },
      beforeUnmount() { this.serial++ },
      methods: {
        cores: U.cores, bytes: U.bytes, pct: U.pct, num: U.num, time: U.time,
        async load() {
          const serial = ++this.serial
          this.loading = true; this.error = ''
          try {
            const [env, sc] = await Promise.all([
              call(this.cluster, '/monitor/preflight'),
              call(this.cluster, '/storageclasses').catch(() => ({ items: [] })),
            ])
            if (serial !== this.serial) return
            this.env = env
            this.storage = sc?.items || []
            this.checkedAt = Math.floor(Date.now() / 1000)
          } catch (e) {
            if (serial !== this.serial) return
            this.error = e.message || '前置预检失败'
            this.env = null
            this.storage = []
          } finally {
            if (serial === this.serial) this.loading = false
          }
        },
        refresh() {
          this.load()
          this.$emit('refresh')
        },
        install() {
          if (!this.ready || this.installRunning) return
          this.$emit('install')
        },
      },
      template: `<div class="kmon-preflight">
        <section class="kmon-card kmon-preflight-hero">
          <div class="kmon-preflight-hero-main">
            <span class="kmon-preflight-kicker">安装前置预检</span>
            <h2>{{ cluster.name }} · 监控套件前置预检</h2>
            <p>安装前先核对节点、存储、命名空间、资源压力与网络观测能力（CNI / eBPF / 服务网格）；预检通过后再进入安装流程。监控菜单与页面只会在套件安装完成后显示。</p>
            <div class="kmon-preflight-tags">
              <span class="kmon-pill" :class="gateTone">{{ gateLabel }}</span>
              <span class="kmon-pill info">命名空间 infra-ops-addons</span>
              <span v-if="checkedAt" class="kmon-pill idle">检测于 {{ time(checkedAt) }}</span>
            </div>
          </div>
          <div class="kmon-score-side">
          <div class="kmon-preflight-actions">
            <el-button :loading="loading" @click="refresh">重新预检</el-button>
            <el-button v-if="ready && !suiteInstalled" type="primary" :loading="installRunning" :disabled="installRunning" @click="install">{{ installRunning ? '后台安装中…' : '预检通过 · 开始安装' }}</el-button>
          </div>
            <button v-if="capacityScore" type="button" class="kmon-score" :class="capacityScore.risk" @click="scoreOpen = true">
              <strong :style="{ '--arc': (capacityScore.total ?? 0) * 3.6 + 'deg' }">{{ capacityScore.total ?? '—' }}</strong>
              <span><b>{{ capacityScore.title }}</b><small>{{ capacityScore.hint }}</small><em>安装评分 · 查看明细</em></span>
            </button>
          </div>
        </section>
        <el-dialog v-model="scoreOpen" append-to-body class="kmon-dialog kmon-score-dialog" width="min(460px,92vw)" title="安装容量评分明细">
          <div v-if="capacityScore" class="kmon-score-detail" :class="capacityScore.risk">
            <div class="kmon-score-summary">
              <strong :style="{ '--arc': (capacityScore.total ?? 0) * 3.6 + 'deg' }">{{ capacityScore.total ?? '—' }}<small>/ 100</small></strong>
              <div><b>{{ capacityScore.title }}</b><small>{{ capacityScore.hint }}</small></div>
            </div>
            <div v-for="row in capacityScore.rows" :key="row[0]" class="kmon-score-row">
              <div class="kmon-score-row-head"><b>{{ row[0] }}</b><span>{{ row[1] }} / {{ row[2] }} 分</span></div>
              <div class="kmon-score-bar"><i :style="{ width: row[2] ? row[1] / row[2] * 100 + '%' : '0' }"></i></div>
              <small>{{ row[3] }}</small>
            </div>
            <small v-if="!capacityScore.rows.length" class="kmon-score-foot">节点或 Pod 请求数据不完整，暂不评分。请核对读取权限并重新预检。</small>
            <template v-else>
              <div class="kmon-score-foot">
                <b>计分规则</b>
                <span>数据来自 Nodes 和 Pods。现有请求加预计新增请求除以可分配量，≤50% 得满分，50% 至 100% 线性减至 0 分。两项节点分按比例计算，各项四舍五入后相加。</span>
                <span>仅评估容量，不含实时峰值、存储、权限和网络。</span>
              </div>
            </template>
          </div>
        </el-dialog>
        <el-alert v-if="error" type="error" :closable="false" :title="error"/>
        <div v-if="loading && !env" class="kmon-card kmon-preflight-loading">正在读取集群节点、存储类与 Pod 资源请求…</div>
        <template v-else-if="env">
          <div class="kmon-preflight-checks">
            <article class="kmon-preflight-check" :class="{ bad: !envOk, warn: envOk && env.ready !== env.linux }">
              <header><b>节点就绪</b><span class="kmon-pill" :class="envOk ? (env.ready !== env.linux ? 'warn' : 'ok') : 'bad'">{{ envOk ? (env.ready !== env.linux ? '部分就绪' : '通过') : '未通过' }}</span></header>
              <strong>{{ env.ready }} / {{ env.linux }}</strong>
              <small>Linux 节点就绪；其中 {{ env.sched }} 台可调度（未封锁）</small>
            </article>
            <article class="kmon-preflight-check" :class="{ warn: !defaultSC }">
              <header><b>存储与命名空间</b><span class="kmon-pill" :class="storage.length ? 'ok' : 'warn'">{{ storage.length ? '通过' : '待创建' }}</span></header>
              <strong>{{ storage.length }} 个 StorageClass</strong>
              <small>{{ defaultSC ? '默认存储类：' + defaultSC : (firstSC ? '可用存储类：' + firstSC : '首次安装需要 3 个 PVC，共 22 GiB') }} · 命名空间状态：{{ env.namespace || 'infra-ops-addons' }}</small>
            </article>
            <article class="kmon-preflight-check" :class="{ warn: !suiteInstalled }">
              <header><b>监控套件</b><span class="kmon-pill" :class="suiteInstalled ? 'ok' : 'warn'">{{ suiteInstalled ? '已安装' : '未安装' }}</span></header>
              <strong>{{ suiteInstalled ? '监控服务已就绪' : '等待安装' }}</strong>
              <small>{{ suiteInstalled ? '监控菜单与页面即将可用' : '预检通过后进入安装流程，安装完成后才展示监控菜单与页面' }}</small>
            </article>
            <article class="kmon-preflight-check" :class="{ bad: env.pressure?.status === 'bad', warn: env.pressure?.status === 'warn' || (env.pressure && !env.pressure.available) }">
              <header><b>资源压力</b><span class="kmon-pill" :class="({ ok: 'ok', warn: 'warn', bad: 'bad' }[env.pressure?.status] || 'idle')">{{ ({ ok: '可控', warn: '需关注', bad: '压力偏高' }[env.pressure?.status] || '未知') }}</span></header>
              <strong>{{ env.pressure?.available ? pct(env.pressure.projected?.cpuRequestPct) + ' / ' + pct(env.pressure.projected?.memoryRequestPct) : '暂不可用' }}</strong>
              <small>安装后 CPU / 内存 requests 占 Allocatable 比例</small>
            </article>
          </div>
          <kube-monitor-pressure :pressure="env.pressure"/>
          <kube-monitor-network :network="env.network"/>
          <div v-if="blockers.length" class="kmon-preflight-blockers">
            <b>预检未通过</b>
            <span v-for="b in blockers" :key="b">{{ b }}</span>
          </div>
          <div v-if="warnings.length" class="kmon-note warn">{{ warnings.join('；') }}</div>
          <div v-if="ready && !suiteInstalled" class="kmon-preflight-cta">
            <div><b>预检已通过，可以开始安装</b><small>安装会创建 7 个 Deployment、1 个 DaemonSet 及 3 个 PVC，组件按清单仅请求 50m CPU / 64 MiB 内存。</small></div>
            <el-button type="primary" size="large" :loading="installRunning" :disabled="installRunning" @click="install">{{ installRunning ? '后台安装中…' : '开始安装监控套件' }}</el-button>
          </div>
        </template>
      </div>`
    }

    return { suite: SuiteManage, targets: TargetsManage, diagnosis, pressure: MonitorPressure, network: MonitorNetwork, preflight: MonitorPreflight }
  }
})()
