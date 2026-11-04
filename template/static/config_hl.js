// config_hl.js 配置正文的「格式识别 + 排版 + 着色」（公开 window.ConfigHl）。
//
// 为什么单独一层：Nacos 的 type 字段经常是空的（很多人建配置只填 dataId 和正文），
// 界面既没法标注格式，也没法挑渲染方式。这里按 type → dataId 后缀的顺序判定格式，
// 再按格式美化（JSON 缩进、XML/HTML 重排）并逐行着色，调用方只拿 HTML 片段。
//
// 安全口径：所有输出都先转义再拼标签，唯一注入面是 esc()，务必保持「先转义、后加 span」。
window.ConfigHl = (function () {
  const ESC = { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }
  const esc = (s) => String(s == null ? '' : s).replace(/[&<>"]/g, (c) => ESC[c])

  // 格式表：label 是界面上标注的名字，ext 用于 dataId 后缀兜底
  const KINDS = {
    yaml: { label: 'YAML', ext: ['yaml', 'yml'] },
    properties: { label: 'Properties', ext: ['properties', 'props', 'conf', 'cfg', 'ini', 'env'] },
    json: { label: 'JSON', ext: ['json'] },
    xml: { label: 'XML', ext: ['xml', 'xsd', 'wsdl'] },
    html: { label: 'HTML', ext: ['html', 'htm'] },
    text: { label: 'Text', ext: [] }
  }
  // Nacos type 里出现的写法归一到上面的 kind（text 之外都按小写比对）
  const ALIAS = { yml: 'yaml', yaml: 'yaml', json: 'json', xml: 'xml', html: 'html', htm: 'html', properties: 'properties', props: 'properties', ini: 'properties', text: 'text', txt: 'text', plain: 'text' }

  // kind 判定格式：显式 type 优先，其次按 dataId 后缀，都认不出按纯文本
  function kind(dataId, type) {
    const t = String(type || '').trim().toLowerCase()
    if (ALIAS[t]) return ALIAS[t]
    const m = /\.([A-Za-z0-9]+)\s*$/.exec(String(dataId || '').trim())
    const ext = m ? m[1].toLowerCase() : ''
    if (!ext) return 'text'
    for (const k in KINDS) {
      if (KINDS[k].ext.indexOf(ext) >= 0) return k
    }
    return 'text'
  }

  function label(k) { return (KINDS[k] && KINDS[k].label) || (k ? String(k).toUpperCase() : 'Text') }

  // pretty 排版：JSON 重缩进、XML/HTML 按标签换行缩进；其余只归一换行与行尾空白。
  // 只有返回值确实变了，界面才值得给「原文 / 格式化」开关——所以这里不抛错，失败即原样返回。
  function pretty(text, k) {
    const src = String(text == null ? '' : text).replace(/\r\n?/g, '\n')
    if (!src.trim()) return src
    if (k === 'json') {
      try {
        return JSON.stringify(JSON.parse(src), null, 2)
      } catch (e) {
        return trimLines(src)
      }
    }
    if (k === 'xml' || k === 'html') return indentMarkup(src)
    return trimLines(src)
  }

  function trimLines(src) {
    return src.split('\n').map((l) => l.replace(/[ \t]+$/, '')).join('\n').replace(/^\n+/, '').replace(/\s+$/, '')
  }

  // indentMarkup 只按「标签之间」断行缩进，行内文本节点保持原样，
  // 避免把 <p>一段话</p> 这种内容拆得支离破碎。
  function indentMarkup(src) {
    const one = trimLines(src)
    if (!one) return one
    const chunks = one.replace(/>\s*</g, '>\n<').split('\n')
    const out = []
    let depth = 0
    for (const raw of chunks) {
      const line = raw.trim()
      if (!line) continue
      const isClose = /^<\//.test(line)
      const selfClose = /\/>$/.test(line) || /^<[!?]/.test(line)
      if (isClose) depth = Math.max(0, depth - 1)
      out.push('  '.repeat(depth) + line)
      if (!isClose && !selfClose && /^<([A-Za-z][\w:.\-]*)(\s[^>]*)?>$/.test(line)) depth += 1
    }
    return out.join('\n')
  }

  // ---------- 着色：逐行处理，行号由页面自己排 ----------

  // hlScalar 标量值整段上色：值是"一个整体"，不再往里抠数字 / 布尔。
  // 例如 connectionProperties: a\=true;b\=5000 里那个 true 属于值的一部分，
  // 按单词上色会把它染成布尔色，看上去像是两个字段。
  // 只有"整段就是一个布尔词"时才用布尔色，其余（数字、${...}、带分号的串）一律值色。
  const RE_BOOL_WORD = /^(?:true|false)$/i

  function hlScalar(v) {
    if (!v) return ''
    const word = v.trim()
    if (!word) return esc(v)
    if (!RE_BOOL_WORD.test(word)) return '<span class="cf-hl-val">' + esc(v) + '</span>'
    // 前后空白原样留在 span 外面，编辑态高亮层才能逐字符对齐 textarea
    const i = v.indexOf(word)
    return esc(v.slice(0, i)) + '<span class="cf-hl-bool">' + esc(word) + '</span>' + esc(v.slice(i + word.length))
  }

  const RE_JSON = /("(?:\\.|[^"\\])*")(\s*:)?|\b(-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?)\b|\b(true|false|null)\b/g

  function hlJson(line) {
    let out = ''
    let last = 0
    let m
    RE_JSON.lastIndex = 0
    while ((m = RE_JSON.exec(line)) !== null) {
      if (!m[0]) { RE_JSON.lastIndex += 1; continue }
      out += esc(line.slice(last, m.index))
      if (m[1] != null) {
        out += '<span class="cf-hl-' + (m[2] ? 'key' : 'str') + '">' + esc(m[1]) + '</span>' + esc(m[2] || '')
      } else if (m[3] != null) {
        out += '<span class="cf-hl-val">' + esc(m[0]) + '</span>'
      } else if (/^null$/i.test(m[0])) {
        out += '<span class="cf-hl-kw">' + esc(m[0]) + '</span>'
      } else {
        out += '<span class="cf-hl-bool">' + esc(m[0]) + '</span>'
      }
      last = m.index + m[0].length
    }
    return out + esc(line.slice(last))
  }

  // hlYaml 键: 值；行内 # 之后按注释（引号里的 # 会误判，配置里极少见，按字面处理）
  function hlYaml(line) {
    if (!line.trim()) return ''
    if (/^\s*#/.test(line)) return '<span class="cf-hl-com">' + esc(line) + '</span>'
    let body = line
    let com = ''
    const ci = line.search(/\s#/)
    if (ci > 0) { body = line.slice(0, ci); com = line.slice(ci) }
    let out = ''
    // (\s*) 必须显式吃下冒号后的空格再原样吐出：漏掉它每行会少一个字符，
    // 编辑态高亮层与 textarea 就此错位（表现为光标与前缀对不上）。
    const m = /^(\s*-\s+)?([^:#][^:]*?)(\s*:)(\s*)/.exec(body)
    if (m) {
      out = esc(m[1] || '') + '<span class="cf-hl-key">' + esc(m[2]) + '</span>' + esc(m[3]) + esc(m[4]) + hlScalar(body.slice(m[0].length))
    } else {
      out = hlScalar(body)
    }
    return out + (com ? '<span class="cf-hl-com">' + esc(com) + '</span>' : '')
  }

  // hlProps key=value（properties / ini / conf 一个写法）
  function hlProps(line) {
    if (!line.trim()) return ''
    if (/^\s*[#!]/.test(line)) return '<span class="cf-hl-com">' + esc(line) + '</span>'
    const m = /^(\s*)([^=:\s][^=:]*?)(\s*[=:]\s*)([\s\S]*)$/.exec(line)
    if (!m) return esc(line)
    return esc(m[1]) + '<span class="cf-hl-key">' + esc(m[2]) + '</span>' + esc(m[3]) + hlScalar(m[4])
  }

  const RE_TAG = /<!--[\s\S]*?-->|<!\[CDATA\[[\s\S]*?\]\]>|<\?[\s\S]*?\?>|<\/?[A-Za-z][\w:.\-]*(?:\s+[\w:.\-]+\s*=\s*(?:"[^"]*"|'[^']*'))*\s*\/?>/g

  function hlTag(tok) {
    const m = /^(<\/?)([A-Za-z][\w:.\-]*)([\s\S]*?)(\/?>)$/.exec(tok)
    if (!m) return esc(tok)
    let out = esc(m[1]) + '<span class="cf-hl-tag">' + esc(m[2]) + '</span>'
    const attrs = m[3]
    const re = /(\s+)([\w:.\-]+)(\s*=\s*)("[^"]*"|'[^']*')/g
    let last = 0
    let a
    while ((a = re.exec(attrs)) !== null) {
      out += esc(attrs.slice(last, a.index)) + esc(a[1]) +
        '<span class="cf-hl-attr">' + esc(a[2]) + '</span>' + esc(a[3]) +
        '<span class="cf-hl-str">' + esc(a[4]) + '</span>'
      last = a.index + a[0].length
    }
    return out + esc(attrs.slice(last)) + esc(m[4])
  }

  function hlMarkup(line) {
    let out = ''
    let last = 0
    let m
    RE_TAG.lastIndex = 0
    while ((m = RE_TAG.exec(line)) !== null) {
      if (!m[0]) { RE_TAG.lastIndex += 1; continue }
      out += esc(line.slice(last, m.index))
      const tok = m[0]
      out += /^<[!?]/.test(tok) ? '<span class="cf-hl-com">' + esc(tok) + '</span>' : hlTag(tok)
      last = m.index + tok.length
    }
    return out + esc(line.slice(last))
  }

  const RENDER = { json: hlJson, yaml: hlYaml, properties: hlProps, xml: hlMarkup, html: hlMarkup, text: esc }

  // renderLines 逐行高亮，返回 HTML 片段数组（与行号一一对应）。
  // 超大正文只转义不着色：几万行正则会把面板打开卡死，而配置一般是几 KB。
  function renderLines(text, k) {
    const s = String(text == null ? '' : text).replace(/\r\n?/g, '\n')
    if (!s) return ['']
    const lines = s.split('\n')
    if (s.length > 400000) return lines.map(esc)
    const fn = RENDER[k] || esc
    return lines.map(fn)
  }

  function render(text, k) { return renderLines(text, k).join('\n') }

  // 正文大小（界面标注用）：按 UTF-8 字节估，够用于「这条配置多大」的体感
  function sizeText(s) {
    const n = new TextEncoder().encode(String(s || '')).length
    if (n < 1024) return n + ' B'
    if (n < 1024 * 1024) return (n / 1024).toFixed(n < 10240 ? 1 : 0) + ' KB'
    return (n / 1024 / 1024).toFixed(1) + ' MB'
  }

  return { kind, label, pretty, render, renderLines, sizeText, esc }
})()
