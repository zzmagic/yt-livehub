package supervisor

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"reflect"
	"sync"
	"time"

	"yt-livehub/protocol"
	"yt-livehub/protocol/douyin"
	"yt-livehub/stream-agent/ffmpeg"
)

// Options 配置推流看护状态机的时序与容错参数。
type Options struct {
	FFmpegPath              string
	StableThreshold         time.Duration // 认为推流已稳定进入 streaming 的最短时长（默认 5s）
	ResetBackoffAfter       time.Duration // 持续稳定满该时长后重置退避与快速失败计数（默认 60s）
	StallTimeout            time.Duration // -progress 无推进超过该时长视为卡死强杀（默认 30s）
	FastFailWindow          time.Duration // 启动后在此时间内退出计一次快速失败（默认 10s）
	MaxFastFails            int           // 连续快速失败达此次数转入 error 停止空转（默认 5）
	BaseBackoff             time.Duration // 初始退避间隔（默认 3s）
	MaxBackoff              time.Duration // 最大退避间隔（默认 60s）
	StopGracePeriod         time.Duration // 停止进程组优雅等待时长（默认 5s）
	WatchdogInterval        time.Duration // 看门狗检查周期（默认 1s）
	DouyinParser            DouyinParser  // 可选注入的抖音解析器（默认使用 douyin.NewParser）
	DouyinCheckInterval     time.Duration // 抖音垫播期间检测重新开播的间隔（默认 60s）
	DouyinRateLimitCooldown time.Duration // 触发 403/429/444 限流时的冷却时间（默认 15m）
	RecordSegmentSeconds    int           // 抖音边推边录切片时长（默认 3600s = 1 小时）
	RecordPruneInterval     time.Duration // 清理旧切片周期（默认 30s）
	MinRecordSegmentAge     time.Duration // 下播时优先选最新切片的最短时长（默认 10m）
}

func (o Options) withDefaults() Options {
	if o.StableThreshold <= 0 {
		o.StableThreshold = 5 * time.Second
	}
	if o.ResetBackoffAfter <= 0 {
		o.ResetBackoffAfter = 60 * time.Second
	}
	if o.StallTimeout <= 0 {
		o.StallTimeout = 30 * time.Second
	}
	if o.FastFailWindow <= 0 {
		o.FastFailWindow = 10 * time.Second
	}
	if o.MaxFastFails <= 0 {
		o.MaxFastFails = 5
	}
	if o.BaseBackoff <= 0 {
		o.BaseBackoff = 3 * time.Second
	}
	if o.MaxBackoff <= 0 {
		o.MaxBackoff = 60 * time.Second
	}
	if o.StopGracePeriod <= 0 {
		o.StopGracePeriod = 5 * time.Second
	}
	if o.WatchdogInterval <= 0 {
		o.WatchdogInterval = time.Second
	}
	return o
}

// TaskSupervisor 负责单路推流任务的完整生命周期、状态机、卡死看门狗与退避重连。
type TaskSupervisor struct {
	opts   Options
	logger *slog.Logger

	mu             sync.Mutex
	spec           protocol.TaskSpec
	status         protocol.TaskStatus
	loopCancel     context.CancelFunc
	loopDone       chan struct{}
	activeProc     *ffmpeg.Process
	manualStop     bool
	running        bool
}

// NewTaskSupervisor 创建单个推流任务的看护器。
func NewTaskSupervisor(taskID string, opts Options, logger *slog.Logger) *TaskSupervisor {
	if logger == nil {
		logger = slog.Default()
	}
	return &TaskSupervisor{
		opts:   opts.withDefaults(),
		logger: logger.With("task_id", taskID),
		status: protocol.TaskStatus{
			TaskID:    taskID,
			State:     protocol.TaskStateIdle,
			UpdatedAt: time.Now(),
		},
	}
}

