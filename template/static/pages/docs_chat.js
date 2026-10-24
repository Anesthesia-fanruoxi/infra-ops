// docs_chat.js 文档 AI 对话面板（右侧栏）：既能问答，也能按指令改写正文。
//
// 与后端的约定：改写结果以 ```md-replace 围栏返回**完整全文**（不是 diff）。
// 面板只负责把围栏拆出来、给一个「应用」按钮，真正的替换交给页面（emit apply），
// 这样「谁改了文档」只有一个入口，不会出现面板和页面各存一份正文的撕裂状态。
window.DocsChatPanel = {
  props: {
    path: { type: String, default: '' },
    content: { type: String, default: '' },
    canEdit: { type: Boolean, default: true },
    // 对话历史由文档标签持有：切换标签再回来时消息不丢
    messages: { type: Array, default: () => [] }
  },
  emits: ['apply', 'close'],
  template: `
<aside class="doc-chat">
  <div class="doc-chat-head">
    <span>AI 对话</span>
    <span class="doc-chat-sub">{{ canEdit ? '可问答，也可让我改正文' : '问答模式' }}</span>
    <el-button text size="small" @click="$emit('close')">收起</el-button>
  </div>

  <div class="doc-chat-list" ref="list">
    <div v-if="!msgs.length" class="doc-chat-tip">
      <p>可以这样问：</p>
      <p>· 这份文档有没有漏掉的步骤？</p>
      <p>· 把第三节改写成三步操作清单</p>
      <p>· 全文把「nginx」统一成「Nginx」</p>
      <p class="faint">改写会给出完整新文档，点「应用到文档」才会生效</p>
    </div>

    <div v-for="(m, i) in msgs" :key="i" class="doc-chat-item" :class="'is-' + m.role">
      <div class="doc-chat-role">
        <span>{{ m.role === 'user' ? '我' : 'AI' }}</span>
        <!-- 重发放在用户消息上：模型被拒（high risk）或答偏时，人第一个反应就是「再问一次」 -->
        <el-button v-if="m.role === 'user'" text class="doc-chat-resend"
          :disabled="busy" @click="resend(i)">重发</el-button>
      </div>
      <div class="doc-chat-text md-body" v-html="msgHtml(m)"></div>
      <div v-if="m.replace" class="doc-chat-apply">
        <span>给出改写版本（{{ lineCount(m.replace) }} 行）</span>
        <el-button size="small" type="primary" @click="applyReplace(m)">应用到文档</el-button>
      </div>
    </div>

    <div v-if="busy" class="doc-chat-item is-assistant">
      <div class="doc-chat-role">AI</div>
      <div class="doc-chat-text faint">思考中…</div>
    </div>
  </div>

  <div class="doc-chat-input">
    <el-input ref="inputBox" v-model="input" type="textarea" :rows="3" resize="none" maxlength="20000"
      placeholder="输入问题或修改要求，Ctrl+Enter 发送 · 选中左侧内容可引用到对话" @keydown.ctrl.enter="send" />
    <div class="doc-chat-actions">
      <el-button v-if="msgs.length" text size="small" @click="clear">清空对话</el-button>
      <span class="doc-chat-hint" v-else></span>
      <el-button size="small" type="primary" :loading="busy" :disabled="busy || !input.trim()" @click="send">
        发送
      </el-button>
    </div>
  </div>
</aside>`,
  data() {
    return { input: '', busy: false, err: '', pendingQuotes: [] }
  },
  computed: {
    msgs() { return this.messages }
  },
  methods: {
    // appendQuote 由左侧文档页调用：输入框只塞一个短语（@第3-5行），
    // 真正的选区上下文存在 pendingQuotes 里，发送时拼进 prompt —— 输入框保持干净。
    appendQuote(ref) {
      const label = ref && ref.label ? String(ref.label).trim() : ''
      const block = ref && ref.block ? String(ref.block).trim() : ''
      if (!label || !block) return
      if (!this.pendingQuotes.some(q => q.label === label)) {
        this.pendingQuotes.push({ label, block })
      }
      const sep = this.input && !/\s$/.test(this.input) ? ' ' : ''
      this.input = this.input + sep + label + ' '
      this.$nextTick(() => {
        const box = this.$refs.inputBox
        if (box && box.focus) box.focus()
        const ta = box && (box.textarea || (box.$el && box.$el.querySelector('textarea')))
        if (ta && ta.setSelectionRange) {
          const n = ta.value.length
          ta.setSelectionRange(n, n)
        }
      })
    },
    // send 走 SSE：delta 累积到当前消息，结束时把 md-replace 围栏拆出来
    send() {
      const typed = this.input.trim()
      if (!typed || this.busy) return

      // 只有还留在输入框里的短语才带上下文：用户删掉 @第N行 就不再发送对应内容
      const used = this.pendingQuotes.filter(q => this.input.indexOf(q.label) >= 0)
      const prompt = used.length
        ? typed + '\n\n' + used.map(q => q.block).join('\n\n')
        : typed

      this.input = ''
      this.pendingQuotes = []
      this.doAsk(typed, prompt, this.msgs.slice())
    },
    // resend 重发某条用户消息：**丢弃它之后的对话**再问。
    // 不丢的话同一个问题会留下两份回答，历史上下文还会自相矛盾（模型看到两个答案）。
    resend(idx) {
      if (this.busy) return
      const m = this.msgs[idx]
      if (!m || m.role !== 'user') return
      // 只有「后面还有别的轮次」才需要确认：重发最后一轮不会丢任何对话，
      // 这里如果按 msgs.length 判断，连单轮问答都会被拦一次（每个问题都弹框=烦人）。
      const hasLaterTurn = this.msgs.slice(idx + 1).some(x => x.role === 'user')
      if (hasLaterTurn && !confirm('重发会丢弃这条之后的对话，继续？')) return
      const history = this.msgs.slice(0, idx)
      // 原地截断，不整体赋值：赋值换数组在某些时序下会和随后的 push 打起来
      // （实测量台里出现过「重发变追加」：2 条变 4 条）。
      this.msgs.splice(idx)
      // 用 prompt 而不是 text：text 是屏幕上那句干净的话，prompt 才带 @ 引用块的原文
      this.doAsk(m.text, m.prompt || m.text, history)
    },
    // doAsk 发一轮：shown 用于显示，prompt 是真正送给模型的内容（可能含引用块）
    doAsk(shown, prompt, history) {
      const sse = window.__INFRA_SSE__
      if (!sse) { ElMessage.error('流式通道不可用：请在桌面应用中运行'); return }

      this.msgs.push({ role: 'user', text: shown, prompt, body: null, replace: '' })
      const msg = { role: 'assistant', text: '', body: null, replace: '' }
      this.msgs.push(msg)
      const idx = this.msgs.length - 1
      this.busy = true
      this.err = ''
      this.$nextTick(this.scrollBottom)

      sse.post('/api/docs/chat', {
        path: this.path,
        content: this.content || '',
        // 历史同样用 prompt：上一轮带过的引用块不能丢，否则多轮改文档时模型会失去参照
        messages: history.map(m => ({ role: m.role, content: m.prompt || m.text })),
        prompt
      }, {
        onEvent: (type, data) => {
          let ev = {}
          try { ev = JSON.parse(data) } catch (e) { return }
          if (type === 'delta') {
            msg.text += (ev.text || '')
            this.scrollBottom()
            return
          }
          if (type === 'error') {
            this.err = ev.message || '对话失败'
            msg.text = msg.text || ('（失败：' + this.err + '）')
            return
          }
        },
        onEnd: () => {
          this.busy = false
          const m = this.msgs[idx]
          if (m) {
            const r = splitReplace(m.text)
            m.body = r.body
            m.replace = r.replace
          }
          this.scrollBottom()
        },
        onError: (e) => {
          this.busy = false
          const m = this.msgs[idx]
          if (m && !m.text) m.text = '（连接错误：' + ((e && e.message) || '未知') + '）'
        }
      })
    },
    msgHtml(m) {
      // 流式过程中 body 还没算出来，先按原文渲染（围栏会显示成代码块，结束时会收成按钮）
      const src = m.body != null ? m.body : m.text
      return window.renderMarkdown(src || '')
    },
    lineCount(s) {
      return String(s || '').split('\n').length
    },
    applyReplace(m) {
      this.$emit('apply', m.replace)
      m.replace = ''
      m.body = (m.body || '') + '\n\n> 已应用到左侧文档（确认后点「保存」或「另存为」）'
    },
    clear() {
      // messages 是父级标签持有的数组，原地清空而不是替换引用
      this.messages.splice(0, this.messages.length)
      this.pendingQuotes = []
      this.err = ''
    },
    scrollBottom() {
      this.$nextTick(() => {
        const el = this.$refs.list
        if (el) el.scrollTop = el.scrollHeight
      })
    }
  }
}

// splitReplace 把 AI 回复拆成「正文」与「改写全文」。
// 同时兼容未闭合的围栏（流式结束时模型偶尔会少写结尾的 ```）。
function splitReplace(text) {
  const s = String(text || '')
  const re = /```md-replace[^\n]*\n([\s\S]*?)```/
  const m = s.match(re)
  if (m) {
    return { body: s.replace(re, '').trim(), replace: m[1].replace(/\s+$/, '') }
  }
  // 未闭合：从围栏开始一直到结尾都当作改写内容
  const open = s.indexOf('```md-replace')
  if (open >= 0) {
    const after = s.slice(open).replace(/^```md-replace[^\n]*\n?/, '')
    return { body: s.slice(0, open).trim(), replace: after.replace(/```\s*$/, '').replace(/\s+$/, '') }
  }
  return { body: s, replace: '' }
}

// 挂给量台做单测（纯函数，不依赖 Vue）
window.DocsChatPanel.splitReplace = splitReplace
