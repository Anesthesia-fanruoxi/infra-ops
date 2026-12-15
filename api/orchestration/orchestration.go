// 任务编排：编排 = 多个「部署单元」（模板+该步骤主机集+逐台变量）按顺序串行的长任务。
package orchestration

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"infra-ops/api/deploy"
	icrypto "infra-ops/common/crypto"
	"infra-ops/common/eventbus"
	"infra-ops/common/resp"
	"infra-ops/common/sshx"
	"infra-ops/model"
	"infra-ops/store/repo"
)

// orchHandler 任务编排。
type orchHandler struct {
	repo      *repo.OrchestrationRepo
	tplRepo   *repo.DeployRepo
	hostRepo  *repo.HostRepo
	credRepo  *repo.CredentialRepo
	mysqlRepo *repo.MySQLRepo // 部署模板步骤渲染前展开「选择的平台 MySQL 连接」
	cryptoS   *icrypto.Service
	sshC      *sshx.Client
	bus       *eventbus.Bus
	logRepo   *repo.OrchestrationLogRepo
}

func NewOrchHandler(repo *repo.OrchestrationRepo, tplRepo *repo.DeployRepo, hostRepo *repo.HostRepo,
	credRepo *repo.CredentialRepo, mysqlRepo *repo.MySQLRepo, cryptoS *icrypto.Service, sshC *sshx.Client,
	bus *eventbus.Bus, logRepo *repo.OrchestrationLogRepo) *orchHandler {
	return &orchHandler{repo: repo, tplRepo: tplRepo, hostRepo: hostRepo, credRepo: credRepo,
		mysqlRepo: mysqlRepo, cryptoS: cryptoS, sshC: sshC, bus: bus, logRepo: logRepo}
}

// ---------- 定义 CRUD ----------

type orchStepReq struct {
	TemplateID       int64                        `json:"template_id" binding:"required"`
	Params           map[string]string            `json:"params"`                            // 步骤级默认参数
	HostIDs          []int64                      `json:"host_ids" binding:"required,min=1"` // 本步骤目标主机
	HostVars         map[string]map[string]string `json:"host_vars"`                         // 主机覆盖: hostID -> {k:v}
	ContinueOnError  bool                         `json:"continue_on_error"`
	RetryCount       int                          `json:"retry_count"`
	RetryIntervalSec int                          `json:"retry_interval_sec"`
}

type orchSaveReq struct {
	Name        string        `json:"name" binding:"required"`
	Description string        `json:"description"`
	Enabled     *bool         `json:"enabled"`
	Steps       []orchStepReq `json:"steps" binding:"required,min=1,dive"`
}

func (h *orchHandler) List(c *gin.Context) {
	// state 可选：running / not_started / finished；不带参数返回全部。
	items, err := h.repo.List(c.Query("state"))
	if err != nil {
		resp.ErrHTTP(c, 500, resp.CodeInternal, "查询编排失败")
		return
	}
	if items == nil {
		items = []model.Orchestration{}
	}
	resp.OK(c, items)
}

// stepResp / varResp 构造对前端友好的响应结构（params/host_vars 为对象而非 JSON 字符串）。
func (h *orchHandler) buildStepsResponse(steps []model.OrchestrationStep, svars []model.OrchestrationStepVar) []gin.H {
	varsBySeqHost := map[int]map[int64]map[string]string{}
	for _, sv := range svars {
		m := map[string]string{}
		_ = json.Unmarshal([]byte(sv.ParamsJSON), &m)
		if varsBySeqHost[sv.Seq] == nil {
			varsBySeqHost[sv.Seq] = map[int64]map[string]string{}
		}
		varsBySeqHost[sv.Seq][sv.HostID] = m
	}
	out := make([]gin.H, 0, len(steps))
	for _, st := range steps {
		var hostIDs []int64
		_ = json.Unmarshal([]byte(st.HostScope), &hostIDs)
		pm := map[string]string{}
		_ = json.Unmarshal([]byte(st.ParamsJSON), &pm)
		hv := map[string]map[string]string{}
		for hid, m := range varsBySeqHost[st.Seq] {
			hv[strconv.FormatInt(hid, 10)] = m
		}
		out = append(out, gin.H{
			"seq": st.Seq, "template_id": st.TemplateID, "template_name": st.TemplateName,
			"params": pm, "host_ids": hostIDs, "host_vars": hv,
			"continue_on_error": st.ContinueOnError, "retry_count": st.RetryCount,
			"retry_interval_sec": st.RetryIntervalSec,
		})
	}
	return out
}

