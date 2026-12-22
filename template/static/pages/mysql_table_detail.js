// MySQL 工作台 · 表详情：概览统计 + 预览数据 / 字段 / 索引 / DDL 四个子页签。
// 点表默认落在「预览数据」——一条 SELECT * 的结果，按 LIMIT/OFFSET 翻页，先看清表里长什么样；
// 要自己改条件取数，点右上角「查询数据」把语句放进编辑器。
window.MySQLTableDetail = {
  props: {
    conn: { type: Object, required: true },
    schema: { type: String, default: '' },
    table: { type: String, default: '' }
  },
  emits: ['query-data', 'dump'],
  // 预览页签直接复用工作台的结果网格（列类型、NULL 区分、CSV 导出、单元格双击复制都在里面），
  // 不另造一套表格 —— 同一个结果在「结果」和「预览数据」两处长得一样，人才不用重新认
  components: {
    'mysql-grid': window.MySQLGrid
  },
  template: `
<div class="mysql-detail">
  <template v-if="table">
    <div class="mysql-detail-head">
      <div class="mysql-detail-title">
        <span class="mysql-detail-name mono" :data-infra-value="schema + '.' + table">{{ schema }}.{{ table }}</span>
        <span class="action-badge host" v-if="status.engine">{{ status.engine }}</span>
        <span class="action-badge info" v-if="status.collation">{{ status.collation }}</span>
        <span v-if="status.rows">{{ fmtNum(status.rows) }} 行</span>
      </div>
      <div class="mysql-detail-actions">
        <el-button size="small" plain @click="$emit('dump')" data-infra-tip="整表全量导出为 SQL / Excel / CSV">
          <el-icon style="margin-right:4px"><Download /></el-icon>转储
        </el-button>
        <el-button size="small" type="primary" plain @click="$emit('query-data')">
          <el-icon style="margin-right:4px"><Search /></el-icon>查询数据
        </el-button>
      </div>
    </div>

    <div class="mysql-detail-stats">
      <span class="mysql-stat"><i>字段</i><b>{{ columns.length }}</b></span>
      <span class="mysql-stat"><i>行数</i><b>{{ fmtNum(status.rows) }}</b></span>
      <span class="mysql-stat"><i>数据长度</i><b>{{ fmtBytes(status.data_length) }}</b></span>
      <span class="mysql-stat"><i>索引长度</i><b>{{ fmtBytes(status.index_length) }}</b></span>
      <span class="mysql-stat"><i>创建时间</i><b class="mono">{{ status.created_at || '-' }}</b></span>
      <span class="mysql-stat"><i>更新时间</i><b class="mono">{{ status.updated_at || '-' }}</b></span>
      <span class="mysql-stat is-wide" v-if="status.comment"><i>注释</i><b>{{ status.comment }}</b></span>
    </div>

    <div class="mysql-tabs mysql-detail-tabs">
      <button type="button" class="mysql-tab" :class="{active: sub==='preview'}" @click="openSub('preview')">预览数据</button>
      <button type="button" class="mysql-tab" :class="{active: sub==='fields'}" @click="openSub('fields')">字段 {{ columns.length }}</button>
      <button type="button" class="mysql-tab" :class="{active: sub==='indexes'}" @click="openSub('indexes')">索引 {{ indexes.length }}</button>
      <button type="button" class="mysql-tab" :class="{active: sub==='ddl'}" @click="openSub('ddl')">DDL</button>
      <span class="mysql-spacer"></span>
      <el-button text size="small" :loading="loading || previewLoading" @click="refresh"><el-icon style="margin-right:4px"><Refresh /></el-icon>刷新</el-button>
    </div>

    <div class="mysql-detail-body" v-loading="loading">
      <div v-if="sub==='preview'" class="mysql-detail-preview" v-loading="previewLoading">
        <div class="mysql-preview-bar">
          <span class="mysql-preview-sql mono" :data-infra-value="previewSql">{{ previewBaseSql }}</span>
        </div>
        <!-- 结果 / 报错都交给结果网格：它自带行数、耗时、列类型、CSV 导出与失败信息框 -->
        <mysql-grid v-if="previewResult || previewError" :result="previewResult" :error="previewError"
          :conn-id="conn.id" :schema="schema" />
        <div v-else class="mysql-preview-blank"></div>

        <!-- 翻页条：OFFSET 分页不做 COUNT(*)（大表上 count 比翻页本身还贵），
             「还有没有下一页」由每页多取的那一行判断，见 loadPreview -->
        <div class="mysql-preview-pager" v-if="previewResult || previewError">
          <span class="mysql-preview-size">
            <span>每页</span>
            <el-select v-model="previewPageSize" size="small" class="mysql-preview-size-sel" @change="onPageSizeChange">
              <el-option v-for="n in previewPageSizes" :key="n" :label="n + ' 行'" :value="n" />
            </el-select>
          </span>
          <span class="mysql-preview-page-hint">{{ previewPageHint }}</span>
          <span class="mysql-spacer"></span>
          <span class="mysql-preview-jump">
            跳至
            <el-input v-model="previewJump" size="small" class="mysql-preview-jump-input" placeholder="页码"
              @keyup.enter="jumpPage" @blur="jumpPage" />
            页
          </span>
          <el-button text size="small" :disabled="previewLoading || previewPage <= 1"
            @click="gotoPage(previewPage - 1)">上一页</el-button>
          <el-button text size="small" :disabled="previewLoading || !previewHasNext"
            @click="gotoPage(previewPage + 1)">下一页</el-button>
        </div>
      </div>

      <el-table v-else-if="sub==='fields'" class="hosts-table" :data="columns" size="small" style="width:100%">
        <el-table-column label="字段名" min-width="170">
          <template #default="{row}">
            <span class="mono" style="font-weight:600">{{ row.name }}</span>
            <span v-if="row.key==='PRI'" class="mysql-key-tag" data-infra-tip="主键">PK</span>
          </template>
        </el-table-column>
        <el-table-column label="数据类型" min-width="150">
          <template #default="{row}"><span class="mono" style="font-size:12px">{{ row.type }}</span></template>
        </el-table-column>
        <el-table-column label="允许空值" width="86">
          <template #default="{row}">
            <span class="mysql-flag" :class="row.nullable ? 'is-yes' : 'is-no'">{{ row.nullable ? 'YES' : 'NO' }}</span>
          </template>
        </el-table-column>
        <el-table-column label="键" width="80">
          <template #default="{row}">
            <span v-if="row.key" class="action-badge" :class="row.key==='PRI' ? 'credential' : 'info'">{{ row.key }}</span>
            <span v-else class="mysql-dash">-</span>
          </template>
        </el-table-column>
        <el-table-column label="默认值" min-width="130">
          <template #default="{row}">
            <span v-if="row.default === null" class="mysql-dash">-</span>
            <span v-else class="mono" style="font-size:12px">{{ row.default === '' ? '(空串)' : row.default }}</span>
          </template>
        </el-table-column>
        <el-table-column label="额外" min-width="150">
          <template #default="{row}"><span class="mono" style="font-size:12px;color:#6B7280">{{ row.extra || '-' }}</span></template>
        </el-table-column>
        <el-table-column label="注释" min-width="160">
          <template #default="{row}"><span style="color:#6B7280">{{ row.comment || '-' }}</span></template>
        </el-table-column>
      </el-table>

      <el-table v-else-if="sub==='indexes'" class="hosts-table" :data="indexes" size="small" style="width:100%">
        <el-table-column label="索引名" min-width="200">
          <template #default="{row}"><span class="mono" style="font-weight:600">{{ row.name }}</span></template>
        </el-table-column>
        <el-table-column label="唯一" width="100">
          <template #default="{row}">
            <span class="action-badge" :class="row.unique ? 'credential' : 'other'">{{ row.unique ? 'UNIQUE' : '普通' }}</span>
          </template>
        </el-table-column>
        <el-table-column label="列" min-width="260">
          <template #default="{row}"><span class="mono" style="font-size:12px">{{ row.columns.join(' , ') }}</span></template>
        </el-table-column>
      </el-table>

      <div v-else class="mysql-ddl mysql-ddl-pane">
        <template v-if="ddl">
          <div class="mysql-ddl-bar">
            <span class="mysql-ddl-meta">{{ ddlLines }} 行 · {{ ddl.length }} 字符</span>
            <el-button text size="small" @click="copyDDL">
              <el-icon style="margin-right:4px"><CopyDocument /></el-icon>复制 DDL
            </el-button>
          </div>
          <pre class="mysql-sql" v-html="ddlHtml"></pre>
        </template>
        <empty-state v-else :text="ddlError || '未取到建表语句'" />
      </div>
    </div>
  </template>
  <empty-state v-else text="在左侧点选一张表，这里会显示表详情" />
</div>`,
  data() {
    return {
      loading: false,
      sub: 'preview', // 点表默认看数据：表里有什么，比字段清单更常用
      status: {}, columns: [], indexes: [], ddl: '', ddlError: '',
      // 预览数据（SELECT * + LIMIT/OFFSET 翻页，只读，免确认）
      previewPageSize: 200,
      previewPageSizes: [50, 100, 200, 500],
      previewPage: 1,
      previewHasNext: false, // 下一页是否还有（由「多取一行」判定，不查 count）
      previewJump: '',       // 跳页输入框
      previewResult: null,
      previewError: '',
      previewSql: '',        // 实际发出去的语句（含 LIMIT/OFFSET），悬停可看
      previewLoading: false,
      // 取数批次号：快速切表 / 连点刷新时，先发后到的旧结果必须丢掉，否则会挂在新表名下
      previewSeq: 0
    }
  },
  computed: {
    // 表身份（库 + 表）。合并成一个 watcher 而不是分别监听 schema / table：
    // 换库点表时两个 prop 同时变，分开监听会让 reload 跑两遍，预览白打一条 SELECT
    detailKey() {
      return String(this.schema || '') + '\u0000' + String(this.table || '')
    },
    // 展示用的语句：LIMIT/OFFSET 是翻页机制，不往人眼前摆（悬停能看到真实执行的语句），
    // 这里只给「查哪张表」这件事本身
    previewBaseSql() {
      if (!this.schema || !this.table) return ''
      return 'SELECT * FROM ' + this.escIdent(this.schema) + '.' + this.escIdent(this.table)
    },
    // 翻页条左侧的定位说明：第几页 + 本页覆盖的行区间 + 是否到底。
    // 取数中不报旧页的行区间（换页 / 改每页条数时它已经不作数了），只报正在取第几页
    previewPageHint() {
      if (this.previewLoading) return '第 ' + this.previewPage + ' 页 · 加载中…'
      const rows = (this.previewResult && this.previewResult.row_count) || 0
      if (!rows) return '第 ' + this.previewPage + ' 页 · 本页无数据'
      const from = (this.previewPage - 1) * this.previewPageSize + 1
      return '第 ' + this.previewPage + ' 页 · 第 ' + from + '–' + (from + rows - 1) + ' 行'
        + (this.previewHasNext ? '' : ' · 已到末页')
    },
    // ddlLines 给个体量感：几百行的建表语句和几行的，复制前的心理预期不一样
    ddlLines() {
      const s = String(this.ddl || '')
      return s ? s.split('\n').length : 0
    },
    // ddlHtml 语法高亮后的 DDL。highlightSQL 内部逐段转义，v-html 是安全的；
    // 复制仍然用 this.ddl 原文，不受标签影响。
    ddlHtml() {
      return window.highlightSQL ? window.highlightSQL(this.ddl) : String(this.ddl || '')
    }
  },
  watch: {
    detailKey() { this.reload() }
  },
  methods: {
    // 切表时先把上一个表的内容清干净，避免旧内容闪现在新表名下
    reload() {
      this.status = {}
      this.columns = []
      this.indexes = []
      this.ddl = ''
      this.ddlError = ''
      // 旧表的预览结果同样作废：批次号 +1 后，还在路上的响应回来也会被丢弃；
      // 页码与每页条数分开处理 —— 页数回第 1 页，每页条数是人的习惯，换表不重置
      this.previewSeq++
      this.previewLoading = false
      this.previewResult = null
      this.previewError = ''
      this.previewPage = 1
      this.previewJump = ''
      this.previewHasNext = false
      this.sub = 'preview'
      this.load()
      this.loadPreview()
    },
    // 子页签切换：每次回到「预览数据」都重新取一次 —— 刚在结果页跑过 UPDATE 再切回来，
    // 留着上一次的快照会让人误以为数据没改（切表时 reload 已经取过，这里不会重复）
    openSub(name) {
      this.sub = name
      if (name === 'preview' && !this.previewLoading) this.loadPreview()
    },
    // 刷新按钮：结构信息每次都刷；预览只在当前就停在这一页时才重跑，停在字段页不必打库
    refresh() {
      this.load()
      if (this.sub === 'preview') this.loadPreview()
    },
    // 预览语句 = SELECT * + LIMIT/OFFSET。这一页的定位是「看表长什么样」，不做排序、不拼条件；
    // 要精细取数点右上角「查询数据」，把语句放进编辑器自己改。
    // 每页多取 1 行：多出来的那行只用来判断「还有没有下一页」，省掉一次 COUNT(*)——
    // 大表上 count 往往比翻一页还贵，而预览并不需要精确总数（统计条里的行数是估算值）。
    previewStatement() {
      const offset = (this.previewPage - 1) * this.previewPageSize
      return this.previewBaseSql + ' LIMIT ' + (this.previewPageSize + 1)
        + (offset > 0 ? ' OFFSET ' + offset : '')
    },
    // 标识符按 MySQL 规则转义（反引号内翻倍），库表名带特殊字符时拼出的语句才不坏
    escIdent(s) {
      return '`' + String(s).replace(/`/g, '``') + '`'
    },
    // 预览取数走工作台同一个 /query 通道：SELECT 属 DQL，只读门禁直接放行，不需要二次确认。
    // 代价是它也会进 SQL 使用记录 —— 预览确实在库里跑了一条 SELECT，记下来是对的。
    async loadPreview() {
      if (!this.table || !this.schema) return
      const seq = ++this.previewSeq
      const sql = this.previewStatement()
      this.previewSql = sql
      this.previewLoading = true
      this.previewError = ''
      try {
        // timeout 覆盖全局 15s：深翻页 / 大表上这一条也可能走很久，跑多久由 MySQL 决定
        const r = await api.post('/mysql/' + this.conn.id + '/query', {
          sql: sql, schema: this.schema, limit: this.previewPageSize + 1
        }, { timeout: 0 })
        if (seq !== this.previewSeq) return
        if (r && r.code === 0 && r.data) {
          // SELECT 理论上不会命中门禁；真命中说明判定口径变了，明确报出来而不是当成功展示
          if (r.data.need_confirm) {
            this.previewResult = null
            this.previewHasNext = false
            this.previewError = '该语句未通过只读门禁，请在编辑器中确认执行'
            return
          }
          const rows = Array.isArray(r.data.rows) ? r.data.rows : []
          // 多取的那一行只用于判断下一页，不展示：裁掉后行数要跟着改，
          // 否则网格标题会写「201 行」而表里只有 200 行
          this.previewHasNext = rows.length > this.previewPageSize
          this.previewResult = this.previewHasNext
            ? Object.assign({}, r.data, { rows: rows.slice(0, this.previewPageSize), row_count: this.previewPageSize, truncated: false })
            : r.data
          this.previewError = ''
        } else {
          this.previewResult = null
          this.previewHasNext = false
          this.previewError = (r && r.message) || '取数失败'
        }
      } catch (e) {
        if (seq !== this.previewSeq) return
        // 拦截器已统一弹过错误，这里只把原因落在面板里，不再二次提示
        this.previewResult = null
        this.previewHasNext = false
        this.previewError = (e && e.message) || '取数失败'
      } finally {
        if (seq === this.previewSeq) this.previewLoading = false
      }
    },
    // 翻到第 n 页；n 允许超出末页（跳页时不知道总页数），落空会显示「本页无数据」，可再翻回去
    gotoPage(n) {
      const page = Number(n)
      if (this.previewLoading || !Number.isInteger(page) || page < 1) return
      if (page === this.previewPage && this.previewResult) return
      this.previewPage = page
      this.loadPreview()
    },
    // 跳页输入框：回车或失焦生效。非法输入只提示不跳，避免停在「第 NaN 页」
    jumpPage() {
      const raw = String(this.previewJump == null ? '' : this.previewJump).trim()
      if (!raw) return
      const page = Number(raw)
      if (!Number.isInteger(page) || page < 1) {
        ElMessage.warning('页码要从 1 开始')
        return
      }
      this.previewJump = ''
      this.gotoPage(page)
    },
    // 改每页条数：行区间重新从第 1 页算起（停在原页码会跳到数据中间，人一下子找不到位置）。
    // 旧结果留着让网格原地刷新，整块清空再长回来会闪一下
    onPageSizeChange() {
      this.previewPage = 1
      this.previewHasNext = false
      this.loadPreview()
    },
    // copyDDL 一键复制建表语句（走公共 clipboard.js，WebView 下有 execCommand 兜底）
    copyDDL() {
      if (!this.ddl) { this.$message.warning('还没有取到建表语句'); return }
      // 公共复制没加载时明确报出来：静默失败会让人以为是「点了没反应」
      if (!window.copyText) { this.$message.error('复制组件未加载（clipboard.js），请重启应用'); return }
      window.copyText(this.ddl, '已复制建表语句')
    },
    async load() {
      if (!this.table || !this.schema) return
      this.loading = true
      try {
        const r = await api.get('/mysql/' + this.conn.id + '/table', {
          params: { schema: this.schema, table: this.table }
        })
        if (r.code === 0 && r.data) {
          this.status = r.data.status || {}
          this.columns = r.data.columns || []
          this.indexes = r.data.indexes || []
          this.ddl = r.data.ddl || ''
          this.ddlError = r.data.ddl_error || ''
        }
      } catch (e) { /* 拦截器已提示 */ } finally { this.loading = false }
    },
    fmtNum(n) {
      if (n === null || n === undefined) return '0'
      const v = Number(n)
      if (v >= 1000000) return (v / 1000000).toFixed(1) + 'M'
      if (v >= 1000) return v.toLocaleString('en-US')
      return String(v)
    },
    fmtBytes(n) {
      const v = Number(n || 0)
      if (v <= 0) return '-'
      if (v >= 1073741824) return (v / 1073741824).toFixed(2) + ' GB'
      if (v >= 1048576) return (v / 1048576).toFixed(2) + ' MB'
      if (v >= 1024) return (v / 1024).toFixed(1) + ' KB'
      return v + ' B'
    }
  }
}
