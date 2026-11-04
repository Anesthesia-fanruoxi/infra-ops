// 套件部署页 · 通用骨架 · 向导骨架：步骤流转、套件/模式选择、参数装配与提交
// 迁自 pages/stacks.js（逐字保留），套件专属分支改为按槽位分发。
;(function () {
  const P = (window.StacksParts = window.StacksParts || {})
  // 源文件模块级助手（逗号列表 → 数组）：骨架统一提供在 StacksParts.splitList
  const splitList = P.splitList
  P.mixins.push({
  data() {
    return {
      step: 1, stacks: [], stacksLoading: false, selectedKey: '', mode: '',
      bdSel: ['hdfs'], replicas: '0', masterHostId: 0, masters: {},
      hosts: [], hostsLoading: false, hostsLoaded: false, selectedHostIds: new Set(),
      hostFilter: '', hostSort: { field: 'name', order: 'asc' },
      sharedParams: {}, hostParams: {},
      deploying: false, wizardVisible: false, wizardOp: 'create', clusterName: '',
      catFilter: 'all',
      // 平台 MySQL 连接候选（Type=mysql 变量消费）：部署需要 MySQL 的套件时按需加载
      mysqlConns: [], mysqlConnsLoading: false, mysqlConnsLoaded: false,
      targetInstance: null, memberHostIds: new Set(),
      scaleInProtected: {}, instPlan: null, opPlan: null, opPlanErr: '', opPlanLoading: false,
      instances: [], instancesLoading: false,
      instDrawerVisible: false, instDetail: null, instRuns: [],
      verifyVisible: false, verifyTarget: null, verifyResult: null, verifying: false, verifyActiveTab: 'all',
      preflightVisible: false, preflight: {},
      drawerVisible: false, recordMeta: null, recordHosts: [], recordLogs: [], logFilter: '',
      recordPlan: null, recordSteps: [], runPoll: null,
      // 部署资产就绪状态（第二步套件表单消费，如大数据 HA 的 MySQL 驱动）
      assetCheck: [], assetCheckBusy: false,
      sseLog: null, setupSse: null, logAutoScroll: true
    }
  },
  mounted() { this.loadInstances(); this.loadStacks(); this.connectSetup() },
  watch: {
    // 主节点变更 / 角色规划联动：清理失效指向
    masterHostId() { this.syncMasters() }
  },
  beforeUnmount() { this.closeDrawer(); this.closeSetup() },
    computed: {
    selectedStack() { return this.stacks.find(s => s.key === this.selectedKey) || null },
    // —— 第 1 步套件分类页签（tpl-wizard 的 stk-cat-tabs）——
    // 分类定义的唯一事实源：key 与蓝图 Category 字段同词表（service / platform）。
    stackCatDefs() {
      return [
        { key: 'all', label: '全部', hint: '全部可用套件', match: () => true },
        { key: 'service', label: '单服务集群', hint: '一个中间件做成主从 / 哨兵 / 集群；卡片标明容器或主机安装', match: s => (s.category || 'service') === 'service' },
        { key: 'platform', label: '组合套件', hint: '多个组件按层部署，例如 HDFS → Spark / Flink / Hive', match: s => (s.category || 'service') === 'platform' }
      ]
    },
    // 页签：全部 + 有套件的分类（空分类不出现，只有「全部」时整条页签栏隐藏）
    stackTabs() {
      return this.stackCatDefs
        .map(d => ({ key: d.key, label: d.label, count: this.stacks.filter(d.match).length }))
        .filter(t => t.key === 'all' || t.count > 0)
    },
    activeCatTab() {
      return this.stackCatDefs.find(d => d.key === this.catFilter) || this.stackCatDefs[0]
    },
    visibleStacks() {
      return this.stacks.filter(this.activeCatTab.match)
    },
    // —— 镜像源 ——
    // 平台不做镜像中转/预热：各目标机直接从源仓库拉取，拉不到由目标机的网络与登录态决定。
    // —— 平台 MySQL 连接（Type=mysql）——
    // 部署需要 MySQL 的套件时，表单上只出现一个「MySQL 连接」下拉：
    // 选平台已保存的连接，或选手动填写。选连接时把地址与管理员账号回写到
    // db_host / db_admin_user（只是表单便利，也保证必填校验通过），
    // 密码不经过前端：渲染脚本时后端按连接 ID 解密注入。
    mysqlVar() {
      return (this.selectedStack?.shared_vars || []).find(v => v.type === 'mysql') || null
    },
    // 连接下拉的选中值（0 = 手动填写）
    mysqlPick() {
      const v = this.mysqlVar
      return v ? (parseInt(this.sharedParams[v.name], 10) || 0) : 0
    },
    mysqlPicked() {
      return this.mysqlConns.find(c => c.id === this.mysqlPick) || null
    },
    // 选连接时由平台带出的字段：表单上改为只读，不再让使用者手填（清单见统一组件）
    mysqlDerivedVars() { return window.MySQLConnSelect.derivedVars },
    selectedMode() { return (this.selectedStack?.modes || []).find(m => m.key === this.mode) || null },
    selfCtx() { return this },
    formEntry() { return (window.StackForms && window.StackForms[this.selectedKey]) || null },
    step1FormComp() { return this.formEntry?.selectComp || null },
    opFormComp() { return this.formEntry?.opComp || null },
    step2FormComp() { return this.formEntry?.step2Comp || null },
    // 第 3 步套件插槽（套件 forms.step3Comp）：挂载式 UI 必须与触发它的参数同一步——
    // rabbitmq 的延迟插件资产条挂在这里，因为它的开关就是第 3 步的共享变量 delayed_plugin；
    // 若挂第 2 步，用户在第 3 步打开开关时那条资产条在上一屏，因果链永远看不到。
    step3FormComp() { return this.formEntry?.step3Comp || null },
    // 第 2 步「倒品字」两栏（套件 forms.step2Split 开启）：上左主机勾选 / 上右套件表单，下方通栏角色预览
    step2Split() { return !!this.formEntry?.step2Split },
    step1Hints() { return this.formEntry?.hints || [] },
    wizardTitle() {
      const name = this.targetInstance?.name || ''
      return {
        create: '新建集群', scale_out: '扩容 · ' + name, scale_in: '缩容 · ' + name,
        add_component: '加装组件 · ' + name, remove_component: '卸载组件 · ' + name
      }[this.wizardOp] || '套件部署'
    },
    wizardFirstStepTitle() {
      return { create: '选择套件', add_component: '选择加装组件', remove_component: '选择卸载组件' }[this.wizardOp] || '选择套件'
    },
    wizardStepIndex() {
      if (this.wizardOp === 'create' || this.wizardOp === 'add_component' || this.wizardOp === 'remove_component') return this.step - 1
      if (this.wizardOp === 'scale_in') return 0
      return this.step === 3 ? 1 : 0
    },
    defaultClusterName() {
      const s = this.selectedStack
      const m = this.selectedMode
      if (!s) return ''
      return s.name + '-' + (m?.label || this.mode || '')
    },
    unusedWizardComps() {
      if (this.wizardOp === 'remove_component') return this.removableCompsOf(this.targetInstance)
      return this.unusedCompsOf(this.targetInstance)
    },
    canStep2() {
      if (this.wizardOp === 'add_component' || this.wizardOp === 'remove_component') return this.bdSel.length > 0
      return !!(this.selectedKey && this.mode)
    },
    canStep3() {
      if (this.selectedHosts.length < this.minHosts) return false
      if (this.wizardOp === 'scale_in' && this.selectedHosts.length >= this.memberHostIds.size) return false
      if (this.formEntry?.canStep3 && this.formEntry.canStep3(this) === false) return false
      if (this.needMaster && !this.selectedHosts.some(h => h.id === this.masterHostId)) return false
      return true
    },
    canRun() {
      if (!this.canStep3) return false
      return !this.visibleSharedVars.some(v => this.needVar(v))
    },
    wizardHint() {
      if (this.step === 2 && !this.canStep3) {
        // 套件专属拦截提示（冷热温缺 master / 大数据缺 NameNode）；未实现则给通用文案
        const hk = this.hook(this.selectedKey, 'step2BlockedHint')
        const msg = hk ? (hk.call(this, this) || '') : ''
        if (msg) return msg
        return '主机数量或角色规划不满足当前模式'
      }
      if (this.step === 3 && !this.canRun) {
        const miss = this.visibleSharedVars.find(v => this.needVar(v))
        return miss ? '请填写' + miss.label : '参数未填写完整'
      }
      return ''
    },
    runningCount() { return this.instances.filter(t => t.status === 'deploying').length },
    logDrawerLocked() {
      return !!(this.drawerVisible && this.recordMeta && this.recordMeta.op === 'add_component' && this.recordMeta.status === 'running')
    },
    preflightReady() {
      if (this.preflight.unreachable && this.preflight.unreachable.length) return false
      // 部署前角色预览（全部套件）：预览未生成或失败时不允许确认部署
      if (this.needOpPlan && !this.opPlan) return false
      return true
    },
    filteredLogs() {
      if (!this.logFilter) return this.recordLogs
      const kw = this.logFilter.toLowerCase()
      return this.recordLogs.filter(l => (l.ip||'').toLowerCase().includes(kw) || (l.text||'').toLowerCase().includes(kw) || (l.phase||'').toLowerCase().includes(kw))
    },
    },
    methods: {
    async loadStacks() {
      this.stacksLoading = true
      try { const r = await api.get('/stacks'); if (r.code === 0) this.stacks = r.data || [] } catch (e) { /* */ }
      finally { this.stacksLoading = false }
    },
    // 卡片上的分类小标（仅「全部」页签展示，tpl-wizard stk-card-meta）
    stackCatLabel(s) {
      const d = this.stackCatDefs.find(x => x.key === (s.category || 'service'))
      return d ? d.label : ''
    },
    async loadHosts() {
      if (this.hostsLoading) return
      this.hostsLoading = true
      try {
        const r = await api.get('/hosts', { params: { page: 1, page_size: 200, status: 'online' } })
        if (r.code === 0) { this.hosts = r.data?.list || []; this.hostsLoaded = true }
      } catch (e) { /* */ } finally { this.hostsLoading = false }
    },
    async loadInstances() {
      this.instancesLoading = true
      try { const r = await api.get('/stacks/instances', { params: { page: 1, page_size: 50 } }); if (r.code === 0) this.instances = r.data?.list || [] } catch (e) { /* */ }
      finally { this.instancesLoading = false }
    },
    // —— 平台 MySQL 连接（Type=mysql）——
    async loadMySQLConns() {
      if (this.mysqlConnsLoading || this.mysqlConnsLoaded) return
      this.mysqlConnsLoading = true
      try {
        const r = await api.get('/mysql', { params: { page: 1, page_size: 200 } })
        if (r.code === 0) { this.mysqlConns = r.data?.list || []; this.mysqlConnsLoaded = true }
      } catch (e) { /* 接口未启用时退回手动填写 */ } finally { this.mysqlConnsLoading = false }
    },
    // 必填口径：选了平台 MySQL 连接时，地址/端口/管理员凭据由后端按连接展开，
    // 表单不再伪造这些派生值，校验也不该要求手填。
    needVar(v) {
      if (!v.required) return false
      if (this.mysqlPicked && window.MySQLConnSelect.isDerived(v.name)) return false
      return !(this.sharedParams[v.name] || v.default || '').trim()
    },
    // 下拉切换：只写连接 ID，地址/端口/账号/密码由后端渲染期按 ID 展开（单一事实来源）；
    // 切回手动填写时清掉上一次连接留下的派生值，避免表单里残留别人的地址。
    onMySQLPick(val) {
      const v = this.mysqlVar
      if (!v) return
      const id = parseInt(val, 10) || 0
      this.sharedParams[v.name] = id > 0 ? String(id) : ''
      if (!id) this.mysqlDerivedVars.forEach(name => { delete this.sharedParams[name] })
    },
    // 只读展示：由连接带出的派生字段（db_host / db_port / 账号 / 密码占位），格式化在组件里统一
    mysqlConnHint(name) { return window.MySQLConnSelect.hintOf(this.mysqlPicked, name) },
    resetWizard() {
      this.step = 1; this.selectedKey = ''; this.mode = ''; this.replicas = '0'; this.masterHostId = 0; this.masters = {}
      this.catFilter = 'all'
      Object.values(window.StackForms || {}).forEach(fe => { if (fe.resetSelection) fe.resetSelection(this) })
      this.selectedHostIds = new Set(); this.sharedParams = {}; this.hostParams = {}
      this.preflightVisible = false; this.preflight = {}; this.deploying = false
      this.wizardOp = 'create'; this.clusterName = ''; this.targetInstance = null; this.memberHostIds = new Set()
      this.opPlan = null; this.opPlanErr = ''; this.opPlanLoading = false
      this.assetCheck = []; this.assetCheckBusy = false
    },
    selectStack(s) {
      // 跨套件切换必须清空共享参数：下方 onModeChange 会按变量名回填旧值（this.sharedParams[name] || default），
      // 同名变量（如各套件的 image）会被带到新套件——先点 rocketmq 再切 rabbitmq，部署会拉成 rocketmq 镜像。
      // 与 deploy.js selectTemplate 的 changed 分支同一范式；重复点击当前套件不清空（保留已填参数）。
      if (s.key !== this.selectedKey) { this.sharedParams = {}; this.hostParams = {} }
      this.selectedKey = s.key
      this.masters = {}
      const fe = window.StackForms && window.StackForms[s.key]
      if (fe?.onSelect) fe.onSelect(this)
      if (s.modes && s.modes.length) this.onModeChange(s.modes[0].key)
    },
    formToggle(key, val) {
      const fe = this.formEntry
      if (fe?.toggle) fe.toggle(this, key, val)
      this.syncMasters()
    },
    onModeChange(key) {
      this.mode = key
      const m = (this.selectedStack?.modes || []).find(x => x.key === key)
      const home = m?.default_home_dir || (this.selectedStack?.host_vars || []).find(v => v.name === 'home_dir')?.default || '/data'
      const shared = {}
      ;(this.selectedStack?.shared_vars || []).forEach(v => {
        if (v.modes && v.modes.length && !v.modes.includes(key)) return
        shared[v.name] = this.sharedParams[v.name] || v.default || ''
      })
      this.sharedParams = shared
      this.hostVars.forEach(v => {
        if (v.name === 'home_dir') v._modeDefault = home
      })
    },
    onBoolVar(name, val) {
      // Vue 3 已移除 $set（vue.global.prod.js 里不存在该方法），此处若用 this.$set 会抛
      // TypeError 且静默失效——页面上的开关点了没反应。Vue 3 的 Proxy 响应式对新增键天然生效，
      // 直接赋值即可（与下方 onHaToggle 同一写法）。
      this.sharedParams[name] = val ? 'true' : 'false'
    },
    onHaToggle(val) {
      this.sharedParams.ha = val ? 'true' : 'false'
      const fe = this.formEntry
      if (fe?.onHaToggle) fe.onHaToggle(this, val)
    },
    goStep(n) {
      this.step = n
      if (n >= 2) {
        // MySQL 连接候选：需要 MySQL 的套件（Nacos / PowerJob）在第 3 步给出下拉
        if (this.mysqlVar) this.loadMySQLConns()
        Promise.resolve(this.loadHosts()).then(() => {
          if (this.needMaster && !this.masterHostId && this.selectedHosts.length) {
            this.masterHostId = this.selectedHosts[0].id
          }
          if (this.useRolePlan) this.ensureDefaultRoles()
          this.$nextTick(() => this.syncRoleHostTableSelection())
        })
      }
    },
    async startPreflight() {
      // 部署前角色预览（全部套件，docs/角色物化设计.md §二）：参数已就绪，与部署前置一同确认落点
      if (this.needOpPlan) {
        await this.refreshOpPlan()
        if (!this.opPlan) { ElMessage.error(this.opPlanErr || '角色计划预览未生成，无法部署'); return }
      }
      if (!this.selectedStack?.requires_docker) {
        await this.confirmRun()
        return
      }
      this.deploying = true
      try {
        const r = await api.post('/stacks/preflight', { host_ids: this.selectedHosts.map(h => h.id) })
        if (r.code !== 0) { ElMessage.error(r.message || '预检失败'); return }
        this.preflight = r.data || {}
        this.preflightVisible = true
      } catch (e) { ElMessage.error(e.message || '预检失败') }
      finally { this.deploying = false }
    },
    async confirmRun() {
      this.deploying = true
      try {
        const r = await this.submitWizard()
        if (!r) return
        if (r.code !== 0) { ElMessage.error(r.message || '创建失败'); return }
        ElMessage.success('已开始执行')
        this.preflightVisible = false
        const startedOp = this.wizardOp
        this.wizardVisible = false
        await this.afterStackOp({ ...r.data, op: startedOp })
      } catch (e) { ElMessage.error(e.message || '创建失败') }
      finally { this.deploying = false }
    },
    async confirmScaleIn() {
      try {
        await ElMessageBox.confirm('将停止并移除选中节点上的套件服务，集群记录会保留。', '确认缩容', { type: 'warning' })
      } catch (e) { return }
      this.deploying = true
      try {
        const r = await this.submitWizard()
        if (!r) return
        if (r.code !== 0) { ElMessage.error(r.message || '缩容失败'); return }
        ElMessage.success('已开始缩容')
        const startedOp = this.wizardOp
        this.wizardVisible = false
        await this.afterStackOp({ ...r.data, op: startedOp })
      } catch (e) { ElMessage.error(e.message || '缩容失败') }
      finally { this.deploying = false }
    },
    async confirmRemoveComp() {
      try {
        await ElMessageBox.confirm('将在全部成员上卸载所选组件。HDFS 不能单独卸载，需整集群卸载。', '确认卸载组件', { type: 'warning' })
      } catch (e) { return }
      this.deploying = true
      try {
        const r = await this.submitWizard()
        if (!r) return
        if (r.code !== 0) { ElMessage.error(r.message || '卸载组件失败'); return }
        ElMessage.success('已开始卸载组件')
        const startedOp = this.wizardOp
        this.wizardVisible = false
        await this.afterStackOp({ ...r.data, op: startedOp })
      } catch (e) { ElMessage.error(e.message || '卸载组件失败') }
      finally { this.deploying = false }
    },
    async submitWizard() {
      const host_params = {}
      this.selectedHosts.forEach(h => { if (this.hostParams[h.id]) host_params[String(h.id)] = this.hostParams[h.id] })
      const extra = (this.formEntry?.extraParams && this.formEntry.extraParams(this)) || {}
      const params = { ...this.sharedParams, ...extra }
      const body = {
        stack_key: this.selectedKey, mode: this.mode,
        name: this.clusterName.trim(),
        host_ids: this.selectedHosts.map(h => h.id),
        master_host_id: this.resolveMasterHostId(),
        params, host_params
      }
      if (this.wizardOp === 'create') return api.post('/stacks/run', body)
      const id = this.targetInstance?.id
      if (!id) { ElMessage.error('缺少集群实例'); return null }
      const path = { scale_out: 'scale-out', scale_in: 'scale-in', add_component: 'add-component', remove_component: 'remove-component' }[this.wizardOp]
      return api.post('/stacks/instances/' + id + '/' + path, body)
    },
    async afterStackOp(data) {
      await this.loadInstances()
      if (this.instDrawerVisible && this.instDetail?.id) {
        await this.openInstance(this.instDetail)
      }
      const runId = data && (data.run_id || data.id)
      if (runId) {
        this.instDrawerVisible = false
        await this.openDrawer({ id: runId, status: 'running', op: data.op || this.wizardOp || 'create' })
      }
    },
    },
  })

  P.mixins.push({
    methods: {
    // —— 套件能力分发（骨架不认识任何套件）——
    drv(key) { return (window.StackDrivers && window.StackDrivers[key]) || null },
    hook(key, name) {
      const d = this.drv(key)
      const h = d && d.hooks && d.hooks[name]
      return typeof h === 'function' ? h : null
    },
    }
  })
})()