func (h *orchHandler) Get(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	o, steps, svars, err := h.repo.Get(id)
	if err != nil {
		resp.ErrHTTP(c, 500, resp.CodeInternal, "查询编排失败")
		return
	}
	if o == nil {
		resp.Fail(c, resp.CodeNotFound, "编排不存在")
		return
	}
	resp.OK(c, gin.H{"orchestration": o, "steps": h.buildStepsResponse(steps, svars)})
}

func (h *orchHandler) Save(c *gin.Context) {
	var req orchSaveReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, resp.CodeBadRequest, "参数错误: "+err.Error())
		return
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	o := &model.Orchestration{Name: req.Name, Description: req.Description, ExecMode: "by_step", Enabled: enabled}

	id, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	var run *model.OrchestrationRun
	if id > 0 {
		o.ID = id
		// 执行过的任务允许二次编辑，但已完成的步骤/主机锁定：只许追加步骤、追加主机
		if err := h.validatePostRunEdit(id, req); err != nil {
			resp.Fail(c, resp.CodeBadRequest, err.Error())
			return
		}
		run, _ = h.repo.LatestRun(id)
	}

	steps, svars := buildStepRows(req.Steps)

	savedID, err := h.repo.Save(o, steps, svars)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			resp.Fail(c, resp.CodeConflict, "编排名称已存在")
			return
		}
		resp.ErrHTTP(c, 500, resp.CodeInternal, "保存编排失败")
		return
	}
	// 追加的步骤/主机要同步成运行里的 pending 明细，抽屉里才能看到「待执行」，
	// 继续执行时引擎也只跑这些未成功的单元（已成功的自动跳过）。
	if run != nil {
		h.syncRunSteps(run.ID, savedID)
	}
	resp.OK(c, gin.H{"id": savedID})
}

// buildStepRows 把请求里的步骤转成落库结构；seq 由仓储按顺序 1..N 写入。
func buildStepRows(reqs []orchStepReq) ([]model.OrchestrationStep, []model.OrchestrationStepVar) {
	steps := make([]model.OrchestrationStep, 0, len(reqs))
	svars := []model.OrchestrationStepVar{}
	for i, sr := range reqs {
		paramsJSON := mustJSONObj(sr.Params)
		scopeJSON, _ := json.Marshal(deploy.DedupInt64(sr.HostIDs))
		steps = append(steps, model.OrchestrationStep{
			TemplateID: sr.TemplateID, ParamsJSON: string(paramsJSON), HostScope: string(scopeJSON),
			ContinueOnError: sr.ContinueOnError, RetryCount: sr.RetryCount,
			RetryIntervalSec: orSec(sr.RetryIntervalSec),
		})
		seq := i + 1
		for hidStr, vars := range sr.HostVars {
			hid, err := strconv.ParseInt(hidStr, 10, 64)
			if err != nil || len(vars) == 0 {
				continue
			}
			vj, _ := json.Marshal(vars)
			svars = append(svars, model.OrchestrationStepVar{Seq: seq, HostID: hid, ParamsJSON: string(vj)})
		}
	}
	return steps, svars
}

