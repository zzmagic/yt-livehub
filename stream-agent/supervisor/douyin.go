package supervisor

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"yt-livehub/protocol"
	"yt-livehub/protocol/douyin"
	"yt-livehub/stream-agent/ffmpeg"
)

// DouyinParser 抽象抖音直播间解析器，生产使用 *douyin.Parser，单测可注入 Mock。
type DouyinParser interface {
	Parse(ctx context.Context, roomURL, userCookie, preferredQuality string) (douyin.LiveInfo, error)
}

// runDouyinLoop 执行抖音转播完整闭环：
// VPS 端解析 -> 直播中用 tee 边推 YouTube 边滚动录最新 1 小时 -> 下播按策略停止或自动切录播/指定视频垫播 -> 垫播期间可选自动检测重开播并切回。
func (s *TaskSupervisor) runDouyinLoop(ctx context.Context, done chan struct{}, spec protocol.TaskSpec) {
	defer func() {
		s.mu.Lock()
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
		}
		s.mu.Unlock()
		close(done)
	}()

	parser := s.opts.DouyinParser
	if parser == nil {
		parser = douyin.NewParser()
	}

	offlineAction := protocol.NormalizeOfflineAction(spec.DouyinOfflineAction)
	checkInterval := time.Duration(spec.DouyinCheckIntervalSec) * time.Second
	if checkInterval <= 0 {
		checkInterval = s.opts.DouyinCheckInterval
	}
	if checkInterval <= 0 {
		checkInterval = 60 * time.Second
	}
	rateLimitCooldown := s.opts.DouyinRateLimitCooldown
	if rateLimitCooldown <= 0 {
		rateLimitCooldown = 15 * time.Minute
	}

	recordDir := strings.TrimSpace(spec.RecordOutputDir)
	if recordDir == "" {
		recordDir = ffmpeg.DefaultRecordDir
	}
	finalReplayPath := ffmpeg.ReplayFilename(recordDir, spec.TaskID)

	// 若历史录播文件已存在，预填 LatestRecordPath。
	if info, err := os.Stat(finalReplayPath); err == nil && !info.IsDir() && info.Size() > 0 {
		s.mu.Lock()
		s.status.LatestRecordPath = finalReplayPath
		s.mu.Unlock()
	} else if spec.ExistingRecordPath != "" {
		if info, err := os.Stat(spec.ExistingRecordPath); err == nil && !info.IsDir() && info.Size() > 0 {
			s.mu.Lock()
			s.status.LatestRecordPath = spec.ExistingRecordPath
			s.mu.Unlock()
		}
	}

	backoffStep := 0
	consecutiveFastFails := 0

	for {
		if ctx.Err() != nil || s.isManualStop() {
			return
		}

		// 1. 解析抖音直播间当前开播状态与最新流地址。
		info, err := parser.Parse(ctx, spec.SourcePath, spec.DouyinCookie, spec.DouyinQuality)
		if err != nil {
			if ctx.Err() != nil || s.isManualStop() {
				return
			}
			delay := s.calcBackoff(backoffStep)
			if douyin.IsRateLimited(err) {
				delay = rateLimitCooldown
			} else if delay < 15*time.Second && s.opts.DouyinCheckInterval >= 5*time.Second {
				delay = 15 * time.Second
			}
			s.logger.Warn("douyin parse failed", "error", err, "delay", delay.Round(time.Second))
			s.mu.Lock()
			s.status.State = protocol.TaskStateWaiting
			s.status.Mode = ""
			s.status.LastError = err.Error()
			s.status.UpdatedAt = time.Now()
			s.mu.Unlock()
			if !sleepCtx(ctx, delay) {
				return
			}
			backoffStep++
			continue
		}

		s.mu.Lock()
		if info.AnchorName != "" {
			s.status.AnchorName = info.AnchorName
		}
		if info.RoomTitle != "" {
			s.status.RoomTitle = info.RoomTitle
		}
		s.mu.Unlock()

		// 2. 主播正在直播 -> 边推 YouTube 边滚动录播（1 小时）。
		if info.IsLive && info.StreamURL != "" {
			switchedOffline, fatal := s.streamDouyinLive(ctx, spec, info, parser, recordDir, finalReplayPath, &backoffStep, &consecutiveFastFails)
			if fatal || ctx.Err() != nil || s.isManualStop() {
				return
			}
			if !switchedOffline {
				// 仍在线仅发生网络波动/流地址过期，继续外层循环重新解析最新流地址并推流。
				continue
			}
		}

		// 3. 主播未开播或刚下播 -> 按下播策略执行（stop / replay / video）。
		switch offlineAction {
		case protocol.OfflineActionStop:
			s.finishOfflineStopped("抖音主播未开播或已下播，任务已自动停止")
			return

		case protocol.OfflineActionReplay:
			replayPath := s.resolveLatestReplayPath(finalReplayPath, spec.ExistingRecordPath)
			if replayPath == "" {
				s.finishOfflineStopped("抖音主播未开播且暂无可用录播视频，任务已自动停止")
				return
			}
			if !s.runFallbackVideo(ctx, spec, replayPath, "fallback_replay", parser, checkInterval, rateLimitCooldown) {
				return
			}
			// 返回 true 表示检测到主播重新开播，立即回到外层循环切回抖音实时转播！
			backoffStep = 0
			consecutiveFastFails = 0

		case protocol.OfflineActionVideo:
			fallbackPath := strings.TrimSpace(spec.DouyinFallbackVideo)
			if fallbackPath == "" {
				s.enterErrorState("下播策略已设为使用指定 VPS 视频，但未配置视频路径", "")
				return
			}
			if info, statErr := os.Stat(fallbackPath); statErr != nil || info.IsDir() {
				s.enterErrorState("指定的下播垫播视频不存在或不可读: "+fallbackPath, "")
				return
			}
			if !s.runFallbackVideo(ctx, spec, fallbackPath, "fallback_video", parser, checkInterval, rateLimitCooldown) {
				return
			}
			backoffStep = 0
			consecutiveFastFails = 0
		}
	}
}

