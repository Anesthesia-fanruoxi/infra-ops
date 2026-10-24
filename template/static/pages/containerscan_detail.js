// 容器镜像扫描详情：摘要 + 漏洞表（按严重级 / 可修复 / 关键词过滤，前端分页）。
//
// 表格数据是一次扫描的全量明细（后端一次返回），所以过滤与分页都在前端做 ——
// 上千行 el-table 仍能流畅渲染，省掉一整套分页接口。
window.ContainerScanDetail = {
  props: {
    scan: { type: Object, default: null },
    vulns: { type: Array, default: () => [] },
    loading: { type: Boolean, default: false }
  },
  template: `
<div class="cscan-detail">
  <div v-if="!scan" class="cscan-empty">
    <el-icon class="cscan-empty-icon"><Document /></el-icon>
    <p>左侧选择一次扫描记录，或在上方发起新的镜像扫描</p>
    <p class="faint">扫描对象是 Registry 里的镜像 tag；结论基于扫描时刻的镜像内容（digest）</p>
  </div>

  <template v-else>
    <div class="cscan-sum">
      <div class="cscan-sum-main">
        <div class="cscan-sum-title">
          <span class="mono">{{ scan.image }}</span>
          <el-tag v-if="scan.status === 'error'" size="small" type="danger">失败</el-tag>
          <el-tag v-else-if="scan.status === 'running'" size="small" type="warning">扫描中</el-tag>
        </div>
        <div class="cscan-meta">
          <span v-if="scan.os_family">{{ scan.os_family }} {{ scan.os_version }}</span>
          <span v-if="scan.platform">{{ scan.platform }}</span>
          <span v-if="scan.digest" class="mono" :title="scan.digest">{{ shortDigest(scan.digest) }}</span>
          <span>{{ scan.duration_ms ? fmtDuration(scan.duration_ms) : '—' }}</span>
          <span v-if="scan.db_updated_at">漏洞库 {{ scan.db_updated_at }}</span>
          <span v-if="scan.engine">{{ scan.engine }} {{ scan.engine_version }}</span>
        </div>
      </div>
      <div class="cscan-sevs">
        <span class="cscan-sev is-critical"><b>{{ scan.critical }}</b>严重</span>
        <span class="cscan-sev is-high"><b>{{ scan.high }}</b>高危</span>
        <span class="cscan-sev is-medium"><b>{{ scan.medium }}</b>中危</span>
        <span class="cscan-sev is-low"><b>{{ scan.low }}</b>低危</span>
        <span class="cscan-sev is-fixable"><b>{{ scan.fixable }}</b>可修复</span>
      </div>
    </div>

    <p v-if="scan.error" class="cscan-error">{{ scan.error }}</p>

    <div class="cscan-filters">
      <el-select v-model="sevFilter" size="small" multiple collapse-tags clearable
        placeholder="全部等级" style="width:180px">
        <el-option v-for="s in SEVS" :key="s" :value="s" :label="sevLabel(s)" />
      </el-select>
      <el-switch v-model="fixableOnly" size="small" active-text="只看可修复" />
      <el-input v-model="kw" size="small" clearable prefix-icon="Search"
        placeholder="搜索 CVE / 包名" style="width:200px" />
      <span class="cscan-count">共 {{ filtered.length }} 条<span v-if="filtered.length !== vulns.length">（已筛选）</span></span>
    </div>

    <div class="cscan-table-wrap">
      <el-table :data="paged" size="small" height="100%" v-loading="loading" class="cscan-table">
        <el-table-column label="等级" width="76">
          <template #default="{row}">
            <span class="cscan-badge" :class="'is-' + row.severity.toLowerCase()">{{ sevLabel(row.severity) }}</span>
          </template>
        </el-table-column>
        <el-table-column label="漏洞" width="156">
          <template #default="{row}">
            <a v-if="row.primary_url" class="mono cscan-link" :href="row.primary_url" target="_blank" rel="noopener">{{ row.vuln_id }}</a>
            <span v-else class="mono">{{ row.vuln_id }}</span>
          </template>
        </el-table-column>
        <el-table-column label="包" min-width="130" show-overflow-tooltip>
          <template #default="{row}"><span class="mono">{{ row.pkg_name }}</span></template>
        </el-table-column>
        <!-- 版本竖排两行：版本号是精确值，横排一定被省略号截断，截断后就失去意义 -->
        <el-table-column label="版本 / 修复" min-width="170">
          <template #default="{row}">
            <span class="cscan-ver">
              <span class="mono faint">{{ row.installed || '—' }}</span>
              <span v-if="row.fixed" class="mono is-ok">↑ {{ row.fixed }}</span>
              <span v-else class="cscan-nofix">无修复版本</span>
            </span>
          </template>
        </el-table-column>
        <el-table-column label="说明" min-width="200" show-overflow-tooltip v-if="wide">
          <template #default="{row}"><span>{{ row.title || '—' }}</span></template>
        </el-table-column>
      </el-table>
    </div>

    <div class="cscan-pager" v-if="filtered.length > pageSize">
      <el-pagination v-model:current-page="page" :page-size="pageSize" :total="filtered.length"
        layout="prev, pager, next, total" small background />
    </div>
  </template>
</div>`,
  data() {
    return {
      SEVS: ['CRITICAL', 'HIGH', 'MEDIUM', 'LOW', 'UNKNOWN'],
      sevFilter: [],
      fixableOnly: false,
      kw: '',
      page: 1,
      pageSize: 50,
      // 窄视口（<1200）不渲染「说明」列：五列在 572px 的详情栏里已经接近极限，
      // 六列必然横向滚动，反而看不到版本与修复结论
      wide: (window.innerWidth || 1200) >= 1200
    }
  },
  mounted() {
    this.onResize = () => { this.wide = (window.innerWidth || 1200) >= 1200 }
    window.addEventListener('resize', this.onResize)
  },
  beforeUnmount() {
    if (this.onResize) window.removeEventListener('resize', this.onResize)
  },
  computed: {
    filtered() {
      const kw = this.kw.trim().toLowerCase()
      return (this.vulns || []).filter(v => {
        if (this.sevFilter.length && this.sevFilter.indexOf(v.severity) < 0) return false
        if (this.fixableOnly && !v.fixed) return false
        if (kw && (v.vuln_id + ' ' + v.pkg_name).toLowerCase().indexOf(kw) < 0) return false
        return true
      })
    },
    paged() {
      const start = (this.page - 1) * this.pageSize
      return this.filtered.slice(start, start + this.pageSize)
    }
  },
  watch: {
    // 换了一条扫描记录：筛选条件与页码都回到初始，避免「上一条的筛选把新结果全过滤掉」
    scan() {
      this.sevFilter = []
      this.fixableOnly = false
      this.kw = ''
      this.page = 1
    },
    filtered() {
      const max = Math.max(1, Math.ceil(this.filtered.length / this.pageSize))
      if (this.page > max) this.page = max
    }
  },
  methods: {
    sevLabel(s) {
      return { CRITICAL: '严重', HIGH: '高危', MEDIUM: '中危', LOW: '低危', UNKNOWN: '未知' }[s] || s
    },
    shortDigest(d) {
      return d && d.length > 19 ? d.slice(0, 19) + '…' : (d || '')
    },
    fmtDuration(ms) {
      if (ms < 1000) return ms + 'ms'
      const sec = ms / 1000
      if (sec < 60) return sec.toFixed(1) + 's'
      return Math.floor(sec / 60) + 'm' + String(Math.floor(sec % 60)).padStart(2, '0') + 's'
    }
  }
}
