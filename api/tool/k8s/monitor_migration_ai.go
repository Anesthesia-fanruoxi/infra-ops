package k8s

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"infra-ops/common/aiopenai"
)

const (
	monitorMigrationAITotalTimeout       = 20 * time.Minute
	monitorMigrationAIInspectTimeout     = 30 * time.Second
	monitorMigrationAIPushPullTimeout    = 7 * time.Minute
	monitorMigrationAIMaxRounds          = 12
	monitorMigrationAIMaxCommands        = 64
	monitorMigrationAICommandConcurrency = 4
	monitorMigrationAIMaxParseErrors     = 2
	monitorMigrationAILogLimit           = 80
)

type monitorMigrationAIRequest struct {
	UpgradeTargets map[string]string `json:"upgradeTargets,omitempty"`
	Registry       string            `json:"registry"`
	Components     []string          `json:"components,omitempty"`
	IncludeStorage bool              `json:"includeStorage"`
}

type migrationImageRef struct {
	Name     string `json:"name"`
	Source   string `json:"source"`
	Target   string `json:"target"`
	Resolved bool   `json:"resolved"`
}

type migrationAIPlan struct {
	Registry       string
	Items          []migrationImageRef
	Config         object
	ConfigJSON     string
	Warnings       []string
	allowedImages  map[string]bool
	sources        map[string]bool
	targets        map[string]bool
	targetToSource map[string]string
}

type monitorDockerRunner interface {
	Name() string
	Run(ctx context.Context, args ...string) (string, error)
}

type monitorLocalDocker struct {
	name string
	path string
}

func newMonitorLocalDocker() (monitorDockerRunner, error) {
	for _, candidate := range []string{"docker", "podman", "nerdctl"} {
		if path, err := exec.LookPath(candidate); err == nil {
			return &monitorLocalDocker{name: candidate, path: path}, nil
		}
	}
	return nil, errors.New("未找到本机 docker / podman / nerdctl 命令，请先安装并启动本机容器工具")
}

func (d *monitorLocalDocker) Name() string { return d.name }

func (d *monitorLocalDocker) Run(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, d.path, args...)
	hideMonitorConsole(cmd)
	buf := &cappedOutputBuffer{max: 32 << 10}
	cmd.Stdout = buf
	cmd.Stderr = buf
	err := cmd.Run()
	out := strings.TrimSpace(buf.String())
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return out, fmt.Errorf("%s 命令超时", d.name)
		}
		if ctx.Err() != nil {
			return out, errors.New("命令已取消")
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			detail := summarizeDockerOutput(out, 260)
			if detail != "" {
				return out, fmt.Errorf("%s 退出码 %d：%s", d.name, exitErr.ExitCode(), detail)
			}
			return out, fmt.Errorf("%s 退出码 %d", d.name, exitErr.ExitCode())
		}
		return out, fmt.Errorf("执行 %s 失败：%w", d.name, err)
	}
	return out, nil
}

var newMonitorLocalDockerRunner = newMonitorLocalDocker

type cappedOutputBuffer struct {
	max int
	buf bytes.Buffer
}

func (b *cappedOutputBuffer) Write(p []byte) (int, error) {
	b.buf.Write(p)
	if b.buf.Len() > b.max*2 {
		data := b.buf.Bytes()
		tail := append([]byte(nil), data[len(data)-b.max:]...)
		b.buf.Reset()
		b.buf.Write(tail)
	}
	return len(p), nil
}

func (b *cappedOutputBuffer) String() string {
	data := b.buf.Bytes()
	if len(data) > b.max {
		data = data[len(data)-b.max:]
	}
	return string(data)
}

func summarizeDockerOutput(out string, max int) string {
	text := strings.ReplaceAll(out, "\r", "\n")
	lines := make([]string, 0, 4)
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		lines = append(lines, line)
	}
	if len(lines) > 3 {
		lines = lines[len(lines)-3:]
	}
	return truncateRunesAI(strings.Join(lines, " | "), max)
}

