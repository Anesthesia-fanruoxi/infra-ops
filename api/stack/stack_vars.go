package stack

import (
	"crypto/rand"
	"encoding/json"
	"math/big"
	"strings"

	"golang.org/x/crypto/bcrypt"

	"infra-ops/api/deploy"
	"infra-ops/api/shared"
	"infra-ops/model"
	"infra-ops/store/repo"
	"infra-ops/store/stackkit"
)

// privatizeImages 在参数中提供了 image_registry（内网/私有镜像仓库前缀，如 192.168.7.13:5000）时，
// 把 image / image_* / *_image 类镜像参数统一改写为 <前缀>/<仓库>:<标签>，便于离线内网部署；
// 未提供前缀时原样返回，不影响既有行为。
func privatizeImages(params map[string]string) map[string]string {
	reg := strings.TrimSuffix(strings.TrimSpace(params["image_registry"]), "/")
	if reg == "" {
		return params
	}
	out := make(map[string]string, len(params))
	for k, v := range params {
		out[k] = v
	}
	for k, v := range out {
		if !isImageParam(k) {
			continue
		}
		img := strings.TrimSpace(v)
		if img == "" {
			continue
		}
		out[k] = reg + "/" + trimRegistryPrefix(img)
	}
	return out
}

func isImageParam(k string) bool {
	if k == "image_registry" {
		return false
	}
	return k == "image" || strings.HasPrefix(k, "image_") || strings.HasSuffix(k, "_image")
}

// renderStackScript 渲染节点脚本：先把参数加工好（镜像前缀改写 + 平台 MySQL 连接展开），
// 再交给部署模板引擎替换占位符。
//
// MySQL 连接只在这一层展开：蓝图里 db_conn 存的是平台连接 ID（会落库），
// 密码在渲染期的临时副本里，不写回任务参数，也不经过前端。
func (h *stackHandler) renderStackScript(script string, varsJSON json.RawMessage, params map[string]string) (string, error) {
	p, err := shared.ApplyMySQLConn(privatizeImages(params), h.mysqlRepo, h.cryptoS)
	if err != nil {
		return "", err
	}
	return deploy.RenderScript(script, varsJSON, p)
}

// trimRegistryPrefix 去掉镜像地址中已存在的 registry 段（首段含 . 或 : 即视为 registry），
// 保证前缀重复应用时不会叠加成 a:5000/a:5000/img。
func trimRegistryPrefix(img string) string {
	parts := strings.SplitN(img, "/", 2)
	if len(parts) == 2 && (strings.Contains(parts[0], ".") || strings.Contains(parts[0], ":")) {
		return parts[1]
	}
	return img
}

// 密码字符集。符号集刻意避开 ' " \ $ ` : # 空格 和 & ：
//
//	带单引号 → SQL 字面量要转义；带双引号/$/` → shell 双引号里会被展开；
//	带冒号/# → YAML 里可能被当成结构或注释；带 & → sed 替换串里代表整个匹配。
//	这个密码最终会同时出现在 SQL、docker compose 的 KEY=VALUE、shell 双引号三处，
//	任何一处需要转义都是隐患，所以直接在字符集上排除。
const (
	secretUpper = "ABCDEFGHJKLMNPQRSTUVWXYZ"  // 去掉 I O（易与 1 0 混）
	secretLower = "abcdefghijkmnopqrstuvwxyz" // 去掉 l
	secretDigit = "23456789"                  // 去掉 0 1
	secretSym   = "!@%^*-_+=."
	secretAll   = secretUpper + secretLower + secretDigit + secretSym
	secretLen   = 32
)

// genSecret32 生成 32 位强密码：大写 / 小写 / 数字 / 符号各至少一个。
//
// 用 crypto/rand 而不是 math/rand：这是数据库与控制台的口令，
// 可预测的随机数等于没有口令。
func genSecret32() (string, error) {
	pick := func(set string) (byte, error) {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(set))))
		if err != nil {
			return 0, err
		}
		return set[n.Int64()], nil
	}
	out := make([]byte, 0, secretLen)
	// 先保证四类各一个，剩下补齐：纯随机在 32 位里漏掉某一类的概率不低
	for _, set := range []string{secretUpper, secretLower, secretDigit, secretSym} {
		c, err := pick(set)
		if err != nil {
			return "", err
		}
		out = append(out, c)
	}
	for len(out) < secretLen {
		c, err := pick(secretAll)
		if err != nil {
			return "", err
		}
		out = append(out, c)
	}
	// 打乱：前四位固定为「大写/小写/数字/符号」会让密码有可识别的规律
	for i := len(out) - 1; i > 0; i-- {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			return "", err
		}
		j := int(n.Int64())
		out[i], out[j] = out[j], out[i]
	}
	return string(out), nil
}

// fillAutoGenVars 为声明了 AutoGen 且留空的变量生成值。
//
// 必须在参数定稿、写库之前调用：生成结果随运行与实例落库，
// 之后每台主机渲染脚本都用同一个值 —— 各节点各自随机会让集群直接连不上。
func fillAutoGenVars(bp model.StackBlueprint, params map[string]string) {
	vars := make([]model.StackVar, 0, len(bp.SharedVars)+len(bp.HostVars))
	vars = append(vars, bp.SharedVars...)
	vars = append(vars, bp.HostVars...)
	for _, v := range vars {
		if v.AutoGen == "" || strings.TrimSpace(params[v.Name]) != "" {
			continue
		}
		switch {
		case v.AutoGen == "secret32":
			if s, err := genSecret32(); err == nil {
				params[v.Name] = s
			}
		case strings.HasPrefix(v.AutoGen, "bcrypt:"):
			// 声明顺序很重要：被引用的明文变量必须排在前面（见蓝图里的排列）
			src := strings.TrimSpace(params[strings.TrimPrefix(v.AutoGen, "bcrypt:")])
			if src == "" {
				continue
			}
			if h, err := bcrypt.GenerateFromPassword([]byte(src), bcrypt.DefaultCost); err == nil {
				params[v.Name] = string(h)
			}
		}
	}
}

