// 部署模板的离线资产：声明解析、本地文件定位、目录渲染与分发。
//
// 与套件（api/stack/stack_asset*.go）共用同一份本地资产库 data/assets/<key>/<version>/<file>
// 与 stack_assets 台账，因此套件里上传过的文件在基础模板里可直接复用。
// 分发的语义是「优先走本地」：平台把已有文件经 SFTP 推到目标机，脚本发现文件已存在就不再下载；
// 本地缺失或分发失败只记日志，脚本仍保留现场下载兜底。
package deploy

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"infra-ops/model"
	"infra-ops/store/repo"
)

// TemplateAssetNeeds 解析模板声明的离线资产需求（空/非法 JSON 一律视为无需求）。
func TemplateAssetNeeds(tpl *model.DeployTemplate) []model.StackAssetNeed {
	if tpl == nil || len(tpl.Assets) == 0 {
		return nil
	}
	var needs []model.StackAssetNeed
	if err := json.Unmarshal(tpl.Assets, &needs); err != nil {
		return nil
	}
	out := needs[:0]
	for _, n := range needs {
		if strings.TrimSpace(n.Key) == "" || strings.TrimSpace(n.Version) == "" || strings.TrimSpace(n.FileName) == "" {
			continue // 缺字段的声明无法定位文件，跳过而不是让整台主机失败
		}
		out = append(out, n)
	}
	return out
}

// AssetFilePath 资产文件的本地路径（与 api/stack 的 assetFilePath 同源规则）。
func AssetFilePath(a *model.StackAsset) string {
	return filepath.Join("data", "assets", a.AssetKey, a.Version, a.FileName)
}

// RenderAssetDir 渲染目标目录里的 {{home_dir}}：取该主机合并参数，缺失回落 /data。
func RenderAssetDir(dir string, params map[string]string) string {
	if !strings.Contains(dir, "{{home_dir}}") {
		return dir
	}
	home := strings.TrimSpace(params["home_dir"])
	if home == "" {
		home = "/data"
	}
	return strings.ReplaceAll(dir, "{{home_dir}}", home)
}

// pushTemplateAssets 把模板声明的资产推到单台主机。
// 返回逐条日志（调用方写入任务日志），失败不返回错误：脚本有现场下载兜底。
func pushTemplateAssets(h *deployHandler, tpl *model.DeployTemplate, hostID int64, params map[string]string) []string {
	needs := TemplateAssetNeeds(tpl)
	if len(needs) == 0 {
		return nil
	}
	assetRepo := repo.NewAssetRepo()
	logs := make([]string, 0, len(needs))
	for _, need := range needs {
		a, err := assetRepo.GetByKeyVersion(need.Key, need.Version)
		if err != nil || a == nil {
			logs = append(logs, "离线资产未就绪，跳过上传（目标机将现场下载兜底）: "+need.Desc)
			continue
		}
		local := AssetFilePath(a)
		if _, err := os.Stat(local); err != nil {
			logs = append(logs, "离线资产文件缺失，跳过上传（目标机将现场下载兜底）: "+a.FileName)
			continue
		}
		remoteDir := RenderAssetDir(need.RemoteDir, params)
		if err := PushFileToHost(h.hostRepo, h.credRepo, h.cryptoS, h.sshC, hostID, local, remoteDir, a.FileName); err != nil {
			logs = append(logs, "离线资产上传失败（不阻塞，目标机将现场下载兜底）: "+err.Error())
			continue
		}
		logs = append(logs, fmt.Sprintf("离线资产已就位 %s/%s（优先使用本地文件，目标机不再下载）", remoteDir, a.FileName))
	}
	return logs
}