func buildMigrationAIPlan(res object, components []string) (migrationAIPlan, error) {
	plan := migrationAIPlan{
		Registry:       str(res["registry"]),
		allowedImages:  map[string]bool{},
		sources:        map[string]bool{},
		targets:        map[string]bool{},
		targetToSource: map[string]string{},
	}
	catalogNames := map[string]bool{scComponent: true}
	for _, spec := range monitorImageCatalog() {
		catalogNames[spec.Name] = true
	}
	allowedComponents := map[string]bool{}
	for _, raw := range components {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}
		if !catalogNames[name] {
			return plan, fmt.Errorf("不支持的迁移组件：%s", name)
		}
		allowedComponents[name] = true
	}
	itemsObj, ok := res["items"].([]object)
	if !ok || len(itemsObj) == 0 {
		return plan, errors.New("迁移清单为空")
	}
	images := object{}
	for _, item := range itemsObj {
		name := str(item["name"])
		if len(allowedComponents) > 0 && !allowedComponents[name] {
			continue
		}
		source, target := str(item["source"]), str(item["target"])
		if name == "" || source == "" || target == "" {
			return plan, errors.New("迁移清单中的镜像信息不完整")
		}
		ref := migrationImageRef{Name: name, Source: source, Target: target, Resolved: item["resolved"] == true}
		plan.Items = append(plan.Items, ref)
		images[name] = target
		plan.allowedImages[source] = true
		plan.allowedImages[target] = true
		plan.sources[source] = true
		plan.targets[target] = true
		plan.targetToSource[target] = source
	}
	if len(plan.Items) == 0 {
		return plan, errors.New("没有匹配所选组件的镜像迁移任务")
	}
	if warnings, ok := res["warnings"].([]string); ok {
		for _, warning := range warnings {
			prefix := warning
			if idx := strings.IndexAny(warning, "：:"); idx >= 0 {
				prefix = warning[:idx]
			}
			if len(allowedComponents) == 0 || allowedComponents[prefix] {
				plan.Warnings = append(plan.Warnings, warning)
			}
		}
	}
	plan.Config = object{"version": 1, "registry": plan.Registry, "images": images}
	configJSON, err := json.MarshalIndent(plan.Config, "", "  ")
	if err != nil {
		return plan, errors.New("生成镜像配置失败")
	}
	plan.ConfigJSON = string(configJSON)
	return plan, nil
}

const migrationAISystemPrompt = `你是 infra-ops 的本地镜像迁移执行代理。你的任务是通过输出 JSON 指令，由平台在本机调用白名单容器工具完成私有仓库镜像迁移。你不能直接执行 shell，也不能执行白名单之外的命令。

每轮只能输出一个严格合法的 JSON 对象，不要输出 Markdown 代码块、注释或额外解释：
1. 执行命令：
{"action":"exec","thought":"简短说明","commands":[{"op":"inspect_registry","image":"..."},{"op":"inspect_local","image":"..."},{"op":"pull","image":"源镜像"},{"op":"tag","source":"源镜像","target":"目标镜像"},{"op":"push","image":"目标镜像"}]}
2. 声明完成：
{"action":"done","summary":"简要说明迁移结果"}

可用命令（op）：
- inspect_registry：使用本机已有容器登录凭据检查私有仓库镜像是否存在；成功时返回 exists=true。对应 <tool> manifest inspect <image>。
- inspect_local：检查本地镜像是否存在；成功时返回 exists=true。对应 <tool> image inspect <image>。
- pull：拉取源镜像；对应 <tool> pull <image>。
- tag：将源镜像标记为目标镜像；对应 <tool> tag <source> <target>。
- push：推送目标镜像；对应 <tool> push <image>。

执行规则：
1. 只能操作迁移清单中出现的源镜像和目标镜像；禁止其他镜像、其他命令或修改镜像内容。
2. 私有仓库检索、拉取和推送直接使用本机已有的登录凭据；禁止索取、记录、回显或写入任何用户名、密码、令牌，也不要调用登录命令。如私有仓库返回认证失败，停止 pull/push 并说明需要用户先在本机完成登录。
3. 本地已存在源镜像或目标镜像时不要重复 pull；私有仓库已存在目标镜像时不要重复 tag/push。根据 inspect_registry / inspect_local 的真实结果决定后续命令，不要猜测结果。
4. 同一轮 commands 中连续相同的 op 会作为一组并发执行（最多 4 并发），不同 op 组按出现顺序依次执行；镜像拉取和推送必须利用并发，不要逐条拆成多轮串行。若某个 pull/tag/push 组出现失败，平台会停止本批后续组并把结果返回给你。
5. 建议流程：第一轮并发执行 inspect_registry（所有目标镜像）和 inspect_local（所有源镜像）；拿到结果后，下一轮按顺序提交需要执行的 pull 组、tag 组、push 组（可放在同一轮中按 op 顺序排列）。
6. 全部完成后输出 {"action":"done","summary":"..."}。平台会再次并发校验所有目标镜像是否已在私有仓库可检索；若校验未通过，会返回缺失清单，你需要继续处理并再次输出 done。
7. 最终镜像配置 JSON 由平台根据迁移清单生成，你不需要重复输出镜像地址。`