// validatePostRunEdit 二次编辑的约束：已完成的东西一律不动，只允许在尾部追加。
//
//   - 已有步骤不能删除、不能换模板、不能移除已有主机（可追加主机）；
//   - 已成功的主机（该步骤下 status=success 的单元）变量不可修改，继续执行时会被跳过。
//
// 未执行过的任务不做任何限制。
func (h *orchHandler) validatePostRunEdit(orchID int64, req orchSaveReq) error {
	hasRun, err := h.repo.HasRun(orchID)
	if err != nil {
		return fmt.Errorf("查询任务记录失败")
	}
	if !hasRun {
		return nil
	}
	run, err := h.repo.LatestRun(orchID)
	if err != nil {
		return fmt.Errorf("查询运行记录失败")
	}
	if run != nil && run.Status == "running" {
		return fmt.Errorf("任务正在运行，暂不能修改步骤")
	}
	_, oldSteps, oldVars, err := h.repo.Get(orchID)
	if err != nil {
		return fmt.Errorf("查询编排失败")
	}

	// 已完成单元：seq -> host -> true；执行过的单元（含失败/跳过）：seq -> host -> true
	completed := map[int]map[int64]bool{}
	executedCell := map[int]map[int64]bool{}
	executed := map[int]bool{}
	if run != nil {
		rows, rerr := h.repo.RunSteps(run.ID)
		if rerr != nil {
			return fmt.Errorf("查询运行明细失败")
		}
		for _, r := range rows {
			if r.Status != "pending" {
				executed[r.Seq] = true
				if executedCell[r.Seq] == nil {
					executedCell[r.Seq] = map[int64]bool{}
				}
				executedCell[r.Seq][r.HostID] = true
			}
			if r.Status != "success" {
				continue
			}
			if completed[r.Seq] == nil {
				completed[r.Seq] = map[int64]bool{}
			}
			completed[r.Seq][r.HostID] = true
		}
	}

	// 缩短步骤列表：只允许裁掉尾部「尚未执行」的新增步骤（典型场景：刚加错了一步）
	if len(req.Steps) < len(oldSteps) {
		for i := len(req.Steps); i < len(oldSteps); i++ {
			if executed[oldSteps[i].Seq] {
				return fmt.Errorf("第 %d 步已执行，不能删除", i+1)
			}
		}
	}

	varMap := map[int]map[int64]map[string]string{}
	for _, sv := range oldVars {
		m := map[string]string{}
		_ = json.Unmarshal([]byte(sv.ParamsJSON), &m)
		if varMap[sv.Seq] == nil {
			varMap[sv.Seq] = map[int64]map[string]string{}
		}
		varMap[sv.Seq][sv.HostID] = m
	}

	// 保留的步骤按位置一一对应：不能换模板、不能移除已有主机、已完成主机变量不许改
	keep := len(req.Steps)
	if len(oldSteps) < keep {
		keep = len(oldSteps)
	}
	for i := 0; i < keep; i++ {
		old := oldSteps[i]
		nw := req.Steps[i]
		if nw.TemplateID != old.TemplateID {
			return fmt.Errorf("第 %d 步已执行，不能更换模板", i+1)
		}
		var oldHosts []int64
		_ = json.Unmarshal([]byte(old.HostScope), &oldHosts)
		// 执行过的主机不能移除（成功会丢结果、失败会留下永不执行的脏明细）；
		// 只登记过 pending 的新增主机可以删（随后会连 pending 明细一起清掉）。
		required := make([]int64, 0, len(oldHosts))
		for _, hid := range oldHosts {
			if executedCell[old.Seq][hid] {
				required = append(required, hid)
			}
		}
		if !hostsCover(nw.HostIDs, required) {
			return fmt.Errorf("第 %d 步已执行，已执行过的主机不能移除（可在该步骤追加主机）", i+1)
		}
		for _, hid := range oldHosts {
			if completed[old.Seq][hid] {
				oldV := varMap[old.Seq][hid]
				newV := nw.HostVars[strconv.FormatInt(hid, 10)]
				if !sameStringMap(oldV, newV) {
					return fmt.Errorf("第 %d 步的主机 %s 已完成，变量不可修改", i+1, h.hostLabel(hid))
				}
			}
		}
	}
	return nil
}

func (h *orchHandler) hostLabel(hostID int64) string {
	if hh, err := h.hostRepo.GetByID(hostID); err == nil && hh != nil {
		if hh.IP != "" {
			return hh.IP
		}
		return hh.Name
	}
	return fmt.Sprintf("#%d", hostID)
}

// hostsCover all 是否包含 required 的全部元素。
func hostsCover(all, required []int64) bool {
	set := make(map[int64]bool, len(all))
	for _, id := range all {
		set[id] = true
	}
	for _, id := range required {
		if !set[id] {
			return false
		}
	}
	return true
}

