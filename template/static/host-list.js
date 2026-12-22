// 主机展示：优先使用最新台账名，部署改名后巡检快照可能仍是旧值。
// 统一走这两个助手，部署 / 套件 / 概览 / 安全等勾选区与主机管理同口径。
window.hostInfo = (row) => {
  if (!row || !row.info_json || row.info_json === '{}') return null
  try {
    return typeof row.info_json === 'string' ? JSON.parse(row.info_json) : row.info_json
  } catch (e) { return null }
}
window.hostDisplayName = (row) => {
  if (!row) return ''
  const hn = window.hostInfo(row)?.hostname
  const fromProbe = hn && String(hn).trim()
  return String(row.name || '').trim() || fromProbe || String(row.ip || '')
}
window.hostMatchesKeyword = (row, kw) => {
  const k = String(kw || '').toLowerCase().trim()
  if (!k) return true
  return String(window.hostDisplayName(row)).toLowerCase().includes(k)
    || String(window.hostInfo(row)?.hostname || '').toLowerCase().includes(k)
    || String(row?.ip || '').toLowerCase().includes(k)
    || String(row?.tag || '').toLowerCase().includes(k)
}

// 主机排序比较器：展示名字典序（忽略大小写）；IP 按数值八位组比较，非法段排最后
window.cmpHostName = (a, b) => {
  const x = String(window.hostDisplayName(a) || a?.name || '').toLowerCase()
  const y = String(window.hostDisplayName(b) || b?.name || '').toLowerCase()
  if (x === y) return (a?.id || 0) - (b?.id || 0)
  return x < y ? -1 : 1
}
window.cmpHostIP = (a, b) => {
  const pa = String(a?.ip || '').trim().split('.')
  const pb = String(b?.ip || '').trim().split('.')
  const octet = s => (/^\d+$/.test(s) && +s < 256) ? +s : 999
  for (let i = 0; i < 4; i++) {
    const d = octet(pa[i] ?? '') - octet(pb[i] ?? '')
    if (d) return d
  }
  return (a?.id || 0) - (b?.id || 0)
}
