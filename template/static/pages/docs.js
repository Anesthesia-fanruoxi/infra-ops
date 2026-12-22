// 文档速览：docx / xlsx / pdf / md / txt 多标签打开，文本与表格可改，右侧可挂 AI 对话。
//
// 定位是「不用装 Office 也能看一眼 + 顺手改两笔」：
//   - 解析在 Go 侧完成（标准库），前端只负责渲染；
//   - 多标签：打开/拖入/新建都追加标签，标签常驻（切到别的菜单也不丢），关闭时确认；
//   - 文本类（md/txt/conf…）可编辑：编辑态左侧行号、轻量语法高亮叠层、不折行；
//     左下角给新建文档命名并选类型（带后缀时按后缀自动识别）；
//   - 「保存」写回原文件（GB18030 原样写回），「另存为」另选路径且默认落在桌面；
//   - 新建文档先落在「未命名-N」，首次保存时选路径；
//   - 草稿：只有改过的标签才把当前内容写到 data/knowledge/drafts/<id>.json，
//     刷新页面/重启应用后自动恢复；保存成功或关闭标签即删除（打开但没改不产生临时文件）。
window.DocsPage = {
  props: ['page', 'versionData'],
  components: { 'docs-chat-panel': window.DocsChatPanel },
  template: `
<div class="tool-page tool-page--docs">
  <section class="tool-intro">
    <div class="tool-intro-copy">
      <span class="tool-eyebrow">DOCUMENT VIEWER</span>
      <h1>文档速览</h1>
      <p>docx / xlsx / pdf / md / txt 直接打开 · 多标签并存 · 拖入文件即开 · 改过才留草稿</p>
    </div>
    <div class="tool-intro-stats">
      <div class="tool-mini-stat"><span>已打开</span><strong>{{ tabs.length }}</strong></div>
      <div class="tool-mini-stat"><span>格式</span><strong class="doc-stat-kind">{{ kindLabel }}</strong></div>
    </div>
  </section>

  <div class="page-card tool-panel doc-panel">
    <div class="card-header">
      <div class="tool-list-title">
        <span class="title">{{ doc ? doc.name : '打开文档' }}</span>
        <span class="tool-list-sub">就地解析，不上传；编辑不自动改原文件，点「保存」才落盘</span>
      </div>
      <div class="header-extra">
        <el-tag v-if="doc" size="small" type="info">{{ kindLabel }}</el-tag>
        <el-button v-if="editable" size="small" :type="editing ? 'warning' : 'default'"
          @click="toggleEdit">{{ editing ? '结束编辑' : '编辑' }}</el-button>
        <el-button v-if="editable" size="small" type="primary" :disabled="!dirty" @click="save">保存</el-button>
        <el-button v-if="editable" size="small" :disabled="!dirty" @click="saveAs">另存为…</el-button>
        <el-button v-if="isText && snapCount" size="small" @click="openSnapshots">
          版本 {{ snapCount }}
        </el-button>
        <el-button v-if="isText" size="small" @click="chatOpen = !chatOpen">
          {{ chatOpen ? '收起对话' : 'AI 对话' }}
        </el-button>
        <el-button v-else-if="doc && doc.kind !== 'pdf'" size="small" @click="openAI">AI 阅读分析</el-button>
        <el-button size="small" type="primary" @click="pickFile">打开文档</el-button>
      </div>
    </div>

    <!-- 文档标签条：打开/新建都追加标签，脏标签带圆点 -->
    <div class="doc-tabs" v-if="tabs.length">
      <div v-for="t in tabs" :key="t.id" class="doc-tab"
        :class="{ active: t.id === activeId, dirty: t.dirty }" :data-infra-tip="t.path || t.doc.name"
        @click="switchTab(t.id)">
        <span class="doc-tab-name">{{ t.doc.name }}</span>
        <span v-if="t.dirty" class="doc-tab-dot" data-infra-tip="有未保存的改动"></span>
        <el-icon class="doc-tab-close" data-infra-tip="关闭文档" @click.stop="closeTab(t)"><Close /></el-icon>
      </div>
      <button class="doc-tab-add" data-infra-tip="新建文档（Ctrl+N）" @click="newDoc">+</button>
    </div>

    <div id="docs-drop" data-file-drop-target class="doc-body" :class="{ 'has-chat': chatOpen && isText }">
      <div class="doc-main">
        <!-- 选中左侧正文后浮在选区左侧：把「文件 + 行号 + 选中内容」引用进 AI 对话 -->
        <button v-if="selectionQuote && isText && quoteBtnPos" class="doc-quote-btn"
          :style="{ left: quoteBtnPos.x + 'px', top: quoteBtnPos.y + 'px' }"
          :data-infra-tip="'引用 ' + selectionQuote.label.slice(1) + ' 到 AI 对话'"
          @mousedown.prevent @click="quoteSelection">引用</button>
        <div v-if="!doc" class="doc-empty">
          <div class="doc-empty-mark">DOC</div>
          <p>把文件拖到这里打开，或点右上角「打开文档」</p>
          <p class="faint">docx / xlsx / pdf / md / txt / log / csv / yaml / conf 等（上限 32MB，文本类 2MB）</p>
          <div class="doc-empty-actions">
            <el-button size="small" type="primary" @click="pickFile">打开文档</el-button>
            <el-button size="small" @click="newDoc">新建文档</el-button>
          </div>
        </div>

        <!-- docx：后端已转义成安全 HTML，这里直接 v-html -->
        <div v-else-if="doc.kind === 'docx'" class="doc-docx md-body" v-html="doc.html"></div>

        <!-- 文本类：编辑态是「行号 + 高亮叠层 + 文本域」，只读态 md 走共享渲染、其它按类型高亮 -->
        <template v-else-if="doc.kind === 'text'">
          <div v-if="editing" class="doc-editor">
            <pre ref="gutter" class="doc-gutter">{{ lineNumbers }}</pre>
            <div class="doc-code-wrap">
              <pre v-if="useOverlay" ref="hl" class="doc-hl" aria-hidden="true"
                v-html="editHighlighted"></pre>
              <textarea ref="editor" v-model="doc.text" class="doc-edit" :class="{ 'is-overlay': useOverlay }"
                spellcheck="false" wrap="off" @input="onTextInput" @scroll="syncScroll"
                @select="onSelectionChange" @mouseup="onSelectionChange" @keyup="onSelectionChange"></textarea>
            </div>
          </div>
          <div v-else-if="doc.format === 'markdown'" class="doc-md md-body" v-html="mdHtml"></div>
          <pre v-else ref="previewPre" class="doc-text doc-preview-hl" v-html="previewHighlighted"
            @mouseup="onSelectionChange" @scroll="onSelectionChange"></pre>
        </template>

        <!-- pdf：直连原始字节流（支持 Range），交给 WebView2 内置 PDF 查看器 -->
        <iframe v-else-if="doc.kind === 'pdf'" class="doc-pdf" :src="pdfSrc"></iframe>

        <div v-else class="doc-xlsx">
          <div class="doc-sheets" v-if="doc.sheets && doc.sheets.length > 1">
            <span v-for="(s, i) in doc.sheets" :key="i" class="doc-sheet-tab"
              :class="{ active: activeSheet === i }" @click="switchSheet(i)">{{ s.name }}</span>
          </div>
          <div class="doc-table-wrap" v-if="sheet">
            <table class="doc-table">
              <tbody>
                <tr v-for="(row, ri) in visibleRows" :key="ri">
                  <th class="doc-rownum">{{ ri + 1 }}</th>
                  <template v-for="(cell, ci) in row" :key="ci">
                    <td v-if="!isCovered(ri, ci)" :rowspan="spanOf(ri, ci).rs" :colspan="spanOf(ri, ci).cs"
                      :contenteditable="editing" :class="{ 'is-editing': editing }"
                      @blur="onCellEdit(ri, ci, $event)">{{ cell.v }}</td>
                  </template>
                </tr>
              </tbody>
            </table>
            <p v-if="sheet.rows.length > renderRowLimit" class="doc-trunc">
              仅显示前 {{ renderRowLimit }} 行（共 {{ sheet.rows.length }} 行）；保存时仍会包含全部行
            </p>
          </div>
        </div>
      </div>

      <!-- 右侧对话：只有文本类能改写，其它格式走「AI 阅读分析」弹框 -->
      <docs-chat-panel v-if="doc && isText && chatOpen" :key="active.id" ref="chat" :path="path"
        :content="doc.text" :can-edit="true" :messages="active.messages"
        @apply="onApplyReplace" @close="chatOpen = false" />
    </div>

    <div class="doc-foot">
      <!-- 左下角：新建文档可直接命名并选类型（带后缀时自动识别）；已打开文件按后缀显示 -->
      <template v-if="doc && doc.kind === 'text' && !path">
        <el-input v-model="doc.name" class="doc-name-input" size="small" maxlength="120"
          placeholder="文件名" @input="onNameInput" @change="onNameChange" @keyup.enter="onNameChange" />
        <el-select v-model="docType" class="doc-type-select" size="small">
          <el-option v-for="t in docTypes" :key="t.v" :label="t.label" :value="t.v" />
        </el-select>
        <span class="doc-meta">{{ sizeText(doc.size) }} · 未保存</span>
      </template>
      <template v-else-if="doc && doc.kind === 'text'">
        <span class="doc-meta">{{ doc.name }} · {{ sizeText(doc.size) }}</span>
        <span class="doc-type-badge" data-infra-tip="按文件后缀识别">{{ typeLabel }}</span>
      </template>
      <span v-else-if="doc" class="doc-meta">{{ doc.name }} · {{ sizeText(doc.size) }}</span>
      <span v-if="dirty" class="doc-dirty">有未保存的改动（草稿已自动保留）</span>
      <span v-if="doc && doc.warning" class="doc-warn">{{ doc.warning }}</span>
      <span v-if="editing && isXlsx" class="doc-tip-inline">单元格可直接点击修改；「保存」覆盖原文件，或另存为新文件</span>
      <span v-if="editing && isText" class="doc-tip-inline">可直接编辑正文；AI 改写应用后也在这里，确认后保存</span>
    </div>
  </div>

  <!-- 改动快照：AI 每次改写前存一份到 data/knowledge/<session>/，保存或关闭不保存时清理 -->
  <el-dialog v-model="snapOpen" title="改动快照" width="560px" class="doc-snap-dialog">
    <p class="doc-snap-tip">
      每次 AI 改写前会自动存一份当前正文，位置：<code>data/knowledge/{{ active ? active.session : '' }}/</code>。
      点「保存」或「另存为」成功后这批快照会自动删除；关闭标签页时选「不保存」也会一并删除
      （选「取消」则保留，下次可以手动清理）。
    </p>
    <div v-if="!snapshots.length" class="doc-snap-empty">本次会话还没有快照</div>
    <div v-for="s in snapshots" :key="s.name" class="doc-snap-item">
      <span class="doc-snap-seq">#{{ s.seq }}</span>
      <span class="doc-snap-reason">{{ reasonText(s.reason) }}</span>
      <span class="doc-snap-at mono">{{ s.at }}</span>
      <span class="doc-snap-size">{{ sizeText(s.size) }}</span>
      <el-button size="small" text type="primary" @click="restoreSnap(s)">恢复此版</el-button>
    </div>
    <template #footer>
      <el-button @click="snapOpen = false">关闭</el-button>
    </template>
  </el-dialog>

  <!-- 关闭脏标签：保存 / 不保存 / 取消；不保存会连同草稿与快照一起清掉 -->
  <el-dialog v-model="closeAskOpen" title="关闭文档" width="460px" class="doc-close-dialog"
    :close-on-click-modal="false" @closed="onCloseAskClosed">
    <p class="doc-close-tip">「{{ closeAsk ? closeAsk.doc.name : '' }}」有未保存的改动，要保存后再关闭吗？</p>
    <p class="doc-close-sub">不保存会丢弃本次改动，并删除对应的草稿和 AI 改写快照。</p>
    <template #footer>
      <el-button :disabled="closing" @click="closeAskOpen = false">取消</el-button>
      <el-button :disabled="closing" @click="discardAndClose">不保存</el-button>
      <el-button type="primary" :loading="closing" @click="saveAndClose">保存</el-button>
    </template>
  </el-dialog>

  <!-- AI 阅读分析（docx / xlsx 用；文本类走右侧对话面板） -->
  <el-dialog v-model="aiOpen" width="78%" top="10vh" class="doc-ai-dialog"
    :close-on-click-modal="false" :close-on-press-escape="true">
    <template #header>
      <div class="doc-ai-title">
        <span>AI 阅读分析 · {{ doc ? doc.name : '' }}</span>
        <span v-if="aiLoading" class="doc-ai-status is-run">分析中</span>
        <span v-else-if="aiDone" class="doc-ai-status is-done">分析完成</span>
      </div>
    </template>
    <div class="doc-ai">
      <div class="doc-ai-bar">
        <el-input v-model="aiFocus" size="small" maxlength="300" clearable
          placeholder="关注点（可留空）：例如「有没有漏掉的回滚步骤」「这份配置有哪些风险」"
          @keyup.enter="runAI" />
        <el-button size="small" type="primary" :loading="aiLoading" :disabled="aiLoading" @click="runAI">
          {{ aiText ? '重新分析' : '开始分析' }}
        </el-button>
      </div>
      <div ref="aiBody" class="doc-ai-body md-body" v-html="aiHtml" @scroll="onAiScroll"></div>
      <span v-if="aiLoading" class="doc-ai-wait">▍</span>
      <div class="doc-ai-err" v-if="aiError">分析失败：{{ aiError }}</div>
    </div>
  </el-dialog>
</div>`,
  data() {
    return {
      // 多标签：每项持有自己的文档、编辑态、草稿/快照会话与 AI 对话历史
      tabs: [],
      activeId: '',
      untitledSeq: 0,
      docTypes: DOC_TYPES,
      selectionQuote: '', // 当前选区的引用（{label, block}），选中后出现引用按钮
      quoteBtnPos: null,  // 引用按钮位置：选区的左上角（相对 .doc-main）
      closeAsk: null,     // 待关闭的脏标签（弹「保存 / 不保存 / 取消」）
      closeAskOpen: false, closing: false,
      snapshots: [], snapOpen: false,
      // 大表渲染上限：3000×120 全渲染会产生几十万 DOM 节点，浏览器直接卡死。
      // 数据仍完整保留在 sheet.rows 里，保存不受影响。
      renderRowLimit: 300,
      // AI 阅读分析（docx/xlsx）
      aiOpen: false, aiText: '', aiError: '', aiLoading: false, aiDone: false, aiFocus: '', aiPin: true
    }
  },
  computed: {
    active() { return this.tabs.find(t => t.id === this.activeId) || null },
    doc() { return this.active ? this.active.doc : null },
    path() { return this.active ? this.active.path : '' },
    isXlsx() { return !!this.doc && this.doc.kind === 'xlsx' },
    isText() { return !!this.doc && this.doc.kind === 'text' },
    editable() { return this.isText || this.isXlsx },
    editing: {
      get() { return !!(this.active && this.active.editing) },
      set(v) { if (this.active) this.active.editing = v }
    },
    dirty: {
      get() { return !!(this.active && this.active.dirty) },
      set(v) { if (this.active) this.active.dirty = v }
    },
    chatOpen: {
      get() { return !!(this.active && this.active.chatOpen) },
      set(v) { if (this.active) this.active.chatOpen = v }
    },
    activeSheet: {
      get() { return this.active ? this.active.activeSheet : 0 },
      set(v) { if (this.active) this.active.activeSheet = v }
    },
    snapCount() { return this.active ? this.active.snapCount : 0 },
    // 文本类型：新建可手动选，已打开按后缀识别（.md / .json / .yaml…）
    docType: {
      get() { return this.active ? (this.active.type || inferDocType(this.active.doc.name)) : 'txt' },
      set(v) { this.onTypeSelect(v) }
    },
    typeLabel() {
      const t = DOC_TYPES.find(x => x.v === this.docType)
      return t ? t.label : String(this.docType || '').toUpperCase()
    },
    // 行号：与文本域同一字体/行高，滚动时由 syncScroll 同步
    lineNumbers() {
      if (!this.isText || !this.doc) return ''
      const n = (this.doc.text || '').split('\n').length
      const out = new Array(n)
      for (let i = 0; i < n; i++) out[i] = i + 1
      return out.join('\n')
    },
    // 超大文本关掉高亮叠层（文本域恢复普通着色），避免每次输入都跑一遍正则
    useOverlay() { return !!this.doc && (this.doc.text || '').length <= 300000 },
    editHighlighted() { return highlightText(this.doc ? this.doc.text : '', this.docType) + '\n' },
    previewHighlighted() { return highlightText(this.doc ? this.doc.text : '', this.docType) },
    kindLabel() {
      if (!this.doc) return '—'
      if (this.doc.kind === 'text') return this.typeLabel
      return { docx: 'DOCX', xlsx: 'XLSX', pdf: 'PDF' }[this.doc.kind] || this.doc.kind
    },
    sheet() {
      if (!this.isXlsx || !this.doc.sheets) return null
      return this.doc.sheets[this.activeSheet] || this.doc.sheets[0] || null
    },
    visibleRows() {
      if (!this.sheet) return []
      return this.sheet.rows.slice(0, this.renderRowLimit)
    },
    pdfSrc() {
      return this.path ? '/api/docs/raw?path=' + encodeURIComponent(this.path) : ''
    },
    mdHtml() {
      if (!this.isText || this.doc.format !== 'markdown') return ''
      // 共享渲染器内部先转义再套标签，文件里的尖括号不会当 HTML 执行
      return window.renderMarkdown(this.doc.text || '')
    },
    aiHtml() {
      return window.renderMarkdown(this.aiText || '')
    }
  },
  created() {
    // 防抖计时器不入响应式数据：它只是句柄，变化不需要触发渲染
    this._draftTimers = {}
  },
  mounted() {
    this.loadDrafts()
    // 拖拽投放：Wails 原生捕获文件后转发 infra:files-dropped，
    // 只有落在本页 doc-body（id=docs-drop）上的才算数
    if (window.__INFRA_DROP__) {
      this._offDrop = window.__INFRA_DROP__.on((data) => {
        if (!data || data.elementId !== 'docs-drop') return
        this.openDroppedFiles(data.files || [])
      })
    }
    window.addEventListener('keydown', this.onKeydown)
  },
  beforeUnmount() {
    if (this._offDrop) { this._offDrop(); this._offDrop = null }
    window.removeEventListener('keydown', this.onKeydown)
    // 刷新标签页/关闭窗口前把脏标签的草稿补写一次，减少丢失窗口
    for (const t of this.tabs) {
      if (t.dirty) this.saveDraft(t)
      clearTimeout(this._draftTimers[t.id])
    }
  },
  methods: {
    sizeText(n) {
      if (n == null || n === '') return '—'
      if (n < 1024) return n + ' B'
      if (n < 1024 * 1024) return (n / 1024).toFixed(1) + ' KB'
      return (n / 1048576).toFixed(1) + ' MB'
    },
    makeTab(doc, path, extra) {
      const id = newSessionId()
      // 类型优先看路径后缀，拿不到再看文件名（后端返回的路径一定带扩展名，
      // 这里兜底是为了浏览器量台与「路径指向无后缀文件」这类边界）
      const type = EXT_TYPE[extOfName(path)] || inferDocType(doc && doc.name)
      return Object.assign({
        id, doc, path: path || '',
        type,
        editing: false, dirty: false, activeSheet: 0,
        chatOpen: false, messages: [],
        session: id, snapCount: 0
      }, extra || {})
    },
    addTab(tab) {
      this.tabs.push(tab)
      this.activeId = tab.id
      this.clearSelectionQuote()
      this.snapOpen = false
      this.aiOpen = false
    },
    switchTab(id) {
      if (this.activeId === id) return
      // 切走前把当前标签的草稿落一次，不依赖防抖窗口
      if (this.active && this.active.dirty) this.saveDraft(this.active)
      this.activeId = id
      this.clearSelectionQuote()
      this.snapOpen = false
      this.aiOpen = false
    },
    async closeTab(t) {
      if (!t) return
      // 干净的标签没有要丢的东西，直接关
      if (!t.dirty) { this.finishClose(t); return }
      // 后台标签先切到前台：保存（尤其「另存为」的原生对话框）总是针对当前标签
      if (this.activeId !== t.id) this.switchTab(t.id)
      this.closeAsk = t
      this.closeAskOpen = true
    },
    // finishClose 真正移除标签：草稿与本次会话的 AI 改写快照都清掉
    finishClose(t) {
      const idx = this.tabs.indexOf(t)
      if (idx < 0) return
      this.tabs.splice(idx, 1)
      this.dropDraft(t)
      this.clearSession(t)
      if (this.activeId === t.id) {
        const next = this.tabs[Math.min(idx, this.tabs.length - 1)]
        this.activeId = next ? next.id : ''
        this.clearSelectionQuote()
        this.snapOpen = false
        this.aiOpen = false
      }
      if (this.closeAsk === t) {
        this.closeAsk = null
        this.closeAskOpen = false
      }
    },
    onCloseAskClosed() {
      // 点 X / Esc 也算取消：标签保留、草稿与快照都不动
      this.closeAsk = null
      this.closing = false
    },
    discardAndClose() {
      const t = this.closeAsk
      this.closeAsk = null
      this.closeAskOpen = false
      if (t) this.finishClose(t)
    },
    async saveAndClose() {
      const t = this.closeAsk
      if (!t || this.closing) return
      this.closing = true
      try {
        const ok = await this.save()
        if (!ok) return // 用户取消另存 / 保存失败：标签留着，弹框不动
        this.closeAsk = null
        this.closeAskOpen = false
        this.finishClose(t)
      } finally {
        this.closing = false
      }
    },
    newDoc() {
      this.untitledSeq += 1
      const name = '未命名-' + this.untitledSeq + '.txt'
      const tab = this.makeTab(
        { kind: 'text', name, size: 0, text: '', format: 'plain' }, '',
        { editing: true, type: 'txt' })
      this.addTab(tab)
      this.$nextTick(() => {
        const ta = this.$el.querySelector('.doc-edit')
        if (ta) ta.focus()
      })
    },
    async pickFile() {
      if (!window.wails || !window.wails.Call) {
        ElMessage.warning('打开本地文档需要在桌面端使用')
        return
      }
      try {
        const picked = await window.wails.Call.ByName(
          'infra-ops/desktop.FileService.PickFiles', '选择要预览的文档')
        const files = Array.isArray(picked) ? picked : (picked ? [picked] : [])
        await this.openDroppedFiles(files)
      } catch (e) {
        ElMessage.error((e && e.message) || '选择文件失败')
      }
    },
    // openDroppedFiles 逐个打开：一个失败不影响其余文件，全部失败才不提示成功
    async openDroppedFiles(files) {
      const list = (files || []).filter(Boolean)
      if (!list.length) return
      let opened = 0
      for (const f of list) {
        if (await this.openPath(f)) opened += 1
      }
      if (opened > 1) ElMessage.success('已打开 ' + opened + ' 个文档')
    },
    async openPath(p) {
      const path = String(p || '').trim()
      if (!path) return false
      // 同一个文件已经在标签里：直接切过去，不重复打开
      const existed = this.tabs.find(t => t.path && t.path.toLowerCase() === path.toLowerCase())
      if (existed) { this.switchTab(existed.id); return true }
      try {
        const r = await api.post('/docs/open', { path })
        if (!r || r.code !== 0) {
          if (r && r.message) ElMessage.error(r.message)
          return false
        }
        this.addTab(this.makeTab(r.data.doc, r.data.path))
        return true
      } catch (e) { return false }
    },
    switchSheet(i) {
      this.activeSheet = i
    },
    toggleEdit() {
      // 关掉编辑不清 dirty：改过的值还在内存里，保存按钮仍然要可用
      this.active.editing = !this.active.editing
      this.clearSelectionQuote()
    },
    // 行号与高亮叠层跟随文本域滚动（同一字体与行高，只需同步滚动位置）
    syncScroll(e) {
      const el = e && e.target ? e.target : this.$el.querySelector('.doc-edit')
      if (!el) return
      if (this.$refs.gutter) this.$refs.gutter.scrollTop = el.scrollTop
      if (this.$refs.hl) {
        this.$refs.hl.scrollTop = el.scrollTop
        this.$refs.hl.scrollLeft = el.scrollLeft
      }
      // 滚动后选区位置变了，引用按钮跟着走（只在有选区时测量）
      if (this.selectionQuote && el.selectionEnd > el.selectionStart) {
        this.updateQuoteBtnPos(el, el.selectionStart)
      }
    },
    // ---------------- 选区引用到 AI 对话 ----------------
    // buildQuote 产出两样东西：
    //   label：输入框里只显示这个短语（@第3-5行），不占地方；
    //   block：真正的上下文（文件名 + 行号 + 选中内容），发送时作为隐藏提示词带给 AI。
    buildQuote(start, end) {
      const text = this.doc ? (this.doc.text || '') : ''
      if (start == null || end == null || end <= start) return null
      let raw = text.slice(start, end)
      if (!raw.trim()) return null
      raw = raw.replace(/\n$/, '') // 整行选中时末尾常带一个换行，不算进最后一行
      const startLine = text.slice(0, start).split('\n').length
      const endLine = startLine + raw.split('\n').length - 1
      const width = String(endLine).length
      const body = raw.split('\n').map((line, i) =>
        String(startLine + i).padStart(width, ' ') + ' | ' + line).join('\n')
      const range = startLine === endLine ? ('第 ' + startLine + ' 行') : ('第 ' + startLine + '-' + endLine + ' 行')
      return {
        // 输入框里只用这个短短语，不带空格，尽量少占地方
        label: '@第' + startLine + (endLine > startLine ? '-' + endLine : '') + '行',
        block: '【引用：' + (this.doc.name || '文档') + ' · ' + range + '】\n' +
          '（行号仅用于定位；如需改写，请返回修改后的完整文档全文，不要带行号）\n' + body
      }
    },
    // calcCaretPos 用镜像节点测光标像素位置：等宽字体里中文/英文宽度不同，
    // 不能靠「字符数 × 固定字宽」估算，镜像出来的才是真实排版位置。
    calcCaretPos(ta, pos) {
      const cs = window.getComputedStyle(ta)
      const mirror = document.createElement('div')
      const props = ['fontFamily', 'fontSize', 'fontWeight', 'fontStyle', 'letterSpacing', 'wordSpacing',
        'lineHeight', 'textTransform', 'tabSize', 'paddingTop', 'paddingRight', 'paddingBottom',
        'paddingLeft', 'borderTopWidth', 'borderRightWidth', 'borderBottomWidth', 'borderLeftWidth', 'boxSizing']
      props.forEach(p => { mirror.style[p] = cs[p] })
      mirror.style.position = 'absolute'
      mirror.style.visibility = 'hidden'
      mirror.style.left = '-9999px'
      mirror.style.top = '0'
      mirror.style.whiteSpace = 'pre'
      mirror.style.overflow = 'hidden'
      mirror.style.width = ta.clientWidth + 'px'
      mirror.textContent = ta.value.slice(0, pos)
      const marker = document.createElement('span')
      marker.textContent = '\u200b'
      mirror.appendChild(marker)
      document.body.appendChild(mirror)
      const x = marker.offsetLeft - ta.scrollLeft
      const y = marker.offsetTop - ta.scrollTop
      mirror.remove()
      return { x, y }
    },
    // updateQuoteBtnPos 把按钮放到选区左上角的左侧（右边缘留 8px 间距）
    updateQuoteBtnPos(ta, pos) {
      const main = this.$el.querySelector('.doc-main')
      if (!main) return
      const mainRect = main.getBoundingClientRect()
      const taRect = ta.getBoundingClientRect()
      const p = this.calcCaretPos(ta, pos)
      this.quoteBtnPos = {
        // 左边放不下时至少留 64px，避免按钮被裁到卡片外；此时会轻微盖住选区开头
        x: Math.max(64, taRect.left - mainRect.left + p.x),
        y: Math.max(0, taRect.top - mainRect.top + p.y)
      }
    },
    clearSelectionQuote() {
      this.selectionQuote = ''
      this.quoteBtnPos = null
    },
    // onSelectionChange 编辑态读 textarea 的 selectionStart/End；只读高亮预览用 DOM Range
    // 映射回源码偏移（高亮 span 只包文字、不增删字符，所以偏移与原文一致）。
    onSelectionChange() {
      if (!this.isText || !this.doc) { this.clearSelectionQuote(); return }
      const ta = this.$refs.editor
      if (ta && ta.selectionEnd > ta.selectionStart) {
        const q = this.buildQuote(ta.selectionStart, ta.selectionEnd)
        if (!q) { this.clearSelectionQuote(); return }
        this.selectionQuote = q
        this.updateQuoteBtnPos(ta, ta.selectionStart)
        return
      }
      const pre = this.$refs.previewPre
      const sel = window.getSelection && window.getSelection()
      if (pre && sel && !sel.isCollapsed && sel.rangeCount) {
        const range = sel.getRangeAt(0)
        if (pre.contains(range.commonAncestorContainer)) {
          const before = document.createRange()
          before.selectNodeContents(pre)
          before.setEnd(range.startContainer, range.startOffset)
          const start = before.toString().length
          const q = this.buildQuote(start, start + range.toString().length)
          if (!q) { this.clearSelectionQuote(); return }
          const rect = range.getBoundingClientRect()
          const mainRect = this.$el.querySelector('.doc-main').getBoundingClientRect()
          this.selectionQuote = q
          this.quoteBtnPos = {
            x: Math.max(64, rect.left - mainRect.left),
            y: Math.max(0, rect.top - mainRect.top)
          }
          return
        }
      }
      this.clearSelectionQuote()
    },
    // quoteSelection 引用：对话没开就先开，再把短语塞进输入框（完整内容留在对话面板里待发送）
    quoteSelection() {
      const q = this.selectionQuote
      if (!q) return
      if (!this.chatOpen) this.chatOpen = true
      this.$nextTick(() => {
        const chat = this.$refs.chat
        if (chat && chat.appendQuote) chat.appendQuote(q)
        this.clearSelectionQuote()
      })
    },
    // 输入过程中实时按后缀识别类型（不补后缀，避免打断输入）
    onNameInput() {
      const t = this.active
      if (!t || !t.doc || t.doc.kind !== 'text') return
      const typ = EXT_TYPE[extOfName(t.doc.name)]
      if (!typ) return
      t.type = typ
      t.doc.format = typ === 'md' ? 'markdown' : 'plain'
    },
    // 左下角命名：带后缀时按后缀识别类型；不带后缀按当前类型补一个扩展名
    onNameChange() {
      const t = this.active
      if (!t || !t.doc || t.doc.kind !== 'text') return
      let name = String(t.doc.name || '').trim()
      if (!name) name = '未命名-' + Math.max(this.untitledSeq, 1) + '.txt'
      const ext = extOfName(name)
      if (!ext) {
        name = withExt(name, TYPE_EXT[t.type] || 'txt')
      } else {
        const typ = inferDocType(name)
        if (!typ) {
          ElMessage.warning('暂不支持 .' + ext + ' 后缀，请从右侧类型里选一个')
        } else {
          t.type = typ
          t.doc.format = typ === 'md' ? 'markdown' : 'plain'
        }
      }
      t.doc.name = name
      if (t.dirty) this.scheduleDraft(t)
    },
    // 类型切换：同步改扩展名，预览方式随类型走
    onTypeSelect(code) {
      const t = this.active
      if (!t || !t.doc || t.doc.kind !== 'text') return
      t.type = code
      t.doc.format = code === 'md' ? 'markdown' : 'plain'
      t.doc.name = withExt(t.doc.name || '未命名', TYPE_EXT[code] || 'txt')
      if (t.dirty) this.scheduleDraft(t)
    },
    // ---------------- 改动与草稿 ----------------
    markDirty(t) {
      if (!t) return
      t.dirty = true
      this.scheduleDraft(t)
    },
    onTextInput() {
      this.clearSelectionQuote()
      this.markDirty(this.active)
    },
    // scheduleDraft 输入防抖：连续敲字时不反复写盘，停手约 1.2s 后落一份
    scheduleDraft(t) {
      if (!t || !t.dirty) return
      clearTimeout(this._draftTimers[t.id])
      this._draftTimers[t.id] = setTimeout(() => this.saveDraft(t), 1200)
    },
    async saveDraft(t) {
      if (!t || !t.dirty) return
      const payload = {
        id: t.id, name: t.doc.name || '未命名', path: t.path,
        kind: t.doc.kind, active_sheet: t.activeSheet
      }
      if (t.doc.kind === 'text') {
        payload.format = t.doc.format || 'plain'
        payload.type = t.type || inferDocType(t.doc.name)
        payload.encoding = t.doc.encoding || 'utf-8'
        payload.text = t.doc.text || ''
      } else if (t.doc.kind === 'xlsx') {
        // 整表 JSON 可能很大：超过后端 8MB 上限就不落草稿，避免每次失焦都报错
        let est = 0
        for (const s of t.doc.sheets || []) est += (s.rows ? s.rows.length : 0) * (s.cols || 1) * 16
        if (est > 7 << 20) return
        payload.sheets = t.doc.sheets || []
      } else {
        return // docx / pdf 只读，不会 dirty
      }
      try { await api.post('/docs/drafts', payload) } catch (e) { /* 草稿失败不阻断编辑 */ }
    },
    dropDraft(t) {
      if (!t) return
      clearTimeout(this._draftTimers[t.id])
      try { api.delete('/docs/drafts', { params: { id: t.id } }).catch(() => {}) } catch (e) { /* */ }
    },
    async loadDrafts() {
      try {
        const r = await api.get('/docs/drafts')
        if (!r || r.code !== 0) return
        const items = r.data?.items || []
        let restored = 0
        for (const d of items) {
          if (!d.id || this.tabs.some(t => t.id === d.id)) continue
          let doc = null
          if (d.kind === 'text') {
            doc = { kind: 'text', name: d.name || '未命名.txt', size: (d.text || '').length, text: d.text || '', format: d.format || 'plain', encoding: d.encoding || 'utf-8' }
          } else if (d.kind === 'xlsx') {
            doc = { kind: 'xlsx', name: d.name || '未命名.xlsx', size: 0, sheets: d.sheets || [] }
          }
          if (!doc) continue
          const tab = this.makeTab(doc, d.path || '', {
            id: d.id, session: d.id, editing: true, dirty: true,
            type: d.type || EXT_TYPE[extOfName(d.path)] || inferDocType(d.name),
            activeSheet: d.active_sheet || 0
          })
          this.tabs.push(tab)
          restored += 1
          const m = /^未命名-(\d+)/.exec(doc.name)
          if (m) this.untitledSeq = Math.max(this.untitledSeq, Number(m[1]))
        }
        if (restored) {
          // 恢复可能比用户手动打开慢：已经有激活标签时不要把焦点抢走
          if (!this.activeId) this.activeId = this.tabs[0].id
          ElMessage.info('已恢复 ' + restored + ' 个未保存的草稿')
        }
      } catch (e) { /* 启动恢复失败不阻断使用 */ }
    },
    // ---------------- 改动快照 ----------------
    async onApplyReplace(text) {
      if (!this.doc || !this.active) return
      // 关键：先存「改写前」的版本，再替换。反过来存就成了改写后的备份，等于没备份。
      await this.snapshot('ai-rewrite')
      this.doc.text = text
      this.active.editing = true
      this.markDirty(this.active)
      ElMessage.success('已应用 AI 改写（改动前的版本已快照）；确认无误后点「保存」')
    },
    async snapshot(reason) {
      const t = this.active
      if (!t || !t.session || !this.isText || !this.doc) return
      try {
        const r = await api.post('/docs/snapshot', {
          session: t.session, path: t.path, content: this.doc.text || '', reason
        })
        if (r && r.code === 0) t.snapCount = r.data.count
      } catch (e) { /* 拦截器已提示 */ }
    },
    async openSnapshots() {
      await this.loadSnapshots()
      this.snapOpen = true
    },
    async loadSnapshots() {
      const t = this.active
      if (!t || !t.session) { this.snapshots = []; return }
      try {
        const r = await api.get('/docs/snapshots', { params: { session: t.session } })
        if (r && r.code === 0) {
          this.snapshots = r.data.items || []
          t.snapCount = this.snapshots.length
        }
      } catch (e) { /* 拦截器已提示 */ }
    },
    // restoreSnap 恢复某一版：先把「当前内容」也存一份，否则恢复本身也是一次不可逆的覆盖
    async restoreSnap(item) {
      const t = this.active
      if (!t || !t.session) return
      await this.snapshot('before-restore')
      try {
        const r = await api.get('/docs/snapshot', {
          params: { session: t.session, name: item.name }
        })
        if (!r || r.code !== 0) return
        this.doc.text = r.data.content
        t.editing = true
        this.markDirty(t)
        this.snapOpen = false
        ElMessage.success('已恢复 #' + item.seq + '（恢复前的版本也留了快照）')
      } catch (e) { /* 拦截器已提示 */ }
    },
    async clearSession(t) {
      if (!t) return
      const s = t.session
      t.snapCount = 0
      if (!s) return
      try {
        await api.delete('/docs/snapshots', { params: { session: s } })
      } catch (e) { /* 清理失败不影响主流程 */ }
    },
    reasonText(r) {
      return {
        'open': '打开时', 'ai-rewrite': 'AI 改写前', 'before-restore': '恢复前', 'manual': '手动编辑'
      }[r] || r
    },
    // onCellEdit 失焦写回：直接改 sheet.rows 里的值，保存时全量提交
    onCellEdit(r, c, ev) {
      if (!this.editing || !this.sheet || !this.active) return
      const val = ev.target.innerText.replace(/\u00a0/g, ' ').trim()
      const cell = this.sheet.rows[r][c]
      if (cell.v === val) return
      cell.v = val
      this.markDirty(this.active)
    },
    // 合并单元格：被覆盖的格子不渲染，起始格带 rowspan/colspan
    isCovered(r, c) {
      const m = this.sheet && this.sheet.merges
      if (!m) return false
      for (const g of m) {
        if (r >= g.r1 && r <= g.r2 && c >= g.c1 && c <= g.c2) {
          return !(r === g.r1 && c === g.c1)
        }
      }
      return false
    },
    spanOf(r, c) {
      const m = this.sheet && this.sheet.merges
      if (m) {
        for (const g of m) {
          if (r === g.r1 && c === g.c1) return { rs: g.r2 - g.r1 + 1, cs: g.c2 - g.c1 + 1 }
        }
      }
      return { rs: 1, cs: 1 }
    },
    // ---------------- 保存 ----------------
    // 返回 true 表示确实写盘成功；关闭标签时的「保存」要据此决定关不关。
    save() {
      if (!this.doc || !this.active) return Promise.resolve(false)
      if (this.isXlsx) return this.saveXlsx(false)
      if (!this.path) return this.saveTextAs()
      return this.saveTextTo(this.path, false)
    },
    saveAs() {
      if (!this.doc) return Promise.resolve(false)
      if (this.isXlsx) return this.saveXlsx(true)
      return this.saveTextAs()
    },
    async saveTextAs() {
      if (!window.wails || !window.wails.Call) {
        ElMessage.warning('保存需要在桌面端使用')
        return false
      }
      const name = String(this.doc.name || '未命名.txt')
      const dot = name.lastIndexOf('.')
      const ext = dot > 0 ? name.slice(dot) : '.txt'
      const base = dot > 0 ? name.slice(0, dot) : name
      try {
        const target = await window.wails.Call.ByName(
          'infra-ops/desktop.FileService.SaveDocFile',
          '保存文档', base + ext, '文本文件 (' + ext + ')', '*' + ext)
        if (!target) return false
        return await this.saveTextTo(target, true)
      } catch (e) {
        ElMessage.error((e && e.message) || '保存失败')
        return false
      }
    },
    async saveTextTo(target, asNew) {
      const t = this.active
      if (!t || !this.doc) return false
      try {
        const r = await api.post('/docs/save-text', {
          target_path: target, content: this.doc.text,
          encoding: this.doc.encoding || 'utf-8'
        })
        if (!r || r.code !== 0) {
          if (r && r.message) ElMessage.error(r.message)
          return false
        }
        t.path = r.data.path
        t.doc.name = baseName(r.data.path)
        t.doc.size = r.data.size
        // 另存时可能改了扩展名（.log → .md），类型与预览方式跟着新文件名走
        const savedType = EXT_TYPE[extOfName(t.doc.name)]
        if (savedType) {
          t.type = savedType
          t.doc.format = savedType === 'md' ? 'markdown' : 'plain'
        }
        t.dirty = false
        ElMessage.success((asNew ? '已保存为：' : '已保存：') + r.data.path)
        await this.afterSaved(t)
        return true
      } catch (e) { return false /* 拦截器已提示 */ }
    },
    async saveXlsx(asNew) {
      const t = this.active
      if (!t || !this.sheet) return false
      if (!window.wails || !window.wails.Call) {
        ElMessage.warning('保存需要在桌面端使用')
        return false
      }
      let target = t.path
      if (asNew || !target) {
        const base = String(t.doc.name || 'doc').replace(/\.(xlsx|xlsm)$/i, '')
        try {
          target = await window.wails.Call.ByName(
            'infra-ops/desktop.FileService.SaveDocFile',
            '另存为新的 xlsx', base + '-编辑.xlsx', 'Excel 工作簿 (*.xlsx)', '*.xlsx')
        } catch (e) {
          ElMessage.error((e && e.message) || '另存失败')
          return false
        }
        if (!target) return false
      } else {
        // 覆盖原表会丢掉公式与样式，必须先讲清楚再动手
        try {
          await this.$confirm('保存会覆盖原文件，且只保留单元格的值（公式、样式会丢失）。确定继续？',
            '覆盖原文件', { type: 'warning' })
        } catch (e) { return false }
      }
      try {
        const rows = this.sheet.rows.map(row => row.map(c => c.v))
        const r = await api.post('/docs/save', {
          source_path: t.path, target_path: target, sheet_name: this.sheet.name, rows
        })
        if (!r || r.code !== 0) {
          if (r && r.message) ElMessage.error(r.message)
          return false
        }
        t.path = r.data.path
        t.doc.name = baseName(r.data.path)
        t.dirty = false
        ElMessage.success('已保存：' + r.data.path)
        await this.afterSaved(t)
        return true
      } catch (e) { return false /* 拦截器已提示 */ }
    },
    async afterSaved(t) {
      this.dropDraft(t)
      await this.clearSession(t)
    },
    // ---------------- AI 阅读分析（docx / xlsx） ----------------
    openAI() {
      if (!this.doc) return
      this.aiOpen = true
      if (!this.aiText) this.runAI()
    },
    // runAI 走 SSE：帧 = delta（增量文本）/ error / final
    runAI() {
      if (this.aiLoading) return
      const sse = window.__INFRA_SSE__
      if (!sse) { ElMessage.error('流式通道不可用：请在桌面应用中运行'); return }
      this.aiLoading = true
      this.aiError = ''
      this.aiDone = false
      this.aiPin = true
      this.aiText = ''
      sse.post('/api/docs/ai', { path: this.path, focus: (this.aiFocus || '').trim() }, {
        onEvent: (type, data) => {
          let ev = {}
          try { ev = JSON.parse(data) } catch (e) { return }
          if (type === 'delta') {
            this.aiText += (ev.text || '')
            this.scrollAi()
            return
          }
          if (type === 'error') { this.aiError = ev.message || '分析失败'; return }
        },
        onEnd: () => {
          this.aiLoading = false
          if (this.aiError) return
          this.aiDone = true
          this.scrollAi()
        },
        onError: (err) => {
          this.aiLoading = false
          this.aiError = (err && err.message) || '连接错误'
        }
      })
    },
    // 贴底才自动滚：用户回翻上面的内容时不要抢滚动条
    onAiScroll() {
      const el = this.$refs.aiBody
      if (!el) return
      this.aiPin = el.scrollHeight - el.scrollTop - el.clientHeight < 80
    },
    scrollAi() {
      if (!this.aiPin) return
      this.$nextTick(() => {
        const el = this.$refs.aiBody
        if (el) el.scrollTop = el.scrollHeight
      })
    },
    // ---------------- 快捷键（Ctrl+S / Ctrl+N / Ctrl+W） ----------------
    onKeydown(e) {
      // 页面是 v-show 常驻的，切到别的菜单时不能抢快捷键
      if (location.hash.slice(2) !== 'docs') return
      if (!(e.ctrlKey || e.metaKey)) return
      const k = String(e.key || '').toLowerCase()
      if (k === 's' && this.editable) {
        e.preventDefault()
        if (this.dirty) this.save()
      } else if (k === 'n') {
        e.preventDefault()
        this.newDoc()
      } else if (k === 'w' && this.active) {
        e.preventDefault()
        this.closeTab(this.active)
      }
    }
  }
}

