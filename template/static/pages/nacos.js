// Nacos 工具页面：连接列表 + 新增编辑抽屉 + 配置控制台容器。
window.NacosPage = {
  props: ['page', 'versionData'],
  components: { 'nacos-console': window.NacosConsole },
  template: `
<div>
  <!-- 视图一：连接列表 -->
  <template v-if="!current">
    <div class="tool-page tool-page--nacos">
      <section class="tool-intro">
        <div class="tool-intro-copy">
          <span class="tool-eyebrow">NACOS CLIENT</span>
          <h1>Nacos</h1>
          <p>命名空间切换 · 配置检索 / 查看 / 编辑发布 · 支持账号鉴权 · 密码加密托管</p>
        </div>
        <div class="tool-intro-stats">
          <div class="tool-mini-stat"><span>连接</span><strong>{{total}}</strong></div>
          <div class="tool-mini-stat"><span>在线</span><strong>{{onlineCount}}</strong></div>
        </div>
      </section>

      <div class="page-card tool-panel">
        <div class="card-header">
          <div class="tool-list-title">
            <span class="title">连接列表</span>
            <span class="tool-list-sub">打开后可浏览命名空间、检索并编辑配置</span>
          </div>
          <div class="header-extra">
            <el-button text :loading="pinging" @click="loadConns"><el-icon style="margin-right:4px"><Refresh /></el-icon>刷新</el-button>
            <el-button type="primary" @click="openForm(null)">新增连接</el-button>
          </div>
        </div>

        <el-table class="hosts-table" :data="conns" style="width:100%" v-loading="loadingConn">
          <el-table-column label="连接" min-width="250">
            <template #default="{row}">
              <div><span style="font-weight:600">{{row.name}}</span></div>
              <div class="mono" style="font-size:12px;color:#9CA3AF">{{row.address}}</div>
            </template>
          </el-table-column>
          <el-table-column label="状态" width="98">
            <template #default="{row}"><span class="tool-status" :class="stClass(row._st)"><span class="st-dot"></span>{{row._testing ? '探测中' : stText(row._st)}}</span></template>
          </el-table-column>
          <el-table-column label="版本" width="120">
            <template #default="{row}"><span class="mono" style="font-size:12.5px;color:#6B7280">{{row._version || '-'}}</span></template>
          </el-table-column>
          <el-table-column label="鉴权" width="110">
            <template #default="{row}">
              <span class="action-badge" :class="row.username ? 'info' : 'other'">{{row.username ? '账号登录' : '匿名'}}</span>
            </template>
          </el-table-column>
          <el-table-column label="默认命名空间" width="140">
            <template #default="{row}"><span class="mono" style="font-size:12.5px">{{row.namespace || 'public'}}</span></template>
          </el-table-column>
          <el-table-column label="备注" min-width="120">
            <template #default="{row}"><span :data-infra-value="row.remark" style="color:#6B7280">{{row.remark || '-'}}</span></template>
          </el-table-column>
          <el-table-column label="更新时间" width="158">
            <template #default="{row}"><span class="mono" style="font-size:12.5px;color:#6B7280">{{row.updated_at||'-'}}</span></template>
          </el-table-column>
          <el-table-column label="" width="264" fixed="right">
            <template #default="{row}">
              <div class="ops-cell">
                <el-button size="small" text @click="openDetail(row)">详情</el-button>
                <el-button size="small" text @click="openForm(row)">编辑</el-button>
                <el-button size="small" text :loading="row._testing" @click="testConn(row)">测试</el-button>
                <el-button size="small" text type="primary" @click="enter(row)">打开</el-button>
                <el-button size="small" text type="danger" @click="delConn(row)">删除</el-button>
              </div>
            </template>
          </el-table-column>
        </el-table>
        <div class="tool-empty-table" v-if="!loadingConn && !conns.length"><empty-state text="暂无连接，点击右上角「新增连接」开始" /></div>
        <div class="tool-pagination" v-if="total>20"><el-pagination v-model:current-page="pg" :page-size="20" :total="total" layout="total, prev, pager, next" @current-change="loadConns" /></div>
      </div>
    </div>

    <el-dialog v-model="dialog" :title="form.id?'编辑连接':'新增连接'" width="600px" append-to-body>
      <el-form :model="form" label-position="top">
        <el-form-item label="名称" required><el-input v-model="form.name" placeholder="例如：网关配置-nacos-生产" /></el-form-item>
        <el-form-item label="接入地址" required>
          <el-input v-model="form.address" placeholder="http://192.168.6.42:8848" />
          <div class="mysql-form-hint">填控制台地址即可；带不带结尾的 /nacos 都会自动处理，HTTPS 也支持。</div>
        </el-form-item>
        <div class="mysql-two-col">
          <el-form-item label="用户名"><el-input v-model="form.username" placeholder="未开鉴权可留空" /></el-form-item>
          <el-form-item label="密码">
            <el-input v-model="form.password" type="password" show-password
              :placeholder="form.has_password ? '已回填当前密码，可直接修改；清空则保持原值' : '未设置密码（留空即匿名访问）'" />
          </el-form-item>
        </div>
        <el-form-item label="默认命名空间">
          <el-input v-model="form.namespace" placeholder="留空 = public；也可填命名空间 ID" />
          <div class="mysql-form-hint">打开工作台时的初始命名空间，进去后可在顶部随时切换。</div>
        </el-form-item>
        <el-form-item label="备注"><el-input v-model="form.remark" type="textarea" :rows="2" /></el-form-item>
      </el-form>
      <template #footer><el-button @click="dialog=false">取消</el-button><el-button type="primary" :loading="saving" @click="save">保存</el-button></template>
    </el-dialog>

    <!-- 连接详情：把「换个客户端登录」需要的账号/密码直接摊开，省得再去翻配置 -->
    <el-dialog v-model="detailOpen" title="连接详情" width="620px" append-to-body class="nacos-detail-dialog" @closed="clearDetail">
      <div class="nacos-detail">
        <div class="nacos-detail-row">
          <span class="k">名称</span><span class="v">{{ detail.name || '-' }}</span>
        </div>
        <div class="nacos-detail-row">
          <span class="k">接入地址</span>
          <span class="v mono">{{ detail.address || '-' }}</span>
          <el-button v-if="detail.address" size="small" text @click="copyDetail(detail.address, '接入地址')">复制</el-button>
        </div>
        <div class="nacos-detail-row">
          <span class="k">控制台地址</span>
          <span class="v mono">{{ consoleURL }}</span>
          <el-button size="small" text @click="copyDetail(consoleURL, '控制台地址')">复制</el-button>
        </div>
        <div class="nacos-detail-row">
          <span class="k">用户名</span>
          <span class="v mono">{{ detail.username || '（未配置，匿名访问）' }}</span>
          <el-button v-if="detail.username" size="small" text @click="copyDetail(detail.username, '用户名')">复制</el-button>
        </div>
        <div class="nacos-detail-row">
          <span class="k">密码</span>
          <span class="v mono">{{ detail.password || '（未配置密码）' }}</span>
          <el-button v-if="detail.password" size="small" text @click="copyDetail(detail.password, '密码')">复制</el-button>
        </div>
        <div class="nacos-detail-row">
          <span class="k">默认命名空间</span><span class="v mono">{{ detail.namespace || 'public' }}</span>
        </div>
        <div class="nacos-detail-row">
          <span class="k">备注</span><span class="v">{{ detail.remark || '-' }}</span>
        </div>
        <div class="nacos-detail-row">
          <span class="k">创建 / 更新</span>
          <span class="v mono">{{ detail.created_at || '-' }} / {{ detail.updated_at || '-' }}</span>
        </div>
      </div>
      <template #footer>
        <span class="nacos-detail-hint">明文仅在本机显示，本次查看已记入审计</span>
        <el-button @click="detailOpen=false">关闭</el-button>
        <el-button type="primary" @click="editFromDetail">编辑该连接</el-button>
      </template>
    </el-dialog>
  </template>

  <!-- 视图二：配置控制台 -->
  <nacos-console v-else :conn="current" @exit="current=null" />
</div>`,
  data() {
    return {
      conns: [], loadingConn: false, pinging: false, pg: 1, total: 0,
      dialog: false, form: {}, saving: false, current: null,
      // 详情弹窗：detail 是后端解出来的明文（只在弹窗生命周期内存在）
      detailOpen: false, detail: {}
    }
  },
  computed: {
    onlineCount() { return this.conns.filter(c => c._st === 1).length },
    // 控制台地址：后端收地址时已归一化，这里只补结尾的 /nacos（用户复制去浏览器直接用）
    consoleURL() {
      const a = String(this.detail.address || '').trim().replace(/\/+$/, '')
      if (!a) return '-'
      return /\/nacos$/i.test(a) ? a : a + '/nacos'
    }
  },
  mounted() { this.loadConns() },
  methods: {
    async loadConns() {
      this.loadingConn = true
      try {
        const r = await api.get('/nacos', { params: { page: this.pg, page_size: 20 } })
        if (r.code === 0) { this.conns = r.data?.list || []; this.total = r.data?.total || 0; this.pingAll() }
      } catch (e) { /* 拦截器已提示 */ } finally { this.loadingConn = false }
    },
    async pingAll() {
      this.pinging = true
      this.conns.forEach(row => { row._st = undefined; row._version = '' })
      await Promise.allSettled(this.conns.map(async (row) => {
        try {
          // 后台自动探活：silent 掉错误通知（连接状态用行内的「不可用」表达）；
          // 超时给 30s，比后端 15s 的探测超时更宽，让后端先把可读的失败原因带回来
          const r = await api.get('/nacos/' + row.id + '/ping', { silent: true, timeout: 30000 })
          if (r.code === 0) { row._st = 1; row._version = r.data?.version || '' } else { row._st = 0 }
        } catch (e) { row._st = 0 }
      }))
      this.pinging = false
    },
    stText(s) { return s === 1 ? '在线' : s === 0 ? '不可用' : '未验证' },
    stClass(s) { return s === 1 ? 'ok' : s === 0 ? 'fail' : 'idle' },
    async openForm(row, knownPassword) {
      this.form = row
        ? { id: row.id, name: row.name, address: row.address, username: row.username || '', password: '', namespace: row.namespace || '', remark: row.remark, has_password: row.has_password }
        : { name: '', address: '', username: '', password: '', namespace: '', remark: '' }
      this.dialog = true
      if (!row) return
      // 详情里已经取过明文就直接用，避免再打一次接口、再留一条重复审计
      if (knownPassword !== undefined) { this.form.password = knownPassword; return }
      // 明文回填：密码在列表里永远不下发，编辑时单独取一次（会留一条审计）。
      // 取不到（主密钥换过）就留空，仍然可以改其它字段；留空保存 = 保持原密码。
      try {
        const r = await api.get('/nacos/' + row.id + '/detail')
        if (r.code === 0 && this.form.id === row.id && !this.form.password) {
          this.form.password = r.data.password || ''
        }
      } catch (e) { /* 拦截器已提示具体原因 */ }
    },
    async save() {
      if (!this.form.name) { ElMessage.warning('请填写名称'); return }
      if (!this.form.address) { ElMessage.warning('请填写接入地址'); return }
      this.saving = true
      try {
        const d = { ...this.form }
        if (!d.password) delete d.password
        if (this.form.id) await api.put('/nacos/' + this.form.id, d)
        else await api.post('/nacos', d)
        this.dialog = false
        this.loadConns()
      } catch (e) { /* 拦截器已提示 */ } finally { this.saving = false }
    },
    // openDetail 拉明文详情：密码只在后端解密，前端拿到的这份用完即弃（关弹窗清空）
    async openDetail(row) {
      try {
        const r = await api.get('/nacos/' + row.id + '/detail')
        if (r.code !== 0) return
        this.detail = r.data || {}
        this.detailOpen = true
      } catch (e) { /* 拦截器已提示 */ }
    },
    // 关弹窗即抹掉内存里的明文，不在页面上留副本
    clearDetail() { this.detail = {} },
    copyDetail(text, label) {
      const s = String(text || '')
      if (!s) return
      if (!window.copyText) { ElMessage.error('复制组件未加载（clipboard.js），请重启应用'); return }
      window.copyText(s, label + '已复制')
    },
    // editFromDetail 详情里直接跳到编辑：省掉「关掉详情 → 回列表找那一行」，顺便把刚取到的明文带过去
    editFromDetail() {
      const row = this.conns.find(c => c.id === this.detail.id)
      const pw = this.detail.password || ''
      this.detailOpen = false
      this.detail = {}
      if (row) this.openForm(row, pw)
    },
    delConn(row) {
      this.$confirm('确认删除该 Nacos 连接？不影响 Nacos 服务本身。', '提示', { type: 'warning' })
        .then(async () => { try { await api.delete('/nacos/' + row.id); this.loadConns() } catch (e) { /* */ } })
        .catch(() => {})
    },
    async testConn(row) {
      row._testing = true
      try {
        // 手动测试要看到失败原因：超时给到 30s，避免后端 15s 的探测结论还没回来前端就先报超时
        const r = await api.get('/nacos/' + row.id + '/ping', { timeout: 30000 })
        if (r.code === 0) this.$message.success('连接正常' + (r.data?.version ? '（v' + r.data.version + '）' : '') + '，延迟 ' + (r.data?.latency_ms ?? '') + ' ms')
        else ElMessage.error(r.message)
      } catch (e) { /* 拦截器已提示 */ } finally { row._testing = false }
    },
    enter(row) { this.current = row }
  }
}
