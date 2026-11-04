// config_diff.js 发布前的行级对比（公开 window.ConfigDiff）。
//
// 配置发布是最容易手滑的操作：少一个缩进、漏一行，客户端立马读到坏配置。
// 所以改完先给一份"改了什么"的清单，而不是直接弹一句"确认发布？"。
//
// 性能：先裁掉公共前/后缀，只对中间变化区做 LCS；展示层折叠连续相同行（变更前后各留 3 行）。
window.ConfigDiff = (function () {
  const CTX = 3

  function splitLines(text) {
    // 末尾换行不产生多余的一行，避免"最后一行为空"被当成删除
    const s = String(text == null ? '' : text).replace(/\r\n?/g, '\n')
    return s === '' ? [] : s.split('\n')
  }

  // lcsDiff 中间变化区的行级 diff，再把相邻的删除块/新增块配对成"修改"
  function lcsDiff(oldLines, newLines) {
    const m = oldLines.length
    const n = newLines.length
    const dp = []
    for (let i = 0; i <= m; i++) dp[i] = new Uint16Array(n + 1)
    for (let i = 1; i <= m; i++) {
      for (let j = 1; j <= n; j++) {
        dp[i][j] = oldLines[i - 1] === newLines[j - 1]
          ? dp[i - 1][j - 1] + 1
          : Math.max(dp[i - 1][j], dp[i][j - 1])
      }
    }
    const stats = { added: 0, removed: 0, modified: 0 }
    const stack = []
    let oi = m
    let ni = n
    while (oi > 0 || ni > 0) {
      if (oi > 0 && ni > 0 && oldLines[oi - 1] === newLines[ni - 1]) {
        stack.push({ type: 'same', oldText: oldLines[oi - 1], newText: newLines[ni - 1], oldLn: oi, newLn: ni })
        oi--; ni--
      } else if (ni > 0 && (oi === 0 || dp[oi][ni - 1] >= dp[oi - 1][ni])) {
        stack.push({ type: 'added', oldText: '', newText: newLines[ni - 1], oldLn: '', newLn: ni })
        stats.added++
        ni--
      } else {
        stack.push({ type: 'removed', oldText: oldLines[oi - 1], newText: '', oldLn: oi, newLn: '' })
        stats.removed++
        oi--
      }
    }
    stack.reverse()

    const rows = []
    let i = 0
    while (i < stack.length) {
      if (stack[i].type === 'same') { rows.push(stack[i++]); continue }
      const removedBlock = []
      while (i < stack.length && stack[i].type === 'removed') { removedBlock.push(stack[i]); i++ }
      const addedBlock = []
      while (i < stack.length && stack[i].type === 'added') { addedBlock.push(stack[i]); i++ }
      if (removedBlock.length && addedBlock.length) {
        const pair = Math.min(removedBlock.length, addedBlock.length)
        for (let p = 0; p < pair; p++) {
          rows.push({
            type: 'modified',
            oldText: removedBlock[p].oldText, newText: addedBlock[p].newText,
            oldLn: removedBlock[p].oldLn, newLn: addedBlock[p].newLn
          })
          stats.modified++
          stats.removed--
          stats.added--
        }
        for (let p = pair; p < removedBlock.length; p++) rows.push(removedBlock[p])
        for (let p = pair; p < addedBlock.length; p++) rows.push(addedBlock[p])
      } else {
        rows.push(...removedBlock, ...addedBlock)
      }
    }
    return { rows, stats }
  }

  // simpleDiff 超大变化区退化成逐行比对：LCS 是 O(m×n)，几万行会把界面卡死
  function simpleDiff(oldLines, newLines) {
    const rows = []
    const stats = { added: 0, removed: 0, modified: 0 }
    const maxLen = Math.max(oldLines.length, newLines.length)
    for (let i = 0; i < maxLen; i++) {
      const o = i < oldLines.length ? oldLines[i] : null
      const nw = i < newLines.length ? newLines[i] : null
      if (o === null) {
        rows.push({ type: 'added', oldText: '', newText: nw, oldLn: '', newLn: i + 1 })
        stats.added++
      } else if (nw === null) {
        rows.push({ type: 'removed', oldText: o, newText: '', oldLn: i + 1, newLn: '' })
        stats.removed++
      } else if (o === nw) {
        rows.push({ type: 'same', oldText: o, newText: nw, oldLn: i + 1, newLn: i + 1 })
      } else {
        rows.push({ type: 'modified', oldText: o, newText: nw, oldLn: i + 1, newLn: i + 1 })
        stats.modified++
      }
    }
    return { rows, stats }
  }

  // collapseSameRows 折叠连续相同行：变更前后各留 CTX 行上下文
  function collapseSameRows(rows) {
    const keep = new Array(rows.length).fill(false)
    for (let i = 0; i < rows.length; i++) {
      if (rows[i].type === 'same') continue
      const lo = Math.max(0, i - CTX)
      const hi = Math.min(rows.length - 1, i + CTX)
      for (let j = lo; j <= hi; j++) keep[j] = true
    }
    const out = []
    let i = 0
    while (i < rows.length) {
      if (keep[i]) { out.push(rows[i]); i++; continue }
      let j = i
      while (j < rows.length && !keep[j]) j++
      out.push({ type: 'fold', count: j - i })
      i = j
    }
    return out
  }

  function compute(oldText, newText) {
    const oldLines = splitLines(oldText)
    const newLines = splitLines(newText)

    let start = 0
    const minLen = Math.min(oldLines.length, newLines.length)
    while (start < minLen && oldLines[start] === newLines[start]) start++

    let oldEnd = oldLines.length
    let newEnd = newLines.length
    while (oldEnd > start && newEnd > start && oldLines[oldEnd - 1] === newLines[newEnd - 1]) {
      oldEnd--
      newEnd--
    }

    const stats = { added: 0, removed: 0, modified: 0 }
    const rows = []
    for (let i = 0; i < start; i++) {
      rows.push({ type: 'same', oldText: oldLines[i], newText: newLines[i], oldLn: i + 1, newLn: i + 1 })
    }
    const midOld = oldLines.slice(start, oldEnd)
    const midNew = newLines.slice(start, newEnd)
    const mid = Math.max(midOld.length, midNew.length) > 1500
      ? simpleDiff(midOld, midNew)
      : lcsDiff(midOld, midNew)
    stats.added += mid.stats.added
    stats.removed += mid.stats.removed
    stats.modified += mid.stats.modified
    mid.rows.forEach((r) => {
      if (r.oldLn !== '') r.oldLn += start
      if (r.newLn !== '') r.newLn += start
      rows.push(r)
    })
    for (let i = oldEnd; i < oldLines.length; i++) {
      const j = i - oldEnd + newEnd
      rows.push({ type: 'same', oldText: oldLines[i], newText: newLines[j], oldLn: i + 1, newLn: j + 1 })
    }
    return { rows: collapseSameRows(rows), stats: stats }
  }

  return { compute }
})()
