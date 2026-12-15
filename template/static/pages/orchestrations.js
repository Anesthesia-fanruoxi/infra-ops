window.OrchestrationsPage = {
  props: ['page', 'versionData'],
  mixins: [window.OrchDrawerMixin],
  template: `
<div class="orch-page">
  <section class="deploy-hero">
    <div class="deploy-hero-grid"></div>
    <div class="deploy-hero-glow"></div>
    <div class="deploy-hero-content">
      <div class="deploy-hero-row">
        <div>
          <span class="deploy-eyebrow">ORCHESTRATION</span>
          <h1>任务编排</h1>
          <p>流水线式编排多个部署单元 · 顺序串行 · 失败可重跑</p>
        </div>
        <el-button type="primary" size="large" class="deploy-new-btn" @click="openEditor()">
          <el-icon style="margin-right:6px"><Plus /></el-icon>新建任务
        </el-button>
      </div>
    </div>
  </section>

  <!-- 任务记录列表 -->
  <div class="page-card">
    <div class="card-header">
      <span class="title">任务记录</span>
      <el-button size="small" text @click="loadList"><el-icon style="margin-right:4px"><Refresh /></el-icon>刷新</el-button>
    </div>
    <div class="orch-state-tabs">
      <span class="orch-state-tab" :class="{active: activeState===''}" @click="activeState=''">全部 <em>{{stateCounts.all}}</em></span>
      <span class="orch-state-tab" :class="{active: activeState==='running'}" @click="activeState='running'">运行中 <em>{{stateCounts.running}}</em></span>
      <span class="orch-state-tab" :class="{active: activeState==='not_started'}" @click="activeState='not_started'">未开始 <em>{{stateCounts.not_started}}</em></span>
      <span class="orch-state-tab" :class="{active: activeState==='finished'}" @click="activeState='finished'">已结束 <em>{{stateCounts.finished}}</em></span>
    </div>
    <el-table :data="displayList" style="width:100%" v-loading="loading" @row-click="rowClick">
      <el-table-column label="名称" width="110">
        <template #default="{row}"><span style="font-weight:600">{{row.name}}</span>
          <div v-if="row.description" :title="row.description" style="font-size:11px;color:var(--text-faint);line-height:1.35;display:-webkit-box;-webkit-line-clamp:2;-webkit-box-orient:vertical;overflow:hidden;word-break:break-all">{{row.description}}</div></template>
      </el-table-column>
      <el-table-column label="流水线" min-width="240">
        <template #default="{row}">
          <div class="pipe-mini">
            <template v-for="(s,idx) in pipePreview(row.id)" :key="idx">
              <span class="pipe-mini-arrow" v-if="idx>0">→</span>
              <span class="pipe-mini-node">{{s}}</span>
            </template>
          </div>
        </template>
      </el-table-column>
      <el-table-column label="步骤数" width="70">
        <template #default="{row}"><span class="mono">{{row.step_count}}</span></template>
      </el-table-column>
      <el-table-column label="状态" width="150">
        <template #default="{row}">
          <span class="status-badge" :class="stateClass(row.state)"><span class="dot"></span>{{stateLabel(row.state)}}</span>
          <span v-if="row.pending_steps" class="orch-pending-chip" title="已追加但尚未执行的步骤/主机">待执行 {{row.pending_steps}}</span>
        </template>
      </el-table-column>
      <el-table-column label="更新时间" width="148">
        <template #default="{row}"><span class="mono" style="font-size:12px;color:var(--text-faint)">{{formatTime(row.updated_at)}}</span></template>
      </el-table-column>
      <el-table-column label="操作" width="360" fixed="right">
        <template #default="{row}">
          <template v-if="row.state==='not_started'">
            <el-button size="small" type="primary" @click.stop="startRun(row)">运行</el-button>
            <el-button size="small" @click.stop="openEditor(row)">编辑</el-button>
            <el-button size="small" type="danger" text @click.stop="removeOrch(row)">删除</el-button>
          </template>
          <template v-else-if="row.state==='running'">
            <el-button size="small" type="primary" @click.stop="openRunDrawer(row.last_run_id)">进度</el-button>
            <el-button size="small" type="danger" text @click.stop="removeOrch(row)">删除</el-button>
          </template>
          <template v-else>
            <el-button size="small" @click.stop="openRunDrawer(row.last_run_id)">详情</el-button>
            <el-button size="small" @click.stop="openEditor(row)">追加步骤</el-button>
            <el-button v-if="row.pending_steps" size="small" type="primary"
              @click.stop="rerunRun(row.last_run_id, row.pending_steps)">继续执行</el-button>
            <el-button v-else-if="row.result==='failed'||row.result==='partial'" size="small" type="primary" plain
              @click.stop="rerunRun(row.last_run_id, 0)">重跑失败</el-button>
            <el-button size="small" type="danger" text @click.stop="removeOrch(row)">删除</el-button>
          </template>
        </template>
      </el-table-column>
    </el-table>
    <div v-if="!loading && !displayList.length" class="empty-state"><p>还没有任务记录，点击右上角「新建任务」创建</p></div>
  </div>

  <!-- 新建第一步：设定任务名称 -->
  <el-dialog v-model="nameDialogVisible" title="新建任务" width="440px" :close-on-click-modal="false">
    <el-form label-position="top" @submit.prevent>
      <el-form-item label="任务名称" required>
        <el-input v-model="nameDraft" placeholder="如：新机初始化" maxlength="50" show-word-limit
          @keydown.enter="confirmName" />
      </el-form-item>
    </el-form>
    <template #footer>
      <el-button @click="nameDialogVisible=false">取消</el-button>
      <el-button type="primary" :disabled="!nameDraft.trim()" @click="confirmName">下一步：编排模板</el-button>
    </template>
  </el-dialog>

  <!-- 编辑任务：大弹框 + 流水线 -->
  <el-dialog v-model="editorVisible" width="85%" top="10vh" class="orch-editor-dialog"
    :close-on-click-modal="false" @open="onEditorOpen">
    <template #header>
      <div class="orch-ed-header">
        <span class="orch-ed-title">任务：{{form.name}}</span>
        <span v-if="invalidReason" class="orch-ed-warn"><el-icon><WarningFilled /></el-icon>{{invalidReason}}</span>
      </div>
    </template>
    <el-form label-position="top">
      <div class="form-grid">
        <el-form-item label="任务名称" required><el-input v-model="form.name" placeholder="如：新机初始化" style="max-width:360px" /></el-form-item>
        <el-form-item label="说明"><el-input v-model="form.description" placeholder="可选" style="max-width:420px" /></el-form-item>
      </div>
    </el-form>

    <!-- 步骤 + 配置 双栏 -->
    <div class="orch-ed-grid">
      <!-- 左：步骤列表 -->
      <div class="orch-ed-left">
        <div class="orch-ed-left-head">
          <el-button type="primary" size="small" @click="addClick"><el-icon style="margin-right:4px"><Plus /></el-icon>添加步骤</el-button>
          <span class="deploy-sel-count">共 {{form.steps.length}} 步 · 自上而下执行</span>
        </div>
        <div class="orch-step-list">
          <div v-for="(s,i) in form.steps" :key="s.uid" class="orch-step-item"
            :class="{active: editIdx===i, dragging: dragIdx===i, 'drag-over': dragOver===i && dragIdx!==i, 'orch-step-item--locked': s.existing}"
            :draggable="!form.runStepCount"
            @dragstart="onDragStart(i,$event)" @dragover.prevent="dragOver=i"
            @dragleave="dragOver=null" @dragend="onDragEnd" @drop.prevent="onDropTo(i)"
            @click="editIdx=i">
            <el-icon v-if="form.runStepCount" class="orch-step-grip" title="执行过的任务顺序锁定"><Lock /></el-icon>
            <el-icon v-else class="orch-step-grip" title="拖动排序"><Rank /></el-icon>
            <span class="add-step-seq">{{i+1}}</span>
            <div class="orch-step-item-info">
              <b :title="s.template_name">{{s.template_name}}</b>
              <small>{{(s.hostIds||[]).length}} 台主机<template v-if="hostVarTotal(s)"> · {{hostVarTotal(s)}} 台覆盖变量</template></small>
            </div>
            <span v-if="stepDone(s)" class="orch-step-lock-chip" title="已全部完成，继续执行时自动跳过">已完成</span>
            <span v-else-if="s.existing" class="orch-step-lock-chip" title="已执行，已成功的主机锁定">已执行</span>
            <span class="orch-step-item-tools" @click.stop v-if="!s.existing">
              <el-icon class="orch-step-item-del" title="移除" @click="removeStep(i)"><Close /></el-icon>
            </span>
          </div>
          <div v-if="!form.steps.length" class="deploy-placeholder">点击上方「添加步骤」，勾选模板（可多选）创建步骤</div>
        </div>
      </div>

      <!-- 右：选中步骤的配置 -->
      <div class="orch-ed-right">
        <template v-if="editStep">
          <div class="orch-ed-right-head">
            <span class="add-step-seq">{{editIdx+1}}</span>
            <b>{{editStep.template_name}}</b>
            <span class="deploy-sel-count">已选 {{(editStep.hostIds||[]).length}} 台主机</span>
          </div>

          <!-- 二次编辑：已完成的东西只读；未完成的部分和新增主机仍可调整 -->
          <div v-if="editStep.existing" class="orch-locked-tip">
            <template v-if="stepDone(editStep)">该步骤已全部完成：已成功的主机与变量锁定，继续执行时自动跳过；如需扩容，可在下面追加新主机。</template>
            <template v-else>该步骤已执行：已成功的主机锁定，可追加新主机，或调整未完成主机的变量后重跑。</template>
          </div>

          <div class="orch-unit-hosts">
            <el-input v-model="editStep.hostFilter" placeholder="搜索主机名 / IP" clearable size="small" style="width:180px" />
            <el-select v-model="editStep.tagFilter" multiple collapse-tags placeholder="按标签过滤" size="small"
              style="width:200px" clearable>
              <el-option v-for="tg in allTags" :key="tg" :label="tg" :value="tg" />
            </el-select>
            <el-button v-if="!stepDone(editStep)" size="small" @click="toggleAllUnitHosts(editStep)">{{ unitAllSelected(editStep) ? '取消全选' : '全选' }}</el-button>
          </div>
          <div class="deploy-host-list deploy-host-list--unit" v-loading="hostLoading">
            <label v-for="h in unitHosts(editStep)" :key="h.id" class="deploy-host-item"
              :class="{'deploy-host-item--sel': (editStep.hostIds||[]).includes(h.id), 'deploy-host-item--locked': hostLocked(editStep,h.id)}">
              <el-checkbox :model-value="(editStep.hostIds||[]).includes(h.id)"
                :disabled="hostLocked(editStep,h.id) || hostFixed(editStep,h.id)"
                @change="toggleUnitHost(editStep,h.id)" />
              <span class="deploy-host-name">{{hostLabel(h)}}</span>
              <span class="mono deploy-host-ip">{{h.ip}}</span>
              <span v-if="hostLocked(editStep,h.id)" class="orch-step-lock-chip">已完成</span>
              <span v-else-if="hostFixed(editStep,h.id)" class="orch-step-lock-chip" title="已纳入已执行的步骤，不能移除">已纳入</span>
              <span class="status-badge" :class="h.status"><span class="dot"></span>{{h.status==='online'?'在线':h.status==='offline'?'离线':'未验证'}}</span>
            </label>
            <div v-if="!unitHosts(editStep).length" class="deploy-placeholder">无匹配主机，请勾选本步骤要执行的主机</div>
          </div>

          <template v-if="tplVars(editStep.template_id).length && (editStep.hostIds||[]).length">
            <div class="orch-ed-sec">
              <div class="orch-ed-sec-title">变量 · 逐台填写
                <el-button v-if="!stepHasLockedHost(editStep)" size="small" text type="primary" @click="copyFirstHostVars(editStep)">复制首台到其他</el-button>
                <el-button v-if="!stepHasLockedHost(editStep)" size="small" text @click="clearHostVars(editStep)">清空覆盖</el-button>
              </div>
              <div class="orch-hostvars-rows">
                <div class="orch-hostvar-row" v-for="hid in (editStep.hostIds||[])" :key="'hv'+hid">
                  <div class="orch-hostvar-side">
                    <span class="deploy-host-name">{{hostName(hid)}}</span>
                    <span class="mono deploy-host-ip">{{hostIP(hid)}}</span>
                    <span class="orch-hv-meta">
                      <span v-if="hostLocked(editStep,hid)" class="orch-step-lock-chip">已完成 · 锁定</span>
                      <span v-else-if="hostVarCount(editStep,hid)" class="deploy-var-hint">覆盖{{hostVarCount(editStep,hid)}}项</span>
                      <el-button size="small" text type="primary" :disabled="hostLocked(editStep,hid)"
                        @click="clearHostVar(editStep,hid)">重置</el-button>
                    </span>
                  </div>
                  <div class="orch-step-params">
                    <div class="orch-param" :class="{'orch-param--wide': v.type==='mysql'}"
                      v-for="v in tplVars(editStep.template_id)" :key="'hv'+hid+v.name">
                      <label>{{v.label || v.name}}<b v-if="v.required">*</b></label>
                      <!-- 平台 MySQL 连接（type=mysql）：与基础建设同一个组件，只落连接 ID；
                           地址/端口/管理员账号在渲染期由后端按连接展开，密码不经过前端。 -->
                      <mysql-conn-select v-if="v.type==='mysql'" :model-value="hostMySQLPick(editStep,hid)"
                        :conns="mysqlConns" :loading="mysqlConnsLoading" :disabled="hostLocked(editStep,hid)"
                        @change="val => onHostMySQLPick(editStep,hid,v,val)" />
                      <el-input v-else-if="hostMySQLConn(editStep,hid) && isMySQLDerived(v.name)" size="small"
                        :model-value="mysqlConnHint(editStep,hid,v.name)" disabled />
                      <el-input v-else size="small" :disabled="hostLocked(editStep,hid)"
                        :model-value="hostVarValue(editStep,hid,v)" @input="val => setHostVar(editStep,hid,v,val)"
                        :placeholder="v.default ? ('默认: ' + v.default) : '必填'" />
                      <span v-if="v.type==='mysql'" class="deploy-var-hint">
                        {{ hostMySQLConn(editStep,hid) ? '地址与管理员账号由该连接带出，密码执行时注入' : '留空则手动填写地址与管理员账密' }}
                      </span>
                    </div>
                  </div>
                </div>
              </div>
            </div>
          </template>

          <div class="orch-ed-sec">
            <div class="orch-ed-sec-title">失败策略</div>
            <div class="orch-fail-row">
              <el-checkbox v-model="editStep.continue_on_error">本步骤失败的仍继续参与后续步骤</el-checkbox>
              <span class="orch-retry">重试
                <el-input-number v-model="editStep.retry_count" size="small" :min="0" :max="5" controls-position="right" style="width:90px" /> 次 ·
                间隔 <el-input-number v-model="editStep.retry_interval_sec" size="small" :min="5" :max="600" controls-position="right" style="width:110px" /> 秒
              </span>
            </div>
          </div>
        </template>
        <div v-else class="orch-ed-empty">
          <div class="deploy-placeholder">在左侧点击步骤，在右侧配置该步骤的主机与变量</div>
        </div>
      </div>
    </div>
    <div class="deploy-sel-count" style="display:block;margin-top:10px">
      主机与变量配置即时生效；点击右下角「保存」才会写入数据库。
      <template v-if="form.runStepCount">已执行过的任务只允许追加：已完成的主机与步骤置灰锁定，执行时自动跳过，可给已有步骤追加主机或在末尾追加新步骤。</template>
    </div>

    <template #footer>
      <el-button @click="editorVisible=false">取消</el-button>
      <el-button type="primary" :disabled="!formValid" @click="saveOrch">保存</el-button>
    </template>
  </el-dialog>

  <!-- 添加步骤：多选模板（执行过的任务为「追加」模式，原有步骤保持不变） -->
  <el-dialog v-model="addTplVisible" :title="form.runStepCount ? '追加步骤 · 选择模板' : '添加步骤 · 选择模板'" width="50%" top="12vh"
    :close-on-click-modal="false" append-to-body>
    <div v-loading="templatesLoading">
      <div class="deploy-sel-count" style="margin-bottom:8px">
        <template v-if="form.runStepCount">已执行的步骤保持不变，新选模板将追加到流水线末尾 · 已选 {{addSteps.length}} 个</template>
        <template v-else>可多选 · 按勾选顺序作为执行顺序 · 已选 {{addSteps.length}} 个</template>
      </div>
      <div class="orch-tpl-filter">
        <button class="tpl-filter-tab" :class="{active: addTplCat==='全部'}" @click="addTplCat='全部'">全部</button>
        <button v-for="c in addTplCats" :key="c" class="tpl-filter-tab" :class="{active: addTplCat===c}" @click="addTplCat=c">{{c}}</button>
      </div>
      <el-input v-model="addTplFilter" placeholder="搜索模板名" clearable size="small" style="width:220px;margin:10px 0" />
      <div class="tpl-pick-list tpl-pick-list--dlg">
        <div v-for="t in addTemplates" :key="t.id" class="tpl-pick-item" :class="{'tpl-pick-item--sel': addSelIds.has(t.id)}"
          @click="toggleAddTpl(t)">
          <div style="display:flex;align-items:center;gap:10px;min-width:0">
            <el-checkbox :model-value="addSelIds.has(t.id)" @change="toggleAddTpl(t)" @click.stop />
            <span v-if="t.category" class="tpl-cat-chip" :class="catClass(t.category)">{{t.category}}</span>
            <div style="min-width:0"><b>{{t.name}}</b><div v-if="t.description" class="tpl-pick-desc">{{t.description}}</div></div>
          </div>
          <el-tag size="small" type="info">{{(t.variables||[]).length}} 变量</el-tag>
        </div>
        <div v-if="!addTemplates.length" class="deploy-placeholder">无匹配模板</div>
      </div>
    </div>
    <template #footer>
      <el-button @click="addTplVisible=false">取消</el-button>
      <el-button type="primary" :disabled="!addSteps.length" @click="confirmAdd">添加{{ addSteps.length ? ' ' + addSteps.length + ' 个步骤' : '' }}</el-button>
    </template>
  </el-dialog>

  <!-- 运行抽屉：三层结构（只读监控） -->
  <el-drawer v-model="runDrawerVisible" size="50%" :with-header="false" @close="closeRunDrawer">
    <div class="orch-run-drawer" v-loading="drawerLoading">
      <!-- 头部：run 元信息 -->
      <div class="orch-rd-head" v-if="runMeta">
        <div class="orch-rd-title">{{ runMeta.name }} <span class="mono">#{{ runMeta.id }}</span></div>
        <div class="orch-rd-meta">
          <span class="status-badge" :class="runStatusCls(runStatus)"><span class="dot"></span>{{ runBadgeLabel }}</span>
          <span class="mono orch-prog"><span class="ok">{{ runMeta.ok_hosts }}</span> 成功 · <span class="fail">{{ runMeta.fail_hosts }}</span> 失败 · 共 {{ runMeta.total_hosts }} 台</span>
          <span class="mono orch-rd-time">{{ formatTime(runMeta.created_at) }}</span>
          <template v-if="runStatus === 'running'">
            <span v-if="followMode" class="orch-rd-follow">● 自动追踪中</span>
            <span v-else class="orch-rd-follow orch-rd-follow--paused">已暂停自动追踪，点击执行中步骤恢复</span>
          </template>
          <el-button v-if="canRerunRun" class="orch-rd-rerun" size="small" type="primary" plain
            @click="rerunRun(runMeta.id)">{{ rerunLabel }}</el-button>
        </div>
      </div>
      <!-- L1 步骤条 -->
      <div class="orch-rd-l1">
        <template v-for="(s, i) in drawerSteps" :key="s.seq">
          <span v-if="i>0" class="orch-rd-arrow">→</span>
          <span class="orch-rd-step" :class="stepCls(s)" :title="s.name" @click="selectStep(s.seq)">
            <span class="orch-rd-step-no">{{ s.seq }}</span>
            <span class="orch-rd-step-name">{{ s.name }}</span>
            <span class="orch-rd-step-mark">{{ stepMark(s) }}</span>
            <span v-if="stepIsActive(s)" class="orch-rd-step-active"></span>
          </span>
        </template>
        <div v-if="!drawerSteps.length" class="orch-rd-empty">暂无步骤</div>
      </div>
      <!-- L2 主机层 -->
      <div class="orch-rd-l2">
        <div class="orch-rd-sec-title">步骤 {{ selectedSeq }} · 主机</div>
        <div class="orch-rd-hosts">
          <div v-for="h in drawerHosts" :key="h.host_id" class="orch-rd-host">
            <span class="mono orch-rd-host-ip">{{ h.host_ip }}</span>
            <span class="orch-rd-host-name">{{ h.host_name }}</span>
            <span class="status-badge" :class="hostStatusCls(h.status)"><span class="dot"></span>{{ hostStatusLabel(h.status) }}</span>
          </div>
          <div v-if="!drawerHosts.length" class="orch-rd-empty">该步骤暂无主机</div>
        </div>
      </div>
      <!-- L3 日志层 -->
      <div class="orch-rd-l3">
        <div class="orch-rd-sec-title">
          <span>日志 · 步骤 {{ selectedSeq }}</span>
          <el-select v-model="logFilterIp" size="small" clearable placeholder="全部主机" style="width:190px" :teleported="false">
            <el-option v-for="h in drawerHosts" :key="'lf'+h.host_id"
              :label="h.host_ip + (h.host_name ? ' · ' + h.host_name : '')" :value="h.host_ip" />
          </el-select>
        </div>
        <div class="orch-rd-logs" ref="orchLogBox" @scroll="onLogScroll">
          <div v-for="l in filteredLogs" :key="l.id" class="orch-rd-log">
            <span class="mono orch-rd-log-time">{{ logTime(l.ts) }}</span>
            <span class="mono orch-rd-log-ip">{{ l.ip }}</span>
            <span class="orch-rd-log-text">{{ l.text }}</span>
          </div>
          <div v-if="!filteredLogs.length" class="orch-rd-empty">{{ drawerLogs.length ? '当前过滤条件下无日志' : '暂无日志' }}</div>
        </div>
      </div>
    </div>
  </el-drawer>
</div>`,

  data() {
    return {
      allList: [], activeState: '', loading: false,
      detailCache: {}, // orchId -> [templateName...] 列表页流水线预览
      templates: [], templatesLoading: false, hostOptions: [], hostLoading: false,
      // 平台 MySQL 连接候选：步骤变量 type=mysql 时使用（与基础建设共用同一个下拉组件）
      mysqlConns: [], mysqlConnsLoading: false, mysqlConnsLoaded: false,
      editorVisible: false,
      nameDialogVisible: false, nameDraft: '',
      dragIdx: null, dragOver: null,
      form: { id: 0, name: '', description: '', steps: [], runStepCount: 0 },
      // 上次运行的明细状态：'seq:hostID' -> success/failed/skipped/pending（二次编辑时判定锁定）
      runCellStatus: {},
      uidSeed: 1, editIdx: -1,
      addTplVisible: false, addSteps: [], addTplFilter: '', addTplCat: '全部',
      saving: false
    }
  },
  computed: {
    allTags() {
      const set = new Set()
      this.hostOptions.forEach(h => set.add(h.tag || 'other'))
      return [...set].sort()
    },
    formValid() { return !this.invalidReason },
    invalidReason() {
      if (!this.form.name) return '请填写任务名称'
      if (!this.form.steps.length) return '请至少添加一个步骤'
      for (let i = 0; i < this.form.steps.length; i++) {
        const s = this.form.steps[i]
        if (!s.template_id) return '步骤 ' + (i+1) + ' 未选择模板'
        if (!(s.hostIds || []).length) return '步骤 ' + (i+1) + '（' + s.template_name + '）尚未选择主机'
      }
      return ''
    },
    editStep() {
      if (this.editIdx < 0) return null
      return this.form.steps[this.editIdx] || null
    },
    addTemplates() {
      let list = this.templates
      if (this.addTplCat !== '全部') list = list.filter(t => (t.category || '未分类') === this.addTplCat)
      const kw = (this.addTplFilter || '').trim().toLowerCase()
      if (kw) list = list.filter(t => this.subseqMatch(t.name || '', kw))
      return list
    },
    addTplCats() {
      const order = ['系统', '工具', '中间件', '监控', '其他']
      const present = new Set(this.templates.map(t => t.category || '未分类'))
      return [...present].sort((a, b) => {
        const ia = order.indexOf(a), ib = order.indexOf(b)
        return (ia < 0 ? 99 : ia) - (ib < 0 ? 99 : ib)
      })
    },
    addSelIds() { return new Set(this.addSteps.map(s => s.template_id)) },
    displayList() {
      let arr = this.allList
      if (this.activeState) arr = arr.filter(o => o.state === this.activeState)
      const pri = { running: 0, not_started: 1, finished: 2 }
      return [...arr].sort((a, b) => {
        const pa = pri[a.state] ?? 9, pb = pri[b.state] ?? 9
        if (pa !== pb) return pa - pb
        return (b.updated_at || '').localeCompare(a.updated_at || '')
      })
    },
    stateCounts() {
      const c = { all: this.allList.length, running: 0, not_started: 0, finished: 0 }
      this.allList.forEach(o => { if (c[o.state] !== undefined) c[o.state]++ })
      return c
    }
  },
  mounted() { this.loadList() },
  beforeUnmount() { this.disconnectRunSse() },
  methods: {
    async loadList() {
      this.loading = true
      try {
        const r = await api.get('/orchestrations')
        if (r.code === 0) {
          this.allList = r.data || []
          this.allList.forEach(o => this.fetchPipePreview(o))
        }
      } catch(e) {} finally { this.loading = false }
    },
    async fetchPipePreview(o) {
      try {
        const r = await api.get('/orchestrations/' + o.id)
        if (r.code === 0) this.detailCache[o.id] = (r.data.steps || []).map(s => s.template_name)
      } catch(e) {}
    },
    pipePreview(id) { return this.detailCache[id] || [] },
    async onEditorOpen() {
      if (!this.templates.length) {
        this.templatesLoading = true
        try { const r = await api.get('/deploy/templates'); if (r.code === 0) this.templates = r.data || [] } catch(e) {} finally { this.templatesLoading = false }
      }
      if (!this.hostOptions.length) {
        this.hostLoading = true
        try { const r = await api.get('/hosts', { params: { all: 1 } }); if (r.code === 0) this.hostOptions = r.data?.list || [] } catch(e) {} finally { this.hostLoading = false }
      }
      this.mysqlConnsLoaded = false // 每次进编辑器都刷一次：连接可能刚在 MySQL 页新增/改过
      this.loadMySQLConns() // 连接清单变化不频繁，进编辑器时懒加载；失败则退回手动填写
    },
    async loadMySQLConns() {
      if (this.mysqlConnsLoading || this.mysqlConnsLoaded) return
      this.mysqlConnsLoading = true
      try {
        const r = await api.get('/mysql', { params: { all: 1 } })
        if (r.code === 0) { this.mysqlConns = r.data?.list || []; this.mysqlConnsLoaded = true }
      } catch (e) { /* 接口不可用时只影响连接下拉，手填地址仍可用 */ } finally { this.mysqlConnsLoading = false }
    },
    tplVars(tid) {
      const t = this.templates.find(x => x.id === tid)
      // 与基础建设同口径：type=hidden 是平台内部变量（如 db_port 由连接/默认带出），不进表单
      return (t?.variables || []).filter(v => v.type !== 'hidden')
    },
    hostLabel(h) { return window.hostDisplayName ? window.hostDisplayName(h) : (h?.name || '') },
    hostName(hid) {
      const h = this.hostOptions.find(x => x.id === hid)
      return h ? this.hostLabel(h) : ('#' + hid)
    },
    hostIP(hid) { return this.hostOptions.find(h => h.id === hid)?.ip || '' },
    /* ===== 编辑器 ===== */
    // 执行过的任务支持二次编辑：拉一次运行明细，标记每步/每台主机是否已完成，
    // 已完成部分在界面上置灰锁定（继续执行时引擎自动跳过）。
    openEditor(row) {
      if (row) {
        const reqs = [api.get('/orchestrations/' + row.id)]
        if (row.last_run_id) reqs.push(api.get('/orchestration/runs/' + row.last_run_id))
        Promise.all(reqs).then(([r, rr]) => {
          if (r.code !== 0) return
          const o = r.data.orchestration
          const cells = (rr && rr.code === 0) ? (rr.data.steps || []) : []
          const status = {}
          const runSeqs = new Set()
          const executedSeqs = new Set()
          cells.forEach(c => {
            const k = c.seq + ':' + c.host_id
            status[k] = c.status
            runSeqs.add(c.seq)
            if (c.status !== 'pending') executedSeqs.add(c.seq)
          })
          this.runCellStatus = status
          this.form = {
            id: o.id, name: o.name, description: o.description,
            runStepCount: runSeqs.size,
            steps: (r.data.steps || []).map(s => ({
              uid: this.uidSeed++, seq: s.seq, template_id: s.template_id, template_name: s.template_name,
              hostIds: s.host_ids || [], hostVars: s.host_vars || {},
              continue_on_error: !!s.continue_on_error,
              retry_count: s.retry_count || 0, retry_interval_sec: s.retry_interval_sec || 30,
              hostFilter: '', tagFilter: [],
              // 执行过（有任何非 pending 明细）的步骤：模板/顺序/主机锁定
              existing: executedSeqs.has(s.seq)
            }))
          }
          this.editIdx = this.form.steps.length ? 0 : -1
          this.editorVisible = true
        })
      } else {
        this.nameDraft = ''
        this.nameDialogVisible = true
      }
    },
    confirmName() {
      const name = this.nameDraft.trim()
      if (!name) return
      this.runCellStatus = {}
      this.form = { id: 0, name, description: '', steps: [], runStepCount: 0 }
      this.editIdx = -1
      this.nameDialogVisible = false
      this.editorVisible = true
    },
    /* ===== 流水线节点 ===== */
    catClass(c) {
      return ({ '系统': 'cat-sys', '工具': 'cat-tool', '中间件': 'cat-mid', '监控': 'cat-mon' })[c] || 'cat-other'
    },
    subseqMatch(name, q) {
      let i = 0
      const lower = name.toLowerCase()
      for (const ch of lower) { if (ch === q[i]) i++ }
      return i >= q.length
    },
    addClick() {
      // 回填：已加入流水线的模板保持勾选（确认时整体替换，保留已配置内容）；
      // 执行过的任务只能追加，已执行步骤不再出现在候选里，避免被误删/改序。
      this.addSteps = this.form.runStepCount ? [] : this.form.steps.map(st => ({ ...st }))
      this.addTplFilter = ''
      this.addTplCat = '全部'
      this.addTplVisible = true
    },
    toggleAddTpl(t) {
      const i = this.addSteps.findIndex(s => s.template_id === t.id)
      if (i >= 0) { this.addSteps.splice(i, 1); return }
      this.addSteps.push({
        uid: this.uidSeed++, template_id: t.id, template_name: t.name,
        hostIds: [], hostVars: {}, tagFilter: [], hostFilter: '',
        continue_on_error: false, retry_count: 0, retry_interval_sec: 30
      })
    },
    confirmAdd() {
      if (!this.addSteps.length) return
      if (this.form.runStepCount) {
        // 追加模式：原有步骤原样保留，新步骤接在末尾（backend 只接受末尾追加）
        const start = this.form.steps.length
        this.form.steps = this.form.steps.concat(this.addSteps)
        this.editIdx = start
        this.addSteps = []
        this.addTplVisible = false
        return
      }
      const sel = this.editIdx >= 0 ? this.form.steps[this.editIdx]?.uid : null
      this.form.steps = this.addSteps
      this.addSteps = []
      this.editIdx = sel != null ? Math.max(0, this.form.steps.findIndex(x => x.uid === sel)) : (this.form.steps.length ? 0 : -1)
      this.addTplVisible = false
    },
    removeStep(i) {
      const s = this.form.steps[i]
      if (s && s.existing) { ElMessage.warning('该步骤已执行，不能删除'); return }
      if (this.form.runStepCount && i !== this.form.steps.length - 1) {
        ElMessage.warning('已执行的任务只能从末尾移除新增步骤'); return
      }
      this.form.steps.splice(i, 1)
      if (this.editIdx > i) this.editIdx--
      else if (this.editIdx === i) this.editIdx = this.form.steps.length ? Math.min(i, this.form.steps.length - 1) : -1
    },
    onDragStart(i, e) {
      if (this.form.runStepCount) return // 执行过的任务顺序锁定
      this.dragIdx = i; e.dataTransfer.effectAllowed = 'move'
      try { e.dataTransfer.setData('text/plain', String(i)) } catch(err) {}
    },
    onDragEnd() { this.dragIdx = null; this.dragOver = null },
    onDropTo(i) {
      if (this.form.runStepCount) return
      const from = this.dragIdx
      this.dragIdx = null; this.dragOver = null
      if (from == null || from === i) return
      const arr = this.form.steps
      const [m] = arr.splice(from, 1)
      arr.splice(i, 0, m)
      if (this.editIdx === from) this.editIdx = i
      else if (this.editIdx > from && this.editIdx <= i) this.editIdx--
      else if (this.editIdx < from && this.editIdx >= i) this.editIdx++
    },
    /* ===== 抽屉内：主机 ===== */
    unitHosts(s) {
      const kw = (s.hostFilter || '').toLowerCase()
      const tags = s.tagFilter || []
      let list = this.hostOptions
      if (kw) list = list.filter(h => window.hostMatchesKeyword ? window.hostMatchesKeyword(h, kw) : ((h.name||'').toLowerCase().includes(kw) || (h.ip||'').includes(kw)))
      if (tags.length) list = list.filter(h => tags.includes(h.tag || 'other'))
      return list
    },
    /* ===== 执行锁定：已完成的步骤/主机只读 ===== */
    // 该主机在该步骤是否已成功（成功即锁定，继续执行时跳过）
    hostLocked(s, hid) {
      if (!s || !s.existing) return false
      return this.runCellStatus[s.seq + ':' + hid] === 'success'
    },
    // 整步都已完成：模板/顺序/主机全部锁定（仍可在末尾追加新步骤）
    stepDone(s) {
      const ids = (s && s.hostIds) || []
      return ids.length > 0 && ids.every(hid => this.hostLocked(s, hid))
    },
    stepHasLockedHost(s) { return ((s && s.hostIds) || []).some(hid => this.hostLocked(s, hid)) },
    // 该主机在这个步骤已执行过（成功/失败/跳过）：不能移除，只能追加；
    // 失败的仍可改变量后重跑，成功的连变量也锁定。
    hostFixed(s, hid) {
      if (!s || !s.existing) return false
      const st = this.runCellStatus[s.seq + ':' + hid]
      return !!st && st !== 'pending'
    },
    hostSelectable(s, hid) { return !this.hostLocked(s, hid) && !this.hostFixed(s, hid) },
    unitAllSelected(s) {
      const list = this.unitHosts(s).filter(h => this.hostSelectable(s, h.id))
      return list.length > 0 && list.every(h => (s.hostIds||[]).includes(h.id))
    },
    toggleUnitHost(s, id) {
      if (!this.hostSelectable(s, id)) return // 已完成 / 已纳入的主机锁定
      if (!s.hostIds) s.hostIds = []
      const i = s.hostIds.indexOf(id)
      i >= 0 ? s.hostIds.splice(i, 1) : s.hostIds.push(id)
    },
    toggleAllUnitHosts(s) {
      // 批量操作只作用于可增删的主机，绝不把已完成/已纳入的主机取消掉
      const list = this.unitHosts(s).filter(h => this.hostSelectable(s, h.id))
      if (this.unitAllSelected(s)) s.hostIds = (s.hostIds||[]).filter(id => !list.some(h => h.id === id))
      else list.forEach(h => { if (!(s.hostIds||[]).includes(h.id)) s.hostIds.push(h.id) })
    },
    /* ===== 抽屉内：变量 ===== */
    // 模板里的 MySQL 连接选择器变量（type=mysql），没有则返回 null
    tplMySQLVar(tid) {
      return (this.tplVars(tid) || []).find(v => v.type === 'mysql') || null
    },
    hostMySQLPick(s, hid) {
      const v = this.tplMySQLVar(s.template_id)
      if (!v) return 0
      return parseInt(this.hostVarValue(s, hid, v), 10) || 0
    },
    hostMySQLConn(s, hid) {
      return this.mysqlConns.find(c => c.id === this.hostMySQLPick(s, hid)) || null
    },
    // 已选连接时由连接带出的字段：表单上改为只读展示，不再手填
    isMySQLDerived(name) { return window.MySQLConnSelect.isDerived(name) },
    mysqlConnHint(s, hid, name) { return window.MySQLConnSelect.hintOf(this.hostMySQLConn(s, hid), name) },
    // 只落连接 ID：地址/端口/管理员账号/密码在渲染期由后端展开（单一事实来源）
    onHostMySQLPick(s, hid, v, val) {
      const id = parseInt(val, 10) || 0
      this.setHostVar(s, hid, v, id > 0 ? String(id) : '')
      if (!id) {
        // 切回手动填写：清掉上一次连接留下的派生值，避免表单里残留别人的地址
        const m = (s.hostVars || {})[String(hid)] || {}
        window.MySQLConnSelect.derivedVars.forEach(name => { delete m[name] })
      }
    },
    hostVarValue(s, hid, v) {
      const hv = (s.hostVars || {})[String(hid)] || {}
      return hv[v.name] !== undefined ? hv[v.name] : ''
    },
    setHostVar(s, hid, v, val) {
      if (this.hostLocked(s, hid)) return // 已完成主机的变量锁定
      const key = String(hid)
      if (!s.hostVars) s.hostVars = {}
      if (!s.hostVars[key]) s.hostVars[key] = {}
      if (val === '' || val == null) delete s.hostVars[key][v.name]
      else s.hostVars[key][v.name] = val
    },
    hostVarCount(s, hid) { return Object.keys((s.hostVars || {})[String(hid)] || {}).length },
    hostVarTotal(s) { return Object.values(s.hostVars || {}).filter(m => Object.keys(m).length).length },
    clearHostVar(s, hid) {
      if (this.hostLocked(s, hid)) return
      if (s.hostVars) delete s.hostVars[String(hid)]
    },
    clearHostVars(s) {
      if (this.stepHasLockedHost(s)) return
      s.hostVars = {}
    },
    copyFirstHostVars(s) {
      const ids = s.hostIds || []
      if (ids.length < 2) return
      const src = (s.hostVars || {})[String(ids[0])]
      if (!src || !Object.keys(src).length) { ElMessage.warning('首台主机没有覆盖项'); return }
      // 已完成主机不覆盖（变量已锁定）
      ids.slice(1).forEach(hid => { if (!this.hostLocked(s, hid)) s.hostVars[String(hid)] = { ...src } })
    },
    /* ===== 保存 / 删除 ===== */
    async saveOrch() { const ok = await this.doSave(); if (ok) { this.editorVisible = false } },
    async doSave() {
      const payload = {
        name: this.form.name, description: this.form.description, enabled: true,
        steps: this.form.steps.map(s => ({
          template_id: s.template_id,
          host_ids: s.hostIds || [],
          host_vars: s.hostVars || {},
          continue_on_error: !!s.continue_on_error,
          retry_count: +s.retry_count || 0,
          retry_interval_sec: +s.retry_interval_sec || 30 }))
      }
      try {
        const r = this.form.id ? await api.put('/orchestrations/' + this.form.id, payload) : await api.post('/orchestrations', payload)
        if (r.code === 0) {
          if (!this.form.id && r.data?.id) this.form.id = r.data.id // 新建后回写，避免再次保存撞重名
          ElMessage.success('已保存'); this.loadList(); return true
        }
        ElMessage.error(r.message || '保存失败')
        return false
      } catch(e) { return false }
    },
    removeOrch(row) {
      ElMessageBox.confirm('确认删除任务「' + row.name + '」？将同时删除其运行记录与执行明细。', '提示', { type: 'warning' })
        .then(async () => { const r = await api.delete('/orchestrations/' + row.id); if (r.code === 0) { ElMessage.success('已删除'); this.loadList() } })
        .catch(() => {})
    },
    /* ===== 运行 ===== */
    startRun(row) {
      ElMessageBox.confirm(
        '按顺序执行任务「' + row.name + '」共 ' + row.step_count + ' 个步骤？执行结束后，失败的步骤可在记录上「重跑失败」，已成功的步骤会自动跳过。',
        '确认执行', { type: 'warning', confirmButtonText: '开始执行', cancelButtonText: '取消' })
      .then(async () => {
        try {
          const r = await api.post('/orchestrations/' + row.id + '/run', {})
          if (r.code === 0) {
            ElMessage.success('任务已开始执行')
            const runId = r.data?.run_id
            if (runId) this.openRunDrawer(runId)
          } else {
            ElMessage.error(r.message || '执行失败')
          }
        } catch(e) {}
      }).catch(() => {})
    },
    stateLabel(s) { return { running:'运行中', not_started:'未开始', finished:'已结束' }[s] || '未开始' },
    stateClass(s) { return { running:'running', not_started:'unverified', finished:'completed' }[s] || 'unverified' },
    rowClick(row) {
      if (row.state === 'running' || row.state === 'finished') this.openRunDrawer(row.last_run_id)
    },
    formatTime(t) {
      if (!t) return '-'
      const d = new Date(t.replace(' ', 'T'))
      return d.getFullYear() + '-' + String(d.getMonth()+1).padStart(2,'0') + '-' + String(d.getDate()).padStart(2,'0') + ' ' + String(d.getHours()).padStart(2,'0') + ':' + String(d.getMinutes()).padStart(2,'0')
    }
  }
}
