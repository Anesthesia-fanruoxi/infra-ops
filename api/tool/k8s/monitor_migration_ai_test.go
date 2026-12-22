package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"infra-ops/common/aiopenai"
)

type fakeMigrationDockerRunner struct {
	mu        sync.Mutex
	local     map[string]bool
	registry  map[string]bool
	failPull  map[string]string
	failPush  map[string]string
	calls     []string
	active    int
	maxActive int
	delay     time.Duration
}

func newFakeMigrationDockerRunner() *fakeMigrationDockerRunner {
	return &fakeMigrationDockerRunner{
		local:    map[string]bool{},
		registry: map[string]bool{},
		failPull: map[string]string{},
		failPush: map[string]string{},
	}
}

func (f *fakeMigrationDockerRunner) Name() string { return "docker" }

func (f *fakeMigrationDockerRunner) Run(ctx context.Context, args ...string) (string, error) {
	key := strings.Join(args, " ")
	f.mu.Lock()
	f.calls = append(f.calls, key)
	f.active++
	if f.active > f.maxActive {
		f.maxActive = f.active
	}
	delay := f.delay
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.active--
		f.mu.Unlock()
	}()
	if delay > 0 {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(delay):
		}
	}
	if len(args) >= 3 && args[0] == "manifest" && args[1] == "inspect" {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.registry[args[2]] {
			return "sha256:ok", nil
		}
		return "", errors.New("no such manifest: 404")
	}
	if len(args) >= 3 && args[0] == "image" && args[1] == "inspect" {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.local[args[2]] {
			return "local image", nil
		}
		return "", errors.New("No such image")
	}
	if len(args) == 0 {
		return "", errors.New("no args")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch args[0] {
	case "pull":
		if args[1] == "version" {
			return "Client: fake\nServer: fake", nil
		}
		if msg := f.failPull[args[1]]; msg != "" {
			return "", errors.New(msg)
		}
		f.local[args[1]] = true
		return "Status: Downloaded newer image", nil
	case "tag":
		if len(args) < 3 {
			return "", errors.New("tag requires source and target")
		}
		f.local[args[2]] = true
		return "", nil
	case "push":
		if msg := f.failPush[args[1]]; msg != "" {
			return "", errors.New(msg)
		}
		f.registry[args[1]] = true
		return "digest: sha256:ok", nil
	case "version":
		return "Client: fake\nServer: fake", nil
	default:
		return "", errors.New("unexpected args")
	}
}

func (f *fakeMigrationDockerRunner) snapshotCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeMigrationDockerRunner) maxConcurrent() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.maxActive
}

type scriptedMigrationChat struct {
	mu       sync.Mutex
	replies  []string
	requests [][]aiopenai.Message
}

func (c *scriptedMigrationChat) Chat(_ context.Context, msgs []aiopenai.Message) (*aiopenai.Result, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requests = append(c.requests, append([]aiopenai.Message(nil), msgs...))
	idx := len(c.requests) - 1
	if idx >= len(c.replies) {
		return nil, errors.New("no scripted reply for round")
	}
	return &aiopenai.Result{Content: c.replies[idx], Model: "fake-migration"}, nil
}

func (c *scriptedMigrationChat) requestCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.requests)
}

func (c *scriptedMigrationChat) messages(round int) []aiopenai.Message {
	c.mu.Lock()
	defer c.mu.Unlock()
	if round < 0 || round >= len(c.requests) {
		return nil
	}
	return append([]aiopenai.Message(nil), c.requests[round]...)
}