func buildMigrationAIUserMessage(plan migrationAIPlan, runtimeName string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "本机容器工具：`%s`\n\n", runtimeName)
	b.WriteString("## 迁移清单（源镜像 → 目标镜像）\n\n")
	b.WriteString("| 组件键名 | 源镜像 | 目标镜像 |\n| --- | --- | --- |\n")
	for _, item := range plan.Items {
		fmt.Fprintf(&b, "| %s | `%s` | `%s` |\n", item.Name, item.Source, item.Target)
	}
	if len(plan.Warnings) > 0 {
		b.WriteString("\n## 上游版本检索说明\n\n")
		for _, warning := range plan.Warnings {
			fmt.Fprintf(&b, "- %s\n", warning)
		}
	}
	b.WriteString("\n## 最终配置 JSON（成功后由平台生成并导入）\n\n```json\n")
	b.WriteString(plan.ConfigJSON)
	b.WriteString("\n```\n\n")
	b.WriteString("请开始第一轮：并发执行 inspect_registry 检查所有目标镜像、inspect_local 检查所有源镜像，等待平台返回结果后再决定后续命令。")
	return b.String()
}

type migrationAICommand struct {
	Op     string `json:"op"`
	Image  string `json:"image,omitempty"`
	Source string `json:"source,omitempty"`
	Target string `json:"target,omitempty"`
}

type migrationAIAction struct {
	Action   string               `json:"action"`
	Thought  string               `json:"thought"`
	Summary  string               `json:"summary"`
	Commands []migrationAICommand `json:"commands"`
}

type monitorDockerResult struct {
	Op      string `json:"op"`
	Image   string `json:"image,omitempty"`
	Source  string `json:"source,omitempty"`
	Target  string `json:"target,omitempty"`
	Success bool   `json:"success"`
	Exists  *bool  `json:"exists,omitempty"`
	Detail  string `json:"detail,omitempty"`
	Error   string `json:"error,omitempty"`
}

func parseMigrationAIAction(content string) (migrationAIAction, error) {
	text := strings.TrimSpace(content)
	if text == "" {
		return migrationAIAction{}, errors.New("AI 返回内容为空")
	}
	if len(text) > 128<<10 {
		return migrationAIAction{}, errors.New("AI 返回内容过长")
	}
	if strings.HasPrefix(text, "```") {
		if idx := strings.Index(text, "\n"); idx >= 0 {
			text = text[idx+1:]
		}
		if idx := strings.LastIndex(text, "```"); idx >= 0 {
			text = text[:idx]
		}
		text = strings.TrimSpace(text)
	}
	start := strings.Index(text, "{")
	if start < 0 {
		return migrationAIAction{}, errors.New("AI 未返回 JSON 指令对象")
	}
	var out migrationAIAction
	if err := json.NewDecoder(strings.NewReader(text[start:])).Decode(&out); err != nil {
		return migrationAIAction{}, fmt.Errorf("AI 返回 JSON 无法解析：%w", err)
	}
	out.Action = strings.ToLower(strings.TrimSpace(out.Action))
	out.Thought = truncateRunesAI(strings.TrimSpace(out.Thought), 200)
	out.Summary = truncateRunesAI(strings.TrimSpace(out.Summary), 500)
	return out, nil
}

type preparedMigrationCommand struct {
	cmd  migrationAICommand
	args []string
	base monitorDockerResult
	err  error
}

