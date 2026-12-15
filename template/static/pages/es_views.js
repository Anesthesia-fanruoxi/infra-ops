// ES 控制台 · 数据视图 tab（F2）：视图列表 + 抽屉新建/编辑（左表单 / 右索引过滤）+ 删除。
// 新建与编辑共用同一抽屉：仅标题、提交文案、回填与提交报文（只传变更字段）不同。
// 点视图名进入 Discover（es_discover.js，页面内展开，不新增路由）。
window.EsViewsTab = {
  props: ['conn'],
  components: { 'es-discover': window.EsDiscover },
  template: `
<div>
  <!-- Discover 全宽视图 -->
  <es-discover v-if="activeView" :conn="conn" :view="activeView" @back="activeView=null" />

  <template v-else>
    <div class="es-toolbar">
      <el-button type="primary" @click="openWizard">新建数据视图</el-button>
      <el-button @click="loadViews">刷新</el-button>
    </div>
    <el-table class="hosts-table" :data="views" style="width:100%" size="small" v-loading="loading">
      <el-table-column label="视图" min-width="170">
        <template #default="{row}"><span class="mono es-link" @click="enterView(row)">{{row.name}}</span></template>
      </el-table-column>
      <el-table-column label="索引匹配" min-width="170"><template #default="{row}"><span class="mono">{{row.index_pattern}}</span></template></el-table-column>
      <el-table-column label="时间字段" width="140"><template #default="{row}"><span class="mono">{{row.time_field}}</span></template></el-table-column>
      <el-table-column label="字段数" width="80"><template #default="{row}"><span class="mono">{{row.field_count}}</span></template></el-table-column>
      <el-table-column label="同步" width="170">
        <template #default="{row}">
          <span class="es-sync-badge" :class="'s-' + row.sync_status">
            <span class="st-dot"></span>{{syncText(row)}}
          </span>
          <div v-if="row.sync_status==='failed' && row.sync_error" class="es-sync-err">{{row.sync_error}}</div>
        </template>
      </el-table-column>
      <el-table-column label="同步于" width="150"><template #default="{row}"><span class="mono">{{(row.synced_at||'').slice(0,16) || '-'}}</span></template></el-table-column>
      <el-table-column label="" width="210" fixed="right">
        <template #default="{row}">
          <div class="ops-cell">
            <el-button size="small" text type="primary" @click="enterView(row)">检索</el-button>
            <el-button size="small" text :loading="row._refreshing" @click="refresh(row)">刷新字段</el-button>
            <el-button size="small" text @click="openEdit(row)">编辑</el-button>
            <el-button size="small" text type="danger" @click="del(row)">删除</el-button>
          </div>
        </template>
      </el-table-column>
      <template #empty><empty-state text="暂无数据视图：先创建一个视图（名称 / 索引匹配 / 时间字段），再进入检索" /></template>
    </el-table>

    <!-- 新建 / 编辑：同一抽屉 · 左表单 / 右匹配索引。抽屉即开即用；右侧索引列表单独转圈异步加载 -->
    <el-drawer v-model="drawer" :title="drawerTitle" size="760px" append-to-body :close-on-click-modal="false" class="es-view-drawer" @opened="onDrawerOpened">
      <div class="es-view-create">
        <div class="es-view-create-left">
          <el-form label-position="top" @submit.prevent>
            <el-form-item label="名称" required>
              <el-input v-model="form.name" maxlength="64" placeholder="视图名称（同一连接内唯一）" @input="checkDup" />
              <div v-if="dupMsg" class="es-sync-fail" style="margin-top:6px">{{dupMsg}}</div>
            </el-form-item>
            <el-form-item label="索引匹配" required>
              <el-input v-model="form.index_pattern" placeholder="如 ysh 或 logs-*"
                        style="font-family:var(--font-mono)" />
              <div class="es-qc-hint">
                支持 * / ? 与逗号分隔多段；未写通配符时保存自动补 *<span v-if="autoSuffix" class="mono">（{{form.index_pattern.trim()}} → {{autoSuffix}}）</span>
              </div>
            </el-form-item>
            <el-form-item label="时间字段" required>
              <div class="es-tf-row">
                <el-select v-if="timeFields.length" v-model="form.time_field" filterable allow-create default-first-option
                           placeholder="选择或输入时间字段" style="flex:1;min-width:0">
                  <el-option v-for="t in timeFields" :key="t" :label="t" :value="t" />
                </el-select>
                <el-input v-else v-model="form.time_field" placeholder="@timestamp" style="flex:1;min-width:0;font-family:var(--font-mono)" />
                <el-button :loading="fetchingTF" :disabled="!matchedIndices.length" @click="fetchTimeFields">获取</el-button>
              </div>
              <!-- 候选属于右侧第一个匹配索引：pattern 变了旧候选作废（见 onPatternInput） -->
              <div class="es-qc-hint" v-if="!timeFields.length && !tfFetched">
                点击「获取」读取右侧第一个匹配索引的 date 字段（@timestamp 优先）
              </div>
              <div class="es-qc-hint" v-else-if="!timeFields.length">
                该索引未发现 date 类型时间字段，请手动填写（如 @timestamp）
              </div>
              <div class="es-qc-hint" v-else-if="!form.time_field">
                探测到 <b>{{timeFields.length}}</b> 个候选时间字段，请选择其中一个（也可直接输入）
              </div>
              <div class="es-qc-hint" v-else>
                候选 <b>{{timeFields.length}}</b> 个，当前选择 <span class="mono">{{form.time_field}}</span>，下拉可改
              </div>
            </el-form-item>
          </el-form>
          <div class="es-view-create-footer">
            <el-button @click="drawer=false">取消</el-button>
            <el-button type="primary" :loading="saving" :disabled="!canSubmit" @click="submit">{{isEdit ? '保存' : '创建并进入'}}</el-button>
          </div>
        </div>
        <div class="es-view-create-right">
          <div class="es-view-match-head">
            <span>匹配索引</span>
            <span class="mono">{{loadingIdx ? '…' : matchedTotal + ' / ' + totalIndices}}</span>
          </div>
          <div class="es-view-match-list" v-loading="loadingIdx">
            <div v-for="name in matchedIndices" :key="name" class="es-view-match-item mono">{{name}}</div>
            <div v-if="matchedTotal > matchedIndices.length" class="es-lc-empty-hint">共匹配 {{matchedTotal}} 个，仅展示前 {{matchedIndices.length}} 个</div>
            <div v-if="!matchedIndices.length" class="es-lc-empty-hint">
              {{ form.index_pattern.trim() ? '无匹配索引，可试加 * 如 ysh*' : '输入索引匹配后在此过滤'}}
            </div>
          </div>
        </div>
      </div>
    </el-drawer>
  </template>
</div>`,
  data() {
    return {
      views: [], loading: false,
      activeView: null,
      drawer: false, mode: 'create', editId: 0, saving: false,
      origin: { name: '', index_pattern: '', time_field: '' },
      form: { name: '', index_pattern: '', time_field: '' },
      dupMsg: '',
      matchedIndices: [], matchedTotal: 0, totalIndices: 0, loadingIdx: false,
      timeFields: [], tfFetched: false, fetchingTF: false
    }
  },
  computed: {
    isEdit() { return this.mode === 'edit' },
    drawerTitle() { return this.isEdit ? '编辑数据视图' : '新建数据视图' },
    // 保存时会被自动补 * 的预览（仅当补全结果与用户输入不同才提示）
    autoSuffix() {
      const p = (this.form.index_pattern || '').trim()
      if (!p) return ''
      const n = this.normalizePattern(p)
      return n && n !== p ? n : ''
    },
    canSubmit() {
      return !!(this.form.name.trim() && !this.dupMsg && this.form.index_pattern.trim() && this.form.time_field.trim())
    }
  },
  watch: {
    // 输入索引匹配即防抖走后端全量匹配：右侧要反映「真实会命中哪些索引」，
    // 而不是只在已加载的前 100 条里过滤（否则第 101 个索引明明能命中却显示无匹配）。
    'form.index_pattern'() { this.onPatternInput() }
  },
  mounted() { this.loadViews() },
  beforeUnmount() { if (this._matchTimer) { clearTimeout(this._matchTimer); this._matchTimer = null } },
  methods: {
    async loadViews() {
      this.loading = true
      try { const r = await api.get('/es/' + this.conn.id + '/views'); if (r.code === 0) this.views = r.data || [] } catch (e) { /* */ } finally { this.loading = false }
    },
    // 与后端 normalizeIndexPattern 同规则：逐分量补 *，已含 * / ? 的原样
    normalizePattern(p) {
      return (p || '').split(',').map(s => s.trim()).filter(Boolean)
        .map(s => (/[*?]/.test(s) ? s : s + '*')).join(',')
    },
    openWizard() { this.openDrawer('create', null) },
    openEdit(row) { this.openDrawer('edit', row) },
    openDrawer(mode, row) {
      this.mode = mode
      this.editId = row ? row.id : 0
      this.origin = row
        ? { name: row.name, index_pattern: row.index_pattern, time_field: row.time_field }
        : { name: '', index_pattern: '', time_field: '' }
      this.form = { name: this.origin.name, index_pattern: this.origin.index_pattern, time_field: this.origin.time_field }
      this.dupMsg = ''
      this.timeFields = []
      this.tfFetched = false
      this.fetchingTF = false
      this.drawer = true
    },
    async onDrawerOpened() {
      await this.loadIndexNames()
    },
    // loadIndexNames 抽屉打开时拉一次全量基线：totalIndices = 业务索引总数，
    // 再按当前 index_pattern 匹配一次，填充右侧列表。
    async loadIndexNames() {
      this.loadingIdx = true
      try {
        const r = await api.get('/es/' + this.conn.id + '/indices')
        if (r.code === 0) this.totalIndices = r.data?.total || 0
      } catch (e) { /* */ } finally { this.loadingIdx = false }
      await this.matchIndices()
    },
    onPatternInput() {
      if (this._matchTimer) clearTimeout(this._matchTimer)
      // 候选时间字段是「右侧第一个匹配索引」的探测结果：pattern 一变旧候选即作废，
      // 避免拿着上一轮的列表选出一个在新集合里缺失/类型冲突的字段（后端会 4009）。
      if (this.timeFields.length || this.tfFetched) {
        this.timeFields = []
        this.tfFetched = false
      }
      this._matchTimer = setTimeout(() => this.matchIndices(), 300)
    },
    // matchIndices 走后端在全部索引里匹配 index_pattern（用与保存同一套 normalizePattern 规则）。
    // 返回的 list 最多 100 条用于展示，total 是真实命中总数——搜索不再受「只加载了前 100 条」限制。
    async matchIndices() {
      const raw = (this.form.index_pattern || '').trim()
      const q = raw ? this.normalizePattern(raw) : ''
      try {
        const r = await api.get('/es/' + this.conn.id + '/indices', { params: q ? { q } : {} })
        if (r.code !== 0) return
        const list = r.data?.list || []
        this.matchedIndices = list.map(x => x.index).filter(Boolean)
        this.matchedTotal = r.data?.total || 0
        if (!q) this.totalIndices = this.matchedTotal // 空 pattern = 全量基线
      } catch (e) { /* */ }
    },
    syncText(row) {
      return row.sync_status === 'idle' ? '正常' : row.sync_status === 'syncing' ? '同步中' : '失败'
    },
    checkDup() {
      const name = (this.form.name || '').trim()
      this.dupMsg = this.views.some(v => v.name === name && v.id !== this.editId) ? '视图名称在同一连接内已存在' : ''
    },
    // fetchTimeFields 探测「右侧第一个匹配索引」的 date 字段作为候选（多索引 pattern 下探测口径保持不变）。
    // 唯一的行为修正：**不再把候选列表的第一个自动填进表单** —— 多个候选时由用户自己选；
    // 只在「没探测到候选」或「已选值不在候选内」时给提示。
    async fetchTimeFields() {
      const first = this.matchedIndices[0]
      if (!first) { this.$message.warning('右侧暂无匹配索引'); return }
      this.fetchingTF = true
      try {
        const r = await api.post('/es/' + this.conn.id + '/index-pattern/probe', { index_pattern: first })
        if (r.code !== 0) return
        // 探测期间右侧第一个索引变了（pattern 被改过）→ 这一轮结果作废，避免旧候选盖掉新输入
        if (this.matchedIndices[0] !== first) return
        const cands = r.data?.time_fields || []
        this.timeFields = cands
        this.tfFetched = true
        if (!cands.length) {
          this.$message.warning('索引 ' + first + ' 未发现 date 类型时间字段，请手动填写')
        } else if (this.form.time_field && !cands.includes(this.form.time_field)) {
          this.$message.warning('当前时间字段 ' + this.form.time_field + ' 不在候选内，请重新选择')
        } else if (!this.form.time_field) {
          this.$message.success('已从索引 ' + first + ' 获取 ' + cands.length + ' 个候选时间字段，请选择其中一个')
        } else {
          this.$message.success('候选时间字段已更新（' + cands.length + ' 个）')
        }
      } catch (e) { /* */ } finally { this.fetchingTF = false }
    },
    async submit() {
      if (!this.canSubmit) return
      const name = this.form.name.trim()
      const pattern = this.normalizePattern(this.form.index_pattern)
      const timeField = this.form.time_field.trim()
      if (!pattern) { this.$message.warning('索引匹配不能为空'); return }
      const body = {}
      if (!this.isEdit) {
        body.name = name
        body.index_pattern = pattern
        body.time_field = timeField
      } else {
        // 编辑只提交真正变更的字段（后端对缺省字段沿用当前值）
        if (name !== this.origin.name) body.name = name
        if (pattern !== this.origin.index_pattern) body.index_pattern = pattern
        if (timeField !== this.origin.time_field) body.time_field = timeField
        if (!Object.keys(body).length) { this.$message.info('未检测到修改'); return }
      }
      this.saving = true
      try {
        if (this.isEdit) {
          const r = await api.put('/es/' + this.conn.id + '/views/' + this.editId, body)
          if (r.code === 0) {
            this.drawer = false
            const resynced = ('index_pattern' in body) || ('time_field' in body)
            this.$message.success(resynced ? '已保存，字段已重新同步' : '已保存')
            await this.loadViews()
          }
        } else {
          const r = await api.post('/es/' + this.conn.id + '/views', body)
          if (r.code === 0) {
            this.drawer = false
            this.$message.success('视图已创建')
            await this.loadViews()
            const v = this.views.find(x => x.id === r.data.id)
            if (v) this.enterView(v)
          }
        }
      } catch (e) { /* */ } finally { this.saving = false }
    },
    enterView(row) { this.activeView = row },
    async refresh(row) {
      row._refreshing = true
      try {
        const r = await api.post('/es/' + this.conn.id + '/views/' + row.id + '/refresh')
        if (r.code === 0) { this.$message.success('字段已刷新'); this.loadViews() }
      } catch (e) { /* */ } finally { row._refreshing = false }
    },
    async del(row) {
      try { await this.$confirm('确认删除视图「' + row.name + '」？不影响 ES 中的任何数据。', '提示', { type: 'warning' }) } catch (e) { return }
      try { const r = await api.delete('/es/' + this.conn.id + '/views/' + row.id); if (r.code === 0) { this.$message.success('已删除'); this.loadViews() } } catch (e) { /* */ }
    }
  }
}
