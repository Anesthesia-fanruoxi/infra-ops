// 平台 MySQL 连接选择器（唯一组件）。
//
// 部署中心（pages/deploy.js）与套件向导（stacks/common/tpl-wizard.js）共用这一个下拉，
// 避免同一段「连接候选 + 标签格式 + 回填逻辑」在两处各写一遍、各改一遍。
//
// 组件只产出**一件事**：连接 ID（db_conn）。地址 / 端口 / 管理员账号 / 密码一律由后端
// api/shared.ApplyMySQLConn 在渲染期按 ID 展开成 db_host / db_port / db_admin_user /
// db_admin_password，前端不再把连接摊平成 "host:port" 文本塞进参数 —— 那是重复的事实来源，
// 也是各脚本被迫自己切分地址的根源。
;(function () {
  // 由所选连接派生的字段：表单上只读展示，不参与手填校验
  const DERIVED = ['db_host', 'db_port', 'db_admin_user', 'db_admin_password']

  const MySQLConnSelect = {
    name: 'mysql-conn-select',
    props: {
      modelValue: { type: [Number, String], default: 0 },
      conns: { type: Array, default: () => [] },
      loading: { type: Boolean, default: false },
      // 已完成主机的变量锁定：编排二次编辑时整个下拉置灰
      disabled: { type: Boolean, default: false },
      placeholder: { type: String, default: '手动填写地址（或选择平台 MySQL 连接）' }
    },
    emits: ['update:modelValue', 'change'],
    computed: {
      picked() { return parseInt(this.modelValue, 10) || 0 }
    },
    methods: {
      // 候选的唯一展示口径：名称 · 地址:端口（账号）
      label(c) {
        return c.name + ' · ' + c.host + ':' + (c.port || 3306) + (c.username ? '（' + c.username + '）' : '')
      },
      onPick(val) {
        const id = parseInt(val, 10) || 0
        this.$emit('update:modelValue', id)
        this.$emit('change', id)
      }
    },
    template: `
      <el-select size="small" style="width:100%" :model-value="picked" @change="onPick"
                 :loading="loading" :disabled="disabled" :placeholder="placeholder" :teleported="false">
        <el-option label="手动填写地址" :value="0" />
        <el-option v-for="c in conns" :key="c.id" :value="c.id" :label="label(c)" />
      </el-select>`
  }

  // 派生字段清单：页面用它决定哪些变量在「已选连接」时改为只读、跳过必填
  MySQLConnSelect.derivedVars = DERIVED
  MySQLConnSelect.isDerived = name => DERIVED.indexOf(name) >= 0

  // 派生字段的只读展示值：全部直接取自连接本身，仅用于显示
  // （db_host 一栏按表单标签的习惯显示成 host:port，但落进参数的永远是拆分后的两个字段）
  MySQLConnSelect.hintOf = function (conn, name) {
    if (!conn) return ''
    if (name === 'db_host') return conn.host + ':' + (conn.port || 3306)
    if (name === 'db_port') return String(conn.port || 3306)
    if (name === 'db_admin_user') return conn.username || '（该连接未填账号）'
    if (name === 'db_admin_password') return '••••••（部署渲染时由平台解密注入）'
    return ''
  }

  window.MySQLConnSelect = MySQLConnSelect
})()
