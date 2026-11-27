package ffmpeg

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"yt-livehub/protocol"
	"yt-livehub/protocol/douyin"
)

const (
	DefaultRecordDir        = "/opt/yt-livehub/videos"
	DefaultSegmentSeconds   = 3600
	DefaultMinCurrentAge    = 10 * time.Minute
	MaxRetainedLiveSegments = 2
)

// BuildDouyinLiveArgs 构造抖音直播转播 FFmpeg 参数；若 segPattern 非空则使用 tee 复用器同时零转码保存 1 小时滚动切片。
func BuildDouyinLiveArgs(spec protocol.TaskSpec, streamURL, segPattern string, segmentSecs int) ([]string, error) {
	streamURL = strings.TrimSpace(streamURL)
	if streamURL == "" {
		return nil, errors.New("resolved douyin stream_url is empty")
	}
	rtmpURL := strings.TrimRight(strings.TrimSpace(spec.RTMPURL), "/")
	if rtmpURL == "" {
		return nil, errors.New("rtmp_url is required")
	}
	streamKey := strings.TrimSpace(spec.StreamKey)
	if streamKey == "" {
		return nil, errors.New("stream_key is required")
	}
	if segmentSecs <= 0 {
		segmentSecs = DefaultSegmentSeconds
	}

	args := []string{
		"-hide_banner",
		"-loglevel", "warning",
		"-nostats",
		"-progress", "pipe:1",
		"-rw_timeout", "15000000",
	}

	lower := strings.ToLower(streamURL)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		args = append(args,
			"-user_agent", douyin.UserAgent,
			"-headers", "Referer: "+douyin.Referer+"\r\n",
			"-reconnect", "1",
			"-reconnect_streamed", "1",
			"-reconnect_on_network_error", "1",
			"-reconnect_on_http_error", "500,502,503,504",
			"-reconnect_at_eof", "0",
			"-reconnect_delay_max", "10",
		)
	}

	args = append(args, "-i", streamURL)
	args = append(args, "-map", "0:v?", "-map", "0:a?")

	if spec.CopyCodec {
		args = append(args, "-c", "copy")
	}
	for _, extra := range spec.ExtraArgs {
		if trimmed := strings.TrimSpace(extra); trimmed != "" {
			args = append(args, trimmed)
		}
	}

	target := rtmpURL + "/" + streamKey
	if strings.TrimSpace(segPattern) != "" {
		// 主推流不设 onfail=ignore，保证 YouTube 断流时能感知并重连；本地录播设 onfail=ignore，磁盘异常绝不拖垮直播。
		rtmpOut := fmt.Sprintf("[f=flv:flvflags=no_duration_filesize]%s", escapeTeeTarget(target))
		segOut := fmt.Sprintf("[f=segment:segment_time=%s:segment_format=flv:reset_timestamps=1:onfail=ignore]%s",
			strconv.Itoa(segmentSecs), escapeTeeTarget(segPattern))
		args = append(args, "-f", "tee", rtmpOut+"|"+segOut)
	} else {
		args = append(args, "-flvflags", "no_duration_filesize", "-f", "flv", target)
	}

	return args, nil
}

func escapeTeeTarget(s string) string {
	// tee 输出项使用 | 作为分隔符，需转义潜在的 \ 与 |。
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `|`, `\|`)
	return s
}

// ReplayFilename 返回抖音任务最新 1 小时录播视频在视频素材库中的固定保存路径。
func ReplayFilename(recordDir, taskID string) string {
	dir := strings.TrimSpace(recordDir)
	if dir == "" {
		dir = DefaultRecordDir
	}
	shortID := taskID
	if len(shortID) > 8 {
		shortID = shortID[:8]
	}
	safe := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, shortID)
	if safe == "" {
		safe = "task"
	}
	return filepath.Join(dir, fmt.Sprintf("douyin_replay_%s.flv", safe))
}

// SegmentTempDir 返回直播进行中用于存放滚动切片的隐藏临时目录（点开头，不会污染素材列表）。
func SegmentTempDir(recordDir, taskID string) string {
	dir := strings.TrimSpace(recordDir)
	if dir == "" {
		dir = DefaultRecordDir
	}
	return filepath.Join(dir, ".rec_"+taskID)
}

type segEntry struct {
	path    string
	size    int64
	modTime time.Time
}

func listSegmentsSorted(segDir string) ([]segEntry, error) {
	entries, err := os.ReadDir(segDir)
	if err != nil {
		return nil, err
	}
	var segs []segEntry
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".flv") {
			continue
		}
		info, err := e.Info()
		if err != nil || info.Size() == 0 {
			continue
		}
		segs = append(segs, segEntry{
			path:    filepath.Join(segDir, e.Name()),
			size:    info.Size(),
			modTime: info.ModTime(),
		})
	}
	sort.Slice(segs, func(i, j int) bool {
		if segs[i].modTime.Equal(segs[j].modTime) {
			return segs[i].path < segs[j].path
		}
		return segs[i].modTime.Before(segs[j].modTime)
	})
	return segs, nil
}

// PruneOldSegments 在直播过程中保留最新的 maxKeep 个切片（默认 2 个：当前在录 + 上一片完整 1 小时），其余旧切片立即删除。
func PruneOldSegments(segDir string, maxKeep int) int {
	if maxKeep <= 0 {
		maxKeep = MaxRetainedLiveSegments
	}
	segs, err := listSegmentsSorted(segDir)
	if err != nil || len(segs) <= maxKeep {
		return 0
	}
	removed := 0
	for _, old := range segs[:len(segs)-maxKeep] {
		if os.Remove(old.path) == nil {
			removed++
		}
	}
	return removed
}

// FinalizeRecording 在直播结束后从临时切片目录挑选出最终保留的那 1 个完整录播文件，移动覆盖至 finalPath，并清空临时目录。
// 若最新切片已录满 minCurrentAge（默认 10 分钟）则选最新切片，否则选上一片完整 1 小时的切片，避免刚过整点下播只剩几分钟碎片。
func FinalizeRecording(segDir, finalPath string, minCurrentAge time.Duration) (string, error) {
	defer func() { _ = os.RemoveAll(segDir) }()

	segs, err := listSegmentsSorted(segDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	if len(segs) == 0 {
		return "", nil
	}

	chosen := segs[len(segs)-1]
	if len(segs) >= 2 {
		prev := segs[len(segs)-2]
		if minCurrentAge <= 0 {
			minCurrentAge = DefaultMinCurrentAge
		}
		if chosen.modTime.Sub(prev.modTime) < minCurrentAge {
			chosen = prev
		}
	}

	if err := os.MkdirAll(filepath.Dir(finalPath), 0o755); err != nil {
		return "", err
	}
	tmpDst := finalPath + ".tmp"
	if err := moveOrCopyFile(chosen.path, tmpDst); err != nil {
		return "", err
	}
	if err := os.Rename(tmpDst, finalPath); err != nil {
		_ = os.Remove(tmpDst)
		return "", err
	}
	return finalPath, nil
}

func moveOrCopyFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	_ = os.Remove(src)
	return nil
}
