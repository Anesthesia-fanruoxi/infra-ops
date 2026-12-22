window.HostTerminal = {
  props: ['host'],
  emits: ['close'],
  template: `
    <el-dialog v-model="visible" class="host-terminal" append-to-body destroy-on-close
      width="min(1120px, 92vw)" top="8vh" :fullscreen="expanded"
      :close-on-click-modal="false" :close-on-press-escape="false"
      @close="dispose" @closed="$emit('close')">
      <template #header>
        <div class="ssh-header">
          <strong>SSH · {{host.name}}</strong><span class="mono">{{host.ip}}:{{host.port}}</span>
          <span :class="{connected:online}" role="status">{{state}}</span>
          <el-button size="small" @click="expanded=!expanded">{{expanded?'还原':'全屏'}}</el-button>
          <el-button v-if="stream" size="small" @click="stop('已断开')">断开</el-button>
          <el-button v-else size="small" type="primary" @click="connect">重新连接</el-button>
        </div>
      </template>
      <div ref="screen" @vue:mounted="connect" class="ssh-screen"></div>
    </el-dialog>`,
  data() {
    return { visible:true, expanded:false, online:false, state:'连接中…', stream:null }
  },
  beforeUnmount() { this.dispose() },
  methods: {
    stop(message) {
      this.stream?.close()
      this.stream = null
      this.online = false
      this.state = message
      clearTimeout(this._timer)
      if (this._term) this._term.options.disableStdin = true
    },
    dispose() {
      this.stop('已断开')
      this._observer?.disconnect()
      this._term?.dispose()
      this._term = null
    },
    connect() {
      this.dispose()
      if (!window.__INFRA_SSE__) { this.state = '请在桌面应用中连接'; return }
      this.state = '连接中…'
      const term = this._term = Vue.markRaw(new window.Terminal({
        cursorBlink:true, disableStdin:true, fontSize:14, lineHeight:1.2,
        fontFamily:'Consolas, monospace', theme:{ background:'#101828', foreground:'#e2e8f0' }
      }))
      const fit = new window.FitAddon.FitAddon()
      term.loadAddon(fit)
      term.open(this.$refs.screen)
      fit.fit()
      const path = '/hosts/' + this.host.id + '/ssh'
      const size = () => ({ cols:term.cols, rows:term.rows })
      let session, pending = '', resize = false, busy = false
      const active = () => this.stream === stream
      // 合并连续按键，串行发送以保证输入顺序。断开后不重放未发送内容。
      const flush = async () => {
        if (!active() || busy || !session) return
        busy = true
        try {
          while (active() && (pending || resize)) {
            let body
            if (resize) {
              resize = false
              body = { session, size:size() }
            } else {
              let end = Math.min(4096, pending.length)
              if (end < pending.length && /[\uD800-\uDBFF]/.test(pending[end-1])) end--
              body = { session, data:pending.slice(0,end) }
              pending = pending.slice(end)
            }
            const r = await api.post(path + '/control', body, {silent:true})
            if (r.code !== 0) throw new Error(r.message)
          }
        } catch (err) {
          if (active()) this.stop(err.message || '终端通信失败')
        } finally { busy = false }
      }
      term.onData(data => {
        if (!this.online || !active()) return
        pending += data
        clearTimeout(this._timer)
        this._timer = setTimeout(flush, 12)
      })
      term.onResize(() => { resize = true; flush() })
      const stream = this.stream = Vue.markRaw(window.__INFRA_SSE__.post('/api' + path, size(), {
        onEvent:(type, raw) => {
          if (!active()) return
          const data = JSON.parse(raw)
          if (type === 'connected') {
            session = data.session
            this.state = '已连接'
            this.online = true
            term.options.disableStdin = false
            term.focus()
            flush()
          } else if (type === 'output') {
            term.write(Uint8Array.from(atob(data), ch => ch.charCodeAt(0)))
          } else if (type === 'error') this.stop(data.message)
        },
        onEnd:() => { if (active()) this.stop('会话已结束') },
        onError:e => { if (active()) this.stop(e.message || '连接失败') }
      }))
      this._observer = new ResizeObserver(() => { if (active()) fit.fit() })
      this._observer.observe(this.$refs.screen)
    }
  }
}