// applyRuntimeVars 补齐「未在蓝图变量里声明」的运行期占位符（{{key}} 字面量替换）。
//
// 与 applyStackVars 的分工：后者注入引擎生成的集群变量（__ip / __role / …）供节点阶段使用；
// 本函数服务于缩容软下线这类运行期脚本——其参数（self_ip、套件给出的 remove_nodes / remove_masters）
// 是引擎在运行期算出来的，蓝图里没有声明，deploy.RenderScript 因此不会替换它们。
// 空键与空值一律跳过：宁可把占位符留在脚本里暴露问题，也不要静默替换成空参数。
func applyRuntimeVars(script string, extra map[string]string) string {
	pairs := make([]string, 0, len(extra)*2)
	for k, v := range extra {
		if k == "" || v == "" {
			continue
		}
		pairs = append(pairs, "{{"+k+"}}", v)
	}
	if len(pairs) == 0 {
		return script
	}
	return strings.NewReplacer(pairs...).Replace(script)
}

// applyStackVars 依次注入通用主机变量与 extra 提供的集群变量（{{key}} 字面量替换）。
func applyStackVars(script string, seq int, host model.StackRunHost, extra map[string]string) string {
	rec := repo.HostRecord{DeployTaskHost: model.DeployTaskHost{
		HostID: host.HostID, HostName: host.HostName, HostIP: host.HostIP,
	}}
	out := shared.ApplyHostVars(script, seq, rec)
	if len(extra) == 0 {
		return out
	}
	pairs := make([]string, 0, len(extra)*2)
	for k, v := range extra {
		pairs = append(pairs, "{{"+k+"}}", v)
	}
	return strings.NewReplacer(pairs...).Replace(out)
}

// stackInstallOp 判断是否为全新安装/重装类操作。
func stackInstallOp(op string) bool {
	return op == "create" || op == "reinstall"
}

// selectPipelinePhases 按运行类型裁剪套件流水线阶段：
//   - create/reinstall：整机部署，全量执行；
//   - add_component：只执行本次新增组件对应的阶段（Always 阶段恒执行），
//     并跳过 FullOnly 阶段（典型是 reset，否则"加装"会把既有集群数据清空）；
//   - scale_out：新节点入列，执行各组件阶段，但跳过 FullOnly（reset）
//     与 Target=leader 的收尾阶段（bootstrap 必须在元老主节点上跑）。
//
// 返回 nil 表示本次操作不走流水线（交由调用方回落到 node→bootstrap 路径）。
func selectPipelinePhases(d stackkit.Driver, run *model.StackRun, op string) []model.StackPhase {
	all := d.Pipeline(run.Mode)
	if len(all) == 0 {
		return nil
	}
	switch op {
	case "create", "reinstall":
		return all
	case "add_component":
		p := map[string]string{}
		_ = json.Unmarshal([]byte(run.ParamsJSON), &p)
		added := parseComponentsCSV(p["add_components"])
		if len(added) == 0 {
			// 兼容早期未落 add_components 的历史运行：退回"合并后组件 − 已安装组件"的差集由调用方判定为空
			return nil
		}
		want := map[string]bool{}
		for _, c := range added {
			want[strings.TrimSpace(c)] = true
		}
		out := make([]model.StackPhase, 0, len(all))
		for _, ph := range all {
			if ph.FullOnly {
				continue
			}
			if ph.Always || phaseHasComponent(ph, want) {
				out = append(out, ph)
			}
		}
		return out
	case "scale_out":
		out := make([]model.StackPhase, 0, len(all))
		for _, ph := range all {
			if ph.FullOnly || ph.Target == "leader" {
				continue
			}
			out = append(out, ph)
		}
		return out
	}
	return nil
}

// phaseHasComponent 判断阶段是否归属给定组件集合（Component 为逗号分隔的组件名列表）。
func phaseHasComponent(ph model.StackPhase, want map[string]bool) bool {
	for _, c := range strings.Split(ph.Component, ",") {
		c = strings.TrimSpace(c)
		if c != "" && want[c] {
			return true
		}
	}
	return false
}

// stackVarsJSON 生成套件蓝图当前模式下声明的变量列表。
func stackVarsJSON(bp model.StackBlueprint, mode string) json.RawMessage {
	vars := make([]deploy.TplVar, 0, len(bp.SharedVars)+len(bp.HostVars))
	add := func(list []model.StackVar) {
		for _, v := range list {
			if len(v.Modes) > 0 && !stackVarInMode(v.Modes, mode) {
				continue
			}
			vars = append(vars, deploy.TplVar{Name: v.Name, Label: v.Label, Default: v.Default, Required: v.Required, Type: v.Type})
		}
	}
	add(bp.SharedVars)
	add(bp.HostVars)
	b, _ := json.Marshal(vars)
	return b
}
