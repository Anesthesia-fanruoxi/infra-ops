// 列表请求按组件和接口隔离。只允许最后一次请求回填，避免较慢的旧查询覆盖保存后的结果。
const listRequests = new WeakMap()
window.queryList = async (vm, url, params, apply, loading) => {
  let requests = listRequests.get(vm)
  if (!requests) listRequests.set(vm, requests = new Map())
  const request = Symbol()
  requests.set(url, request)
  if (loading) vm[loading] = true
  try {
    const r = await api.get(url, { params }).catch(() => null) // 网络错误由拦截器提示
    if (!r || requests.get(url) !== request) return
    if (r.code !== 0) { ElMessage.error(r.message || '加载列表失败'); return }
    apply(r.data?.list || [], r.data?.total || 0)
  } finally {
    if (requests.get(url) === request) {
      requests.delete(url)
      if (loading) vm[loading] = false
    }
  }
}