func sameStringMap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// syncRunSteps 让运行明细与编排定义对齐：新增的「步骤×主机」补 pending，
// 从定义里删掉的尾部新增步骤则清掉仍为 pending 的明细。已执行过的单元一律不动。
func (h *orchHandler) syncRunSteps(runID, orchID int64) {
	_, steps, _, err := h.repo.Get(orchID)
	if err != nil || len(steps) == 0 {
		return
	}
	existing, err := h.repo.RunSteps(runID)
	if err != nil {
		return
	}
	type cellKey struct {
		seq  int
		host int64
	}
	keep := make(map[cellKey]bool, len(existing))
	for _, st := range steps {
		var ids []int64
		_ = json.Unmarshal([]byte(st.HostScope), &ids)
		for _, hid := range deploy.DedupInt64(ids) {
			keep[cellKey{st.Seq, hid}] = true
		}
	}

	have := make(map[cellKey]bool, len(existing))
	delIDs := []int64{}
	for _, r := range existing {
		k := cellKey{r.Seq, r.HostID}
		if r.Status == "pending" && !keep[k] {
			delIDs = append(delIDs, r.RecID) // 尾部新增步骤被移除
			continue
		}
		have[k] = true
	}

	rows := []model.OrchestrationRunStep{}
	for _, st := range steps {
		var ids []int64
		_ = json.Unmarshal([]byte(st.HostScope), &ids)
		for _, hid := range deploy.DedupInt64(ids) {
			if have[cellKey{st.Seq, hid}] {
				continue
			}
			name, ip := "", ""
			if hh, herr := h.hostRepo.GetByID(hid); herr == nil && hh != nil {
				name, ip = hh.Name, hh.IP
			}
			rows = append(rows, model.OrchestrationRunStep{
				HostID: hid, HostName: name, HostIP: ip, Seq: st.Seq,
				TemplateID: st.TemplateID, TemplateName: st.TemplateName,
			})
		}
	}
	if len(rows) == 0 && len(delIDs) == 0 {
		return
	}
	if err := h.repo.SyncRunStepRows(runID, rows, delIDs); err != nil {
		fmt.Printf("orchestration: 同步运行明细失败 run=%d: %v\n", runID, err)
	}
}

func orSec(v int) int {
	if v <= 0 {
		return 30
	}
	return v
}

// mustJSONObj 序列化对象；nil 输出 "{}"（json.Marshal(nil map) 会得到 "null"，反序列化后为 nil map 导致赋值 panic）。
func mustJSONObj(m map[string]string) string {
	if m == nil {
		return "{}"
	}
	b, err := json.Marshal(m)
	if err != nil || string(b) == "null" {
		return "{}"
	}
	return string(b)
}

func (h *orchHandler) Delete(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	if id == 0 {
		resp.Fail(c, resp.CodeBadRequest, "无效 ID")
		return
	}
	if err := h.repo.Delete(id); err != nil {
		resp.ErrHTTP(c, 500, resp.CodeInternal, "删除编排失败")
		return
	}
	resp.OK(c, nil)
}

// ---------- 运行 ----------

// Run POST /api/orchestrations/:id/run：创建运行并异步执行（顺序串行各步骤，长任务）。
func (h *orchHandler) Run(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	runID, err := h.createRun(id)
	if err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return
	}
	go h.executeRun(id, runID)
	resp.OK(c, gin.H{"started": true, "run_id": runID})
}