// newSessionId 会话标识：只用小写字母数字与短横线 —— 后端按白名单校验后拼进路径，
// 改成大写、下划线或加点都会被拒（也避免任何路径穿越的可能）。
function newSessionId() {
  return Date.now().toString(36) + '-' + Math.random().toString(36).slice(2, 8)
}

// baseName 从任意平台的路径取文件名（后端返回的是 Windows 路径，但浏览器调试时也可能是 /）
function baseName(p) {
  const s = String(p || '')
  const i = Math.max(s.lastIndexOf('/'), s.lastIndexOf('\\'))
  return i >= 0 ? s.slice(i + 1) : s
}

// ---------------- 文件类型、文件名后缀与轻量语法高亮 ----------------
// 不引第三方高亮库（项目无 npm）；按类型给少量 token 上色，够读即可。
// 所有正则都跑在原文上，输出时统一转义，<span> 只由本文件产生 —— 文件内容里的尖括号不会执行。
const DOC_TYPES = [
  { v: 'txt', label: '纯文本' },
  { v: 'md', label: 'Markdown' },
  { v: 'log', label: '日志' },
  { v: 'json', label: 'JSON' },
  { v: 'yaml', label: 'YAML' },
  { v: 'ini', label: 'INI / CONF' },
  { v: 'sh', label: 'Shell' },
  { v: 'sql', label: 'SQL' },
  { v: 'py', label: 'Python' },
  { v: 'go', label: 'Go' },
  { v: 'js', label: 'JavaScript / TS' },
  { v: 'java', label: 'Java' },
  { v: 'css', label: 'CSS' },
  { v: 'xml', label: 'XML / HTML' },
  { v: 'csv', label: 'CSV' }
]
// 类型 → 默认扩展名（切换类型时同步改名）
const TYPE_EXT = {
  txt: 'txt', md: 'md', log: 'log', json: 'json', yaml: 'yaml', ini: 'conf',
  sh: 'sh', sql: 'sql', py: 'py', go: 'go', js: 'js', java: 'java', css: 'css',
  xml: 'xml', csv: 'csv'
}
// 扩展名 → 类型（后端 textKinds 的全集；后缀识别只认这些）
const EXT_TYPE = {
  txt: 'txt', text: 'txt', md: 'md', markdown: 'md', mdx: 'md',
  log: 'log', csv: 'csv', tsv: 'csv', json: 'json', yaml: 'yaml', yml: 'yaml',
  toml: 'ini', ini: 'ini', conf: 'ini', cfg: 'ini', env: 'ini',
  service: 'ini', properties: 'ini',
  sh: 'sh', bash: 'sh', ps1: 'sh', sql: 'sql', py: 'py', go: 'go',
  js: 'js', ts: 'js', java: 'java', css: 'css',
  xml: 'xml', html: 'xml', htm: 'xml'
}

