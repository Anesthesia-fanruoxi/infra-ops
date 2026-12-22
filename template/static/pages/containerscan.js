// 服务漏洞：扫 Registry 镜像里的第三方依赖，只出语言包漏洞。
//
// 为什么不看 OS 包：服务对外只暴露自己的端口/协议，镜像里的 glibc/openssl/bash
// 漏洞在没有对应攻击面时几乎不可利用，留着只会把「真正该升级的那个库」埋掉。
//
// AI 分析结果用同一份 Markdown 渲染器（markdown.js，hostsec 与文档速览共用）。
// 必须用 var：markdown.js 已经把 renderMarkdown 定义成全局函数，块级 const 会与之冲突。
var renderMd = window.renderMarkdown || function (s) { return s || '' }

window.ContainerScanPage = {
  props: ['page', 'versionData'],
  components: {
    'containerscan-detail': window.ContainerScanDetail
  },
  template: `
<div class="tool-page tool-page--containerscan">
  <section class="tool-intro">
    <div class="tool-intro-copy">
      <span class="tool-eyebrow">SERVICE DEPENDENCY SCAN</span>
      <h1>服务漏洞</h1>
      <p>Registry 镜像静态扫描 · 只收服务自己的第三方依赖（go / npm / maven / pypi…）· OS 包漏洞不做结论</p>
    </div>
    <div class="tool-intro-stats">
      <div class="tool-mini-stat"><span>扫描记录</span><strong>{{ history.length }}</strong></div>
      <div class="tool-mini-stat"><span>有严重/高危</span><strong>{{ riskyCount }}</strong></div>
    </div>
  </section>

  <!-- 引擎未就绪：直接给「自动下载」这一条最短路径，手动指定只作为兜底 -->
  <div v-if="engineLoaded && !engine.ready" class="page-card cscan-engine">
    <div class="cscan-engine-mark">!</div>
    <div class="cscan-engine-copy">
      <b>未检测到扫描引擎 trivy</b>
      <p>{{ engine.error }}</p>
      <p class="faint">可以直接下载安装（约 70MB，落到 <code>data/bin/</code>，按 sha256 校验后启用；
        走加速代理通常 1~5 分钟），也可以手动指定已有的 trivy 可执行文件。</p>
      <p v-if="installing" class="cscan-engine-msg">{{ installMsg || '正在下载…' }}</p>
      <el-progress v-if="installing && installPct > 0" :percentage="installPct"
        :stroke-width="4" :show-text="false" class="cscan-engine-bar" />
    </div>
    <div class="cscan-engine-actions">
      <el-button size="small" type="primary" :loading="installing" @click="installEngine">
        {{ installing ? '安装中…' : '自动下载安装' }}
      </el-button>
      <el-button size="small" :disabled="installing" @click="pickTrivy">手动指定</el-button>
      <el-button size="small" text :disabled="installing" @click="loadEngine">重新检测</el-button>
    </div>
  </div>

  <div class="page-card tool-panel cscan-panel">
    <div class="card-header">
      <div class="tool-list-title">
        <span class="title">选择镜像</span>
        <span class="tool-list-sub">镜像仓库连接 · 仓库 · 标签；扫描为只读操作，只统计语言包依赖</span>
      </div>
      <div class="header-extra">
        <!-- 库时间必须露出来：漏洞结论只在「这个时间点」成立，过期了要能看见 -->
        <span v-if="engine.ready && engine.db_updated_at" class="cscan-db-hint"
          :data-infra-tip="'漏洞库构建时间，结论以此为基准'">漏洞库 {{ engine.db_updated_at }}</span>
        <el-select v-model="registryId" size="small" placeholder="仓库连接" style="width:150px"
          :disabled="scanning" @change="onRegistry">
          <el-option v-for="r in registries" :key="r.id" :value="r.id" :label="r.name" />
        </el-select>
        <el-select v-model="repo" size="small" filterable placeholder="镜像" style="width:210px"
          :disabled="scanning || !registryId" :loading="loadingRepos" @change="onRepo">
          <el-option v-for="r in repos" :key="r.name" :value="r.name" :label="r.name" />
        </el-select>
        <el-select v-model="tag" size="small" filterable allow-create default-first-option
          placeholder="标签" style="width:130px" :disabled="scanning || !repo" :loading="loadingTags">
          <el-option v-for="t in tags" :key="t" :value="t" :label="t" />
        </el-select>
        <el-button size="small" type="primary" :loading="scanning"
          :disabled="!engine.ready || !repo" @click="startScan">开始扫描</el-button>
      </div>
    </div>

    <div class="cscan-body">
      <aside class="cscan-history">
        <div class="cscan-history-head">
          <span>扫描历史</span>
          <el-button text size="small" :loading="loadingHistory" @click="loadHistory">刷新</el-button>
        </div>
        <div class="cscan-history-list" v-loading="loadingHistory">
          <div v-for="h in history" :key="h.id" class="cscan-hist-item"
            :class="{ active: current && current.id === h.id }" @click="selectScan(h)">
            <div class="cscan-hist-top mono">
              {{ h.repo }}<span class="faint">:{{ h.tag }}</span>
              <span v-if="h.ai_ready" class="cscan-hist-ai" data-infra-tip="已有 AI 分析报告">AI</span>
            </div>
            <div class="cscan-hist-meta">
              <span class="cscan-hist-time">{{ (h.created_at || '').slice(5, 16) }}</span>
              <span class="cscan-hist-sev">
                <b v-if="h.critical" class="is-critical">{{ h.critical }}</b>
                <b v-if="h.high" class="is-high">{{ h.high }}</b>
                <span v-if="!h.critical && !h.high && h.status === 'done'" class="is-clean">干净</span>
                <span v-if="h.status === 'error'" class="is-err">失败</span>
                <span v-if="h.status === 'running'" class="is-run">扫描中</span>
              </span>
            </div>
          </div>
          <p v-if="!history.length && !loadingHistory" class="cscan-hist-empty">还没有扫描记录</p>
        </div>
      </aside>

      <containerscan-detail :scan="current" :vulns="vulns" :loading="detailLoading"
        :ai-running="aiBusy" @ai="openAI" @export="exportMd" @remove="removeScan" />
    </div>

    <div v-if="scanning" class="cscan-progress">
      <span class="cscan-progress-dot"></span>
      <span>{{ taskMsg || '扫描中…' }}</span>
      <span class="faint">大镜像首次扫描需要下载漏洞库，可能几分钟</span>
    </div>
  </div>

  <!-- AI 分析走弹框：报告是长文，铺在页面上会把漏洞表格挤没 -->
  <el-dialog v-model="aiOpen" :title="aiTitle" width="85%" top="6vh" class="cscan-ai-dlg">
    <div class="cscan-ai-meta">
      <span v-if="current && current.ai_at">生成于 {{ current.ai_at }}</span>
      <span v-if="aiBusy" class="cscan-ai-live"><i></i>生成中 · 关闭弹框不影响（后台继续），点「停止生成」才会中断</span>
    </div>
    <div class="cscan-ai-body">
      <p v-if="aiError" class="cscan-error">{{ aiError }}</p>
      <div v-else-if="aiCurrentText" class="md-body cscan-ai-md" v-html="aiCurrentHtml"></div>
      <p v-else class="cscan-ai-wait">正在请求模型…</p>
    </div>
    <template #footer>
      <el-button size="small" @click="aiOpen = false">关闭</el-button>
      <el-button v-if="aiBusy" size="small" type="danger" plain @click="stopAI">停止生成</el-button>
      <el-button v-else size="small" @click="startAI">
        {{ aiCurrentText ? '重新生成' : '开始分析' }}
      </el-button>
      <el-button size="small" type="primary" :disabled="aiBusy || !aiCurrentText" @click="exportMd">
        导出 Markdown
      </el-button>
    </template>
  </el-dialog>
</div>`,
  data() {
    return {
      engine: { ready: false, version: '', path: '', error: '' },
      engineLoaded: false,
      // 引擎自动安装：下载 70MB，必须给进度（同步转圈分不清「在下载」还是「卡死」）
      installing: false,
      installMsg: '',
      installPct: 0,
      registries: [],
      registryId: null,
      repos: [],
      repo: '',
      tags: [],
      tag: '',
      loadingRepos: false,
      loadingTags: false,
      scanning: false,
      taskKey: '',
      taskMsg: '',
      history: [],
      loadingHistory: false,
      current: null,
      vulns: [],
      detailLoading: false,
      // AI 分析：弹框展示，流式文本按 scan.id 缓存（切记录再切回来还在）
      aiText: {},
      // aiBusyId 记录「哪条扫描正在生成」。生成脱离弹框生命周期（关掉不中断），
      // 所以不能用单个布尔：只有切回同一条记录时才该显示「分析中」。
      aiBusyId: 0,
      aiTimer: null,
      aiError: '',
      aiOpen: false
    }
  },
  computed: {
    riskyCount() {
      return this.history.filter(h => (h.critical || 0) + (h.high || 0) > 0).length
    },
    // 当前这条记录是否正在生成（生成任务可能是在弹框关闭前发起的）
    aiBusy() {
      return !!this.current && this.aiBusyId === this.current.id
    },
    aiCurrentText() {
      return (this.current && this.aiText[this.current.id]) || ''
    },
    aiCurrentHtml() {
      return renderMd(this.aiCurrentText)
    },
    aiTitle() {
      if (!this.current) return 'AI 分析与修复建议'
      return 'AI 分析与修复建议 · ' + this.current.repo + ':' + this.current.tag
    }
  },
  mounted() {
    this.loadEngine()
    this.loadRegistries()
    this.loadHistory()
  },
  beforeUnmount() {
    // 轮询定时器不清会在组件销毁后继续跑，回调里还会去改已经废弃的 this
    this.stopWaitAI()
  },
  methods: {
    async loadEngine() {
      try {
        const r = await api.get('/containerscan/engine')
        if (r && r.code === 0) this.engine = r.data || this.engine
      } catch (e) { /* 拦截器已提示 */ } finally { this.engineLoaded = true }
    },
    // 自动下载安装：POST 发起 → 轮询同一路径看进度 → 完成后重新探测引擎。
    // 下载 70MB 期间前端只转圈会让人以为卡死，故必须显示百分比。
    async installEngine() {
      if (this.installing) return
      this.installing = true
      this.installMsg = '正在获取校验文件…'
      this.installPct = 0
      try {
        const r = await api.post('/containerscan/engine/install')
        if (!r || r.code !== 0) { this.installing = false; return }
        this.applyInstall(r.data)
        setTimeout(this.pollInstall, 600)
      } catch (e) { this.installing = false }
    },
    async pollInstall() {
      let d = null
      try {
        const r = await api.get('/containerscan/engine/install')
        if (!r || r.code !== 0) { this.installing = false; return }
        d = r.data || {}
      } catch (e) { this.installing = false; return }
      this.applyInstall(d)
      if (d.running) { setTimeout(this.pollInstall, 800); return }
      this.installing = false
      if (d.phase === 'error') { ElMessage.error(d.message || '安装失败'); return }
      ElMessage.success(d.message || '已安装扫描引擎')
      await this.loadEngine()
    },
    applyInstall(d) {
      if (!d) return
      this.installMsg = d.message || this.installMsg
      // Content-Length 缺失时 total 为 0：此时只显示阶段文案，不显示百分比
      this.installPct = d.total > 0 ? Math.min(100, Math.round((d.done || 0) * 100 / d.total)) : 0
    },
    async loadRegistries() {
      try {
        const r = await api.get('/registry', { params: { page: 1, page_size: 100 } })
        if (r && r.code === 0 && r.data) {
          this.registries = r.data.list || []
          if (!this.registryId && this.registries.length) {
            this.registryId = this.registries[0].id
            this.loadRepos()
          }
        }
      } catch (e) { /* 拦截器已提示 */ }
    },
    onRegistry() {
      this.repo = ''
      this.tag = ''
      this.tags = []
      this.repos = []
      this.loadRepos()
    },
    async loadRepos() {
      if (!this.registryId) return
      this.loadingRepos = true
      try {
        const r = await api.get('/registry/' + this.registryId + '/catalog')
        if (r && r.code === 0 && r.data) {
          this.repos = r.data.list || []
          // 自动选中第一个镜像：进来就能直接点「开始扫描」，少一次无意义的下拉操作
          if (this.repos.length && !this.repo) {
            this.repo = this.repos[0].name
            this.onRepo()
          }
        }
      } catch (e) { /* 拦截器已提示 */ } finally { this.loadingRepos = false }
    },
    async onRepo() {
      this.tag = 'latest'
      this.tags = []
      if (!this.repo) return
      this.loadingTags = true
      try {
        const r = await api.get('/registry/' + this.registryId + '/tags', { params: { name: this.repo } })
        if (r && r.code === 0 && r.data) this.tags = r.data.tags || []
        // tags 里没有 latest 时不硬塞（allow-create 仍可手输）
      } catch (e) { /* 拦截器已提示 */ } finally { this.loadingTags = false }
    },
    async startScan() {
      if (!this.repo || this.scanning) return
      this.scanning = true
      this.taskMsg = '正在提交扫描任务…'
      try {
        const r = await api.post('/containerscan/scan', {
          registry_id: this.registryId,
          repo: this.repo,
          tag: this.tag || 'latest'
        })
        if (!r || r.code !== 0) { this.scanning = false; return }
        this.taskKey = r.data.key
        this.taskMsg = '已提交，正在拉取镜像…'
        await this.loadHistory()
        setTimeout(this.pollTask, 800)
      } catch (e) { this.scanning = false }
    },
    // pollTask 轮询任务：扫描是长任务，进度只有阶段文案 + 已用时间
    async pollTask() {
      if (!this.taskKey) { this.scanning = false; return }
      let d = null
      try {
        const r = await api.get('/containerscan/progress', { params: { key: this.taskKey } })
        if (!r || r.code !== 0) { this.scanning = false; return }
        d = r.data || {}
      } catch (e) { this.scanning = false; return }

      if (!d.found) { this.scanning = false; return }
      this.taskMsg = (d.status && d.status.message) || this.taskMsg
      if (d.active) { setTimeout(this.pollTask, 1500); return }

      this.scanning = false
      const st = d.status || {}
      if (st.phase === 'error') ElMessage.error(st.message || '扫描失败')
      else ElMessage.success(st.message || '扫描完成')
      await this.loadHistory()
      const hit = this.history.find(h => h.id === st.scan_id)
      if (hit) this.selectScan(hit)
    },
    async loadHistory() {
      this.loadingHistory = true
      try {
        const r = await api.get('/containerscan/scans', { params: { limit: 60 } })
        if (r && r.code === 0 && r.data) this.history = r.data.list || []
      } catch (e) { /* 拦截器已提示 */ } finally { this.loadingHistory = false }
    },
    async selectScan(row) {
      this.current = row
      this.vulns = []
      this.aiError = ''
      this.stopWaitAI()
      if (row.status === 'running') return
      this.detailLoading = true
      try {
        const r = await api.get('/containerscan/scan/' + row.id)
        if (r && r.code === 0 && r.data) {
          this.current = r.data.scan || row
          this.vulns = r.data.vulns || []
          // 上次生成过的分析直接回填：结论跟着记录走，换台机器/重启后还在
          if (this.current.ai_report) this.aiText[this.current.id] = this.current.ai_report
        }
      } catch (e) { /* 拦截器已提示 */ } finally { this.detailLoading = false }
      // 上一次分析可能还在后台跑（关掉弹框后继续生成）：问一下后端，别让用户干等
      this.syncAIState(row.id)
    },

    // openAI 打开分析弹框：已有报告就直接看，没有才开始生成。
    // 重看历史结论不该再烧一次 token —— 想重算点弹框里的「重新生成」。
    openAI() {
      const scan = this.current
      if (!scan) return
      this.aiOpen = true
      if (this.aiText[scan.id]) return
      if (scan.ai_report) { this.aiText[scan.id] = scan.ai_report; return }
      if (this.aiBusy) return
      this.startAI()
    },

    // startAI 发起生成。SSE 帧 = delta（增量文本）/ error / final。
    //
    // 关闭弹框**不中断生成**：后端跑在请求生命周期之外，连接断了它照样跑完并落库。
    // 所以这里不 abort，onError（连接断开）也只当作「看不见进度」，
    // 转而用轮询等结果 —— 结论不该因为关了个弹框而白等一场。
    startAI() {
      const scan = this.current
      if (!scan || this.aiBusy) return
      const sse = window.__INFRA_SSE__
      if (!sse) { ElMessage.error('流式通道不可用：请在桌面应用中运行'); return }
      this.aiOpen = true
      this.aiBusyId = scan.id
      this.aiError = ''
      this.aiText[scan.id] = ''
      sse.post('/api/containerscan/scan/' + scan.id + '/ai', {}, {
        onEvent: (type, data) => {
          let ev = {}
          try { ev = JSON.parse(data) } catch (e) { return }
          if (type === 'delta') {
            this.aiText[scan.id] = (this.aiText[scan.id] || '') + (ev.text || '')
            return
          }
          if (type === 'error') { this.aiError = ev.message || 'AI 分析失败'; return }
          if (type === 'final' && ev.ai_at && this.current && this.current.id === scan.id) {
            this.current = Object.assign({}, this.current, { ai_at: ev.ai_at })
          }
        },
        onEnd: () => {
          if (this.aiBusyId === scan.id) this.aiBusyId = 0
          if (this.aiError) {
            // 失败不会落库：清掉半截内容，重新打开时不该看到残缺报告
            delete this.aiText[scan.id]
            return
          }
          this.applyAIReady(scan.id)
          ElMessage.success('分析报告生成完毕')
        },
        onError: (err) => {
          // 连接断了，但后台可能还在生成：交给轮询收尾，别急着报错
          this.aiError = (err && err.message) || '连接中断'
          this.waitAI(scan.id)
        }
      })
    },

    // stopAI 手动停止：真打断后端生成（取消模型请求），半截报告不保留。
    // 与「关闭弹框」是两件事——关弹框只是不看了，生成继续。
    async stopAI() {
      const scan = this.current
      if (!scan) return
      const r = await api.post('/containerscan/scan/' + scan.id + '/ai/stop')
      if (!r || r.code !== 0) return
      this.stopWaitAI()
      if (this.aiBusyId === scan.id) this.aiBusyId = 0
      delete this.aiText[scan.id]
      this.aiError = ''
      ElMessage.info('已停止生成')
    },

    // syncAIState 进记录时问一次后端：这条的分析是不是还在后台跑。
    async syncAIState(scanID) {
      try {
        const r = await api.get('/containerscan/scan/' + scanID + '/ai')
        if (!r || r.code !== 0 || !r.data) return
        if (r.data.running) {
          this.aiBusyId = scanID
          this.waitAI(scanID)
        } else if (r.data.stopped) {
          // 上次是用户自己停的：不要再弹错误，也不该显示半截内容
          delete this.aiText[scanID]
        } else if (r.data.error) {
          this.aiError = r.data.error
        }
      } catch (e) { /* 拦截器已提示 */ }
    },

    // waitAI 轮询后台生成结果：弹框关过、页面刷新过都靠它把结论找回来。
    // 3 秒一次，最长等 30 分钟（与后端 aiMaxTimeout 对齐），切走记录即停。
    waitAI(scanID) {
      this.stopWaitAI()
      const started = Date.now()
      const tick = async () => {
        if (!this.current || this.current.id !== scanID) return
        if (Date.now() - started > 30 * 60 * 1000) {
          this.aiBusyId = 0
          this.aiError = this.aiError || '分析超时，请重试'
          return
        }
        let d = null
        try {
          const r = await api.get('/containerscan/scan/' + scanID + '/ai')
          if (r && r.code === 0) d = r.data || {}
        } catch (e) { /* 网络抖动继续等 */ }
        if (d && d.running) { this.aiTimer = setTimeout(tick, 3000); return }
        if (this.aiBusyId === scanID) this.aiBusyId = 0
        if (d && d.stopped) {
          // 被手动停止：半截内容没落库，清掉即可，不报错
          delete this.aiText[scanID]
          return
        }
        if (d && d.error) this.aiError = d.error
        await this.reloadAIResult(scanID)
      }
      this.aiTimer = setTimeout(tick, 1500)
    },

    stopWaitAI() {
      if (this.aiTimer) { clearTimeout(this.aiTimer); this.aiTimer = null }
    },

    // reloadAIResult 把落库的报告读回来（后台生成时前端没在线收流，只能这样取全文）
    async reloadAIResult(scanID) {
      try {
        const r = await api.get('/containerscan/scan/' + scanID)
        if (!r || r.code !== 0 || !r.data || !r.data.scan) return
        if (this.current && this.current.id === scanID) this.current = r.data.scan
        const rep = r.data.scan.ai_report
        if (rep) {
          this.aiText[scanID] = rep
          this.applyAIReady(scanID)
          ElMessage.success('分析报告已生成')
        }
      } catch (e) { /* 拦截器已提示 */ }
    },

    // applyAIReady 把「有报告」标到列表与当前行：重进页面时按钮直接变「查看分析」
    applyAIReady(scanID) {
      const h = this.history.find(x => x.id === scanID)
      if (h) h.ai_ready = true
      if (this.current && this.current.id === scanID) {
        this.current = Object.assign({}, this.current, {
          ai_ready: true,
          ai_report: this.aiText[scanID] || this.current.ai_report
        })
      }
    },

    // removeScan 删除一条扫描：明细与 AI 报告一起删（报告是同一行里的一列，不留孤儿）
    async removeScan() {
      const scan = this.current
      if (!scan) return
      if (this.aiBusy) { ElMessage.warning('这条记录正在分析中，完成后再删除'); return }
      try {
        await ElMessageBox.confirm(
          '删除后，这次扫描的漏洞明细与 AI 分析报告会一并删除，无法恢复。',
          '删除扫描记录',
          { type: 'warning', confirmButtonText: '删除', cancelButtonText: '取消' })
      } catch (e) { return }
      const r = await api.delete('/containerscan/scan/' + scan.id)
      if (r && r.code === 0) {
        delete this.aiText[scan.id]
        this.current = null
        this.vulns = []
        this.stopWaitAI()
        ElMessage.success('已删除')
        await this.loadHistory()
      }
    },
    // 导出 Markdown：后端生成正文（含扫描摘要 + AI 结论），桌面端走原生保存对话框，
    // 浏览器调试环境退化成 Blob 下载。两条路用同一份内容，不额外维护两套模板。
    async exportMd() {
      const scan = this.current
      if (!scan) return
      const r = await api.get('/containerscan/scan/' + scan.id + '/export')
      if (!r || r.code !== 0 || !r.data || !r.data.content) return
      const filename = r.data.filename || 'report.md'
      const content = r.data.content
      if (window.wails && window.wails.Call) {
        try {
          const p = await window.wails.Call.ByName('infra-ops/desktop.FileService.SaveTextFile',
            '导出依赖漏洞报告', filename, 'Markdown 文件 (*.md)', '*.md', content)
          if (p) ElMessage.success('已导出：' + p)
        } catch (e) {
          ElMessage.error('导出失败：' + ((e && e.message) || e))
        }
        return
      }
      const url = URL.createObjectURL(new Blob([content], { type: 'text/markdown;charset=utf-8' }))
      const a = document.createElement('a')
      a.href = url
      a.download = filename
      document.body.appendChild(a)
      a.click()
      document.body.removeChild(a)
      setTimeout(() => URL.revokeObjectURL(url), 1000)
    },
    // pickTrivy 走 Wails 原生文件对话框：路径由后端持久化到 settings.trivy_path
    async pickTrivy() {
      if (!window.wails || !window.wails.Call) {
        ElMessage.warning('指定可执行文件需要在桌面端使用')
        return
      }
      try {
        const picked = await window.wails.Call.ByName(
          'infra-ops/desktop.FileService.PickFiles', '选择 trivy 可执行文件')
        const p = Array.isArray(picked) ? picked[0] : picked
        if (!p) return
        const r = await api.put('/containerscan/engine', { path: p })
        if (r && r.code === 0) {
          this.engine = r.data || this.engine
          ElMessage.success('已设置扫描引擎：' + (this.engine.version || p))
        }
      } catch (e) {
        ElMessage.error((e && e.message) || '设置扫描引擎失败')
      }
    }
  }
}
