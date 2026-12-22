// 凭据管理：SSH 私钥 / 密码的加密托管。
//
// 两个使用上的约定：
//   - 用户名留空时由后端补 root（SSH 密码认证必须有用户名，root 是最常见的默认值）；
//   - 私钥既可以直接粘贴，也可以在桌面端点「上传私钥文件」——文件内容读回后填进同一个
//     文本域，最终仍走「加密后存库」这一条路，不额外落盘。
window.CredentialsPage = {
  props: ['page', 'versionData', 'pageActive'],
  template: `
<div>
  <div class="page-card">
    <div class="card-header">
      <span class="title">凭据列表</span>
      <div class="header-extra"><el-button type="primary" @click="openForm(null)">新增凭据</el-button></div>
    </div>
    <el-table :data="list" style="width:100%" v-loading="loading">
      <el-table-column label="名称" prop="name" min-width="140" />
      <el-table-column label="类型" width="100">
        <template #default="{row}"><span class="action-badge" :class="row.type==='private_key'?'auth':'credential'">{{row.type==='private_key'?'私钥':'密码'}}</span></template>
      </el-table-column>
      <el-table-column label="用户名" width="120">
        <template #default="{row}"><span class="mono">{{row.username||'-'}}</span></template>
      </el-table-column>
      <el-table-column label="指纹" width="200">
        <template #default="{row}">
          <span class="mono" :data-infra-value="row.fingerprint" style="font-size:12px">{{ fpText(row.fingerprint) }}</span>
        </template>
      </el-table-column>
      <el-table-column label="备注" prop="remark" min-width="120" class-name="infra-overflow" />
      <el-table-column label="更新时间" width="160">
        <template #default="{row}"><span class="mono" style="font-size:12.5px;color:#6B7280">{{row.updated_at||'-'}}</span></template>
      </el-table-column>
      <el-table-column label="" width="214" fixed="right">
        <template #default="{row}"><div class="ops-cell"><el-button size="small" text @click="copyCred(row)">复制</el-button><el-button size="small" text @click="revealCred(row)">查看</el-button><el-button size="small" text @click="openForm(row)">编辑</el-button><el-button size="small" text type="danger" @click="delCred(row)">删除</el-button></div></template>
      </el-table-column>
    </el-table>
    <div style="display:flex;justify-content:flex-end;margin-top:16px"><el-pagination v-model:current-page="pg" :page-size="20" :total="total" layout="total, prev, pager, next" @current-change="load" /></div>
  </div>
  <div class="tip-bar">私钥与密码以 AES-256-GCM 加密存放在本机；「查看」显示明文、「复制」直接取用，编辑时自动回填当前内容，每次取用都会记入审计</div>

  <el-dialog v-model="dialog" :title="form.id?'编辑凭据':'新增凭据'" width="580px" top="8vh" class="cred-dialog">
    <el-form :model="form" label-position="top">
      <el-form-item label="名称" required>
        <el-input v-model="form.name" placeholder="如：生产环境运维账号" />
      </el-form-item>
      <el-form-item label="类型">
        <el-radio-group v-model="form.type" @change="onTypeChange">
          <el-radio value="private_key" border>私钥</el-radio>
          <el-radio value="password" border>密码</el-radio>
        </el-radio-group>
      </el-form-item>
      <el-form-item label="用户名">
        <el-input v-model="form.username" placeholder="可选，留空默认 root" />
      </el-form-item>
      <el-form-item :label="form.type==='private_key'?'私钥':'密码'" required>
        <div v-if="form.type==='private_key'" class="cred-key-tools">
          <el-button size="small" @click="pickKeyFile">上传私钥文件</el-button>
          <el-button size="small" type="primary" plain :loading="generating" @click="generateKey">自动生成 RSA 密钥</el-button>
          <span v-if="keyFileName" class="mono cred-key-file">{{ keyFileName }}</span>
          <span v-else class="cred-key-hint">支持 OpenSSH / RSA / ECDSA / Ed25519，免密私钥</span>
        </div>
        <el-input v-if="form.type==='private_key'" v-model="form.secret" type="textarea" :rows="5"
          class="cred-key-input" :placeholder="secretPlaceholder()" />
        <div v-if="form.type==='private_key' && generatedPublicKey" class="cred-pubkey">
          <div class="cred-pubkey-label">公钥（追加到目标主机 ~/.ssh/authorized_keys 后才能免密登录）</div>
          <el-input v-model="generatedPublicKey" readonly>
            <template #append><el-button @click="copyPublicKey">复制公钥</el-button></template>
          </el-input>
          <div class="cred-pubkey-foot"><span class="mono cred-key-file">指纹 {{ generatedFingerprint }}</span></div>
        </div>
        <el-input v-if="form.type!=='private_key'" v-model="form.secret" type="password" show-password
          :placeholder="secretPlaceholder()" />
      </el-form-item>
      <el-form-item label="备注"><el-input v-model="form.remark" type="textarea" :rows="2" /></el-form-item>
    </el-form>
    <template #footer>
      <el-button @click="dialog=false">取消</el-button>
      <el-button type="primary" :loading="saving" @click="save">保存</el-button>
    </template>
  </el-dialog>

  <el-dialog v-model="revealDialog" title="查看凭据明文" width="560px" top="10vh" class="cred-dialog" @closed="clearReveal">
    <div class="cred-reveal-head">
      <span class="action-badge" :class="reveal.type==='private_key'?'auth':'credential'">{{reveal.type==='private_key'?'私钥':'密码'}}</span>
      <span class="cred-reveal-name">{{ reveal.name }}</span>
      <span class="mono">用户 {{ reveal.username || '-' }}</span>
    </div>
    <el-input v-if="reveal.type==='private_key'" v-model="reveal.secret" type="textarea" :rows="10" readonly class="cred-reveal-secret" />
    <el-input v-else v-model="reveal.secret" readonly class="cred-reveal-secret" />
    <template #footer>
      <span class="cred-reveal-hint">明文仅在本机显示，本次查看已记入审计</span>
      <el-button @click="revealDialog=false">关闭</el-button>
      <el-button type="primary" @click="copyRevealSecret">复制</el-button>
    </template>
  </el-dialog>
</div>`,
  data() {
    return {
      list: [], loading: false, pg: 1, total: 0,
      dialog: false, form: {}, saving: false,
      keyFileName: '',      // 本次上传的私钥文件名（仅用于表单里给个「载入了哪个文件」的反馈）
      originalType: '',     // 编辑前的类型：切换类型又没填新内容时要拦下来
      generating: false,    // 正在生成 RSA 密钥
      generatedPublicKey: '', // 自动生成后的公钥：只用于提示用户装到主机，不提交给后端
      generatedFingerprint: '',
      revealDialog: false,  // 查看明文弹窗
      reveal: {}            // {id,name,type,username,secret}，只在本次弹窗生命周期内存在
    }
  },
  mounted() { this.load() },
  watch: { pageActive(active) { if (active) this.load() } },
  methods: {
    load() {
      return queryList(this, '/credentials', { page: this.pg, page_size: 20 }, (rows, total) => {
        this.list = rows
        this.total = total
      }, 'loading')
    },
    async openForm(row) {
      this.keyFileName = ''
      this.generatedPublicKey = ''
      this.generatedFingerprint = ''
      this.originalType = row ? row.type : ''
      this.form = row
        ? { ...row, secret: '' }
        : { name: '', type: 'private_key', username: '', secret: '', remark: '' }
      this.dialog = true
      if (!row) return
      // 明文回填：编辑时把当前内容取回来填进表单，省得对着「留空则不修改」盲改。
      // 取不到（主密钥换过 / 密文损坏）就留空并提示，不挡着改名称、备注等其它字段。
      try {
        const r = await api.get('/credentials/' + row.id + '/secret')
        if (r.code === 0 && this.form.id === row.id && !this.form.secret) {
          this.form.secret = r.data.secret || ''
        }
      } catch (e) {
        // 解密失败等错误由统一拦截器弹出（带服务端原因），这里只需保持留空，
        // 别再加一条 toast —— 两条提示只会互相盖住。
      }
    },
    onTypeChange() {
      // 换类型后旧内容对新类型没有意义（私钥当密码用最典型），一律清空重填
      this.form.secret = ''
      this.keyFileName = ''
      this.generatedPublicKey = ''
      this.generatedFingerprint = ''
    },
    secretPlaceholder() {
      // 编辑时明文已回填（见 openForm），这里说明留空的含义：不动原值
      if (this.form.id) return '已回填当前内容，可直接修改；留空则保持原值'
      return this.form.type === 'private_key' ? '粘贴私钥内容，或点上方「上传私钥文件 / 自动生成 RSA 密钥」' : '输入密码'
    },
    // 上传私钥：走桌面端原生对话框，Go 侧读回文本（限制 64KB、拒绝二进制）
    async pickKeyFile() {
      if (!window.wails || !window.wails.Call) {
        ElMessage.warning('上传私钥文件需要在桌面端使用')
        return
      }
      try {
        const picked = await window.wails.Call.ByName(
          'infra-ops/desktop.FileService.PickPrivateKeyFile', '选择 SSH 私钥文件')
        if (!picked || !picked.content) return
        this.form.secret = picked.content
        this.form.type = 'private_key'
        this.keyFileName = picked.file_name
        this.generatedPublicKey = ''
        this.generatedFingerprint = ''
      } catch (e) {
        ElMessage.error((e && e.message) || '读取私钥文件失败')
      }
    },
    // 自动生成：后端 RSA 4096 密钥对，私钥填进同一个文本域，公钥只做展示/复制
    async generateKey() {
      if (this.generating) return
      this.generating = true
      try {
        const r = await api.get('/credentials/generate-key')
        if (r.code !== 0) return
        this.form.type = 'private_key'
        this.form.secret = r.data.private_key
        this.generatedPublicKey = r.data.public_key
        this.generatedFingerprint = r.data.fingerprint
        this.keyFileName = ''
        // 公钥区在弹窗滚动区里，生成后滚到可见处，否则用户看不到「该装哪把钥匙」
        this.$nextTick(() => {
          const el = document.querySelector('.cred-pubkey')
          if (el && el.scrollIntoView) el.scrollIntoView({ block: 'nearest' })
        })
        ElMessage.success('已生成 RSA ' + r.data.bits + ' 密钥，请把公钥安装到目标主机')
      } catch (e) { /* 拦截器已提示 */ } finally { this.generating = false }
    },
    copyPublicKey() {
      if (!this.generatedPublicKey) return
      this.copyTextSafe(this.generatedPublicKey, '公钥已复制')
    },
    async save() {
      if (!String(this.form.name || '').trim()) { ElMessage.warning('请填写凭据名称'); return }
      const editing = !!this.form.id
      const secret = String(this.form.secret || '')
      if (!secret && !editing) {
        ElMessage.warning('请填写或上传' + (this.form.type === 'private_key' ? '私钥' : '密码'))
        return
      }
      // 编辑时换了类型却没给新内容：后端会拒，但等到请求回来才提示体验更差
      if (!secret && editing && this.form.type !== this.originalType) {
        ElMessage.warning('已切换凭据类型，请重新填写或上传对应的' +
          (this.form.type === 'private_key' ? '私钥' : '密码'))
        return
      }
      this.saving = true
      try {
        const payload = {
          name: this.form.name.trim(),
          type: this.form.type,
          username: String(this.form.username || '').trim(),
          remark: this.form.remark || ''
        }
        if (secret) payload.secret = secret
        const r = editing
          ? await api.put('/credentials/' + this.form.id, payload)
          : await api.post('/credentials', payload)
        if (r.code !== 0) { this.$message.error(r.message || '保存凭据失败'); return }
        this.dialog = false
        if (!editing) this.pg = 1
        await this.load()
      } catch (e) { /* 拦截器已提示 */ } finally { this.saving = false }
    },
    // 指纹两种格式并存：新版是 OpenSSH 的 SHA256:…，旧数据是整段文本的 hex
    fpText(fp) {
      if (!fp) return '-'
      if (fp.indexOf('SHA256:') === 0) return fp.length > 26 ? fp.slice(0, 26) + '…' : fp
      return fp.length > 16 ? fp.slice(0, 16) + '…' : fp
    },
    // 查看明文：单机桌面形态下密文与主密钥同处一份本地数据，卡着不给看只会把忘记密码的人堵死；
    // 解密与审计都在后端（GET /credentials/:id/secret），前端只负责展示与复制。
    async revealCred(row) {
      try {
        const r = await api.get('/credentials/' + row.id + '/secret')
        if (r.code !== 0) return
        this.reveal = r.data
        this.revealDialog = true
      } catch (e) { /* 拦截器已提示 */ }
    },
    // 关闭弹窗即抹掉内存里的明文，不在页面上留副本
    clearReveal() {
      this.reveal = {}
    },
    copyRevealSecret() {
      this.copyTextSafe(this.reveal.secret, this.copyLabel(this.reveal.type))
    },
    // 一键复制：直接取明文写剪贴板，不弹窗——高频场景就是「复制出去贴到别处」。
    // 走公共 clipboard.js（先同步 execCommand 再退 clipboard API），WebView 下才有确定结果。
    async copyCred(row) {
      try {
        const r = await api.get('/credentials/' + row.id + '/secret')
        if (r.code !== 0) return
        this.copyTextSafe(r.data.secret, this.copyLabel(r.data.type))
      } catch (e) { /* 拦截器已提示 */ }
    },
    copyLabel(type) {
      return type === 'private_key' ? '私钥已复制' : '密码已复制'
    },
    // 公共复制组件缺失时明确报错：桌面端打不开 F12，静默失败等于「点了没反应」
    copyTextSafe(text, okMsg) {
      if (!window.copyText) {
        ElMessage.error('复制组件未加载（clipboard.js），请重启应用')
        return
      }
      window.copyText(text, okMsg)
    },
    delCred(row) {
      this.$confirm('确认删除该凭据？被引用的凭据无法删除。', '提示', { type: 'warning' })
        .then(async () => {
          try {
            const r = await api.delete('/credentials/' + row.id)
            if (r.code !== 0) { this.$message.error(r.message || '删除凭据失败'); return }
            if (this.list.length === 1 && this.pg > 1) this.pg--
            await this.load()
          } catch (e) { /* 拦截器已提示 */ }
        })
        .catch(() => {})
    }
  }
}
