package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	hubssh "yt-livehub/livehub/ssh"
)

// VideoTransfer 描述一个正在进行或刚结束的 VPS 视频上传/下载传输任务。
type VideoTransfer struct {
	ID               string    `json:"id"`
	NodeID           string    `json:"node_id"`
	Filename         string    `json:"filename"`
	RemotePath       string    `json:"remote_path,omitempty"`
	Kind             string    `json:"kind"`   // upload | download
	Status           string    `json:"status"` // running | done | error | canceled
	TransferredBytes int64     `json:"transferred_bytes"`
	TotalBytes       int64     `json:"total_bytes"`
	Percent          float64   `json:"percent"`
	SpeedMBPerSec    float64   `json:"speed_mb_per_sec"`
	Error            string    `json:"error,omitempty"`
	StartedAt        time.Time `json:"started_at"`
	UpdatedAt        time.Time `json:"updated_at"`

	cancel context.CancelFunc
}

// NodeVideosResponse 返回节点视频素材目录文件列表、磁盘容量与实时传输进度列表。
type NodeVideosResponse struct {
	Dir       string              `json:"dir"`
	Disk      *hubssh.DiskUsage   `json:"disk,omitempty"`
	Files     []hubssh.VideoFile  `json:"files"`
	Transfers []VideoTransfer     `json:"transfers"`
}

// ListNodeVideos 列出指定 VPS 的视频素材、磁盘空间及当前/最近传输任务进度。
func (s *Service) ListNodeVideos(ctx context.Context, nodeID string) (NodeVideosResponse, error) {
	node, err := s.store.GetNodeWithSecrets(ctx, nodeID)
	if err != nil {
		return NodeVideosResponse{}, err
	}
	if s.pool == nil {
		return NodeVideosResponse{}, errors.New("ssh pool not initialized")
	}

	files, disk, err := s.pool.ListVideos(ctx, node)
	if err != nil {
		return NodeVideosResponse{}, err
	}

	return NodeVideosResponse{
		Dir:       hubssh.RemoteVideosDir,
		Disk:      disk,
		Files:     files,
		Transfers: s.listNodeTransfers(nodeID),
	}, nil
}

// DeleteNodeVideo 删除指定 VPS 视频目录中的单个文件。
func (s *Service) DeleteNodeVideo(ctx context.Context, nodeID, filename string) error {
	node, err := s.store.GetNodeWithSecrets(ctx, nodeID)
	if err != nil {
		return err
	}
	if s.pool == nil {
		return errors.New("ssh pool not initialized")
	}
	if err := s.pool.DeleteVideo(ctx, node, filename); err != nil {
		return &ValidationError{Message: err.Error()}
	}
	_ = s.store.AddEvent(ctx, "node", nodeID, "video_deleted", "info", fmt.Sprintf("已删除 VPS 视频素材 %s", filename), "")
	return nil
}

// UploadNodeVideo 以零落盘流式方式将本地视频上传至目标 VPS，并实时更新传输进度供前端轮询。
func (s *Service) UploadNodeVideo(ctx context.Context, nodeID, transferID, filename string, r io.Reader, totalBytes int64) (VideoTransfer, error) {
	clean, err := hubssh.SanitizeVideoFilename(filename)
	if err != nil {
		return VideoTransfer{}, &ValidationError{Message: err.Error()}
	}
	node, err := s.store.GetNodeWithSecrets(ctx, nodeID)
	if err != nil {
		return VideoTransfer{}, err
	}
	if s.pool == nil {
		return VideoTransfer{}, errors.New("ssh pool not initialized")
	}

	if strings.TrimSpace(transferID) == "" {
		transferID = uuid.NewString()
	}

	uploadCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	now := time.Now()
	s.memMu.Lock()
	s.pruneOldTransfersLocked()
	s.transfers[transferID] = &VideoTransfer{
		ID:         transferID,
		NodeID:     nodeID,
		Filename:   clean,
		Kind:       "upload",
		Status:     "running",
		TotalBytes: totalBytes,
		StartedAt:  now,
		UpdatedAt:  now,
		cancel:     cancel,
	}
	s.memMu.Unlock()

	remotePath, upErr := s.pool.UploadVideoStream(uploadCtx, node, clean, r, totalBytes, func(p hubssh.TransferProgress) {
		s.updateTransferProgress(transferID, p)
	})

	final := s.finishTransfer(transferID, remotePath, upErr)
	if upErr != nil {
		if !errors.Is(upErr, context.Canceled) {
			_ = s.store.AddEvent(ctx, "node", nodeID, "video_upload_failed", "error", fmt.Sprintf("上传视频 %s 失败: %v", clean, upErr), "")
		}
		return final, upErr
	}

	_ = s.store.AddEvent(ctx, "node", nodeID, "video_uploaded", "info", fmt.Sprintf("已上传视频 %s 到 %s (%.1f MB)", clean, remotePath, float64(final.TransferredBytes)/(1024*1024)), "")
	return final, nil
}

