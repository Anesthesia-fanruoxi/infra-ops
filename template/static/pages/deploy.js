window.DeployPage = {
  props: ['page', 'versionData'],
  template: `
<div class="deploy-page">
  <section class="deploy-hero">
    <div class="deploy-hero-grid"></div>
    <div class="deploy-hero-glow"></div>
    <div class="deploy-hero-content">
      <div class="deploy-hero-row">
        <div>
          <span class="deploy-eyebrow">DEPLOY CENTER</span>
          <h1>基础建设</h1>
          <p>执行记录回溯 · 三步创建批量部署</p>
        </div>
        <el-button type="primary" size="large" class="deploy-new-btn" @click="openWizard">
          <el-icon style="margin-right:6px"><Plus /></el-icon>新建任务
        </el-button>
      </div>
    </div>
  </section>

  <!-- 新建任务：三步引导弹框（失败记录重新运行时同一弹框复用，仅预填内容不同） -->
  <el-dialog v-model="wizardVisible" :title="rerunFrom ? '重新运行部署任务' : '新建部署任务'" width="85%" top="15vh" class="deploy-wizard-dialog" :close-on-click-modal="false" @closed="resetWizard">
    <el-alert v-if="rerunFrom" class="deploy-rerun-alert" type="info" show-icon :closable="true"
      :title="'已回填任务 #' + rerunFrom + ' 的原始配置'" :description="rerunTip" @close="rerunFrom = 0" />
    <el-steps :active="step - 1" finish-status="success" align-center style="margin-bottom:20px">
      <el-step title="选择模板" />
      <el-step :title="isK8sTarget ? '选择控制面' : '选择主机'" />
      <el-step title="自定义变量" />
    </el-steps>

    <!-- Step 1: 选模板（分类 + 搜索 + 卡片） -->
    <div v-show="step===1" class="deploy-tpl-step deploy-step-pane" v-loading="tplLoading">
      <div class="deploy-tpl-toolbar">
        <div class="deploy-tpl-target">
          <button type="button" class="tpl-filter-tab" :class="{active: tplTarget==='host'}" @click="switchTarget('host')">主机部署</button>
          <button type="button" class="tpl-filter-tab" :class="{active: tplTarget==='k8s'}" @click="switchTarget('k8s')">K8s 部署</button>
        </div>
        <div class="deploy-tpl-cats">
          <button type="button" class="tpl-filter-tab" :class="{active: tplCat==='全部'}" @click="tplCat='全部'">全部<span class="tpl-tab-count">{{ tplCount('全部') }}</span></button>
          <button type="button" v-for="c in tplCategories" :key="c" class="tpl-filter-tab" :class="{active: tplCat===c}" @click="tplCat=c">{{c}}<span class="tpl-tab-count">{{ tplCount(c) }}</span></button>
        </div>
        <el-input v-model="tplFilter" placeholder="搜索模板名 / 描述 / 分类" clearable size="small" style="width:240px" />
      </div>
      <div class="deploy-tpl-grid">
        <button type="button" v-for="t in filteredTemplates" :key="t.id" class="deploy-tpl-card" :class="{'deploy-tpl-card--sel': selectedTemplateId===t.id}" @click="selectTemplate(t)">
          <div class="deploy-tpl-card-head">
            <strong class="deploy-tpl-card-name" :title="t.name">{{t.name}}</strong>
            <span v-if="t.target==='k8s'" class="tpl-badge k8s" title="在 K8s 控制面生成清单并 apply">K8s</span>
            <span class="tpl-badge cat">{{t.category || '未分类'}}</span>
          </div>
          <div class="deploy-tpl-card-desc">{{t.description || '暂无描述'}}</div>
          <div class="deploy-tpl-card-meta">
            <span class="tpl-meta-chip">{{(t.variables||[]).length}} 变量</span>
            <span v-if="(t.configs||[]).length" class="tpl-meta-chip">{{t.configs.length}} 配置</span>
            <span v-if="t.is_builtin" class="tpl-badge builtin">内置</span>
            <span v-else class="tpl-badge custom">自定义</span>
          </div>
        </button>
      </div>
      <div v-if="!tplLoading && !filteredTemplates.length" class="deploy-placeholder">无匹配模板，试试换个分类或关键词</div>
      <div v-if="selectedTemplate" class="deploy-tpl-picked">
        已选：<b>{{selectedTemplate.name}}</b>
        <span class="faint" v-if="tplVisibleVars.length"> · {{tplVisibleVars.length}} 个变量可在第三步填写</span>
      </div>
    </div>

    <!-- Step 2: 勾选主机 -->
    <div v-show="step===2" class="deploy-step-pane">
      <!-- K8s：执行入口是控制面节点，镜像由集群自行拉取，不走 docker hub 中转 -->
      <div v-if="isK8sTarget" class="deploy-k8s-tip">
        <b>K8s 目标</b>：选一台<b>控制面节点</b>作为执行入口。脚本会在该节点生成 <code>manifest.yaml</code> 并 <code>kubectl apply</code>，
        清单落在「根目录 / 命名空间 / 应用名」下。该节点需已安装 kubectl 并能访问集群。
      </div>
      <!-- 镜像由各目标机自行拉取：平台不做镜像中转/预热，拉不到由目标机的网络与登录态决定 -->
      <div class="deploy-host-toolbar">
        <el-input v-model="hostFilter" placeholder="搜索主机名 / IP / 标签" clearable size="small" style="width:220px" />
        <el-select v-model="hostSort.field" size="small" style="width:100px" :teleported="false"><el-option label="按主机名" value="name" /><el-option label="按 IP" value="ip" /></el-select>
        <el-button size="small" @click="toggleHostSortOrder">{{hostSort.order==='asc' ? '↑ 升序' : '↓ 降序'}}</el-button>
        <el-select v-model="hostTagFilter" multiple collapse-tags collapse-tags-tooltip clearable size="small"
          style="width:170px" :teleported="false" placeholder="按标签过滤" no-data-text="当前列表没有标签">
          <el-option v-for="t in hostTags" :key="t" :label="t" :value="t" />
        </el-select>
        <el-button size="small" @click="toggleSelectAll">{{ selectedHosts.length === selectableHosts.length && selectableHosts.length ? '取消全选' : '全选' }}</el-button>
        <span class="deploy-sel-count">已选 {{selectedHosts.length}} 台</span>
      </div>
      <div class="deploy-host-list deploy-host-list--dialog" v-loading="hostsLoading">
        <label v-for="h in filteredHosts" :key="h.id" class="deploy-host-item" :class="{'deploy-host-item--sel': selectedHostIds.has(h.id)}">
          <el-checkbox :model-value="selectedHostIds.has(h.id)" :disabled="h.status==='offline'" @change="toggleHost(h.id)" />
          <span class="deploy-host-name">{{hostLabel(h)}}</span>
          <span class="mono deploy-host-ip">{{h.ip}}</span>
          <span class="tag-badge other" style="font-size:10px">{{h.tag || 'other'}}</span>
          <span class="status-badge" :class="h.status"><span class="dot"></span>{{h.status==='online'?'在线':h.status==='offline'?'离线':'未验证'}}</span>
        </label>
        <div v-if="!filteredHosts.length && !hostsLoading" class="deploy-placeholder">无匹配主机</div>
      </div>
    </div>

    <!-- Step 3: 逐台变量 + 自定义配置 -->
    <div v-show="step===3" class="deploy-step-pane deploy-step-pane--vars">
      <!-- 离线资产（模板声明）：优先用平台本地文件，部署前 SFTP 分发到目标机；缺失才由目标机现场下载 -->
      <div v-if="tplAssets.length" class="deploy-assets">
        <div class="deploy-assets-head">
          <span class="deploy-host-vars-title">离线资产
            <span class="deploy-var-hint">平台本地有文件就部署时分发，目标机不必自行下载；缺失时才现场下载</span>
          </span>
          <el-button size="small" :loading="assetCheckBusy" @click="checkAssets">重新检测</el-button>
        </div>
        <div v-for="a in assetCheck" :key="a.key + '-' + a.version" class="deploy-asset" :class="a.satisfied ? 'is-ok' : 'is-miss'">
          <div class="deploy-asset-main">
            <span class="mono deploy-asset-name">{{a.file_name}}</span>
            <span class="deploy-asset-desc">{{a.desc}}</span>
          </div>
          <span class="deploy-asset-state">{{a.satisfied ? '已就绪 · 部署时分发' : '未就绪 · 目标机将现场下载'}}</span>
          <div class="deploy-asset-ops">
            <el-button size="small" @click="pickAssetFile(a)">上传本地文件</el-button>
            <el-button size="small" :loading="assetCheckBusy" @click="fetchAsset(a)">下载到平台</el-button>
          </div>
        </div>
        <div v-if="!assetCheck.length" class="deploy-asset-hint">{{ assetCheckBusy ? '正在检测本地资产…' : '暂无检测结果' }}</div>
        <input ref="assetFile" type="file" style="display:none" @change="onAssetFile" />
      </div>

      <!-- 任务级自定义配置：留空则使用脚本默认配置；提供内容则整体覆盖对应配置文件 -->
      <div v-if="selectedConfigs.length" class="deploy-cfgs-task">
        <div class="deploy-host-vars-head">
          <span class="deploy-host-vars-title">自定义配置 <span class="deploy-var-hint">任务级默认 · 留空则使用脚本默认配置；粘贴完整内容将整体覆盖对应配置文件</span></span>
        </div>
        <div class="deploy-cfgs-fields">
          <div class="deploy-cfgs-field" v-for="c in selectedConfigs" :key="c.key">
            <label>{{c.label}}</label>
            <el-input type="textarea" :rows="4" class="mono deploy-cfgs-input" :model-value="taskConfigs[c.key] || ''" @input="val => onTaskConfig(c.key, val)" :placeholder="c.hint" />
          </div>
        </div>
      </div>

      <template v-if="hasTplVars">
        <div class="deploy-host-vars-head" style="margin-bottom:10px">
          <span class="deploy-host-vars-title">每台主机单独设置 <span class="deploy-var-hint">留空则使用模板默认值</span></span>
          <div>
            <el-button size="small" @click="resetAllHostParams">全部重置为默认</el-button>
            <el-button size="small" :disabled="selectedHosts.length < 2" @click="copyFirstToAll">复制首台到其他</el-button>
          </div>
        </div>
        <div class="deploy-host-vars-list">
          <div class="deploy-host-var-row" v-for="h in selectedHosts" :key="h.id">
            <div class="deploy-host-var-rowhead">
              <span class="deploy-host-name">{{hostLabel(h)}}</span>
              <span class="mono deploy-host-ip">{{h.ip}}</span>
              <span v-if="hostMissingRequired(h).length" class="deploy-var-missing">必填未填</span>
              <el-button size="small" text type="primary" @click="resetHostParams(h.id)">重置本机</el-button>
            </div>
            <div class="deploy-host-var-fields">
              <div class="deploy-host-var-field" v-for="v in visibleVars(h.id)" :key="v.name">
                <label :title="v.name">{{v.label || v.name}}<b v-if="v.required">*</b></label>
                <!-- 平台 MySQL 连接（type=mysql）：统一组件只选连接 ID，地址/端口/账号/密码
                     由后端在渲染期按连接展开，前端不落任何派生值。 -->
                <mysql-conn-select v-if="v.type==='mysql'" :model-value="hostMySQLPick(h)" :conns="mysqlConns" :loading="mysqlConnsLoading" @change="val => onHostMySQLPick(h, v, val)" />
                <el-input v-else-if="hostMySQLConn(h) && mysqlDerivedVars.includes(v.name)" size="small" :model-value="mysqlConnHint(h, v.name)" disabled />
                <el-switch v-else-if="v.type==='bool'"
                  :model-value="isBoolOn(hostParamValue(h.id, v))"
                  @change="val => onBoolParam(h.id, v, val)" />
                <el-select v-else-if="v.type==='select'" size="small" :teleported="false"
                  :model-value="hostParamValue(h.id, v)" @change="val => onHostParamInput(h.id, v, val)">
                  <el-option v-for="o in varOptions(v)" :key="o.value" :label="o.label" :value="o.value" />
                </el-select>
                <el-input v-else size="small" :type="v.type==='password' ? 'password' : 'text'" :model-value="hostParamValue(h.id, v)" @input="val => onHostParamInput(h.id, v, val)" :show-password="v.type==='password'" :placeholder="v.type==='password' ? '留空自动生成' : (v.default || '继承默认')" />
                <span v-if="v.type==='mysql'" class="deploy-var-hint">{{ hostMySQLConn(h) ? '地址与管理员账号由该连接带出，密码部署时注入；平台会自动建库、建账号并初始化' : '手动填写地址与管理员账密即可，平台会自动建库、建账号并初始化' }}</span>
              </div>
            </div>
            <div v-if="selectedConfigs.length" class="deploy-host-cfg-fields">
              <div class="deploy-cfgs-field deploy-cfgs-field--host" v-for="c in selectedConfigs" :key="c.key">
                <label>自定义 · {{c.label}}（覆盖任务级）</label>
                <el-input type="textarea" :rows="3" class="mono deploy-cfgs-input" :model-value="configValue(h.id, c.key)" @input="val => onHostConfig(h.id, c.key, val)" :placeholder="(taskConfigs[c.key] ? '继承任务级配置' : c.hint)" />
              </div>
            </div>
          </div>
        </div>
      </template>
      <div v-else class="deploy-placeholder deploy-placeholder--ok">该模板无需变量，已选 {{selectedHosts.length}} 台主机将执行相同脚本，直接开始部署即可</div>
    </div>

    <template #footer>
      <div class="deploy-wizard-footer">
        <span v-if="step===3 && hasTplVars && missingHosts.length" class="deploy-action-hint-inline">还有 {{missingHosts.length}} 台主机的必填变量未填写</span>
        <div>
          <el-button @click="wizardVisible=false">取消</el-button>
          <el-button v-if="step>1" @click="step--">上一步</el-button>
          <el-button v-if="step===1" type="primary" :disabled="!selectedTemplateId" @click="goStep(2)">下一步</el-button>
          <el-button v-if="step===2" type="primary" :disabled="!selectedHosts.length" @click="goStep(3)">下一步</el-button>
          <el-button v-if="step===3" type="primary" :loading="deploying" :disabled="!varsReady" @click="confirmDeploy">开始部署</el-button>
        </div>
      </div>
    </template>
  </el-dialog>

  <!-- 执行记录列表 -->
  <div class="page-card deploy-history">
    <div class="card-header">
      <div class="deploy-history-head">
        <span class="title">执行记录</span>
        <el-tag v-if="runningCount" type="warning" size="small" class="deploy-running-tag">
          <span class="dot running"></span>{{runningCount}} 个任务运行中
        </el-tag>
      </div>
      <el-button size="small" text @click="loadTasks"><el-icon style="margin-right:4px"><Refresh /></el-icon>刷新</el-button>
    </div>
    <el-table :data="tasks" style="width:100%" v-loading="tasksLoading" class="deploy-task-table"
      :row-style="{cursor:'pointer'}" @row-click="openDrawer">
      <el-table-column label="记录 ID" width="90">
        <template #default="{row}"><span class="mono">#{{row.id}}</span></template>
      </el-table-column>
      <el-table-column label="模板" min-width="160" prop="template_name" />
      <el-table-column label="状态" width="110">
        <template #default="{row}"><el-tag :type="taskTagType(row.status)" size="small">{{taskStatusLabel(row.status)}}</el-tag></template>
      </el-table-column>
      <el-table-column label="成功" width="76" align="center">
        <template #default="{row}"><span class="ok deploy-cnt">{{row.success_cnt}}</span><span class="mono faint">/{{row.total}}</span></template>
      </el-table-column>
      <el-table-column label="失败" width="70" align="center">
        <template #default="{row}"><span class="fail deploy-cnt">{{row.fail_cnt}}</span></template>
      </el-table-column>
      <el-table-column label="开始时间" width="170">
        <template #default="{row}"><span class="mono" style="font-size:12px;color:var(--text-faint)">{{formatTime(row.created_at)}}</span></template>
      </el-table-column>
      <!-- 只有失败/部分成功的记录给重跑入口：点开即用原任务的模板、主机与变量回填向导 -->
      <el-table-column label="操作" width="104" align="right">
        <template #default="{row}">
          <el-button v-if="canRerun(row)" size="small" text type="primary" :loading="rerunLoading"
            @click.stop="openRerun(row)">重新运行</el-button>
          <span v-else class="faint" style="font-size:12px">—</span>
        </template>
      </el-table-column>
    </el-table>
    <div v-if="!tasksLoading && !tasks.length" class="empty-state"><p>暂无执行记录</p></div>
  </div>

  <!-- 执行记录详情抽屉：主机状态 + 实时日志 -->
  <el-drawer v-model="drawerVisible" :title="'执行记录 #' + (recordMeta?.id || '')" size="44%" class="deploy-drawer" @closed="closeDrawer">
    <div v-if="recordMeta" class="deploy-drawer-meta">
      <span class="deploy-drawer-meta-tpl">{{recordMeta.template_name || '模板未记录'}}</span>
      <el-tag :type="taskTagType(recordMeta.status)" size="small">{{taskStatusLabel(recordMeta.status)}}</el-tag>
      <span v-if="recordMeta.created_at" class="mono faint deploy-drawer-meta-time">{{formatTime(recordMeta.created_at)}}</span>
      <el-button v-if="canRerun(recordMeta)" class="deploy-rerun-btn" size="small" type="primary" plain
        :loading="rerunLoading" @click="openRerun(recordMeta)">重新运行</el-button>
    </div>
    <div v-if="recordHosts.length" class="deploy-drawer-hostlist">
      <div class="deploy-drawer-host" v-for="h in recordHosts" :key="h.id">
        <span class="status-badge" :class="hostStatusCls(h.status)"><span class="dot"></span>{{hostStatusText(h.status)}}</span>
        <span class="deploy-host-name">{{h.host_name}}</span>
        <span class="mono deploy-host-ip">{{h.host_ip}}</span>
      </div>
    </div>

    <div class="drawer-sec deploy-log-sec">
      <div class="drawer-sec-title">运行日志</div>
      <div class="orch-log-head">
        <span class="faint deploy-log-count">{{recordLogs.length}} 行</span>
        <div class="deploy-log-filter">
          <el-input v-model="logFilter" placeholder="过滤：主机 IP 或内容关键词" clearable size="small" style="width:220px" />
        </div>
      </div>
      <div class="deploy-log-box" ref="deployLogBox" @scroll="onLogScroll">
        <div v-if="!filteredLogs.length" class="deploy-log-empty">暂无日志</div>
        <div v-for="l in filteredLogs" :key="l.id" class="deploy-log-row">
          <span class="deploy-log-time">{{logTime(l.ts)}}</span>
          <span class="deploy-log-ip">{{l.ip}}</span>
          <span class="deploy-log-text">{{l.text}}</span>
        </div>
      </div>
    </div>
  </el-drawer>
</div>`,

  data() {
    return {
      step: 1, templates: [], tplLoading: false, tplLoaded: false, selectedTemplateId: null, selectedTemplate: null,
      tplCat: '全部', tplFilter: '', tplTarget: 'host',
      hosts: [], hostsLoading: false, hostsLoaded: false, selectedHostIds: new Set(), hostFilter: '', hostTagFilter: [], hostSort: { field: 'name', order: 'asc' },
      hostParams: {}, // 逐主机变量覆盖 host_id -> {name: value}；留空字段=继承模板默认
      taskConfigs: {}, // 任务级自定义配置 config_key -> 内容（留空=用脚本默认）
      hostConfigs: {}, // 主机级自定义配置覆盖 host_id -> {key: content}
      deploying: false,
      wizardVisible: false,
      // 平台 MySQL 连接候选（变量 type=mysql 消费）：部署需要 MySQL 的模板时按需加载
      mysqlConns: [], mysqlConnsLoading: false, mysqlConnsLoaded: false,
      // 模板声明的离线资产：平台本地有就部署时分发到目标机，缺失时目标机现场下载兜底
      assetCheck: [], assetCheckBusy: false, assetPending: null,
      tasks: [], tasksLoading: false,
      // 失败记录重新运行：rerunFrom=源任务 ID（>0 表示当前向导是回填态）
      rerunFrom: 0, rerunMissing: 0, rerunPickFailed: false, rerunLoading: false,
      // hostsAll=true 表示主机列表是按重跑需要拉的「全量（含离线）」，关闭向导后要退回在线列表
      hostsAll: false,
      // 执行记录抽屉
      drawerVisible: false, recordMeta: null, recordHosts: [], recordLogs: [], logFilter: '',
      sseLog: null, setupSse: null, logAutoScroll: true
    }
  },
  computed: {
    tplCategoryOrder() {
      return ['系统', '工具', '数据库', '可视化', '消息队列', '配置注册中心', '监控', 'Web·网关', '其他', '未分类']
    },
    tplCategories() {
      // 分类页签只反映当前执行目标下真实存在的分类，避免切到 K8s 后还留着「消息队列」这类空页签
      const s = new Set(this.templates.filter(t => (t.target || 'host') === this.tplTarget).map(t => t.category || '未分类'))
      const ordered = this.tplCategoryOrder.filter(c => s.has(c))
      const extra = [...s].filter(c => !this.tplCategoryOrder.includes(c)).sort()
      return ordered.concat(extra)
    },
    filteredTemplates() {
      let list = this.templates.filter(t => (t.target || 'host') === this.tplTarget)
      if (this.tplCat !== '全部') {
        list = list.filter(t => (t.category || '未分类') === this.tplCat)
      }
      const kw = (this.tplFilter || '').trim().toLowerCase()
      if (kw) {
        const parts = kw.split(/\s+/).filter(Boolean)
        list = list.filter(t => {
          const hay = [t.name, t.description, t.category, ...(t.variables || []).map(v => v.name + ' ' + (v.label || ''))]
            .join(' ').toLowerCase()
          return parts.every(p => hay.includes(p))
        })
      }
      return list
    },
    // 主机标签集合（去重排序，供过滤下拉用；无标签归入 other，与列表徽标口径一致）
    hostTags() {
      const s = new Set(this.hosts.map(h => (h.tag || '').trim() || 'other'))
      return [...s].sort((a, b) => a.localeCompare(b, 'zh-Hans-CN'))
    },
    filteredHosts() {
      let list = this.hosts
      if (this.hostTagFilter && this.hostTagFilter.length) {
        list = list.filter(h => this.hostTagFilter.includes((h.tag || '').trim() || 'other'))
      }
      if (this.hostFilter) {
        const kw = this.hostFilter.toLowerCase()
        list = list.filter(h => window.hostMatchesKeyword ? window.hostMatchesKeyword(h, kw) : ((h.name||'').toLowerCase().includes(kw) || (h.ip||'').toLowerCase().includes(kw) || (h.tag||'').toLowerCase().includes(kw)))
      }
      return this.sortHostList(list, this.hostSort)
    },
    selectedHosts() { return this.hosts.filter(h => this.selectedHostIds.has(h.id)) },
    // 可勾选的主机：离线的不给选（连不上，部署必然失败），未验证的可以——刚建的主机就是这种情况
    selectableHosts() { return this.filteredHosts.filter(h => h.status !== 'offline') },
    hasTplVars() { return this.tplVisibleVars.length > 0 },
    // 当前模板是否 K8s 目标：决定第二步的语义（选控制面 vs 选主机）
    isK8sTarget() { return !!this.selectedTemplate && this.selectedTemplate.target === 'k8s' },
    // 表单只渲染可见变量：type=hidden 是平台内部变量（如 db_port），脚本要用但不进表单
    tplVisibleVars() {
      return ((this.selectedTemplate && this.selectedTemplate.variables) || []).filter(v => v.type !== 'hidden')
    },
    // 模板是否要求 MySQL（变量 type=mysql）：有则在第 3 步给出「选择连接 / 手动填写」
    tplMySQLVar() {
      return ((this.selectedTemplate && this.selectedTemplate.variables) || []).find(v => v.type === 'mysql') || null
    },
    // 模板声明的离线资产（如 RabbitMQ 延迟队列插件）：空数组 = 该模板不需要
    tplAssets() { return (this.selectedTemplate && this.selectedTemplate.assets) || [] },
    // 选连接时由平台带出的字段：表单上改为只读，不再让人手填（清单见统一组件）
    mysqlDerivedVars() { return window.MySQLConnSelect.derivedVars },
    // 模板声明的可覆盖配置文件
    selectedConfigs() { return (this.selectedTemplate && this.selectedTemplate.configs) || [] },
    // 存在必填变量未填的主机列表
    missingHosts() {
      if (!this.hasTplVars) return []
      return this.selectedHosts.filter(h => this.hostMissingRequired(h).length > 0)
    },
    varsReady() {
      if (!this.selectedHosts.length || !this.selectedTemplate) return false
      return this.missingHosts.length === 0
    },
    runningCount() { return this.tasks.filter(t => t.status === 'running').length },
    // 回填提示：说清楚「勾了哪些主机、为什么、有没有拉不回来的主机」
    rerunTip() {
      if (!this.rerunFrom) return ''
      const n = this.selectedHosts.length
      let s = this.rerunPickFailed
        ? '默认已勾选原任务中的 ' + n + ' 台失败主机'
        : '原任务没有记录失败主机，已勾选全部 ' + n + ' 台主机'
      s += '，变量与自定义配置均按原值回填'
      if (this.rerunMissing) s += '；另有 ' + this.rerunMissing + ' 台主机已从台账删除，无法回填'
      return s + '。可直接开始部署，也可调整后再跑。'
    },
    filteredLogs() {
      if (!this.logFilter) return this.recordLogs
      const kw = this.logFilter.toLowerCase()
      return this.recordLogs.filter(l => (l.ip||'').toLowerCase().includes(kw) || (l.text||'').toLowerCase().includes(kw))
    }
  },
  mounted() { this.loadTasks(); this.connectSetup() },
  beforeUnmount() { this.closeDrawer(); this.closeSetup() },
  watch: {
    // 进入第三步时补拉主机列表与 MySQL 连接候选（直接点步骤条 / 重跑回填都会走到这里）。
    // loadMySQLConns 自带 loading/loaded 幂等判断，重复进入不会重复请求。
    step(v) {
      if (v !== 3) return
      this.loadHosts(true)
      if (this.tplMySQLVar && !this.mysqlConnsLoaded) this.loadMySQLConns()
    }
  },
  methods: {
    /* ===== 加载 ===== */
    // 分类页签上的数量：口径与 filteredTemplates 的「执行目标」一致，不把 K8s 模板算进主机分类
    tplCount(cat) {
      const list = this.templates.filter(t => (t.target || 'host') === this.tplTarget)
      if (cat === '全部') return list.length
      return list.filter(t => (t.category || '未分类') === cat).length
    },
    async loadTemplates() {
      if (this.tplLoading || this.tplLoaded) return
      this.tplLoading = true
      try { const r = await api.get('/deploy/templates'); if (r.code === 0) { this.templates = r.data || []; this.tplLoaded = true } } catch (e) { /* */ } finally { this.tplLoading = false }
    },
    // 切换执行目标：模板列表按 target 过滤，已选模板不匹配则清空（避免把 Docker 模板带进 K8s 流程）
    switchTarget(t) {
      if (this.tplTarget === t) return
      this.tplTarget = t
      this.tplCat = '全部'
      if (this.selectedTemplate && (this.selectedTemplate.target || 'host') !== t) {
        this.selectedTemplateId = null
        this.selectedTemplate = null
        this.hostParams = {}; this.taskConfigs = {}; this.hostConfigs = {}
      }
    },
    selectTemplate(t) {
      if (!t) return
      const changed = this.selectedTemplateId !== t.id
      this.selectedTemplateId = t.id
      this.selectedTemplate = t
      if (changed) {
        this.hostParams = {}
        this.taskConfigs = {}
        this.hostConfigs = {}
        // 换模板即换资产需求：清掉上一次的检测结果，等进入第 3 步再查
        this.assetCheck = []
      }
    },
    // force=true：每次进向导都重新拉一次。主机是在别的页面新增的，缓存一份会漏掉
    // 「刚建完主机切过来」的情况（用户明确要求每次进入都取）。
    async loadHosts(force) {
      if (this.hostsLoading) return
      if (this.hostsLoaded && !force) return
      this.hostsLoading = true
      try {
        // 不再按 status=online 过滤：刚新增的主机是「未验证」，被过滤掉就等于「没拉到」。
        // 全量返回，离线主机在列表里置灰不可选（见 selectableHosts）
        const r = await api.get('/hosts', { params: { all: 1 } })
        if (r.code === 0) { this.hosts = r.data?.list || []; this.hostsLoaded = true }
      } catch (e) { /* */ } finally { this.hostsLoading = false }
    },
    async loadTasks() {
      this.tasksLoading = true
      try { const r = await api.get('/deploy/tasks', { params: { page: 1, page_size: 20 } }); if (r.code === 0) this.tasks = r.data?.list || [] } catch (e) { /* */ } finally { this.tasksLoading = false }
    },
    /* ===== 失败记录重新运行：读原任务配置回填向导 =====
       重跑不覆盖原记录，仍走 /deploy/run 新建一条执行记录：
       原任务的失败现场与日志保留，重跑结果独立可回溯。 */
    canRerun(row) { return !!row && (row.status === 'failed' || row.status === 'partial') },
    // 重跑要带回原任务里的全部主机，包括此刻离线/未验证的（普通新建只看在线主机）
    async loadRerunHosts() {
      this.hostsLoading = true
      try {
        // 重跑要带回「此刻离线/未验证」的主机，所以不带 status 过滤，取全量
        const r = await api.get('/hosts', { params: { all: 1 } })
        if (r.code === 0) { this.hosts = r.data?.list || []; this.hostsLoaded = true; this.hostsAll = true }
      } catch (e) { /* 拉取失败就沿用现有列表，缺失主机会在提示里说明 */ } finally { this.hostsLoading = false }
    },
    async openRerun(row) {
      if (!row || !row.id || this.rerunLoading || this.deploying) return
      this.rerunLoading = true
      try {
        const r = await api.get('/deploy/tasks/' + row.id + '/rerun')
        if (r.code !== 0) { ElMessage.error(r.message || '读取原任务配置失败'); return }
        const d = r.data || {}
        await this.loadTemplates()
        const tpl = this.templates.find(t => t.id === d.template_id)
        if (!tpl) { ElMessage.error('原模板已被删除，无法重新运行'); return }
        await this.loadRerunHosts()

        // 原任务主机按台账现状过滤：已删除的主机无凭据可用，只能计数提示
        const known = new Set(this.hosts.map(h => h.id))
        const ids = []
        let missing = 0
        ;(d.hosts || []).forEach(h => {
          if (!known.has(h.host_id)) { missing++; return }
          ids.push(h.host_id)
        })
        if (!ids.length) { ElMessage.error('原任务的主机已不在台账中，无法重新运行'); return }

        const failed = new Set(d.failed_host_ids || [])
        const failedIds = ids.filter(id => failed.has(id))
        const pick = failedIds.length ? failedIds : ids

        // 变量：后端已按模板声明过滤，直接整份回填（含模板默认值，界面上能直接看到当时用的值）
        const hp = {}
        ;(d.hosts || []).forEach(h => {
          if (!known.has(h.host_id)) return
          const p = h.params || {}
          if (Object.keys(p).length) hp[h.host_id] = { ...p }
        })
        const hc = {}
        Object.keys(d.host_configs || {}).forEach(hid => {
          const m = d.host_configs[hid] || {}
          if (Object.keys(m).length) hc[hid] = { ...m }
        })

        this.closeDrawer()
        this.selectedTemplateId = tpl.id
        this.selectedTemplate = tpl
        this.tplTarget = tpl.target || 'host'
        this.tplCat = '全部'
        this.tplFilter = ''
        this.hostParams = hp
        this.taskConfigs = { ...(d.configs || {}) }
        this.hostConfigs = hc
        this.selectedHostIds = new Set(pick)
        this.hostFilter = ''
        this.hostTagFilter = []
        // 连接列表可能已变化（原任务引用的连接被改过/删过），重跑前重新拉一次
        this.mysqlConns = []
        this.mysqlConnsLoaded = false
        this.rerunFrom = d.task_id || row.id
        this.rerunMissing = missing
        this.rerunPickFailed = failedIds.length > 0
        this.wizardVisible = true
        this.goStep(3) // 直接落在变量页：回填值一眼可见，也可「上一步」改主机
      } catch (e) {
        ElMessage.error(e.response?.data?.message || '读取原任务配置失败')
      } finally {
        this.rerunLoading = false
      }
    },
    toggleHostSortOrder() { this.hostSort = { ...this.hostSort, order: this.hostSort.order === 'asc' ? 'desc' : 'asc' } },
    sortHostList(list, sort) {
      const desc = sort.order === 'desc'
      const cmp = sort.field === 'ip' ? cmpHostIP : cmpHostName
      return [...list].sort((a, b) => desc ? cmp(b, a) : cmp(a, b))
    },
    hostLabel(h) { return window.hostDisplayName ? window.hostDisplayName(h) : (h?.name || '') },
    toggleHost(id) { const s = new Set(this.selectedHostIds); s.has(id) ? s.delete(id) : s.add(id); this.selectedHostIds = s },
    toggleSelectAll() {
      // 全选只覆盖「可勾选」的：离线主机勾上了部署也会失败，留着只会制造无效任务
      if (this.selectedHosts.length === this.selectableHosts.length && this.selectableHosts.length) { this.selectedHostIds = new Set() }
      else { this.selectedHostIds = new Set(this.selectableHosts.map(h => h.id)) }
    },
    /* ===== 逐主机变量 ===== */
    // —— 平台 MySQL 连接（变量 type=mysql）——
    async loadMySQLConns() {
      if (this.mysqlConnsLoading || this.mysqlConnsLoaded) return
      this.mysqlConnsLoading = true
      try {
        const r = await api.get('/mysql', { params: { all: 1 } })
        if (r.code === 0) { this.mysqlConns = r.data?.list || []; this.mysqlConnsLoaded = true }
      } catch (e) { /* 接口不可用时退回手动填写 */ } finally { this.mysqlConnsLoading = false }
    },
    hostMySQLPick(h) {
      const v = this.tplMySQLVar
      if (!v) return 0
      return parseInt(this.hostParamValue(h.id, v), 10) || 0
    },
    hostMySQLConn(h) { return this.mysqlConns.find(c => c.id === this.hostMySQLPick(h)) || null },
    // 只读展示：由连接带出的派生字段（db_host / db_port / 账号 / 密码占位），格式化在组件里统一
    mysqlConnHint(h, name) { return window.MySQLConnSelect.hintOf(this.hostMySQLConn(h), name) },
    // 只写连接 ID：地址/端口/账号/密码在渲染期由后端按 ID 展开（单一事实来源）。
    // 切回手动填写时清掉上一次连接留下的派生值，避免表单里残留别人的地址。
    onHostMySQLPick(h, v, val) {
      const id = parseInt(val, 10) || 0
      const cur = { ...(this.hostParams[h.id] || {}) }
      cur[v.name] = id > 0 ? String(id) : ''
      if (!id) this.mysqlDerivedVars.forEach(name => delete cur[name])
      this.hostParams = { ...this.hostParams, [h.id]: cur }
    },
    hostParamValue(hostId, v) {
      const hp = this.hostParams[hostId]
      if (hp && Object.prototype.hasOwnProperty.call(hp, v.name)) return hp[v.name]
      return v.default || ''
    },
    // 变量可见性：模板可声明 show_if（如 registry_type=eureka 时才需要 eureka_url）。
    // 逐主机判断——同一任务里两台机器可以选不同的注册中心；未声明 show_if 的模板恒为可见（存量模板行为不变）。
    varShown(v, hostId) {
      const c = v.show_if
      if (!c || !c.field) return true
      const vars = (this.selectedTemplate && this.selectedTemplate.variables) || []
      const ctrl = vars.find(x => x.name === c.field)
      const cur = String(ctrl ? this.hostParamValue(hostId, ctrl) : '').trim()
      if (Array.isArray(c.in) && c.in.length) return c.in.map(String).includes(cur)
      if (c.eq != null && c.eq !== '') return cur === String(c.eq)
      if (c.ne != null && c.ne !== '') return cur !== String(c.ne)
      return true
    },
    visibleVars(hostId) { return this.tplVisibleVars.filter(v => this.varShown(v, hostId)) },
    // 控制字段变化后清掉不再适用的隐藏值：避免切到 eureka 后旧的 nacos 地址/密码仍留在参数里被渲染进脚本
    clearHiddenParams(hostId, ctrlName) {
      const vars = (this.selectedTemplate && this.selectedTemplate.variables) || []
      const deps = vars.filter(v => v.show_if && v.show_if.field === ctrlName)
      if (!deps.length) return
      const cur = { ...(this.hostParams[hostId] || {}) }
      let dirty = false
      deps.forEach(v => {
        if (this.varShown(v, hostId)) return
        if (Object.prototype.hasOwnProperty.call(cur, v.name)) { delete cur[v.name]; dirty = true }
      })
      if (dirty) this.hostParams = { ...this.hostParams, [hostId]: cur }
    },
    // 下拉变量的选项：允许 ["db","file"]，也允许 [{value,label}]
    varOptions(v) {
      return (v.options || []).map((o) => (typeof o === 'string' ? { label: o, value: o } : { label: o.label || o.value, value: o.value }))
    },
    // 该主机缺失的必填变量名列表：被 show_if 隐藏的字段不算缺（选 eureka 时不要求 nacos_addr）；
    // 选了平台 MySQL 连接时，地址/管理员凭据由连接带出，也不要求手填。
    hostMissingRequired(h) {
      if (!this.hasTplVars) return []
      const conn = this.hostMySQLConn(h)
      return (this.selectedTemplate.variables || [])
        .filter(v => v.required && this.varShown(v, h.id) && String(this.hostParamValue(h.id, v)).trim() === '')
        .filter(v => !(conn && this.mysqlDerivedVars.includes(v.name)))
        .map(v => v.label || v.name)
    },
    // bool 开关：统一落 true/false；兼容模板里历史 yes/no 默认值的回显
    isBoolOn(val) {
      const s = String(val == null ? '' : val).trim().toLowerCase()
      return s === 'true' || s === 'yes' || s === '1' || s === 'on'
    },
    onBoolParam(hostId, v, on) {
      this.onHostParamInput(hostId, v, on ? 'true' : 'false')
    },
    onHostParamInput(hostId, v, val) {
      const cur = this.hostParams[hostId] ? { ...this.hostParams[hostId] } : {}
      if (val === '' || val == null) delete cur[v.name]
      else cur[v.name] = val
      this.hostParams = { ...this.hostParams, [hostId]: cur }
      this.clearHiddenParams(hostId, v.name)
    },
    resetHostParams(hostId) {
      if (!this.hostParams[hostId]) return
      const next = { ...this.hostParams }; delete next[hostId]; this.hostParams = next
    },
    resetAllHostParams() { this.hostParams = {} },
    copyFirstToAll() {
      const first = this.selectedHosts[0]; if (!first) return
      const src = {}
      // 只复制首台「当前适用」的变量：被 show_if 隐藏的字段留空回落默认，避免带出别人的注册中心参数
      this.visibleVars(first.id).forEach(v => { src[v.name] = this.hostParamValue(first.id, v) })
      const next = { ...this.hostParams }
      this.selectedHosts.forEach(h => { if (h.id !== first.id) next[h.id] = { ...src } })
      this.hostParams = next
    },
    buildHostParams() {
      const o = {}
      this.selectedHosts.forEach(h => { if (this.hostParams[h.id]) o[h.id] = this.hostParams[h.id] })
      return o
    },
    /* ===== 自定义配置 ===== */
    onTaskConfig(key, val) {
      const n = { ...this.taskConfigs }
      if (val == null || val === '') delete n[key]
      else n[key] = val
      this.taskConfigs = n
    },
    configValue(hostId, key) { return (this.hostConfigs[hostId] && this.hostConfigs[hostId][key]) || '' },
    onHostConfig(hostId, key, val) {
      const cur = this.hostConfigs[hostId] ? { ...this.hostConfigs[hostId] } : {}
      if (val == null || val === '') delete cur[key]
      else cur[key] = val
      this.hostConfigs = { ...this.hostConfigs, [hostId]: cur }
    },
    buildTaskConfigs() { return { ...this.taskConfigs } },
    buildHostConfigs() {
      const o = {}
      this.selectedHosts.forEach(h => { if (this.hostConfigs[h.id] && Object.keys(this.hostConfigs[h.id]).length) o[h.id] = { ...this.hostConfigs[h.id] } })
      return o
    },
    /* ===== 新建任务向导 ===== */
    openWizard() {
      this.resetWizard() // 兜底：关闭动画未走完又点开时，丢弃上一次向导的残留选择
      this.loadTemplates()
      this.wizardVisible = true
    },
    /* ===== 离线资产（模板声明：优先本地分发，缺失时目标机现场下载） ===== */
    async checkAssets() {
      if (!this.tplAssets.length || !this.selectedTemplateId) { this.assetCheck = []; return }
      this.assetCheckBusy = true
      try {
        const r = await api.post('/deploy/assets/check', { template_id: this.selectedTemplateId })
        this.assetCheck = r.code === 0 ? (r.data.items || []) : []
      } catch (e) { this.assetCheck = [] } finally { this.assetCheckBusy = false }
    },
    // 选本地文件：文件名必须与模板声明的期望文件名一致（避免推错版本）
    pickAssetFile(a) {
      this.assetPending = a
      const el = this.$refs.assetFile
      if (!el) return
      el.value = ''
      el.click()
    },
    async onAssetFile(e) {
      const f = e.target.files && e.target.files[0]
      const a = this.assetPending
      if (!f || !a) return
      if (f.name !== a.file_name) {
        ElMessage.error('文件名需为 ' + a.file_name + '（当前 ' + f.name + '）')
        return
      }
      this.assetCheckBusy = true
      try {
        const fd = new FormData()
        fd.append('asset_key', a.key)
        fd.append('version', a.version)
        fd.append('file_name', a.file_name)
        fd.append('file', f)
        const r = await api.post('/stacks/assets/upload', fd, { timeout: 300000 })
        if (r.code === 0) { ElMessage.success('已上传到平台资产库，部署时将直接分发'); await this.checkAssets() }
      } catch (err) { ElMessage.error('上传失败') } finally { this.assetCheckBusy = false; this.assetPending = null }
    },
    // 服务端代下：平台先下载到本地资产库，部署时再 SFTP 分发（目标机不必联网）
    async fetchAsset(a) {
      this.assetCheckBusy = true
      try {
        const r = await api.post('/deploy/assets/fetch', {
          template_id: this.selectedTemplateId, asset_key: a.key, version: a.version, file_name: a.file_name
        }, { timeout: 600000 })
        if (r.code === 0) { ElMessage.success('已下载到平台资产库，部署时将直接分发'); await this.checkAssets() }
      } catch (e) { ElMessage.error('下载失败') } finally { this.assetCheckBusy = false }
    },
    goStep(n) {
      if (n >= 2) this.loadHosts(true) // 主机列表：每次进向导都重新取（不是懒加载）
      // MySQL 连接候选只在需要时取；务必独立成行——之前和上一句挤在一行，被行注释吞掉，
      // 表现为「MySQL 连接」下拉里只剩「手动填写地址」，平台已存的连接一个都不出现。
      if (n >= 3 && this.tplMySQLVar) this.loadMySQLConns()
      if (n >= 3 && this.tplAssets.length) this.checkAssets() // 资产就绪状态同样进第 3 步再查
      this.step = n
    },
    /* ===== 向导重置 / 部署 ===== */
    resetWizard() {
      // 关闭动画期间又被「重新运行」重新打开（wizardVisible 已置 true）：不能把回填状态清掉
      if (this.wizardVisible) return
      this.step = 1
      this.selectedTemplateId = null
      this.selectedTemplate = null
      this.tplCat = '全部'
      this.tplFilter = ''
      this.hostParams = {}
      this.taskConfigs = {}; this.hostConfigs = {}
      this.selectedHostIds = new Set()
      this.hostFilter = ''
      this.hostTagFilter = []
      this.rerunFrom = 0; this.rerunMissing = 0; this.rerunPickFailed = false
      // 重跑为了带回离线主机拉的是全量列表；关闭后退回「仅在线」口径，新建任务不受影响
      if (this.hostsAll) { this.hostsAll = false; this.hosts = []; this.hostsLoaded = false }
    },
    /* ===== 部署（新建任务 → 新执行记录） ===== */
    async confirmDeploy() {
      if (!this.selectedHosts.length) { ElMessage.warning('请至少选择一台主机'); return }
      try {
        await ElMessageBox.confirm(
          '即将对 ' + this.selectedHosts.length + ' 台主机执行模板「' + this.selectedTemplate.name + '」，确认？',
          '确认部署', { type: 'warning', confirmButtonText: '确认执行', cancelButtonText: '取消' }
        )
      } catch (e) { return }
      this.deploying = true
      try {
        const r = await api.post('/deploy/run', {
          template_id: this.selectedTemplateId,
          // 按页面当前显示顺序提交（排序后全选时序号跟随该顺序，供 {{__seq}} 批量命名使用）
          host_ids: this.filteredHosts.filter(h => this.selectedHostIds.has(h.id)).map(h => h.id),
          host_params: this.buildHostParams(),
          configs: this.buildTaskConfigs(),
          host_configs: this.buildHostConfigs()
        })
        if (r.code === 0) {
          ElMessage.success('部署任务已创建')
          this.wizardVisible = false
          this.loadTasks()
          this.openDrawer({ id: r.data.task_id, status: 'running' }) // 立即打开该执行记录，实时查看日志
        }
      } catch (e) { ElMessage.error(e.response?.data?.message || '部署失败') } finally { this.deploying = false }
    },
    /* ===== setup sse：常驻执行记录状态流（运行中→终态），驱动列表刷新 ===== */
    connectSetup() {
      this.closeSetup()
      const source = new EventSource('/api/sse/deploy/setup', { withCredentials: true })
      this.setupSse = source
      source.addEventListener('init', (e) => {
        try {
          const d = JSON.parse(e.data)
          if (!d.idle && (d.running || []).length) { this.markRunning(d.running); this.refreshTaskRow(d) }
        } catch (err) { /* */ }
      })
      source.addEventListener('track', (e) => {
        try { const d = JSON.parse(e.data); this.patchTaskRow(d) } catch (err) { /* */ }
      })
      source.addEventListener('done', (e) => {
        try { const d = JSON.parse(e.data); this.patchTaskRow(d) } catch (err) { /* */ }
        this.loadTasks() // 任务结束，刷新列表翻转终态
      })
      source.onerror = () => { /* EventSource auto-reconnect，重连走默认即可 */ }
    },
    // init 里带来了运行中快照：将其并入列表（补缺即可，不整体刷新以免闪动）
    markRunning(running) {
      const have = new Set(this.tasks.map(t => t.id))
      const need = running.filter(t => !have.has(t.task_id))
      if (need.length) this.loadTasks()
    },
    refreshTaskRow(d) {
      if (!d.running || !this.tasks.length) return
      d.running.forEach(r => {
        const row = this.tasks.find(t => t.id === r.task_id)
        if (row) { row.status = 'running'; row.success_cnt = r.success_cnt; row.fail_cnt = r.fail_cnt; row.total = r.total }
      })
    },
    // track/done：更新列表里对应记录行的计数与状态（不重拉）
    patchTaskRow(d) {
      const row = this.tasks.find(t => t.id === d.task_id)
      if (!row) return
      if (d.success_cnt != null) row.success_cnt = d.success_cnt
      if (d.fail_cnt != null) row.fail_cnt = d.fail_cnt
      if (d.total != null) row.total = d.total
      if (d.status && d.status !== 'running') row.status = d.status
    },
    closeSetup() { if (this.setupSse) { this.setupSse.close(); this.setupSse = null } },
    /* ===== 执行记录抽屉 ===== */
    async openDrawer(row) {
      this.drawerVisible = true
      this.recordMeta = { id: row.id, status: row.status || 'running' }
      this.recordHosts = []
      this.logFilter = ''
      this.disconnectLog()
      try {
        const r = await api.get('/deploy/tasks/' + row.id)
        if (r.code === 0) {
          this.recordMeta = { id: r.data.id, template_name: r.data.template_name, status: r.data.status, created_at: r.data.created_at }
          this.recordHosts = (r.data.hosts || []).map(h => ({ ...h }))
        }
      } catch (e) { /* */ }
      this.connectLog(row.id)
    },
    closeDrawer() {
      this.disconnectLog()
      this.drawerVisible = false
      this.recordMeta = null; this.recordHosts = []; this.recordLogs = []; this.logFilter = ''
    },
    connectLog(taskId) {
      this.disconnectLog()
      const source = new EventSource('/api/sse/deploy/log?task_id=' + taskId, { withCredentials: true })
      this.sseLog = source
      source.addEventListener('init', (e) => {
        try {
          const d = JSON.parse(e.data)
          this.recordLogs = (d.logs || []).map(l => ({ id: l.id, ts: l.ts, ip: l.ip, text: l.text }))
          if (d.task_status && d.task_status !== 'running') this.disconnectLog()
          this.$nextTick(() => this.scrollLogsBottom())
        } catch (err) { /* */ }
      })
      source.addEventListener('log', (e) => {
        try {
          const l = JSON.parse(e.data)
          this.recordLogs.push({ id: l.id, ts: l.ts, ip: l.ip, text: l.text })
          this.$nextTick(() => this.scrollLogsBottom())
        } catch (err) { /* */ }
      })
      source.addEventListener('done', (e) => {
        try { const d = JSON.parse(e.data); if (d.task_status) this.recordMeta.status = d.task_status } catch (err) { /* */ }
        this.disconnectLog(); this.loadTasks()
      })
      source.onerror = () => { /* */ }
    },
    disconnectLog() { if (this.sseLog) { this.sseLog.close(); this.sseLog = null } },
    /* ===== 日志滚动 ===== */
    onLogScroll(e) {
      const el = e.target
      this.logAutoScroll = el.scrollHeight - el.scrollTop - el.clientHeight < 30
    },
    scrollLogsBottom() {
      if (!this.logAutoScroll) return
      const el = this.$refs.deployLogBox
      if (el) el.scrollTop = el.scrollHeight
    },
    /* ===== 渲染辅助 ===== */
    hostStatusCls(s) { if (s === 'success') return 'online'; if (s === 'failed') return 'offline'; if (s === 'running') return 'running'; return 'unverified' },
    hostStatusText(s) { return { pending: '等待中', running: '执行中', success: '成功', failed: '失败' }[s] || s },
    logTime(ts) { return ts ? (ts.length >= 19 ? ts.slice(11, 19) : ts) : '' },
    taskTagType(s) { if (s === 'success') return 'success'; if (s === 'failed' || s === 'partial') return 'danger'; if (s === 'running') return 'warning'; return 'info' },
    taskStatusLabel(s) { return { running: '执行中', success: '已完成', partial: '部分成功', failed: '失败' }[s] || s },
    formatTime(t) {
      if (!t) return '-'
      const d = new Date(t.replace(' ', 'T'))
      return d.getFullYear() + '-' + String(d.getMonth()+1).padStart(2,'0') + '-' + String(d.getDate()).padStart(2,'0') + ' ' + String(d.getHours()).padStart(2,'0') + ':' + String(d.getMinutes()).padStart(2,'0')
    }
  }
}