// 主机安全审计（RHEL 兼容系：Rocky / AlmaLinux / CentOS / Alibaba Cloud Linux / Anolis）：
// SSH 只读采集 → 规则判定 → 报告 + AI 融合安全报告。
//
// 安全口径（用户拍板）：AI 永不接触主机——平台内置一段固定只读脚本经 SSH 采集
// （前端只能选主机，没有任何入口传自定义命令），原始文本回本地后由规则层判定；
// AI 只对「拉回本地的发现项 + 证据原文」做解读，且结论必须能对上证据。
//
// 交互：主机列表每行三个入口——「采集 / 分析 / 记录」。
// 采集 = SSH 只读采集 + 规则判定并落库（后台任务，800ms 轮询回填「最近采集」列）；
// 分析 = 打开最近一次采集结果并直接跑 AI 解读（等于在结果抽屉里点「AI 安全报告」）；
// 记录 = 这台主机的历史报告列表。三者共用同一个结果抽屉。
// 「最近采集」列进入页面就有内容（GET /hostsec/latest 一次拉全），点这一格看采集结果——
// 不再需要单独的「最近」按钮。
// 「AI 安全报告」在弹框里走 SSE 流式输出（点遮罩不关，只能 ✕/ESC）。
// 原始采集文本随报告入库（展示与 AI 融合分析的素材同源；另落盘 raw.txt 供随时核对）。
//
// AI 安全报告的输出是固定结构的 Markdown，必须渲染成 HTML（renderMd）：早期直接用
// {{文本}} 插值，用户看到的是 `##`、`**` 原文。命令给在代码块里，并带一键复制。

// Markdown 渲染与 HTML 转义已抽到 /static/markdown.js（文档速览页共用同一份实现）。
// 这里用局部别名接住，页面内部的 renderMd / escapeHtml 调用点不用改。
// 必须用 var 不能用 const：markdown.js 已经把 escapeHtml / renderMd 定义成全局函数，
// 同一作用域里再 const 同名会抛 SyntaxError，整个页面脚本都不会执行（门禁会先炸）。
var escapeHtml = window.escapeHtmlText
var renderMd = window.renderMarkdown

