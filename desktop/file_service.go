// 桌面模式（Wails v3）文件服务：原生文件对话框 + 本地直传/直落盘。
//
// 背景：大文件经 webview 内的 multipart/blob 流量会由资产服务器整段缓冲在内存
// （wailsapp/wails#2847 同类限制），桌面端统一改为：
//  1. Go 侧弹原生打开/保存对话框取得本地路径（webview 不搬运字节流）；
//  2. Go 侧流式读写（SFTP 上传下载、套件资产入库）。
//
// 前端经 Call.ByName('infra-ops/desktop.FileService.*') 调用；浏览器调试环境
// （window.__INFRA_DESKTOP__ 为假）仍走原 HTTP FormData 路径。
package desktop

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/wailsapp/wails/v3/pkg/application"

	"infra-ops/api/stack"
	"infra-ops/api/tool/sftp"
	"infra-ops/model"
)

// FileService 桌面端文件服务（Wails 绑定服务）。
type FileService struct {
	app    *application.App
	window application.Window
	sftpH  *sftp.Handler
}

// NewFileService 创建文件服务；sftpH 复用 SFTP 模块的连接层与凭据解密。
func NewFileService(app *application.App, window application.Window, sftpH *sftp.Handler) *FileService {
	return &FileService{app: app, window: window, sftpH: sftpH}
}

// SFTPTransferResult 单个文件的直传结果（上传时 Errors 为空表示成功）。
type SFTPTransferResult struct {
	Name  string `json:"name"`  // 本地文件名
	Path  string `json:"path"`  // 远程全路径（成功后）
	Size  int64  `json:"size"`  // 字节数
	Error string `json:"error"` // 单项失败原因（成功为空串）
}

// isDialogCancelled 判断原生对话框是否被用户取消（wails cfd 层返回 "cancelled by user"）。
// 取消不是错误：调用方按「无选择」静默处理。
func isDialogCancelled(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "cancel")
}

// PickFiles 弹出原生多选文件对话框，返回选中的本地绝对路径列表；取消返回空列表。
func (s *FileService) PickFiles(title string) ([]string, error) {
	if strings.TrimSpace(title) == "" {
		title = "选择文件"
	}
	files, err := s.app.Dialog.OpenFile().
		SetTitle(title).
		CanChooseFiles(true).
		CanChooseDirectories(false).
		AttachToWindow(s.window).
		PromptForMultipleSelection()
	if isDialogCancelled(err) {
		return []string{}, nil
	}
	if err != nil {
		return nil, err
	}
	if files == nil {
		files = []string{}
	}
	return files, nil
}

// UploadToSFTP 把本地文件逐个直传到远程目录（自动建目录），单项失败不中断其余文件。
// 校验失败（连接不存在等）以整体 error 返回；单文件错误写入结果项的 Error 字段。
func (s *FileService) UploadToSFTP(connID int64, localPaths []string, remoteDir string) ([]SFTPTransferResult, error) {
	if len(localPaths) == 0 {
		return nil, fmt.Errorf("未选择文件")
	}
	results := make([]SFTPTransferResult, 0, len(localPaths))
	for _, lp := range localPaths {
		r := SFTPTransferResult{Name: filepath.Base(lp)}
		path, size, err := s.sftpH.UploadLocalFile(connID, lp, remoteDir)
		if err != nil {
			r.Error = err.Error()
		} else {
			r.Path, r.Size = path, size
		}
		results = append(results, r)
	}
	return results, nil
}

