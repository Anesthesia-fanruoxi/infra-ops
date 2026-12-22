// K8s 容器工具：交互终端（exec）与容器文件浏览器（exec + /bin/sh）。
// 依赖：vendor/xterm.js、vendor/addon-fit.js；后端 /api/k8s/:id/exec/*、/:id/files*。
(function () {
  async function k8sCall(cluster, path, params, method, data) {
    const r = await window.api({
      url: '/k8s/' + cluster.id + path,
      method: method || 'get',
      data,
      params: Object.assign({}, params || {}, { rev: cluster.revision }),
      silent: true,
    })
    if (r && r.code) throw Error(r.message || '请求失败')
    return r ? r.data : null
  }

  function bytesToBase64(bytes) {
    let bin = ''
    const chunk = 0x8000
    for (let i = 0; i < bytes.length; i += chunk) {
      bin += String.fromCharCode.apply(null, bytes.subarray(i, i + chunk))
    }
    return btoa(bin)
  }

  function fmtSize(n) {
    if (n == null) return '—'
    if (n < 1024) return n + ' B'
    if (n < 1048576) return (n / 1024).toFixed(1) + ' KB'
    if (n < 1073741824) return (n / 1048576).toFixed(1) + ' MB'
    return (n / 1073741824).toFixed(2) + ' GB'
  }

  const containerTerminal = {
    props: ['cluster', 'pod', 'container'],
    emits: ['close'],
    data() {
      return { shell: 'auto', actualShell: '', state: '连接中', online: false, session: '', full: false }
    },
    mounted() {
      this._initTimer = setTimeout(() => this.init(), 0)
    },
    beforeUnmount() {
      clearTimeout(this._initTimer)
      clearTimeout(this._fitTimer)
      clearTimeout(this._rzTimer)
      if (this._ro) this._ro.disconnect()
      this.closeStream()
      if (this._term) { try { this._term.dispose() } catch (e) { /* */ } }
      this._term = null
    },
    methods: {
      init() {
        if (!this.$refs.term) { this._initTimer = setTimeout(() => this.init(), 50); return }
        if (!window.Terminal) { this.state = '终端组件未加载'; return }
        const term = new window.Terminal({
          cursorBlink: true,
          cursorStyle: 'block',
          fontSize: 13,
          fontFamily: 'Consolas, "Cascadia Mono", "Microsoft YaHei", monospace',
          lineHeight: 1.2,
          scrollback: 4000,
          convertEol: false,
          theme: {
            background: '#0b1626', foreground: '#d6e4fb', cursor: '#6ecbff',
            selectionBackground: '#2b4a78',
            black: '#0b1626', red: '#ff7a8a', green: '#6ee7a8', yellow: '#f6c177',
            blue: '#7aa2ff', magenta: '#c7a0ff', cyan: '#6ad9e6', white: '#d6e4fb',
            brightBlack: '#5b7194', brightRed: '#ff9aa6', brightGreen: '#8ff0bd',
            brightYellow: '#ffd58f', brightBlue: '#9dbaff', brightMagenta: '#d9bcff',
            brightCyan: '#8de8f0', brightWhite: '#f2f7ff',
          },
        })
        this._term = term
        if (window.FitAddon) {
          this._fit = new window.FitAddon.FitAddon()
          term.loadAddon(this._fit)
        }
        term.open(this.$refs.term)
        term.onData((data) => this.sendInput(data))
        term.onResize(({ cols, rows }) => this.resize(cols, rows))
        if (window.ResizeObserver) {
          this._ro = new ResizeObserver(() => this.fitTerm())
          this._ro.observe(this.$refs.wrap)
        }
        this._decoder = new TextDecoder('utf-8')
        this.connect()
        this.$nextTick(() => { this.fitTerm(); term.focus() })
      },
      onOpened() {
        this.fitTerm()
        if (this._term) this._term.focus()
      },
      fitTerm() {
        if (!this._fit) return
        try { this._fit.fit() } catch (e) { /* */ }
      },
      closeStream() {
        const es = this._es
        this._es = null
        if (es) { try { es.close() } catch (e) { /* */ } }
      },
      end(msg) {
        this.online = false
        this.session = ''
        this.state = msg || '已断开'
        this.closeStream()
      },
      connect() {
        this.closeStream()
        this.session = ''
        this.online = false
        this.state = '连接中'
        this.actualShell = ''
        this._inputChain = Promise.resolve()
        this._decoder = new TextDecoder('utf-8')
        if (this._term) {
          this._term.reset()
          this._term.clear()
        }
        const cols = (this._term && this._term.cols) || 80
        const rows = (this._term && this._term.rows) || 24
        const params = new URLSearchParams({
          rev: this.cluster.revision || '',
          ns: this.pod.metadata.namespace,
          pod: this.pod.metadata.name,
          container: this.container,
          shell: this.shell,
          cols: String(cols),
          rows: String(rows),
        })
        const url = '/api/k8s/' + this.cluster.id + '/exec/stream?' + params
        const es = Vue.markRaw(new EventSource(url))
        this._es = es
        const active = () => this._es === es
        es.addEventListener('connected', (e) => {
          if (!active()) return
          let data = {}
          try { data = JSON.parse(e.data) } catch (err) { /* */ }
          this.session = data.session || ''
          this.actualShell = data.shell || this.shell
          this.online = true
          this.state = '已连接'
          if (this._term) {
            this._term.writeln('\x1b[32m● 已连接到容器 ' + this.container + '（' + this.actualShell + '）\x1b[0m')
            this.fitTerm()
            this.resize(this._term.cols, this._term.rows)
            this._term.focus()
          }
        })
        es.addEventListener('output', (e) => {
          if (!active() || !this._term) return
          let b64 = ''
          try { b64 = JSON.parse(e.data) } catch (err) { return }
          try {
            const bin = atob(b64)
            const bytes = new Uint8Array(bin.length)
            for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i)
            this._term.write(this._decoder.decode(bytes, { stream: true }))
          } catch (err) { /* */ }
        })
        es.addEventListener('ended', () => this.end('会话已结束'))
        es.addEventListener('fault', (e) => {
          let msg = '连接失败'
          try { msg = JSON.parse(e.data) } catch (err) { /* */ }
          this.end(msg)
          if (this._term) this._term.writeln('\r\n\x1b[31m' + msg + '\x1b[0m')
        })
        es.onerror = () => {
          if (!active()) return
          this.end('连接已中断，可点击「重连」')
          if (this._term) this._term.writeln('\r\n\x1b[33m连接已中断\x1b[0m')
        }
      },
      sendInput(data) {
        if (!this.online || !this.session) return
        const bytes = new TextEncoder().encode(data)
        const b64 = bytesToBase64(bytes)
        const session = this.session
        // 串行发送，避免多个 axios 请求乱序导致按键错位
        this._inputChain = (this._inputChain || Promise.resolve()).then(() =>
          k8sCall(this.cluster, '/exec/input', {}, 'post', { session, data: b64 })
        ).catch((err) => {
          if (this.session === session && String((err && err.message) || '').includes('会话已结束')) this.end('会话已结束')
        })
      },
      resize(cols, rows) {
        if (!cols || !rows) return
        clearTimeout(this._rzTimer)
        this._rzTimer = setTimeout(() => {
          if (!this.session) return
          k8sCall(this.cluster, '/exec/resize', {}, 'post', { session: this.session, cols, rows }).catch(() => {})
        }, 80)
      },
      clearTerm() {
        if (this._term) this._term.clear()
      },
      toggleFull() {
        this.full = !this.full
        clearTimeout(this._fitTimer)
        this._fitTimer = setTimeout(() => this.fitTerm(), 240)
      },
    },
    template: `
    <el-drawer :model-value="true" append-to-body :size="full?'100%':'84%'" class="k8s-term-drawer" :with-header="false" :close-on-click-modal="false" @close="$emit('close')" @opened="onOpened">
      <div class="k8s-term">
        <header class="k8s-term-head">
          <span class="k8s-term-badge">TERMINAL</span>
          <div class="k8s-term-title"><strong>{{pod.metadata.name}}</strong><small>{{pod.metadata.namespace}} / {{container}} · {{cluster.name}}</small></div>
          <span class="k8s-term-state" :class="{ok:online}"><i></i>{{state}}</span>
          <div class="k8s-term-tools">
            <el-select v-model="shell" size="small" style="width:155px" @change="connect">
              <el-option label="自动（优先 bash）" value="auto"/>
              <el-option label="/bin/bash" value="/bin/bash"/>
              <el-option label="/bin/sh" value="/bin/sh"/>
              <el-option label="/bin/ash" value="/bin/ash"/>
              <el-option label="/bin/zsh" value="/bin/zsh"/>
            </el-select>
            <el-button size="small" @click="connect">重连</el-button>
            <el-button size="small" @click="clearTerm">清屏</el-button>
            <el-button size="small" @click="toggleFull">{{full?'退出全屏':'全屏'}}</el-button>
            <el-button size="small" type="primary" plain @click="$emit('close')">关闭</el-button>
          </div>
        </header>
        <div class="k8s-term-hint">容器交互终端（kubectl exec 等价）· 当前 Shell：{{actualShell||'自动探测中…'}} · 点击终端区域后输入 · 支持 Tab 补全、Ctrl+C、方向键与粘贴</div>
        <div ref="wrap" class="k8s-term-wrap"><div ref="term" class="k8s-term-xterm"></div></div>
      </div>
    </el-drawer>`,
  }

  const containerFiles = {
    props: ['cluster', 'pod', 'container'],
    emits: ['close'],
    data() {
      return {
        path: '/', pathInput: '/', entries: [], loading: false, error: '', filter: '', full: false,
        tree: { name: '/', path: '/', loaded: false, loading: false, expanded: true, children: [] },
        preview: null, uploading: false, uploadName: '',
        mkdirOpen: false, mkdirName: '', mkdirBusy: false,
        renameOpen: false, renameTarget: null, renameName: '', renameBusy: false,
      }
    },
    computed: {
      ns() { return this.pod.metadata.namespace },
      podName() { return this.pod.metadata.name },
      parent() {
        if (this.path === '/') return null
        const i = this.path.lastIndexOf('/')
        return i <= 0 ? '/' : this.path.slice(0, i)
      },
      visibleEntries() {
        const k = this.filter.trim().toLowerCase()
        if (!k) return this.entries
        return this.entries.filter((e) => e.name.toLowerCase().includes(k))
      },
      treeRows() {
        const rows = []
        const walk = (nodes, depth) => {
          for (const node of nodes || []) {
            rows.push({ node, depth })
            if (node.expanded && node.children && node.children.length) walk(node.children, depth + 1)
          }
        }
        walk([this.tree], 0)
        return rows
      },
    },
    mounted() { this.load().then(() => this.$nextTick(() => this.scrollTreeTo(this.path))) },
    methods: {
      fmtSize,
      rowClass({ row }) { return row.type === 'd' ? 'is-dir-row' : '' },
      fmtTime(t) {
        if (!t) return '—'
        const d = new Date(t * 1000)
        return isNaN(d.getTime()) ? '—' : d.toLocaleString()
      },
      mkTreeNode(e) { return { name: e.name, path: e.path, loaded: false, loading: false, expanded: false, children: [] } },
      findTreeNode(node, target) {
        if (!node) return null
        if (node.path === target) return node
        for (const child of node.children || []) {
          const hit = this.findTreeNode(child, target)
          if (hit) return hit
        }
        return null
      },
      applyTreeChildren(path, entries) {
        const node = this.findTreeNode(this.tree, path)
        if (!node) return
        const old = new Map((node.children || []).map((c) => [c.path, c]))
        node.children = (entries || []).filter((e) => e.type === 'd').map((e) => old.get(e.path) || this.mkTreeNode(e))
        node.loaded = true
        node.loading = false
      },
      async loadTreeNode(node) {
        if (!node || node.loading) return
        node.loading = true
        try {
          const r = await k8sCall(this.cluster, '/files', { ns: this.ns, pod: this.podName, container: this.container, path: node.path })
          this.applyTreeChildren(node.path, (r && r.entries) || [])
        } catch (e) {
          node.children = node.children || []
          node.loaded = true
        } finally {
          node.loading = false
        }
      },
      async toggleNode(node) {
        if (node.expanded) { node.expanded = false; return }
        node.expanded = true
        if (!node.loaded) await this.loadTreeNode(node)
      },
      selectTree(node) {
        if (this.path === node.path) {
          if (!node.expanded) node.expanded = true
          if (!node.loaded) this.loadTreeNode(node)
          return
        }
        node.expanded = true
        this.go(node.path)
      },
      async ensureTreePath(p) {
        const segs = String(p || '/').split('/').filter(Boolean)
        let node = this.tree
        if (!node.loaded) await this.loadTreeNode(node)
        let acc = ''
        for (let i = 0; i < segs.length; i++) {
          acc += '/' + segs[i]
          const child = (node.children || []).find((c) => c.path === acc)
          if (!child) break
          child.expanded = true
          node = child
          if (i < segs.length - 1 && !node.loaded) await this.loadTreeNode(node)
        }
      },
      scrollTreeTo() {
        this.$nextTick(() => {
          const box = this.$refs.treeBox
          const row = box && box.querySelector('.k8s-tree-row.on')
          if (row) row.scrollIntoView({ block: 'nearest' })
        })
      },
      async load() {
        this.loading = true
        this.error = ''
        try {
          const r = await k8sCall(this.cluster, '/files', { ns: this.ns, pod: this.podName, container: this.container, path: this.path })
          this.path = (r && r.path) || this.path
          this.pathInput = this.path
          this.entries = (r && r.entries) || []
          this.applyTreeChildren(this.path, this.entries)
        } catch (e) {
          this.error = (e && e.message) || '读取目录失败'
          this.entries = []
        } finally {
          this.loading = false
        }
      },
      async go(p) {
        this.path = p || '/'
        this.pathInput = this.path
        this.filter = ''
        await this.ensureTreePath(this.path)
        await this.load()
        this.$nextTick(() => this.scrollTreeTo(this.path))
      },
      goTypedPath() {
        let p = String(this.pathInput || '').trim()
        if (!p) { ElMessage.warning('请输入要进入的目录路径'); return }
        if (!p.startsWith('/')) p = '/' + p
        this.go(p)
      },
      onAddressPaste() {
        setTimeout(() => {
          const p = String(this.pathInput || '').trim()
          if (p && !p.includes('\n')) this.goTypedPath()
        }, 30)
      },
      openEntry(e) {
        if (e.type === 'd') { this.go(e.path); return }
        this.previewFile(e)
      },
      async previewFile(e) {
        this.preview = { name: e.name, path: e.path, loading: true, error: '', binary: false, truncated: false, size: null, content: '' }
        try {
          const r = await k8sCall(this.cluster, '/fileread', { ns: this.ns, pod: this.podName, container: this.container, path: e.path })
          this.preview = Object.assign({ name: e.name, path: e.path, loading: false }, r)
        } catch (err) {
          this.preview = Object.assign({ name: e.name, path: e.path, loading: false }, { error: (err && err.message) || '读取文件失败' })
        }
      },
      copyPreview() {
        if (!this.preview || !this.preview.content) return
        if (window.copyText) window.copyText(this.preview.content, '已复制文件内容')
      },
      async download(e) {
        try {
          const r = await window.api({
            url: '/k8s/' + this.cluster.id + '/file/stream',
            method: 'get',
            params: { rev: this.cluster.revision, ns: this.ns, pod: this.podName, container: this.container, path: e.path },
            responseType: 'blob',
            silent: true,
          })
          let blob = r
          if (blob && blob.type && blob.type.includes('json')) {
            let msg = '下载失败'
            try { const j = JSON.parse(await blob.text()); msg = j.message || msg } catch (err) { /* */ }
            throw Error(msg)
          }
          if (!(blob instanceof Blob)) throw Error('下载失败')
          const url = URL.createObjectURL(blob)
          const a = document.createElement('a')
          a.href = url; a.download = e.name; document.body.appendChild(a); a.click(); a.remove()
          URL.revokeObjectURL(url)
          ElMessage.success('已下载 ' + e.name)
        } catch (err) {
          ElMessage.error((err && err.message) || '下载失败')
        }
      },
      triggerUpload() {
        this.$refs.fileInput.value = ''
        this.$refs.fileInput.click()
      },
      async onUploadPicked(ev) {
        const file = ev.target.files && ev.target.files[0]
        if (!file) return
        if (file.size > 8 * 1024 * 1024) { ElMessage.warning('页面直传最大 8 MB，请使用终端在容器内下载/上传'); return }
        const exists = this.entries.some((x) => x.name === file.name && x.type !== 'd')
        if (exists) {
          try { await ElMessageBox.confirm('当前目录已存在 ' + file.name + '，确认覆盖？', '覆盖文件', { type: 'warning' }) }
          catch (err) { return }
        }
        this.uploading = true
        this.uploadName = file.name
        try {
          const buf = await file.arrayBuffer()
          const b64 = bytesToBase64(new Uint8Array(buf))
          const target = (this.path === '/' ? '' : this.path) + '/' + file.name
          await k8sCall(this.cluster, '/files/write', {}, 'post', { ns: this.ns, pod: this.podName, container: this.container, path: target, content: b64 })
          ElMessage.success('已上传 ' + file.name)
          this.load()
        } catch (err) {
          ElMessage.error((err && err.message) || '上传失败')
        } finally {
          this.uploading = false
          this.uploadName = ''
        }
      },
      openMkdir() { this.mkdirName = ''; this.mkdirOpen = true },
      async doMkdir() {
        const name = this.mkdirName.trim()
        if (!name || name === '.' || name === '..' || name.includes('/') || name.includes('\\')) { ElMessage.warning('请输入有效的目录名'); return }
        this.mkdirBusy = true
        try {
          const target = (this.path === '/' ? '' : this.path) + '/' + name
          await k8sCall(this.cluster, '/files/mkdir', {}, 'post', { ns: this.ns, pod: this.podName, container: this.container, path: target })
          this.mkdirOpen = false
          ElMessage.success('已创建目录 ' + name)
          this.load()
        } catch (err) { ElMessage.error((err && err.message) || '创建目录失败') }
        finally { this.mkdirBusy = false }
      },
      openRename(e) { this.renameTarget = e; this.renameName = e.name; this.renameOpen = true },
      async doRename() {
        if (!this.renameTarget) return
        const name = this.renameName.trim()
        if (!name || name === '.' || name === '..' || name.includes('/') || name.includes('\\')) { ElMessage.warning('请输入有效的新名称'); return }
        this.renameBusy = true
        try {
          await k8sCall(this.cluster, '/files/rename', {}, 'post', { ns: this.ns, pod: this.podName, container: this.container, path: this.renameTarget.path, name })
          this.renameOpen = false
          ElMessage.success('已重命名')
          this.load()
        } catch (err) { ElMessage.error((err && err.message) || '重命名失败') }
        finally { this.renameBusy = false }
      },
      remove(e) {
        ElMessageBox.confirm('确认删除 ' + e.path + ' ？' + (e.type === 'd' ? '目录将被递归删除！' : ''), '删除文件', { type: 'warning' }).then(async () => {
          try {
            await k8sCall(this.cluster, '/files/delete', {}, 'post', { ns: this.ns, pod: this.podName, container: this.container, path: e.path })
            ElMessage.success('已删除')
            this.load()
          } catch (err) { ElMessage.error((err && err.message) || '删除失败') }
        }).catch(() => {})
      },
    },
    template: `
    <el-drawer :model-value="true" append-to-body :size="full?'100%':'86%'" class="k8s-files-drawer" :with-header="false" :close-on-click-modal="false" @close="$emit('close')">
      <div class="k8s-files">
        <header class="k8s-files-head">
          <span class="k8s-files-badge">FILES</span>
          <div class="k8s-files-title"><strong>{{pod.metadata.name}}</strong><small>{{pod.metadata.namespace}} / {{container}} · 容器文件浏览器</small></div>
          <div class="k8s-files-tools">
            <el-button size="small" type="primary" :loading="uploading" @click="triggerUpload">{{uploading?('上传中…'):'上传文件'}}</el-button>
            <el-button size="small" @click="openMkdir">新建目录</el-button>
            <el-button size="small" @click="full=!full">{{full?'退出全屏':'全屏'}}</el-button>
            <el-button size="small" @click="$emit('close')">关闭</el-button>
          </div>
        </header>
        <div class="k8s-files-main">
          <aside class="k8s-files-side">
            <div class="k8s-files-side-head"><span>目录树</span><small>点击快速打开</small></div>
            <div ref="treeBox" class="k8s-tree">
              <div v-for="row in treeRows" :key="row.node.path" class="k8s-tree-row" :class="{on:row.node.path===path,loading:row.node.loading}" :style="{paddingLeft:(8+row.depth*14)+'px'}" :data-infra-tip="row.node.path" role="button" tabindex="0" @click="selectTree(row.node)" @keydown.enter.prevent="selectTree(row.node)">
                <button type="button" class="k8s-tree-arrow" :class="{open:row.node.expanded,empty:row.node.loaded&&(!row.node.children||!row.node.children.length)}" :aria-label="row.node.expanded?'收起':'展开'" @click.stop="toggleNode(row.node)">
                  <svg viewBox="0 0 12 12" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="m4 2.5 4 3.5-4 3.5"/></svg>
                </button>
                <span class="k8s-tree-folder"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linejoin="round" stroke-linecap="round"><path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"/><path d="M3 10h18"/></svg></span>
                <span class="k8s-tree-name">{{row.node.name}}</span>
                <span v-if="row.node.loading" class="k8s-tree-loading">…</span>
              </div>
            </div>
          </aside>
          <div class="k8s-files-content">
        <div class="k8s-files-bar">
          <div class="k8s-files-addr">
            <el-button size="small" :disabled="!parent" @click="parent&&go(parent)">↑ 上级</el-button>
            <el-input v-model="pathInput" placeholder="粘贴或输入容器内绝对路径，回车直接进入，例如 /var/log" clearable @keyup.enter="goTypedPath" @paste="onAddressPaste">
              <template #prefix><span class="k8s-files-addr-tag">PATH</span></template>
            </el-input>
            <el-button size="small" type="primary" @click="goTypedPath">进入</el-button>
          </div>
          <div class="k8s-files-navrow">
            <div class="k8s-files-filter">
              <el-input v-model="filter" size="small" clearable placeholder="过滤当前目录..." style="width:250px">
                <template #prefix>
                  <svg viewBox="0 0 24 24" width="14" height="14" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round"><circle cx="11" cy="11" r="7"/><path d="m20 20-3.2-3.2"/></svg>
                </template>
              </el-input>
              <span class="k8s-files-count">{{visibleEntries.length}} / {{entries.length}} 项</span>
              <el-button size="small" text @click="load">刷新</el-button>
            </div>
          </div>
        </div>
        <el-alert v-if="error" :title="error" type="error" :closable="false" show-icon style="margin:10px 16px 0"/>
        <div class="k8s-files-body" v-loading="loading">
          <el-table v-if="visibleEntries.length" :data="visibleEntries" size="small" class="k8s-files-table" @row-dblclick="openEntry" :row-class-name="rowClass">
            <el-table-column label="名称" min-width="300">
              <template #default="{row}">
                <button type="button" class="k8s-file-name" :class="{dir:row.type==='d'}" @click="openEntry(row)">
                  <span class="k8s-file-ico" :class="row.type==='d'?'dir':row.type">
                    <svg v-if="row.type==='d'" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linejoin="round" stroke-linecap="round"><path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"/><path d="M3 10h18"/></svg>
                    <svg v-else-if="row.type==='l'" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round"><path d="M10 13a5 5 0 0 0 7.5.5l3-3a5 5 0 0 0-7-7l-1.7 1.7"/><path d="M14 11a5 5 0 0 0-7.5-.5l-3 3a5 5 0 0 0 7 7l1.7-1.7"/></svg>
                    <svg v-else viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round"><path d="M14 3H7a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2V8z"/><path d="M14 3v5h5"/></svg>
                  </span>
                  <span class="k8s-file-label">{{row.name}}</span>
                  <small v-if="row.mode">{{row.mode}}</small>
                </button>
              </template>
            </el-table-column>
            <el-table-column label="大小" width="110"><template #default="{row}"><span class="k8s-mono">{{row.type==='d'?'—':fmtSize(row.size)}}</span></template></el-table-column>
            <el-table-column label="修改时间" width="175"><template #default="{row}"><span class="k8s-mono">{{fmtTime(row.mtime)}}</span></template></el-table-column>
            <el-table-column label="操作" width="235" fixed="right">
              <template #default="{row}">
                <el-button v-if="row.type==='d'" size="small" text type="primary" @click="openEntry(row)">打开</el-button>
                <template v-else>
                  <el-button size="small" text type="primary" @click="previewFile(row)">查看</el-button>
                  <el-button size="small" text type="primary" @click="download(row)">下载</el-button>
                </template>
                <el-button size="small" text @click="openRename(row)">重命名</el-button>
                <el-button size="small" text type="danger" @click="remove(row)">删除</el-button>
              </template>
            </el-table-column>
          </el-table>
          <el-empty v-else-if="!loading" :description="error?'无法读取目录':(filter.trim()?'没有匹配的目录或文件':'当前目录为空')"/>
        </div>
          </div>
        </div>
        <input ref="fileInput" type="file" style="display:none" @change="onUploadPicked"/>
      </div>
      <el-dialog v-model="mkdirOpen" title="新建目录" width="420px" append-to-body>
        <el-input v-model="mkdirName" placeholder="目录名" @keyup.enter="doMkdir"/>
        <template #footer><el-button @click="mkdirOpen=false">取消</el-button><el-button type="primary" :loading="mkdirBusy" @click="doMkdir">创建</el-button></template>
      </el-dialog>
      <el-dialog v-model="renameOpen" title="重命名" width="420px" append-to-body>
        <el-input v-model="renameName" placeholder="新名称" @keyup.enter="doRename"/>
        <template #footer><el-button @click="renameOpen=false">取消</el-button><el-button type="primary" :loading="renameBusy" @click="doRename">确定</el-button></template>
      </el-dialog>
      <el-dialog :model-value="!!preview" :title="preview?('文件预览 · '+preview.name):''" width="min(860px,92vw)" append-to-body class="k8s-file-preview" @close="preview=null">
        <div v-if="preview" class="k8s-preview" v-loading="preview.loading">
          <div class="k8s-preview-meta">
            <span class="k8s-preview-path">{{preview.path}}</span>
            <span v-if="preview.size!=null" class="k8s-mono">{{fmtSize(preview.size)}}</span>
            <el-tag v-if="preview.binary" size="small" type="warning">二进制</el-tag>
            <el-tag v-if="preview.truncated" size="small" type="warning">仅预览前 256 KB</el-tag>
            <el-button v-if="preview.content&&!preview.binary" size="small" @click="copyPreview">复制内容</el-button>
          </div>
          <el-alert v-if="preview.error" :title="preview.error" type="error" :closable="false"/>
          <div v-else-if="preview.binary" class="k8s-preview-binary">该文件是二进制文件，无法以文本方式预览，请下载后查看。</div>
          <pre v-else class="k8s-preview-content">{{preview.content}}</pre>
        </div>
      </el-dialog>
    </el-drawer>`,
  }

  window.K8sContainerTerminal = containerTerminal
  window.K8sContainerFiles = containerFiles
})()