func prepareMigrationCommand(plan migrationAIPlan, raw migrationAICommand) preparedMigrationCommand {
	cmd := migrationAICommand{
		Op: strings.ToLower(strings.TrimSpace(raw.Op)), Image: strings.TrimSpace(raw.Image),
		Source: strings.TrimSpace(raw.Source), Target: strings.TrimSpace(raw.Target),
	}
	out := preparedMigrationCommand{
		cmd:  cmd,
		base: monitorDockerResult{Op: cmd.Op, Image: cmd.Image, Source: cmd.Source, Target: cmd.Target},
	}
	switch cmd.Op {
	case "inspect_registry":
		if !plan.allowedImages[cmd.Image] {
			out.err = errors.New("镜像不在迁移清单中")
			return out
		}
		out.args = []string{"manifest", "inspect", cmd.Image}
	case "inspect_local":
		if !plan.allowedImages[cmd.Image] {
			out.err = errors.New("镜像不在迁移清单中")
			return out
		}
		out.args = []string{"image", "inspect", cmd.Image}
	case "pull":
		if !plan.sources[cmd.Image] {
			out.err = errors.New("只能拉取迁移清单中的源镜像")
			return out
		}
		out.args = []string{"pull", cmd.Image}
	case "tag":
		if !plan.sources[cmd.Source] {
			out.err = errors.New("tag 的 source 不是迁移清单中的源镜像")
			return out
		}
		if plan.targetToSource[cmd.Target] != cmd.Source || !plan.targets[cmd.Target] {
			out.err = errors.New("tag 的 source 与 target 不匹配")
			return out
		}
		out.args = []string{"tag", cmd.Source, cmd.Target}
	case "push":
		if !plan.targets[cmd.Image] {
			out.err = errors.New("只能推送迁移清单中的目标镜像")
			return out
		}
		out.args = []string{"push", cmd.Image}
	default:
		out.err = fmt.Errorf("不支持的 op：%s", cmd.Op)
	}
	return out
}

func migrationDockerTimeout(op string) time.Duration {
	switch op {
	case "pull", "push":
		return monitorMigrationAIPushPullTimeout
	default:
		return monitorMigrationAIInspectTimeout
	}
}

func isMutatingMigrationOp(op string) bool {
	return op == "pull" || op == "tag" || op == "push"
}

func migrationOpLabel(op string) string {
	switch op {
	case "inspect_registry":
		return "检查私有仓库"
	case "inspect_local":
		return "检查本地镜像"
	case "pull":
		return "并发拉取镜像"
	case "tag":
		return "打标签"
	case "push":
		return "并发推送镜像"
	default:
		return op
	}
}

func runMigrationDockerCommand(ctx context.Context, runner monitorDockerRunner, prepared preparedMigrationCommand) monitorDockerResult {
	res := prepared.base
	inspect := prepared.cmd.Op == "inspect_registry" || prepared.cmd.Op == "inspect_local"
	if prepared.err != nil {
		if inspect {
			exists := false
			res.Exists = &exists
		}
		res.Error = truncateRunesAI(prepared.err.Error(), 300)
		return res
	}
	cmdCtx, cancel := context.WithTimeout(ctx, migrationDockerTimeout(prepared.cmd.Op))
	defer cancel()
	out, err := runner.Run(cmdCtx, prepared.args...)
	if err != nil {
		if inspect {
			exists := false
			res.Exists = &exists
		}
		res.Error = truncateRunesAI(err.Error(), 360)
		return res
	}
	res.Success = true
	if inspect {
		exists := true
		res.Exists = &exists
	}
	res.Detail = summarizeDockerOutput(out, 200)
	return res
}

func logMigrationDockerResult(logf func(string, ...any), res monitorDockerResult) {
	if logf == nil {
		return
	}
	subject := res.Image
	if res.Op == "tag" {
		subject = res.Source + " → " + res.Target
	}
	suffix := ""
	if res.Detail != "" {
		suffix = "（" + res.Detail + "）"
	}
	switch res.Op {
	case "inspect_registry":
		if res.Success {
			logf("✓ 私有仓库已存在：%s", subject)
		} else {
			logf("○ 私有仓库未检出：%s%s", subject, migrationStatusSuffix(res.Error))
		}
	case "inspect_local":
		if res.Success {
			logf("✓ 本地已存在：%s", subject)
		} else {
			logf("○ 本地不存在：%s", subject)
		}
	default:
		if res.Success {
			logf("✓ %s完成：%s%s", migrationOpActionLabel(res.Op), subject, suffix)
		} else {
			logf("✗ %s失败：%s%s", migrationOpActionLabel(res.Op), subject, migrationStatusSuffix(res.Error))
		}
	}
}

