// 设置 · 自动化：后台定时任务总开关。
//
// 一个开关覆盖三件定时事：主机探活（SSH 连通性 + 资源采集）、ES 数据视图同步（4h）、
// ES 字段缓存探测（24h）。关掉后平台不再自己发起，手动刷新仍可用。
window.SettingsAutomation = {
  template: `
<div class="page-card">
  <div class="card-header">
    <div class="tool-list-title">
      <span class="title">自动探活与定时同步</span>
      <span class="tool-list-sub">关闭后平台不再定时打主机与集群，手动操作不受影响</span>
    </div>
  </div>

  <el-form label-width="120px" style="max-width:820px">
    <el-form-item label="自动任务">
      <el-switch v-model="autoProbe" :loading="saving" @change="save"
        active-text="开启" inactive-text="关闭" />
      <div class="set-hint">
        开启时后台会按周期执行：<b>主机探活</b>（每 {{ probeSec }}s，SSH 采集状态与资源）、
        <b>ES 数据视图同步</b>（每 4h）、<b>ES 字段缓存探测</b>（每 24h）。
      </div>
      <div class="set-hint">
        关闭后：主机状态保持最后一次探测结果，不再自动刷新；ES 视图与字段清单不再自动同步。
        页面上的「刷新 / 立即探测 / 手动同步」仍然可用——只是不再由平台自己排队定时打。
      </div>
      <div class="set-hint">
        适用场景：生产集群不希望平台定时建 SSH 连接 / 打集群，或想把探活集中在特定时段手动执行。
      </div>
    </el-form-item>
  </el-form>
</div>`,
  data() {
    return { autoProbe: true, probeSec: 60, loading: false, saving: false }
  },
  created() { this.load() },
  methods: {
    async load() {
      this.loading = true
      try {
        const r = await api.get('/settings/automation')
        if (r.code === 0) {
          this.autoProbe = !!r.data.auto_probe
          if (r.data.probe_interval) this.probeSec = r.data.probe_interval
        }
      } catch (e) { /* 拦截器已提示 */ } finally { this.loading = false }
    },
    async save(val) {
      this.saving = true
      try {
        const r = await api.put('/settings/automation', { auto_probe: !!val })
        if (r.code === 0) {
          this.autoProbe = !!r.data.auto_probe
          ElMessage.success(this.autoProbe ? '已开启，下一轮周期开始生效' : '已关闭，下一轮周期不再执行')
        } else {
          this.autoProbe = !val // 保存失败回滚开关
        }
      } catch (e) {
        this.autoProbe = !val
      } finally { this.saving = false }
    }
  }
}
