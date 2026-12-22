(() => {
  const cssVar = (name, fallback) => {
    try {
      const v = getComputedStyle(document.documentElement).getPropertyValue(name).trim()
      return v || fallback
    } catch { return fallback }
  }

  const finite = v => {
    if (v === null || v === undefined || v === '') return null
    const n = Number(v)
    return Number.isFinite(n) ? n : null
  }
  const num = (v, digits = 1) => {
    const n = finite(v)
    if (n === null) return '—'
    if(digits>0 && n!==0 && Math.abs(n)<10**-digits) return (n<0?'>-':'<')+10**-digits
    return n.toLocaleString('zh-CN', { maximumFractionDigits: digits, minimumFractionDigits: 0 })
  }
  const pct = (v, digits = 1) => {
    const n = finite(v)
    return n === null ? '—' : num(n,digits) + '%'
  }
  const bytes = (v, digits = 2) => {
    let n = finite(v)
    if (n === null) return '—'
    const neg = n < 0
    if (neg) n = -n
    const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB']
    let i = 0
    while (n >= 1024 && i < units.length - 1) { n /= 1024; i++ }
    const text = num(n,digits) + ' ' + units[i]
    return neg ? '-' + text : text
  }
  const rate = (v, digits = 2) => {
    const b = bytes(v, digits)
    return b === '—' ? b : b + '/s'
  }
  const cores = (v) => {
    const n = finite(v)
    if (n === null) return '—'
    return n!==0 && Math.abs(n)<1 ? num(n*1000,2)+' 毫核' : num(n,2)+' 核'
  }
  const millicores = (v) => {
    const n = finite(v)
    if (n === null) return '—'
    return Math.abs(n)>=1000 ? cores(n/1000) : num(n,2)+' 毫核'
  }
  const fmtUnit = (v, unit = '', digits = 1) => {
    const n = finite(v)
    if (n === null) return '—'
    switch (unit) {
      case '%': return pct(n,digits)
      case 'B/s': return rate(n)
      case 'm': return millicores(n)
      case 'MiB': return bytes(n*2**20)
      case 'GiB': return bytes(n*2**30)
      case 'ms': return Math.abs(n)>=1000 ? num(n/1000,2)+' 秒' : num(n,2)+' ms'
      case 'B':
      case 'bytes': return bytes(n)
      case 'cores': return cores(n)
      case 's': return duration(n)
      case '天': return num(n,1) + ' 天'
      case '次': return num(n, 0) + ' 次'
      default: return num(n, 2) + (unit ? ' ' + unit : '')
    }
  }
  const formatAxis = (v, unit) => {
    const n = finite(v)
    if (n === null) return ''
    if(n===0)return '0'
    return fmtUnit(n,unit,2)
  }
  const time = (v) => {
    if (!v) return '—'
    const d = typeof v === 'number' ? new Date(v * 1000) : new Date(v)
    if (Number.isNaN(d.getTime())) return '—'
    return d.toLocaleString('zh-CN', { hour12: false })
  }
  const timeShort = (sec) => {
    const d = new Date(sec * 1000)
    if (Number.isNaN(d.getTime())) return '—'
    const p = x => String(x).padStart(2, '0')
    return d.getFullYear() + '-' + p(d.getMonth() + 1) + '-' + p(d.getDate()) + ' ' + p(d.getHours()) + ':' + p(d.getMinutes())
  }
  const duration = (sec) => {
    const n = finite(sec)
    if (n === null || n < 0) return '—'
    if(n>0&&n<1)return num(n*1000,2)+' ms'
    const s = Math.floor(n)
    if (s < 60) return s + ' 秒'
    if (s < 3600) return Math.floor(s / 60) + ' 分 ' + (s % 60) + ' 秒'
    if (s < 86400) return Math.floor(s / 3600) + ' 小时 ' + Math.floor((s % 3600) / 60) + ' 分'
    return Math.floor(s / 86400) + ' 天 ' + Math.floor((s % 86400) / 3600) + ' 小时'
  }
  const severityLabel = s => ({ critical: '严重', warning: '警告', info: '提示' }[s] || s || '未知')
  const severityTone = s => ({ critical: 'bad', warning: 'warn', info: 'info' }[s] || 'idle')
  const stateLabel = s => ({ firing: '触发中', active: '触发中', resolved: '已恢复', silenced: '已静默', inhibited: '已抑制', pending: '待触发' }[s] || s || '未知')
  const stateTone = s => ({ firing: 'bad', active: 'bad', resolved: 'ok', silenced: 'idle', inhibited: 'idle', pending: 'warn' }[s] || 'idle')
  const toneClass = (value) => {
    const n = finite(value)
    if (n === null) return 'idle'
    if (n >= 90) return 'bad'
    if (n >= 75) return 'warn'
    return 'ok'
  }
  const objectFromLabels = (labels = {}) => {
    if (labels.pod) return (labels.namespace ? labels.namespace + '/' : '') + labels.pod + (labels.container ? '/' + labels.container : '')
    if (labels.persistentvolumeclaim) return (labels.namespace ? labels.namespace + '/' : '') + labels.persistentvolumeclaim
    for (const k of ['deployment', 'statefulset', 'daemonset']) {
      if (labels[k]) return (labels.namespace ? labels.namespace + '/' : '') + labels[k]
    }
    if (labels.node) return labels.node
    if (labels.job) return labels.job + (labels.instance ? ' / ' + labels.instance : '')
    return labels.namespace || '集群'
  }

  window.KubeMonitorUtil = {
    finite, num, pct, bytes, rate, cores, millicores, fmtUnit, formatAxis, time, timeShort, duration,
    severityLabel, severityTone, stateLabel, stateTone, toneClass, objectFromLabels, cssVar,
  }

  const seriesColors = () => [
    cssVar('--brand', '#2F6BFF'),
    cssVar('--ok', '#16A34A'),
    cssVar('--warn', '#D97706'),
    cssVar('--danger', '#DC2626'),
    cssVar('--purple', '#7C3AED'),
    '#0EA5E9',
    '#EC4899',
  ]

  const lineProps = {
    series: { type: Array, default: () => [] },
    unit: { type: String, default: '' },
    height: { type: [Number, String], default: 220 },
    threshold: { type: Number, default: null },
    thresholdLabel: { type: String, default: '' },
    showLegend: { type: Boolean, default: true },
    minY: { type: Number, default: null },
    maxY: { type: Number, default: null },
  }

  window.KubeLineChart = {
    props: lineProps,
    data: () => ({ chart: null, resize: null }),
    computed: {
      normalized() {
        return (this.series || []).map((s, idx) => {
          const points = []
          for (const pair of s.values || []) {
            if (!Array.isArray(pair) || pair.length < 2) continue
            const ts = finite(pair[0])
            const val = finite(pair[1])
            if (ts === null || val === null) continue
            points.push([Math.round(ts * 1000), val])
          }
          points.sort((a, b) => a[0] - b[0])
          return { name: s.name || '系列 ' + (idx + 1), color: s.color || null, points }
        }).filter(s => s.points.length > 0)
      },
      hasData() { return this.normalized.length > 0 },
      hasThreshold() { return finite(this.threshold) !== null },
    },
    watch: {
      normalized: { handler() { this.paint() }, deep: true },
      unit() { this.paint() },
      threshold() { this.paint() },
    },
    mounted() {
      this.chart = Vue.markRaw(echarts.init(this.$refs.el, null, { renderer: 'svg' }))
      this.resize = new ResizeObserver(() => { if (this.chart) this.chart.resize() })
      this.resize.observe(this.$refs.el)
      this.paint()
    },
    beforeUnmount() {
      if (this.resize) this.resize.disconnect()
      if (this.chart) this.chart.dispose()
      this.chart = null
    },
    methods: {
      axisLabel(sec) {
        return timeShort(sec)
      },
      paint() {
        if (!this.chart) return
        const palette = seriesColors()
        const list = this.normalized
        if (!list.length) {
          this.chart.clear()
          return
        }
        const all = list.flatMap(s => s.points)
        const span = all.length ? (all[all.length - 1][0] - all[0][0]) / 1000 : 3600
        const fmtTime = (val) => {
          const d = new Date(val)
          if (Number.isNaN(d.getTime())) return ''
          const p = x => String(x).padStart(2, '0')
          if (span <= 6 * 3600) return p(d.getHours()) + ':' + p(d.getMinutes())
          if (span <= 3 * 86400) return p(d.getMonth() + 1) + '-' + p(d.getDate()) + ' ' + p(d.getHours()) + ':' + p(d.getMinutes())
          return p(d.getMonth() + 1) + '-' + p(d.getDate())
        }
        const dataSeries = list.map((s, i) => {
          const color = s.color || palette[i % palette.length]
          return {
            type: 'line',
            name: s.name,
            data: s.points,
            smooth: false,
            showSymbol: s.points.length === 1,
            symbolSize: 5,
            lineStyle: { width: 2, color },
            itemStyle: { color },
            areaStyle: list.length === 1 ? { opacity: 0.08, color } : undefined,
            markLine: list.length === 1 && this.hasThreshold ? {
              silent: true, symbol: 'none',
              lineStyle: { color: cssVar('--warn', '#D97706'), type: 'dashed' },
              label: { formatter: this.thresholdLabel || ('阈值 ' + fmtUnit(this.threshold, this.unit)), fontSize: 10 },
              data: [{ yAxis: this.threshold }],
            } : undefined,
          }
        })
        this.chart.setOption({
          animation: false,
          color: palette,
          grid: { top: list.length > 1 && this.showLegend ? 34 : 16, left: 8, right: 18, bottom: 4, containLabel: true },
          legend: list.length > 1 && this.showLegend ? { top: 0, type: 'scroll', textStyle: { fontSize: 11, color: cssVar('--text-sub', '#6B7280') }, itemWidth: 14, itemHeight: 8 } : undefined,
          tooltip: {
            trigger: 'axis',
            confine: true,
            valueFormatter: v => v === null || v === undefined ? '—' : fmtUnit(v, this.unit),
            textStyle: { fontSize: 12 },
          },
          xAxis: {
            type: 'time',
            splitNumber: 4,
            axisLabel: { fontSize: 10, color: cssVar('--text-faint', '#9CA3AF'), formatter: fmtTime, hideOverlap: true },
            axisLine: { lineStyle: { color: cssVar('--border', '#E5E7EB') } },
            splitLine: { show: false },
          },
          yAxis: {
            type: 'value',
            min: this.minY === null ? undefined : this.minY,
            max: this.maxY === null ? undefined : this.maxY,
            splitNumber: 3,
            axisLabel: { fontSize: 10, color: cssVar('--text-faint', '#9CA3AF'), formatter: v => formatAxis(v, this.unit) },
            splitLine: { lineStyle: { color: cssVar('--border', '#E5E7EB'), opacity: 0.65 } },
          },
          series: dataSeries,
        }, true)
      },
    },
    template: `<div class="kmon-chart">
      <div v-show="hasData" ref="el" class="kmon-chart-canvas" :style="{ height: (typeof height === 'number' ? height + 'px' : height) }"></div>
      <div v-if="!hasData" class="kmon-chart-empty">暂无采样数据</div>
    </div>`,
  }

  window.KubeBarChart = {
    props: {
      categories: { type: Array, default: () => [] },
      series: { type: Array, default: () => [] },
      unit: { type: String, default: '' },
      height: { type: [Number, String], default: 220 },
    },
    data: () => ({ chart: null, resize: null }),
    computed: {
      hasData() {
        return (this.categories || []).length > 0 && (this.series || []).some(s => (s.data || []).some(v => finite(v) !== null))
      },
    },
    watch: {
      categories: { handler() { this.paint() }, deep: true },
      series: { handler() { this.paint() }, deep: true },
      unit() { this.paint() },
    },
    mounted() {
      this.chart = Vue.markRaw(echarts.init(this.$refs.el, null, { renderer: 'svg' }))
      this.resize = new ResizeObserver(() => { if (this.chart) this.chart.resize() })
      this.resize.observe(this.$refs.el)
      this.paint()
    },
    beforeUnmount() {
      if (this.resize) this.resize.disconnect()
      if (this.chart) this.chart.dispose()
      this.chart = null
    },
    methods: {
      paint() {
        if (!this.chart) return
        if (!this.hasData) { this.chart.clear(); return }
        const palette = seriesColors()
        this.chart.setOption({
          animation: false,
          color: palette,
          grid: { top: 32, left: 8, right: 16, bottom: 4, containLabel: true },
          legend: { top: 0, textStyle: { fontSize: 11, color: cssVar('--text-sub', '#6B7280') }, itemWidth: 14, itemHeight: 8 },
          tooltip: {
            trigger: 'axis', confine: true,
            valueFormatter: v => v === null || v === undefined ? '—' : fmtUnit(v, this.unit),
          },
          xAxis: {
            type: 'category', data: this.categories,
            axisLabel: { fontSize: 11, color: cssVar('--text-sub', '#6B7280'), interval: 0, hideOverlap: true },
            axisLine: { lineStyle: { color: cssVar('--border', '#E5E7EB') } },
          },
          yAxis: {
            type: 'value',
            axisLabel: { fontSize: 10, color: cssVar('--text-faint', '#9CA3AF'), formatter: v => formatAxis(v, this.unit) },
            splitLine: { lineStyle: { color: cssVar('--border', '#E5E7EB'), opacity: 0.65 } },
          },
          series: (this.series || []).map((s, i) => ({
            type: 'bar', name: s.name || '系列',
            data: (s.data || []).map(v => finite(v)),
            barMaxWidth: 38,
            itemStyle: { color: s.color || palette[i % palette.length], borderRadius: [4, 4, 0, 0] },
            label: { show: true, position: 'top', fontSize: 10, formatter: p => p.value == null ? '' : fmtUnit(p.value, this.unit, 2) },
          })),
        }, true)
      },
    },
    template: `<div class="kmon-chart">
      <div v-show="hasData" ref="el" class="kmon-chart-canvas" :style="{ height: (typeof height === 'number' ? height + 'px' : height) }"></div>
      <div v-if="!hasData" class="kmon-chart-empty">暂无对比数据</div>
    </div>`,
  }
})()