// Start 启动或按新参数重启推流任务。若已在运行且参数完全一致，直接幂等返回。
func (s *TaskSupervisor) Start(spec protocol.TaskSpec) (protocol.TaskStatus, error) {
	if spec.SourceType == protocol.SourceTypeDouyin {
		if _, err := douyin.ExtractRoomID(spec.SourcePath); err != nil {
			s.enterErrorState(err.Error(), "")
			return s.Status(), err
		}
		if spec.RTMPURL == "" || spec.StreamKey == "" {
			err := fmt.Errorf("rtmp_url and stream_key are required")
			s.enterErrorState(err.Error(), "")
			return s.Status(), err
		}
	} else if _, err := ffmpeg.BuildArgs(spec); err != nil {
		s.mu.Lock()
		s.status.State = protocol.TaskStateError
		s.status.LastError = err.Error()
		s.status.UpdatedAt = time.Now()
		st := s.snapshotLocked()
		s.mu.Unlock()
		return st, err
	}

	s.mu.Lock()
	if s.running && reflect.DeepEqual(s.spec, spec) {
		st := s.snapshotLocked()
		s.mu.Unlock()
		return st, nil
	}
	needStopFirst := s.running
	s.mu.Unlock()

	if needStopFirst {
		s.Stop()
	}

	// 启动前直接用 os.Stat 校验本地片源，避免启动后进入无意义重试。
	if spec.SourceType != protocol.SourceTypeDouyin {
		if err := ffmpeg.ValidateLocalSource(spec); err != nil {
			s.mu.Lock()
			s.spec = spec
			s.status.State = protocol.TaskStateError
			s.status.PID = 0
			s.status.LastError = err.Error()
			s.status.UpdatedAt = time.Now()
			st := s.snapshotLocked()
			s.mu.Unlock()
			s.logger.Warn("source pre-check failed", "error", err)
			return st, err
		}
	}

	baseCtx, baseCancel := context.WithCancel(context.Background())
	runCtx := baseCtx
	var deadlineCancel context.CancelFunc
	if spec.MaxDurationSec > 0 {
		runCtx, deadlineCancel = context.WithTimeout(baseCtx, time.Duration(spec.MaxDurationSec)*time.Second)
	}
	done := make(chan struct{})

	s.mu.Lock()
	s.spec = spec
	s.manualStop = false
	s.running = true
	s.loopCancel = func() {
		if deadlineCancel != nil {
			deadlineCancel()
		}
		baseCancel()
	}
	s.loopDone = done
	s.status = protocol.TaskStatus{
		TaskID:           spec.TaskID,
		State:            protocol.TaskStateStarting,
		LatestRecordPath: s.status.LatestRecordPath,
		UpdatedAt:        time.Now(),
	}
	st := s.snapshotLocked()
	s.mu.Unlock()

	if spec.SourceType == protocol.SourceTypeDouyin {
		go func() {
			if deadlineCancel != nil {
				defer deadlineCancel()
			}
			s.runDouyinLoop(runCtx, done, spec)
		}()
	} else {
		go func() {
			if deadlineCancel != nil {
				defer deadlineCancel()
			}
			s.runLoop(runCtx, done, spec)
		}()
	}
	return st, nil
}

// Stop 主动停止推流任务并等待进程彻底退出，绝不触发重连。
func (s *TaskSupervisor) Stop() protocol.TaskStatus {
	s.mu.Lock()
	if !s.running {
		if s.status.State != protocol.TaskStateIdle {
			s.status.State = protocol.TaskStateIdle
			s.status.PID = 0
			s.status.UpdatedAt = time.Now()
		}
		st := s.snapshotLocked()
		s.mu.Unlock()
		return st
	}

	s.manualStop = true
	s.status.State = protocol.TaskStateStopping
	s.status.UpdatedAt = time.Now()
	cancel := s.loopCancel
	proc := s.activeProc
	done := s.loopDone
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if proc != nil {
		_ = proc.Stop(s.opts.StopGracePeriod)
	}
	if done != nil {
		<-done
	}

	return s.Status()
}

// Status 返回任务实时状态快照。
func (s *TaskSupervisor) Status() protocol.TaskStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshotLocked()
}

func (s *TaskSupervisor) snapshotLocked() protocol.TaskStatus {
	st := s.status
	if st.StartedAt != nil && (st.State == protocol.TaskStateStreaming || st.State == protocol.TaskStateStarting || st.State == protocol.TaskStateFallback) {
		st.UptimeSec = int64(time.Since(*st.StartedAt).Seconds())
		if st.UptimeSec < 0 {
			st.UptimeSec = 0
		}
	}
	return st
}

