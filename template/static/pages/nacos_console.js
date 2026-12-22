// Nacos 配置控制台：命名空间切换 + 配置检索 + 查看 / 编辑发布 / 删除。
//
// 合并命名空间：工具里的虚拟命名空间（Nacos 中并不存在）。它由若干真实命名空间组成，
// 收录的每条配置在几份之间内容一致；改一次写所有成员，隐藏 / 排序只动工具自己的记录。
// 新建时可以为空，也可以先比对再引入（不一致的条目根本引不进来）。
window.NacosConsole = {
  props: { conn: { type: Object, required: true } },
  emits: ['exit'],
  template: `
<div class="page-card nacos-console" :class="{ 'is-full': fullscreen }">
  <div class="card-header reg-whd">
    <el-button text @click="$emit('exit')" style="margin-right:2px"><el-icon><Back /></el-icon></el-button>
    <div class="reg-whd-title">
      <div class="reg-whd-name">
        <span class="title">{{ conn.name }}</span>
        <span class="action-badge host">Nacos</span>
        <span v-if="!conn.username" class="action-badge other" data-infra-tip="连接未配置账号，按匿名访问">匿名</span>
      </div>
      <div class="mono reg-whd-url">{{ conn.address }}</div>
    </div>
    <div class="header-extra">
      <template v-if="isMerged">
        <el-button text @click="openImport"><el-icon style="margin-right:4px"><Download /></el-icon>引入配置</el-button>
        <el-button text @click="openCompose"><el-icon style="margin-right:4px"><Sort /></el-icon>编排</el-button>
      </template>
      <!-- 成员对比：直接看合并空间里哪几条不一致，选定标准后发布到另一份 -->
      <el-button v-if="isMerged && mergeMemberCount >= 2" text @click="openMergeCompare"><el-icon style="margin-right:4px"><CopyDocument /></el-icon>对比成员</el-button>
      <el-button text @click="reloadAll"><el-icon style="margin-right:4px"><Refresh /></el-icon>刷新</el-button>
      <!-- 合并空间不提供新建入口：那里只允许编辑已收录的配置 -->
      <el-button v-if="!isMerged" type="primary" @click="openNew">新建配置</el-button>
    </div>
  </div>

  <!-- 命名空间：虚拟的合并空间排在前面，其后是 Nacos 里的真实命名空间 -->
  <div class="nacos-ns-tabs" v-loading="loadingNs">
    <button v-for="m in mergedList" :key="'m' + m.id" type="button"
      class="nacos-ns-tab nacos-ns-tab--vmerge" :class="{ active: ns === 'm:' + m.id }"
      :data-infra-tip="'合并命名空间 · 成员：' + m.namespaces.map(nsName).join(' + ') + ' · 只有发布会写入 Nacos，其余操作只改本地'" @click="selectMerged(m)">
      <el-icon class="nacos-ns-tab-ico"><Files /></el-icon>
      <span class="nacos-ns-tab-name">{{ m.name }}</span>
      <span class="nacos-ns-tab-count">{{ m.items.length }}</span>
    </button>
    <button v-for="n in orderedNamespaces" :key="n.namespace || 'public'" type="button"
      class="nacos-ns-tab" :class="{ active: !isMerged && isCurrentNs(n) }" :data-infra-tip="nsTitle(n)" @click="selectNs(n)">
      <span class="nacos-ns-tab-name">{{ nsNameOf(n) }}</span>
      <span v-if="n.config_count > 0" class="nacos-ns-tab-count">{{ n.config_count }}</span>
    </button>
    <button v-if="namespaces.length >= 2" type="button" class="nacos-ns-tabs-set" data-infra-tip="用多个命名空间拼一个虚拟命名空间" @click="openCreate">
      <el-icon><Plus /></el-icon><span>合并空间</span>
    </button>
    <span v-if="!loadingNs && !namespaces.length" class="nacos-ns-tabs-empty">未读取到命名空间</span>
  </div>

  <div class="nacos-body">
    <!-- 左：配置列表 -->
    <section class="nacos-list">
      <div class="nacos-search">
        <el-input v-model="kw" size="small" clearable placeholder="按 dataId 检索（支持 * 通配）" @keyup.enter="search" @clear="search">
          <template #append><el-button :loading="loadingList" @click="search"><el-icon><Search /></el-icon></el-button></template>
        </el-input>
        <el-input v-model="groupKw" size="small" clearable placeholder="按 group 过滤（可空）" @keyup.enter="search" @clear="search" />
      </div>
      <div class="nacos-list-head">
        <span>{{ total }} 条配置</span>
        <span :data-infra-value="isMerged ? mergeMembersTitle : (ns || 'public')">{{ isMerged ? ('合并 ' + mergeMemberCount + ' 份') : activeNsName }}</span>
      </div>
      <div class="nacos-list-scroll" v-loading="loadingList">
        <button v-for="it in configs" :key="it.data_id + '@' + it.group" type="button"
          class="nacos-item" :class="{ active: isActive(it) }" @click="pick(it)">
          <span class="nacos-item-id">{{ it.data_id }}</span>
          <span class="nacos-item-meta">
            <span class="mono">{{ it.group }}</span>
            <span class="nacos-fmt" :class="'nacos-fmt--' + kindOf(it)">{{ labelOf(it) }}</span>
            <span v-if="isMerged && it.state !== 'same'" class="nacos-state" :class="'nacos-state--' + it.state">{{ stateText(it.state) }}</span>
          </span>
        </button>
        <div v-if="!loadingList && !configs.length" class="nacos-empty-list">
          {{ isMerged ? (activeMerged && !activeMerged.items.length ? '还没有引入配置' : '没有匹配的配置') : (kw || groupKw ? '没有匹配的配置' : '该命名空间下暂无配置') }}
        </div>
      </div>
      <div class="nacos-pager" v-if="total > pageSize">
        <el-pagination v-model:current-page="page" :page-size="pageSize" :total="total" layout="prev, pager, next" size="small" @current-change="loadConfigs" />
      </div>
    </section>

    <!-- 右：详情 / 编辑器 -->
    <section class="nacos-detail">
      <template v-if="detail">
        <div class="nacos-detail-head">
          <div class="nacos-detail-title">
            <span class="nacos-detail-id">{{ detail.data_id }}</span>
            <span class="nacos-detail-group mono">{{ detail.group }}</span>
            <span class="nacos-fmt" :class="'nacos-fmt--' + fmtKind">{{ fmtLabel }}</span>
          </div>
          <div class="nacos-detail-ops">
            <el-button v-if="isMerged && detail.sides && detail.sides.length > 1" size="small" @click="openCompare()">对比成员</el-button>
            <template v-if="!editing">
              <el-button size="small" @click="startEdit">编辑</el-button>
            </template>
            <template v-else>
              <el-button size="small" @click="cancelEdit">取消</el-button>
              <el-button size="small" type="primary" :loading="saving" @click="publish">发布</el-button>
            </template>
          </div>
        </div>
        <div class="nacos-detail-meta">
          <span class="mono">md5 {{ detail.md5 || '-' }}</span>
          <span :data-infra-value="isMerged ? mergeMembersTitle : (detail.tenant || 'public')">{{ isMerged ? ('合并 · ' + mergeLabel) : ('命名空间 ' + activeNsName) }}</span>
          <span v-if="detail.app_name">{{ detail.app_name }}</span>
          <span>{{ lineTotal }} 行 · {{ sizeText }}</span>
        </div>

        <!-- 合并空间里的差异提示：只在不一致 / 缺一份时出现 -->
        <div v-if="isMerged && detail.state && detail.state !== 'same'" class="nacos-merge-bar">
          <div class="nacos-merge-bar-head">
            <span class="nacos-state" :class="'nacos-state--' + detail.state">{{ stateText(detail.state) }}</span>
            <span class="nacos-merge-bar-tip">发布时会用当前显示的内容覆盖所有成员</span>
            <el-button text size="small" style="margin-left:auto" @click="openCompare()">对比差异</el-button>
          </div>
          <div class="nacos-merge-sides">
            <div v-for="s in detail.sides" :key="s.namespace" class="nacos-merge-side">
              <span class="nacos-merge-side-name">{{ nsName(s.namespace) }}</span>
              <span class="mono nacos-merge-side-md5">{{ s.exists ? (s.md5 || '-').slice(0, 12) : '缺失' }}</span>
              <el-button v-if="s.exists" text size="small" @click="openCompare(s.namespace)">合并处理</el-button>
            </div>
          </div>
        </div>

        <!-- 编辑态：高亮层 + 行号 + 缩进参考线 + 缩略图；textarea 只负责输入与滚动 -->
        <div v-if="editing" class="nacos-edit nacos-dark">
          <div class="nacos-edit-main">
            <div class="nacos-edit-gutter" ref="editGutter">
              <div v-for="n in editLineCount" :key="n">{{ n }}</div>
            </div>
            <div class="nacos-edit-wrap">
              <pre class="nacos-edit-pre" ref="editPre" aria-hidden="true"><span class="nacos-edit-canvas" :style="{ transform: 'translate(' + editScrollX + 'px,' + editScrollY + 'px)' }"><span class="nacos-guides"><i v-for="(g, i) in guides" :key="i" :class="'nacos-guide lvl-' + g.depth" :style="g.style"></i></span><code ref="editHl" class="nacos-edit-hl" v-html="editHtml"></code></span></pre>
              <textarea ref="editTa" v-model="content" class="nacos-edit-ta" wrap="off" spellcheck="false"
                @scroll="syncEditScroll" @keydown="onEditorKeydown"></textarea>
            <!-- 搜索浮层：贴在正文右上角，不占版面，Ctrl+F 开关 -->
            <div v-if="findOpen" class="nacos-find nacos-find--float">
              <el-input ref="findInput" v-model="findInput" size="small" class="nacos-find-inp"
                placeholder="搜索当前配置（回车下一个 · Esc 关闭）"
                @keydown="onFindKeydown">
                <template #prefix><el-icon><Search /></el-icon></template>
              </el-input>
              <span class="nacos-search-count">{{ findTotal ? (findIdx + 1) + '/' + findTotal : (findKw ? '无匹配' : '') }}</span>
              <el-button text size="small" :disabled="!findTotal" @click="jumpFind(-1)"><el-icon><ArrowUp /></el-icon></el-button>
              <el-button text size="small" :disabled="!findTotal" @click="jumpFind(1)"><el-icon><ArrowDown /></el-icon></el-button>
              <el-button text size="small" @click="closeFind"><el-icon><Close /></el-icon></el-button>
            </div>
            </div>
            <div class="nacos-minimap" ref="mini" data-infra-tip="缩略图：点击或拖动跳转" @mousedown.prevent="onMiniDown">
              <pre class="nacos-mini-pre">{{ content }}</pre>
              <div class="nacos-mini-view" :style="{ top: miniTop + 'px', height: miniH + 'px' }"></div>
            </div>
          </div>
        </div>

        <!-- 预览态：与编辑态同一套表面（行号 / 缩进参考线 / 缩略图 / 搜索），双击进编辑 -->
        <div v-else class="nacos-viewer nacos-dark" data-infra-tip="双击正文进入编辑">
          <div class="nacos-viewer-bar">
            <span class="nacos-viewer-hint">{{ fmtLabel }} · 双击正文可编辑 · Ctrl+F 搜索</span>
            <el-button v-if="canPretty" text size="small" @click="showRaw = !showRaw">{{ showRaw ? '格式化' : '原文' }}</el-button>
            <div class="nacos-viewer-ops">
              <el-button text size="small" @click="fullscreen = !fullscreen">{{ fullscreen ? '退出全屏' : '全屏' }}</el-button>
            </div>
          </div>
          <div class="nacos-viewer-main">
            <div class="nacos-code-wrap">
            <div class="nacos-code" ref="codeBox" :class="{ 'is-wrap': wrap }" @scroll="updateMiniView" @dblclick="startEdit">
              <span class="nacos-guides"><i v-for="(g, i) in viewGuides" :key="i" :class="'nacos-guide lvl-' + g.depth" :style="g.style"></i></span>
              <div v-for="(html, i) in codeLines" :key="i" class="nacos-code-row">
                <span class="nacos-code-ln">{{ i + 1 }}</span>
                <span class="nacos-code-txt" :style="rowWrapStyle(i)" v-html="html"></span>
              </div>
              <div v-if="!hasContent" class="nacos-code-empty">（空配置）</div>
            </div>
            <!-- 搜索浮层：贴在正文右上角，不占版面，Ctrl+F 开关 -->
            <div v-if="findOpen" class="nacos-find nacos-find--float">
              <el-input ref="findInput" v-model="findInput" size="small" class="nacos-find-inp"
                placeholder="搜索当前配置（回车下一个 · Esc 关闭）"
                @keydown="onFindKeydown">
                <template #prefix><el-icon><Search /></el-icon></template>
              </el-input>
              <span class="nacos-search-count">{{ findTotal ? (findIdx + 1) + '/' + findTotal : (findKw ? '无匹配' : '') }}</span>
              <el-button text size="small" :disabled="!findTotal" @click="jumpFind(-1)"><el-icon><ArrowUp /></el-icon></el-button>
              <el-button text size="small" :disabled="!findTotal" @click="jumpFind(1)"><el-icon><ArrowDown /></el-icon></el-button>
              <el-button text size="small" @click="closeFind"><el-icon><Close /></el-icon></el-button>
            </div>
            </div>
            <div class="nacos-minimap" ref="miniView" data-infra-tip="缩略图：点击或拖动跳转" @mousedown.prevent="onMiniDownView">
              <pre class="nacos-mini-pre">{{ displayText }}</pre>
              <div class="nacos-mini-view" :style="{ top: miniTop + 'px', height: miniH + 'px' }"></div>
            </div>
          </div>
        </div>
      </template>
      <div v-else class="nacos-detail-empty" v-loading="loadingDetail">
        <template v-if="isMerged && activeMerged && !activeMerged.items.length">
          <div class="nacos-detail-empty-title">「{{ activeMerged.name }}」还没有引入配置</div>
          <div class="nacos-detail-empty-sub">从成员命名空间里挑一批内容一致的配置引进来，之后改一份等于改全部。</div>
          <el-button size="small" type="primary" style="margin-top:6px" @click="openImport">引入配置</el-button>
        </template>
        <template v-else>
          <div class="nacos-detail-empty-title">选择左侧配置查看内容</div>
          <div class="nacos-detail-empty-sub">支持检索 dataId / group；打开后可编辑并发布到当前命名空间。</div>
        </template>
      </div>
    </section>
  </div>

  <!-- 新建配置 -->
  <el-dialog v-model="newDialog" title="新建配置" width="720px" append-to-body>
    <el-form :model="newForm" label-position="top">
      <div class="mysql-two-col">
        <el-form-item label="Data ID" required><el-input v-model="newForm.data_id" placeholder="例如：order-service.yaml" /></el-form-item>
        <el-form-item label="Group" required><el-input v-model="newForm.group" placeholder="DEFAULT_GROUP" /></el-form-item>
      </div>
      <div class="mysql-two-col">
        <el-form-item label="类型">
          <el-select v-model="newForm.type" style="width:100%">
            <el-option v-for="t in types" :key="t" :label="t" :value="t" />
          </el-select>
        </el-form-item>
        <el-form-item label="写入范围">
          <el-input :model-value="activeNsName" disabled />
        </el-form-item>
      </div>
      <el-form-item label="内容">
        <textarea v-model="newForm.content" class="nacos-editor nacos-editor--dialog" spellcheck="false" placeholder="配置正文"></textarea>
      </el-form-item>
    </el-form>
    <template #footer><el-button @click="newDialog=false">取消</el-button><el-button type="primary" :loading="saving" @click="createConfig">发布</el-button></template>
  </el-dialog>

  <!-- 新建合并命名空间 -->
  <el-dialog v-model="createDlg" title="新建合并命名空间" width="580px" append-to-body>
    <div class="nacos-merge-hint">
      合并命名空间只存在于本工具里，Nacos 中不会新增。它由下面勾选的几个真实命名空间组成。
      在这里，只有"编辑配置后发布"会写入成员；引入、隐藏、排序、移出、解散都不会动 Nacos。
    </div>
    <el-form label-position="top">
      <el-form-item label="名称" required>
        <el-input v-model="createForm.name" placeholder="例如：生产配置（a-1 + a-2）" />
      </el-form-item>
      <el-form-item label="成员命名空间（至少两个，第一个为主侧）" required>
        <div class="nacos-merge-picks">
          <label v-for="n in orderedNamespaces" :key="n.namespace || 'public'" class="nacos-merge-pick"
            :class="{ on: createForm.namespaces.includes(n.namespace || '') }" @click.prevent="togglePick(createForm.namespaces, n.namespace || '')">
            <el-checkbox :model-value="createForm.namespaces.includes(n.namespace || '')" @click.stop.prevent="togglePick(createForm.namespaces, n.namespace || '')" />
            <span class="nacos-merge-pick-name">{{ nsNameOf(n) }}</span>
            <span class="nacos-merge-pick-count">{{ n.config_count || 0 }} 条</span>
          </label>
        </div>
      </el-form-item>
    </el-form>
    <template #footer>
      <el-button @click="createDlg=false">取消</el-button>
      <el-button type="primary" :loading="saving" :disabled="createForm.namespaces.length < 2" @click="createMerged(false)">创建</el-button>
      <el-button type="primary" plain :loading="saving" :disabled="createForm.namespaces.length < 2" @click="createMerged(true)">创建并引入配置</el-button>
    </template>
  </el-dialog>

  <!-- 引入配置：只有成员之间完全一致的条目可选 -->
  <el-dialog v-model="importDlg" title="引入配置" width="720px" append-to-body>
    <div class="nacos-merge-hint">
      只列出成员命名空间里内容完全一致的配置。内容不一致或只存在于一侧的，需要先在 Nacos 里对齐，
      这里会标出来但不允许引入——合并空间里不允许存在"表面一份、实际两份不同"的条目。
      引入本身只是登记，不会新建或修改任何配置。
    </div>
    <div class="nacos-import-bar">
      <el-input v-model="importKw" size="small" clearable placeholder="按 dataId 过滤" style="width:200px" @keyup.enter="loadCandidates" @clear="loadCandidates">
        <template #append><el-button :loading="importing" @click="loadCandidates"><el-icon><Search /></el-icon></el-button></template>
      </el-input>
      <span class="nacos-import-stat">可选 {{ importable.length }} 条 · 已选 {{ importPicked.length }} 条</span>
      <el-button v-if="importable.length" text size="small" @click="pickAllImportable">全选可选</el-button>
    </div>
    <div class="nacos-import-list" v-loading="importing">
      <div v-for="c in candidates" :key="c.group + '@' + c.data_id" class="nacos-import-row"
        :class="{ off: !c.selectable || c.imported, on: importPicked.includes(c.group + '@' + c.data_id) }"
        @click="toggleImport(c)">
        <el-checkbox :model-value="importPicked.includes(c.group + '@' + c.data_id)" :disabled="!c.selectable || c.imported"
          @click.stop.prevent="toggleImport(c)" />
        <div class="nacos-import-main">
          <div class="nacos-import-id">{{ c.data_id }}</div>
          <div class="nacos-import-meta mono">{{ c.group }}<span v-if="c.md5"> · md5 {{ (c.md5 || '').slice(0, 8) }}</span></div>
        </div>
        <span class="nacos-state" :class="'nacos-state--' + c.state">{{ stateText(c.state) }}</span>
        <el-button v-if="c.state !== 'same' && !c.imported" text size="small" @click.stop="compareCandidate(c)">对比</el-button>
        <span v-if="c.imported" class="nacos-import-flag">已引入</span>
      </div>
      <div v-if="!importing && !candidates.length" class="nacos-empty-list">没有可引入的配置</div>
    </div>
    <template #footer>
      <el-button @click="importDlg=false">取消</el-button>
      <el-button type="primary" :loading="saving" :disabled="!importPicked.length" @click="doImport">引入 {{ importPicked.length }} 条</el-button>
    </template>
  </el-dialog>

  <!-- 编排：显示 / 隐藏 / 排序，全部只影响工具里的这份清单 -->
  <el-dialog v-model="composeDlg" title="编排配置" width="640px" append-to-body>
    <div class="nacos-merge-hint">
      这里的显示 / 隐藏、顺序只影响工具里的列表，<b>不会删除或修改 Nacos 中的任何配置</b>。
      移出合并空间同样只是取消收录——配置还在原来的命名空间里，随时可以再引入。
    </div>
    <div class="nacos-compose-list">
      <div v-for="(it, i) in composeItems" :key="it.group + '@' + it.data_id" class="nacos-compose-row" :class="{ off: !it.visible }">
        <el-switch v-model="it.visible" size="small" />
        <div class="nacos-compose-main">
          <div class="nacos-compose-id">{{ it.data_id }}</div>
          <div class="nacos-compose-meta mono">{{ it.group }}</div>
        </div>
        <div class="nacos-compose-ops">
          <button type="button" class="nacos-icon-btn" :disabled="i === 0" data-infra-tip="上移" @click="moveItem(i, -1)"><el-icon><Top /></el-icon></button>
          <button type="button" class="nacos-icon-btn" :disabled="i === composeItems.length - 1" data-infra-tip="下移" @click="moveItem(i, 1)"><el-icon><Bottom /></el-icon></button>
          <button type="button" class="nacos-icon-btn danger" data-infra-tip="移出合并空间（不删 Nacos 配置）" @click="composeItems.splice(i, 1)"><el-icon><Remove /></el-icon></button>
        </div>
      </div>
      <div v-if="!composeItems.length" class="nacos-empty-list">还没有收录任何配置</div>
    </div>
    <template #footer>
      <el-button text type="danger" style="margin-right:auto" @click="removeMerged">解散合并空间</el-button>
      <el-button @click="openImport">引入更多配置</el-button>
      <el-button @click="composeDlg=false">取消</el-button>
      <el-button type="primary" :loading="saving" @click="saveCompose">保存</el-button>
    </template>
  </el-dialog>
  <!-- 发布前对比：改了什么一目了然，避免"确认发布？"点顺手了 -->
  <el-dialog v-model="diffDlg" width="86%" top="4vh" append-to-body :close-on-click-modal="false"
    :title="isMerged ? ('确认发布到 ' + mergeMemberCount + ' 个命名空间') : '确认发布配置'">
    <div class="nacos-diff-tip">
      <span class="nacos-diff-stat add">+{{ diffStats.added }}</span>
      <span class="nacos-diff-stat del">-{{ diffStats.removed }}</span>
      <span class="nacos-diff-stat mod">~{{ diffStats.modified }}</span>
      <span class="nacos-diff-scope">{{ isMerged ? ('将写入：' + mergeLabel) : ('写入命名空间：' + activeNsName) }}</span>
    </div>
    <div class="nacos-diff-body">
      <table class="nacos-diff-table">
        <tbody>
          <tr v-for="(row, i) in diffRows" :key="i" :class="'nacos-diff-row ' + row.type">
            <template v-if="row.type === 'fold'">
              <td colspan="4" class="nacos-diff-fold">⋯ 省略 {{ row.count }} 行相同内容 ⋯</td>
            </template>
            <template v-else>
              <td class="nacos-diff-ln">{{ row.oldLn }}</td>
              <td class="nacos-diff-old"><pre>{{ row.oldText }}</pre></td>
              <td class="nacos-diff-ln">{{ row.newLn }}</td>
              <td class="nacos-diff-new"><pre>{{ row.newText }}</pre></td>
            </template>
          </tr>
        </tbody>
      </table>
      <div v-if="!diffRows.length" class="nacos-empty-list">内容没有变化</div>
    </div>
    <template #footer>
      <el-button @click="diffDlg=false">返回修改</el-button>
      <el-button type="primary" :loading="saving" @click="doPublish">确认发布</el-button>
    </template>
  </el-dialog>
  <!-- 成员对比：两栏直比，选定一份直接应用；发布即写入全部成员 -->
  <el-dialog v-model="cmpDlg" width="94%" top="3vh" append-to-body :close-on-click-modal="false" :title="cmpTitle">
    <div class="nacos-cmp-bar">
      <div class="nacos-cmp-pick">
        <span class="nacos-cmp-label">左侧</span>
        <el-select v-model="cmpLeftNs" size="small" @change="buildCompare">
          <el-option v-for="s in cmpSides" :key="s.namespace" :label="cmpOptionLabel(s)" :value="s.namespace" />
        </el-select>
        <span class="nacos-cmp-md5 mono">{{ cmpSideMd5(cmpLeftNs) }}</span>
      </div>
      <div class="nacos-diff-tip nacos-cmp-stats">
        <span class="nacos-diff-stat add">+{{ cmpStats.added }}</span>
        <span class="nacos-diff-stat del">-{{ cmpStats.removed }}</span>
        <span class="nacos-diff-stat mod">~{{ cmpStats.modified }}</span>
      </div>
      <div class="nacos-cmp-pick">
        <span class="nacos-cmp-label">右侧</span>
        <el-select v-model="cmpRightNs" size="small" @change="buildCompare">
          <el-option v-for="s in cmpSides" :key="s.namespace" :label="cmpOptionLabel(s)" :value="s.namespace" :disabled="s.namespace === cmpLeftNs" />
        </el-select>
        <span class="nacos-cmp-md5 mono">{{ cmpSideMd5(cmpRightNs) }}</span>
      </div>
    </div>
    <div class="nacos-cmp-hint">{{ cmpHint }}</div>

    <div class="nacos-merge3 is-two">
      <!-- 左：某一侧原样 -->
      <div class="nacos-merge3-pane">
        <div class="nacos-merge3-head">
          <span class="nacos-merge3-name">{{ cmpSideName(cmpLeftNs) }}</span>
          <span class="nacos-cmp-md5 mono">{{ cmpSideMd5(cmpLeftNs) }}</span>
        </div>
        <div class="nacos-merge3-body" ref="cmpLeftBox" @scroll="syncCmpScroll('left')">
          <table class="nacos-merge3-table">
            <tbody>
              <tr v-for="(row, i) in cmpRows" :key="i" :class="'nacos-diff-row ' + row.type">
                <template v-if="row.type === 'fold'">
                  <td colspan="2" class="nacos-diff-fold">⋯ {{ row.count }} 行相同 ⋯</td>
                </template>
                <template v-else>
                  <td class="nacos-diff-ln">{{ row.oldLn }}</td>
                  <td class="nacos-diff-old"><pre>{{ row.oldText }}</pre></td>
                </template>
              </tr>
            </tbody>
          </table>
          <div v-if="!cmpRows.length" class="nacos-empty-list">（空）</div>
        </div>
      </div>

      <!-- 右：另一侧原样 -->
      <div class="nacos-merge3-pane">
        <div class="nacos-merge3-head">
          <span class="nacos-merge3-name">{{ cmpSideName(cmpRightNs) }}</span>
          <span class="nacos-cmp-md5 mono">{{ cmpSideMd5(cmpRightNs) }}</span>
        </div>
        <div class="nacos-merge3-body" ref="cmpRightBox" @scroll="syncCmpScroll('right')">
          <table class="nacos-merge3-table">
            <tbody>
              <tr v-for="(row, i) in cmpRows" :key="i" :class="'nacos-diff-row ' + row.type">
                <template v-if="row.type === 'fold'">
                  <td colspan="2" class="nacos-diff-fold">⋯ {{ row.count }} 行相同 ⋯</td>
                </template>
                <template v-else>
                  <td class="nacos-diff-ln">{{ row.newLn }}</td>
                  <td class="nacos-diff-new"><pre>{{ row.newText }}</pre></td>
                </template>
              </tr>
            </tbody>
          </table>
          <div v-if="!cmpRows.length" class="nacos-empty-list">（空）</div>
        </div>
      </div>
    </div>

    <template #footer>
      <span class="nacos-cmp-foot-tip">应用其中一份：发布到全部 {{ mergeMemberCount }} 个成员，覆盖各自当前的配置</span>
      <el-button @click="cmpDlg = false">关闭</el-button>
      <el-button :disabled="!cmpCanUse(cmpLeftNs)" :loading="saving" @click="publishCmpSide(cmpLeftNs)">应用左侧</el-button>
      <el-button type="primary" :disabled="!cmpCanUse(cmpRightNs)" :loading="saving" @click="publishCmpSide(cmpRightNs)">应用右侧</el-button>
    </template>
  </el-dialog>

  <!-- 成员对比：直接用合并空间已有的 candidates / config 对比结果，只列不一致项；
       人工为每条选一份做标准，发布时把标准那份写到另一份 -->
  <el-dialog v-model="mcDlg" width="92%" top="4vh" append-to-body :close-on-click-modal="false" title="对比成员 · 不一致清单">
    <div class="nacos-cmp-bar">
      <div class="nacos-cmp-pick">
        <span class="nacos-cmp-label">左侧</span>
        <el-select v-model="mcLeftNs" size="small" @change="loadMergeCompare">
          <el-option v-for="ns in mcMembers" :key="'ml' + ns" :label="nsName(ns)" :value="ns" :disabled="ns === mcRightNs" />
        </el-select>
      </div>
      <div class="nacos-diff-tip nacos-cmp-stats">
        <span class="nacos-diff-stat mod">不一致 {{ mcSummary.diff }}</span>
        <span class="nacos-diff-stat del">仅左 {{ mcSummary.left_only }}</span>
        <span class="nacos-diff-stat add">仅右 {{ mcSummary.right_only }}</span>
        <span class="nacos-diff-stat">无法判定 {{ mcSummary.unknown }}</span>
        <span class="nacos-diff-scope">一致 {{ mcSummary.same }} / 共 {{ mcSummary.total }} 条</span>
      </div>
      <div class="nacos-cmp-pick">
        <span class="nacos-cmp-label">右侧</span>
        <el-select v-model="mcRightNs" size="small" @change="loadMergeCompare">
          <el-option v-for="ns in mcMembers" :key="'mr' + ns" :label="nsName(ns)" :value="ns" :disabled="ns === mcLeftNs" />
        </el-select>
        <el-button text size="small" :loading="mcLoading" @click="loadMergeCompare"><el-icon><Refresh /></el-icon></el-button>
      </div>
    </div>
    <div class="nacos-cmp-hint">
      用合并空间已有的对比结果，只列不一致项。给每条选一份「标准」，发布时把标准那份的正文写到另一份
      （另一份没有就新建）；对比只读，不会删除任何配置。
    </div>

    <div class="nacos-nscmp-list" v-loading="mcLoading">
      <table class="nacos-nscmp-table">
        <thead>
          <tr>
            <th>配置</th>
            <th style="width:100px">状态</th>
            <th style="width:150px">{{ nsName(mcLeftNs) }}</th>
            <th style="width:150px">{{ nsName(mcRightNs) }}</th>
            <th style="width:250px">以哪份为标准</th>
            <th style="width:80px"></th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="it in mcItems" :key="it.group + '@' + it.data_id">
            <td>
              <div class="nacos-nscmp-id">{{ it.data_id }}</div>
              <div class="nacos-nscmp-meta mono">{{ it.group }} · {{ it.type || 'text' }}</div>
            </td>
            <td><span class="nacos-state" :class="'nacos-state--' + it._state">{{ mcStateText(it._state) }}</span></td>
            <td class="nacos-nscmp-md5 mono">{{ mcMd5(it, mcLeftNs) }}</td>
            <td class="nacos-nscmp-md5 mono">{{ mcMd5(it, mcRightNs) }}</td>
            <td>
              <el-radio-group v-model="it.pick" size="small">
                <el-radio-button value="left" :disabled="!mcExists(it, mcLeftNs)">以左为准</el-radio-button>
                <el-radio-button value="right" :disabled="!mcExists(it, mcRightNs)">以右为准</el-radio-button>
              </el-radio-group>
            </td>
            <td><el-button text size="small" @click="openMcDiff(it)">差异</el-button></td>
          </tr>
        </tbody>
      </table>
      <div v-if="!mcLoading && !mcItems.length" class="nacos-empty-list">两份内容完全一致，没有需要处理的不一致项</div>
    </div>

    <template #footer>
      <span class="nacos-cmp-foot-tip">已选 {{ mcPicked.length }} 条 · 发布会覆盖目标侧同名配置，不删除多余配置</span>
      <el-button text size="small" @click="pickMcAll('left')">全部以左为准</el-button>
      <el-button text size="small" @click="pickMcAll('right')">全部以右为准</el-button>
      <el-button @click="mcDlg = false">关闭</el-button>
      <el-button type="primary" :loading="mcPublishing" :disabled="!mcPicked.length" @click="publishMc">
        发布选定的 {{ mcPicked.length }} 条
      </el-button>
    </template>
  </el-dialog>

  <!-- 单条差异：两侧正文逐行对照，只读 -->
  <el-dialog v-model="mcDiffDlg" width="88%" top="4vh" append-to-body :title="mcDiffTitle">
    <div class="nacos-diff-tip">
      <span class="nacos-diff-stat del">← {{ nsName(mcLeftNs) }}</span>
      <span class="nacos-diff-stat add">{{ nsName(mcRightNs) }} →</span>
      <span class="nacos-diff-scope">{{ mcDiffScope }}</span>
    </div>
    <div class="nacos-diff-body">
      <table class="nacos-diff-table">
        <tbody>
          <tr v-for="(row, i) in mcDiffRows" :key="i" :class="'nacos-diff-row ' + row.type">
            <template v-if="row.type === 'fold'">
              <td colspan="4" class="nacos-diff-fold">⋯ 省略 {{ row.count }} 行相同内容 ⋯</td>
            </template>
            <template v-else>
              <td class="nacos-diff-ln">{{ row.oldLn }}</td>
              <td class="nacos-diff-old"><pre>{{ row.oldText }}</pre></td>
              <td class="nacos-diff-ln">{{ row.newLn }}</td>
              <td class="nacos-diff-new"><pre>{{ row.newText }}</pre></td>
            </template>
          </tr>
        </tbody>
      </table>
      <div v-if="!mcDiffRows.length" class="nacos-empty-list">读取不到两侧内容</div>
    </div>
    <template #footer><el-button @click="mcDiffDlg = false">关闭</el-button></template>
  </el-dialog>
</div>`,
  data() {
    return {
      namespaces: [], loadingNs: false,
      mergedList: [], ns: this.conn.namespace || '',
      configs: [], total: 0, page: 1, pageSize: 20, kw: '', groupKw: '', loadingList: false,
      detail: null, content: '', editing: false, saving: false, loadingDetail: false,
      showRaw: false, wrap: true, fullscreen: false,
      editScrollX: 0, editScrollY: 0, guides: [], viewGuides: [], miniTop: 0, miniH: 0,
      findOpen: false, findInput: '', findKw: '', findIdx: 0, findTotal: 0,
      diffDlg: false, diffRows: [], diffStats: { added: 0, removed: 0, modified: 0 },
      cmpDlg: false, cmpLeftNs: '', cmpRightNs: '', cmpRows: [], cmpStats: { added: 0, removed: 0, modified: 0 },
      cmpCtx: null,
      // 成员对比（不一致清单）：直接吃合并空间已有的 candidates / config 结果
      mcDlg: false, mcLoading: false, mcPublishing: false, mcLeftNs: '', mcRightNs: '',
      mcItems: [], mcSummary: { total: 0, same: 0, diff: 0, partial: 0, unknown: 0 },
      mcDiffDlg: false, mcDiffTitle: '', mcDiffRows: [], mcDiffScope: '',
      createDlg: false, createForm: { name: '', namespaces: [] },
      importDlg: false, importKw: '', importing: false, candidates: [], importPicked: [],
      composeDlg: false, composeItems: [],
      newDialog: false, newForm: { data_id: '', group: 'DEFAULT_GROUP', type: 'text', content: '' },
      types: ['text', 'properties', 'yaml', 'json', 'xml', 'html']
    }
  },
  mounted() {
    this.loadNamespaces()
    this.loadMerged().then(() => this.loadConfigs())
    // Ctrl+F 聚焦正文搜索：配置动辄几百行，靠肉眼翻不现实
    this._keyHandler = (e) => {
      if (!(e.ctrlKey || e.metaKey) || !this.detail || this.editing) return
      const tag = (e.target && e.target.tagName ? e.target.tagName : '').toLowerCase()
      const inField = tag === 'input' || tag === 'textarea' || !!(e.target && e.target.isContentEditable)
      if (e.key === 'a' || e.key === 'A') {
        // 预览态 Ctrl+A 只选配置正文：默认会把标签页、搜索框、行号一起框进来，
        // 复制出来就是一坨界面文字。输入框里保持原生行为。
        if (inField) return
        if (this.selectAllCode()) e.preventDefault()
        return
      }
      if (e.key === 'f' || e.key === 'F') {
        e.preventDefault()
        this.toggleFind()
      }
    }
    document.addEventListener('keydown', this._keyHandler)
  },
  beforeUnmount() {
    if (this._keyHandler) document.removeEventListener('keydown', this._keyHandler)
  },
  computed: {
    // public 排在最前，其余按展示名排序：标签页横向排列，顺序稳定才好找
    orderedNamespaces() {
      const arr = this.namespaces.slice()
      arr.sort((a, b) => {
        const pa = a.namespace ? 1 : 0
        const pb = b.namespace ? 1 : 0
        if (pa !== pb) return pa - pb
        return this.nsNameOf(a).localeCompare(this.nsNameOf(b), 'zh-Hans-CN')
      })
      return arr
    },
    activeMerged() {
      if (String(this.ns).indexOf('m:') !== 0) return null
      const id = Number(this.ns.slice(2))
      return this.mergedList.find((m) => m.id === id) || null
    },
    isMerged() { return !!this.activeMerged },
    mergeLabel() { return this.activeMerged ? this.activeMerged.namespaces.map((x) => this.nsName(x)).join(' + ') : '' },
    mergeMembersTitle() { return this.activeMerged ? this.mergeLabel : '' },
    mergeMemberCount() { return this.activeMerged ? this.activeMerged.namespaces.length : 0 },
    activeNsName() { return this.isMerged ? this.activeMerged.name : this.nsName(this.ns) },
    fmtKind() { return this.detail ? ConfigHl.kind(this.detail.data_id, this.detail.type) : 'text' },
    fmtLabel() { return ConfigHl.label(this.fmtKind) },
    hasContent() { return !!(this.detail && this.detail.content) },
    prettyText() { return this.hasContent ? ConfigHl.pretty(this.detail.content, this.fmtKind) : '' },
    // 排版确实改变了正文才给「原文 / 格式化」开关，否则这个按钮点了没反应
    canPretty() { return this.hasContent && this.prettyText !== this.detail.content },
    displayText() { return this.canPretty && !this.showRaw ? this.prettyText : (this.hasContent ? this.detail.content : '') },
    codeLines() {
      if (!this.hasContent) return []
      const lines = ConfigHl.renderLines(this.displayText, this.fmtKind)
      return this.findKw ? lines.map((l) => this.markText(l, this.findKw)) : lines
    },
    // 每行的前导缩进（tab 按 4 列算）：折行悬挂缩进要对齐到这个列
    lineIndents() {
      if (!this.hasContent) return []
      return this.displayText.split('\n').map((line) => {
        let n = 0
        for (const ch of line) {
          if (ch === ' ') n += 1
          else if (ch === '\t') n += 4
          else break
        }
        return n
      })
    },
    lineTotal() { return this.displayText ? this.displayText.split('\n').length : 0 },
    sizeText() { return ConfigHl.sizeText(this.hasContent ? this.detail.content : '') },
    importable() { return this.candidates.filter((c) => c.selectable && !c.imported) },
    mcMembers() { return this.activeMerged ? this.activeMerged.namespaces : [] },
    // 只统计"标准侧真的存在"的选择：另一侧缺失的条目不能选它当标准
    mcPicked() {
      return this.mcItems.filter((it) => {
        if (!it.pick) return false
        return this.mcExists(it, it.pick === 'left' ? this.mcLeftNs : this.mcRightNs)
      })
    },
    cmpSides() { return (this.cmpCtx && this.cmpCtx.sides) ? this.cmpCtx.sides : [] },
    cmpTitle() {
      const d = this.cmpCtx
      return d && d.data_id ? ('对比成员配置 · ' + d.data_id + '（' + d.group + '）') : '对比成员配置'
    },
    cmpHint() {
      const l = this.cmpSide(this.cmpLeftNs)
      const r = this.cmpSide(this.cmpRightNs)
      if (!l || !r) return ''
      if (!l.exists || !r.exists) return '有一侧没有这份配置：只能应用存在的那一份，另一侧会按新建处理。'
      if (!this.cmpStats.added && !this.cmpStats.removed && !this.cmpStats.modified) return '两侧内容完全一致。'
      return '红色是左侧独有或被改动的行，绿色是右侧的对应内容。选一份作为标准，点击「应用左侧 / 应用右侧」发布到全部成员。'
    },
    editLineCount() { return String(this.content || '').split('\n').length },
    // 编辑态高亮层：与 textarea 内容必须逐字符一致，否则光标与文字会错位
    editHtml() {
      const lines = ConfigHl.renderLines(this.content || '', this.fmtKind)
      if (!this.findKw) return lines.join('\n')
      return lines.map((l) => this.markText(l, this.findKw)).join('\n')
    }
  },
  watch: {
    findKw() { this.$nextTick(() => { this.refreshMarks() }) },
    // 预览态重排版（原文/格式化）后：参考线与命中都要重算
    displayText() {
      if (this.editing) return
      this.$nextTick(() => { this.buildViewGuides(); this.refreshMarks(); this.updateMiniView() })
    },
    content() {
      if (!this.editing) return
      this.$nextTick(() => { this.buildGuides(); this.refreshMarks(); this.updateMini() })
    },
    editing(v) {
      if (v) {
        this.$nextTick(() => { this.buildGuides(); this.updateMini() })
      } else {
        this.guides = []
        this.findOpen = false
        this.findKw = ''
        this.findInput = ''
        this.findTotal = 0
        this.findIdx = 0
        this.$nextTick(() => { this.buildViewGuides(); this.updateMiniView() })
      }
    },
    wrap() { this.$nextTick(() => { this.buildViewGuides(); this.updateMiniView() }) }
  },
  methods: {
    kindOf(it) { return ConfigHl.kind(it.data_id, it.type) },
    labelOf(it) { return ConfigHl.label(this.kindOf(it)) },
    // ---- 正文搜索（编辑 / 预览共用：Ctrl+F 开关、开启即聚焦、回车下一个）----
    toggleFind() {
      if (this.findOpen) { this.closeFind(); return }
      this.findOpen = true
      this.$nextTick(() => {
        const box = this.$refs.findInput
        if (box && box.focus) box.focus()
        if (box && box.select) box.select()
        if (this.findKw) this.refreshMarks()
      })
    },
    closeFind() {
      this.findOpen = false
      this.findKw = ''
      this.findInput = ''
      this.findTotal = 0
      this.findIdx = 0
      this.$nextTick(() => {
        this.buildGuides()
        this.buildViewGuides()
        if (this.editing && this.$refs.editTa) this.$refs.editTa.focus()
      })
    },
    onFindKeydown(e) {
      const combo = e.ctrlKey || e.metaKey
      // 必须 stopPropagation：document 上还挂着一个全局 Ctrl+F（关→开 会互相抵消，
      // 表现为"按 Ctrl+F 关不掉搜索框"）
      if (combo && (e.key === 'f' || e.key === 'F')) { e.preventDefault(); e.stopPropagation(); this.closeFind(); return }
      if (e.key === 'Escape') { e.preventDefault(); e.stopPropagation(); this.closeFind(); return }
      if (e.key === 'Enter') { e.preventDefault(); this.onFindEnter(e) }
    },
    onFindEnter(e) {
      const kw = (this.findInput || '').trim()
      if (kw !== this.findKw) {
        this.findKw = kw
        this.findIdx = 0
        this.$nextTick(() => this.jumpFind(0))
        return
      }
      this.jumpFind(e && e.shiftKey ? -1 : 1)
    },
    // markScope 当前可见的代码容器：编辑态是高亮层，预览态是行容器
    markScope() { return this.editing ? this.$refs.editPre : this.$refs.codeBox },
    // markText 把命中包成 mark：按标签切段，只在标签外的文本里替换，别破坏着色 span
    markText(html, kw) {
      if (!kw) return html
      const needle = ConfigHl.esc(kw).toLowerCase()
      if (!needle) return html
      return html.split(/(<[^>]*>)/).map((part) => {
        if (!part || part.charCodeAt(0) === 60) return part
        const lower = part.toLowerCase()
        let idx = lower.indexOf(needle)
        if (idx === -1) return part
        let out = ''
        let last = 0
        while (idx !== -1) {
          out += part.slice(last, idx) + '<mark class="nacos-search-mark">' + part.slice(idx, idx + needle.length) + '</mark>'
          last = idx + needle.length
          idx = lower.indexOf(needle, last)
        }
        return out + part.slice(last)
      }).join('')
    },
    refreshMarks() {
      const scope = this.markScope()
      if (!scope) { this.findTotal = 0; return }
      const marks = Array.from(scope.querySelectorAll('mark.nacos-search-mark'))
      this.findTotal = marks.length
      if (!marks.length) { this.findIdx = 0; return }
      if (this.findIdx >= marks.length) this.findIdx = 0
      marks.forEach((m) => m.classList.remove('is-current'))
      marks[this.findIdx].classList.add('is-current')
      this.scrollToMark(marks[this.findIdx])
    },
    jumpFind(dir) {
      const scope = this.markScope()
      const marks = scope ? Array.from(scope.querySelectorAll('mark.nacos-search-mark')) : []
      if (!marks.length) return
      this.findIdx = ((this.findIdx + dir) % marks.length + marks.length) % marks.length
      marks.forEach((m) => m.classList.remove('is-current'))
      marks[this.findIdx].classList.add('is-current')
      this.scrollToMark(marks[this.findIdx])
    },
    // scrollToMark 把命中滚进视口：滚的是真正的滚动体（编辑态 textarea / 预览态代码容器）
    // selectAllCode 只选中正文文字：跳过行号槽与工具条，复制出来就是配置本身。
    // 不能直接 selectNodeContents(codeBox)——那会把每行的行号一起选进去。
    selectAllCode() {
      const box = this.$refs.codeBox
      if (!box) return false
      const parts = box.querySelectorAll('.nacos-code-txt')
      if (!parts.length) return false
      const last = parts[parts.length - 1]
      const range = document.createRange()
      range.setStart(parts[0], 0)
      range.setEnd(last, last.childNodes.length)
      const sel = window.getSelection()
      if (!sel) return false
      sel.removeAllRanges()
      sel.addRange(range)
      return true
    },
    scrollToMark(mark) {
      const box = this.editing ? this.$refs.editTa : this.$refs.codeBox
      if (!box || !mark) return
      const r = mark.getBoundingClientRect()
      const b = box.getBoundingClientRect()
      // 用「内容绝对坐标」算，不能用屏幕增量：编辑态高亮层靠 transform 跟随滚动，
      // 增量式在重复调用时会自我叠加（跳转后正文被横向顶出视口，行首看不见）
      const x = box.scrollLeft + (r.left - b.left)
      const y = box.scrollTop + (r.top - b.top)
      box.scrollTop = Math.max(0, y - box.clientHeight / 2)
      if (x < box.scrollLeft + 24 || x > box.scrollLeft + box.clientWidth - 40) {
        box.scrollLeft = Math.max(0, x - box.clientWidth / 3)
      }
    },
    // ---- 编辑态 ----
    syncEditScroll(e) {
      const ta = e.target
      this.editScrollY = -ta.scrollTop
      this.editScrollX = -ta.scrollLeft
      if (this.$refs.editGutter) this.$refs.editGutter.scrollTop = ta.scrollTop
      this.updateMini()
    },
    onEditorKeydown(e) {
      const combo = e.ctrlKey || e.metaKey
      if (combo && (e.key === 'f' || e.key === 'F')) {
        e.preventDefault()
        this.toggleFind()
        return
      }
      if (combo && (e.key === '/' || e.key === '?')) {
        e.preventDefault()
        this.toggleComment()
      }
    },
    // ---- 缩进参考线（编辑 / 预览共用）----
    // 核心算法照搬 ops-platform 的 buildCfgGuides：按缩进切出「有子行的块」，
    // 竖线从该块 key 的下一行引到块末行，列取 key 的起始列 —— 不压任何文字。
    guideSegments(text) {
      if (!text) return []
      const lines = text.split('\n')
      const indentOf = (line) => {
        let n = 0
        for (const ch of line) {
          if (ch === ' ') n += 1
          else if (ch === '\t') n += 4
          else break
        }
        return n
      }
      const segs = []
      const stack = []
      let lastContent = 0
      const close = (seg, end) => {
        if (seg.child == null || end <= seg.line) return
        segs.push({ start: seg.line + 1, end: end, col: seg.indent, depth: seg.depth })
      }
      for (let k = 0; k < lines.length; k++) {
        if (!lines[k].trim()) continue
        const ind = indentOf(lines[k])
        lastContent = k
        while (stack.length && ind <= stack[stack.length - 1].indent) close(stack.pop(), k - 1)
        const parent = stack[stack.length - 1]
        if (parent && parent.child == null) parent.child = ind
        stack.push({ indent: ind, line: k, child: null, depth: stack.length })
      }
      while (stack.length) close(stack.pop(), lastContent)
      return segs
    },
    // 编辑态：固定行高，按行号直接算 y
    buildGuides() {
      const code = this.$refs.editHl
      const text = this.content || ''
      if (!code || !text) { this.guides = []; return }
      const cs = getComputedStyle(code)
      const lh = parseFloat(cs.lineHeight) || 21.25
      const charW = this.charWidth(code)
      if (!charW) { this.guides = []; return }
      this.guides = this.guideSegments(text).map((seg) => ({
        depth: seg.depth,
        style: {
          left: (seg.col * charW).toFixed(1) + 'px',
          top: (seg.start * lh).toFixed(1) + 'px',
          height: ((seg.end - seg.start + 1) * lh).toFixed(1) + 'px'
        }
      }))
    },
    // 预览态：行会折行，y 只能按实测行高累加；列从代码列起点算起（跳过行号槽）
    buildViewGuides() {
      const box = this.$refs.codeBox
      const text = this.displayText
      if (!box || !text) { this.viewGuides = []; return }
      const segs = this.guideSegments(text)
      if (!segs.length) { this.viewGuides = []; return }
      const rows = box.querySelectorAll('.nacos-code-row')
      if (!rows.length) { this.viewGuides = []; return }
      const txt = rows[0].querySelector('.nacos-code-txt')
      const charW = txt ? this.charWidth(txt) : 0
      const gutter = txt ? txt.offsetLeft : 58
      this.viewGuides = segs.filter((seg) => rows[seg.start] && rows[seg.end]).map((seg) => {
        const a = rows[seg.start]
        const end = rows[seg.end]
        return {
          depth: seg.depth,
          style: {
            left: (gutter + seg.col * charW).toFixed(1) + 'px',
            top: a.offsetTop.toFixed(1) + 'px',
            height: (end.offsetTop + end.offsetHeight - a.offsetTop).toFixed(1) + 'px'
          }
        }
      })
    },
    // 预览态折行的悬挂缩进：续行与该行 key 对齐（VS Code 的软换行行为）。
    // padding-left 定续行列，text-indent 负值把首行（连同它自带的缩进空格）拉回原位，
    // 这样不折行的行视觉上一格都不动，折行的续行落在 key 起始列。
    rowWrapStyle(i) {
      if (!this.wrap) return null
      const n = this.lineIndents[i] || 0
      if (!n) return null
      // 用 ch 单位（等宽字体下一个「0」的宽度），不依赖 DOM 探针——
      // 首次渲染时 $refs 还没挂上，拿 px 宽度会在渲染期抛错
      return { paddingLeft: n + 'ch', textIndent: -n + 'ch' }
    },
    // 等宽字体单字符宽度：探针实测一次并缓存（改字号时要清缓存）
    charWidth(host) {
      if (this._charW) return this._charW
      const probe = document.createElement('span')
      probe.textContent = '0000000000000000'
      probe.style.cssText = 'position:absolute;left:-9999px;top:-9999px;white-space:pre;visibility:hidden;font:inherit'
      host.appendChild(probe)
      const w = probe.getBoundingClientRect().width / 16
      host.removeChild(probe)
      if (w > 0) this._charW = w
      return w
    },
    // ---- 右侧缩略图（编辑 / 预览共用：整份内容等比缩小 + 视口框，点击/拖动跳转）----
    updateMini() { this.applyMini(this.$refs.editTa, this.$refs.mini) },
    updateMiniView() { this.applyMini(this.$refs.codeBox, this.$refs.miniView) },
    applyMini(el, mini) {
      if (!el || !mini) return
      const h = mini.clientHeight || 1
      const total = Math.max(1, el.scrollHeight)
      this.miniH = Math.max(16, Math.round(h * Math.min(1, el.clientHeight / total)))
      const maxScroll = Math.max(1, total - el.clientHeight)
      this.miniTop = Math.round((h - this.miniH) * (el.scrollTop / maxScroll))
    },
    onMiniDown(e) { this.miniSeek(this.$refs.editTa, this.$refs.mini, e.clientY) },
    onMiniDownView(e) { this.miniSeek(this.$refs.codeBox, this.$refs.miniView, e.clientY) },
    miniSeek(el, mini, clientY) {
      if (!el || !mini) return
      const jump = (y) => {
        const box = mini.getBoundingClientRect()
        const ratio = Math.min(1, Math.max(0, (y - box.top) / box.height))
        el.scrollTop = ratio * Math.max(1, el.scrollHeight - el.clientHeight)
      }
      jump(clientY)
      const move = (ev) => jump(ev.clientY)
      const up = () => {
        document.removeEventListener('mousemove', move)
        document.removeEventListener('mouseup', up)
      }
      document.addEventListener('mousemove', move)
      document.addEventListener('mouseup', up)
    },
    // toggleComment 行首 # 注释切换（YAML / properties 的注释符）
    toggleComment() {
      if (['yaml', 'properties', 'text'].indexOf(this.fmtKind) < 0) {
        ElMessage.warning('该格式不支持 # 注释切换')
        return
      }
      const ta = this.$refs.editTa
      if (!ta) return
      const text = this.content || ''
      const s = Math.min(ta.selectionStart, ta.selectionEnd)
      const e = Math.max(ta.selectionStart, ta.selectionEnd)
      const lines = text.split('\n')
      const starts = [0]
      for (let i = 0; i < text.length; i++) if (text.charCodeAt(i) === 10) starts.push(i + 1)
      const lineAt = (pos) => {
        let lo = 0
        let hi = starts.length - 1
        while (lo < hi) {
          const mid = (lo + hi + 1) >> 1
          if (starts[mid] <= pos) lo = mid
          else hi = mid - 1
        }
        return lo
      }
      let a = lineAt(s)
      let b = lineAt(e)
      if (b > a && starts[b] >= e) b--
      const slice = lines.slice(a, b + 1)
      const allCommented = slice.length > 0 && slice.every((l) => /^\s*#/.test(l))
      const mapped = slice.map((l) => {
        if (allCommented) {
          const m = l.match(/^(\s*)#\s?/)
          return m ? m[1] + l.slice(m[0].length) : l
        }
        return l.trim() ? '# ' + l : l
      })
      lines.splice(a, mapped.length, ...mapped)
      const next = lines.join('\n')
      this.content = next
      this.$nextTick(() => {
        const t = this.$refs.editTa
        if (!t) return
        const ns = [0]
        for (let i = 0; i < next.length; i++) if (next.charCodeAt(i) === 10) ns.push(i + 1)
        const start = ns[a] != null ? ns[a] : next.length
        const end = a + mapped.length <= ns.length - 1 ? ns[a + mapped.length] - 1 : next.length
        t.focus()
        t.setSelectionRange(Math.min(start, next.length), Math.min(end, next.length))
      })
    },
    stateText(s) { return s === 'diff' ? '内容不一致' : s === 'partial' ? '只存在一份' : s === 'missing' ? '成员里都没有' : s === 'unknown' ? '无法判定' : '一致' },

    // ---- 命名空间 ----
    nsNameOf(n) {
      if (!n) return 'public'
      return n.namespace_show_name || n.namespace || 'public'
    },
    nsName(id) {
      if (!id) return 'public'
      const hit = this.namespaces.find((n) => n.namespace === id)
      return hit ? this.nsNameOf(hit) : id
    },
    nsTitle(n) {
      const name = this.nsNameOf(n)
      const id = n.namespace || 'public'
      const desc = n.namespace_desc ? ' · ' + n.namespace_desc : ''
      return name === id ? id + desc : name + '（' + id + '）' + desc
    },
    isCurrentNs(n) { return (n.namespace || '') === (this.ns || '') },
    selectNs(n) {
      const v = n.namespace || ''
      if (v === this.ns) return
      this.ns = v
      this.onScopeChange()
    },
    selectMerged(m) {
      const v = 'm:' + m.id
      if (v === this.ns) return
      this.ns = v
      this.onScopeChange()
    },
    async loadNamespaces() {
      this.loadingNs = true
      try {
        const r = await api.get('/nacos/' + this.conn.id + '/namespaces')
        if (r.code === 0) this.namespaces = r.data?.list || []
      } catch (e) { /* 拦截器已提示 */ } finally { this.loadingNs = false }
      // 连接配置的默认命名空间不在列表里时补一项，避免标签页少一个当前项
      if (this.ns && String(this.ns).indexOf('m:') !== 0 && !this.namespaces.some((n) => n.namespace === this.ns)) {
        this.namespaces = [{ namespace: this.ns, namespace_show_name: this.ns }, ...this.namespaces]
      }
    },
    async loadMerged() {
      try {
        const r = await api.get('/nacos/' + this.conn.id + '/merged-ns')
        if (r.code === 0) this.mergedList = r.data?.list || []
      } catch (e) { /* 拦截器已提示 */ }
      // 当前选中的合并空间被删掉了（比如另一个窗口删的）→ 退回默认命名空间
      if (String(this.ns).indexOf('m:') === 0 && !this.mergedList.some((m) => 'm:' + m.id === this.ns)) {
        this.ns = this.conn.namespace || ''
      }
    },

    // ---- 作用域：真实命名空间 / 合并命名空间，接口路径与参数在这里收口 ----
    scopePath() { return this.isMerged ? '/merged-ns/' + this.activeMerged.id : '' },
    scopeQuery() { return this.isMerged ? {} : { namespace_id: this.ns } },
    scopeBody(extra) { return this.isMerged ? extra : { namespace_id: this.ns, ...extra } },
    onScopeChange() {
      this.detail = null; this.editing = false
      this.page = 1
      this.loadConfigs()
    },
    reloadAll() { this.loadNamespaces(); this.loadMerged().then(() => this.loadConfigs()) },
    search() { this.page = 1; this.loadConfigs() },
    async loadConfigs() {
      this.loadingList = true
      try {
        const r = await api.get('/nacos/' + this.conn.id + this.scopePath() + '/configs', {
          params: { ...this.scopeQuery(), data_id: this.kw, group: this.groupKw, page: this.page, page_size: this.pageSize }
        })
        if (r.code === 0) { this.configs = r.data?.list || []; this.total = r.data?.total || 0 }
      } catch (e) { /* 拦截器已提示 */ } finally { this.loadingList = false }
    },
    isActive(it) { return !!this.detail && this.detail.data_id === it.data_id && this.detail.group === it.group },
    async pick(it) {
      this.loadingDetail = true
      this.editing = false
      this.showRaw = false
      this.findKw = ''
      this.findInput = ''
      this.findTotal = 0
      try {
        const r = await api.get('/nacos/' + this.conn.id + this.scopePath() + '/config', {
          // 合并空间读详情要逐个成员回源，成员多 / Nacos 慢时 15s 默认超时不够
          params: { ...this.scopeQuery(), data_id: it.data_id, group: it.group },
          timeout: this.isMerged ? 60000 : 15000
        })
        if (r.code === 0) {
          this.detail = r.data
          this.content = r.data?.content || ''
          this.$nextTick(() => { this.buildViewGuides(); this.updateMiniView() })
        }
      } catch (e) { /* 拦截器已提示 */ } finally { this.loadingDetail = false }
    },
    startEdit() {
      this.content = this.detail?.content || ''
      this.editing = true
      this.editScrollX = 0
      this.editScrollY = 0
      this.$nextTick(() => {
        const ta = this.$refs.editTa
        if (ta) {
          ta.focus()
          ta.setSelectionRange(0, 0)
          ta.scrollTop = 0
          // 横向也要归零：textarea 赋值后浏览器会把光标挪到末尾、顺带右滚一截，
          // 不重置的话一进编辑态行首就是被裁掉的（高亮层随 scrollLeft 一起偏移）
          ta.scrollLeft = 0
          this.editScrollX = 0
          this.editScrollY = 0
        }
        this.buildGuides()
        this.updateMini()
      })
    },
    cancelEdit() { this.content = this.detail?.content || ''; this.editing = false },

    // ---- 成员对比：左右两栏直比，选定一份直接应用并发布到全部成员 ----
    openCompare(leftNs) {
      this.cmpCtx = this.detail
      this.showCompare(leftNs)
    },
    // 引入弹窗里的候选：不在合并空间里也能先看清差在哪，再决定应用哪一份
    async compareCandidate(c) {
      if (!this.activeMerged) return
      this.cmpCtx = null
      try {
        const r = await api.get('/nacos/' + this.conn.id + '/merged-ns/' + this.activeMerged.id + '/config', {
          params: { data_id: c.data_id, group: c.group },
          timeout: 60000
        })
        if (r.code !== 0) { ElMessage.error(r.message); return }
        this.cmpCtx = r.data
        this.showCompare()
      } catch (e) { /* 拦截器已提示 */ }
    },
    showCompare(leftNs) {
      const sides = this.cmpSides
      if (sides.length < 2) { ElMessage.warning('至少要有两个成员命名空间才能对比'); return }
      const base = sides.find((s) => s.namespace === leftNs) || sides[0]
      // 默认右侧挑第一个和左侧真的不一样的成员，少让用户自己找
      const other = sides.find((s) => s.namespace !== base.namespace && s.md5 !== base.md5)
        || sides.find((s) => s.namespace !== base.namespace)
        || sides[1]
      this.cmpLeftNs = base.namespace
      this.cmpRightNs = other.namespace
      this.cmpDlg = true
      this.buildCompare()
    },
    cmpSide(ns) { return this.cmpSides.find((s) => s.namespace === ns) || null },
    cmpOptionLabel(s) { return this.nsName(s.namespace) + (s.exists ? '' : '（缺失）') },
    cmpSideName(ns) {
      const s = this.cmpSide(ns)
      return s ? this.cmpOptionLabel(s) : this.nsName(ns)
    },
    cmpSideMd5(ns) {
      const s = this.cmpSide(ns)
      if (!s) return ''
      return s.exists ? ('md5 ' + (s.md5 || '-').slice(0, 12)) : '不存在'
    },
    cmpCanUse(ns) {
      const s = this.cmpSide(ns)
      return !!(s && s.exists)
    },
    buildCompare() {
      const l = this.cmpSide(this.cmpLeftNs)
      const r = this.cmpSide(this.cmpRightNs)
      const d = ConfigDiff.compute((l && l.content) || '', (r && r.content) || '')
      this.cmpRows = d.rows
      this.cmpStats = d.stats
    },
    // 左右栏行数一一对应，滚动直接对齐
    syncCmpScroll(from) {
      if (this._cmpScrollLock) return
      const l = this.$refs.cmpLeftBox
      const r = this.$refs.cmpRightBox
      if (!l || !r) return
      const src = from === 'left' ? l : r
      const dst = from === 'left' ? r : l
      if (Math.abs(dst.scrollTop - src.scrollTop) < 1) return
      this._cmpScrollLock = true
      dst.scrollTop = src.scrollTop
      requestAnimationFrame(() => { this._cmpScrollLock = false })
    },
    // 应用某一侧：确认后把这一份的正文写到全部成员，随后重新回源读一遍做复核
    async publishCmpSide(ns) {
      const side = this.cmpSide(ns)
      if (!side || !side.exists || !this.cmpCtx) return
      const members = this.activeMerged ? this.activeMerged.namespaces.slice() : [this.cmpLeftNs, this.cmpRightNs]
      try {
        await ElementPlus.ElMessageBox.confirm(
          '将把「' + this.nsName(ns) + '」这一份的内容发布到 ' + members.length + ' 个成员，覆盖各自当前的配置。',
          '应用这一份并发布',
          { confirmButtonText: '发布更新', cancelButtonText: '取消', type: 'warning' }
        )
      } catch (e) { return }
      this.saving = true
      const failed = []
      let done = 0
      try {
        for (const m of members) {
          try {
            const r = await api.post('/nacos/' + this.conn.id + '/config', {
              namespace_id: m, data_id: this.cmpCtx.data_id, group: this.cmpCtx.group,
              content: side.content || '', type: side.type || this.cmpCtx.type || 'text',
              app_name: this.cmpCtx.app_name || ''
            }, { timeout: 30000 })
            if (r.code === 0) done++
            else failed.push(this.nsName(m) + '：' + r.message)
          } catch (e) { failed.push(this.nsName(m) + '：请求失败') }
        }

        // 发布完必须回源复核：以 Nacos 重新读回来的正文为准，而不是相信刚才那次 POST
        let fresh = null
        if (this.activeMerged) {
          try {
            const v = await api.get('/nacos/' + this.conn.id + '/merged-ns/' + this.activeMerged.id + '/config', {
              params: { data_id: this.cmpCtx.data_id, group: this.cmpCtx.group },
              timeout: 60000
            })
            if (v.code === 0) fresh = v.data
          } catch (e) { /* 下面按"复核失败"提示 */ }
        }
        let pending = []
        if (fresh) {
          this.cmpCtx = fresh
          const base = (fresh.sides || []).find((s) => s.namespace === ns)
          const baseContent = base ? (base.content || '') : ''
          pending = (fresh.sides || []).filter((s) => !s.exists || (s.content || '') !== baseContent)
        }
        // 应用完就收起弹窗，复核结果通过提示告知
        this.cmpDlg = false

        if (failed.length) {
          ElementPlus.ElMessage.warning('发布失败 ' + failed.length + ' 个：' + failed.slice(0, 3).join('；')
            + (fresh ? '；复核后仍有 ' + pending.length + ' 个未对齐' : '；复核未完成'))
        } else if (!fresh) {
          ElementPlus.ElMessage.warning('已发布 ' + done + ' 个成员，但复核读取失败，请刷新后手动确认')
        } else if (pending.length) {
          ElementPlus.ElMessage.warning('已发布 ' + done + ' 个成员，复核仍有 ' + pending.length + ' 个未对齐：'
            + pending.slice(0, 3).map((s) => this.nsName(s.namespace)).join('、'))
        } else {
          ElMessage.success('已发布并复核：' + done + ' 个成员内容一致')
        }

        await this.loadMerged()
        await this.loadConfigs()
        if (this.detail) this.pick(this.detail)
      } finally { this.saving = false }
    },

    // ---- 成员对比（不一致清单）：直接复用合并空间已有的 candidates / config 接口，不新增后端 ----
    openMergeCompare() {
      if (!this.activeMerged) return
      if (this.mcMembers.length < 2) { ElMessage.warning('至少要有两个成员命名空间才能对比'); return }
      this.mcLeftNs = this.mcMembers[0]
      this.mcRightNs = this.mcMembers[1]
      this.mcItems = []
      this.mcSummary = { total: 0, same: 0, diff: 0, left_only: 0, right_only: 0, unknown: 0 }
      this.mcDlg = true
      this.loadMergeCompare()
    },
    async loadMergeCompare() {
      if (!this.activeMerged || this.mcLeftNs === this.mcRightNs) return false
      this.mcLoading = true
      try {
        const r = await api.get('/nacos/' + this.conn.id + '/merged-ns/' + this.activeMerged.id + '/candidates', { timeout: 60000 })
        if (r.code !== 0) { ElMessage.error(r.message); return false }
        const all = r.data?.list || []
        // candidates 的 state 是按"全部成员"算的；这里按当前选中的两份重新判一次，
        // 否则三成员空间里只有第三份不同时，这两份明明一样也会被列出来
        const rows = all.map((it) => {
          const l = this.mcExists(it, this.mcLeftNs)
          const rr = this.mcExists(it, this.mcRightNs)
          return { ...it, _state: this.mcStateOf(it), pick: l === rr ? '' : (l ? 'left' : 'right') }
        })
        const sum = { total: rows.length, same: 0, diff: 0, left_only: 0, right_only: 0, unknown: 0 }
        rows.forEach((it) => { if (sum[it._state] != null) sum[it._state]++ })
        this.mcSummary = sum
        // 只留不一致项；只有一侧存在时默认选它（唯一的可行标准），两侧都在则必须人来选
        this.mcItems = rows.filter((it) => it._state !== 'same')
        return true
      } catch (e) { return false } finally { this.mcLoading = false }
    },
    mcSource(it, ns) { return (it.sources || []).find((s) => s.namespace === ns) || null },
    mcExists(it, ns) {
      const s = this.mcSource(it, ns)
      return !!(s && s.exists)
    },
    // 只按当前左右这两份判定：empty md5 是"读不到"，不能当一致
    mcStateOf(it) {
      const l = this.mcSource(it, this.mcLeftNs)
      const r = this.mcSource(it, this.mcRightNs)
      if (!l || !l.exists) return (r && r.exists) ? 'right_only' : 'missing'
      if (!r || !r.exists) return 'left_only'
      if (!l.md5 || !r.md5) return 'unknown'
      return l.md5 === r.md5 ? 'same' : 'diff'
    },
    mcMd5(it, ns) {
      const s = this.mcSource(it, ns)
      if (!s || !s.exists) return '缺失'
      return (s.md5 || '-').slice(0, 12)
    },
    mcStateText(s) {
      return s === 'diff' ? '内容不一致'
        : s === 'left_only' ? '仅左侧有'
          : s === 'right_only' ? '仅右侧有'
            : s === 'unknown' ? '无法判定'
              : s === 'missing' ? '两侧都没有' : '一致'
    },
    pickMcAll(side) {
      const ns = side === 'left' ? this.mcLeftNs : this.mcRightNs
      this.mcItems.forEach((it) => { if (this.mcExists(it, ns)) it.pick = side })
    },
    async openMcDiff(it) {
      this.mcDiffTitle = '对比 · ' + it.data_id + '（' + it.group + '）'
      this.mcDiffRows = []
      this.mcDiffScope = ''
      this.mcDiffDlg = true
      try {
        const r = await api.get('/nacos/' + this.conn.id + '/merged-ns/' + this.activeMerged.id + '/config', {
          params: { data_id: it.data_id, group: it.group },
          timeout: 60000
        })
        if (r.code !== 0) { ElMessage.error(r.message); return }
        const sides = r.data?.sides || []
        const l = sides.find((s) => s.namespace === this.mcLeftNs) || {}
        const rr = sides.find((s) => s.namespace === this.mcRightNs) || {}
        const d = ConfigDiff.compute(l.content || '', rr.content || '')
        this.mcDiffRows = d.rows
        this.mcDiffScope = '+' + d.stats.added + ' -' + d.stats.removed + ' ~' + d.stats.modified
      } catch (e) { /* 拦截器已提示 */ }
    },
    // 发布的是"标准那一份的正文"：逐条重新读一次源侧，避免拿界面上过期的内容覆盖
    async publishMc() {
      const picked = this.mcPicked
      if (!picked.length) return
      const leftNs = this.mcLeftNs
      const rightNs = this.mcRightNs
      const toRight = picked.filter((it) => it.pick === 'left').length
      const toLeft = picked.length - toRight
      const parts = []
      if (toRight) parts.push('以「' + this.nsName(leftNs) + '」为准写入「' + this.nsName(rightNs) + '」' + toRight + ' 条')
      if (toLeft) parts.push('以「' + this.nsName(rightNs) + '」为准写入「' + this.nsName(leftNs) + '」' + toLeft + ' 条')
      try {
        await ElementPlus.ElMessageBox.confirm(
          '将' + parts.join('；') + '。目标侧同名配置会被覆盖，请确认标准选对了。',
          '确认发布', { type: 'warning', confirmButtonText: '确认发布', cancelButtonText: '返回检查' }
        )
      } catch (e) { return }

      this.mcPublishing = true
      const mid = this.activeMerged.id
      const failed = []
      let done = 0
      try {
        for (const it of picked) {
          const srcNS = it.pick === 'left' ? leftNs : rightNs
          const dstNS = it.pick === 'left' ? rightNs : leftNs
          let side = null
          try {
            const d = await api.get('/nacos/' + this.conn.id + '/merged-ns/' + mid + '/config', {
              params: { data_id: it.data_id, group: it.group },
              timeout: 60000
            })
            if (d.code === 0) side = (d.data?.sides || []).find((s) => s.namespace === srcNS) || null
          } catch (e) { /* 下面统一记失败 */ }
          if (!side || !side.exists) { failed.push(it.data_id + '（标准侧读取失败）'); continue }
          try {
            const p = await api.post('/nacos/' + this.conn.id + '/config', {
              namespace_id: dstNS, data_id: it.data_id, group: it.group,
              content: side.content || '', type: side.type || it.type || 'text', app_name: it.app_name || ''
            }, { timeout: 30000 })
            if (p.code === 0) done++
            else failed.push(it.data_id + '（' + p.message + '）')
          } catch (e) { failed.push(it.data_id + '（请求失败）') }
        }
        // 发布后重新拉一遍清单，用 Nacos 回源的 md5 复核是否真的改过来了
        const reloaded = await this.loadMergeCompare()
        await this.loadConfigs()
        if (this.detail) this.pick(this.detail)
        const remain = reloaded ? this.mcItems.length : -1
        if (failed.length) {
          ElementPlus.ElMessage.warning('已发布 ' + done + ' 条，失败 ' + failed.length + ' 条：' + failed.slice(0, 3).join('；')
            + (remain >= 0 ? '；复核后仍有 ' + remain + ' 条不一致' : '；复核未完成'))
        } else if (remain < 0) {
          ElementPlus.ElMessage.warning('已发布 ' + done + ' 条，但复核读取失败，请点「重新对比」确认')
        } else if (remain > 0) {
          ElementPlus.ElMessage.warning('已发布 ' + done + ' 条，复核后仍有 ' + remain + ' 条不一致')
        } else {
          ElMessage.success('已发布并复核：' + done + ' 条，当前两份已全部一致')
        }
      } finally { this.mcPublishing = false }
    },

    // ---- 发布 / 删除 / 新建 ----
    async publish() {
      if (!this.detail) return
      const oldText = this.detail.content || ''
      const unchanged = this.content === oldText
      // 一致又没改动：发出去等于空转；不一致时（合并空间漂移）允许用当前内容对齐
      if (unchanged && (!this.isMerged || this.detail.state === 'same')) {
        ElMessage.warning('内容没有变化，无需发布')
        return
      }
      const d = ConfigDiff.compute(oldText, this.content)
      this.diffRows = d.rows
      this.diffStats = d.stats
      this.diffDlg = true
    },
    async doPublish() {
      if (!this.detail) return
      this.saving = true
      try {
        const r = await api.post('/nacos/' + this.conn.id + this.scopePath() + '/config', this.scopeBody({
          data_id: this.detail.data_id, group: this.detail.group,
          // 原配置没写 type 时按识别出的格式补上，发布后 Nacos 侧也能正确标注
          content: this.content, type: this.detail.type || this.fmtKind, app_name: this.detail.app_name || ''
        }), { timeout: 60000 })
        if (r.code === 0) {
          ElMessage.success(this.isMerged ? ('已发布到 ' + this.mergeMemberCount + ' 个命名空间') : '已发布')
          this.diffDlg = false
          this.editing = false
          if (this.isMerged) await this.loadMerged()
          await this.pick(this.detail)
          this.loadConfigs()
        }
      } catch (e) { /* 拦截器已提示 */ } finally { this.saving = false }
    },
    openNew() {
      this.newForm = { data_id: '', group: 'DEFAULT_GROUP', type: 'text', content: '' }
      this.newDialog = true
    },
    async createConfig() {
      // 合并空间里没有"新建"这件事：只允许编辑已收录的配置（成员各写一份，等于凭空造配置）
      if (this.isMerged) { ElMessage.warning('合并空间只支持编辑已引入的配置'); return }
      if (!this.newForm.data_id.trim()) { ElMessage.warning('请填写 Data ID'); return }
      if (!this.newForm.group.trim()) { ElMessage.warning('请填写 Group'); return }
      this.saving = true
      try {
        const r = await api.post('/nacos/' + this.conn.id + this.scopePath() + '/config', this.scopeBody({
          data_id: this.newForm.data_id.trim(), group: this.newForm.group.trim(),
          content: this.newForm.content, type: this.newForm.type
        }))
        if (r.code === 0) {
          ElMessage.success('已发布')
          this.newDialog = false
          this.page = 1
          if (this.isMerged) await this.loadMerged()
          await this.loadConfigs()
          const it = this.configs.find((x) => x.data_id === this.newForm.data_id.trim() && x.group === this.newForm.group.trim())
          if (it) this.pick(it)
        }
      } catch (e) { /* 拦截器已提示 */ } finally { this.saving = false }
    },

    // ---- 合并命名空间 ----
    openCreate() {
      this.createForm = {
        name: '',
        namespaces: [] // 只有两个命名空间时默认全选，省一步
      }
      if (this.namespaces.length === 2) this.createForm.namespaces = this.namespaces.map((n) => n.namespace || '')
      this.createDlg = true
    },
    togglePick(arr, id) {
      const i = arr.indexOf(id)
      if (i >= 0) arr.splice(i, 1)
      else arr.push(id)
    },
    async createMerged(withImport) {
      if (this.createForm.namespaces.length < 2) { ElMessage.warning('至少选择两个命名空间'); return }
      const name = this.createForm.name.trim() || ('合并 · ' + this.createForm.namespaces.map((x) => this.nsName(x)).join(' + '))
      this.saving = true
      try {
        const r = await api.post('/nacos/' + this.conn.id + '/merged-ns', {
          name: name, namespaces: this.createForm.namespaces.slice()
        })
        if (r.code !== 0) return
        this.createDlg = false
        await this.loadMerged()
        const created = r.data
        if (created && created.id) {
          this.ns = 'm:' + created.id
          this.onScopeChange()
          if (withImport) this.openImport()
        }
        ElMessage.success('已创建合并命名空间')
      } catch (e) { /* 拦截器已提示 */ } finally { this.saving = false }
    },
    async openImport() {
      if (!this.activeMerged) return
      this.importKw = ''
      this.importPicked = []
      this.importDlg = true
      await this.loadCandidates()
    },
    async loadCandidates() {
      if (!this.activeMerged) return
      this.importing = true
      try {
        const r = await api.get('/nacos/' + this.conn.id + '/merged-ns/' + this.activeMerged.id + '/candidates', {
          params: { data_id: this.importKw, group: '' },
          timeout: 60000
        })
        if (r.code === 0) this.candidates = r.data?.list || []
      } catch (e) { /* 拦截器已提示 */ } finally { this.importing = false }
    },
    toggleImport(c) {
      if (!c.selectable || c.imported) return
      const key = c.group + '@' + c.data_id
      const i = this.importPicked.indexOf(key)
      if (i >= 0) this.importPicked.splice(i, 1)
      else this.importPicked.push(key)
    },
    pickAllImportable() {
      this.importPicked = this.importable.map((c) => c.group + '@' + c.data_id)
    },
    async doImport() {
      if (!this.activeMerged || !this.importPicked.length) return
      const items = this.importPicked.map((k) => {
        const [group, dataID] = [k.slice(0, k.indexOf('@')), k.slice(k.indexOf('@') + 1)]
        return { data_id: dataID, group: group }
      })
      this.saving = true
      try {
        const r = await api.post('/nacos/' + this.conn.id + '/merged-ns/' + this.activeMerged.id + '/items', { items: items })
        if (r.code === 0) {
          ElMessage.success('已引入 ' + (r.data?.added || items.length) + ' 条配置')
          this.importDlg = false
          await this.loadMerged()
          this.page = 1
          await this.loadConfigs()
        }
      } catch (e) { /* 拦截器已提示 */ } finally { this.saving = false }
    },
    openCompose() {
      if (!this.activeMerged) return
      this.composeItems = this.activeMerged.items.map((it) => ({ ...it }))
      this.composeDlg = true
    },
    moveItem(i, delta) {
      const j = i + delta
      if (j < 0 || j >= this.composeItems.length) return
      const arr = this.composeItems
      const tmp = arr[i]; arr[i] = arr[j]; arr[j] = tmp
    },
    async saveCompose() {
      if (!this.activeMerged) return
      this.saving = true
      try {
        const r = await api.put('/nacos/' + this.conn.id + '/merged-ns/' + this.activeMerged.id, {
          name: this.activeMerged.name,
          namespaces: this.activeMerged.namespaces,
          remark: this.activeMerged.remark || '',
          items: this.composeItems
        })
        if (r.code === 0) {
          ElMessage.success('已保存编排')
          this.composeDlg = false
          await this.loadMerged()
          this.page = 1
          await this.loadConfigs()
        }
      } catch (e) { /* 拦截器已提示 */ } finally { this.saving = false }
    },
    async removeMerged() {
      if (!this.activeMerged) return
      const mid = this.activeMerged.id
      try {
        await this.$confirm(
          '只解散工具里的这个虚拟命名空间，Nacos 中的配置一份都不会动。确认解散？',
          '解散合并空间', { type: 'warning', confirmButtonText: '删除', cancelButtonText: '取消' }
        )
      } catch (e) { return }
      try {
        const r = await api.delete('/nacos/' + this.conn.id + '/merged-ns/' + mid)
        if (r.code === 0) {
          ElMessage.success('已解散合并空间')
          this.composeDlg = false
          this.detail = null
          this.ns = this.conn.namespace || ''
          await this.loadMerged()
          this.onScopeChange()
        }
      } catch (e) { /* 拦截器已提示 */ }
    }
  }
}