func migrationOpActionLabel(op string) string {
	switch op {
	case "pull":
		return "拉取"
	case "tag":
		return "打标签"
	case "push":
		return "推送"
	default:
		return migrationOpLabel(op)
	}
}

func migrationStatusSuffix(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	return " — " + text
}

func executeMigrationAICommands(ctx context.Context, runner monitorDockerRunner, plan migrationAIPlan, commands []migrationAICommand, logf func(string, ...any)) []monitorDockerResult {
	results := make([]monitorDockerResult, len(commands))
	prepared := make([]preparedMigrationCommand, len(commands))
	for i, raw := range commands {
		prepared[i] = prepareMigrationCommand(plan, raw)
	}
	type group struct {
		start, end int
		op         string
	}
	groups := make([]group, 0, len(commands))
	for i := range prepared {
		op := prepared[i].cmd.Op
		if len(groups) == 0 || groups[len(groups)-1].op != op {
			groups = append(groups, group{start: i, end: i + 1, op: op})
		} else {
			groups[len(groups)-1].end = i + 1
		}
	}
	aborted := false
	for _, g := range groups {
		if aborted {
			for i := g.start; i < g.end; i++ {
				res := prepared[i].base
				res.Error = "前序阶段存在失败项，本批后续命令未执行"
				results[i] = res
			}
			continue
		}
		if ctx.Err() != nil {
			for i := g.start; i < g.end; i++ {
				res := prepared[i].base
				res.Error = "迁移已取消或超时"
				results[i] = res
			}
			aborted = true
			continue
		}
		if logf != nil {
			logf("%s（%d 项，最多 %d 并发）", migrationOpLabel(g.op), g.end-g.start, monitorMigrationAICommandConcurrency)
		}
		sem := make(chan struct{}, monitorMigrationAICommandConcurrency)
		var wg sync.WaitGroup
		for i := g.start; i < g.end; i++ {
			if prepared[i].err != nil {
				results[i] = runMigrationDockerCommand(ctx, runner, prepared[i])
				continue
			}
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				results[idx] = runMigrationDockerCommand(ctx, runner, prepared[idx])
			}(i)
		}
		wg.Wait()
		groupFailed := false
		for i := g.start; i < g.end; i++ {
			logMigrationDockerResult(logf, results[i])
			if !results[i].Success {
				groupFailed = true
			}
		}
		if groupFailed && isMutatingMigrationOp(g.op) {
			aborted = true
		}
	}
	return results
}

// Ignore truncated model commands. Only use the validated source/target pairs.
func migrateKnownImages(ctx context.Context, runner monitorDockerRunner, plan migrationAIPlan, logf func(string, ...any)) error {
	for _, item := range plan.Items {
		if err := ctx.Err(); err != nil {
			return err
		}
		check := migrationAICommand{Op: "inspect_registry", Image: item.Target}
		status := executeMigrationAICommands(ctx, runner, plan, []migrationAICommand{check}, logf)[0]
		if status.Success {
			continue
		}
		msg := strings.ToLower(status.Error)
		_, repo, _ := strings.Cut(item.Target, "/")
		repo, _, _ = strings.Cut(repo, ":")
		missingRepo := repo != "" && strings.Contains(msg, "repository "+strings.ToLower(repo)+" not found")
		if !missingRepo && !strings.Contains(msg, "no such manifest") && !strings.Contains(msg, "manifest unknown") {
			return fmt.Errorf("无法确认目标镜像 %s 是否存在：%s", item.Target, status.Error)
		}
		commands := []migrationAICommand{{Op: "pull", Image: item.Source}, {Op: "tag", Source: item.Source, Target: item.Target}, {Op: "push", Image: item.Target}, check}
		for _, r := range executeMigrationAICommands(ctx, runner, plan, commands, logf) {
			if !r.Success {
				return fmt.Errorf("%s 执行 %s 失败：%s", item.Target, r.Op, r.Error)
			}
		}
	}
	return ctx.Err()
}