func (s *TaskSupervisor) runLoop(ctx context.Context, done chan struct{}, spec protocol.TaskSpec) {
	defer func() {
		s.mu.Lock()
		s.finishLoopLocked(ctx, spec)
		s.mu.Unlock()
		close(done)
	}()

	backoffStep := 0
	consecutiveFastFails := 0

	for {
		if ctx.Err() != nil {
			return
		}

		s.mu.Lock()
		if s.manualStop {
			s.mu.Unlock()
			return
		}
		now := time.Now()
		s.status.State = protocol.TaskStateStarting
		s.status.StartedAt = &now
		s.status.BitrateKbps = 0
		s.status.FPS = 0
		s.status.Speed = ""
		s.status.UpdatedAt = now
		s.mu.Unlock()

		// 跟踪单次推流进程的进度推进（供看门狗与稳定态判定使用）。
		var (
			progMu          sync.Mutex
			lastOutTimeUS   int64 = -1
			lastTotalSize   int64 = -1
			lastProgressAt        = time.Now()
			receivedAdvance       = false
		)

		proc, err := ffmpeg.Start(ctx, s.opts.FFmpegPath, spec, func(p ffmpeg.Progress) {
			now := time.Now()
			advanced := false
			progMu.Lock()
			if p.OutTimeUS > lastOutTimeUS || p.TotalSize > lastTotalSize {
				lastOutTimeUS = p.OutTimeUS
				lastTotalSize = p.TotalSize
				lastProgressAt = now
				receivedAdvance = true
				advanced = true
			}
			progMu.Unlock()

			s.mu.Lock()
			if !s.manualStop {
				s.status.BitrateKbps = p.BitrateKbps
				s.status.FPS = p.FPS
				s.status.Speed = p.Speed
				if advanced && s.status.State == protocol.TaskStateStarting {
					s.status.State = protocol.TaskStateStreaming
					s.status.LastError = ""
				}
				s.status.UpdatedAt = now
			}
			s.mu.Unlock()
		})

		if err != nil {
			s.logger.Error("failed to start ffmpeg", "error", err)
			if s.isManualStop() || ctx.Err() != nil {
				return
			}
			consecutiveFastFails++
			if consecutiveFastFails >= s.opts.MaxFastFails {
				s.enterErrorState(fmt.Sprintf("failed to start ffmpeg %d times: %v", consecutiveFastFails, err), "")
				return
			}
			if !s.waitBackoff(ctx, backoffStep, err.Error(), "") {
				return
			}
			backoffStep++
			continue
		}

		startAt := time.Now()
		s.mu.Lock()
		s.activeProc = proc
		s.status.PID = proc.PID()
		s.status.UpdatedAt = startAt
		s.mu.Unlock()

		s.logger.Info("ffmpeg started",
			"pid", proc.PID(),
			"source_type", spec.SourceType,
			"target", protocol.MaskRTMPTarget(spec.RTMPURL, spec.StreamKey),
		)

		stalledReason := s.monitorProcess(ctx, proc, startAt, &progMu, &lastProgressAt, &receivedAdvance)
		waitErr := proc.Wait()
		runDuration := time.Since(startAt)

		s.mu.Lock()
		s.activeProc = nil
		s.status.PID = 0
		s.mu.Unlock()

		if s.isManualStop() || ctx.Err() != nil {
			s.logger.Info("ffmpeg stopped manually", "run_duration", runDuration.Round(time.Millisecond))
			return
		}

		recentLogs := proc.RecentLogs()
		errSummary := stalledReason
		if errSummary == "" {
			if lastLine := proc.LastErrorLine(); lastLine != "" {
				errSummary = lastLine
			} else if waitErr != nil {
				errSummary = waitErr.Error()
			} else {
				errSummary = "ffmpeg exited unexpectedly (code 0)"
			}
		}

		// 若稳定推流时间达到阈值，重置退避阶数与快速失败计数。
		if runDuration >= s.opts.ResetBackoffAfter {
			backoffStep = 0
			consecutiveFastFails = 0
		}

		// 启动后短时间内异常退出，计入快速失败熔断。
		if runDuration < s.opts.FastFailWindow && stalledReason == "" {
			consecutiveFastFails++
		} else {
			consecutiveFastFails = 0
		}

		s.logger.Warn("ffmpeg exited abnormally",
			"run_duration", runDuration.Round(time.Millisecond),
			"fast_fails", consecutiveFastFails,
			"reason", errSummary,
		)

		if consecutiveFastFails >= s.opts.MaxFastFails {
			s.enterErrorState(
				fmt.Sprintf("aborted after %d consecutive fast failures: %s", consecutiveFastFails, errSummary),
				recentLogs,
			)
			return
		}

		if !s.waitBackoff(ctx, backoffStep, errSummary, recentLogs) {
			return
		}
		backoffStep++
	}
}

func (s *TaskSupervisor) monitorProcess(
	ctx context.Context,
	proc *ffmpeg.Process,
	startAt time.Time,
	progMu *sync.Mutex,
	lastProgressAt *time.Time,
	receivedAdvance *bool,
) string {
	ticker := time.NewTicker(s.opts.WatchdogInterval)
	defer ticker.Stop()

	for {
		select {
		case <-proc.Done():
			return ""
		case <-ctx.Done():
			_ = proc.Stop(s.opts.StopGracePeriod)
			return ""
		case now := <-ticker.C:
			// 启动超过 StableThreshold 仍存活，即视为进入 streaming（兼容无 progress 输出的 mock 或极端流）。
			if now.Sub(startAt) >= s.opts.StableThreshold {
				s.mu.Lock()
				if !s.manualStop && s.status.State == protocol.TaskStateStarting {
					s.status.State = protocol.TaskStateStreaming
					s.status.LastError = ""
					s.status.UpdatedAt = now
				}
				s.mu.Unlock()
			}

			// 看门狗：已进入推流或启动超过 StallTimeout 且无任何进度推进 -> 强杀重连。
			progMu.Lock()
			stalledFor := now.Sub(*lastProgressAt)
			hasProgress := *receivedAdvance
			progMu.Unlock()

			if stalledFor >= s.opts.StallTimeout && (hasProgress || now.Sub(startAt) >= s.opts.StallTimeout) {
				reason := fmt.Sprintf("stream stalled: no progress for %s", s.opts.StallTimeout.Round(time.Second))
				s.logger.Warn("watchdog killing stalled ffmpeg", "pid", proc.PID(), "stalled_for", stalledFor.Round(time.Second))
				_ = proc.Stop(s.opts.StopGracePeriod)
				return reason
			}
		}
	}
}

