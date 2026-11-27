package supervisor

import (
	"log/slog"
	"sort"
	"sync"

	"yt-livehub/protocol"
)

// Manager 管理同一 VPS 节点上的全部推流任务看护器。
type Manager struct {
	opts   Options
	logger *slog.Logger

	mu    sync.RWMutex
	tasks map[string]*TaskSupervisor
}

// NewManager 创建多任务容器。
func NewManager(opts Options, logger *slog.Logger) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	return &Manager{
		opts:   opts.withDefaults(),
		logger: logger,
		tasks:  make(map[string]*TaskSupervisor),
	}
}

// StartTask 启动或按新参数重推指定任务。
func (m *Manager) StartTask(spec protocol.TaskSpec) (protocol.TaskStatus, error) {
	m.mu.Lock()
	sup, ok := m.tasks[spec.TaskID]
	if !ok {
		sup = NewTaskSupervisor(spec.TaskID, m.opts, m.logger)
		m.tasks[spec.TaskID] = sup
	}
	m.mu.Unlock()

	return sup.Start(spec)
}

// StopTask 停止指定任务；若任务不存在则幂等返回 idle 状态。
func (m *Manager) StopTask(taskID string) protocol.TaskStatus {
	m.mu.RLock()
	sup, ok := m.tasks[taskID]
	m.mu.RUnlock()

	if !ok {
		return protocol.TaskStatus{
			TaskID: taskID,
			State:  protocol.TaskStateIdle,
		}
	}
	st := sup.Stop()
	// 停止后的任务从运行表中清理，避免长期积累无用历史对象，也能配合 livehub 双向对账。
	m.mu.Lock()
	if cur, exists := m.tasks[taskID]; exists && cur == sup && cur.Status().State == protocol.TaskStateIdle {
		delete(m.tasks, taskID)
	}
	m.mu.Unlock()
	return st
}

// GetTask 获取单个任务实时状态。
func (m *Manager) GetTask(taskID string) (protocol.TaskStatus, bool) {
	m.mu.RLock()
	sup, ok := m.tasks[taskID]
	m.mu.RUnlock()
	if !ok {
		return protocol.TaskStatus{}, false
	}
	return sup.Status(), true
}

// ListTasks 返回当前节点全部受管任务的状态列表（按 TaskID 排序）。
func (m *Manager) ListTasks() []protocol.TaskStatus {
	m.mu.RLock()
	sups := make([]*TaskSupervisor, 0, len(m.tasks))
	for _, sup := range m.tasks {
		sups = append(sups, sup)
	}
	m.mu.RUnlock()

	res := make([]protocol.TaskStatus, 0, len(sups))
	for _, sup := range sups {
		res = append(res, sup.Status())
	}
	sort.Slice(res, func(i, j int) bool {
		return res[i].TaskID < res[j].TaskID
	})
	return res
}

// ActiveCount 返回当前活跃任务数量。
func (m *Manager) ActiveCount() int {
	count := 0
	for _, st := range m.ListTasks() {
		if st.State.IsActive() {
			count++
		}
	}
	return count
}

// StopAll 在 stream-agent 退出时并行停止所有受管 FFmpeg 进程组。
func (m *Manager) StopAll() {
	m.mu.Lock()
	sups := make([]*TaskSupervisor, 0, len(m.tasks))
	for _, sup := range m.tasks {
		sups = append(sups, sup)
	}
	m.tasks = make(map[string]*TaskSupervisor)
	m.mu.Unlock()

	var wg sync.WaitGroup
	for _, sup := range sups {
		wg.Add(1)
		go func(s *TaskSupervisor) {
			defer wg.Done()
			s.Stop()
		}(sup)
	}
	wg.Wait()
}
