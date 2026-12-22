window.TemplatesPage = {
  props: ['page', 'versionData'],
  template: `
<div class="tpl-page">
  <section class="tpl-hero">
    <div class="tpl-hero-grid"></div>
    <div class="tpl-hero-glow"></div>
    <div class="tpl-hero-content">
      <span class="tpl-eyebrow">DEPLOY TEMPLATES</span>
      <h1>部署模板</h1>
      <p>管理可复用的 Shell 部署脚本与变量声明</p>
    </div>
    <div class="tpl-hero-stats">
      <div class="tpl-hero-stat"><span class="tpl-hero-stat-val">{{list.length}}</span><span class="tpl-hero-stat-lbl">模板总数</span></div>
      <div class="tpl-hero-stat"><span class="tpl-hero-stat-val">{{builtinCount}}</span><span class="tpl-hero-stat-lbl">内置模板</span></div>
    </div>
  </section>

  <div class="page-card tpl-panel">
    <div class="card-header tpl-panel-head">
      <div class="tpl-head-left">
        <span class="title">模板列表</span>
        <div class="tpl-search">
          <el-input v-model="keyword" placeholder="搜索模板名称…" size="small" clearable style="width:220px">
            <template #prefix><svg viewBox="0 0 24 24" width="14" height="14" fill="currentColor"><path d="M23.6 22.2l-6.2-6.2a9.6 9.6 0 1 0-1.4 1.4l6.2 6.2 1.4-1.4zM2 10a8 8 0 1 1 16 0 8 8 0 0 1-16 0z"/></svg></template>
          </el-input>
        </div>
        <div class="tpl-cats">
          <button class="tpl-filter-tab" :class="{active: activeCat==='全部'}" @click="activeCat='全部'">全部</button>
          <button v-for="c in categories" :key="c" class="tpl-filter-tab" :class="{active: activeCat===c}" @click="activeCat=c">{{c}}</button>
        </div>
      </div>
      <div class="tpl-toolbar">
        <div class="tpl-view-switch">
          <button class="view-btn" :class="{active: mode==='card'}" @click="setMode('card')">卡片</button>
          <button class="view-btn" :class="{active: mode==='table'}" @click="setMode('table')">表格</button>
        </div>
        <el-button type="primary" @click="openDialog(null)">新增模板</el-button>
      </div>
    </div>

    <div class="tpl-body">
    <!-- 表格视图 -->
    <template v-if="mode==='table'">
      <el-table :data="filtered" style="width:100%" v-loading="loading" class="tpl-table">
        <el-table-column label="模板名称" min-width="180">
          <template #default="{row}"><span style="font-weight:600">{{row.name}}</span><el-tag v-if="row.is_builtin" size="small" type="info" style="margin-left:8px">内置</el-tag><el-tag v-if="row.target==='k8s'" size="small" type="primary" effect="plain" style="margin-left:6px">K8s</el-tag></template>
        </el-table-column>
        <el-table-column label="分类" width="120">
          <template #default="{row}">
            <span class="tpl-cat-badge">{{row.category || '未分类'}}</span>
            <div v-if="(row.tags||[]).length" class="tpl-table-tags"><span v-for="tg in row.tags" :key="tg" class="tpl-meta-chip tag">{{tg}}</span></div>
          </template>
        </el-table-column>
        <el-table-column label="描述" min-width="200">
          <template #default="{row}"><span style="color:var(--text-sub);font-size:12.5px">{{row.description || '-'}}</span></template>
        </el-table-column>
        <el-table-column label="变量" width="70" align="center">
          <template #default="{row}"><span class="mono">{{(row.variables||[]).length}}</span></template>
        </el-table-column>
        <el-table-column label="更新时间" width="170">
          <template #default="{row}"><span class="mono" style="font-size:12px;color:var(--text-faint)">{{formatTime(row.updated_at)}}</span></template>
        </el-table-column>
        <el-table-column label="" width="220" fixed="right">
          <template #default="{row}"><div class="ops-cell">
            <el-button size="small" text @click="openView(row)">查看</el-button>
            <el-button v-if="row.is_builtin" size="small" text @click="duplicate(row)">另存为副本</el-button>
            <template v-else>
              <el-button size="small" text @click="openDialog(row)">编辑</el-button>
              <el-button size="small" text type="danger" @click="delTemplate(row)">删除</el-button>
            </template>
          </div></template>
        </el-table-column>
      </el-table>
      <div v-if="!loading && !filtered.length" class="empty-state tpl-empty">
        <strong>暂无适配的模板</strong><span>换个分类或搜索关键词，或点击「新增模板」创建</span>
      </div>
    </template>

    <!-- 卡片视图：平铺展示 -->
    <template v-else>
      <div class="tpl-card-grid">
        <div v-for="t in filtered" :key="t.id" class="tpl-card" @click="openView(t)">
          <div class="tpl-card-head">
            <strong class="tpl-card-name" :data-infra-value="t.name">{{t.name}}</strong>
            <div class="tpl-card-badges">
              <span v-if="t.target==='k8s'" class="tpl-badge k8s" data-infra-tip="在 K8s 控制面生成清单并 apply">K8s</span>
              <span v-if="t.is_builtin" class="tpl-badge builtin">内置</span>
              <span v-else class="tpl-badge custom">自定义</span>
              <span class="tpl-badge cat" :data-infra-tip="'分类：' + (t.category || '未分类')">{{t.category || '未分类'}}</span>
            </div>
          </div>
          <div class="tpl-card-desc">{{t.description || '暂无描述'}}</div>
          <div class="tpl-card-meta">
            <span v-for="tg in (t.tags||[])" :key="tg" class="tpl-meta-chip tag">{{tg}}</span>
            <span v-if="(t.variables||[]).length" class="tpl-meta-chip">变量 {{(t.variables||[]).length}}</span>
            <span v-if="(t.services||[]).filter(s=>s&&s.web).length" class="tpl-meta-chip svc">Web 服务</span>
          </div>
          <div class="tpl-card-ops" @click.stop>
            <el-button size="small" text @click="openView(t)">查看</el-button>
            <el-button v-if="t.is_builtin" size="small" text @click="duplicate(t)">另存副本</el-button>
            <template v-else>
              <el-button size="small" text @click="openDialog(t)">编辑</el-button>
              <el-button size="small" text type="danger" @click="delTemplate(t)">删除</el-button>
            </template>
          </div>
        </div>
      </div>
      <div v-if="!loading && !filtered.length" class="empty-state tpl-empty">
        <strong>暂无适配的模板</strong><span>换个分类或搜索关键词，或点击「新增模板」创建</span>
      </div>
    </template>
    </div>
  </div>

  <!-- 查看 / 编辑弹窗 -->
  <el-dialog v-model="dlgVisible" :title="dlgTitle" class="tpl-dlg tpl-dlg-view" :close-on-click-modal="viewMode">
    <div v-if="viewMode && editing.is_builtin" class="tpl-view-hint">
      <svg viewBox="0 0 16 16" width="13" height="13" fill="currentColor"><path d="M8 15A7 7 0 1 1 8 1a7 7 0 0 1 0 14zm0 1A8 8 0 1 0 8 0a8 8 0 0 0 0 16z"/><path d="m8.93 6.588-2.29.287-.082.38.45.083c.294.07.352.176.288.469l-.738 3.468c-.194.897.105 1.319.808 1.319.545 0 1.178-.252 1.465-.598l.088-.416c-.2.176-.492.246-.686.246-.275 0-.375-.193-.304-.533L8.93 6.588zM9 4.5a1 1 0 1 1-2 0 1 1 0 0 1 2 0z"/></svg>
      <span>内置模板为只读，可另存为副本后修改</span>
    </div>
    <el-form :model="editing" label-position="top" ref="editFormRef" :rules="formRules" class="tpl-form-view">
      <div class="tpl-left-col">
      <div class="form-grid">
        <el-form-item label="模板名称" prop="name" required>
          <el-input v-model="editing.name" placeholder="如：nginx_reload" :disabled="viewMode" />
        </el-form-item>
        <el-form-item label="执行目标">
          <el-select v-model="editing.target" :disabled="viewMode" style="width:100%">
            <el-option label="主机（Docker / 二进制）" value="host" />
            <el-option label="K8s 集群（控制面生成清单并 apply）" value="k8s" />
          </el-select>
        </el-form-item>
        <el-form-item label="功能分类">
          <el-select v-model="editing.category" :disabled="viewMode" placeholder="选择分类" style="width:100%" filterable allow-create>
            <el-option v-for="c in categoryOptions" :key="c" :label="c" :value="c" />
          </el-select>
        </el-form-item>
        <el-form-item label="类型标签">
          <el-select v-model="editing.tags" :disabled="viewMode" multiple filterable allow-create default-first-option placeholder="如：关系型/缓存/时序/搜索（可自定义，卡片小徽标）" style="width:100%">
            <el-option v-for="tg in tagOptions" :key="tg" :label="tg" :value="tg" />
          </el-select>
        </el-form-item>
        <el-form-item label="描述" class="span-2">
          <div v-if="viewMode" class="tpl-desc-view">{{ editing.description || '暂无描述' }}</div>
          <el-input v-else v-model="editing.description" placeholder="简要说明模板用途；如脚本依赖 Docker 等环境，请在此注明" />
        </el-form-item>
      </div>

      <!-- 变量声明表 -->
      <el-form-item label="变量声明" class="tpl-fld-vars">
        <div class="tpl-var-table">
          <div class="tpl-var-head"><span>变量名</span><span>标签</span><span>默认值</span><span>必填</span><span v-if="!viewMode"></span></div>
          <div v-for="(v, i) in editing.variables" :key="i" class="tpl-var-row">
            <el-input v-model="v.name" size="small" placeholder="var_name" :disabled="viewMode" />
            <el-input v-model="v.label" size="small" placeholder="显示标签" :disabled="viewMode" />
            <el-input v-model="v.default" size="small" placeholder="默认值" :disabled="viewMode" />
            <el-switch v-model="v.required" size="small" :disabled="viewMode" />
            <el-button v-if="!viewMode" text type="danger" size="small" @click="editing.variables.splice(i,1)">
              <svg viewBox="0 0 16 16" width="14" height="14" fill="currentColor"><path d="M5.5 5.5A.5.5 0 0 1 6 6v6a.5.5 0 0 1-1 0V6a.5.5 0 0 1 .5-.5zm2.5 0a.5.5 0 0 1 .5.5v6a.5.5 0 0 1-1 0V6a.5.5 0 0 1 .5-.5zm3 .5a.5.5 0 0 0-1 0v6a.5.5 0 0 0 1 0V6z"/><path fill-rule="evenodd" d="M14.5 3a1 1 0 0 1-1 1H13v9a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V4h-.5a1 1 0 0 1-1-1V2a1 1 0 0 1 1-1H5.5l1-1h3l1 1h2.5a1 1 0 0 1 1 1v1zM4.118 4L4 4.059V13a1 1 0 0 0 1 1h6a1 1 0 0 0 1-1V4.059L11.882 4H4.118zM2.5 3V2h11v1h-11z"/></svg>
            </el-button>
          </div>
          <el-button v-if="!viewMode" size="small" @click="addVar" class="tpl-add-var">+ 添加变量</el-button>
        </div>
      </el-form-item>

      <!-- 自定义配置声明表：声明哪些配置文件可在部署时被用户整体覆盖 -->
      <el-form-item label="自定义配置（可选）" class="tpl-fld-cfgs">
        <div class="tpl-var-table tpl-cfg-table">
          <div class="tpl-var-head tpl-cfg-head"><span>标识 key</span><span>展示名</span><span>目标文件路径</span><span>部署时提示</span><span>必填</span><span v-if="!viewMode"></span></div>
          <div v-for="(c, i) in editing.configs" :key="i" class="tpl-var-row tpl-cfg-row">
            <el-input v-model="c.key" size="small" placeholder="nginx_conf" :disabled="viewMode" />
            <el-input v-model="c.label" size="small" placeholder="主配置文件 nginx.conf" :disabled="viewMode" />
            <el-input v-model="c.file" size="small" placeholder="/usr/local/openresty/nginx/conf/nginx.conf" :disabled="viewMode" />
            <el-input v-model="c.hint" size="small" placeholder="留空则用默认配置；粘贴完整内容将整体覆盖此文件" :disabled="viewMode" />
            <el-switch v-model="c.required" size="small" :disabled="viewMode" />
            <el-button v-if="!viewMode" text type="danger" size="small" @click="editing.configs.splice(i,1)">
              <svg viewBox="0 0 16 16" width="14" height="14" fill="currentColor"><path d="M5.5 5.5A.5.5 0 0 1 6 6v6a.5.5 0 0 1-1 0V6a.5.5 0 0 1 .5-.5zm2.5 0a.5.5 0 0 1 .5.5v6a.5.5 0 0 1-1 0V6a.5.5 0 0 1 .5-.5zm3 .5a.5.5 0 0 0-1 0v6a.5.5 0 0 0 1 0V6z"/><path fill-rule="evenodd" d="M14.5 3a1 1 0 0 1-1 1H13v9a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V4h-.5a1 1 0 0 1-1-1V2a1 1 0 0 1 1-1H5.5l1-1h3l1 1h2.5a1 1 0 0 1 1 1v1zM4.118 4L4 4.059V13a1 1 0 0 0 1 1h6a1 1 0 0 0 1-1V4.059L11.882 4H4.118zM2.5 3V2h11v1h-11z"/></svg>
            </el-button>
          </div>
          <el-button v-if="!viewMode" size="small" @click="addConfig" class="tpl-add-var">+ 添加自定义配置</el-button>
          <div v-if="!viewMode && editing.configs.length" class="tpl-cfg-note">
            声明后请在脚本中用锚点包裹对应配置的默认写入块，部署时若提供了自定义内容将整体替换该块：
            <code># __DEPLOY_CONF__ key</code> … <code># __DEPLOY_CONF_END__ key</code>
          </div>
        </div>
      </el-form-item>
      </div>

      <!-- 脚本区 -->
      <el-form-item label="脚本内容" prop="script" class="tpl-script-item">
        <div class="shell-wrap">
          <div v-if="viewMode" class="shell-bar">
            <div class="shell-bar-dots"><span></span><span></span><span></span></div>
            <span class="shell-bar-title">部署脚本</span>
            <span class="shell-bar-meta">{{lineCount}} 行 · {{(editing.variables||[]).length}} 个变量</span>
          </div>
          <pre v-if="viewMode" class="shell-box shell-pre" v-html="highlightedHtml"></pre>
          <template v-else>
            <div class="shell-edit">
              <div class="shell-gutter" aria-hidden="true">
                <div class="shell-gutter-inner" :style="{ transform: 'translateY(' + (-gutterScroll) + 'px)' }">
                  <div v-for="i in lineCount" :key="i" class="shell-gutter-line" :class="{ err: warningLines.has(i) }">{{i}}</div>
                </div>
              </div>
              <textarea class="shell-box shell-textarea shell-edit-text" v-model="editing.script" @scroll="onScriptScroll" wrap="off" spellcheck="false" placeholder="# 支持 {{var_name}} 占位符，变量须在上方声明&#10;#!/bin/bash&#10;echo 'Deploying to {{target}}...'"></textarea>
            </div>
          </template>
        </div>
        <div v-if="!viewMode && scriptWarnings.length" class="tpl-script-warn">
          <svg viewBox="0 0 16 16" width="13" height="13" fill="currentColor"><path d="M8.982 1.566a1.13 1.13 0 0 0-1.96 0L.165 13.233c-.457.778.091 1.767.98 1.767h13.713c.889 0 1.438-.99.98-1.767L8.982 1.566zM8 5c.535 0 .954.462.9.995l-.35 3.507a.552.552 0 0 1-1.1 0L7.1 5.995A.905.905 0 0 1 8 5zm.002 6a1 1 0 1 1 0 2 1 1 0 0 1 0-2z"/></svg>
          <span v-for="(w,i) in scriptWarnings" :key="i">{{w}}</span>
        </div>
      </el-form-item>
    </el-form>
    <template #footer>
      <!-- 只读模式 -->
      <template v-if="viewMode">
        <el-button @click="dlgVisible=false">关闭</el-button>
        <el-button v-if="editing.is_builtin" @click="dlgVisible=false;duplicate(editing)">另存为副本</el-button>
        <el-button v-else type="primary" @click="viewMode=false">编辑</el-button>
      </template>
      <!-- 编辑 / 新增模式 -->
      <template v-else>
        <el-button @click="dlgVisible=false">取消</el-button>
        <el-button type="primary" :loading="saving" @click="saveTemplate">保存</el-button>
      </template>
    </template>
  </el-dialog>
</div>`,

  data() {
    return {
      list: [], loading: false, saving: false, dlgVisible: false, viewMode: false,
      gutterScroll: 0,
      mode: localStorage.getItem('tpl-view-mode') || 'card',
      activeCat: '全部',
      keyword: '',
      categoryOptions: ['系统', '工具', '数据库', '消息队列', '配置注册中心', '对象存储', '监控', '可视化', 'Web·网关', '其他'],
      tagOptions: ['关系型', '文档型', '缓存', 'KV', '时序', '搜索', '分析', 'OLAP', '对象存储', '向量', '监控', '消息'],
      editing: { name: '', description: '', category: '其他', target: 'host', tags: [], script: '', variables: [], requires: [], configs: [] },
      formRules: {
        name: [{ required: true, message: '请输入模板名称', trigger: 'blur' }],
        script: [{ required: true, message: '请输入脚本内容', trigger: 'blur' }]
      }
    }
  },
  computed: {
    builtinCount() { return this.list.filter(t => t.is_builtin).length },
    categories() {
      const s = new Set(this.list.map(t => t.category || '未分类').filter(Boolean))
      // 按 categoryOptions 预设顺序输出存在的分类，「其他」固定排末尾，保证筛选顺序稳定
      const want = [...this.categoryOptions]
      if (s.has('其他') || s.has('')) want.push('其他')
      return want.filter(c => s.has(c))
    },
    filtered() {
      const q = (this.keyword || '').toUpperCase()
      return this.list.filter(t => {
        if (this.activeCat !== '全部' && (t.category || '未分类') !== this.activeCat) return false
        if (q && !(t.name || '').toUpperCase().includes(q)) return false
        return true
      })
    },
    dlgTitle() {
      if (this.viewMode) return '查看模板'
      return this.editing.id ? '编辑模板' : '新增模板'
    },
    scriptWarnings() {
      // 平台注入的内置占位符（{{__ip}}/{{n}}/{{__seq}} 等），无需在 variables 声明
      const builtin = new Set(['__ip','__ip_last','__name','__seq','HostID','ip','ip_last','n','n_last'])
      const vars = new Set(this.editing.variables.map(v => v.name).filter(Boolean))
      const placeholders = [...(this.editing.script || '').matchAll(/\{\{(\w+)\}\}/g)].map(m => m[1])
      const undeclared = [...new Set(placeholders)].filter(p => !vars.has(p) && !builtin.has(p))
      return undeclared.map(p => '未声明的占位符: {{' + p + '}}')
    },
    warningLines() {
      const builtin = new Set(['__ip','__ip_last','__name','__seq','HostID','ip','ip_last','n','n_last'])
      const vars = new Set(this.editing.variables.map(v => v.name).filter(Boolean))
      const out = new Set()
      ;(this.editing.script || '').split('\n').forEach((ln, i) => {
        const ps = [...ln.matchAll(/\{\{(\w+)\}\}/g)].map(m => m[1])
        if (ps.some(p => !vars.has(p) && !builtin.has(p))) out.add(i + 1)
      })
      return out
    },
    highlightedHtml() {
      if (!this.viewMode) return ''
      return this.highlightShell(this.editing.script || '')
    },
    lineCount() {
      return (this.editing.script || '').split('\n').length
    }
  },
  mounted() { this.load() },
  methods: {
    setMode(m) { this.mode = m; localStorage.setItem('tpl-view-mode', m) },
    // 编辑时行号 gutter 跟随 textarea 纵向滚动
    onScriptScroll(e) { this.gutterScroll = e.target.scrollTop },
    // 轻量 shell 语法高亮（查看模式），输出 HTML，配合暗色护眼主题
    highlightShell(src) {
      const esc = s => s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
      const KW = new Set(['if','then','else','elif','fi','for','while','until','do','done','case','esac','in','function','select','break','continue','return','exit','echo','printf','read','readonly','local','declare','typeset','export','unset','set','shift','source','trap','wait'])
      let out = '', i = 0, lineStart = true
      const n = src.length
      const span = (cls, t) => { out += '<span class="shk-' + cls + '">' + t + '</span>' }
      while (i < n) {
        const c = src[i], nx = src[i + 1]
        if (c === '#') {
          if (lineStart && nx === '!') { // shebang
            let j = i + 2; while (j < n && src[j] !== '\n') j++
            span('shebang', esc(src.slice(i, j))); i = j; lineStart = false; continue
          }
          let j = src.indexOf('\n', i); if (j < 0) j = n
          span('comment', esc(src.slice(i, j))); i = j; continue
        }
        if (c === "'" || c === '"') {
          let j = i + 1; while (j < n && src[j] !== c) j++
          j++
          span('string', esc(src.slice(i, j))); i = j; continue
        }
        if (c === '{' && nx === '{') { // 平台模板变量 {{var}}
          const j = src.indexOf('}}', i + 2)
          if (j >= 0) { span('ph', esc(src.slice(i, j + 2))); i = j + 2; continue }
        }
        if (c === '$' && nx && /[A-Za-z_{]/.test(nx)) {
          let j = i + 1
          if (src[j] === '{') { j++; while (j < n && src[j] !== '}') j++; if (j < n) j++ }
          else while (j < n && /\w/.test(src[j])) j++
          span('var', esc(src.slice(i, j))); i = j; continue
        }
        if (/[A-Za-z_]/.test(c)) {
          let j = i; while (j < n && /\w/.test(src[j])) j++
          const w = src.slice(i, j)
          if (KW.has(w)) span('kw', esc(w)); else out += esc(w)
          i = j; continue
        }
        if (/\d/.test(c)) {
          let j = i; while (j < n && /[\w.]/.test(src[j])) j++
          span('num', esc(src.slice(i, j))); i = j; continue
        }
        if (c === '\n') { lineStart = true } else if (!/[\s\t]/.test(c)) { lineStart = false }
        out += esc(c); i++
      }
      return out
    },
    async load() {
      this.loading = true
      try {
        const r = await api.get('/deploy/templates')
        if (r.code === 0) this.list = r.data || []
      } catch (e) { /* */ } finally { this.loading = false }
    },
    formatTime(t) {
      if (!t) return '-'
      const d = new Date(t.replace(' ', 'T'))
      return d.getFullYear() + '-' + String(d.getMonth()+1).padStart(2,'0') + '-' + String(d.getDate()).padStart(2,'0') + ' ' + String(d.getHours()).padStart(2,'0') + ':' + String(d.getMinutes()).padStart(2,'0')
    },
    openDialog(row) {
      this.viewMode = false
      if (row) {
        this.editing = { ...row, target: row.target || 'host', tags: [...(row.tags || [])], variables: (row.variables || []).map(v => ({...v})), requires: (row.requires || []).map(d => ({...d})), configs: (row.configs || []).map(c => ({...c})) }
      } else {
        this.editing = { name: '', description: '', category: '其他', target: 'host', tags: [], script: '', variables: [], requires: [], configs: [] }
      }
      this.dlgVisible = true
    },
    openView(row) {
      this.viewMode = true
      this.editing = { ...row, target: row.target || 'host', tags: [...(row.tags || [])], variables: (row.variables || []).map(v => ({...v})), requires: (row.requires || []).map(d => ({...d})), configs: (row.configs || []).map(c => ({...c})) }
      this.dlgVisible = true
    },
    addVar() { this.editing.variables.push({ name: '', label: '', default: '', required: false }) },
    addConfig() { this.editing.configs.push({ key: '', label: '', file: '', hint: '', required: false }) },
    async saveTemplate() {
      if (!this.editing.name?.trim()) { ElMessage.warning('请输入模板名称'); return }
      if (!this.editing.script?.trim()) { ElMessage.warning('请输入脚本内容'); return }
      if (this.scriptWarnings.length) { ElMessage.warning('请先处理脚本中未声明的占位符'); return }
      for (const v of this.editing.variables) {
        if (!v.name || !/^[a-zA-Z_][a-zA-Z0-9_]*$/.test(v.name)) { ElMessage.warning('变量名 "' + (v.name||'') + '" 不合法'); return }
      }
      for (let i = 0; i < this.editing.requires.length; i++) {
        if (!this.editing.requires[i].check || /\r|\n/.test(this.editing.requires[i].check)) { ElMessage.warning('第 ' + (i+1) + ' 条依赖检查的命令不合法（须为单行）'); return }
      }
      for (let i = 0; i < this.editing.configs.length; i++) {
        const c = this.editing.configs[i]
        if (!c.key || !/^[a-z0-9_]+$/i.test(c.key)) { ElMessage.warning('第 ' + (i+1) + ' 条自定义配置的 key 不合法（仅限字母/数字/下划线）'); return }
        const begin = '# __DEPLOY_CONF__ ' + c.key, end = '# __DEPLOY_CONF_END__ ' + c.key
        if (!this.editing.script.includes(begin) || !this.editing.script.includes(end)) {
          ElMessage.warning('自定义配置 "' + c.key + '" 未在脚本中找到锚点，请用 ' + begin + ' 与 ' + end + ' 包裹其默认写入块'); return
        }
      }
      this.saving = true
      try {
        const body = { name: this.editing.name, description: this.editing.description, category: this.editing.category, target: this.editing.target || 'host', tags: this.editing.tags, script: this.editing.script, variables: this.editing.variables, requires: this.editing.requires, configs: this.editing.configs }
        if (this.editing.id) { await api.put('/deploy/templates/' + this.editing.id, body) }
        else { await api.post('/deploy/templates', body) }
        ElMessage.success('保存成功'); this.dlgVisible = false; this.load()
      } catch (e) { ElMessage.error(e.response?.data?.message || '保存失败') } finally { this.saving = false }
    },
    delTemplate(row) {
      ElMessageBox.confirm('确认删除模板「' + row.name + '」？', '提示', { type: 'warning' }).then(async () => {
        try {
          const r = await api.delete('/deploy/templates/' + row.id)
          if (r.code === 0) { ElMessage.success('已删除'); this.load() }
          else ElMessage.error(r.message || '删除失败')
        } catch (e) { ElMessage.error(e.response?.data?.message || '删除失败') }
      }).catch(() => {})
    },
    async duplicate(row) {
      const body = { name: row.name + ' (副本)', description: row.description, category: row.category || '其他', target: row.target || 'host', tags: [...(row.tags || [])], script: row.script, variables: (row.variables || []).map(v => ({...v})), requires: (row.requires || []).map(d => ({...d})), configs: (row.configs || []).map(c => ({...c})) }
      try {
        await api.post('/deploy/templates', body)
        ElMessage.success('已创建副本'); this.load()
      } catch (e) { ElMessage.error(e.response?.data?.message || '复制失败') }
    }
  }
}
