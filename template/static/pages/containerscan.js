// 容器镜像漏洞扫描：选 Registry 镜像 tag → 后台扫描 → 历史与明细。
//
// 扫描对象是「Registry 里的镜像」，不是运行中的容器 —— 这样部署前就能扫，
// 也不依赖目标主机是否可达。结论按扫描时刻的 digest 固化，tag 漂移不会污染历史。
window.ContainerScanPage = {
  props: ['page', 'versionData'],
  components: {
    'containerscan-detail': window.ContainerScanDetail
  },
  template: `
<div class="tool-page tool-page--containerscan">
  <section class="tool-intro">
    <div class="tool-intro-copy">
      <span class="tool-eyebrow">CONTAINER IMAGE SCAN</span>
      <h1>镜像漏洞</h1>
      <p>Registry 镜像静态扫描 · OS 包漏洞（CVE）· 修复版本与可修复判定（只读，不改动镜像）</p>
    </div>
    <div class="tool-intro-stats">
      <div class="tool-mini-stat"><span>扫描记录</span><strong>{{ history.length }}</strong></div>
      <div class="tool-mini-stat"><span>有高危</span><strong>{{ riskyCount }}</strong></div>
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
        <span class="tool-list-sub">镜像仓库连接 · 仓库 · 标签；扫描为只读操作</span>
      </div>
      <div class="header-extra">
        <!-- 库时间必须露出来：漏洞结论只在「这个时间点」成立，过期了要能看见 -->
        <span v-if="engine.ready && engine.db_updated_at" class="cscan-db-hint"
          :title="'漏洞库构建时间，结论以此为基准'">漏洞库 {{ engine.db_updated_at }}</span>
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
            <div class="cscan-hist-top mono">{{ h.repo }}<span class="faint">:{{ h.tag }}</span></div>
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

      <containerscan-detail :scan="current" :vulns="vulns" :loading="detailLoading" />
    </div>

    <div v-if="scanning" class="cscan-progress">
      <span class="cscan-progress-dot"></span>
      <span>{{ taskMsg || '扫描中…' }}</span>
      <span class="faint">大镜像首次扫描需要下载漏洞库，可能几分钟</span>
    </div>
  </div>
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
      detailLoading: false
    }
  },
  computed: {
    riskyCount() {
      return this.history.filter(h => (h.critical || 0) + (h.high || 0) > 0).length
    }
  },
  mounted() {
    this.loadEngine()
    this.loadRegistries()
    this.loadHistory()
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
      if (row.status === 'running') return
      this.detailLoading = true
      try {
        const r = await api.get('/containerscan/scan/' + row.id)
        if (r && r.code === 0 && r.data) {
          this.current = r.data.scan || row
          this.vulns = r.data.vulns || []
        }
      } catch (e) { /* 拦截器已提示 */ } finally { this.detailLoading = false }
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