// extOfName 取文件名后缀（只认 1~8 位字母数字，避免把「v1.2 说明」的 .2 当后缀）。
function extOfName(name) {
  const s = String(name || '')
  const i = s.lastIndexOf('.')
  if (i <= 0 || i === s.length - 1) return ''
  const ext = s.slice(i + 1).toLowerCase()
  return /^[a-z0-9]{1,8}$/.test(ext) ? ext : ''
}

function inferDocType(name) {
  return EXT_TYPE[extOfName(name)] || 'txt'
}

// withExt 替换/补齐文件名后缀（newName 用于类型切换与无后缀命名）。
function withExt(name, ext) {
  const s = String(name || '').trim() || '未命名'
  const cur = extOfName(s)
  const base = cur ? s.slice(0, s.length - cur.length - 1) : s
  return base + '.' + (ext || 'txt')
}

function escHL(s) {
  return String(s == null ? '' : s)
    .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
}

const HL_KW = {
  sh: 'if then else elif fi for while do done case esac in function return export local readonly set unset source echo printf read cd exit test',
  sql: 'select from where insert into update delete create table drop alter join left right inner outer full on group by order having limit offset values set and or not null as distinct union all index primary key foreign references default',
  py: 'def class return if elif else for while in not and or import from as with try except finally raise pass break continue lambda yield global nonlocal None True False',
  go: 'package import func var const type struct interface map chan go defer if else for range switch case default return break continue nil true false',
  js: 'const let var function return if else for while do switch case break continue class new this typeof instanceof try await async import export from default null true false undefined',
  java: 'public private protected class interface extends implements static final void int long double float boolean char new return if else for while try catch finally throw import package null true false'
}