window.HostsecPage = {
  props: ['page', 'versionData', 'pageActive'],
  template: `
<div class="tool-page tool-page--hostsec">
  <section class="tool-intro">
    <div class="tool-intro-copy">
      <span class="tool-eyebrow">HOST SECURITY AUDIT</span>
      <h1>主机安全</h1>
      <p>RHEL 系只读体检（Rocky 9/10 · AlmaLinux · CentOS · Alibaba Cloud Linux 3）· 审计设施 · 登录爆破 · 提权路径 · SSH 配置 · SELinux · 防火墙 · 文件提权面 · 加固抽查 · 系统自启项 · AI 融合报告</p>
    </div>
    <div class="tool-intro-stats">
      <div class="tool-mini-stat"><span>纳管主机</span><strong>{{hosts.length}}</strong></div>
      <div class="tool-mini-stat"><span>已选</span><strong>{{selected.length}}</strong></div>
    </div>
  </section>

  <!-- 主机列表：每台主机自带「分析 / 最近 / 记录」三个入口，结果一律走抽屉与弹框，不在页面上铺开 -->
  <div class="page-card tool-panel">
    <div class="card-header">
      <div class="tool-list-title">
        <span class="title">主机列表</span>
        <span class="tool-list-sub">支持 RHEL 系（Rocky / AlmaLinux / CentOS / Alibaba Cloud Linux；其余单独标注「不支持」）；采集全程只读，不在主机上留任何文件；原始采集文本只存本机最近一次</span>
      </div>
      <div class="header-extra">
        <el-select v-model="tagFilter" multiple collapse-tags collapse-tags-tooltip clearable
          size="small" placeholder="按标签筛选" style="width:190px" class="hs-tag-filter">
          <el-option v-for="o in tagOptions" :key="o.value" :label="o.label" :value="o.value" />
        </el-select>
        <el-input v-model="kw" size="small" clearable prefix-icon="Search" placeholder="搜索主机名 / IP" style="width:200px" />
        <el-button size="small" :disabled="selected.length < 2 || !!fusionLoading" @click="openFusion">
          融合分析{{ selected.length > 1 ? '（' + selected.length + '）' : '' }}
        </el-button>
        <el-button size="small" @click="openFusionHistory">分析记录</el-button>
        <el-button size="small" :loading="scanBusy" type="primary" @click="startScan">采集所选</el-button>
      </div>
    </div>
    <div class="hs-host-wrap">
      <el-table :data="filteredHosts" size="small" class="hosts-table" height="100%" v-loading="loadingHosts"
        @selection-change="onSelectionChange" row-key="id">
        <el-table-column type="selection" width="42" reserve-selection />
        <el-table-column label="主机" min-width="180">
          <template #default="{row}"><span style="font-weight:600">{{hostLabel(row)}}</span>
            <span class="mono" style="font-size:12px;color:#9CA3AF;margin-left:8px">{{row.ip}}</span></template>
        </el-table-column>
        <el-table-column label="系统" min-width="160">
          <template #default="{row}"><span class="mono" style="font-size:12px">{{hostOS(row) || '-'}}</span></template>
        </el-table-column>
        <el-table-column label="标签" min-width="100">
          <template #default="{row}"><span style="color:#6B7280">{{row.tag || '-'}}</span></template>
        </el-table-column>
        <!-- 最近采集：进入页面就填好（后端一次拉回所有主机的最近报告），点这一格看采集结果。
             本会话正在跑/刚跑完的状态优先，因为它比历史记录更新。 -->
        <el-table-column label="最近采集" min-width="230">
          <template #default="{row}">
            <template v-if="rowState[row.id] && rowState[row.id].status === 'done'">
              <span v-if="rowState[row.id].danger" class="hs-count danger">{{rowState[row.id].danger}} danger</span>
              <span v-if="rowState[row.id].warn" class="hs-count warn">{{rowState[row.id].warn}} warn</span>
              <span v-if="!rowState[row.id].danger && !rowState[row.id].warn" class="action-badge other">未见异常</span>
              <span class="hs-latest-at mono">{{rowState[row.id].at}}</span>
            </template>
            <span v-else-if="rowState[row.id]" class="hs-latest-run">{{rowStatusText(row)}}</span>
            <div v-else-if="latestMap[row.id]" class="hs-latest-cell" data-infra-tip="点击查看采集结果" @click="openLatestReport(row)">
              <span v-if="latestMap[row.id].danger" class="hs-count danger">{{latestMap[row.id].danger}} danger</span>
              <span v-if="latestMap[row.id].warn" class="hs-count warn">{{latestMap[row.id].warn}} warn</span>
              <span v-if="!latestMap[row.id].danger && !latestMap[row.id].warn" class="action-badge other">未见异常</span>
              <span class="hs-latest-at mono">{{latestMap[row.id].created_at}}</span>
            </div>
            <span v-else class="hs-latest-none" @click="openLatestReport(row)">未采集</span>
          </template>
        </el-table-column>
        <el-table-column label="操作" width="210" fixed="right">
          <template #default="{row}">
            <el-button size="small" type="primary" plain :loading="isScanning(row)" @click="analyzeOne(row)">采集</el-button>
            <el-button size="small" :disabled="!latestMap[row.id] && !rowState[row.id]" @click="analyzeLatest(row)">分析</el-button>
            <el-button size="small" @click="openRecords(row)">记录</el-button>
          </template>
        </el-table-column>
      </el-table>
    </div>
  </div>

  <!-- 体检结果抽屉：发现项按等级排序 + AI 安全报告入口 -->
  <el-drawer v-model="reportOpen" size="62%" :title="reportTitle" class="hs-report-drawer">
    <div class="hs-report" v-if="active">
      <div class="hs-report-head">
        <span class="hs-report-meta">{{active.os || '未知系统'}} · 体检时间 {{active.marked_at}}</span>
        <span class="hs-count danger" v-if="countLevel(active,'danger')">{{countLevel(active,'danger')}} danger</span>
        <span class="hs-count warn" v-if="countLevel(active,'warn')">{{countLevel(active,'warn')}} warn</span>
        <el-button size="small" type="primary" :disabled="!!aiLoading || !active.report_id" @click="openNote(active, 'start')">AI 安全报告</el-button>
      </div>
      <!-- 原始采集文本的落盘位置（后端本次分析写入；历史报告没有此项——那时的原文已被后一次覆盖） -->
      <div class="hs-raw-hint" v-if="active.raw_path">
        原始采集文本（本机只保留最近一次）：<span class="mono">{{active.raw_path}}</span>
      </div>
      <!-- 两个视角：发现项（规则判定）/ 系统自启项（重启后会自动起来的东西）。
           入侵处置的实际顺序是先看自启项——进程重启就没了，能活下来的只有这些入口。 -->
      <div class="hs-report-switch">
        <el-radio-group v-model="reportTab" size="small" @change="onReportTabChange">
          <el-radio-button value="findings">发现项 · {{ (active.findings || []).length }}</el-radio-button>
          <el-radio-button value="autostart">系统自启项<span v-if="autostart.loaded"> · {{ autostart.items.length }}</span></el-radio-button>
        </el-radio-group>
        <span class="hs-report-switch-hint" v-if="reportTab==='autostart'">
          <template v-if="autostart.updated_at">采集于 {{ autostart.updated_at }} · </template>重启后会自动起来的入口（systemd / cron / at / rc.local / 容器 / 内核模块），按风险排序
        </span>
      </div>
      <div class="hs-report-body" v-show="reportTab==='findings'">
        <div class="hs-finding" v-for="(f, i) in (active.findings || [])" :key="i" :class="'is-' + f.level">
          <div class="hs-finding-head" @click="toggleEv(active.host_id, i)">
            <span class="hs-dot"></span>
            <span class="action-badge" :class="badgeCls(f.level)">{{levelText(f.level)}}</span>
            <span class="hs-finding-module" v-if="f.module">{{f.module}}</span>
            <span class="hs-finding-title">{{f.title}}</span>
            <span class="hs-finding-toggle">{{openEv[active.host_id + '-' + i] ? '收起' : (f.evidence && f.evidence.length ? '证据 ' + f.evidence.length + ' 条 ▸' : '')}}</span>
          </div>
          <div class="hs-finding-body" v-if="openEv[active.host_id + '-' + i]">
            <div class="hs-finding-detail" v-if="f.detail">{{f.detail}}</div>
            <pre class="hs-evidence" v-for="(e, j) in (f.evidence || [])" :key="j">{{e}}</pre>
            <!-- 建议里的命令给成代码块 + 一键复制：人工执行时不用手敲 -->
            <div class="hs-advice" v-if="f.advice">
              <div class="hs-advice-label"><b>建议</b>（平台只给命令，不代执行）</div>
              <div class="hs-advice-cmd">
                <pre>{{f.advice}}</pre>
                <el-button size="small" text @click="copyText(f.advice)">复制</el-button>
              </div>
            </div>
          </div>
        </div>
      </div>

      <!-- 系统自启项：从该主机最近一次采集的快照现算（不额外上机执行命令），
           历史报告的页签读的也是这份最新快照，所以上面标注采集时间，不冒充历史时点。 -->
      <div class="hs-autostart" v-if="reportTab==='autostart'" v-loading="autostart.loading">
        <div class="hs-autostart-empty" v-if="!autostart.loading && !autostart.items.length">
          <template v-if="autostart.updated_at">这次采集没有解析到任何自启项</template>
          <template v-else>这台主机还没有采集记录，先回列表点「采集」</template>
        </div>
        <el-table v-else :data="autostart.items" size="small" max-height="64vh" class="hs-autostart-table">
          <el-table-column label="" width="64" fixed>
            <template #default="{row}">
              <span v-if="row.risk" class="hs-auto-badge" :class="'is-' + row.risk">{{ row.risk === 'danger' ? '高危' : '复核' }}</span>
              <span v-else class="hs-auto-ok">—</span>
            </template>
          </el-table-column>
          <el-table-column label="来源" width="110">
            <template #default="{row}"><span class="hs-auto-src">{{ autoSourceText(row.source) }}</span></template>
          </el-table-column>
          <el-table-column label="名称 / 触发条件" min-width="180">
            <template #default="{row}"><span class="mono" style="font-size:12px">{{ row.name }}</span></template>
          </el-table-column>
          <el-table-column label="执行的命令 / 脚本" min-width="300" class-name="infra-overflow">
            <template #default="{row}"><span class="mono" style="font-size:12px">{{ row.target || '-' }}</span></template>
          </el-table-column>
          <el-table-column label="用户" width="78">
            <template #default="{row}"><span class="mono" style="font-size:12px">{{ row.user || '-' }}</span></template>
          </el-table-column>
          <el-table-column label="说明" min-width="220" class-name="infra-overflow">
            <template #default="{row}"><span style="font-size:12px;color:var(--text-sub)">{{ row.note || '-' }}</span></template>
          </el-table-column>
        </el-table>
      </div>
    </div>
  </el-drawer>

  <!-- AI 安全报告弹框：SSE 流式输出，融合分析结论必须能对上抽屉里的证据。
       尺寸按用户口径：宽 85%、高 80vh、上下各留 10%（top=10vh，高度在样式里定）。
       防误点：点遮罩不关（close-on-click-modal=false），只能点右上角 ✕ 或按 ESC 关。 -->
  <el-dialog v-model="aiOpen" width="85%" top="10vh" class="hs-ai-dialog"
    :close-on-click-modal="false" :close-on-press-escape="true">
    <!-- 标题左侧挂生成状态：生成中（呼吸蓝）→ 生成完毕（绿）；结束后另有全局提示 -->
    <template #header>
      <div class="hs-ai-title">
        <span>{{aiDialogTitle}}</span>
        <span v-if="aiLoading" class="hs-ai-status is-run">生成中</span>
        <span v-else-if="aiDone" class="hs-ai-status is-done">生成完毕</span>
      </div>
    </template>
    <div class="hs-ai">
      <div class="hs-ai-head"><span class="hs-ai-mark"></span>
        <span class="hs-ai-head-text">AI 安全报告（规则发现项 + 采集回本机的原始素材做融合关联分析，不接触主机）</span>
        <el-button size="small" class="hs-ai-note-btn" :disabled="!!aiLoading || !active || !active.report_id"
          @click="openNote(active, 'append')">补充背景并重新分析</el-button>
        <el-button size="small" class="hs-ai-export" :disabled="!aiReady" @click="exportAI">导出 MD</el-button>
      </div>
      <!-- 已生效的补充背景要显示出来：否则「同一份报告两次结论不同」无法解释 -->
      <div class="hs-ai-note" v-if="currentNote">
        <span class="hs-ai-note-label">已附加背景</span>
        <span class="hs-ai-note-text" :data-infra-value="currentNote">{{ currentNote }}</span>
      </div>
      <!-- v-html 渲染 renderMd 的结果：模型输出的是 Markdown（含围栏代码块），代码块右上角带「复制」。
           流式 delta 贴着底才自动滚（onAiScroll 记 aiPin），用户回翻历史时不抢滚动条。 -->
      <div ref="aiBody" class="hs-ai-body md-body" v-html="aiHtml" @click="onAiClick" @scroll="onAiScroll"></div>
      <span v-if="aiLoading" class="hs-ai-wait">▍</span>
      <div class="hs-ai-err" v-if="aiError">AI 安全报告失败：{{aiError}}</div>
    </div>
  </el-dialog>

  <!-- 集群融合分析：勾选多台后，把各自的报告做跨机对比（多数=基线、个别=异常） -->
  <el-dialog v-model="fusionOpen" width="85%" top="10vh" class="hs-ai-dialog"
    :close-on-click-modal="false" :close-on-press-escape="true" @close="closeFusion">
    <template #header>
      <div class="hs-ai-title">
        <span>{{ fusionTitle || ('集群融合分析 · ' + selected.length + ' 台') }}</span>
        <span v-if="fusionLoading" class="hs-ai-status is-run">分析中</span>
        <span v-else-if="fusionDone" class="hs-ai-status is-done">分析完毕</span>
      </div>
    </template>
    <div class="hs-ai">
      <div class="hs-ai-head"><span class="hs-ai-mark"></span>
        <span class="hs-ai-head-text">跨机对比：多数主机有的是基线，只有个别主机有的才是偏离基线（优先排查）</span>
        <el-button size="small" class="hs-ai-note-btn" :disabled="!!fusionLoading" @click="runFusion">重新分析</el-button>
        <el-button size="small" class="hs-ai-export" :disabled="!fusionText" @click="exportFusion">导出 MD</el-button>
      </div>
      <div ref="fusionBody" class="hs-ai-body md-body" v-html="fusionHtml" @scroll="onFusionScroll"></div>
      <span v-if="fusionLoading" class="hs-ai-wait">▍</span>
      <div class="hs-ai-err" v-if="fusionError">融合分析失败：{{ fusionError }}</div>
    </div>
  </el-dialog>

  <!-- 融合分析记录：关闭弹框后还能回来查看，也可删除 -->
  <el-dialog v-model="fusionHistOpen" title="融合分析记录" width="760px" class="hs-fuse-dialog">
    <div class="hs-fuse-list" v-loading="fusionHistLoading">
      <div v-if="!fusionHistory.length" class="hs-fuse-empty">
        还没有融合分析记录。勾选 2 台以上主机点「融合分析」，完成后会自动存一份。
      </div>
      <div v-for="it in fusionHistory" :key="it.id" class="hs-fuse-item">
        <div class="hs-fuse-main">
          <span class="hs-fuse-id">#{{ it.id }}</span>
          <span class="hs-fuse-time mono">{{ it.created_at }}</span>
          <span class="hs-fuse-hosts" :data-infra-value="it.host_names">{{ it.host_count }} 台 · {{ it.host_names }}</span>
        </div>
        <div class="hs-fuse-ops">
          <el-button text size="small" type="primary" @click="viewFusion(it)">查看</el-button>
          <el-button text size="small" type="danger" @click="delFusion(it)">删除</el-button>
        </div>
      </div>
    </div>
    <template #footer><el-button @click="fusionHistOpen = false">关闭</el-button></template>
  </el-dialog>

  <!-- 补充背景弹框：分析前（start）与结果后追加（append）共用同一个入口。
       只对当前报告生效 —— note 按 report_id 记在内存里，不跨报告、不落库
       （报告本身就是时点快照，给历史报告挂一份新背景反而会把结论说混）。 -->
  <el-dialog v-model="noteOpen" :title="noteMode === 'append' ? '补充背景并重新分析' : 'AI 分析前的补充说明'"
    width="560px" class="hs-note-dialog" append-to-body>
    <p class="hs-note-tip">这里写<b>单机采集不到</b>的信息，AI 会据此修正风险判定
      （例如把「0.0.0.0 监听 22」按「仅安全组内可达」重判）。留空则完全按采集事实分析。</p>
    <el-input v-model="noteDraft" type="textarea" :rows="6" maxlength="2000" show-word-limit
      placeholder="可留空。例：阿里云 ECS，安全组仅放通 22/443，22 限公司出口 IP；3306 只监听内网；该账户为业务必需" />
    <template #footer>
      <el-button @click="noteOpen = false">取消</el-button>
      <el-button v-if="noteMode === 'start'" @click="skipNote">跳过直接分析</el-button>
      <el-button type="primary" :loading="!!aiLoading" @click="confirmNote">
        {{ noteMode === 'append' ? '重新分析' : '开始分析' }}
      </el-button>
    </template>
  </el-dialog>

  <!-- 该主机的历史报告（点行展开同一条抽屉） -->
  <el-drawer v-model="historyOpen" :title="historyTitle" size="420px">
    <div class="hs-history" v-if="historyHosts.length">
      <div class="hs-history-host" v-for="g in historyHosts" :key="g.host_id">
        <div class="hs-history-title mono">{{g.host_name}} · {{g.host_ip}}</div>
        <div class="es-imp-filelist">
          <div class="es-imp-file hs-history-item" v-for="it in g.items" :key="it.id" @click="openHistory(it)">
            <span>{{it.created_at}}</span>
            <span class="mono">{{it.os}}</span>
          </div>
        </div>
      </div>
    </div>
    <div v-else class="empty-state">该主机暂无历史报告（点「分析」后会留档在这里）</div>
  </el-drawer>
</div>`,
  data() {
    return {
      hosts: [], kw: '', tagFilter: [], loadingHosts: false, selected: [],
      // latestMap 主机 id → 最近一次采集摘要（进入页面时一次拉回，状态列直接用它）
      latestMap: {},
      scanBusy: false, pollKey: '', timer: null,
      // 融合分析：把勾选主机的报告合成一份集群视角报告（多数=基线、个别=异常）
      fusionOpen: false, fusionText: '', fusionError: '', fusionLoading: '', fusionDone: false, fusionPin: true,
      // fusionSSE 保留句柄：关闭弹框要能中断请求，否则 loading 卡住、按钮永远禁用（用户反馈的问题）
      fusionSSE: null, fusionTitle: '',
      fusionHistOpen: false, fusionHistLoading: false, fusionHistory: [],
      // rowState 按主机记录本次会话的分析状态（分析中/结果计数/失败原因）：结果不再铺在页面上，
      // 反馈只能落在这一行的「最近状态」列上
      rowState: {}, openEv: {},
      historyOpen: false, history: [],
      aiLoading: '', aiText: {}, aiError: '',
      // aiDone 控制「生成完毕」徽标；aiPin=是否贴着输出底部（自动滚动只在贴底时跟随）
      aiDone: false, aiPin: true,
      // aiNote：report_id → 使用者补充的「采集不到的背景」（安全组 / 网络边界 / 已知例外）。
      // 只对当前这份报告生效，放内存即可（报告本身也是时点快照）。
      aiNote: {},
      // 补充说明弹框：start=分析前，append=结果后追加并重算
      noteOpen: false, noteDraft: '', noteMode: 'start', noteFor: null,
      // 结果走抽屉、AI 安全报告走弹框：不把大段内容直接铺在页面上，避免和菜单/页面布局互相挤压
      reportOpen: false, active: null, aiOpen: false,
      // 报告抽屉两个视角：findings=规则发现项，autostart=系统自启项（重启后会自动起来的入口）
      reportTab: 'findings',
      autostart: { loading: false, loaded: false, items: [], updated_at: '', danger: 0, warn: 0 }
    }
  },
  computed: {
    // tagOptions 标签筛选的可选项：从已加载的主机里去重（标签是自由文本，没有固定枚举）。
    // 空标签单独归一类「未打标签」——让人能专门筛出「还没归类」的机器。
    tagOptions() {
      const cnt = new Map()
      for (const h of this.hosts) {
        const k = String(h.tag || '').trim()
        cnt.set(k, (cnt.get(k) || 0) + 1)
      }
      return [...cnt.entries()]
        .sort((a, b) => (a[0] === '' ? 1 : b[0] === '' ? -1 : a[0].localeCompare(b[0], 'zh')))
        .map(([k, n]) => ({ value: k || NO_TAG, label: (k || '未打标签') + '（' + n + '）' }))
    },
    filteredHosts() {
      const k = this.kw.trim().toLowerCase()
      const tags = this.tagFilter
      return this.hosts.filter(h => {
        if (tags.length) {
          const key = String(h.tag || '').trim() || NO_TAG
          if (tags.indexOf(key) < 0) return false
        }
        if (!k) return true
        return window.hostMatchesKeyword ? window.hostMatchesKeyword(h, k) : (String(h.name || '').toLowerCase().includes(k) || String(h.ip || '').includes(k))
      })
    },
    // reportTitle / aiDialogTitle / aiHtml / historyTitle 必须是 computed：模板里作 `:title` / `v-html` 裸引用
    reportTitle() {
      const h = this.active
      return h ? (h.host_name + ' · 体检结果') : '体检结果'
    },
    aiDialogTitle() {
      const h = this.active
      return 'AI 安全报告' + (h ? ' · ' + h.host_name : '')
    },
    // aiHtml 把流式文本渲染成 HTML（renderMd 先转义再套标签）；模板用 v-html 插入
    aiHtml() {
      const h = this.active
      return renderMd((h && this.aiText[h.report_id]) || '')
    },
    fusionHtml() {
      return renderMd(this.fusionText || '')
    },
    // currentNote 当前报告已生效的补充背景（弹框里显示，导出时写进头部）
    currentNote() {
      const h = this.active
      return (h && this.aiNote[h.report_id]) || ''
    },
    // aiReady 报告有内容才允许导出（生成中/失败时按钮禁用）
    aiReady() {
      const h = this.active
      return !!(h && this.aiText[h.report_id])
    },
    historyTitle() {
      return this.active ? (this.active.host_name + ' · 历史报告') : '历史报告'
    },
    // historyHosts 「记录」抽屉按主机分组（现在只装一台主机的记录，分组结构保留以便复用旧模板）
    historyHosts() {
      const groups = []
      const byID = {}
      for (const it of this.history) {
        if (!byID[it.host_id]) {
          byID[it.host_id] = { host_id: it.host_id, host_name: it.host_name, host_ip: it.host_ip, items: [] }
          groups.push(byID[it.host_id])
        }
        byID[it.host_id].items.push(it)
      }
      return groups
    }
  },
  watch: { pageActive(active) { if (active) this.loadHosts() } },
  mounted() {
    this.loadHosts()
    // 与主机列表并行：状态列要在首屏就有内容，不能等用户点「最近」
    this.loadLatest()
  },
  beforeUnmount() { this.stopPolling() },
  methods: {
    hostLabel(row) { return window.hostDisplayName ? window.hostDisplayName(row) : (row?.name || '') },
    hostOS(row) {
      try { return (JSON.parse(row.info_json || '{}') || {}).os || '' } catch (e) { return '' }
    },
    loadHosts() {
      return queryList(this, '/hosts', { all: 1 }, rows => {
        const byId = new Map(rows.map(h => [h.id, h]))
        this.selected = this.selected.map(h => byId.get(h.id)).filter(Boolean)
        this.hosts = rows
      }, 'loadingHosts')
    },
    onSelectionChange(rows) { this.selected = (rows || []).filter(h => this.hosts.some(current => current.id === h.id)) },
    // scan 起一次分析：ids 为要分析的主机（行内「分析」传单台，表头「分析所选」传勾选的多台）。
    // 结果不开全局结果表，只回填到每行的「最近状态」；单主机跑完直接开抽屉（用户点「分析」就是想看结果）。
    // scanBusy 覆盖「发起 → 轮询 → 拉报告」全程：并发发起会让先前的任务失去收尾，行会一直停在「分析中…」。
    async scan(ids, autoOpen) {
      if (this.scanBusy) { this.$message.warning('已有分析在进行中，等它跑完再试'); return }
      if (!ids.length) { this.$message.warning('请先勾选要分析的主机'); return }
      this.scanBusy = true
      this.openEv = {}
      this.aiText = {}
      ids.forEach(id => { this.rowState[id] = { status: 'pending' } })
      try {
        const r = await api.post('/hostsec/scan', { host_ids: ids })
        if (!r || r.code !== 0) {
          this.$message.error((r && r.message) || '启动分析失败')
          ids.forEach(id => { this.rowState[id] = { status: 'error', error: (r && r.message) || '启动失败' } })
          this.scanBusy = false
          return
        }
        this.pollKey = (r.data && r.data.key) || ''
        this.startPolling(ids, autoOpen)
      } catch (e) {
        ids.forEach(id => { this.rowState[id] = { status: 'error', error: '启动失败' } })
        this.scanBusy = false
      }
    },
    // analyzeOne 行内「分析」：重新分析这一台
    analyzeOne(row) { this.scan([row.id], true) },
    // startScan 表头「分析所选」：批量分析勾选的主机
    startScan() { this.scan(this.selected.map(h => h.id), false) },
    isScanning(row) {
      const s = this.rowState[row.id]
      return !!s && (s.status === 'running' || s.status === 'pending')
    },
    // rowStatusText 非完成态的行内文案（不做成 computed：模板要按 row 取值）
    rowStatusText(row) {
      const s = this.rowState[row.id]
      if (!s) return '—'
      if (s.status === 'running') return '分析中…'
      if (s.status === 'pending') return '排队中…'
      return s.error || s.status
    },
    startPolling(ids, autoOpen) {
      this.stopPolling()
      this.timer = setInterval(async () => {
        try {
          const r = await api.get('/hostsec/progress', { params: { key: this.pollKey } })
          if (!r || r.code !== 0 || !r.data) return
          if (!r.data.found) {
            // 任务被回收或不存在：必须收尾，否则按钮一直转、后续分析被 scanBusy 挡住
            this.stopPolling()
            this.scanBusy = false
            this.$message.warning('分析任务已过期，请重新发起')
            return
          }
          for (const h of r.data.status.hosts || []) {
            this.rowState[h.host_id] = {
              status: h.status, danger: h.danger || 0, warn: h.warn || 0,
              error: h.error || '', at: ''
            }
          }
          if (r.data.status.phase === 'done') { this.stopPolling(); this.fetchReport(ids, autoOpen) }
        } catch (e) { /* 进度是旁路信息 */ }
      }, 800)
    },
    stopPolling() {
      if (this.timer) { clearInterval(this.timer); this.timer = null }
    },
    // fetchReport 分析完后拉报告：把时间与计数补进行状态；单主机分析则直接开抽屉
    async fetchReport(ids, autoOpen) {
      this.scanBusy = false
      try {
        const r = await api.get('/hostsec/report', { params: { key: this.pollKey } })
        const reps = (r && r.code === 0 && r.data && r.data.reports) || []
        for (const rep of reps) this.patchRow(rep)
        // 新报告已落库，刷新「最近采集」表：状态列与行内「分析」按钮都靠它
        if (reps.length) this.loadLatest()
        if (autoOpen && ids.length === 1 && reps.length === 1) this.openReport(reps[0])
      } catch (e) { /* 拦截器已提示 */ }
    },
    // patchRow 用一份报告回填该主机的「最近状态」
    patchRow(rep) {
      this.rowState[rep.host_id] = {
        status: 'done', at: rep.marked_at || '',
        danger: this.countLevel(rep, 'danger'), warn: this.countLevel(rep, 'warn')
      }
    },
    // loadLatest 拉全部主机的最近采集摘要。后端两条 SQL 一次给全，
    // 不用逐台请求（那正是「必须点最近才读」的旧问题的来源）。
    async loadLatest() {
      try {
        const r = await api.get('/hostsec/latest')
        if (r && r.code === 0) this.latestMap = (r.data && r.data.map) || {}
      } catch (e) { /* 拦截器已提示 */ }
    },
    // openLatestReport 点「最近采集」那一格：打开这台最近一次采集的结果抽屉
    async openLatestReport(row) {
      const it = this.latestMap[row.id]
      if (!it) { this.$message.info('这台主机还没有采集记录，点行内「采集」跑一次'); return }
      await this.openHistory({ id: it.report_id })
    },
    // analyzeLatest 行内「分析」：打开最近采集结果，并直接跑 AI 解读（等价于在结果里点「AI 安全报告」）。
    // 不再弹补充背景框——用户点「分析」就是要看结论；需要补背景可以关掉后在抽屉里重开。
    async analyzeLatest(row) {
      const it = this.latestMap[row.id]
      if (!it) { this.$message.warning('这台主机还没有采集记录，先点「采集」'); return }
      await this.openHistory({ id: it.report_id })
      if (this.active && this.active.report_id) {
        this.startAI(this.active, this.aiNote[this.active.report_id] || '')
      }
    },
    // openRecords 行内「记录」：这台主机的历史报告列表（与「最近」共用结果抽屉）
    async openRecords(row) {
      this.active = { host_id: row.id, host_name: this.hostLabel(row), host_ip: row.ip }
      this.historyHostId = row.id
      try {
        const r = await api.get('/hostsec/reports', { params: { host_id: row.id } })
        this.history = (r && r.code === 0 && r.data && r.data.list) || []
      } catch (e) { this.history = [] }
      this.historyOpen = true
    },
    // openReport 打开体检结果抽屉（本次分析结果与历史报告共用同一个抽屉）
    openReport(r) {
      if (!r) return
      this.active = r
      // 每次换报告都回到「发现项」，并把自启清单置为未加载（避免上一台的清单闪一下）
      this.reportTab = 'findings'
      this.autostart = { loading: false, loaded: false, items: [], updated_at: '', danger: 0, warn: 0 }
      this.reportOpen = true
      // 后台预取自启清单：页签上的条数与「有没有高危项」要能一眼看到，切过去也不用等
      this.loadAutostart(r.host_id)
    },
    // onReportTabChange 切到自启项时才真的去拉（预取失败时这里是兜底）
    onReportTabChange(v) {
      if (v === 'autostart' && !this.autostart.loaded && !this.autostart.loading) {
        this.loadAutostart(this.active && this.active.host_id)
      }
    },
    // loadAutostart 取该主机最近一次采集的自启项清单（后端从快照现算，不再上主机）
    async loadAutostart(hostID) {
      if (!hostID) return
      this.autostart.loading = true
      try {
        const r = await api.get('/hostsec/autostart', { params: { host_id: hostID } })
        if (r && r.code === 0 && r.data) {
          this.autostart.items = r.data.items || []
          this.autostart.updated_at = r.data.updated_at || ''
          this.autostart.danger = r.data.danger || 0
          this.autostart.warn = r.data.warn || 0
          this.autostart.loaded = true
        }
      } catch (e) { /* 拦截器已提示 */ } finally {
        this.autostart.loading = false
      }
    },
    // autoSourceText 自启来源的中文短标签（表格一列，太长的名字会挤掉命令列）
    autoSourceText(s) {
      return {
        systemd: 'systemd',
        'systemd-user': '用户 unit',
        'drop-in': 'unit 覆盖',
        sysv: 'SysV',
        cron: 'cron',
        at: 'at',
        rc: 'rc.local',
        preload: '动态库预加载',
        supervisor: 'supervisor',
        container: '容器重启',
        timer: 'timer',
        module: '内核模块'
      }[s] || s
    },
    async openHistory(it) {
      try {
        const r = await api.get('/hostsec/report/detail', { params: { id: it.id } })
        if (r && r.code === 0 && r.data) {
          let f = []
          try { f = JSON.parse(r.data.findings || '[]') } catch (e) { f = [] }
          const rep = {
            host_id: r.data.host_id, host_name: r.data.host_name, host_ip: r.data.host_ip,
            os: r.data.os, marked_at: r.data.created_at, findings: f, report_id: r.data.id
          }
          this.patchRow(rep)
          this.openReport(rep)
          this.historyOpen = false
        }
      } catch (e) { /* 拦截器已提示 */ }
    },
    countLevel(r, level) {
      return (r.findings || []).filter(f => f.level === level).length
    },
    toggleEv(hostID, i) {
      const k = hostID + '-' + i
      this.openEv[k] = !this.openEv[k]
    },
    badgeCls(level) {
      if (level === 'danger') return 'host'
      if (level === 'warn') return 'credential'
      return 'other'
    },
    levelText(level) {
      return { danger: '危险', warn: '注意', info: '信息', ok: '正常' }[level] || level
    },
    // copyText 一键复制命令（发现项建议 / AI 安全报告代码块都走它）。
    // 实现在 /static/clipboard.js（公共），这里只是保留方法名给模板用。
    copyText(text) {
      if (window.copyText) window.copyText(text)
    },
    // onAiClick AI 面板的点击代理：v-html 里的复制按钮绑不了 Vue 事件，靠冒泡到面板上识别
    onAiClick(e) {
      const btn = (e.target && e.target.closest) ? e.target.closest('.md-copy') : null
      if (!btn || !btn.parentNode) return
      const code = btn.parentNode.querySelector('code')
      this.copyText(code ? code.textContent : '')
    },
    // onAiScroll 记录用户是否贴着输出底部：贴底才自动跟随，往上翻看历史时不抢滚动条
    onAiScroll() {
      const el = this.$refs.aiBody
      if (!el) return
      this.aiPin = el.scrollHeight - el.scrollTop - el.clientHeight < 80
    },
    scrollAiBottom() {
      if (!this.aiPin) return
      this.$nextTick(() => {
        const el = this.$refs.aiBody
        if (el) el.scrollTop = el.scrollHeight
      })
    },
    // exportAI 导出 Markdown 原文（不做 HTML 转换）：模型输出原样保留，导出的 md 可直接给别人看。
    // 导出时前置文档头部（# 标题 + 主机/OS/体检时间/导出时间）：单独打开文件时是一份完整报告。
    // 头部语法 renderMd 吃得下（# 标题、> 引用、--- 分隔线），贴回面板同样能渲染。
    exportAI() {
      const h = this.active
      const text = (h && this.aiText[h.report_id]) || ''
      if (!text.trim()) { this.$message.warning('报告还没有生成内容'); return }
      if (!window.__INFRA_DESKTOP__ || !window.wails) { this.$message.error('导出 MD 需要在桌面应用中运行'); return }
      const pad = n => String(n).padStart(2, '0')
      const d = new Date()
      const now = d.getFullYear() + '-' + pad(d.getMonth() + 1) + '-' + pad(d.getDate()) + ' '
        + pad(d.getHours()) + ':' + pad(d.getMinutes())
      const host = String((h && h.host_name) || '主机')
      // 补充背景写进导出头部：报告脱离面板后，「为什么这条端口被判低风险」还能解释得清。
      // 引用块里不能留换行，多行说明压成一行。
      const noteLine = this.currentNote ? this.currentNote.replace(/\s*\n\s*/g, ' ') : ''
      const head = '# AI 安全报告 · ' + host + '\n\n'
        + '> 主机：' + host + (h && h.host_ip ? '（' + h.host_ip + '）' : '')
        + ' · 系统：' + ((h && h.os) || '-')
        + ' · 体检时间：' + ((h && h.marked_at) || '-')
        + ' · 导出时间：' + now + '\n'
        + (noteLine ? '> 补充背景（使用者提供）：' + noteLine + '\n' : '')
        + '\n---\n\n'
      const name = 'AI安全报告-' + host.replace(/[^\w\u4e00-\u9fa5.-]/g, '_') + '.md'
      window.wails.Call.ByName('infra-ops/desktop.FileService.SaveTextFile',
        '导出 AI 安全报告', name, 'Markdown 文件 (*.md)', '*.md', head + text)
        .then(p => { if (p) this.$message.success('已导出：' + p) })
        .catch(e => this.$message.error('导出失败：' + ((e && e.message) || e)))
    },
    // ---------------- 集群融合分析（多机） ----------------
    openFusion() {
      if (this.selected.length < 2) { this.$message.warning('至少勾选 2 台主机'); return }
      this.fusionOpen = true
      this.runFusion()
    },
    // runFusion 走 SSE：把勾选主机的 host_id 交后端做跨机聚合 + 模型解读。
    // 要求每台都已有分析结果（后端会点名缺哪台），这样等待时间可预期。
    runFusion() {
      const sse = window.__INFRA_SSE__
      if (!sse) { this.$message.error('流式通道不可用：请在桌面应用中运行'); return }
      if (this.fusionLoading) return
      this.fusionLoading = String(this.selected.length)
      this.fusionText = ''
      this.fusionError = ''
      this.fusionDone = false
      this.fusionPin = true
      this.fusionTitle = ''
      this.fusionSSE = sse.post('/api/hostsec/fusion', { host_ids: this.selected.map(h => h.id) }, {
        onEvent: (type, data) => {
          let ev = {}
          try { ev = JSON.parse(data) } catch (e) { return }
          if (type === 'delta') {
            this.fusionText += (ev.text || '')
            this.scrollFusion()
            return
          }
          if (type === 'error') { this.fusionError = ev.message || '融合分析失败'; return }
        },
        onEnd: () => {
          this.fusionLoading = ''
          this.fusionSSE = null
          if (this.fusionError) return
          this.fusionDone = true
          this.scrollFusion()
          this.$message.success('融合分析完成，已存入分析记录')
          if (this.fusionHistOpen) this.loadFusions()
        },
        onError: (err) => {
          this.fusionLoading = ''
          this.fusionSSE = null
          this.fusionError = (err && err.message) || '连接错误'
        }
      })
    },
    onFusionScroll() {
      const el = this.$refs.fusionBody
      if (!el) return
      this.fusionPin = el.scrollHeight - el.scrollTop - el.clientHeight < 80
    },
    scrollFusion() {
      if (!this.fusionPin) return
      this.$nextTick(() => {
        const el = this.$refs.fusionBody
        if (el) el.scrollTop = el.scrollHeight
      })
    },
    exportFusion() {
      const t = String(this.fusionText || '')
      if (!t.trim()) { this.$message.warning('还没有分析内容'); return }
      if (!window.__INFRA_DESKTOP__ || !window.wails) { this.$message.error('导出 MD 需要在桌面应用中运行'); return }
      const pad = n => String(n).padStart(2, '0')
      const d = new Date()
      const now = d.getFullYear() + '-' + pad(d.getMonth() + 1) + '-' + pad(d.getDate()) + ' '
        + pad(d.getHours()) + ':' + pad(d.getMinutes())
      const names = this.selected.map(h => this.hostLabel(h)).join('、')
      const head = '# 集群融合分析 · ' + this.selected.length + ' 台\n\n'
        + '> 主机：' + names + '\n> 导出时间：' + now + '\n\n---\n\n'
      const name = '集群融合分析-' + now.replace(/[-: ]/g, '') + '.md'
      window.wails.Call.ByName('infra-ops/desktop.FileService.SaveTextFile',
        '导出融合分析报告', name, 'Markdown 文件 (*.md)', '*.md', head + t)
        .then(p => { if (p) this.$message.success('已导出：' + p) })
        .catch(e => this.$message.error('导出失败：' + ((e && e.message) || e)))
    },
    // closeFusion 关弹框必须中断请求并复位 loading：
    // 否则流式还在跑、loading 一直非空，「融合分析」按钮永远禁用（用户反馈「关了就开不了」）。
    closeFusion() {
      if (this.fusionSSE && typeof this.fusionSSE.close === 'function') {
        try { this.fusionSSE.close() } catch (e) { /* 已结束 */ }
      }
      this.fusionSSE = null
      this.fusionLoading = ''
    },
    // ---------------- 融合分析历史 ----------------
    openFusionHistory() {
      this.fusionHistOpen = true
      this.loadFusions()
    },
    async loadFusions() {
      this.fusionHistLoading = true
      try {
        const r = await api.get('/hostsec/fusions', { params: { limit: 50 } })
        if (r && r.code === 0) this.fusionHistory = (r.data && r.data.list) || []
      } catch (e) { /* 拦截器已提示 */ } finally { this.fusionHistLoading = false }
    },
    // viewFusion 打开一条历史：直接喂给同一个弹框，不再重新调模型
    async viewFusion(item) {
      try {
        const r = await api.get('/hostsec/fusions/' + item.id)
        if (!r || r.code !== 0) return
        this.fusionText = r.data.content || ''
        this.fusionError = ''
        this.fusionLoading = ''
        this.fusionDone = true
        this.fusionPin = true
        this.fusionTitle = '融合分析记录 #' + item.id + ' · ' + (r.data.host_names || '')
        this.fusionHistOpen = false
        this.fusionOpen = true
        this.$nextTick(() => { const el = this.$refs.fusionBody; if (el) el.scrollTop = 0 })
      } catch (e) { /* 拦截器已提示 */ }
    },
    async delFusion(item) {
      try {
        await this.$confirm('删除这条融合分析记录？删除后不可恢复。', '提示', { type: 'warning' })
      } catch (e) { return }
      try {
        const r = await api.delete('/hostsec/fusions/' + item.id)
        if (r && r.code === 0) {
          this.$message.success('已删除')
          this.loadFusions()
        }
      } catch (e) { /* 拦截器已提示 */ }
    },
    // openNote 打开补充说明弹框。mode：start=分析前（可跳过），append=结果后追加（确认才重算）。
    // 编辑的始终是「这份报告当前已生效的 note」——追加是修改而不是叠加，
    // 否则同一件事被写两遍会把提示词撑长，结论也更难解释。
    openNote(r, mode) {
      if (!r || !r.report_id) return
      this.noteFor = r
      this.noteMode = mode
      this.noteDraft = this.aiNote[r.report_id] || ''
      this.noteOpen = true
    },
    // confirmNote 确认补充说明并开始（或重新）分析
    confirmNote() {
      const r = this.noteFor
      if (!r || !r.report_id) { this.noteOpen = false; return }
      const note = String(this.noteDraft || '').trim()
      if (note.length > 2000) { this.$message.warning('补充说明最多 2000 字'); return }
      // 追加时内容没变就不必重跑模型：白烧 token，结论也不会变
      if (this.noteMode === 'append' && note === (this.aiNote[r.report_id] || '')) {
        this.noteOpen = false
        this.$message.info('补充说明没有变化')
        return
      }
      this.aiNote[r.report_id] = note
      this.noteOpen = false
      this.startAI(r, note)
    },
    // skipNote 首次分析时跳过补充（保持空背景）
    skipNote() {
      const r = this.noteFor
      if (r && r.report_id) this.aiNote[r.report_id] = ''
      this.noteOpen = false
      if (r) this.startAI(r, '')
    },
    // startAI 流式解读：SSE 帧 = delta（增量文本）/ error / final。
    // 弹框开着才能看结论，所以先把 active 指向这份报告并打开弹框，再开始收流。
    // 通道不可用必须明说，绝不静默降级成普通请求（项目既有口径）。
    startAI(r, note) {
      const sse = window.__INFRA_SSE__
      if (!sse) { this.$message.error('流式通道不可用：请在桌面应用中运行'); return }
      this.active = r
      this.aiOpen = true
      this.aiLoading = r.report_id
      this.aiError = ''
      this.aiDone = false
      this.aiPin = true
      this.aiText[r.report_id] = ''
      sse.post('/api/hostsec/ai', { report_id: r.report_id, note: note || '' }, {
        onEvent: (type, data) => {
          let ev = {}
          try { ev = JSON.parse(data) } catch (e) { return }
          if (type === 'delta') {
            this.aiText[r.report_id] = (this.aiText[r.report_id] || '') + (ev.text || '')
            this.scrollAiBottom()
            return
          }
          if (type === 'error') { this.aiError = ev.message || 'AI 安全报告失败'; return }
        },
        onEnd: () => {
          this.aiLoading = ''
          if (this.aiError) return
          this.aiDone = true
          this.scrollAiBottom()
          this.$message.success('AI 安全报告生成完毕')
        },
        onError: (err) => {
          this.aiLoading = ''
          this.aiError = (err && err.message) || '连接错误'
        }
      })
    }
  }
}

// 纯函数挂到页面对象上：_fe_smoke.js 直接单测它们的渲染与转义（不参与 Vue 选项装配）
window.HostsecPage.escapeHtml = escapeHtml
window.HostsecPage.renderMd = renderMd

// NO_TAG 空标签的哨兵值：el-select 用空字符串当 value 会被当成「未选择」，
// 所以「未打标签」这类必须换一个真实值，否则永远筛不出没打标签的机器。
const NO_TAG = '__none__'