func migrationTestPlan(t *testing.T, components []string) migrationAIPlan {
	t.Helper()
	fetch, _ := migrationTestFetcher(nil, nil)
	res, err := buildMonitorImageMigration(context.Background(), "registry.example.com/infra-ops", fetch)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := buildMigrationAIPlan(res, components)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestBuildMigrationAIPlanFiltersComponents(t *testing.T) {
	plan := migrationTestPlan(t, []string{"vmsingle", "node-exporter"})
	if plan.Registry != "registry.example.com/infra-ops" || len(plan.Items) != 2 {
		t.Fatalf("迁移计划过滤错误：%+v", plan)
	}
	if len(plan.Warnings) != 0 {
		t.Fatalf("全部组件成功时不应有警告：%+v", plan.Warnings)
	}
	var cfg struct {
		Version  int               `json:"version"`
		Registry string            `json:"registry"`
		Images   map[string]string `json:"images"`
	}
	if err := json.Unmarshal([]byte(plan.ConfigJSON), &cfg); err != nil {
		t.Fatalf("configJSON 非合法 JSON：%v\n%s", err, plan.ConfigJSON)
	}
	if cfg.Version != 1 || cfg.Registry != "registry.example.com/infra-ops" || len(cfg.Images) != 2 {
		t.Fatalf("配置结构错误：%+v", cfg)
	}
	if cfg.Images["vmsingle"] != "registry.example.com/infra-ops/victoria-metrics:v1.159.0" ||
		cfg.Images["node-exporter"] != "registry.example.com/infra-ops/node-exporter:v1.13.1" {
		t.Fatalf("配置镜像地址错误：%+v", cfg.Images)
	}
	if _, ok := cfg.Images["vmagent"]; ok {
		t.Fatalf("未选择的组件不应出现在配置中：%+v", cfg.Images)
	}
	if _, err := buildMigrationAIPlan(object{"registry": "r", "items": []object{{"name": "vmsingle", "source": "a", "target": "b"}}}, []string{"unknown"}); err == nil {
		t.Fatal("未知组件应被拒绝")
	}
}

func TestExecuteMigrationAICommandsGuardsAndAbort(t *testing.T) {
	plan := migrationTestPlan(t, []string{"vmsingle", "node-exporter"})
	runner := newFakeMigrationDockerRunner()
	var logs []string
	logf := func(format string, args ...any) {
		logs = append(logs, format)
	}
	results := executeMigrationAICommands(context.Background(), runner, plan, []migrationAICommand{
		{Op: "shell", Image: "ls"},
		{Op: "pull", Image: "evil/image:latest"},
		{Op: "tag", Source: plan.Items[0].Source, Target: plan.Items[1].Target},
		{Op: "push", Image: plan.Items[0].Source},
	}, logf)
	if len(results) != 4 {
		t.Fatalf("结果数量错误：%d", len(results))
	}
	for i := 0; i < 4; i++ {
		if results[i].Success || results[i].Error == "" {
			t.Fatalf("非法命令 #%d 应被拒绝：%+v", i, results[i])
		}
	}
	inspect := executeMigrationAICommands(context.Background(), runner, plan, []migrationAICommand{
		{Op: "inspect_local", Image: plan.Items[0].Source},
	}, logf)
	if len(inspect) != 1 || inspect[0].Success || inspect[0].Exists == nil || *inspect[0].Exists || inspect[0].Error == "" {
		t.Fatalf("本地不存在镜像应返回 exists=false：%+v", inspect)
	}
	for _, call := range runner.snapshotCalls() {
		if strings.Contains(call, "evil") || strings.HasPrefix(call, "shell") {
			t.Fatalf("非法命令不应到达运行器：%q", call)
		}
	}

	runner2 := newFakeMigrationDockerRunner()
	runner2.failPull[plan.Items[0].Source] = "network timeout"
	results = executeMigrationAICommands(context.Background(), runner2, plan, []migrationAICommand{
		{Op: "pull", Image: plan.Items[0].Source},
		{Op: "tag", Source: plan.Items[0].Source, Target: plan.Items[0].Target},
		{Op: "push", Image: plan.Items[0].Target},
	}, logf)
	if results[0].Success || !strings.Contains(results[0].Error, "network timeout") {
		t.Fatalf("拉取失败结果错误：%+v", results[0])
	}
	if results[1].Success || !strings.Contains(results[1].Error, "前序阶段存在失败项") {
		t.Fatalf("变更阶段失败后应中止后续批次：%+v", results[1])
	}
	if results[2].Success || !strings.Contains(results[2].Error, "前序阶段存在失败项") {
		t.Fatalf("变更阶段失败后应中止后续推送：%+v", results[2])
	}
	for _, call := range runner2.snapshotCalls() {
		if strings.HasPrefix(call, "tag") || strings.HasPrefix(call, "push") {
			t.Fatalf("中止后不应执行 tag/push：%q", call)
		}
	}
}

func TestRunMigrationAIAgentConcurrentPullPushAndVerify(t *testing.T) {
	plan := migrationTestPlan(t, []string{"vmsingle", "node-exporter"})
	runner := newFakeMigrationDockerRunner()
	runner.delay = 25 * time.Millisecond
	script := &scriptedMigrationChat{replies: []string{
		`{"action":"exec","thought":"先检查目标和本地镜像","commands":[
			{"op":"inspect_registry","image":"` + plan.Items[0].Target + `"},
			{"op":"inspect_registry","image":"` + plan.Items[1].Target + `"},
			{"op":"inspect_local","image":"` + plan.Items[0].Source + `"},
			{"op":"inspect_local","image":"` + plan.Items[1].Source + `"}
		]}`,
		`{"action":"exec","thought":"并发拉取、打标并推送","commands":[
			{"op":"pull","image":"` + plan.Items[0].Source + `"},
			{"op":"pull","image":"` + plan.Items[1].Source + `"},
			{"op":"tag","source":"` + plan.Items[0].Source + `","target":"` + plan.Items[0].Target + `"},
			{"op":"tag","source":"` + plan.Items[1].Source + `","target":"` + plan.Items[1].Target + `"},
			{"op":"push","image":"` + plan.Items[0].Target + `"},
			{"op":"push","image":"` + plan.Items[1].Target + `"}
		]}`,
		`{"action":"done","summary":"两个镜像已迁移到私有仓库"}`,
	}}
	var logs []string
	emit := func(event string, data any) {
		if event == "log" {
			logs = append(logs, str(obj(data)["text"]))
		}
	}
	summary, model, err := runMigrationAIAgent(context.Background(), script, runner, plan, emit)
	if err != nil {
		t.Fatal(err)
	}
	if summary != "两个镜像已迁移到私有仓库" || model != "fake-migration" {
		t.Fatalf("迁移结果错误：summary=%q model=%q", summary, model)
	}
	if script.requestCount() != 3 {
		t.Fatalf("应有 3 轮 AI 交互，实际 %d", script.requestCount())
	}
	first := script.messages(0)
	if len(first) != 2 || !strings.Contains(first[0].Content, "只能输出一个严格合法的 JSON 对象") || !strings.Contains(first[1].Content, plan.Items[0].Target) {
		t.Fatalf("首轮提示词缺少迁移清单或协议约束")
	}
	second := script.messages(1)
	feedback := second[len(second)-1].Content
	if !strings.Contains(feedback, `"exists":false`) || !strings.Contains(feedback, "本机命令执行结果") {
		t.Fatalf("第二轮未包含 inspect 结果反馈：%s", feedback)
	}
	if runner.maxConcurrent() < 2 {
		t.Fatalf("pull/push 应并发执行，实际最大并发 %d", runner.maxConcurrent())
	}
	calls := strings.Join(runner.snapshotCalls(), "\n")
	for _, want := range []string{
		"manifest inspect " + plan.Items[0].Target,
		"image inspect " + plan.Items[0].Source,
		"pull " + plan.Items[0].Source,
		"tag " + plan.Items[0].Source + " " + plan.Items[0].Target,
		"push " + plan.Items[0].Target,
	} {
		if !strings.Contains(calls, want) {
			t.Fatalf("缺少本机命令 %q：\n%s", want, calls)
		}
	}
	joinedLogs := strings.Join(logs, " | ")
	for _, want := range []string{"私有仓库未检出", "本地不存在", "并发拉取镜像", "并发推送镜像", "目标镜像已全部在私有仓库可检索"} {
		if !strings.Contains(joinedLogs, want) {
			t.Fatalf("日志缺少 %q：\n%s", want, joinedLogs)
		}
	}
}

func TestRunMigrationAIAgentRetriesAfterFailedVerify(t *testing.T) {
	plan := migrationTestPlan(t, []string{"vmsingle"})
	runner := newFakeMigrationDockerRunner()
	script := &scriptedMigrationChat{replies: []string{
		`{"action":"done","summary":"提前结束"}`,
		`{"action":"exec","commands":[{"op":"push","image":"` + plan.Items[0].Target + `"}]}`,
		`{"action":"done","summary":"推送后完成"}`,
	}}
	summary, _, err := runMigrationAIAgent(context.Background(), script, runner, plan, nil)
	if err != nil {
		t.Fatal(err)
	}
	if summary != "推送后完成" || script.requestCount() != 3 {
		t.Fatalf("校验失败后应继续执行：summary=%q rounds=%d", summary, script.requestCount())
	}
	retryMessages := script.messages(1)
	retry := retryMessages[len(retryMessages)-1].Content
	if !strings.Contains(retry, "结束前校验未通过") || !strings.Contains(retry, plan.Items[0].Target) {
		t.Fatalf("校验失败反馈不完整：%s", retry)
	}
}

func TestRunMigrationAIAgentHandlesParseErrorsAndEmptyCommands(t *testing.T) {
	plan := migrationTestPlan(t, []string{"vmsingle"})
	runner := newFakeMigrationDockerRunner()
	parseChat := &scriptedMigrationChat{replies: []string{"不是 JSON", "仍然不是 JSON", "第三次也不是 JSON"}}
	_, _, err := runMigrationAIAgent(context.Background(), parseChat, runner, plan, nil)
	if err == nil || !strings.Contains(err.Error(), "JSON") {
		t.Fatalf("连续解析失败应返回错误：%v", err)
	}
	if parseChat.requestCount() != 3 {
		t.Fatalf("解析错误达到上限前应请求 3 次，实际 %d", parseChat.requestCount())
	}
	second := parseChat.messages(1)
	if !strings.Contains(second[len(second)-1].Content, "上一轮输出无法解析") {
		t.Fatalf("解析错误后缺少重试提示：%s", second[len(second)-1].Content)
	}

	runner.registry[plan.Items[0].Target] = true
	emptyChat := &scriptedMigrationChat{replies: []string{
		`{"action":"exec","commands":[]}`,
		`{"action":"unknown"}`,
		`{"action":"done","summary":"完成"}`,
	}}
	summary, _, err := runMigrationAIAgent(context.Background(), emptyChat, runner, plan, nil)
	if err != nil || summary != "完成" || emptyChat.requestCount() != 3 {
		t.Fatalf("空命令/非法 action 后应继续并完成：summary=%q err=%v rounds=%d", summary, err, emptyChat.requestCount())
	}
	dialog := emptyChat.messages(1)
	if !strings.Contains(dialog[len(dialog)-1].Content, "commands 为空") {
		t.Fatalf("空命令缺少提示：%s", dialog[len(dialog)-1].Content)
	}
	dialog = emptyChat.messages(2)
	if !strings.Contains(dialog[len(dialog)-1].Content, "action 只能是 exec 或 done") {
		t.Fatalf("非法 action 缺少提示：%s", dialog[len(dialog)-1].Content)
	}
}

func TestMigrationTruncatedResponse(t *testing.T) {
	plan := migrationTestPlan(t, []string{"vmsingle"})
	runner := newFakeMigrationDockerRunner()
	chat := &scriptedMigrationChat{replies: []string{"{", "{", "{"}}
	_, _, err := runMigrationAIAgent(context.Background(), chat, runner, plan, nil)
	if err != nil || !runner.registry[plan.Items[0].Target] {
		t.Fatalf("fallback failed: %v", err)
	}
}
