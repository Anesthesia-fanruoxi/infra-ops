// 设置 · 部署执行：脚本执行 SQL 用的 MySQL 客户端镜像。
//
// 安装 Apollo / Seata / XXL-JOB / Nacos 时需要建库、导表、建账号，目标机往往没有 mysql 客户端。
// 平台兜底是临时跑一个客户端容器执行 SQL（docker run --rm … mysql -e "…"），用完即删。
// 这里配置「用哪个镜像」：内网可指向自己仓库里的镜像，避免每台机器出网拉几百 MB。
window.SettingsDeploy = {
  template: `
<div class="page-card">
  <div class="card-header">
    <div class="tool-list-title">
      <span class="title">MySQL 客户端镜像</span>
      <span class="tool-list-sub">临时容器执行建库 / 导表 / 建账号，用完即删，不留常驻服务</span>
    </div>
    <div class="header-extra">
      <el-button text :loading="loading" @click="load"><el-icon style="margin-right:4px"><Refresh /></el-icon>刷新</el-button>
    </div>
  </div>

  <el-form label-width="120px" style="max-width:760px">
    <el-form-item label="客户端镜像">
      <el-input v-model="image" placeholder="mysql:8.0" style="width:380px" />
      <div class="set-hint">
        目标机没有 <code>mysql</code> 命令时，平台会执行
        <code>docker run --rm -e MYSQL_PWD=*** 该镜像 mysql -h… -e "…"</code>，
        只用来跑 SQL，不会常驻，也不会占用目标机端口。
      </div>
      <div class="set-hint">
        内网建议填已推到内部仓库的地址（如 <code>harbor.local/library/mysql:8.0</code>），否则每台机器都要去公网拉。
      </div>
      <div style="margin-top:8px">
        <el-button size="small" @click="image='mysql:8.0'">mysql:8.0</el-button>
        <el-button size="small" @click="image='mariadb:11'">mariadb:11</el-button>
      </div>
    </el-form-item>
    <el-form-item>
      <el-button type="primary" :loading="saving" @click="save">保存</el-button>
      <el-button @click="load">还原</el-button>
      <span class="set-hint" style="margin-left:12px">默认 {{ def }}</span>
    </el-form-item>
  </el-form>
</div>`,
  data() {
    return { image: '', def: 'mysql:8.0', loading: false, saving: false }
  },
  created() { this.load() },
  methods: {
    async load() {
      this.loading = true
      try {
        const r = await api.get('/settings/deploy')
        if (r.code === 0) {
          this.image = (r.data && r.data.mysql_client_image) || 'mysql:8.0'
          this.def = (r.data && r.data.default_mysql_client_image) || 'mysql:8.0'
        }
      } catch (e) { /* 拦截器已提示 */ } finally { this.loading = false }
    },
    async save() {
      const img = (this.image || '').trim()
      if (!img) { ElMessage.warning('请填写镜像地址'); return }
      this.saving = true
      try {
        const r = await api.put('/settings/deploy', { mysql_client_image: img })
        if (r.code === 0) {
          this.image = r.data.mysql_client_image
          ElMessage.success('已保存，下次部署任务生效')
        }
      } catch (e) { /* 拦截器已提示 */ } finally { this.saving = false }
    }
  }
}