// DownloadFromSFTP 下载远程文件：先预检远程路径（避免白选保存位置），
// 弹原生保存对话框后流式落盘。返回保存的本地路径；用户取消返回空串。
func (s *FileService) DownloadFromSFTP(connID int64, remotePath string) (string, error) {
	fi, err := s.sftpH.StatRemote(connID, remotePath)
	if err != nil {
		return "", err
	}
	if fi.IsDir() {
		return "", fmt.Errorf("目标为目录，无法下载")
	}
	saveDlg := s.app.Dialog.SaveFile()
	saveDlg.SetOptions(&application.SaveFileDialogOptions{
		Title:                "保存到本地",
		Filename:             filepath.Base(remotePath),
		CanCreateDirectories: true,
		Window:               s.window,
	})
	saved, err := saveDlg.PromptForSingleSelection()
	if isDialogCancelled(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if saved == "" {
		return "", nil
	}
	if _, err := s.sftpH.DownloadToLocalFile(connID, remotePath, saved); err != nil {
		return "", err
	}
	return saved, nil
}

// PickSQLFile 弹出原生打开对话框选择要导入的 SQL 文件；取消返回空串。
// 单文件即可——一次导入多份会把「出错时到底哪份坏了」变得难查。
func (s *FileService) PickSQLFile(title string) (string, error) {
	if strings.TrimSpace(title) == "" {
		title = "选择 SQL 文件"
	}
	path, err := s.app.Dialog.OpenFile().
		SetTitle(title).
		CanChooseFiles(true).
		CanChooseDirectories(false).
		AddFilter("SQL 文件", "*.sql").
		AddFilter("文本文件", "*.txt").
		AddFilter("所有文件", "*.*").
		AttachToWindow(s.window).
		PromptForSingleSelection()
	if isDialogCancelled(err) {
		return "", nil
	}
	return path, err
}

// PickImportFiles 弹出原生多选文件对话框选择要导入到 ES 的数据文件；取消返回空列表。
//
// 三类来源都走这一个入口（JSON / 纯文本 / 压缩包）：具体按哪种处理由后端嗅探内容决定，
// 这里只把过滤器放宽到这三类 —— 按扩展名硬猜反而可能挡住用户真正要选的文件。
// 过滤器里的分号是「同一组多个扩展名」的写法，不支持时用户还能选「所有文件」。
func (s *FileService) PickImportFiles(title string) ([]string, error) {
	if strings.TrimSpace(title) == "" {
		title = "选择要导入的数据文件（可多选）"
	}
	files, err := s.app.Dialog.OpenFile().
		SetTitle(title).
		CanChooseFiles(true).
		CanChooseDirectories(false).
		AddFilter("日志与数据文件", "*.json;*.jsonl;*.ndjson;*.log;*.txt").
		AddFilter("压缩包", "*.zip;*.tgz;*.tar.gz").
		AddFilter("所有文件", "*.*").
		AttachToWindow(s.window).
		PromptForMultipleSelection()
	if isDialogCancelled(err) {
		return []string{}, nil
	}
	if err != nil {
		return nil, err
	}
	if files == nil {
		files = []string{}
	}
	return files, nil
}

// PickBackupFile 弹出原生打开对话框选择备份文件（.iopsbak）；取消返回空串。
func (s *FileService) PickBackupFile(title string) (string, error) {
	if strings.TrimSpace(title) == "" {
		title = "选择备份文件"
	}
	path, err := s.app.Dialog.OpenFile().
		SetTitle(title).
		CanChooseFiles(true).
		CanChooseDirectories(false).
		AddFilter("infra-ops 备份", "*.iopsbak").
		AddFilter("所有文件", "*.*").
		AttachToWindow(s.window).
		PromptForSingleSelection()
	if isDialogCancelled(err) {
		return "", nil
	}
	return path, err
}

// SaveFile 通用保存对话框：返回目标绝对路径；用户取消返回空串。
//
// 导出走「Go 侧边算边写」而不是把文件吐回前端，所以必须先在这里拿到路径——
// 大文件经 webview 缓冲会吃掉整个窗口的内存（见文件头说明）。
func (s *FileService) SaveFile(title, defaultName, filterName, filterPattern string) (string, error) {
	return s.saveFile(title, defaultName, filterName, filterPattern, "")
}

// SaveDocFile 文档另存：默认目录为桌面。
//
// 文档速览的用户预期与通用导出不同：随手写的笔记/文本默认落在桌面，
// 省掉每次从「文档」目录再点回桌面的步骤。其余行为与 SaveFile 一致。
func (s *FileService) SaveDocFile(title, defaultName, filterName, filterPattern string) (string, error) {
	return s.saveFile(title, defaultName, filterName, filterPattern, desktopDir())
}

// saveFile 保存对话框的公共实现；dir 为空表示沿用系统默认目录。
func (s *FileService) saveFile(title, defaultName, filterName, filterPattern, dir string) (string, error) {
	if strings.TrimSpace(title) == "" {
		title = "保存文件"
	}
	filters := []application.FileFilter{}
	if strings.TrimSpace(filterPattern) != "" {
		name := filterName
		if strings.TrimSpace(name) == "" {
			name = "文件"
		}
		filters = append(filters, application.FileFilter{DisplayName: name, Pattern: filterPattern})
	}
	filters = append(filters, application.FileFilter{DisplayName: "所有文件", Pattern: "*.*"})

	dlg := s.app.Dialog.SaveFile()
	dlg.SetOptions(&application.SaveFileDialogOptions{
		Title:                title,
		Filename:             defaultName,
		Directory:            dir,
		CanCreateDirectories: true,
		Filters:              filters,
		Window:               s.window,
	})
	saved, err := dlg.PromptForSingleSelection()
	if isDialogCancelled(err) {
		return "", nil
	}
	return saved, err
}

// desktopDir 返回桌面目录。Windows 的「桌面」可能被 OneDrive 重定向，
// 因此按常见位置依次探测；都找不到时退回用户主目录，至少保证目录存在。
func desktopDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	candidates := []string{
		filepath.Join(home, "Desktop"),
		filepath.Join(home, "OneDrive", "Desktop"),
	}
	for _, p := range candidates {
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			return p
		}
	}
	return home
}

