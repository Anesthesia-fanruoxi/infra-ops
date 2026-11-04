// clipboard.js 一键复制（公共）。
//
// 顺序是刻意的：**先同步 execCommand，再退回 clipboard API**。
// 桌面 WebView 里 navigator.clipboard 经常既不 resolve 也不 reject（焦点不在文档上、
// 或权限策略静默拒绝），promise 永远挂着 —— 表现就是「点了复制什么都没发生」。
// 同步路径至少能拿到确定结果，失败也能立刻给出提示。
(function () {
  // pickMessage 取消息组件：项目里页面脚本用的是全局 ElMessage，但 UMD 也可能只挂在
  // window.ElementPlus 上 —— 两条路径都试，都拿不到就退回原生 alert（宁可丑，不能静默）。
  function pickMessage() {
    if (window.ElMessage) return window.ElMessage
    if (window.ElementPlus && window.ElementPlus.ElMessage) return window.ElementPlus.ElMessage
    return null
  }

  function toast(msg, type) {
    var M = pickMessage()
    if (M) {
      var fn = M[type] || M
      if (typeof fn === 'function') { fn(msg); return }
    }
    // 最后兜底：至少让用户看到结果，而不是「点了没反应」
    if (type === 'warning') window.alert(msg)
  }

  // syncCopy 用 textarea + execCommand 同步复制，返回是否成功。
  function syncCopy(text) {
    var ta = null
    try {
      ta = document.createElement('textarea')
      ta.value = text
      // 放在视口外而不是 opacity:0：部分 WebView 对不可见元素不执行 copy
      ta.style.position = 'fixed'
      ta.style.top = '0'
      ta.style.left = '-9999px'
      ta.setAttribute('readonly', '')
      document.body.appendChild(ta)
      ta.select()
      ta.setSelectionRange(0, text.length)
      return document.execCommand('copy')
    } catch (e) {
      return false
    } finally {
      if (ta && ta.parentNode) ta.parentNode.removeChild(ta)
    }
  }

  // copyText 复制一段文本。okMsg 可自定义成功提示（如「已复制建表语句」），默认「复制成功」。
  window.copyText = function (text, okMsg) {
    var s = text == null ? '' : String(text)
    if (!s) {
      toast('没有可复制的内容', 'warning')
      return
    }
    // 提示只说成功，不带字符数：复制场景下「复制了多少」没有意义，反而分散注意力
    var done = function () { toast(okMsg || '复制成功', 'success') }

    if (syncCopy(s)) { done(); return }

    // 桌面 WebView：同步复制失败基本就是窗口没焦点/被策略拦，clipboard API 同样不可靠。
    // 立刻告诉用户，不要让他等一个永远不来的 promise。
    if (window.__INFRA_DESKTOP__) {
      toast('复制失败：请先点一下页面让窗口获得焦点，再点复制', 'warning')
      return
    }

    if (typeof navigator !== 'undefined' && navigator.clipboard && navigator.clipboard.writeText) {
      // 加超时兜底：一部分 WebView 的 writeText 永远不 settle
      var settled = false
      var finish = function (ok) {
        if (settled) return
        settled = true
        if (ok) done()
        else toast('复制失败，请手动选择文本后 Ctrl+C', 'warning')
      }
      setTimeout(function () { finish(false) }, 600)
      navigator.clipboard.writeText(s).then(function () { finish(true) }).catch(function () { finish(false) })
      return
    }
    toast('当前环境不支持自动复制，请手动选择文本', 'warning')
  }
})()