// 各类型的词法配置。com 是注释片段，key 是键名片段，str/num/var/sec/kw 按需打开。
const HL_CFG = {
  json: { str: true, num: true, kw: 'true false null' },
  yaml: { com: '(?:^|\\s)#[^\\n]*', str: true, num: true, key: '^\\s*[A-Za-z0-9_.-]+(?=\\s*:)', kw: 'true false yes no null' },
  ini: { com: '(?:^|\\s)[#;][^\\n]*', sec: '^\\s*\\[[^\\]]*\\]', key: '^\\s*[A-Za-z0-9_.-]+(?=\\s*[=:])', str: true, num: true },
  sh: { com: '(?:^|\\s)#[^\\n]*', str: true, num: true, var: true, kw: HL_KW.sh },
  sql: { com: '--[^\\n]*', str: true, num: true, kw: HL_KW.sql },
  py: { com: '(?:^|\\s)#[^\\n]*', str: true, num: true, kw: HL_KW.py },
  go: { com: '//[^\\n]*', str: true, num: true, kw: HL_KW.go },
  js: { com: '//[^\\n]*', str: true, num: true, kw: HL_KW.js },
  java: { com: '//[^\\n]*', str: true, num: true, kw: HL_KW.java },
  css: { com: '//[^\\n]*', str: true, num: true },
  xml: { com: '<!--[\\s\\S]*?-->|<!--[^\\n]*', str: true }
}

