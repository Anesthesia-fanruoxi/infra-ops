// 漏洞修复（RHEL 系）：扫描生成修复计划表 + 按公告粒度远程执行升级
// （需重启的公告默认拦截；只执行升级命令，绝不执行删除/重启/停服操作——重启永远人工安排）。
//
// 流程：勾选主机 → 「生成修复计划」启动后台扫描（SSH 只读采集 dnf/yum updateinfo
// + rpm -q，每 800ms 轮询进度）——进度与结果都在右侧抽屉里直接可见；跑完自动
// 拉出计划表。升级执行走计划表头「执行修复」（v2）：确认框显式勾选后按块执行
// dnf upgrade --advisory=…，收尾回传 dnf history 事务号供回退。
window.LinuxPatchPage = {
  props: ['page', 'versionData', 'pageActive'],
  template: `
<div class="tool-page tool-page--linuxpatch">
  <section class="tool-intro">
    <div class="tool-intro-copy">
      <span class="tool-eyebrow">LINUX PATCH PLAN</span>
      <h1>漏洞修复</h1>
      <p>RHEL 系 / Debian / Ubuntu 安全更新扫描 · 修复计划表 · 按条目执行升级（需重启默认拦截；不删除不重启）</p>
    </div>
    <div class="tool-intro-stats">
      <div class="tool-mini-stat"><span>纳管主机</span><strong>{{hosts.length}}</strong></div>
      <div class="tool-mini-stat"><span>已选</span><strong>{{selected.length}}</strong></div>
    </div>
  </section>

  <!-- 主机选择 + 启动扫描：表格铺满页面剩余高度（内部滚动），支持标签 + 关键字过滤 -->
  <div class="page-card tool-panel">
    <div class="card-header">
      <div class="tool-list-title">
        <span class="title">选择主机</span>
        <span class="tool-list-sub">支持 RHEL 系 / Debian / Ubuntu（含衍生版）；其余主机扫描时会单独标注「不支持」</span>
      </div>
      <div class="header-extra">
        <el-select v-model="tagFilter" size="small" clearable placeholder="全部标签" style="width:140px">
          <el-option v-for="t in tagOptions" :key="t" :value="t" :label="t" />
        </el-select>
        <el-input v-model="kw" size="small" clearable prefix-icon="Search" placeholder="搜索主机名 / IP / 标签" style="width:220px" />
        <el-button v-if="plan" size="small" @click="drawerOpen = true">查看最近计划</el-button>
        <el-button size="small" :loading="scanning" type="primary" @click="startScan">生成修复计划</el-button>
      </div>
    </div>
    <div class="lp-host-table-wrap">
      <el-table ref="hostTable" :data="filteredHosts" size="small" class="hosts-table" height="100%" v-loading="loadingHosts"
        @selection-change="onSelectionChange" row-key="id">
        <el-table-column type="selection" width="42" reserve-selection />
        <el-table-column label="主机" min-width="180">
          <template #default="{row}"><span class="mono">{{hostLabel(row)}}</span> <span class="mono faint">{{row.ip}}</span></template>
        </el-table-column>
        <el-table-column label="标签" width="120">
          <template #default="{row}"><span class="mono faint">{{row.tag || '—'}}</span></template>
        </el-table-column>
        <el-table-column label="系统" min-width="220">
          <template #default="{row}">
            <span class="mono">{{hostOS(row) || '—'}}</span>
            <el-tag v-if="hostOS(row) && !isSupportedOS(hostOS(row))" size="small" type="info" style="margin-left:6px">不支持</el-tag>
          </template>
        </el-table-column>
        <el-table-column label="最近探活" width="150">
          <template #default="{row}"><span class="mono faint">{{row.last_check_at || '—'}}</span></template>
        </el-table-column>
      </el-table>
    </div>
  </div>

  <!-- 修复计划抽屉：扫描进度 + 计划表都在这里，生成后直接可见；
       表格铺满抽屉剩余高度（内部滚动，926 行也不占内存折叠） -->
  <el-drawer v-model="drawerOpen" title="修复计划" size="72%" :close-on-click-modal="false"
    class="es-view-drawer linuxpatch-drawer">
    <div class="lp-drawer">
      <!-- 扫描概览面板：扫描中/有异常主机时可见，正常完成即收起（用户口径「扫描概览不需要展示」） -->
      <div class="lp-overview" v-if="scanPanelVisible">
        <div class="tool-list-title" style="margin-bottom:8px">
          <span class="title">{{ scanning ? '扫描中…' : '扫描概览' }}</span>
          <span class="lp-stats">
            <span class="lp-stat ok">完成 <b>{{task.done}}</b> / {{task.total}} 台</span>
            <span class="lp-stat warn" v-if="task.failed">失败 <b>{{task.failed}}</b> 台</span>
            <span class="lp-stat plain">用时 {{fmtMs(task.elapsed_ms)}}</span>
          </span>
        </div>
        <div class="es-imp-filelist" style="max-height:150px" v-if="task.hosts">
          <div class="es-imp-file" v-for="h in task.hosts" :key="h.host_id" :class="hostCls(h)">
            <span class="es-imp-file-mark">
              <template v-if="h.status === 'done'">✓</template>
              <el-icon v-else-if="h.status === 'running'" class="is-loading"><Loading /></el-icon>
              <template v-else-if="h.status === 'error' || h.status === 'unsupported'">✗</template>
              <template v-else>·</template>
            </span>
            <span class="mono es-imp-file-name">{{h.name || ('#' + h.host_id)}} {{h.ip}}</span>
            <span class="faint">{{hostStatusText(h)}}</span>
            <el-tag v-if="h.reboot_required" size="small" type="warning" style="margin-left:6px">待重启</el-tag>
          </div>
        </div>
      </div>

      <!-- 计划表 -->
      <template v-if="plan">
        <!-- 执行进度面板：执行/验证中可见；完成后收起，改出 2 秒卡片通知（点击查看详情） -->
        <div class="lp-overview" v-if="execTask && execTask.phase !== 'done'" style="margin-bottom:10px">
          <div class="tool-list-title" style="margin-bottom:8px">
            <span class="title">{{ execTask.phase === 'running' ? '修复执行中…' : execTask.phase === 'verifying' ? '执行完成，自动验证中…' : '修复执行完成（已自动验证）' }}</span>
            <span class="lp-stats">
              <span class="lp-stat ok">完成 <b>{{execTask.done}}</b> / {{execTask.total}} 台</span>
              <span class="lp-stat warn" v-if="execTask.failed">失败 <b>{{execTask.failed}}</b> 台</span>
              <span class="lp-stat plain">用时 {{fmtMs(execTask.elapsed_ms)}}</span>
            </span>
          </div>
          <div class="es-imp-filelist" style="max-height:150px" v-if="execTask.hosts">
            <div class="es-imp-file" v-for="h in execTask.hosts" :key="h.host_id" :class="execHostCls(h)">
              <span class="es-imp-file-mark">
                <template v-if="h.status === 'done' && !h.fail">✓</template>
                <el-icon v-else-if="h.status === 'running' || h.verifying" class="is-loading"><Loading /></el-icon>
                <template v-else-if="h.status === 'done' || h.status === 'error'">✗</template>
                <template v-else>·</template>
              </span>
              <span class="mono es-imp-file-name">{{h.name || ('#' + h.host_id)}} {{h.ip}}</span>
              <span class="faint">{{execHostText(h)}}</span>
              <el-tag v-if="h.reboot_required" size="small" type="warning" style="margin-left:6px">待重启</el-tag>
            </div>
          </div>
        </div>
        <div class="lp-plan-head">
          <span class="tool-list-title"><span class="title">修复计划表</span></span>
          <span class="header-extra">
            <el-button size="small" @click="copyAllFix">复制全部修复命令</el-button>
            <infra-tip placement="top" effect="dark"
              :content="'一键执行当前视图里 无需重启 且 无修复影响 的条目（跳过：需重启 ' + oneClickPlan.skipRestart + ' 条 · 影响业务 ' + oneClickPlan.skipImpact + ' 条，逐条处理）'">
              <span style="display:inline-block">
                <el-button size="small" type="primary" :disabled="!oneClickPlan.advisories" @click="oneClickExec">一键修复</el-button>
              </span>
            </infra-tip>
          </span>
        </div>
        <div class="lp-stats" style="margin-bottom:10px">
          <span class="lp-stat" :class="{ ok: sum.hosts_total && sum.hosts_ok === sum.hosts_total }">成功 <b>{{sum.hosts_ok || 0}}</b> / {{sum.hosts_total || 0}} 台</span>
          <span class="lp-stat main">涉及公告 <b>{{aggregatedRows.length}}</b> 条</span>
          <span class="lp-stat warn" v-if="restartCount">建议重启 <b>{{restartCount}}</b> 条</span>
          <span class="lp-stat danger" v-if="sum.meta_missing">{{sum.meta_missing}} 台缺公告元数据</span>
          <span class="lp-stat plain">扫描于 {{sum.scanned_at || '—'}}</span>
        </div>
        <div class="header-extra lp-toolbar">
          <el-select v-model="sevFilter" size="small" style="width:130px">
            <el-option value="" label="全部严重级" />
            <el-option v-for="s in ['Critical','Important','Moderate','Low','Unknown']" :key="s" :value="s" :label="sevLabel(s)" />
          </el-select>
          <el-select v-model="hostFilter" size="small" style="width:170px" filterable>
            <el-option value="" label="全部主机" />
            <el-option v-for="h in planHosts" :key="h.id" :value="h.id" :label="h.name" />
          </el-select>
          <el-select v-model="restartFilter" size="small" style="width:130px">
            <el-option value="" label="重启：不限" />
            <el-option value="no" label="不需重启" />
            <el-option value="yes" label="建议重启" />
          </el-select>
          <el-input v-model="rowKw" size="small" clearable prefix-icon="Search" placeholder="公告 / CVE / 包名 / 主机" style="width:190px" />
          <span class="lp-stat main" style="margin-left:auto">共 <b>{{filteredRows.length}}</b> 条公告</span>
        </div>
        <div class="lp-table-wrap">
          <el-table :data="filteredRows" size="small" class="hosts-table" height="100%" stripe v-loading="loadingPlan" row-key="id">
            <el-table-column label="公告" min-width="200">
              <template #default="{row}">
                <el-tag size="small" :type="row.kind === 'CVE' ? 'info' : 'primary'">{{row.kind}}</el-tag>
                <span class="mono" style="margin-left:6px">{{row.id}}</span>
              </template>
            </el-table-column>
            <el-table-column label="CVE" min-width="150" align="center">
              <template #default="{row}">
                <infra-tip v-if="row.cves.length" placement="top" effect="dark" :show-after="100">
                  <template #content>
                    <div class="lp-tip-list">
                      <div v-for="c in row.cves" :key="c" class="lp-tip-line mono">{{c}}</div>
                    </div>
                  </template>
                  <span class="lp-count mono">{{row.cves[0]}}<template v-if="row.cves.length > 1"> +{{row.cves.length - 1}}</template></span>
                </infra-tip>
                <span v-else class="faint">—</span>
              </template>
            </el-table-column>
            <el-table-column label="严重级" width="100" align="center">
              <template #default="{row}"><el-tag size="small" :type="sevTagType(row.severity)">{{sevLabel(row.severity)}}</el-tag></template>
            </el-table-column>
            <el-table-column label="涉及主机" width="110" align="center">
              <template #default="{row}">
                <infra-tip placement="top" effect="dark" :show-after="100">
                  <template #content>
                    <div class="lp-tip-list">
                      <div v-for="h in row.hosts" :key="h.id" class="lp-tip-line mono">{{h.name}} · {{h.ip}}</div>
                    </div>
                  </template>
                  <span class="lp-count">{{row.hosts.length}} 台</span>
                </infra-tip>
              </template>
            </el-table-column>
            <el-table-column label="涉及软件包" min-width="130" align="center">
              <template #default="{row}">
                <infra-tip placement="top" effect="dark" :show-after="100">
                  <template #content>
                    <div class="lp-tip-list">
                      <div v-for="p in row.packages" :key="p.name" class="lp-tip-line mono">{{p.name}}<template v-if="p.fixed"> · {{p.installed || '?'}} → {{p.fixed}}</template></div>
                    </div>
                  </template>
                  <span class="lp-count">{{row.packages.length}} 个</span>
                </infra-tip>
              </template>
            </el-table-column>
            <el-table-column label="修复影响" min-width="230" class-name="infra-overflow">
              <template #default="{row}">
                <span v-if="row.impacts.length" style="color:#B45309">{{row.impacts.join('；')}}</span>
                <span v-else class="faint">—</span>
              </template>
            </el-table-column>
            <el-table-column label="提示" width="100" align="center">
              <template #default="{row}"><el-tag v-if="row.restart" size="small" type="warning">建议重启</el-tag></template>
            </el-table-column>
            <el-table-column label="操作" fixed="right" width="110" align="center">
              <template #default="{row}">
                <el-button size="small" text type="primary"
                  :data-infra-tip="(row.kind === 'APT' ? '远程执行 apt-get -y install --only-upgrade ' : '远程执行 dnf upgrade --advisory=') + row.id"
                  @click="openExec(row)">修复</el-button>
              </template>
            </el-table-column>
          </el-table>
        </div>
        <div class="lp-foot-note">
          按条目聚合：一个条目一行，悬浮「涉及主机 / 涉及软件包 / CVE」看明细。升级执行走行内「修复」按钮——
          按条目逐条执行（RHEL 系 dnf upgrade --advisory=…；Debian/Ubuntu 为 apt-get install --only-upgrade 包名），
          需重启的条目默认拦截；只执行升级命令，不执行删除、重启、停服操作（重启永远人工安排）。
          「<b>一键修复</b>」批量执行当前视图里 无需重启 且 无修复影响 的条目（跳过项逐条处理），
          执行进度（等待中 / 修复中 / 已完成）与自动验证在抽屉里实时可见。
          <b>「修复影响」列</b>标出升级对运行中业务的附带影响（如升级 docker 会重启守护进程、升级数据库会断连），
          悬浮可见明细，复制命令时也会附在对应命令后作注释。
          也可「复制全部修复命令」人工执行。RHEL 系检测命令 dnf -q updateinfo list --advisory=… 修复后应无输出；
          Debian/Ubuntu 重扫即知（apt 本地无公告库：CVE 列为空、严重级为未知，属正常）。
          升级前请先确认业务可停机窗口。
        </div>
      </template>
      <div class="es-lc-empty-hint" v-else-if="!scanning" style="margin-top:14px">还没有扫描结果：关闭抽屉后点「生成修复计划」开始</div>
    </div>
  </el-drawer>

  <!-- 执行确认：仅「需重启」公告会弹（拦截决策）；非需重启的行内修复直接执行不弹框 -->
  <el-dialog v-model="execDlg" :title="execRow ? ('修复 ' + execRow.id) : '执行修复'" width="580px" :close-on-click-modal="false">
    <div class="lp-stats" style="margin-bottom:10px">
      <span class="lp-stat ok">主机 <b>{{execPlan.hosts.length}}</b> 台</span>
      <span class="lp-stat main">公告 <b>{{execPlan.advisories}}</b> 条</span>
      <span class="lp-stat warn" v-if="execPlan.blocked">拦截需重启 <b>{{execPlan.blocked}}</b> 条</span>
    </div>
    <div class="lp-exec-note">
      该条目更新含内核 / 基础库类软件包，<b>需重启主机才生效</b>——默认拦截，勾选下方「同时执行需重启的公告」才纳入执行。
      按条目远程执行 <span class="mono">{{ execRow && execRow.kind === 'APT' ? ('apt-get -y install --only-upgrade ' + (execIds || execRow.id)) : ('dnf upgrade --advisory=' + (execIds || (execRow && execRow.id))) }}</span>。
      只执行升级命令——<b>不会执行删除、重启、停服类操作</b>，重启永远由人工安排；
      执行完成后<b>自动重扫验证</b>（需重启的标「待重启」）；可在主机上用
      <span class="mono">dnf history undo &lt;事务号&gt;</span> 回退（RHEL 系）。
    </div>
    <div class="lp-exec-warn" v-if="execImpactText.length">修复影响：{{ execImpactText.join('；') }}</div>
    <el-checkbox v-model="execIncludeRestart" style="margin-top:10px">同时执行需重启的公告（需自行安排重启窗口）</el-checkbox>
    <div class="lp-exec-warn" v-if="execIncludeRestart">已放开重启拦截：kernel / glibc / systemd 等公告也会执行，升级后需重启主机才生效（重启需自行安排，本工具不会执行任何重启命令）。</div>
    <el-checkbox v-model="execAck" style="margin-top:10px">我已确认执行范围与业务影响，开始执行</el-checkbox>
    <template #footer>
      <el-button @click="execDlg = false">取消</el-button>
      <el-button type="primary" :disabled="!execAck || !execPlan.advisories" :loading="execStarting" @click="startExec">确认执行</el-button>
    </template>
  </el-dialog>

  <!-- 执行结果：逐主机逐块明细 + 自动验证结论（已修复/未生效/待重启），失败块带输出尾（排查用）；
       尺寸口径（用户）：宽 50%、上下各留 15%，正文限高内部滚动 -->
  <el-dialog v-model="execResultDlg" title="执行结果" width="50%" top="15vh" class="lp-exec-res-dlg">
    <div class="lp-exec-res" v-for="h in execResults" :key="h.host_id">
      <div class="lp-exec-res-head">
        <el-tag size="small" :type="h.error ? 'danger' : 'success'">{{h.error ? '失败' : '完成'}}</el-tag>
        <span class="mono">{{h.name}} {{h.ip}}</span>
        <span class="faint mono" v-if="h.history_id">事务 #{{h.history_id}}</span>
      </div>
      <div class="lp-exec-res-err" v-if="h.error">{{h.error}}</div>
      <div class="lp-stats" style="margin:6px 0 0">
        <span class="lp-stat ok">已验证修复 <b>{{h.verified || 0}}</b> 条</span>
        <span class="lp-stat warn" v-if="h.still_pending && h.still_pending.length">未生效 <b>{{h.still_pending.length}}</b> 条</span>
        <span class="lp-stat plain" v-if="h.verify_error">{{h.verify_error}}</span>
      </div>
      <div class="lp-exec-res-err" v-if="h.still_pending && h.still_pending.length" style="color:#B45309">未生效公告：{{h.still_pending.join(', ')}}</div>
      <div class="lp-exec-warn" v-if="h.reboot_required">待重启：{{h.reboot_hint}}</div>
      <div class="lp-exec-chunk" v-for="ck in h.chunks" :key="ck.index">
        <div class="lp-exec-chunk-head">
          <span class="mono" :class="ck.ok ? 'is-ok' : 'is-bad'">{{ck.ok ? '✓' : '✗'}} 块 {{ck.index}}</span>
          <span class="mono faint" style="margin-left:8px">{{ck.ids.join(' , ')}}</span>
          <span v-if="ck.no_op" class="faint" style="margin-left:6px">Nothing to do（仓库没有可装更新，公告元数据与包可能不同步）</span>
        </div>
        <pre v-if="ck.tail" class="lp-exec-tail">{{ck.tail}}</pre>
      </div>
    </div>
  </el-dialog>
</div>`,
  data() {
    return {
      hosts: [], kw: '', tagFilter: '', loadingHosts: false, selected: [],
      scanning: false, task: null, key: '', plan: null, sum: {}, loadingPlan: false,
      drawerOpen: false,
      sevFilter: '', hostFilter: '', restartFilter: '', rowKw: '',
      // 修复执行（v2）：确认框 / 进度 / 结果；execRow = 行内逐条执行的作用域（该行公告）
      execDlg: false, execRow: null, execAck: false, execIncludeRestart: false, execStarting: false,
      execKey: '', execTask: null, execResults: [], execResultDlg: false
    }
  },
  computed: {
    // tagOptions 标签过滤下拉：只列主机表里真实出现的标签（去重、去空）
    tagOptions() {
      const seen = {}
      const out = []
      for (const h of this.hosts) {
        const t = String(h.tag || '').trim()
        if (t && !seen[t]) { seen[t] = true; out.push(t) }
      }
      return out
    },
    filteredHosts() {
      const k = (this.kw || '').trim().toLowerCase()
      return this.hosts.filter(h => {
        if (this.tagFilter && String(h.tag || '').trim() !== this.tagFilter) return false
        if (!k) return true
        return window.hostMatchesKeyword ? window.hostMatchesKeyword(h, k) : (
          String(h.name || '').toLowerCase().includes(k) ||
          String(h.ip || '').toLowerCase().includes(k) ||
          String(h.tag || '').toLowerCase().includes(k)
        )
      })
    },
    planHosts() {
      const seen = {}
      const out = []
      for (const r of (this.plan && this.plan.rows) || []) {
        if (!seen[r.host_id]) { seen[r.host_id] = true; out.push({ id: r.host_id, name: r.host_name }) }
      }
      return out
    },
    // aggregatedRows 按公告聚合（一个公告一行）：后端行是「主机×公告×包」的展开，
    // 这里对主机、包与 CVE 编号去重（悬浮看明细），严重级取最高并按降序排列；
    // 任一包建议重启则整条标记（升级命令按公告粒度天然覆盖所有包）。
    aggregatedRows() {
      const byId = new Map()
      for (const r of (this.plan && this.plan.rows) || []) {
        let e = byId.get(r.id)
        if (!e) {
          e = {
            row: { id: r.id, kind: r.kind, severity: r.severity, restart: false, hosts: [], packages: [], cves: [], impacts: [] },
            sev: this.sevRank(r.severity), hosts: {}, pkgs: {}, cves: {}, impacts: {}
          }
          byId.set(r.id, e)
        }
        if (!e.hosts[r.host_id]) {
          e.hosts[r.host_id] = true
          e.row.hosts.push({ id: r.host_id, name: r.host_name, ip: r.host_ip })
        }
        if (!e.pkgs[r.package]) {
          e.pkgs[r.package] = true
          e.row.packages.push({ name: r.package, installed: r.installed, fixed: r.fixed })
        }
        for (const c of r.cves || []) {
          if (!e.cves[c]) { e.cves[c] = true; e.row.cves.push(c) }
        }
        // 修复影响：升级附带的服务重启/中断提示（如升级 docker 会重启守护进程），去重合并
        if (r.impact && !e.impacts[r.impact]) {
          e.impacts[r.impact] = true
          e.row.impacts.push(r.impact)
        }
        if (r.restart) e.row.restart = true
        const rank = this.sevRank(r.severity)
        if (rank > e.sev) { e.sev = rank; e.row.severity = r.severity }
      }
      const list = Array.from(byId.values())
      list.sort((a, b) => (b.sev - a.sev) || String(a.row.id).localeCompare(String(b.row.id)))
      for (const e of list) e.row.cves.sort()
      return list.map(e => e.row)
    },
    restartCount() {
      return this.aggregatedRows.filter(r => r.restart).length
    },
    filteredRows() {
      const k = (this.rowKw || '').trim().toLowerCase()
      return this.aggregatedRows.filter(a => {
        if (this.sevFilter && a.severity !== this.sevFilter) return false
        // 重启属性过滤：生产机不能重启时只看「不需重启」的公告（复制全部修复命令同样只带过滤后的）
        if (this.restartFilter === 'yes' && !a.restart) return false
        if (this.restartFilter === 'no' && a.restart) return false
        if (this.hostFilter && !a.hosts.some(h => h.id === this.hostFilter)) return false
        if (!k) return true
        return String(a.id).toLowerCase().includes(k) ||
          a.cves.some(c => c.toLowerCase().includes(k)) ||
          a.packages.some(p => String(p.name).toLowerCase().includes(k)) ||
          a.hosts.some(h => String(h.name).toLowerCase().includes(k))
      })
    },
    // execPlan 执行范围：行内逐条执行以该行公告为主机来源（execRow），否则回退到当前筛选视图；
    // 需重启的公告默认拦截（勾选放开后不再拦截）。blocked 按「主机×公告」出现次数计。
    execPlan() {
      const rows = this.execRow ? [this.execRow] : this.filteredRows
      const byHost = {}
      let blocked = 0
      for (const r of rows) {
        if (r.restart && !this.execIncludeRestart) { blocked += r.hosts.length; continue }
        for (const h of r.hosts) {
          if (!byHost[h.id]) byHost[h.id] = []
          byHost[h.id].push(r.id)
        }
      }
      const hosts = Object.keys(byHost).map(k => ({ host_id: Number(k), ids: byHost[k] }))
      return { hosts: hosts, advisories: hosts.reduce((n, h) => n + h.ids.length, 0), blocked: blocked }
    },
    // scanPanelVisible 扫描概览面板：扫描中可见；正常完成即收起（用户口径「扫描概览不需要展示」）；
    // 有失败/非 RHEL/元数据缺失的主机时保留可见——异常要看得见，不能随面板一起收起。
    scanPanelVisible() {
      const t = this.task
      if (!t) return false
      if (t.phase === 'running') return true
      return (t.hosts || []).some(h => h.status === 'error' || h.status === 'unsupported' || h.meta_missing)
    },
    // oneClickPlan 一键修复范围（用户口径「去掉人为的一个一个点击」）：当前筛选视图里
    // **无需重启 且 无修复影响** 的条目——涉及重启影响业务（docker 等）与需主机重启的漏洞都排除，
    // 逐条留给人工；排除项按条目计数（供按钮悬浮与开始提示展示）。
    oneClickPlan() {
      const byHost = {}
      let skipRestart = 0, skipImpact = 0
      for (const r of this.filteredRows) {
        if (r.restart) { skipRestart++; continue }
        if (r.impacts && r.impacts.length) { skipImpact++; continue }
        for (const h of r.hosts) {
          if (!byHost[h.id]) byHost[h.id] = []
          byHost[h.id].push(r.id)
        }
      }
      const hosts = Object.keys(byHost).map(k => ({ host_id: Number(k), ids: byHost[k] }))
      return { hosts: hosts, advisories: hosts.reduce((n, h) => n + h.ids.length, 0), skipRestart: skipRestart, skipImpact: skipImpact }
    },
    // execIds 本次执行覆盖的公告号（行内逐条=单条）：确认框里展示真实命令用，替代「…」通用占位
    execIds() {
      return this.planLabel(this.execPlan)
    },
    // execImpactText 本次执行涉及的「修复影响」（去重合并）：修复即执行（无复制步骤），
    // 影响必须在执行路径上看得见——确认框与开始提示都带上（行内=该行，回退视图全部）。
    execImpactText() {
      const rows = this.execRow ? [this.execRow] : this.filteredRows
      const out = []
      for (const r of rows) {
        for (const t of r.impacts || []) {
          if (out.indexOf(t) < 0) out.push(t)
        }
      }
      return out
    }
  },
  watch: { pageActive(active) { if (active) this.loadHosts() } },
  mounted() { this.loadHosts() },
  beforeUnmount() { this.stopPolling(); this.stopExecPolling() },
  methods: {
    hostLabel(row) { return window.hostDisplayName ? window.hostDisplayName(row) : (row?.name || '') },
    fmtMs(ms) {
      if (!ms) return '0s'
      return ms < 1000 ? ms + 'ms' : (ms / 1000).toFixed(1) + 's'
    },
    hostOS(row) {
      try { return (JSON.parse(row.info_json || '{}') || {}).os || '' } catch (e) { return '' }
    },
    // isSupportedOS 判定支持范围：RHEL 系（含 CentOS/Rocky/Alma/Oracle）与 Debian/Ubuntu 系
    // （含探活快照里的 Debian/Ubuntu/Mint 字样）；其余标「不支持」。
    isSupportedOS(os) {
      return /rhel|red hat|centos|rocky|alma|oracle|enterprise linux|debian|ubuntu|linuxmint|mint|pop!?_?os|kali/i.test(String(os || ''))
    },
    loadHosts() {
      return queryList(this, '/hosts', { all: 1 }, rows => {
        const byId = new Map(rows.map(h => [h.id, h]))
        this.selected = this.selected.map(h => byId.get(h.id)).filter(Boolean)
        this.hosts = rows
      }, 'loadingHosts')
    },
    onSelectionChange(rows) { this.selected = (rows || []).filter(h => this.hosts.some(current => current.id === h.id)) },
    // startScan 生成修复计划：已有扫描在跑则只重新打开抽屉看进度，不重复起任务
    async startScan() {
      const running = this.scanning || (this.task && this.task.phase === 'running')
      if (running) { this.drawerOpen = true; return }
      const ids = this.selected.map(h => h.id)
      if (!ids.length) { this.$message.warning('请先勾选要扫描的主机'); return }
      this.scanning = true
      this.task = null
      this.plan = null
      this.sum = {}
      this.execTask = null // 新一轮扫描：旧的执行进度一起清掉
      this.execResults = []
      this.drawerOpen = true // 抽屉即开：进度与结果都在这看
      try {
        const r = await api.post('/linuxpatch/scan', { host_ids: ids })
        if (!r || r.code !== 0) { this.$message.error((r && r.message) || '启动扫描失败'); return }
        this.key = (r.data && r.data.key) || ''
        this.startPolling()
      } catch (e) { /* 拦截器已提示 */ } finally { this.scanning = false }
    },
    startPolling() {
      this.stopPolling()
      this.timer = setInterval(async () => {
        try {
          const r = await api.get('/linuxpatch/progress', { params: { key: this.key } })
          if (r && r.code === 0 && r.data && r.data.found) this.applyProgress(r.data.status)
        } catch (e) { /* 进度是旁路信息 */ }
      }, 800)
    },
    stopPolling() {
      if (this.timer) { clearInterval(this.timer); this.timer = null }
    },
    applyProgress(st) {
      this.task = st
      if (st && st.phase === 'done') {
        this.stopPolling()
        this.fetchPlan()
      }
    },
    async fetchPlan() {
      this.loadingPlan = true
      try {
        const r = await api.get('/linuxpatch/plan', { params: { key: this.key } })
        if (r && r.code === 0) {
          this.plan = { rows: (r.data && r.data.rows) || [] }
          this.sum = (r.data && r.data.summary) || {}
        }
      } catch (e) { /* 拦截器已提示 */ } finally { this.loadingPlan = false }
    },
    // ===== 修复执行（v2）：行内逐条（openExec(row)）→ 后台执行（轮询）→ 自动验证 → 结果明细 =====
    // planLabel 执行计划里的公告号（去重、逗号连接）——提示文案与确认框命令都用它填真实值。
    planLabel(pl) {
      const ids = []
      for (const h of (pl && pl.hosts) || []) {
        for (const id of h.ids || []) if (ids.indexOf(id) < 0) ids.push(id)
      }
      return ids.join(',')
    },
    // openExec 行内「修复」：非需重启公告直接执行（不弹确认框，用户口径「非需要重启不需要出现这个弹框」）；
    // 需重启公告弹确认框说明拦截，勾选放开 + 显式确认后才执行。
    openExec(row) {
      if (!this.plan || !row) return
      this.execRow = row
      this.execIncludeRestart = false
      if (!row.restart) {
        this.execAck = true
        this.startExec()
        return
      }
      this.execAck = false
      this.execDlg = true
    },
    async startExec() {
      await this.execSubmit(this.execPlan, this.execIncludeRestart, '', (this.execImpactText || []).slice())
    },
    // oneClickExec 一键修复（用户口径「去掉人为的一个一个点击」）：批量执行当前视图里的干净条目——
    // 需主机重启、涉及重启影响业务的都排除（逐条留给人工）；直连提交（干净条目不弹确认框），
    // 实时进度走既有执行面板（等待中/修复中/已完成），完成后自动验证 + 卡片。
    async oneClickExec() {
      const pl = this.oneClickPlan
      if (!pl.advisories) {
        this.$message.warning('没有可一键修复的条目（需重启 / 影响业务的请逐条点「修复」处理）')
        return
      }
      const note = '，跳过 需重启 ' + pl.skipRestart + ' 条' + (pl.skipImpact ? '、影响业务 ' + pl.skipImpact + ' 条' : '')
      await this.execSubmit(pl, false, '一键修复', [], note)
    },
    // execSubmit 提交执行（行内直连 / 需重启确认框 / 一键修复共用）：displayLabel 为空时用公告号列表。
    async execSubmit(pl, includeRestart, displayLabel, impacts, extraNote) {
      if (!pl.advisories) { this.$message.warning('当前视图没有可执行的公告'); return }
      const ids = this.planLabel(pl)
      const label = displayLabel || ids
      this._execLabel = label
      this.execStarting = true
      try {
        const r = await api.post('/linuxpatch/execute', {
          key: this.key, hosts: pl.hosts, include_restart: includeRestart
        })
        if (!r || r.code !== 0) { this.$message.error((r && r.message) || '启动执行失败'); return }
        this.execDlg = false
        this.execRow = null
        this.execKey = (r.data && r.data.key) || ''
        this.execTask = null
        this.execResults = []
        this._execDone = false // 新一轮执行：完成提示与刷新各触发一次
        this.drawerOpen = true
        const blocked = (r.data && r.data.blocked) || 0
        this.$message.success('已开始执行 ' + (label || '修复任务') + '（' + pl.hosts.length + ' 台主机' +
          (extraNote || '') + (blocked ? ('，拦截 ' + blocked + ' 条需重启') : '') + '）' +
          ((impacts || []).length ? (' · ' + impacts.join('；')) : ''))
        this.startExecPolling()
      } catch (e) { /* 拦截器已提示 */ } finally { this.execStarting = false }
    },
    startExecPolling() {
      this.stopExecPolling()
      this.execTimer = setInterval(async () => {
        try {
          const r = await api.get('/linuxpatch/execute/progress', { params: { key: this.execKey } })
          if (r && r.code === 0 && r.data && r.data.found) this.applyExecProgress(r.data.status)
        } catch (e) { /* 进度是旁路信息 */ }
      }, 800)
    },
    stopExecPolling() {
      if (this.execTimer) { clearInterval(this.execTimer); this.execTimer = null }
    },
    // execDoneText 执行完成提示：带对应信息（公告号/已验证/未生效/待重启/失败台数），不用通用值。
    execDoneText(st) {
      const hosts = (st && st.hosts) || []
      let verified = 0, still = 0, reboot = 0, vfail = 0
      for (const h of hosts) {
        verified += (h.verified || 0)
        still += (h.still_pending || 0)
        if (h.reboot_required) reboot++
        if (h.verify_error) vfail++
      }
      let t = '修复完成' + (this._execLabel ? '（' + this._execLabel + '）' : '') + '：已验证 ' + verified + ' 条'
      if (still) t += ' · 未生效 ' + still + ' 条（看结果明细）'
      if (vfail) t += ' · ' + vfail + ' 台验证未完成'
      if (st && st.failed) t += ' · ' + st.failed + ' 台执行失败（看结果明细）'
      if (reboot) t += ' · ' + reboot + ' 台待重启（重启由人工安排）'
      if (!still && !vfail && !reboot && !(st && st.failed)) t += '，全部生效'
      return t
    },
    // notifyExecDone 修复完成卡片通知（用户口径「修复完成改成一个卡片通知，持续 2 秒，点击查看详情弹框」）：
    // 内容带对应信息（公告号/已验证/未生效/待重启）；点击打开执行结果弹框。
    notifyExecDone(st) {
      if (!this.$notify) return
      const bad = st.failed || (st.hosts || []).some(h => (h.still_pending || 0) > 0 || h.verify_error)
      this.$notify({
        title: '修复完成（点击查看详情）',
        message: this.execDoneText(st),
        type: bad ? 'warning' : 'success',
        duration: 2000,
        onClick: () => this.openExecResult()
      })
    },
    // openExecResult 打开执行结果弹框（完成卡片点击入口；结果未拉取时先拉）。
    openExecResult() {
      this.execResultDlg = true
      if (!this.execResults.length) this.fetchExecResult()
    },
    applyExecProgress(st) {
      this.execTask = st
      if (st && st.phase === 'done' && !this._execDone) {
        this._execDone = true
        this.stopExecPolling()
        this.fetchExecResult()
        // 自动验证已用新扫描刷新了计划行：同步拉一次，修好的从表里消失（用户口径「执行之后自行验证」）
        this.fetchPlan()
        // 完成通知改为 2 秒卡片：不再自动弹结果框、不再弹 toast（面板也随之收起，见模板条件）
        this.notifyExecDone(st)
      }
    },
    async fetchExecResult() {
      try {
        const r = await api.get('/linuxpatch/execute/result', { params: { key: this.execKey } })
        if (r && r.code === 0) this.execResults = (r.data && r.data.hosts) || []
      } catch (e) { /* 拦截器已提示 */ }
    },
    execHostCls(h) {
      if (h.status === 'done' && !h.fail) return 'is-done'
      if (h.status === 'running') return 'is-active'
      return ''
    },
    execHostText(h) {
      if (h.verifying) return '自动验证中…'
      switch (h.status) {
        case 'pending': return '等待执行'
        case 'running':
          return '执行中… 第 ' + (h.chunk_now || 0) + '/' + h.chunks + ' 块' +
            (h.ok ? (' · 成功 ' + h.ok) : '') + (h.fail ? (' · 失败 ' + h.fail) : '')
        case 'done':
          var t = '完成 · 公告 ' + h.advisories + ' 条 · 已验证 ' + (h.verified || 0)
          if (h.still_pending) t += ' · 未生效 ' + h.still_pending
          if (h.verify_error) t += ' · 验证未完成'
          if (h.history_id) t += ' · 事务 #' + h.history_id
          return t
        default: return h.error || '执行失败'
      }
    },
    hostCls(h) {
      if (h.status === 'done') return 'is-done'
      if (h.status === 'running') return 'is-active'
      return ''
    },
    hostStatusText(h) {
      switch (h.status) {
        case 'pending': return '等待扫描'
        case 'running': return '扫描中…'
        case 'done': return h.error ? ('完成 · ' + h.error) : ('完成 · 待修复 ' + h.count + ' 条')
        case 'unsupported': return '不支持：' + (h.error || '非 RHEL 系')
        default: return h.error || '失败'
      }
    },
    sevLabel(s) {
      return { Critical: '严重', Important: '重要', Moderate: '中等', Low: '低', Unknown: '未知' }[s] || s
    },
    sevTagType(s) {
      return { Critical: 'danger', Important: 'warning', Moderate: 'primary', Low: 'info' }[s] || 'info'
    },
    // sevRank 严重级排序权重（聚合行取最高用）；行内复制修复/检测按钮已移除——
    // 行内「修复」直接远程执行（openExec(row)），批量复制走 copyAllFix（同为公告粒度）。
    sevRank(s) {
      return { Critical: 4, Important: 3, Moderate: 2, Low: 1 }[s] || 0
    },
    async copyCmd(text, label) {
      try {
        await navigator.clipboard.writeText(text)
        this.$message.success(label + '已复制：' + text)
      } catch (e) {
        this.$message.warning('复制失败，请手动复制：' + text)
      }
    },
    // copyAllFix 汇总脚本：按发行版族出对应升级命令（RHEL 系 advisory 升级 / Debian·Ubuntu
    // 按包定向升级），末尾按族附整体复核。聚合后的行本身一个条目一条。
    async copyAllFix() {
      const rows = this.filteredRows || []
      if (!rows.length) { this.$message.warning('当前没有可复制的公告'); return }
      const hasApt = rows.some(r => r.kind === 'APT')
      const hasRpm = rows.some(r => r.kind !== 'APT')
      const cmds = rows.map(r => {
        const cmd = r.kind === 'APT'
          ? ('apt-get -y install --only-upgrade ' + r.id)
          : ('dnf upgrade --advisory=' + r.id)
        // 修复影响附在命令后作注释：人工执行前一眼能看到（如「会重启 Docker」）
        return cmd + ((r.impacts && r.impacts.length) ? ('  # ' + r.impacts.join('；')) : '')
      })
      let text = '# infra-ops 修复计划（' + rows.length + ' 条，按需分批执行）\n' + cmds.join('\n')
      if (hasRpm) text += '\n# RHEL 系升级后复核（应无输出）\ndnf -q updateinfo list --security'
      if (hasApt) text += '\n# Debian/Ubuntu 升级后复核（-security 条目应消失）\napt list --upgradable 2>/dev/null | grep -i security'
      await this.copyCmd(text, '修复命令（' + rows.length + ' 条）')
    }
  }
}
