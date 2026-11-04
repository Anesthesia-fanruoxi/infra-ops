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
            <template #default="{row}"><span :title="row.remark" style="color:#6B7280">{{row.remark || '-'}}</span></template>
          </el-table-column>
          <el-table-column label="更新时间" width="158">
            <template #default="{row}"><span class="mono" style="font-size:12.5px;color:#6B7280">{{row.updated_at||'-'}}</span></template>
          </el-table-column>
          <el-table-column label="" width="200" fixed="right">
            <template #default="{row}">
              <div class="ops-cell">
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
            <el-input v-model="form.password" type="password" show-password :placeholder="form.has_password?'留空则不修改':''" />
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
  </template>

  <!-- 视图二：配置控制台 -->
  <nacos-console v-else :conn="current" @exit="current=null" />
</div>`,
  data() {
    return {
      conns: [], loadingConn: false, pinging: false, pg: 1, total: 0,
      dialog: false, form: {}, saving: false, current: null
    }
  },
  computed: {
    onlineCount() { return this.conns.filter(c => c._st === 1).length }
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
          const r = await api.get('/nacos/' + row.id + '/ping')
          if (r.code === 0) { row._st = 1; row._version = r.data?.version || '' } else { row._st = 0 }
        } catch (e) { row._st = 0 }
      }))
      this.pinging = false
    },
    stText(s) { return s === 1 ? '在线' : s === 0 ? '不可用' : '未验证' },
    stClass(s) { return s === 1 ? 'ok' : s === 0 ? 'fail' : 'idle' },
    openForm(row) {
      this.form = row
        ? { id: row.id, name: row.name, address: row.address, username: row.username || '', password: '', namespace: row.namespace || '', remark: row.remark, has_password: row.has_password }
        : { name: '', address: '', username: '', password: '', namespace: '', remark: '' }
      this.dialog = true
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
    delConn(row) {
      this.$confirm('确认删除该 Nacos 连接？不影响 Nacos 服务本身。', '提示', { type: 'warning' })
        .then(async () => { try { await api.delete('/nacos/' + row.id); this.loadConns() } catch (e) { /* */ } })
        .catch(() => {})
    },
    async testConn(row) {
      row._testing = true
      try {
        const r = await api.get('/nacos/' + row.id + '/ping')
        if (r.code === 0) this.$message.success('连接正常' + (r.data?.version ? '（v' + r.data.version + '）' : '') + '，延迟 ' + (r.data?.latency_ms ?? '') + ' ms')
        else ElMessage.error(r.message)
      } catch (e) { /* 拦截器已提示 */ } finally { row._testing = false }
    },
    enter(row) { this.current = row }
  }
}