func (s *TaskSupervisor) waitBackoff(ctx context.Context, step int, errSummary, recentLogs string) bool {
	delay := s.calcBackoff(step)

	s.mu.Lock()
	if s.manualStop {
		s.mu.Unlock()
		return false
	}
	s.status.State = protocol.TaskStateReconnecting
	s.status.ReconnectCount++
	s.status.LastError = errSummary
	s.status.RecentLogs = recentLogs
	s.status.BitrateKbps = 0
	s.status.FPS = 0
	s.status.Speed = ""
	s.status.StartedAt = nil
	s.status.UptimeSec = 0
	s.status.UpdatedAt = time.Now()
	rc := s.status.ReconnectCount
	s.mu.Unlock()

	s.logger.Info("scheduling reconnect", "reconnect_count", rc, "delay", delay.Round(time.Millisecond))

	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return !s.isManualStop()
	}
}

func (s *TaskSupervisor) calcBackoff(step int) time.Duration {
	if step < 0 {
		step = 0
	}
	if step > 10 {
		step = 10
	}
	d := s.opts.BaseBackoff << uint(step)
	if d > s.opts.MaxBackoff || d <= 0 {
		d = s.opts.MaxBackoff
	}
	// ±20% 随机抖动，避免多路任务同步惊群重连。
	jitterFactor := 0.8 + rand.Float64()*0.4
	return time.Duration(float64(d) * jitterFactor)
}

func (s *TaskSupervisor) enterErrorState(errMsg, recentLogs string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.manualStop {
		return
	}
	s.status.State = protocol.TaskStateError
	s.status.PID = 0
	s.status.LastError = errMsg
	if recentLogs != "" {
		s.status.RecentLogs = recentLogs
	}
	s.status.BitrateKbps = 0
	s.status.FPS = 0
	s.status.Speed = ""
	s.status.StartedAt = nil
	s.status.UptimeSec = 0
	s.status.UpdatedAt = time.Now()
}

func (s *TaskSupervisor) isManualStop() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.manualStop
}

// finishLoopLocked 在任务主循环结束时统一收尾（区分手动停止与最大时长到期自动下播）。
func (s *TaskSupervisor) finishLoopLocked(ctx context.Context, spec protocol.TaskSpec) {
	s.running = false
	s.activeProc = nil
	s.loopCancel = nil
	if s.manualStop {
		s.status.State = protocol.TaskStateIdle
		s.status.Mode = ""
		s.status.PID = 0
		s.status.BitrateKbps = 0
		s.status.FPS = 0
		s.status.Speed = ""
		s.status.UptimeSec = 0
		s.status.StartedAt = nil
		s.status.UpdatedAt = time.Now()
		return
	}
	if spec.MaxDurationSec > 0 && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		reason := fmt.Sprintf("已达到设定的最大播放时长（%s），自动停止推流下播", formatMaxDurationCN(spec.MaxDurationSec))
		s.logger.Info("task reached max duration, stopping cleanly", "max_duration_sec", spec.MaxDurationSec)
		s.status.State = protocol.TaskStateIdle
		s.status.Mode = "max_duration_stopped"
		s.status.PID = 0
		s.status.BitrateKbps = 0
		s.status.FPS = 0
		s.status.Speed = ""
		s.status.UptimeSec = 0
		s.status.StartedAt = nil
		s.status.LastError = reason
		s.status.UpdatedAt = time.Now()
	}
}

func formatMaxDurationCN(sec int) string {
	if sec < 60 {
		return fmt.Sprintf("%d秒", sec)
	}
	h := sec / 3600
	m := (sec % 3600) / 60
	if h > 0 && m > 0 {
		return fmt.Sprintf("%d小时%d分钟", h, m)
	}
	if h > 0 {
		return fmt.Sprintf("%d小时", h)
	}
	return fmt.Sprintf("%d分钟", m)
}