// Rerun POST /api/orchestration/runs/:id/rerun：只重跑失败（及被连带跳过）的单元。
//
// 原地复用同一条运行记录：已成功的单元保持 success，引擎不会执行它们，
// 所以「已成功的自动跳过」是引擎的既有行为，不需要再复制一份运行记录。
func (h *orchHandler) Rerun(c *gin.Context) {
	runID, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	if runID <= 0 {
		resp.Fail(c, resp.CodeBadRequest, "无效的运行 ID")
		return
	}
	run, err := h.repo.GetRun(runID)
	if err != nil {
		resp.ErrHTTP(c, 500, resp.CodeInternal, "查询运行失败")
		return
	}
	if run == nil {
		resp.Fail(c, resp.CodeNotFound, "运行记录不存在")
		return
	}
	reset, seqs, err := h.repo.PrepareRerun(runID)
	if err != nil {
		resp.Fail(c, resp.CodeBadRequest, err.Error())
		return
	}
	// 同一 run 里新旧尝试的日志混在一起：按步骤写一条分界线，回溯时能一眼分开
	if h.logRepo != nil {
		rows := make([]model.OrchestrationRunLog, 0, len(seqs))
		for _, seq := range seqs {
			rows = append(rows, model.OrchestrationRunLog{Seq: seq, HostID: 0, HostIP: "",
				Text: "===== 继续执行（已成功步骤自动跳过）====="})
		}
		if _, err := h.logRepo.AppendRunLogs(runID, rows); err != nil {
			fmt.Printf("orchestration: 写重跑分界日志失败 run=%d: %v\n", runID, err)
		}
	}
	go h.executeRun(run.OrchestrationID, runID)
	resp.OK(c, gin.H{"started": true, "run_id": runID, "retry_cells": reset, "retry_steps": len(seqs)})
}

// createRun 同步创建运行记录（含 pending 步骤），返回 runID。
// 同步创建便于前端立即拿到 run_id 订阅 SSE 进度；真正的执行在 goroutine 中异步进行。
func (h *orchHandler) createRun(orchID int64) (int64, error) {
	o, stepsDef, svars, err := h.repo.Get(orchID)
	if err != nil || o == nil {
		return 0, fmt.Errorf("编排不存在")
	}
	if !o.Enabled {
		return 0, fmt.Errorf("编排已停用")
	}
	hasRun, herr := h.repo.HasRun(orchID)
	if herr != nil {
		return 0, fmt.Errorf("查询运行记录失败")
	}
	if hasRun {
		return 0, fmt.Errorf("该任务记录已执行过，不可重复执行")
	}
	if len(stepsDef) == 0 {
		return 0, fmt.Errorf("编排没有步骤")
	}
	override := map[int]map[int64]string{}
	for _, sv := range svars {
		if override[sv.Seq] == nil {
			override[sv.Seq] = map[int64]string{}
		}
		override[sv.Seq][sv.HostID] = sv.ParamsJSON
	}
	runRows := make([]model.OrchestrationRunStep, 0)
	distinctHosts := map[int64]bool{}
	for _, def := range stepsDef {
		var hostIDs []int64
		_ = json.Unmarshal([]byte(def.HostScope), &hostIDs)
		for _, hid := range deploy.DedupInt64(hostIDs) {
			hh, herr := h.hostRepo.GetByID(hid)
			name, ip := "", ""
			if herr == nil && hh != nil {
				name, ip = hh.Name, hh.IP
			}
			distinctHosts[hid] = true
			tplName := ""
			if t, terr := h.tplRepo.GetTemplate(def.TemplateID); terr == nil && t != nil {
				tplName = t.Name
			}
			runRows = append(runRows, model.OrchestrationRunStep{HostID: hid, HostName: name,
				HostIP: ip, Seq: def.Seq, TemplateID: def.TemplateID, TemplateName: tplName})
		}
	}
	if len(runRows) == 0 {
		return 0, fmt.Errorf("没有可执行的步骤（请为步骤选择主机）")
	}
	allIDs := make([]int64, 0, len(distinctHosts))
	for hid := range distinctHosts {
		allIDs = append(allIDs, hid)
	}
	tidsJSON, _ := json.Marshal(allIDs)
	run := &model.OrchestrationRun{OrchestrationID: orchID, Name: o.Name, ExecMode: "by_step",
		TotalHosts: len(distinctHosts), TriggerType: "manual", HostIDs: string(tidsJSON)}
	runID, err := h.repo.CreateRun(run, runRows)
	if err != nil {
		return 0, fmt.Errorf("创建运行失败: %v", err)
	}
	return runID, nil
}

// ---------- 运行明细（RunsDetail 见 orchestration_sse.go，与运行详情/抽屉同域） ----------