func runMigrationAIAgent(ctx context.Context, chat ruleAIChat, runner monitorDockerRunner, plan migrationAIPlan, emit func(string, any)) (summary, model string, err error) {
	logf := func(format string, args ...any) {
		if emit != nil {
			emit("log", object{"text": truncateRunesAI(fmt.Sprintf(format, args...), 320)})
		}
	}
	system := strings.ReplaceAll(migrationAISystemPrompt, "<tool>", runner.Name())
	msgs := []aiopenai.Message{
		{Role: "system", Content: system},
		{Role: "user", Content: buildMigrationAIUserMessage(plan, runner.Name())},
	}
	parseErrors := 0
	for round := 1; round <= monitorMigrationAIMaxRounds; round++ {
		if err := ctx.Err(); err != nil {
			return "", "", err
		}
		res, err := chat.Chat(ctx, msgs)
		if err != nil {
			return "", "", fmt.Errorf("调用 AI 模型失败：%w", err)
		}
		if res == nil || strings.TrimSpace(res.Content) == "" {
			return "", "", errors.New("AI 模型返回空内容")
		}
		if strings.TrimSpace(res.Model) != "" {
			model = truncateRunesAI(strings.TrimSpace(res.Model), 80)
		}
		action, parseErr := parseMigrationAIAction(res.Content)
		if parseErr != nil {
			if parseErrors >= monitorMigrationAIMaxParseErrors {
				if errors.Is(parseErr, io.ErrUnexpectedEOF) {
					logf("AI 返回的 JSON 不完整，改用已确认的镜像清单逐项迁移")
					return "已按清单迁移并校验目标镜像", model, migrateKnownImages(ctx, runner, plan, logf)
				}
				return "", model, parseErr
			}
			parseErrors++
			logf("AI 输出无法解析，正在重试（%d/%d）", parseErrors, monitorMigrationAIMaxParseErrors)
			msgs = append(msgs, aiopenai.Message{Role: "user", Content: "上一轮输出无法解析为 JSON 指令。请缩短输出，每次只处理一个镜像，仅返回合法 JSON，省略说明。"})
			continue
		}
		if action.Thought != "" {
			logf("AI：%s", action.Thought)
		}
		switch action.Action {
		case "exec":
			if len(action.Commands) == 0 {
				msgs = append(msgs,
					aiopenai.Message{Role: "assistant", Content: res.Content},
					aiopenai.Message{Role: "user", Content: `{"error":"commands 为空，请在 action=exec 中提供至少一条命令，或返回 action=done"}`},
				)
				continue
			}
			if len(action.Commands) > monitorMigrationAIMaxCommands {
				msgs = append(msgs,
					aiopenai.Message{Role: "assistant", Content: res.Content},
					aiopenai.Message{Role: "user", Content: fmt.Sprintf(`{"error":"单轮命令过多（%d），最多 %d 条"}`, len(action.Commands), monitorMigrationAIMaxCommands)},
				)
				continue
			}
			logf("AI 第 %d 轮：提交 %d 条本地容器指令", round, len(action.Commands))
			results := executeMigrationAICommands(ctx, runner, plan, action.Commands, logf)
			msgs = append(msgs,
				aiopenai.Message{Role: "assistant", Content: res.Content},
				aiopenai.Message{Role: "user", Content: "本机命令执行结果（JSON）：\n" + mustJSON(object{"results": results})},
			)
		case "done":
			logf("AI 请求结束，开始校验私有仓库中的目标镜像")
			checks := make([]migrationAICommand, 0, len(plan.Items))
			for _, item := range plan.Items {
				checks = append(checks, migrationAICommand{Op: "inspect_registry", Image: item.Target})
			}
			verify := executeMigrationAICommands(ctx, runner, plan, checks, logf)
			missing := make([]object, 0)
			for _, item := range verify {
				if !item.Success {
					missing = append(missing, object{"image": item.Image, "error": item.Error})
				}
			}
			if len(missing) == 0 {
				if strings.TrimSpace(action.Summary) == "" {
					action.Summary = "镜像迁移完成，所有目标镜像已在私有仓库可检索"
				}
				logf("✓ 目标镜像已全部在私有仓库可检索")
				return action.Summary, model, nil
			}
			logf("目标镜像校验未通过：%d 个仍不可检索", len(missing))
			msgs = append(msgs,
				aiopenai.Message{Role: "assistant", Content: res.Content},
				aiopenai.Message{Role: "user", Content: "结束前校验未通过，以下目标镜像仍无法在私有仓库检索（JSON）：\n" +
					mustJSON(object{"missing": missing}) + "\n请继续执行必要的拉取/打标/推送后再返回 done。"},
			)
		default:
			msgs = append(msgs,
				aiopenai.Message{Role: "assistant", Content: res.Content},
				aiopenai.Message{Role: "user", Content: `{"error":"action 只能是 exec 或 done"}`},
			)
		}
	}
	return "", model, fmt.Errorf("AI 未能在 %d 轮内完成镜像迁移", monitorMigrationAIMaxRounds)
}