// streamDouyinLive 执行单次抖音实时转播；返回 switchedOffline=true 表示复核确认主播已下播。
func (s *TaskSupervisor) streamDouyinLive(
	ctx context.Context,
	spec protocol.TaskSpec,
	info douyin.LiveInfo,
	parser DouyinParser,
	recordDir, finalReplayPath string,
	backoffStep *int,
	consecutiveFastFails *int,
) (switchedOffline bool, fatal bool) {
	now := time.Now()
	s.mu.Lock()
	s.status.State = protocol.TaskStateStarting
	s.status.Mode = "live"
	s.status.StartedAt = &now
	s.status.BitrateKbps = 0
	s.status.FPS = 0
	s.status.Speed = ""
	s.status.UpdatedAt = now
	s.mu.Unlock()

	var (
		segDir      string
		segPattern  string
		pruneCancel context.CancelFunc
	)
	if spec.DouyinRecordEnabled {
		segDir = ffmpeg.SegmentTempDir(recordDir, spec.TaskID)
		_ = os.RemoveAll(segDir)
		if err := os.MkdirAll(segDir, 0o755); err != nil {
			s.logger.Warn("prepare segment temp dir failed, continuing without recording", "error", err)
			segDir = ""
		} else {
			segPattern = filepath.Join(segDir, "seg_%03d.flv")
			var pruneCtx context.Context
			pruneCtx, pruneCancel = context.WithCancel(ctx)
			pruneInterval := s.opts.RecordPruneInterval
			if pruneInterval <= 0 {
				pruneInterval = 30 * time.Second
			}
			go func() {
				tk := time.NewTicker(pruneInterval)
				defer tk.Stop()
				for {
					select {
					case <-pruneCtx.Done():
						return
					case <-tk.C:
						ffmpeg.PruneOldSegments(segDir, ffmpeg.MaxRetainedLiveSegments)
					}
				}
			}()
		}
	}

	finalizeRec := func() {
		if pruneCancel != nil {
			pruneCancel()
		}
		if segDir == "" {
			return
		}
		saved, err := ffmpeg.FinalizeRecording(segDir, finalReplayPath, s.opts.MinRecordSegmentAge)
		if err != nil {
			s.logger.Warn("finalize douyin recording failed", "error", err)
			return
		}
		if saved != "" {
			s.mu.Lock()
			s.status.LatestRecordPath = saved
			s.mu.Unlock()
			s.logger.Info("saved latest douyin replay video", "path", saved)
		}
	}

	args, err := ffmpeg.BuildDouyinLiveArgs(spec, info.StreamURL, segPattern, s.opts.RecordSegmentSeconds)
	if err != nil {
		finalizeRec()
		s.enterErrorState(err.Error(), "")
		return false, true
	}

	var (
		progMu          sync.Mutex
		lastOutTimeUS   int64 = -1
		lastTotalSize   int64 = -1
		lastProgressAt        = time.Now()
		receivedAdvance       = false
	)

	proc, err := ffmpeg.StartWithArgs(ctx, s.opts.FFmpegPath, args, spec.StreamKey, func(p ffmpeg.Progress) {
		tNow := time.Now()
		advanced := false
		progMu.Lock()
		if p.OutTimeUS > lastOutTimeUS || p.TotalSize > lastTotalSize {
			lastOutTimeUS = p.OutTimeUS
			lastTotalSize = p.TotalSize
			lastProgressAt = tNow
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
			s.status.UpdatedAt = tNow
		}
		s.mu.Unlock()
	})
	if err != nil {
		finalizeRec()
		if s.isManualStop() || ctx.Err() != nil {
			return false, true
		}
		*consecutiveFastFails++
		if *consecutiveFastFails >= s.opts.MaxFastFails {
			s.enterErrorState(fmt.Sprintf("failed to start douyin relay %d times: %v", *consecutiveFastFails, err), "")
			return false, true
		}
		if !s.waitBackoff(ctx, *backoffStep, err.Error(), "") {
			return false, true
		}
		*backoffStep++
		return false, false
	}

	startAt := time.Now()
	s.mu.Lock()
	s.activeProc = proc
	s.status.PID = proc.PID()
	s.status.UpdatedAt = startAt
	s.mu.Unlock()

	s.logger.Info("douyin live relay started",
		"pid", proc.PID(),
		"anchor", info.AnchorName,
		"quality", info.Quality,
		"record", segPattern != "",
		"target", protocol.MaskRTMPTarget(spec.RTMPURL, spec.StreamKey),
	)

	stalledReason := s.monitorProcess(ctx, proc, startAt, &progMu, &lastProgressAt, &receivedAdvance)
	waitErr := proc.Wait()
	runDuration := time.Since(startAt)

	s.mu.Lock()
	s.activeProc = nil
	s.status.PID = 0
	s.mu.Unlock()

	// 无论正常下播还是手动停止，先收尾保存本次最新的 1 小时录播视频。
	finalizeRec()

	if s.isManualStop() || ctx.Err() != nil {
		return false, true
	}

	// 复核抖音直播间是否已经下播。
	verifyCtx, verifyCancel := context.WithTimeout(ctx, 10*time.Second)
	checkInfo, checkErr := parser.Parse(verifyCtx, spec.SourcePath, spec.DouyinCookie, spec.DouyinQuality)
	verifyCancel()
	if checkErr == nil && !checkInfo.IsLive {
		s.logger.Info("douyin room confirmed offline after stream ended", "anchor", info.AnchorName)
		return true, false
	}

	// 仍在直播，按断流退避重连（外层循环将重新解析最新流地址）。
	recentLogs := proc.RecentLogs()
	errSummary := stalledReason
	if errSummary == "" {
		if lastLine := proc.LastErrorLine(); lastLine != "" {
			errSummary = lastLine
		} else if waitErr != nil {
			errSummary = waitErr.Error()
		} else {
			errSummary = "douyin stream ended unexpectedly"
		}
	}

	if runDuration >= s.opts.ResetBackoffAfter {
		*backoffStep = 0
		*consecutiveFastFails = 0
	}
	if runDuration < s.opts.FastFailWindow && stalledReason == "" {
		*consecutiveFastFails++
	} else {
		*consecutiveFastFails = 0
	}

	if *consecutiveFastFails >= s.opts.MaxFastFails {
		s.enterErrorState(
			fmt.Sprintf("aborted after %d consecutive fast failures (若原画为 HEVC 建议在任务中切换超清/高清): %s", *consecutiveFastFails, errSummary),
			recentLogs,
		)
		return false, true
	}

	if !s.waitBackoff(ctx, *backoffStep, errSummary, recentLogs) {
		return false, true
	}
	*backoffStep++
	return false, false
}

