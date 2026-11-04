// 自动化设置：后台定时任务总开关。
//
// 关掉后只是停掉「平台自己定时发起」的动作：主机探活、ES 数据视图同步、ES 字段缓存探测。
// 页面上手动触发的探活/刷新/立即同步不受影响——总得留一条手动的路。
package settings

import (
	"strconv"

	"github.com/gin-gonic/gin"

	"infra-ops/common/resp"
	"infra-ops/store/setting"
)

// automationView 自动化配置视图。
type automationView struct {
	AutoProbe     bool `json:"auto_probe"`
	ProbeInterval int  `json:"probe_interval"` // 探活周期（秒），仅用于前端展示
}

func (h *Handler) viewAutomation() automationView {
	sec, _ := strconv.Atoi(h.get(setting.SettingProbeInterval))
	if sec <= 0 {
		sec = 60
	}
	return automationView{AutoProbe: h.settings.AutoProbeEnabled(), ProbeInterval: sec}
}

// GetAutomation GET /api/settings/automation
func (h *Handler) GetAutomation(c *gin.Context) {
	resp.OK(c, h.viewAutomation())
}

type automationSaveReq struct {
	AutoProbe bool `json:"auto_probe"`
}

// PutAutomation PUT /api/settings/automation
func (h *Handler) PutAutomation(c *gin.Context) {
	var req automationSaveReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, resp.CodeBadRequest, "参数错误")
		return
	}
	v := "0"
	if req.AutoProbe {
		v = "1"
	}
	if err := h.settings.Set(setting.SettingAutoProbe, v); err != nil {
		resp.ErrHTTP(c, 500, resp.CodeInternal, "保存失败: "+err.Error())
		return
	}
	resp.OK(c, h.viewAutomation())
}
