package shared

import (
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
)

// ParseID 从 gin 路径参数解析 ID；无法解析返回 0。
func ParseID(c *gin.Context) int64 {
	return ParseIDParam(c, "id")
}

// ParseIDParam 从 gin 路径参数按名解析 ID；无法解析返回 0。
func ParseIDParam(c *gin.Context, name string) int64 {
	id, _ := strconv.ParseInt(c.Param(name), 10, 64)
	return id
}

// ParsePage 解析分页参数，返回归一化后的 (page, pageSize)。
func ParsePage(c *gin.Context) (int, int) {
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("page_size", "20"))
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}
	return page, pageSize
}

// ParsePageOrAll 分页解析，额外支持「不分页」：all=1 或 page_size=0 时返回 pageSize=0。
//
// 主机台账这类「几十~几百台、前端一次全量渲染」的列表用它：ParsePage 把 page_size
// 钳到 100（超过就当 20），前端传 1000 也只会拿到 20 条，翻页/搜索看起来就像「搜不到」。
func ParsePageOrAll(c *gin.Context) (int, int) {
	if c.Query("all") == "1" || c.Query("page_size") == "0" {
		return 1, 0
	}
	return ParsePage(c)
}

// IsDuplicateErr 判断错误是否为唯一约束冲突（名称 / IP:端口 等）。
func IsDuplicateErr(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	return strings.Contains(s, "duplicate name") ||
		strings.Contains(s, "duplicate host") ||
		strings.Contains(s, "UNIQUE constraint failed")
}

// HostDuplicateMsg 根据 UNIQUE 冲突原文给出面向用户的提示。
func HostDuplicateMsg(err error) string {
	if err == nil {
		return "主机已存在"
	}
	s := err.Error()
	switch {
	case strings.Contains(s, "hosts.ip") || strings.Contains(s, "idx_hosts_ip_port"):
		return "该 IP:端口 已存在，请在列表中搜索该 IP，或换端口后再新增"
	case strings.Contains(s, "hosts.name"):
		return "主机名称与已有记录冲突（若刚迁移前库仍带 name 唯一约束，重启后再试）"
	default:
		return "主机已存在（IP:端口 重复，或名称冲突）"
	}
}
