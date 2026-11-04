// 部署执行设置：脚本执行 SQL 用的 MySQL 客户端镜像。
//
// 背景：安装 Apollo / Seata / XXL-JOB / Nacos 这类组件时，需要在目标机上建库、导表、建账号，
// 而目标机常常没有 mysql 客户端。平台的兜底是临时跑一个客户端容器执行 SQL
// （docker run --rm mysql:8.0 mysql ...），用完即弃，不是常驻服务。
// 这里把「用哪个镜像」提升为平台级配置：内网可以换成自己仓库里的镜像，避免每台机器出网拉取。
package settings

import (
	"strings"

	"github.com/gin-gonic/gin"

	"infra-ops/common/resp"
	"infra-ops/store/setting"
)

// defaultMySQLClientImage 默认客户端镜像，与模板变量默认值保持一致。
const defaultMySQLClientImage = "mysql:8.0"

// deployConfigView 部署执行配置。
type deployConfigView struct {
	MySQLClientImage string `json:"mysql_client_image"`
	DefaultImage     string `json:"default_mysql_client_image"`
}

// GetDeploy GET /api/settings/deploy
func (h *Handler) GetDeploy(c *gin.Context) {
	resp.OK(c, h.deployView())
}

func (h *Handler) deployView() deployConfigView {
	img := h.get(setting.SettingMySQLClientImage)
	if img == "" {
		img = defaultMySQLClientImage
	}
	return deployConfigView{MySQLClientImage: img, DefaultImage: defaultMySQLClientImage}
}

type deploySaveReq struct {
	MySQLClientImage string `json:"mysql_client_image"`
}

// PutDeploy PUT /api/settings/deploy
func (h *Handler) PutDeploy(c *gin.Context) {
	var req deploySaveReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, resp.CodeBadRequest, "参数错误")
		return
	}
	img := strings.TrimSpace(req.MySQLClientImage)
	if img == "" {
		img = defaultMySQLClientImage
	}
	// 镜像引用直接进 shell 命令，这里挡掉空白与引号，避免拼出意外参数
	if len(img) > 200 || strings.ContainsAny(img, " \t\r\n'\"`$;|&<>") {
		resp.Fail(c, resp.CodeBadRequest, "镜像地址非法：不能包含空白或 shell 特殊字符")
		return
	}
	if err := h.settings.Set(setting.SettingMySQLClientImage, img); err != nil {
		resp.ErrHTTP(c, 500, resp.CodeInternal, "保存失败: "+err.Error())
		return
	}
	resp.OK(c, h.deployView())
}