// StartNodeVideoDownload 异步触发目标 VPS 直接从 HTTP/HTTPS URL 下载视频，并实时追踪落盘进度。
func (s *Service) StartNodeVideoDownload(ctx context.Context, nodeID, rawURL, filename string) (VideoTransfer, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return VideoTransfer{}, &ValidationError{Message: "请填写视频直链 URL"}
	}
	if strings.TrimSpace(filename) == "" {
		filename = hubssh.InferFilenameFromURL(rawURL)
	}
	clean, err := hubssh.SanitizeVideoFilename(filename)
	if err != nil {
		return VideoTransfer{}, &ValidationError{Message: "无法从链接推断有效文件名，请手动填写文件名（如 video.mp4）"}
	}

	node, err := s.store.GetNodeWithSecrets(ctx, nodeID)
	if err != nil {
		return VideoTransfer{}, err
	}
	if s.pool == nil {
		return VideoTransfer{}, errors.New("ssh pool not initialized")
	}

	transferID := uuid.NewString()
	dlCtx, cancel := context.WithCancel(context.Background())
	now := time.Now()

	tr := &VideoTransfer{
		ID:        transferID,
		NodeID:    nodeID,
		Filename:  clean,
		Kind:      "download",
		Status:    "running",
		StartedAt: now,
		UpdatedAt: now,
		cancel:    cancel,
	}

	s.memMu.Lock()
	s.pruneOldTransfersLocked()
	s.transfers[transferID] = tr
	snapshot := *tr
	s.memMu.Unlock()

	go func() {
		defer cancel()
		remotePath, dlErr := s.pool.DownloadVideoFromURL(dlCtx, node, rawURL, clean, func(p hubssh.TransferProgress) {
			s.updateTransferProgress(transferID, p)
		})
		final := s.finishTransfer(transferID, remotePath, dlErr)
		bgCtx := context.Background()
		if dlErr != nil {
			if !errors.Is(dlErr, context.Canceled) {
				_ = s.store.AddEvent(bgCtx, "node", nodeID, "video_download_failed", "error", fmt.Sprintf("VPS 下载视频 %s 失败: %v", clean, dlErr), "")
			}
			return
		}
		_ = s.store.AddEvent(bgCtx, "node", nodeID, "video_downloaded", "info", fmt.Sprintf("VPS 已下载视频 %s 到 %s (%.1f MB)", clean, remotePath, float64(final.TransferredBytes)/(1024*1024)), "")
	}()

	return snapshot, nil
}

// CancelVideoTransfer 取消正在进行的上传或下载传输任务。
func (s *Service) CancelVideoTransfer(transferID string) bool {
	s.memMu.Lock()
	tr, ok := s.transfers[transferID]
	var cancel context.CancelFunc
	if ok && tr.Status == "running" {
		tr.Status = "canceled"
		tr.Error = "用户已取消"
		tr.UpdatedAt = time.Now()
		cancel = tr.cancel
	}
	s.memMu.Unlock()

	if cancel != nil {
		cancel()
		return true
	}
	return false
}

func (s *Service) updateTransferProgress(transferID string, p hubssh.TransferProgress) {
	s.memMu.Lock()
	defer s.memMu.Unlock()
	tr, ok := s.transfers[transferID]
	if !ok || tr.Status != "running" {
		return
	}
	tr.TransferredBytes = p.TransferredBytes
	if p.TotalBytes > 0 {
		tr.TotalBytes = p.TotalBytes
		pct := float64(p.TransferredBytes) * 100.0 / float64(p.TotalBytes)
		if pct > 100 {
			pct = 100
		}
		tr.Percent = float64(int(pct*10+0.5)) / 10.0
	}
	tr.SpeedMBPerSec = float64(int((p.SpeedBytesPerSec/(1024*1024))*100+0.5)) / 100.0
	tr.UpdatedAt = time.Now()
}

func (s *Service) finishTransfer(transferID, remotePath string, err error) VideoTransfer {
	s.memMu.Lock()
	defer s.memMu.Unlock()
	tr, ok := s.transfers[transferID]
	if !ok {
		return VideoTransfer{ID: transferID, RemotePath: remotePath}
	}
	tr.UpdatedAt = time.Now()
	tr.cancel = nil
	if err != nil {
		if tr.Status != "canceled" {
			if errors.Is(err, context.Canceled) {
				tr.Status = "canceled"
				tr.Error = "传输已取消"
			} else {
				tr.Status = "error"
				tr.Error = err.Error()
			}
		}
	} else {
		tr.Status = "done"
		tr.RemotePath = remotePath
		tr.Percent = 100
		tr.Error = ""
	}
	return *tr
}

func (s *Service) listNodeTransfers(nodeID string) []VideoTransfer {
	s.memMu.Lock()
	defer s.memMu.Unlock()
	s.pruneOldTransfersLocked()

	out := make([]VideoTransfer, 0)
	for _, tr := range s.transfers {
		if tr.NodeID == nodeID {
			cp := *tr
			cp.cancel = nil
			out = append(out, cp)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].StartedAt.After(out[j].StartedAt)
	})
	return out
}

func (s *Service) pruneOldTransfersLocked() {
	cutoff := time.Now().Add(-15 * time.Minute)
	for id, tr := range s.transfers {
		if tr.Status != "running" && tr.UpdatedAt.Before(cutoff) {
			delete(s.transfers, id)
		}
	}
}