// SaveTextFile 保存小段文本（AI 安全报告 Markdown 等）：对话框取路径后直接落盘。
// 文本只有几十 KB，经 webview 传参没有内存压力，一步式即可；大文件导出仍走
// SaveFile 取路径 + Go 侧边算边写（见文件头说明）。
func (s *FileService) SaveTextFile(title, defaultName, filterName, filterPattern, content string) (string, error) {
	path, err := s.SaveFile(title, defaultName, filterName, filterPattern)
	if err != nil || path == "" {
		return path, err
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return "", fmt.Errorf("写入文件失败: %w", err)
	}
	return path, nil
}

// PickAssetFile 弹出原生文件对话框选择套件资产文件（按期望文件名扩展名过滤），
// 返回本地路径；取消返回空串。文件名与套件声明的匹配校验在 StoreAsset 中执行。
func (s *FileService) PickAssetFile(expectedName string) (string, error) {
	dlg := s.app.Dialog.OpenFile().
		SetTitle("选择资产文件（期望 " + expectedName + "）").
		CanChooseFiles(true).
		CanChooseDirectories(false).
		AttachToWindow(s.window)
	if ext := filepath.Ext(expectedName); ext != "" {
		dlg = dlg.AddFilter(strings.TrimPrefix(ext, ".")+" 文件", "*"+ext)
	}
	dlg = dlg.AddFilter("所有文件", "*.*")
	path, err := dlg.PromptForSingleSelection()
	if isDialogCancelled(err) {
		return "", nil
	}
	return path, err
}

// StoreAsset 把本地文件入库为套件部署资产（校验命名规则、大小上限与文件名匹配套件声明）。
func (s *FileService) StoreAsset(assetKey, version, fileName, localPath string) (*model.StackAsset, error) {
	return stack.StoreLocalAssetFile(assetKey, version, fileName, localPath)
}

// PickPrivateKeyFile 选择本地 SSH 私钥文件并读回文本（新增凭据的「上传私钥」用）；取消返回 nil。
//
// 只读文本且限制 64KB：私钥通常只有几 KB，超出的多半是选错了文件；
// 含 NUL 字节的按二进制拒绝（避免把 id_rsa.pub 之外的随机文件内容塞进表单）。
// 内容不落盘，读回来交给前端填表单，保存时仍走「加密后存库」这条路。
func (s *FileService) PickPrivateKeyFile(title string) (*model.CredentialKeyFile, error) {
	if strings.TrimSpace(title) == "" {
		title = "选择 SSH 私钥文件"
	}
	path, err := s.app.Dialog.OpenFile().
		SetTitle(title).
		CanChooseFiles(true).
		CanChooseDirectories(false).
		AddFilter("SSH 私钥", "*.pem;*.key;*.ppk;*.txt;id_rsa;id_ecdsa;id_ed25519").
		AddFilter("所有文件", "*.*").
		AttachToWindow(s.window).
		PromptForSingleSelection()
	if isDialogCancelled(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if fi.IsDir() {
		return nil, fmt.Errorf("选中的是目录，请选择私钥文件")
	}
	const maxKeyBytes = 64 << 10
	if fi.Size() > maxKeyBytes {
		return nil, fmt.Errorf("文件过大（%d KB），私钥文件通常只有几 KB", fi.Size()>>10)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if i := bytes.IndexByte(raw, 0); i >= 0 {
		return nil, fmt.Errorf("这不是文本文件（含二进制内容），请选择 SSH 私钥")
	}
	return &model.CredentialKeyFile{
		Path:     path,
		FileName: filepath.Base(path),
		Content:  string(raw),
		Size:     fi.Size(),
	}, nil
}