const HL_STR = /"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'/.source
const HL_NUM = /\b\d+(?:\.\d+)?\b/.source
const HL_VAR = /\$\{?[A-Za-z_][A-Za-z0-9_]*\}?/.source

// hlRule 按类型懒构造一条组合正则（每条带命名分组，便于判断 token 类型）。
function hlRule(type) {
  const cfg = HL_CFG[type]
  if (!cfg) return null
  if (cfg._re !== undefined) return cfg._re
  const parts = []
  if (cfg.com) parts.push('(?<com>' + cfg.com + ')')
  if (cfg.str) parts.push('(?<str>' + HL_STR + ')')
  if (cfg.sec) parts.push('(?<sec>' + cfg.sec + ')')
  if (cfg.key) parts.push('(?<key>' + cfg.key + ')')
  if (cfg.var) parts.push('(?<var>' + HL_VAR + ')')
  if (cfg.num) parts.push('(?<num>' + HL_NUM + ')')
  if (cfg.kw) parts.push('(?<kw>\\b(?:' + cfg.kw.split(' ').join('|') + ')\\b)')
  cfg._re = parts.length ? new RegExp(parts.join('|'), 'g') : null
  return cfg._re
}

// hlMarkdownLine 编辑态下的 Markdown 样式：标题、围栏、引用整行上色，行内代码/粗斜体/链接局部上色。
function hlMarkdownLine(line) {
  if (/^\s{0,3}#{1,6}\s/.test(line)) return '<span class="hl-md-h">' + escHL(line) + '</span>'
  if (/^\s*(```|~~~)/.test(line)) return '<span class="hl-com">' + escHL(line) + '</span>'
  if (/^\s{0,3}>\s?/.test(line)) return '<span class="hl-com">' + escHL(line) + '</span>'
  const re = /`[^`\n]+`|\*\*[^*\n]+\*\*|\*[^*\n]+\*|\[[^\]]*\]\([^)]*\)/g
  let out = '', last = 0, m
  while ((m = re.exec(line)) !== null) {
    out += escHL(line.slice(last, m.index))
    const tok = m[0]
    let cls = 'hl-md-em'
    if (tok[0] === '`') cls = 'hl-md-code'
    else if (tok.startsWith('**')) cls = 'hl-md-bold'
    else if (tok[0] === '[') cls = 'hl-md-link'
    out += '<span class="' + cls + '">' + escHL(tok) + '</span>'
    last = m.index + tok.length
  }
  return out + escHL(line.slice(last))
}

// hlLogLine 日志上色：时间戳灰、级别按严重程度红/橙/绿。
function hlLogLine(line) {
  const re = /(\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}:\d{2}(?:[.,]\d+)?)|(\b(?:TRACE|DEBUG|INFO|NOTICE|WARN|WARNING|ERROR|ERR|FATAL|CRITICAL|PANIC)\b)/g
  let out = '', last = 0, m
  while ((m = re.exec(line)) !== null) {
    out += escHL(line.slice(last, m.index))
    const tok = m[0]
    let cls = 'hl-ts'
    if (!m[1]) {
      if (/^(ERROR|ERR|FATAL|CRITICAL|PANIC)$/.test(tok)) cls = 'hl-err'
      else if (/^WARN/.test(tok)) cls = 'hl-warn'
      else if (/^(INFO|NOTICE)$/.test(tok)) cls = 'hl-ok'
      else cls = 'hl-ts'
    }
    out += '<span class="' + cls + '">' + escHL(tok) + '</span>'
    last = m.index + tok.length
  }
  return out + escHL(line.slice(last))
}

function hlGenericLine(line, type) {
  const re = hlRule(type)
  if (!re) return escHL(line)
  re.lastIndex = 0
  let out = '', last = 0, m
  while ((m = re.exec(line)) !== null) {
    if (!m[0]) { re.lastIndex += 1; continue }
    out += escHL(line.slice(last, m.index))
    const g = m.groups || {}
    let cls = 'hl-kw'
    if (g.com != null) cls = 'hl-com'
    else if (g.str != null) cls = 'hl-str'
    else if (g.sec != null) cls = 'hl-sec'
    else if (g.key != null) cls = 'hl-key'
    else if (g.var != null) cls = 'hl-var'
    else if (g.num != null) cls = 'hl-num'
    out += '<span class="' + cls + '">' + escHL(m[0]) + '</span>'
    last = m.index + m[0].length
  }
  return out + escHL(line.slice(last))
}

// highlightText 逐行高亮。超过 300KB 只做转义不做着色：预览不卡，编辑态本来也会关掉叠层。
function highlightText(text, type) {
  const s = String(text || '')
  if (!s) return ''
  if (s.length > 300000) return escHL(s)
  return s.split('\n').map(line => {
    if (type === 'md') return hlMarkdownLine(line)
    if (type === 'log') return hlLogLine(line)
    return hlGenericLine(line, type)
  }).join('\n')
}
