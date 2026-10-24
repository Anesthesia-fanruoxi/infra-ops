// MySQL 执行确认弹窗的「影响分析」渲染。
//
// 服务端在 need_confirm 响应里给出 impact：每条语句的动作 + 目标表规模 +
// 服务端在线 DDL 能力，结论已按数据量分好级。这里只负责把它拼成弹窗内容 ——
// 建空表只占一行，给百万行的表加字段则明确写出「执行期间不可写」与替代方案。
window.MySQLImpact = (function () {
  const SEV = {
    danger: { label: '高风险', type: 'error', title: '高风险操作 · 确认执行', cls: 'is-danger' },
    warning: { label: '需注意', type: 'warning', title: '请确认影响 · 确认执行', cls: 'is-warn' },
    notice: { label: '提示', type: 'info', title: '执行确认', cls: 'is-notice' },
    info: { label: '低风险', type: 'info', title: '执行确认', cls: 'is-info' }
  }

  function esc(s) {
    return String(s == null ? '' : s).replace(/[&<>"']/g, function (c) {
      return { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]
    })
  }

  // 服务端文案用反引号圈表名，这里转成 <code>；先转义再替换，避免表名里的尖括号注入
  function inline(s) {
    return esc(s).replace(/`([^`]+)`/g, '<code>$1</code>')
  }

  function actionLine(s) {
    const target = s.table ? (s.schema ? s.schema + '.' + s.table : s.table) : ''
    return esc(s.action_text || s.kind || '执行') + (target ? ' · ' + esc(target) : '')
  }

  // 表规模一行：只在真取到信息时显示，不然「0 行」会被误读成空表
  function metaLine(s) {
    const parts = []
    if (s.rows_known && s.table_exists) {
      const rows = Number(s.rows || 0)
      const text = rows >= 10000
        ? (rows >= 1e8 ? (rows / 1e8).toFixed(1) + ' 亿' : (rows / 1e4).toFixed(1) + ' 万')
        : String(rows)
      parts.push('约 ' + text + ' 行' + (s.rows_exact ? '' : '（估算）'))
      if (s.data_mb > 0) parts.push(s.data_mb >= 1024 ? (s.data_mb / 1024).toFixed(1) + ' GB' : Math.round(s.data_mb) + ' MB')
      if (s.engine) parts.push(s.engine)
    } else if (s.rows_known) {
      parts.push('表不存在')
    }
    return parts.join(' · ')
  }

  function statementBlock(s, total) {
    const sev = SEV[s.severity] || SEV.notice
    let html = '<div class="mysql-imp-item">'
    if (total > 1) html += '<div class="mysql-imp-idx">' + s.index + '. ' + actionLine(s) + '</div>'
    html += '<p class="mysql-imp-sum ' + sev.cls + '">' + inline(s.summary) + '</p>'
    const meta = metaLine(s)
    if (meta) html += '<div class="mysql-imp-meta">' + esc(meta) + '</div>'
    if (s.notes && s.notes.length) {
      html += '<ul class="mysql-imp-notes">'
        + s.notes.map(function (n) { return '<li>' + inline(n) + '</li>' }).join('')
        + '</ul>'
    }
    if (s.suggestion) html += '<p class="mysql-imp-sug">建议：' + inline(s.suggestion) + '</p>'
    return html + '</div>'
  }

  // build 把 need_confirm 的响应拼成 { title, type, html }；没有 impact 时返回 null，
  // 调用方回落到旧的简版文案（旧版本服务端 / 分析未启用时不至于弹空框）。
  function build(d) {
    const im = d && d.impact
    if (!im || !im.statements || !im.statements.length) return null
    const sev = SEV[im.severity] || SEV.notice
    const read = d.mode !== 'write'
    const list = im.statements
    // 单语句时头部只放目标表：动作名在正文的第一句里已经有了，重复两遍看着像没改完
    const first = list[0]
    const headTarget = list.length > 1
      ? '共 ' + list.length + ' 条语句'
      : (first.table ? (first.schema ? first.schema + '.' : '') + first.table : (first.action_text || ''))
    let html = '<div class="mysql-imp">'
    html += '<div class="mysql-imp-head"><span class="mysql-imp-sev ' + sev.cls + '">' + sev.label + '</span>'
      + '<span class="mysql-imp-kinds">' + esc(headTarget) + '</span></div>'
    // 元信息读取失败的说明放在最前：它是整体性的（比如连不上库），不属于最后一条语句
    if (im.fact_note) html += '<p class="mysql-imp-fact">' + esc(im.fact_note) + '</p>'
    list.forEach(function (s) { html += statementBlock(s, list.length) })
    if (read) {
      html += '<p class="mysql-imp-mode">当前连接处于<b>只读模式</b>，本次确认只放行这一条，模式保持不变；需要连续写入请切换到可写模式。</p>'
    }
    html += '</div>'
    return {
      title: read ? '只读模式 · 本次放行' : sev.title,
      type: read ? 'error' : sev.type,
      html: html
    }
  }

  return { build: build }
})()
