// 服务漏洞详情：摘要 + 漏洞表（按严重级 / 生态 / 可修复 / 关键词过滤，前端分页）。
//
// 表格数据是一次扫描的全量明细（后端一次返回），所以过滤与分页都在前端做 ——
// 上千行 el-table 仍能流畅渲染，省掉一整套分页接口。
//
// AI 分析与导出由父组件处理（弹框 + 原生保存对话框），这里只抛事件：
// 详情区高度有限，把长文塞进来会把漏洞表格挤没。
window.ContainerScanDetail = {
  props: {
    scan: { type: Object, default: null },
    vulns: { type: Array, default: () => [] },
    loading: { type: Boolean, default: false },
    // aiRunning 由父组件维护（生成可能在弹框关闭后继续，详情区要能反映这个状态）
    aiRunning: { type: Boolean, default: false }
  },
  emits: ['ai', 'export', 'remove'],
  template: `
<div class="cscan-detail">
  <div v-if="!scan" class="cscan-empty">
    <el-icon class="cscan-empty-icon"><Document /></el-icon>
    <p>左侧选择一次扫描记录，或在上方发起新的镜像扫描</p>
    <p class="faint">只统计服务自己的第三方依赖，镜像里的 OS 包漏洞不作为结论</p>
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
          <span v-if="scan.digest" class="mono" :data-infra-value="scan.digest">{{ shortDigest(scan.digest) }}</span>
          <span v-if="ecos.length">生态 {{ ecos.join(' / ') }}</span>
          <span>{{ scan.duration_ms ? fmtDuration(scan.duration_ms) : '—' }}</span>
          <span v-if="scan.db_updated_at">漏洞库 {{ scan.db_updated_at }}</span>
          <span v-if="scan.engine">{{ scan.engine }} {{ scan.engine_version }}</span>
        </div>
      </div>
      <div class="cscan-side">
        <div class="cscan-sevs">
          <span class="cscan-sev is-critical"><b>{{ scan.critical }}</b>严重</span>
          <span class="cscan-sev is-high"><b>{{ scan.high }}</b>高危</span>
          <span class="cscan-sev is-medium"><b>{{ scan.medium }}</b>中危</span>
          <span class="cscan-sev is-low"><b>{{ scan.low }}</b>低危</span>
          <span class="cscan-sev is-fixable"><b>{{ scan.fixable }}</b>可修复</span>
        </div>
        <!-- AI 分析：能把英文 CVE 翻成人话、按组件给出升级版本，是这张表最实用的下游。
             已有报告时按钮变成「查看分析」——重看历史结论不该再烧一次 token。 -->
        <div class="cscan-actions">
          <el-button size="small" type="primary" plain
            :disabled="scan.status !== 'done' || (!vulns.length && !scan.ai_ready)" @click="$emit('ai')">
            {{ aiRunning ? '分析中…' : (scan.ai_ready || scan.ai_report ? '查看分析' : 'AI 分析') }}
          </el-button>
          <el-button size="small" :disabled="scan.status !== 'done'" @click="$emit('export')">
            导出 MD
          </el-button>
          <el-button size="small" type="danger" text @click="$emit('remove')">删除</el-button>
        </div>
      </div>
    </div>

    <p v-if="scan.error" class="cscan-error">{{ scan.error }}</p>

    <div class="cscan-filters">
      <el-select v-model="sevFilter" size="small" multiple collapse-tags clearable
        placeholder="全部等级" style="width:170px">
        <el-option v-for="s in SEVS" :key="s" :value="s" :label="sevLabel(s)" />
      </el-select>
      <el-select v-if="ecos.length > 1" v-model="ecoFilter" size="small" clearable
        placeholder="全部生态" style="width:120px">
        <el-option v-for="e in ecos" :key="e" :value="e" :label="e" />
      </el-select>
      <el-switch v-model="fixableOnly" size="small" active-text="只看可修复" />
      <el-switch v-if="hasRelationship" v-model="directOnly" size="small" active-text="只看直接依赖" />
      <el-input v-model="kw" size="small" clearable prefix-icon="Search"
        placeholder="搜索 CVE / 包名" style="width:190px" />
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
        <!-- 包名下面挂生态与依赖关系：加一列会把五列挤成横向滚动，
             而这两项恰恰决定「这个漏洞该不该我先修」 -->
        <el-table-column label="包" min-width="170" class-name="infra-overflow">
          <template #default="{row}">
            <div class="cscan-pkg">
              <span class="mono">{{ row.pkg_name }}</span>
              <span class="cscan-pkg-tags">
                <span v-if="row.ecosystem" class="cscan-eco">{{ row.ecosystem }}</span>
                <span v-if="row.relationship === 'direct'" class="cscan-direct">直接</span>
                <span v-else-if="row.relationship === 'indirect'" class="cscan-indirect">间接</span>
              </span>
            </div>
          </template>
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
        <el-table-column label="说明" min-width="200" class-name="infra-overflow" v-if="wide">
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
      ecoFilter: '',
      fixableOnly: false,
      directOnly: false,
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
    // Go / Cargo 这类 trivy 不标直接/间接的场景，过滤器不该出现：
    // 开关点开一律空列表，用户会以为扫描结果丢了
    hasRelationship() {
      return (this.vulns || []).some(v => v.relationship === 'direct' || v.relationship === 'indirect')
    },
    // 生态优先取明细里真实出现过的（比摘要字符串更可靠），摘要只作兜底
    ecos() {
      const set = []
      ;(this.vulns || []).forEach(v => {
        if (v.ecosystem && set.indexOf(v.ecosystem) < 0) set.push(v.ecosystem)
      })
      if (set.length) return set
      const raw = (this.scan && this.scan.ecosystems) || ''
      return raw ? raw.split(',').filter(Boolean) : []
    },
    filtered() {
      const kw = this.kw.trim().toLowerCase()
      return (this.vulns || []).filter(v => {
        if (this.sevFilter.length && this.sevFilter.indexOf(v.severity) < 0) return false
        if (this.ecoFilter && v.ecosystem !== this.ecoFilter) return false
        if (this.fixableOnly && !v.fixed) return false
        if (this.directOnly && v.relationship !== 'direct') return false
        // 别名也要能搜到：Go 漏洞工程师习惯按 GO-2026-xxxx 找，而不是 CVE 号
        if (kw && (v.vuln_id + ' ' + v.pkg_name + ' ' + (v.aliases || []).join(' ')).toLowerCase().indexOf(kw) < 0) return false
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
      this.ecoFilter = ''
      this.fixableOnly = false
      this.directOnly = false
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
