// MySQL 工作台壳：顶栏 + 左侧库表树 + SQL 编辑器 + 结果 / 表详情 / AI 三块主面板。
window.MySQLWorkbench = {
  props: {
    conn: { type: Object, required: true }
  },
  emits: ['exit', 'open-ai-config', 'open-logs'],
  components: {
    'mysql-tree': window.MySQLTree,
    'mysql-grid': window.MySQLGrid,
    'mysql-table-detail': window.MySQLTableDetail,
    'mysql-ai': window.MySQLAI,
    'mysql-export': window.MySQLExport,
    'mysql-import': window.MySQLImport
  },
  template: `
<div class="page-card reg-workspace mysql-workspace">
  <div class="card-header reg-whd">
    <el-button text @click="$emit('exit')" style="margin-right:2px"><el-icon><Back /></el-icon></el-button>
    <div class="reg-whd-title">
      <div class="reg-whd-name">
        <span class="title">{{ conn.name }}</span>
        <span class="action-badge host">MySQL</span>
        <span v-if="conn.ssh_host_name" class="action-badge info" :data-infra-tip="'经跳板机 ' + conn.ssh_host_name + ' 转发'">隧道</span>
      </div>
      <div class="mono reg-whd-url">{{ conn.username }}@{{ conn.host }}:{{ conn.port }}<span v-if="conn.default_schema">/{{ conn.default_schema }}</span></div>
    </div>
    <div class="header-extra">
      <el-button text @click="reloadTree"><el-icon style="margin-right:4px"><Refresh /></el-icon>刷新库表</el-button>
    </div>
  </div>

  <div class="mysql-body">
    <mysql-tree ref="tree" :conn="conn" :active-db="schema" :active-table="currentTable"
      @pick-table="onPickTable" @pick-db="onPickDb" />

    <section class="mysql-main">
      <div class="mysql-editor-bar">
        <span class="mysql-cur-db">当前库 <b>{{ schema || '—' }}</b></span>
        <span class="mysql-mode-group">
          <span class="mysql-mode-label">模式</span>
          <el-switch class="mysql-mode-switch" v-model="writeMode" :loading="switchingMode" :disabled="switchingMode"
            inline-prompt active-text="写" inactive-text="读" />
          <span class="mysql-mode-hint" :class="writeMode ? 'is-write' : 'is-read'">{{ modeHint }}</span>
        </span>
        <span class="mysql-spacer"></span>
        <!-- 选中执行：有选中段时按钮文案与旁边提示一起变，避免「以为跑了整段」。
             提示只留「已选 N 行」——「只执行选中」由按钮文案说，两处都写会把工具栏撑长 -->
        <span v-if="hasSelection" class="mysql-sel-tip"
          :data-infra-tip="'编辑器里选中了 ' + selLines + ' 行，本次只执行这一段'">已选 {{ selLines }} 行</span>
        <el-button text :disabled="running" @click="openImport"><el-icon style="margin-right:4px"><Upload /></el-icon>导入</el-button>
        <el-button text :disabled="running || !sql.trim()" @click="openExport"><el-icon style="margin-right:4px"><Download /></el-icon>导出</el-button>
        <!-- 执行中才出现：不设客户端超时，跑多久由 MySQL 决定，等不下去就点「取消执行」 -->
        <span v-if="running" class="mysql-run-tip" data-infra-tip="执行没有超时限制，可以随时取消">执行中 {{ runElapsed }}s</span>
        <el-button v-if="running" text type="danger" :loading="canceling" @click="cancelSql()">取消执行</el-button>
        <!-- mousedown.prevent：点执行时别把焦点从编辑器抢走，否则选区高亮消失，看起来像「选中丢了」 -->
        <el-button type="primary" :loading="running" @mousedown.prevent @click="runSql(false)"
          data-infra-tip="执行不设超时，跑多久由 MySQL 决定；中途可点「取消执行」">{{ runLabel }}<span class="mysql-kbd">Ctrl+Enter</span></el-button>
      </div>
      <textarea ref="editor" class="mysql-editor" v-model="sql" spellcheck="false"
        :style="editorStyle"
        @keydown.ctrl.enter.prevent="runSql(false)"
        @select="syncSelection"
        placeholder="输入 SQL，Ctrl + Enter 执行；选中一段则只执行选中那段；点左侧表名看表详情"></textarea>
      <!-- 高度拖拽条：原生右下角手柄换到输入框底边这一条（hover/拖动变蓝），
           上下拖动改编辑器高度，两端各留 10%（见 editorLimits） -->
      <div class="mysql-splitter" :class="{ 'is-dragging': resizing }"
        data-infra-tip="拖动调整编辑器高度（结果区与编辑器各至少留 10%）"
        @mousedown="startResize"></div>

      <div class="mysql-tabs">
        <button type="button" class="mysql-tab" :class="{active: tab==='data'}" @click="tab='data'">结果</button>
        <button type="button" class="mysql-tab" :class="{active: tab==='table'}" @click="tab='table'">表详情</button>
        <button type="button" class="mysql-tab" :class="{active: tab==='ai'}" @click="tab='ai'">AI 生成</button>
        <span class="mysql-tab-name mono" v-if="tab==='data' && currentTable">{{ schema }}.{{ currentTable }}</span>
      </div>

      <div class="mysql-pane" v-show="tab==='data'">
        <mysql-grid :result="result" :error="error" :conn-id="conn.id" :schema="schema" :analyze-sql="lastRunSql" />
      </div>

      <div class="mysql-pane" v-show="tab==='table'">
        <mysql-table-detail :conn="conn" :schema="schema" :table="currentTable"
          @query-data="queryCurrentTable" @dump="openTableDump" />
      </div>

      <div class="mysql-pane" v-show="tab==='ai'">
        <mysql-ai :conn="conn" :schema="schema" :mode="mode" :active="tab==='ai'"
          @use-sql="onUseSQL" @pick-db="onPickDb"
          @open-config="$emit('open-ai-config')" @open-logs="$emit('open-logs')" />
      </div>
    </section>
  </div>

  <!-- 导出 / 导入：都以编辑器里的 SQL 与当前库为上下文，故由工作台持有；
       exportTable 非空 = 整表转储模式（表详情的「转储」入口） -->
  <!-- 导出：传入的 SQL 与「执行」同口径（有选中就是选中那段），对话框里有预览 -->
  <mysql-export v-if="exportOpen" :conn-id="conn.id" :sql="exportSQL" :schema="schema" :table="exportTable"
    @close="exportOpen=false" />
  <mysql-import v-if="importOpen" :conn-id="conn.id" :schema="schema"
    @close="importOpen=false" />
</div>`,
  data() {
    return {
      sql: '',
      schema: this.conn.default_schema || '',
      currentTable: '',
      tab: 'data',
      result: null,
      error: '',
      // 产生当前结果的 SQL：AI 分析（仅 EXPLAIN 类结果）以它为准，而不是编辑器现内容
      lastRunSql: '',
      // 上一次 AI 追加进编辑器的那一段：AI 面板「追加生成」要按它做原位替换（见 onUseSQL）
      lastAiSQL: '',
      running: false,
      // 本次执行已耗时（秒）：执行没有超时，长 DDL 要靠这个让人看出「还在跑」而不是卡死
      runElapsed: 0,
      runTimer: null,
      // 正在发取消请求（防重复点；中断是毫秒级，只是兜个竞态）
      canceling: false,
      // 运行模式：连接之后自行管控，初值取连接配置里的默认模式，随后以服务端状态为准
      mode: this.conn.read_only ? 'read' : 'write',
      switchingMode: false,
      exportOpen: false,
      // 非空 = 整表转储模式（来自表详情的「转储」按钮）；查询导出时保持为空
      exportTable: '',
      // 查询导出实际发给后端的 SQL：与「执行」同口径（有选中就是选中那段）
      exportSQL: '',
      importOpen: false,
      // 编辑器选区（选中执行）：只用来驱动按钮文案与「已选 N 行」提示；
      // 真正取待执行文本时直接读 textarea 现状（见 pickRunText），不依赖这里是否及时同步
      selStart: 0,
      selEnd: 0,
      // document 级 selectionchange 回调（非响应式，mounted 装 / beforeUnmount 卸）
      onSelChange: null,
      // 编辑器高度（px）：0 = 还没拖过，沿用 CSS 默认；拖动条改这个值并记到 localStorage
      editorHeight: 0,
      // 拖动中：只用于条的按下态样式与 mouseup 收尾
      resizing: false,
      resizeStartY: 0,
      resizeStartH: 0
    }
  },
  computed: {
    // 开关语义：关 = 绿（只读），开 = 黄（可写）
    writeMode: {
      get() { return this.mode === 'write' },
      set(target) { this.switchMode(target ? 'write' : 'read') }
    },
    modeHint() {
      return this.writeMode ? '可写 · 写语句执行前仍需确认' : '只读 · 写语句需逐条确认放行'
    },
    // 有效选中段：纯空白按「没选」处理（拖到尾部的空行不该把执行范围变成空白）
    selText() {
      const s = this.selStart
      const e = this.selEnd
      if (!(e > s) || s >= this.sql.length) return ''
      const seg = this.sql.slice(s, e)
      return seg.trim() ? seg : ''
    },
    hasSelection() { return !!this.selText },
    selLines() { return this.hasSelection ? this.selText.split('\n').length : 0 },
    // 执行按钮文案（必须是 computed：模板裸引用的成员落在 methods 里会渲染成函数对象）
    runLabel() { return this.hasSelection ? '执行选中' : '执行' },
    // 拖过之后才写死高度，没拖过就沿用 CSS 默认（窗口变大时能跟着长）
    editorStyle() { return this.editorHeight ? { height: this.editorHeight + 'px' } : null }
  },
  mounted() {
    this.loadMode()
    this.restoreEditorHeight()
    // 窗口尺寸变了，旧的像素高度可能越界（顶掉结果区），夹回范围
    window.addEventListener('resize', this.onWindowResize)
    // textarea 的选区变化没有单一可靠事件：拖选只有 mouseup、键盘只有 keyup、
    // 双击选词 / 右键全选只发 select。统一在 document 上兜，且只在焦点还在编辑器时记账
    // （点了别处不该让「已选 N 行」继续挂着）。
    this.onSelChange = () => {
      const el = this.$refs.editor
      if (el && document.activeElement === el) this.syncSelection()
    }
    document.addEventListener('selectionchange', this.onSelChange)
  },
  beforeUnmount() {
    if (this.onSelChange) document.removeEventListener('selectionchange', this.onSelChange)
    this.onSelChange = null
    this.stopRunTimer()
    window.removeEventListener('resize', this.onWindowResize)
    // 拖到一半切走连接：把全局光标锁与监听一起收掉，别让整页卡在 row-resize
    this.endResize()
  },
  methods: {
    // 同步编辑器选区到 data（只驱动 UI：按钮文案、已选行数提示）
    syncSelection() {
      const el = this.$refs.editor
      if (!el) return
      const s = el.selectionStart || 0
      const e = el.selectionEnd || 0
      if (s !== this.selStart || e !== this.selEnd) { this.selStart = s; this.selEnd = e }
    },
    // 待执行 / 待导出的 SQL：选中段优先，没选（或只选了空白）才用全文。
    // 直接读 textarea 现状而不是 data 里的选区：拖选完立刻 Ctrl+Enter / 点执行时，
    // selectionchange 未必已经把选区同步进 data，按 data 判断会静默退回执行全文。
    pickRunText() {
      const el = this.$refs.editor
      // el.value !== this.sql 说明 v-model 还没把新内容刷进 DOM（例如「查询数据」刚改写
      // 完 sql 就地执行），此时 DOM 里的选区属于旧文本，切片会取到风马牛不相及的一段。
      if (el && el.value === this.sql) {
        const s = el.selectionStart || 0
        const e = el.selectionEnd || 0
        if (e > s) {
          const seg = String(el.value || '').slice(s, e)
          if (seg.trim()) return seg
        }
      }
      return this.sql
    },
    // 编辑器内容被整体改写（取数 / AI 追加替换）后选区索引会失效，清掉免得提示与实际不符
    resetSelection() {
      this.selStart = 0
      this.selEnd = 0
    },
    // ---- 编辑器高度拖拽（横条在输入框底边，两端各留容器高度的 10%）----
    // 上下限：往下拖最多把结果区压到 10%，往上拖最多把编辑器压到 10%。
    // 固定件（工具栏 / 拖条 / 页签）要先扣掉，否则那 10% 会被它们吃掉。
    editorLimits() {
      const q = (sel) => this.$el.querySelector(sel)
      const main = q('.mysql-main')
      const total = (main && main.clientHeight) || 0
      if (!total) return { min: 72, max: 420 }
      const bar = q('.mysql-editor-bar')
      const split = q('.mysql-splitter')
      const tabs = q('.mysql-main > .mysql-tabs')
      const fixed = (bar ? bar.offsetHeight + 8 : 36)
        + (split ? split.offsetHeight : 10)
        + (tabs ? tabs.offsetHeight + 8 : 42)
      // 10% 是用户口径；48px 只是极端矮窗口时的兜底（约 1.5 行，再小就没法编辑了）
      const min = Math.max(48, Math.round(total * 0.10))
      // 编辑器上限 = 容器 90% 再扣掉固定件，剩下的正好够结果区占 10%
      const max = Math.max(min, Math.round(total * 0.90) - fixed)
      return { min: min, max: max }
    },
    clampEditorHeight(h) {
      const lim = this.editorLimits()
      return Math.min(lim.max, Math.max(lim.min, Math.round(h)))
    },
    // 上次拖出来的高度：再进来就复原，不用每次都重拖
    restoreEditorHeight() {
      let saved = 0
      try { saved = Number(localStorage.getItem('mysql-editor-h') || 0) } catch (e) { saved = 0 }
      if (saved > 0) this.editorHeight = this.clampEditorHeight(saved)
    },
    onWindowResize() {
      if (this.editorHeight) this.editorHeight = this.clampEditorHeight(this.editorHeight)
    },
    // 按住底边横条拖：按鼠标位移改高度（不按位移算会出现「拖了没动」的手感）
    startResize(e) {
      if (e.button !== 0) return
      const ed = this.$refs.editor
      if (!ed) return
      this.resizing = true
      this.resizeStartY = e.clientY
      this.resizeStartH = ed.offsetHeight
      // 拖动期间整页锁光标并禁选中：否则划过结果表格会选中文字、光标移到条外又变回箭头
      document.body.classList.add('mysql-resizing')
      document.addEventListener('mousemove', this.onResizeMove)
      document.addEventListener('mouseup', this.endResize)
      e.preventDefault()
    },
    onResizeMove(e) {
      if (!this.resizing) return
      const next = this.clampEditorHeight(this.resizeStartH + (e.clientY - this.resizeStartY))
      if (next !== this.editorHeight) this.editorHeight = next
    },
    endResize() {
      if (!this.resizing) return
      this.resizing = false
      document.body.classList.remove('mysql-resizing')
      document.removeEventListener('mousemove', this.onResizeMove)
      document.removeEventListener('mouseup', this.endResize)
      // 记住这次的高度；隐身模式写不进去也不影响使用
      try { localStorage.setItem('mysql-editor-h', String(this.editorHeight)) } catch (e) { /* 忽略 */ }
    },
    // 取服务端记录的模式：刷新页面后仍是切换过的那个，而不是回落到默认值
    async loadMode() {
      try {
        const r = await api.get('/mysql/' + this.conn.id + '/mode')
        if (r.code === 0 && r.data) this.mode = r.data.mode || this.mode
      } catch (e) { /* 拦截器已提示 */ }
    },
    async switchMode(mode) {
      if (mode === this.mode) return
      const prev = this.mode
      this.mode = mode // 先动 UI，接口失败再回滚
      this.switchingMode = true
      try {
        const r = await api.put('/mysql/' + this.conn.id + '/mode', { mode: mode })
        if (!r || r.code !== 0) throw new Error((r && r.message) || '')
        ElMessage.success(mode === 'write' ? '已切换为可写模式' : '已切换为只读模式')
      } catch (e) {
        this.mode = prev
        ElMessage.error('切换模式失败')
      } finally { this.switchingMode = false }
    },
    reloadTree() {
      if (this.$refs.tree) this.$refs.tree.loadDbs()
    },
    // 查询导出：与「执行」同口径 —— 选中一段就只导出这一段；对话框里有 SQL 预览可核对
    openExport() {
      const text = this.pickRunText()
      if (!text.trim()) { ElMessage.warning('请先输入要导出的查询语句'); return }
      this.exportSQL = text
      this.exportTable = ''
      this.exportOpen = true
    },
    // 表详情的「转储」：整表全量导出为 SQL / Excel / CSV，不依赖编辑器里的 SQL
    openTableDump() {
      if (!this.currentTable) return
      this.exportTable = this.currentTable
      this.exportOpen = true
    },
    // 导入会批量改数据，先在这儿拦一道：让使用者切模式比让他填完表单再被拒要有用
    openImport() {
      if (this.mode !== 'write') {
        ElMessage.warning('导入会批量修改数据，请先切换到可写模式')
        return
      }
      this.importOpen = true
    },
    onPickDb(db) {
      this.schema = db
    },
    // 点表：切库 + 打开「表详情」，详情默认落在「预览数据」（SELECT * LIMIT 200）；
    // 要自己写条件取数，点详情右上的「查询数据」把语句放进编辑器
    onPickTable({ db, table }) {
      this.schema = db
      this.currentTable = table.name
      this.tab = 'table'
    },
    // 表详情里的「查询数据」：按选中表生成一条取数语句并立即执行
    queryCurrentTable() {
      if (!this.currentTable) return
      this.sql = 'SELECT * FROM ' + ident(this.schema) + '.' + ident(this.currentTable) + ' LIMIT 200'
      this.resetSelection()
      this.tab = 'data'
      this.runSql(false)
    },
    // AI 生成的 SQL 追加进编辑器（编辑器在三个页签下都可见），不自动执行。
    // opts.auto = 生成后自动追加：留在 AI 页签看用量与涉及表，不切结果页。
    // 首次生成追加而不覆盖：连续生成就是在拼一段可整段执行的脚本（每条语句自带分号，后端保证）。
    // opts.replaceAi（AI 面板的「追加生成」）= 用新版本替换上一次 AI 追加的那一段：
    // 追加的语义是「改进上一版」，堆着两版反而要人肉删；仅在编辑器末尾仍是上次那段时替换，
    // 用户手改过就退回追加，绝不覆盖手写内容。
    onUseSQL(text, opts) {
      const add = String(text || '').trim()
      if (!add) return
      const cur = this.sql.replace(/\s+$/, '')
      if (opts && opts.replaceAi && this.lastAiSQL && cur.endsWith(this.lastAiSQL)) {
        const head = cur.slice(0, cur.length - this.lastAiSQL.length).replace(/\s+$/, '')
        this.sql = head ? head + '\n\n' + add : add
        this.lastAiSQL = add
        // 编辑器被整体重写，浏览器会把光标与选区塌到末尾，旧的选区索引已失效
        this.resetSelection()
        ElMessage.success('已用新版本替换上一次 AI 生成的语句')
        return
      }
      this.sql = cur ? cur + '\n\n' + add : add
      this.lastAiSQL = add
      this.resetSelection()
      if (!(opts && opts.auto)) this.tab = 'data'
      ElMessage.success((cur ? '已追加到' : '已填入') + '编辑器，确认后点「执行」')
    },
    // 执行：编辑器里有选中段就只执行这一段，否则执行全文。
    // overrideText 是「第一次点执行时定下的那段」，确认弹窗放行后必须原样重发 ——
    // 否则用户在弹窗期间改了选区或编辑器，跑的就是他没确认过的那一段。
    async runSql(confirmed, overrideText) {
      const text = String(overrideText != null ? overrideText : this.pickRunText()).trim()
      if (!text || this.running) return
      // 点执行即先切到结果页签并清掉上一次的展示：执行中 / 被确认框拦下 / 失败都不该残留旧记录
      this.tab = 'data'
      this.result = null
      this.lastRunSql = ''
      this.error = ''
      this.running = true
      this.startRunTimer()
      let r
      try {
        // timeout 覆盖全局 15s：执行没有客户端超时（跑多久由 MySQL 侧决定），
        // 前端保持挂起不断线，执行中随时可以点「取消执行」让服务端 KILL QUERY
        r = await api.post('/mysql/' + this.conn.id + '/query', {
          sql: text,
          schema: this.schema,
          limit: 1000,
          confirmed: !!confirmed
        }, { timeout: 0 })
      } catch (e) { this.finishRun(); return }

      if (!r || r.code !== 0) {
        const msg = r?.message || '执行失败'
        this.result = null
        this.finishRun()
        // 「取消」不是故障：后端中断成功也回这条文案，轻提示即可、不落红色错误框
        if (msg.indexOf('已取消') >= 0) { this.error = ''; ElMessage.info(msg); return }
        this.error = msg
        ElMessage.error(msg)
        return
      }
      // 门禁：服务端判出这条不能直接执行（判断 1 会话模式 × 判断 2 语句类型），
      // 先回 need_confirm，用户确认后带 confirmed 重发；只读模式下的确认仅放行本次。
      if (r.data && r.data.need_confirm) {
        this.finishRun()
        if (await this.confirmGate(r.data)) this.runSql(true, text)
        return
      }

      this.result = r.data
      this.lastRunSql = text
      this.error = ''
      this.finishRun()
      if (this.result && this.result.sql_type === 'DDL') this.reloadTree() // 结构可能已变，刷新库表树
    },
    // 执行计时：没有客户端超时，界面上就得能看出「还在跑、跑了多久」
    startRunTimer() {
      this.stopRunTimer()
      this.runElapsed = 0
      this.runTimer = setInterval(() => { this.runElapsed += 1 }, 1000)
    },
    stopRunTimer() {
      if (this.runTimer) { clearInterval(this.runTimer); this.runTimer = null }
    },
    // 收尾统一走这里：running 复位与计时器一起收，避免漏掉某条 return 让秒数继续跳
    finishRun() {
      this.running = false
      this.stopRunTimer()
    },
    // 取消慢 SQL：服务端先在 MySQL 侧 KILL QUERY 中断语句，挂起的 /query 会立刻
    // 以「已取消执行」返回，由上面 runSql 的取消分支收尾（轻提示、复位 running）
    async cancelSql() {
      if (!this.running || this.canceling) return
      this.canceling = true
      try {
        const r = await api.post('/mysql/' + this.conn.id + '/query/cancel')
        // 极端竞态才会命中：点取消的瞬间查询刚好跑完，没有可中断的目标
        if (r && r.code === 0 && r.data && !r.data.canceled) ElMessage.warning('当前没有正在执行的查询')
      } catch (e) { /* 拦截器已提示 */ } finally { this.canceling = false }
    },
    // confirmGate 确认弹窗：优先用服务端下发的 impact 做「动作 + 数据量」分析，
    // 分析不可用（旧服务端 / 未启用）时退回简版文案。
    async confirmGate(d) {
      const view = window.MySQLImpact ? window.MySQLImpact.build(d) : null
      if (view) {
        try {
          await this.$confirm(view.html, view.title, {
            type: view.type,
            dangerouslyUseHTMLString: true,
            customClass: 'mysql-imp-box',
            confirmButtonText: '执行',
            cancelButtonText: '取消'
          })
          return true
        } catch (e) { return false }
      }
      return this.confirmGateSimple(d)
    },
    // 简版确认：只有「属于哪一类语句」与模式提示，无影响分析
    async confirmGateSimple(d) {
      const label = d.sql_type + (d.statement_count > 1 ? ' · 共 ' + d.statement_count + ' 条语句' : '')
      const levels = {
        readonly: {
          title: '只读模式 · 本次放行',
          type: 'error',
          tip: '当前连接处于<b>只读模式</b>，而这段 SQL 属于 <b>' + label + '</b>。'
            + '本次确认只放行这一条，模式保持不变；需要连续写入请切换到可写模式。'
        },
        ddl: {
          title: '结构变更确认',
          type: 'error',
          tip: '这段 SQL 属于 <b>' + label + '</b>，会修改表结构，<b>执行后不可回滚</b>。'
        },
        write: {
          title: '数据变更确认',
          type: 'warning',
          tip: '这段 SQL 属于 <b>' + label + '</b>，会修改数据。'
        }
      }
      const cfg = levels[d.confirm_level] || levels.write
      let tip = cfg.tip
      if (d.statement_count > 1 && d.statements && d.statements.length) {
        tip += '<div class="mysql-confirm-list">'
          + d.statements.map((s, i) => (i + 1) + '. ' + s.kind + ' · ' + s.type).join('<br>')
          + '</div>'
      }
      try {
        await this.$confirm(tip, cfg.title, {
          type: cfg.type,
          dangerouslyUseHTMLString: true,
          confirmButtonText: '执行',
          cancelButtonText: '取消'
        })
        return true
      } catch (e) { return false }
    }
  }
}

// ident 转义 MySQL 标识符（反引号内翻倍），避免库表名含特殊字符时拼出的 SQL 出错。
function ident(s) {
  return '`' + String(s).replace(/`/g, '``') + '`'
}