func (h handler) monitorImageAIStatus(c *gin.Context) (any, error) {
	if _, err := h.load(c, c.Param("id")); err != nil {
		return nil, err
	}
	ready, aiErr := ruleAIReadiness(h.settings, h.key)
	out := object{"aiReady": ready, "aiError": aiErr, "runtime": "", "runtimeError": ""}
	runner, err := newMonitorLocalDockerRunner()
	if err != nil {
		out["runtimeError"] = err.Error()
		return out, nil
	}
	out["runtime"] = runner.Name()
	probeCtx, cancel := context.WithTimeout(c.Request.Context(), 4*time.Second)
	defer cancel()
	versionOut, err := runner.Run(probeCtx, "version")
	if err != nil {
		out["runtimeError"] = "本机 " + runner.Name() + " 不可用：" + truncateRunesAI(err.Error(), 240)
		return out, nil
	}
	out["runtimeVersion"] = summarizeDockerOutput(versionOut, 120)
	return out, nil
}

func (h handler) monitorImageAIMigrate(c *gin.Context) {
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-store")
	c.Header("X-Accel-Buffering", "no")
	var writeMu sync.Mutex
	send := func(event string, data any) { sseEvent(c, &writeMu, event, data) }
	logCount := 0
	emit := func(event string, data any) {
		if event == "log" {
			logCount++
			if logCount > monitorMigrationAILogLimit {
				return
			}
			if payload, ok := data.(object); ok {
				payload["text"] = truncateRunesAI(str(payload["text"]), 160)
				data = payload
			}
		}
		send(event, data)
	}
	fail := func(err error) {
		emit("error", object{"message": truncateRunesAI(err.Error(), 500)})
	}
	v, err := h.load(c, c.Param("id"))
	if err != nil {
		fail(err)
		return
	}
	var in monitorMigrationAIRequest
	if c.ShouldBindJSON(&in) != nil {
		fail(errors.New("请求参数格式无效"))
		return
	}
	registry := in.Registry
	if in.UpgradeTargets == nil {
		registry, err = normalizePrivateRegistry(in.Registry)
		if err != nil {
			fail(err)
			return
		}
	}
	chat, err := ruleAIClientFor(h.settings, h.key)
	if err != nil {
		fail(err)
		return
	}
	runner, err := newMonitorLocalDockerRunner()
	if err != nil {
		fail(err)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), monitorMigrationAITotalTimeout)
	defer cancel()
	var res object
	if in.UpgradeTargets != nil {
		emit("log", object{"text": "正在核对所选组件的私仓路径和版本…"})
		res, err = v.upgradeMigration(ctx, in.UpgradeTargets)
	} else {
		emit("log", object{"text": "正在检索上游镜像版本并生成迁移清单…"})
		res, err = buildMonitorImageMigration(ctx, registry, fetchMonitorUpstreamTags, in.IncludeStorage)
	}
	if err != nil {
		fail(err)
		return
	}
	plan, err := buildMigrationAIPlan(res, in.Components)
	if err != nil {
		fail(err)
		return
	}
	emit("log", object{"text": fmt.Sprintf("迁移清单已生成：%d 个镜像，准备调用 AI 与本地 %s", len(plan.Items), runner.Name())})
	summary, model, err := runMigrationAIAgent(ctx, chat, runner, plan, emit)
	if err != nil {
		fail(err)
		return
	}
	emit("final", object{
		"summary": summary, "model": model, "config": plan.Config,
		"configJSON": plan.ConfigJSON, "items": plan.Items,
	})
}
