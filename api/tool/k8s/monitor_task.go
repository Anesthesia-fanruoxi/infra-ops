package k8s

import (
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

type monitorInstallStep struct {
	Key, Label, Status string
}

type monitorInstallTaskState struct {
	ClusterID  int64
	Status     string
	Phase      string
	Message    string
	Error      string
	Plan       []string
	Steps      []monitorInstallStep
	StartedAt  int64
	FinishedAt int64
}

type monitorInstallTaskStore struct {
	mu       sync.Mutex
	tasks    map[int64]*monitorInstallTaskState
	watchers map[int64]map[chan struct{}]struct{}
}

var monitorInstallTasks = &monitorInstallTaskStore{
	tasks:    map[int64]*monitorInstallTaskState{},
	watchers: map[int64]map[chan struct{}]struct{}{},
}

func (s *monitorInstallTaskStore) begin(id int64, steps []monitorInstallStep) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t := s.tasks[id]; t != nil && t.Status == "running" {
		return errors.New("该集群已有监控套件安装任务在后台执行，请等待完成")
	}
	ordered := append([]monitorInstallStep(nil), steps...)
	for i := range ordered {
		if ordered[i].Status == "" {
			ordered[i].Status = "pending"
		}
	}
	phase := "prepare"
	if len(ordered) > 0 {
		ordered[0].Status = "running"
		phase = ordered[0].Key
	}
	s.tasks[id] = &monitorInstallTaskState{
		ClusterID: id,
		Status:    "running",
		Phase:     phase,
		Message:   "安装任务已提交，正在准备部署…",
		Steps:     ordered,
		StartedAt: time.Now().Unix(),
	}
	return nil
}

func (s *monitorInstallTaskStore) update(id int64, phase, message string) {
	s.mu.Lock()
	if t := s.tasks[id]; t != nil && t.Status == "running" {
		t.Phase, t.Message = phase, message
		active := false
		for i := range t.Steps {
			if t.Steps[i].Key == phase {
				for j := 0; j < i; j++ {
					if t.Steps[j].Status != "skipped" {
						t.Steps[j].Status = "done"
					}
				}
				t.Steps[i].Status = "running"
				active = true
				break
			}
		}
		if !active && len(t.Steps) > 0 && t.Steps[0].Status == "pending" {
			t.Steps[0].Status = "running"
		}
	}
	s.mu.Unlock()
	s.notify(id)
}

func (s *monitorInstallTaskStore) finish(id int64, plan []string, err error) {
	s.mu.Lock()
	if t := s.tasks[id]; t != nil {
		t.FinishedAt = time.Now().Unix()
		t.Plan = append([]string(nil), plan...)
		if err != nil {
			t.Status = "failed"
			t.Phase = "failed"
			t.Message = "后台安装任务失败"
			t.Error = err.Error()
			marked := false
			for i := range t.Steps {
				if t.Steps[i].Status == "running" {
					t.Steps[i].Status = "failed"
					marked = true
					break
				}
			}
			if !marked && len(t.Steps) > 0 {
				t.Steps[len(t.Steps)-1].Status = "failed"
			}
		} else {
			t.Status = "succeeded"
			t.Phase = "done"
			t.Message = "监控套件已提交，等待组件就绪与首批采样"
			for i := range t.Steps {
				if t.Steps[i].Status != "skipped" {
					t.Steps[i].Status = "done"
				}
			}
		}
	}
	s.mu.Unlock()
	s.notify(id)
}

func (s *monitorInstallTaskStore) view(id int64) object {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tasks[id]
	if t == nil {
		return nil
	}
	var plan []string
	if len(t.Plan) > 0 {
		plan = append([]string(nil), t.Plan...)
	}
	steps := make([]object, 0, len(t.Steps))
	for _, step := range t.Steps {
		steps = append(steps, object{"key": step.Key, "label": step.Label, "status": step.Status})
	}
	return object{
		"clusterId":  t.ClusterID,
		"status":     t.Status,
		"phase":      t.Phase,
		"message":    t.Message,
		"error":      t.Error,
		"plan":       plan,
		"steps":      steps,
		"startedAt":  t.StartedAt,
		"finishedAt": t.FinishedAt,
	}
}

func (s *monitorInstallTaskStore) watch(id int64) (<-chan struct{}, func()) {
	if id <= 0 {
		return nil, func() {}
	}
	ch := make(chan struct{}, 1)
	s.mu.Lock()
	if s.watchers[id] == nil {
		s.watchers[id] = map[chan struct{}]struct{}{}
	}
	s.watchers[id][ch] = struct{}{}
	s.mu.Unlock()
	return ch, func() {
		s.mu.Lock()
		delete(s.watchers[id], ch)
		if len(s.watchers[id]) == 0 {
			delete(s.watchers, id)
		}
		s.mu.Unlock()
	}
}

func (s *monitorInstallTaskStore) notify(id int64) {
	s.mu.Lock()
	watchers := make([]chan struct{}, 0, len(s.watchers[id]))
	for ch := range s.watchers[id] {
		watchers = append(watchers, ch)
	}
	s.mu.Unlock()
	for _, ch := range watchers {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (h handler) monitorInstallStatus(c *gin.Context) (any, error) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		return nil, errors.New("无效的集群 ID")
	}
	return monitorInstallTasks.view(id), nil
}