// runFallbackVideo 使用录播或指定 VPS 视频循环垫播；若开启 DouyinAutoSwitchBack 则后台低频检测重新开播，开播时返回 true 自动切回抖音。
func (s *TaskSupervisor) runFallbackVideo(
	ctx context.Context,
	spec protocol.TaskSpec,
	videoPath, mode string,
	parser DouyinParser,
	checkInterval, rateLimitCooldown time.Duration,
) bool {
	fbCtx, fbCancel := context.WithCancel(ctx)
	defer fbCancel()

	// 若开启了重开播自动切回，起一个低频探测协程；探测到重新开播时取消垫播子上下文。
	reopenedCh := make(chan struct{}, 1)
	if spec.DouyinAutoSwitchBack {
		go func() {
			for {
				wait := jitterDuration(checkInterval)
				if !sleepCtx(fbCtx, wait) {
					return
				}
				probeCtx, cancel := context.WithTimeout(fbCtx, 12*time.Second)
				info, err := parser.Parse(probeCtx, spec.SourcePath, spec.DouyinCookie, spec.DouyinQuality)
				cancel()
				if err != nil {
					if douyin.IsRateLimited(err) {
						s.logger.Warn("douyin switch-back check rate limited, cooling down without interrupting fallback", "error", err)
						if !sleepCtx(fbCtx, rateLimitCooldown) {
							return
						}
					}
					continue
				}
				if info.IsLive && info.StreamURL != "" {
					s.logger.Info("douyin anchor back online, switching from fallback back to live", "anchor", info.AnchorName)
					select {
					case reopenedCh <- struct{}{}:
					default:
					}
					fbCancel()
					return
				}
			}
		}()
	}

	fbSpec := protocol.TaskSpec{
		TaskID:         spec.TaskID,
		SourceType:     protocol.SourceTypeLocalFile,
		SourcePath:     videoPath,
		RTMPURL:        spec.RTMPURL,
		StreamKey:      spec.StreamKey,
		LoopEnabled:    true,
		CopyCodec:      spec.CopyCodec,
		ReadNativeRate: true,
		ExtraArgs:      spec.ExtraArgs,
	}

	backoffStep := 0
	for {
		if fbCtx.Err() != nil || s.isManualStop() {
			break
		}

		now := time.Now()
		s.mu.Lock()
		s.status.State = protocol.TaskStateFallback
		s.status.Mode = mode
		s.status.StartedAt = &now
		s.status.LastError = ""
		s.status.UpdatedAt = now
		s.mu.Unlock()

		var (
			progMu          sync.Mutex
			lastOutTimeUS   int64 = -1
			lastTotalSize   int64 = -1
			lastProgressAt        = time.Now()
			receivedAdvance       = false
		)

		proc, err := ffmpeg.Start(fbCtx, s.opts.FFmpegPath, fbSpec, func(p ffmpeg.Progress) {
			tNow := time.Now()
			progMu.Lock()
			if p.OutTimeUS > lastOutTimeUS || p.TotalSize > lastTotalSize {
				lastOutTimeUS = p.OutTimeUS
				lastTotalSize = p.TotalSize
				lastProgressAt = tNow
				receivedAdvance = true
			}
			progMu.Unlock()

			s.mu.Lock()
			if !s.manualStop {
				s.status.BitrateKbps = p.BitrateKbps
				s.status.FPS = p.FPS
				s.status.Speed = p.Speed
				s.status.UpdatedAt = tNow
			}
			s.mu.Unlock()
		})
		if err != nil {
			if fbCtx.Err() != nil || s.isManualStop() {
				break
			}
			if !s.waitBackoff(fbCtx, backoffStep, "fallback video start failed: "+err.Error(), "") {
				break
			}
			backoffStep++
			continue
		}

		startAt := time.Now()
		s.mu.Lock()
		s.activeProc = proc
		s.status.PID = proc.PID()
		s.mu.Unlock()

		stalledReason := s.monitorProcess(fbCtx, proc, startAt, &progMu, &lastProgressAt, &receivedAdvance)
		waitErr := proc.Wait()

		s.mu.Lock()
		s.activeProc = nil
		s.status.PID = 0
		s.mu.Unlock()

		if fbCtx.Err() != nil || s.isManualStop() {
			break
		}

		reason := stalledReason
		if reason == "" {
			if lastLine := proc.LastErrorLine(); lastLine != "" {
				reason = lastLine
			} else if waitErr != nil {
				reason = waitErr.Error()
			} else {
				reason = "fallback ffmpeg exited"
			}
		}
		if !s.waitBackoff(fbCtx, backoffStep, reason, proc.RecentLogs()) {
			break
		}
		backoffStep++
	}

	select {
	case <-reopenedCh:
		return !s.isManualStop() && ctx.Err() == nil
	default:
		return false
	}
}

func (s *TaskSupervisor) resolveLatestReplayPath(defaultPath, existingPath string) string {
	s.mu.Lock()
	cur := s.status.LatestRecordPath
	s.mu.Unlock()

	for _, cand := range []string{cur, defaultPath, existingPath} {
		cand = strings.TrimSpace(cand)
		if cand == "" {
			continue
		}
		if info, err := os.Stat(cand); err == nil && !info.IsDir() && info.Size() > 0 {
			return cand
		}
	}
	return ""
}

func (s *TaskSupervisor) finishOfflineStopped(reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.manualStop {
		return
	}
	s.status.State = protocol.TaskStateIdle
	s.status.Mode = "offline_stopped"
	s.status.PID = 0
	s.status.BitrateKbps = 0
	s.status.FPS = 0
	s.status.Speed = ""
	s.status.StartedAt = nil
	s.status.UptimeSec = 0
	s.status.LastError = reason
	s.status.UpdatedAt = time.Now()
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func jitterDuration(base time.Duration) time.Duration {
	if base <= 0 {
		return time.Second
	}
	// +0% ~ +10% 抖动，与 douyin-recorder 风格一致。
	return base + time.Duration(rand.Float64()*0.1*float64(base))
}
