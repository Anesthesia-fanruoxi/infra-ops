// markdown.js 极简 Markdown 渲染（共享）：主页的 AI 报告与文档速览都用它。
//
// 只覆盖实际会遇到的语法：标题、粗体/斜体、行内代码、链接、有序/无序列表（可嵌套）、
// 引用、分隔线、表格、``` 围栏代码块。不引第三方库（项目无 npm），
// **先转义再套标签**，杜绝注入；链接只认 http(s)。
// 围栏代码块输出 <div class="md-code"><button class="md-copy">复制</button>…，
// 复制按钮由使用方的事件代理处理（v-html 里的节点绑不了 Vue 事件）。
// escapeHtml 渲染前转义：AI 文本要经 v-html 插入，模型输出里的尖括号绝不能当 HTML 执行。
function escapeHtml(s) {
  return String(s == null ? '' : s)
    .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;').replace(/'/g, '&#39;')
}

// renderMd 极简 Markdown 渲染，只覆盖 AI 安全报告固定结构用到的语法：
//   标题（#~######）、粗体/斜体、行内代码 `x`、链接 [x](url)、无序/有序列表（含嵌套）、
//   引用 >、分隔线 ---、表格（| 列 |）、``` 围栏代码块。
// 不引第三方库（项目无 npm，vendor 只带必需件）；**先转义再套标签**，杜绝注入。
// 链接只认 http(s)，其余（javascript: 等）原样留在正文里，不给锚点。
// 围栏代码块输出 <div class="md-code"><button class="md-copy">复制</button><pre><code>…</code></pre></div>，
// 复制按钮由面板上的事件代理 onAiClick 处理——v-html 里的节点绑不了 Vue 事件。
function renderMd(md) {
  const fence = /```/
  // 行内代码先抠成占位符再跑粗斜体：代码里的孤立 *（端口通配 `*:` 之类）会和 ** 的星号
  // 错配，把 <code>/<strong> 撕开、漏出裸星号（用户实测报告样例复现）。
  // 斜体另加排除：`*:`/`*/` 开头的通配地址不当斜体起符——`*:9000 / *:24321` 这类
  // 平铺写法会被两两配对成假斜体（用户实测报告表格复现）。
  const inline = (s) => {
    const codes = []
    let t = escapeHtml(s).replace(/`([^`]+)`/g, (m, c) => {
      codes.push(c)
      return '\u0000' + (codes.length - 1) + '\u0000'
    })
    t = t
      .replace(/\[([^\]]+)\]\((https?:\/\/[^\s)]+)\)/g, '<a href="$2" target="_blank" rel="noopener noreferrer">$1</a>')
      .replace(/\*\*([^*]+)\*\*/g, '<strong>$1</strong>')
      .replace(/(^|[^\w*])\*(?![:/])([^*\s][^*]*?)\*/g, '$1<em>$2</em>')
    return t.replace(/\u0000(\d+)\u0000/g, (m, i) => '<code>' + codes[+i] + '</code>')
  }
  const out = []
  let inFence = false, buf = [], para = [], quote = [], tbl = []
  // 列表用栈支持嵌套（AI 报告常给「大项 + 子项」）：缩进更深开子列表、父 li 保持未闭合
  // 承载它；回到浅缩进逐层补 </li></ul>。liOpen = 当前最深列表里有未闭合的 li。
  const stack = []
  let liOpen = false
  const closeLists = () => {
    while (stack.length) {
      if (liOpen) { out.push('</li>'); liOpen = false }
      out.push('</' + stack.pop().kind + '>')
      if (stack.length) liOpen = true // 父层 li 还开着——它承载着刚闭合的子列表
    }
  }
  const flushPara = () => { if (para.length) { out.push('<p>' + inline(para.join(' ')) + '</p>'); para = [] } }
  const flushQuote = () => {
    if (!quote.length) return
    out.push('<blockquote>' + quote.map(l => '<p>' + inline(l) + '</p>').join('') + '</blockquote>')
    quote = []
  }
  const isTableRow = (l) => /^\s*\|.*\|\s*$/.test(l)
  // 表格切分：遵守 `\|` 转义（GFM 里单元格内的管道符要写成 \|——AI 输出实测到处在用，
  // 例如 `root\|0\|/bin/bash` 这种把冒号字段串进单元格的写法）；不处理会把一行切成 6 格。
  const tableCells = (l) => l.trim().replace(/^\||\|$/g, '')
    .replace(/\\\|/g, '\u0001').split('|')
    .map(c => c.trim().replace(/\u0001/g, '|'))
  // 表格：首行表头 + 第二行 |---| 分隔才算真表格；否则整块退回普通段落，不硬凑成表格
  const flushTable = () => {
    if (!tbl.length) return
    const rows = tbl.map(tableCells)
    const real = rows.length >= 2 && rows[1].every(c => /^:?-{2,}:?$/.test(c))
    if (real) {
      out.push('<table><thead><tr>' + rows[0].map(c => '<th>' + inline(c) + '</th>').join('') + '</tr></thead><tbody>' +
        rows.slice(2).map(r => '<tr>' + r.map(c => '<td>' + inline(c) + '</td>').join('') + '</tr>').join('') +
        '</tbody></table>')
    } else {
      for (const l of tbl) para.push(l.trim())
    }
    tbl = []
  }
  const flushBlocks = () => { flushTable(); flushPara(); closeLists(); flushQuote() }
  const flushFence = () => {
    out.push('<div class="md-code"><button type="button" class="md-copy">复制</button><pre><code>' +
      escapeHtml(buf.join('\n')) + '</code></pre></div>')
    buf = []
    inFence = false
  }
  // openLi 落位一个列表项：先收掉比它更深的层，再按「同层同类续项 / 更深开子列表 / 同层换类重开」处理。
  // num 是源文里的序号（ul 传 0）：开新 ol 时带 start，AI 的风险清单常被 **高/中/低** 标题
  // 打断成多段列表，不带 start 第二段会从 1 重新编号（用户实测：4-10 显示成 1-7）。
  const openLi = (kind, indent, num, text) => {
    while (stack.length && stack[stack.length - 1].indent > indent) {
      if (liOpen) { out.push('</li>'); liOpen = false }
      out.push('</' + stack.pop().kind + '>')
      if (stack.length) liOpen = true
    }
    const top = stack[stack.length - 1]
    if (!top || top.indent < indent) {
      out.push('<' + kind + (kind === 'ol' && num > 1 ? ' start="' + num + '"' : '') + '>')
      stack.push({ kind, indent })
      out.push('<li>' + inline(text)); liOpen = true
      return
    }
    if (top.kind === kind) {
      out.push('</li><li>' + inline(text))
      liOpen = true
      return
    }
    // 同缩进换列表类型：闭合旧列表后重试（回到父层开子列表，或顶格开新列表）
    if (liOpen) { out.push('</li>'); liOpen = false }
    out.push('</' + stack.pop().kind + '>')
    if (stack.length) liOpen = true
    openLi(kind, indent, num, text)
  }
  for (const raw of String(md == null ? '' : md).replace(/\r\n?/g, '\n').split('\n')) {
    const line = raw.replace(/\s+$/, '')
    if (inFence) {
      if (fence.test(line.trim())) flushFence(); else buf.push(line)
      continue
    }
    if (fence.test(line.trim())) { flushBlocks(); inFence = true; continue }
    if (!line.trim()) { flushBlocks(); continue }
    if (isTableRow(line)) { flushPara(); closeLists(); flushQuote(); tbl.push(line); continue }
    flushTable()
    const h = line.match(/^(#{1,6})\s+(.*)$/)
    if (h) {
      flushPara(); closeLists(); flushQuote()
      out.push('<h' + h[1].length + '>' + inline(h[2]) + '</h' + h[1].length + '>')
      continue
    }
    if (/^\s{0,3}([-*_])\s*(?:\1\s*){2,}$/.test(line)) {
      flushPara(); closeLists(); flushQuote()
      out.push('<hr>')
      continue
    }
    const q = line.match(/^\s*>\s?(.*)$/)
    if (q) {
      flushPara(); closeLists()
      if (q[1].trim()) quote.push(q[1])
      continue
    }
    const li = line.match(/^(\s*)([-*+]|\d+[.)])\s+(.*)$/)
    if (li) {
      flushPara(); flushQuote()
      openLi(/^\d/.test(li[2]) ? 'ol' : 'ul', li[1].length, parseInt(li[2], 10) || 0, li[3])
      continue
    }
    closeLists(); flushQuote()
    para.push(line.trim())
  }
  if (inFence) flushFence() // 流式未收完的围栏也按代码块渲染，免得半截内容退化成正文
  flushBlocks()
  return out.join('')
}

window.renderMarkdown = renderMd
window.escapeHtmlText = escapeHtml
