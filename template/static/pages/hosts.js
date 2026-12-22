window.HostsPage = {
  components: { HostTerminal:window.HostTerminal },
  props: ['page', 'versionData', 'pageActive'],
  template: `
<div class="hosts-page">
  <section class="hosts-intro">
    <div><h1>主机管理</h1><p>{{filter.keyword || filter.tags.length || filter.status ? '筛选结果' : '全部主机'}} · {{list.length}} 台</p></div>
    <div class="hosts-intro-stats">
      <div v-for="key in ['online','offline','unverified']" :key="key" class="hosts-mini-stat" :class="key">
        <span>{{statusText(key)}}</span><strong>{{counts[key]}}</strong>
      </div>
    </div>
  </section>
  <div class="page-card hosts-panel">
    <div class="card-header hosts-toolbar">
      <div class="filter-bar hosts-filters">
        <el-select v-model="sort.field" style="width:108px"><el-option label="按主机名" value="name" /><el-option label="按 IP" value="ip" /></el-select>
        <el-button :data-infra-tip="sort.order==='asc'?'切换降序':'切换升序'" @click="toggleSortOrder">{{sort.order==='asc' ? '↑ 升序' : '↓ 降序'}}</el-button>
        <el-select v-model="filter.status" placeholder="状态" clearable style="width:115px"><el-option label="在线" value="online" /><el-option label="离线" value="offline" /><el-option label="未验证" value="unverified" /></el-select>
        <el-input v-model="filter.keyword" placeholder="全局搜索：主机名 / IP" clearable style="width:220px" />
        <el-select v-model="filter.tags" multiple collapse-tags collapse-tags-tooltip clearable filterable
          size="small" placeholder="标签" style="width:180px" class="hosts-tag-filter" @visible-change="onTagDropdown">
          <el-option v-for="t in tagOptions" :key="t.name" :label="t.name + '（' + t.count + '）'" :value="t.name" />
        </el-select>
        <el-button v-if="filter.tags.length || filter.keyword || filter.status" text @click="filter={tags:[],status:'',keyword:''}">清除筛选</el-button>
      </div>
      <div class="header-extra hosts-actions"><el-radio-group v-model="viewMode" size="small" class="hosts-view-switch"><el-radio-button label="card">卡片</el-radio-button><el-radio-button label="table">表格</el-radio-button></el-radio-group><el-button plain @click="openBatch">批量新增</el-button><el-button type="primary" @click="openForm(null)">新增主机</el-button></div>
    </div>
    <el-table v-if="viewMode==='table'" class="hosts-table" :data="list" style="width:100%" v-loading="loading">
      <el-table-column label="主机" min-width="180">
        <template #default="{row}"><div><span style="font-weight:500">{{displayName(row)}}</span><div class="mono" style="font-size:12px;color:#9CA3AF">{{row.ip}}</div></div></template>
      </el-table-column>
      <el-table-column label="标签" width="160">
        <template #default="{row}">
          <span v-for="t in hostTags(row)" :key="t" class="tag-badge" :class="tagClass(t)">{{tagLabel(t)}}</span>
          <span v-if="!hostTags(row).length" style="color:#9CA3AF;font-size:12px">—</span>
        </template>
      </el-table-column>
      <el-table-column label="配置" width="160">
        <template #default="{row}"><span class="mono" style="font-size:12.5px;color:#6B7280">{{specText(row)}}</span></template>
      </el-table-column>
      <el-table-column label="状态" width="100">
        <template #default="{row}"><span class="status-badge" :class="row.status"><span class="dot"></span>{{statusText(row.status)}}</span></template>
      </el-table-column>
      <el-table-column label="负载" width="140">
        <template #default="{row}"><div class="metric" v-if="info(row)"><div class="metric-bar"><div class="fill" :class="loadCls(row)" :style="{width:loadPct(row)+'%'}"></div></div><span class="metric-value">{{loadPct(row)}}%</span></div><span v-else style="color:#9CA3AF">-</span></template>
      </el-table-column>
      <el-table-column label="内存" width="140">
        <template #default="{row}"><div class="metric" v-if="info(row)"><div class="metric-bar"><div class="fill" :class="memCls(row)" :style="{width:memPct(row)+'%'}"></div></div><span class="metric-value">{{memPct(row)}}%</span></div><span v-else style="color:#9CA3AF">-</span></template>
      </el-table-column>
      <el-table-column label="磁盘" width="140">
        <template #default="{row}"><div class="metric" v-if="info(row)"><div class="metric-bar"><div class="fill" :class="diskCls(row)" :style="{width:diskPct(row)+'%'}"></div></div><span class="metric-value">{{diskPct(row)}}%</span></div><span v-else style="color:#9CA3AF">-</span></template>
      </el-table-column>
      <el-table-column label="操作" width="244" fixed="right">
        <template #default="{row}"><div class="ops-cell"><el-button size="small" type="primary" plain @click="sshHost=row">SSH</el-button><el-button size="small" text @click="openDetail(row)">详情</el-button><el-button size="small" text type="primary" :loading="row._testing" @click="testConn(row)">测试</el-button><el-button size="small" text @click="openForm(row)">编辑</el-button><el-button size="small" text type="danger" @click="delHost(row)">删除</el-button></div></template>
      </el-table-column>
    </el-table>
    <div v-else class="hosts-card-grid" v-loading="loading">
      <article v-for="row in list" :key="row.id" class="host-card" :class="'st-'+row.status" @click="openDetail(row)">
        <header class="host-card-head">
          <span class="host-server-icon" aria-hidden="true"><svg width="21" height="21" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7"><rect x="2" y="3" width="20" height="7" rx="2"/><rect x="2" y="14" width="20" height="7" rx="2"/><path d="M6 6.5h3M6 17.5h3"/></svg></span>
          <div class="host-card-idbox">
            <h3 class="host-card-name" :data-infra-value="row.name">{{displayName(row)}}</h3>
            <span class="host-card-sub">
              <span class="mono host-card-endpoint">{{row.ip}}:{{row.port}}</span>
              <span v-if="info(row)?.hostname && info(row).hostname !== row.name" class="host-card-osname">系统: {{info(row).hostname}}</span>
            </span>
          </div>
        </header>
        <div class="host-card-meta">
          <span v-for="t in hostTags(row)" :key="t" class="tag-badge" :class="tagClass(t)">{{tagLabel(t)}}</span>
          <span class="status-badge" :class="row.status"><span class="dot"></span>{{statusText(row.status)}}</span>
          <span v-if="row.latency_ms > 0" class="hc-latency mono">{{row.latency_ms}}ms</span>
          <span class="mono host-card-spec">{{specText(row)}}</span>
        </div>
        <div v-if="info(row)" class="host-card-metrics">
          <div class="hc-metric"><span class="hc-metric-label">负载</span><div class="metric-bar"><div class="fill" :class="loadCls(row)" :style="{width:loadPct(row)+'%'}"></div></div><span class="hc-metric-value mono">{{loadPct(row)}}%</span></div>
          <div class="hc-metric"><span class="hc-metric-label">内存</span><div class="metric-bar"><div class="fill" :class="memCls(row)" :style="{width:memPct(row)+'%'}"></div></div><span class="hc-metric-value mono">{{memPct(row)}}%</span></div>
          <div class="hc-metric"><span class="hc-metric-label">磁盘</span><div class="metric-bar"><div class="fill" :class="diskCls(row)" :style="{width:diskPct(row)+'%'}"></div></div><span class="hc-metric-value mono">{{diskPct(row)}}%</span></div>
        </div>
        <div v-else class="hc-noinfo">尚未采集到巡检数据，可点击「测试连接」获取</div>
        <footer class="host-card-actions" @click.stop>
          <button type="button" class="hca-btn ssh-launch" @click="sshHost=row"><span aria-hidden="true">›_</span> SSH</button>
          <button type="button" class="hca-btn" @click="openDetail(row)">详情</button>
          <button type="button" class="hca-btn" :disabled="row._testing" @click="testConn(row)">{{row._testing ? '测试中…' : '测试连接'}}</button>
          <button type="button" class="hca-btn" @click="openForm(row)">编辑</button>
        </footer>
      </article>
      <empty-state v-if="!loading && !list.length" :text="allHosts.length ? '没有符合当前筛选条件的主机' : '暂无主机'" />
    </div>
  </div>
  <host-terminal v-if="sshHost" :host="sshHost" @close="sshHost=null" />
  <el-drawer v-model="drawer" :title="detail?.name" size="720px">
    <div class="detail-section"><h4>基本信息 <el-button size="small" type="primary" @click="sshHost=detail">SSH 终端</el-button></h4><div class="detail-grid"><div class="detail-item"><div class="label">IP</div><div class="value mono">{{detail.ip}}</div></div><div class="detail-item"><div class="label">端口</div><div class="value mono">{{detail.port}}</div></div><div class="detail-item"><div class="label">标签</div><div class="value"><span v-for="t in hostTags(detail)" :key="t" class="tag-badge" :class="tagClass(t)">{{tagLabel(t)}}</span><span v-if="!hostTags(detail).length">其他</span></div></div><div class="detail-item"><div class="label">状态</div><div class="value"><span class="status-badge" :class="detail.status"><span class="dot"></span>{{statusText(detail.status)}}</span></div></div></div></div>
    <div class="detail-section" v-if="info(detail)"><h4>系统信息</h4><div class="detail-grid"><div class="detail-item"><div class="label">主机名</div><div class="value mono">{{info(detail).hostname||'-'}}</div></div><div class="detail-item"><div class="label">操作系统</div><div class="value">{{info(detail).os||'-'}}</div></div><div class="detail-item"><div class="label">内核</div><div class="value mono">{{info(detail).kernel||'-'}}</div></div><div class="detail-item"><div class="label">运行时长</div><div class="value mono">{{info(detail).uptime||'-'}}</div></div></div></div>
    <div class="detail-section" v-if="info(detail)"><h4>资源使用</h4><div class="detail-grid"><div class="detail-item"><div class="label">CPU</div><div class="value mono">{{info(detail).cpu_cores||'-'}} 核</div></div><div class="detail-item"><div class="label">内存</div><div class="metric"><div class="metric-bar" style="max-width:100%"><div class="fill" :class="memCls(detail)" :style="{width:memPct(detail)+'%'}"></div></div><span class="metric-value">{{memPct(detail)}}%</span></div></div><div class="detail-item" style="grid-column:span 2"><div class="label">磁盘</div><div class="metric"><div class="metric-bar" style="max-width:100%"><div class="fill" :class="diskCls(detail)" :style="{width:diskPct(detail)+'%'}"></div></div><span class="metric-value">{{diskPct(detail)}}%</span></div></div></div></div>
    <div class="detail-section" v-if="baseInstalls.length"><h4>基础建设 <span style="color:var(--text-faint);font-size:11px;font-weight:400">（{{baseInstalls.length}} 项）</span></h4><div class="hc-badges">
      <span v-for="it in baseInstalls" :key="it.id" class="hc-base-badge" :data-infra-value="it.template_name + ' · ' + it.updated_at">{{it.template_name}}</span>
    </div></div>
    <div class="detail-section" v-if="clusters.length || clustersLoading"><h4>套件集群 <span v-if="clusters.length" style="color:var(--text-faint);font-size:11px;font-weight:400">（{{clusters.length}} 个）</span></h4>
      <div v-if="clustersLoading" style="color:#94A3B8;font-size:12px">加载中…</div>
      <div v-else class="hc-cluster-list">
        <div v-for="cl in clusters" :key="cl.instance_id" class="hc-cluster-card">
          <div class="hc-cluster-header">
            <span class="hc-cluster-name">{{cl.stack_name}}</span>
            <span class="hc-cluster-mode">{{modeLabel(cl.mode)}}</span>
            <span class="hc-cluster-status" :class="'st-' + cl.status">{{clusterStatusText(cl.status)}}</span>
            <el-button size="small" text type="primary" :loading="cl._verifying" @click="verifyCluster(cl)">探活</el-button>
          </div>
          <div class="hc-cluster-meta">
            <span class="hc-cluster-inst">{{cl.instance_name}}</span>
            <span class="hc-cluster-role" :class="cl.role === 'master' ? 'is-master' : 'is-replica'">{{cl.role === 'master' ? '主' : '从'}}</span>
          </div>
          <div class="hc-peer-list" v-if="cl.peers && cl.peers.length">
            <div v-for="p in cl.peers" :key="p.host_ip" class="hc-peer-item">
              <span class="hc-peer-dot" :class="p.role === 'master' ? 'is-master' : 'is-replica'"></span>
              <span class="mono hc-peer-ip">{{p.host_ip}}</span>
              <span class="hc-peer-role">{{p.role === 'master' ? '主' : '从'}}</span>
            </div>
          </div>
          <div class="hc-svc-list" v-if="cl.services && cl.services.length">
            <div v-for="svc in cl.services" :key="svc.id" class="hc-svc-item">
              <span class="hc-svc-name">{{svc.service_name}}</span>
              <span class="mono hc-svc-url">{{svc.url || '（无地址）'}}</span>
              <span class="hc-svc-copy" @click="copyText(svc.url)" v-if="svc.url"><svg viewBox="0 0 24 24" width="13" height="13" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="9" y="9" width="13" height="13" rx="2" ry="2"/><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/></svg></span>
              <el-button v-if="svc.web && svc.url" size="small" text type="primary" @click="openService(svc.url)">打开</el-button>
            </div>
          </div>
        </div>
      </div>
    </div>
    <div class="detail-section" v-if="svcInstalls.length"><h4>其他服务 <span style="color:var(--text-faint);font-size:11px;font-weight:400">（{{svcInstalls.length}} 项）</span></h4>
      <div class="host-install-list">
        <div v-for="svc in svcInstalls" :key="svc.id" class="host-service-item">
          <div class="host-service-main"><span class="service-avatar">⚡</span><div><div class="host-service-name">{{svc.service_name}}</div><div class="mono host-service-url">{{svc.url || '（无访问地址）'}}</div></div></div>
          <el-button v-if="svc.web && svc.url" size="small" text type="primary" @click="openService(svc.url)">打开</el-button>
        </div>
      </div>
    </div>
    <div class="detail-section"><h4>部署记录 <span v-if="installs.length" style="color:var(--text-faint);font-size:11px;font-weight:400">（{{installs.length}} 项）</span></h4>
      <div v-if="installsLoading" style="color:#94A3B8;font-size:12px">加载中…</div>
      <div v-else-if="!installs.length" style="color:#94A3B8;font-size:12px">该主机尚未执行过安装</div>
      <div v-else class="host-install-list">
        <div v-for="it in installs" :key="it.id" class="host-install-item">
          <span class="tag-badge" :class="installTagClass(it.template_name)">{{it.template_name}}</span>
          <span class="mono host-install-time">{{it.updated_at}}</span>
        </div>
      </div>
    </div>
  </el-drawer>
  <el-dialog v-model="dialog" :title="form.id?'编辑主机':'新增主机'" width="640px">
    <el-form :model="form" label-position="top">
      <div class="form-grid">
        <el-form-item label="IP" required><el-input v-model="form.ip" /></el-form-item>
        <el-form-item label="端口"><el-input-number v-model="form.port" :min="1" :max="65535" style="width:100%" /></el-form-item>
        <el-form-item label="标签">
          <el-select v-model="form.tags" multiple filterable allow-create default-first-option @visible-change="onTagDropdown"
            placeholder="选已有标签，或输入后回车新建" style="width:100%">
            <el-option v-for="t in tagOptions" :key="t.name" :label="t.name + '（' + t.count + '）'" :value="t.name" />
          </el-select>
        </el-form-item>
        <el-form-item label="凭据">
          <el-select v-model="form.credential_id" clearable placeholder="请选择凭据" style="width:100%" :loading="credLoading" @visible-change="onCredDropdown">
            <el-option v-for="c in creds" :key="c.id" :label="c.name" :value="c.id" />
          </el-select>
        </el-form-item>
        <el-form-item label="备注" class="span-2"><el-input v-model="form.remark" type="textarea" :rows="2" /></el-form-item>
      </div>
    </el-form>
    <template #footer><el-button @click="dialog=false">取消</el-button><el-button type="primary" :loading="saving" @click="save">保存</el-button></template>
  </el-dialog>
  <el-dialog v-model="batchDialog" title="批量新增主机" width="640px">
    <el-form :model="batchForm" label-position="top" :disabled="batchSubmitting">
      <el-form-item label="凭据" required><el-select v-model="batchForm.credential_id" placeholder="请选择凭据" style="width:100%" :loading="credLoading" @visible-change="onCredDropdown"><el-option v-for="c in creds" :key="c.id" :label="c.name" :value="c.id" /></el-select></el-form-item>
      <el-form-item label="IP 列表" required>
        <el-input v-model="batchForm.ips" type="textarea" :rows="6" placeholder="每行一个，支持断行/逗号/分号/空格分隔&#10;单独 IP：172.16.2.5&#10;连续范围：172.16.1.11-20&#10;CIDR 网段：172.16.1.0/28" @input="onIpsInput" />
        <div class="batch-preview" :class="{err:preview.err}">{{preview.err || ('共 '+preview.count+' 个 IP'+(preview.dup?('，其中 '+preview.dup+' 个已存在'):''))}}</div>
      </el-form-item>
      <div class="form-grid">
        <el-form-item label="标签">
          <el-select v-model="batchForm.tags" multiple filterable allow-create default-first-option @visible-change="onTagDropdown"
            placeholder="选已有标签，或输入后回车新建" style="width:100%">
            <el-option v-for="t in tagOptions" :key="t.name" :label="t.name + '（' + t.count + '）'" :value="t.name" />
          </el-select>
        </el-form-item>
        <el-form-item label="端口"><el-input-number v-model="batchForm.port" :min="1" :max="65535" style="width:100%" /></el-form-item>
      </div>
      <el-form-item label="备注"><el-input v-model="batchForm.remark" /></el-form-item>
       <el-form-item><el-switch v-model="batchForm.auto_test" /><span style="margin-left:8px;font-size:12px;color:var(--text-sub)">创建后自动测试连接</span></el-form-item>
    </el-form>
      <template #footer><el-button @click="batchDialog=false">取消</el-button><el-button type="primary" :loading="batchSubmitting" @click="batchSubmit">{{batchSubmitting?'正在批量创建...':'批量创建'}}</el-button></template>
  </el-dialog>
   <el-dialog v-model="result.show" title="批量创建结果" width="640px">
     <div class="result-summary"><span class="rs rs-ok">成功 {{result.created}}</span><span class="rs rs-fail">失败 {{result.failed}}</span><span class="rs rs-skip">跳过 {{result.skipped}}</span></div>
    <el-table :data="result.results" max-height="360" size="small">
      <el-table-column label="IP" width="130"><template #default="{row}"><span class="mono">{{row.ip}}</span></template></el-table-column>
       <el-table-column label="主机名称" min-width="150"><template #default="{row}">{{row.name||'-'}}</template></el-table-column>
       <el-table-column label="结果" min-width="180"><template #default="{row}"><span class="status-badge" :class="resultCls(row)">{{resultText(row)}}</span><div v-if="row.error_code" class="mono" style="font-size:11px;color:#dc2626;margin-top:3px">{{errText(row.error_code)}}</div></template></el-table-column>
    </el-table>
      <template #footer><el-button type="primary" @click="result.show=false">关闭</el-button></template>
  </el-dialog>
</div>`,
  data() {
    return { sshHost:null, allHosts: [], loading: false, tagOptions: [], filter: { tags: [], status: '', keyword: '' }, sort: JSON.parse(localStorage.getItem('hosts-sort') || '{"field":"name","order":"asc"}'), viewMode: localStorage.getItem('hosts-view-mode') || 'card', drawer: false, detail: null, installs: [], installsLoading: false, services: [], clusters: [], clustersLoading: false, dialog: false, form: {}, creds: [], credLoading: false, saving: false, eventSource: null, batchDialog: false, batchForm: { credential_id: null, ips: '', port: 22, tags: [], remark: '', auto_test: true }, batchSubmitting: false, batchTimer: null, preview: { count: 0, dup: 0, err: '' }, result: { show: false, created: 0, failed: 0, skipped: 0, results: [] } }
  },
  computed: {
    list() {
      const { tags, status, keyword } = this.filter
      const kw = String(keyword || '').trim().toLowerCase()
      const rows = this.allHosts.filter(h => {
        if (status && h.status !== status) return false
        if (tags.length && !this.hostTags(h).some(t => tags.includes(t))) return false
        return !kw || [h.name, h.ip, this.info(h)?.hostname].some(v => String(v || '').toLowerCase().includes(kw))
      })
      const compare = this.sort.field === 'ip' ? window.cmpHostIP : window.cmpHostName
      return rows.sort((a, b) => this.sort.order === 'desc' ? compare(b, a) : compare(a, b))
    },
    counts() {
      const result = { online:0, offline:0, unverified:0 }
      for (const row of this.list) result[['online','offline'].includes(row.status) ? row.status : 'unverified']++
      return result
    },
    baseInstalls() { return this.installs.filter(it => !/^套件[:]/.test(it.template_name)) },
    svcInstalls() {
      const clusterSvcNames = new Set()
      this.clusters.forEach(cl => { (cl.services || []).forEach(s => clusterSvcNames.add(s.service_name)) })
      return this.services.filter(s => !clusterSvcNames.has(s.service_name))
    },
  },
  mounted() {
    this.refreshInventory()
    this.connectSSE()
  },
  beforeUnmount() {
    clearTimeout(this.batchTimer)
    if (this.eventSource) this.eventSource.close()
  },
  watch: {
    pageActive(active) {
      if (!active) return
      this.refreshInventory()
      if (this.dialog || this.batchDialog) this.loadCreds()
    },
    sort: { deep: true, handler(value) { localStorage.setItem('hosts-sort', JSON.stringify(value)) } },
    viewMode(value) { localStorage.setItem('hosts-view-mode', value) }
  },
  methods: {
    toggleSortOrder() { this.sort.order = this.sort.order === 'asc' ? 'desc' : 'asc' },
    refreshInventory() {
      return Promise.all([this.loadHosts(), this.loadTagOptions()])
    },
    loadHosts() {
      return queryList(this, '/hosts', { all: 1 }, rows => {
        const old = new Map(this.allHosts.map(h => [h.id, h]))
        this.allHosts = rows.map(h => Object.assign(old.get(h.id) || {}, h))
        if (this.drawer && !this.allHosts.some(h => h.id === this.detail?.id)) this.drawer = false
      }, 'loading')
    },
    connectSSE() {
      // 列表只从查询接口读取。原有实时流只更新巡检指标，避免旧快照覆盖新查询。
      const source = this.eventSource = new EventSource('/api/sse/hosts?all=1', { withCredentials: true })
      source.addEventListener('host.status', e => {
        if (!this.pageActive) return
        const data = JSON.parse(e.data)
        const item = this.allHosts.find(h => h.id === data.id)
        if (!item) return
        const previous = this.info(item)?.hostname
        item.status = data.status
        item.latency_ms = data.latency_ms
        if (data.info_json && data.info_json !== '{}') item.info_json = data.info_json
        if (previous !== this.info(item)?.hostname) this.loadHosts()
      })
    },
    onTagDropdown(visible) { if (visible) this.loadTagOptions() },
    onCredDropdown(visible) { if (visible) this.loadCreds() },
    loadCreds() {
      return queryList(this, '/credentials', { all: 1 }, rows => {
        this.creds = rows
        for (const form of [this.form, this.batchForm]) {
          if (form.credential_id && !rows.some(c => c.id === form.credential_id)) form.credential_id = null
        }
      }, 'credLoading')
    },
    // ---- 批量新增主机 ----
    openBatch() {
      this.batchDialog = true
      this.batchForm = { credential_id: null, ips: '', port: 22, tags: [], remark: '', auto_test: true }
      this.preview = { count: 0, dup: 0, err: '' }
      this.loadCreds()
      this.refreshInventory()
    },
    onIpsInput() {
      clearTimeout(this.batchTimer)
      this.batchTimer = setTimeout(() => this.parsePreview(), 300)
    },
    parsePreview() {
      const r = this.parseIPs(this.batchForm.ips || '')
      if (r.error) { this.preview = { count: 0, dup: 0, err: r.error }; return }
      const dup = r.ips.filter(ip => this.allHosts.some(h => h.ip === ip && h.port === (this.batchForm.port || 22))).length
      this.preview = { count: r.ips.length, dup, err: '' }
    },
    parseIPs(raw) {
      const fields = raw.split(/[\n,;\s]+/).filter(s => s.trim())
      const seen = {}, out = []
      for (const f of fields) {
        const r = this.expandRange(f.trim())
        if (r.error) return r
        for (const ip of r.ips) { if (!seen[ip]) { seen[ip] = true; out.push(ip) } }
      }
      return { ips: out }
    },
    expandRange(item) {
      if (item.indexOf('/') >= 0) return this.expandCIDR(item)
      const parts = item.split('-')
       if (parts.length === 1) { if (!this.validIPv4(item)) return { error: '非法 IP: ' + item }; return { ips: [item] } }
      if (parts.length === 2) {
        const start = parts[0], end = parts[1]
         if (!this.validIPv4(start)) return { error: '非法 IP: ' + start }
         if (end.indexOf('.') >= 0) { if (!this.validIPv4(end)) return { error: '非法 IP: ' + end }; return this.expandRange2(start, end) }
        const n = parseInt(end, 10)
         if (isNaN(n) || n < 1 || n > 254) return { error: '非法范围结束地址: ' + end }
        return this.expandRange2(start, this.joinIP(start, n))
      }
       return { error: '非法范围: ' + item }
    },
    expandCIDR(item) {
      // a.b.c.d/prefix（2-30），排出网络/广播地址，展开总数超 100 报错
      const m = item.split('/')
      if (m.length !== 2) return { error: '非法网段: ' + item }
      if (!this.validIPv4(m[0]) || !/^\d{1,2}$/.test(m[1])) return { error: '非法网段: ' + item }
      const prefix = parseInt(m[1], 10)
      if (prefix < 2 || prefix > 30) return { error: '非法掩码: ' + item }
      const parts = m[0].split('.'), mask = []
      for (let i = 0; i < 4; i++) {
        const bits = Math.max(0, Math.min(8, prefix - i * 8))
        const filler = Math.max(0, i * 8 + 8 - prefix)
        mask.push(((2 ** bits) - 1) << filler)
      }
      // 逐字节网络号 = ip & mask
      const network = parts.map((v, i) => (+v) & mask[i])
      const base = ((network[0] << 24) | (network[1] << 16) | (network[2] << 8) | network[3]) >>> 0
      const hostMask = (0xFFFFFFFF >>> prefix)
      const first = base + 1
      const last = (base | hostMask) >>> 0
      if (last - first > 100) return { error: '数量超过上限（100 台/批）' }
      const out = []
      for (let a = first; a < last; a++) out.push((a >>> 24) + '.' + ((a >>> 16) & 255) + '.' + ((a >>> 8) & 255) + '.' + (a & 255))
      return { ips: out }
    },
    validIPv4(s) { const p = s.split('.'); return p.length === 4 && p.every(x => /^\d{1,3}$/.test(x) && +x >= 0 && +x <= 255) },
    expandRange2(start, end) {
      const sp = start.split('.'), ep = end.split('.')
       if (sp[0] !== ep[0] || sp[1] !== ep[1] || sp[2] !== ep[2]) return { error: '范围不能跨网段: ' + start + '-' + end }
      const s = +sp[3], e = +ep[3]
       if (e < s) return { error: '范围起始值不能大于结束值: ' + start + '-' + end }
      const out = []
      for (let i = s; i <= e; i++) out.push(this.joinIP(start, i))
      return { ips: out }
    },
    joinIP(start, last) { const p = start.split('.'); return p[0] + '.' + p[1] + '.' + p[2] + '.' + last },
    async batchSubmit() {
       if (!this.batchForm.credential_id) { this.$message.warning('请选择凭据'); return }
       if (!this.batchForm.ips || !this.batchForm.ips.trim()) { this.$message.warning('请输入 IP 列表'); return }
      this.batchSubmitting = true
      try {
        const r = await api.post('/hosts/batch', {
          credential_id: this.batchForm.credential_id,
          ips: this.batchForm.ips,
          port: this.batchForm.port || 22,
          tag: (this.batchForm.tags && this.batchForm.tags[0]) || 'other',
          tags: this.batchForm.tags || [],
          remark: this.batchForm.remark || '',
          auto_test: this.batchForm.auto_test !== false
        }, { timeout: 300000 })
        if (r.code === 0) {
          this.result = { show: true, created: r.data.created, skipped: r.data.skipped, failed: r.data.total - r.data.created - r.data.skipped, results: r.data.results || [] }
          this.batchDialog = false
          await this.refreshInventory()
        } else {
           this.$message.error(r.message || '批量创建失败')
        }
       } catch (e) { this.$message.error('请求超时或网络错误') } finally { this.batchSubmitting = false }
    },
     resultText(r) { if (r.status === 'skipped_exists') return '跳过'; if (r.error_code) return '失败'; return '成功' },
    resultCls(r) { if (r.status === 'skipped_exists') return 'unverified'; if (r.error_code) return 'offline'; return 'online' },
     errText(code) { return { 1001: 'SSH 连接失败', 1002: 'SSH 认证失败', 1003: 'host key 发生变化', 1004: '信息采集失败' }[code] || ('错误 ' + code) },
    info(row) { return window.hostInfo(row) },
    displayName(row) { return window.hostDisplayName(row) },
    specText(row) { const i = this.info(row); if (!i) return '-'; const mem = i.mem_total_mb ? (i.mem_total_mb >= 1024 ? Math.round(i.mem_total_mb/1024)+'G' : i.mem_total_mb+'M') : '?'; return (i.cpu_cores||'?')+'C/'+mem },
    loadPct(row) { const i = this.info(row); if (!i || !i.load1 || !i.cpu_cores) return 0; return Math.round(i.load1/i.cpu_cores*100) },
    memPct(row) { const i = this.info(row); return i?.mem_used_percent ? Math.round(i.mem_used_percent) : 0 },
    diskPct(row) { const i = this.info(row); if (!i?.disk?.[0]) return 0; return Math.round(i.disk[0].used_percent || 0) },
    loadCls(row) { const p = this.loadPct(row); return p<60?'low':p<80?'mid':'high' },
    memCls(row) { const p = this.memPct(row); return p<60?'low':p<80?'mid':'high' },
    diskCls(row) { const p = this.diskPct(row); return p<60?'low':p<80?'mid':'high' },
    tagClass() { return 'other' },
     tagLabel(tag) { return tag || '其他' },
    tagType() { return 'info' },
     statusText(s) { return s==='online'?'在线':s==='offline'?'离线':'未验证'} ,
    openDetail(row) {
      this.detail = row; this.drawer = true
      const current = () => this.detail?.id === row.id && this.drawer
      this.installs = []; this.installsLoading = true
      api.get('/hosts/' + row.id + '/installs').then(r => { if (current()) this.installs = r.data || [] }).catch(() => {}).finally(() => { if (current()) this.installsLoading = false })
      this.services = []
      this.clusters = []; this.clustersLoading = true
      api.get('/hosts/' + row.id + '/clusters').then(r => { if (current()) { this.clusters = r.data || []; this.collectServices() } }).catch(() => {}).finally(() => { if (current()) this.clustersLoading = false })
    },
    collectServices() {
      const out = []
      const seen = new Set()
      this.clusters.forEach(cl => {
        (cl.services || []).forEach(s => {
          if (!seen.has(s.service_name)) { seen.add(s.service_name); out.push(s) }
        })
      })
      this.services = out
    },
    openService(url) { if (url) window.open(url, '_blank', 'noopener') },
    copyText(text) { if (!text) return; navigator.clipboard.writeText(text).then(() => this.$message.success('已复制')).catch(() => this.$message.error('复制失败')) },
    modeLabel(mode) { const m = { replication: '主从', sentinel: '哨兵', cluster: '集群', kraft: 'KRaft', zk: 'ZooKeeper', standalone: '单机', single: '单节点', ha: '高可用' }; return m[mode] || mode },
    clusterStatusText(s) { return { ready: '就绪', deploying: '部署中', partial: '部分成功', failed: '失败', uninstalled: '已卸载' }[s] || s },
    installTagClass(name) {
      if (/套件[:]/.test(name)) return 'redis'
      if (/docker|nginx|mysql|openresty|k8s|container/i.test(name)) return 'k8s'
      return 'other'
    },
    async verifyCluster(cl) {
      cl._verifying = true
      try {
        const r = await api.post('/stacks/instances/' + cl.instance_id + '/verify', {}, { timeout: 120000 })
        if (r.code === 0 && r.data) {
          const d = r.data
          this.$notify({ title: d.ok ? '探活通过' : '探活异常', type: d.ok ? 'success' : 'warning',
            message: d.summary + (d.hint ? '\n' + d.hint : ''), duration: 5000 })
        } else { this.$message.error(r.message || '探活失败') }
      } catch (e) { this.$message.error('探活请求超时或失败') } finally { cl._verifying = false }
    },
    // hostTags 一台主机的标签数组：tags 列是 JSON，老数据没有则回落到单值 tag。
    // 页面里所有展示点都走它，避免各处各写一套解析。
    hostTags(row) {
      if (!row) return []
      try {
        const arr = JSON.parse(row.tags || '[]')
        if (Array.isArray(arr)) {
          const out = arr.map(t => String(t || '').trim()).filter(Boolean)
          if (out.length) return out
        }
      } catch (e) { /* 坏数据回落到 tag */ }
      const t = String(row.tag || '').trim()
      return t ? [t] : []
    },
    // loadTagOptions 拉标签枚举（带主机数），筛选与表单共用同一份选项
    loadTagOptions() {
      return queryList(this, '/hosts/tags', {}, rows => { this.tagOptions = rows })
    },
    openForm(row) {
      // tags 在库里是 JSON 字符串，选择器要的是数组；老数据没有 tags 时回落单值 tag
      this.form = row
        ? { id: row.id, ip: row.ip, port: row.port, credential_id: row.credential_id, remark: row.remark, tags: this.hostTags(row) }
        : { name: '', ip: '', port: 22, tags: [], credential_id: null, remark: '' }
      this.dialog = true
      this.loadTagOptions()
      this.loadCreds()
    },
    async save() {
      if (!String(this.form.ip || '').trim()) { this.$message.warning('请填写 IP'); return }
      if (!this.form.credential_id) { this.$message.warning('请选择凭据'); return }
      this.saving = true
      try {
        const editingId = this.form.id
        const isNew = !editingId
        // 业务失败也是 HTTP 200 + code≠0，拦截器不会弹错；这里必须自己判断，否则表现为「点保存没反应」
        const r = isNew
          ? await api.post('/hosts', this.form)
          : await api.put('/hosts/' + this.form.id, this.form)
        if (!r || r.code !== 0) {
          this.$message.error((r && r.message) || '保存失败')
          return
        }
        this.dialog = false
        await this.refreshInventory()
        if (isNew) {
          // 保存并测试：先落库再测，测失败只影响状态列，不回滚（用户口径：无论成败都保存）
          await this.autoTestNew(r.data && r.data.id)
        } else {
          this.$message.success('已更新')
        }
        const id = isNew ? r.data?.id : editingId
        if (this.allHosts.some(h => h.id === id) && !this.list.some(h => h.id === id)) {
          this.$message.info('主机已保存，清除当前筛选条件后可查看')
        }
      } catch (e) { /* 拦截器已提示网络/HTTP 错误 */ } finally { this.saving = false }
    },
    // autoTestNew 新增主机后的主动探测：主机已经存进去了，这里只负责把结果告诉用户
    async autoTestNew(id) {
      if (!id) { this.$message.success('已创建（未拿到 ID，请手动点「测试」）'); return }
      const tip = this.$message({ message: '已创建，正在测试连接…', type: 'info', duration: 0 })
      let acceptNewKey = false
      try {
        for (;;) {
          const url = '/hosts/' + id + '/test' + (acceptNewKey ? '?accept_new_key=1' : '')
          const r = await api.post(url)
          if (r && r.code === 0) { tip.close(); this.$message.success('已创建，连接正常'); return }
          // 极少见：同一 IP 换过机器时指纹会变，交给人确认，不自动信任
          if (r && r.code === 1003 && !acceptNewKey) {
            tip.close()
            try {
              await this.$confirm(
                '该主机 SSH 指纹与已有记录不一致，若确认是重装系统或换机，可信任新指纹并重试。',
                '主机身份变更',
                { type: 'warning', confirmButtonText: '信任并重试', cancelButtonText: '稍后手动测试' }
              )
              acceptNewKey = true
              continue
            } catch (e) { return }
          }
          tip.close()
          this.$message.warning('已保存，但连接失败：' + ((r && r.message) || '未知错误'))
          return
        }
      } catch (e) {
        tip.close()
        this.$message.warning('已保存，连接测试未完成（网络错误）')
      } finally {
        await this.loadHosts()
      }
    },
    async testConn(row) {
      row._testing = true
      try {
        let acceptNewKey = false
        for (;;) {
          const url = '/hosts/' + row.id + '/test' + (acceptNewKey ? '?accept_new_key=1' : '')
          const r = await api.post(url)
          if (r && r.code === 0) {
            row.status = 'online'
            const d = r.data || {}
            if (d.latency_ms != null) row.latency_ms = d.latency_ms
            if (d.info) row.info_json = JSON.stringify(d.info)
            if (d.name) row.name = d.name
            await this.loadHosts()
            this.$message.success(acceptNewKey ? '已信任新指纹并连接成功' : '连接成功')
            return
          }
          // 指纹变更：确认后清旧指纹再测一次（重装系统常见）
          if (r && r.code === 1003 && !acceptNewKey) {
            try {
              await this.$confirm(
                '该主机 SSH 指纹与上次记录不一致。若确认是重装系统或换机导致，可信任新指纹并重试。',
                '主机身份变更',
                { type: 'warning', confirmButtonText: '信任并重试', cancelButtonText: '取消' }
              )
              acceptNewKey = true
              continue
            } catch (e) { return }
          }
          this.$message.error((r && r.message) || '连接失败')
          return
        }
      } catch (e) {
        this.$message.error('网络错误')
      } finally {
        row._testing = false
      }
    },
    async delHost(row) {
      try {
        await this.$confirm('确认删除该主机？', '提示', { type: 'warning' })
        const r = await api.delete('/hosts/' + row.id)
        if (r.code !== 0) { this.$message.error(r.message || '删除失败'); return }
        await this.refreshInventory()
      } catch (e) { /* 取消或已由拦截器提示 */ }
    }
  }
}
