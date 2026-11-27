package ssh

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	gossh "golang.org/x/crypto/ssh"

	"yt-livehub/livehub/store"
)

// RemoteVideosDir 是目标 VPS 上统一管理的视频素材目录。
const RemoteVideosDir = "/opt/yt-livehub/videos"

// VideoFile 描述目标 VPS 上单个视频素材文件。
type VideoFile struct {
	Name      string    `json:"name"`
	Path      string    `json:"path"`
	SizeBytes int64     `json:"size_bytes"`
	ModTime   time.Time `json:"mod_time"`
}

// DiskUsage 描述目标 VPS 视频目录所在分区的磁盘总量、已用与可用空间。
type DiskUsage struct {
	TotalBytes  int64   `json:"total_bytes"`
	UsedBytes   int64   `json:"used_bytes"`
	AvailBytes  int64   `json:"avail_bytes"`
	UsedPercent float64 `json:"used_percent"`
}

// TransferProgress 汇报实时上传/下载字节与速率进度。
type TransferProgress struct {
	TransferredBytes int64
	TotalBytes       int64
	SpeedBytesPerSec float64
}

// SanitizeVideoFilename 校验并清洗文件名，彻底阻止路径穿越与特殊控制字符。
func SanitizeVideoFilename(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errors.New("filename is required")
	}
	if strings.ContainsAny(name, "/\\\x00") || name == "." || name == ".." || strings.HasPrefix(name, ".") {
		return "", fmt.Errorf("invalid filename %q: must be a plain file name without path separators", name)
	}
	if len(name) > 200 {
		return "", errors.New("filename is too long (max 200 chars)")
	}
	return name, nil
}

// InferFilenameFromURL 从下载链接中推断合法的默认保存文件名。
func InferFilenameFromURL(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}
	base := path.Base(u.Path)
	if base == "" || base == "/" || base == "." {
		return ""
	}
	if decoded, err := url.PathUnescape(base); err == nil {
		base = decoded
	}
	clean, err := SanitizeVideoFilename(base)
	if err != nil {
		return ""
	}
	return clean
}

// ListVideos 列出目标 VPS 的 /opt/yt-livehub/videos/ 目录内容，并在同一次 SSH 调用中顺带获取所在分区磁盘空间。
func (p *Pool) ListVideos(ctx context.Context, node store.NodeSecrets) ([]VideoFile, *DiskUsage, error) {
	client, err := p.GetClient(ctx, node)
	if err != nil {
		return nil, nil, err
	}

	// 确保目录存在，输出文件列表并附带一行 __DISK__ 分区空间统计（零额外 SSH 往返）。
	cmd := fmt.Sprintf(`mkdir -p %s
df -PB1 %s 2>/dev/null | awk 'NR==2 {printf "__DISK__\t%%s\t%%s\t%%s\n", $2, $3, $4}'
for f in %s/*; do
  [ -f "$f" ] || continue
  base=$(basename "$f")
  case "$base" in *.tmp) continue;; esac
  sz=$(stat -c %%s "$f" 2>/dev/null || wc -c < "$f")
  mt=$(stat -c %%Y "$f" 2>/dev/null || echo 0)
  printf '%%s\t%%s\t%%s\n' "$sz" "$mt" "$base"
done`, shellSingleQuote(RemoteVideosDir), shellSingleQuote(RemoteVideosDir), RemoteVideosDir)

	stdout, stderr, err := RunCommand(ctx, client, cmd)
	if err != nil {
		return nil, nil, fmt.Errorf("list remote videos failed: %w (%s)", err, strings.TrimSpace(stderr))
	}
	files, disk := parseVideoListAndDiskOutput(stdout)
	return files, disk, nil
}

func parseVideoListOutput(stdout string) []VideoFile {
	files, _ := parseVideoListAndDiskOutput(stdout)
	return files
}

func parseVideoListAndDiskOutput(stdout string) ([]VideoFile, *DiskUsage) {
	files := make([]VideoFile, 0)
	var disk *DiskUsage
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "__DISK__\t") {
			parts := strings.Split(line, "\t")
			if len(parts) == 4 {
				total, _ := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
				used, _ := strconv.ParseInt(strings.TrimSpace(parts[2]), 10, 64)
				avail, _ := strconv.ParseInt(strings.TrimSpace(parts[3]), 10, 64)
				if total > 0 {
					pct := float64(used) * 100.0 / float64(total)
					disk = &DiskUsage{
						TotalBytes:  total,
						UsedBytes:   used,
						AvailBytes:  avail,
						UsedPercent: float64(int(pct*10+0.5)) / 10.0,
					}
				}
			}
			continue
		}
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) != 3 {
			continue
		}
		sz, _ := strconv.ParseInt(strings.TrimSpace(parts[0]), 10, 64)
		mtSec, _ := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
		name := strings.TrimSpace(parts[2])
		if _, err := SanitizeVideoFilename(name); err != nil {
			continue
		}
		files = append(files, VideoFile{
			Name:      name,
			Path:      path.Join(RemoteVideosDir, name),
			SizeBytes: sz,
			ModTime:   time.Unix(mtSec, 0).UTC(),
		})
	}
	sort.Slice(files, func(i, j int) bool {
		return files[i].ModTime.After(files[j].ModTime)
	})
	return files, disk
}

// DeleteVideo 删除目标 VPS 视频素材目录中的指定文件。
func (p *Pool) DeleteVideo(ctx context.Context, node store.NodeSecrets, filename string) error {
	clean, err := SanitizeVideoFilename(filename)
	if err != nil {
		return err
	}
	client, err := p.GetClient(ctx, node)
	if err != nil {
		return err
	}
	target := path.Join(RemoteVideosDir, clean)
	_, stderr, err := RunCommand(ctx, client, "rm -f "+shellSingleQuote(target))
	if err != nil {
		return fmt.Errorf("delete remote video failed: %w (%s)", err, strings.TrimSpace(stderr))
	}
	return nil
}

// UploadVideoStream 将前端上传的视频流零落盘直传至目标 VPS 的 /opt/yt-livehub/videos/<filename>，并实时回调传输进度。
func (p *Pool) UploadVideoStream(
	ctx context.Context,
	node store.NodeSecrets,
	filename string,
	r io.Reader,
	totalBytes int64,
	onProgress func(TransferProgress),
) (string, error) {
	clean, err := SanitizeVideoFilename(filename)
	if err != nil {
		return "", err
	}
	client, err := p.GetClient(ctx, node)
	if err != nil {
		return "", err
	}

	finalPath := path.Join(RemoteVideosDir, clean)
	tmpPath := fmt.Sprintf("%s.%d.tmp", finalPath, time.Now().UnixNano())

	sess, err := client.NewSession()
	if err != nil {
		return "", fmt.Errorf("new ssh session: %w", err)
	}
	defer sess.Close()

	stdin, err := sess.StdinPipe()
	if err != nil {
		return "", err
	}
	var errBuf bytes.Buffer
	sess.Stderr = &errBuf

	// 视频文件本身已压缩，直接通过原始 SSH 管道写入避免 CPU 浪费与 32KB SFTP 往返延迟。
	cmd := fmt.Sprintf("mkdir -p %s && cat > %s && chmod 0644 %s && mv -f %s %s",
		shellSingleQuote(RemoteVideosDir),
		shellSingleQuote(tmpPath),
		shellSingleQuote(tmpPath),
		shellSingleQuote(tmpPath),
		shellSingleQuote(finalPath),
	)
	if err := sess.Start(cmd); err != nil {
		return "", fmt.Errorf("start remote upload receiver: %w", err)
	}

	cleanupTmp := func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _, _ = RunCommand(cleanCtx, client, "rm -f "+shellSingleQuote(tmpPath))
	}

	startAt := time.Now()
	lastReport := startAt.Add(-time.Second)
	var written int64

	copyDone := make(chan error, 1)
	go func() {
		buf := make([]byte, 128*1024)
		for {
			if ctx.Err() != nil {
				_ = stdin.Close()
				copyDone <- ctx.Err()
				return
			}
			nr, readErr := r.Read(buf)
			if nr > 0 {
				nw, writeErr := stdin.Write(buf[:nr])
				written += int64(nw)
				if onProgress != nil && (time.Since(lastReport) >= 350*time.Millisecond || readErr == io.EOF) {
					lastReport = time.Now()
					elapsed := time.Since(startAt).Seconds()
					if elapsed < 0.1 {
						elapsed = 0.1
					}
					onProgress(TransferProgress{
						TransferredBytes: written,
						TotalBytes:       totalBytes,
						SpeedBytesPerSec: float64(written) / elapsed,
					})
				}
				if writeErr != nil {
					_ = stdin.Close()
					copyDone <- writeErr
					return
				}
			}
			if readErr != nil {
				_ = stdin.Close()
				if errors.Is(readErr, io.EOF) {
					copyDone <- nil
				} else {
					copyDone <- readErr
				}
				return
			}
		}
	}()

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- sess.Wait()
	}()

	var copyErr, waitErr error
	select {
	case <-ctx.Done():
		_ = sess.Close()
		cleanupTmp()
		return "", ctx.Err()
	case copyErr = <-copyDone:
	}

	if copyErr != nil {
		_ = sess.Close()
		cleanupTmp()
		return "", fmt.Errorf("stream video upload failed: %w", copyErr)
	}

	select {
	case <-ctx.Done():
		_ = sess.Close()
		cleanupTmp()
		return "", ctx.Err()
	case waitErr = <-waitDone:
	}

	if waitErr != nil {
		cleanupTmp()
		return "", fmt.Errorf("remote video finalize failed: %w (%s)", waitErr, strings.TrimSpace(errBuf.String()))
	}

	if onProgress != nil {
		elapsed := time.Since(startAt).Seconds()
		if elapsed < 0.1 {
			elapsed = 0.1
		}
		finalTotal := totalBytes
		if finalTotal <= 0 {
			finalTotal = written
		}
		onProgress(TransferProgress{
			TransferredBytes: written,
			TotalBytes:       finalTotal,
			SpeedBytesPerSec: float64(written) / elapsed,
		})
	}
	return finalPath, nil
}

// DownloadVideoFromURL 在目标 VPS 上直接通过 curl/wget 下载远程视频到 /opt/yt-livehub/videos/，并定时轮询远端已落盘字节上报实时进度。
func (p *Pool) DownloadVideoFromURL(
	ctx context.Context,
	node store.NodeSecrets,
	rawURL, filename string,
	onProgress func(TransferProgress),
) (string, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", errors.New("only valid http:// or https:// download URLs are supported")
	}

	if strings.TrimSpace(filename) == "" {
		filename = InferFilenameFromURL(rawURL)
	}
	clean, err := SanitizeVideoFilename(filename)
	if err != nil {
		return "", fmt.Errorf("invalid filename (please specify a file name like video.mp4): %w", err)
	}
	// 如果没有后缀名，默认补 .mp4 防止混淆。
	if filepath.Ext(clean) == "" {
		clean += ".mp4"
	}

	client, err := p.GetClient(ctx, node)
	if err != nil {
		return "", err
	}

	finalPath := path.Join(RemoteVideosDir, clean)
	tmpPath := fmt.Sprintf("%s.%d.tmp", finalPath, time.Now().UnixNano())

	// 尝试从远端探测 Content-Length（仅作进度百分比参考，探测失败不影响下载）。
	totalBytes := probeRemoteContentLength(ctx, client, rawURL)
	if onProgress != nil {
		onProgress(TransferProgress{TransferredBytes: 0, TotalBytes: totalBytes})
	}

	urlEsc := shellSingleQuote(strings.TrimSpace(rawURL))
	dirEsc := shellSingleQuote(RemoteVideosDir)
	tmpEsc := shellSingleQuote(tmpPath)
	finalEsc := shellSingleQuote(finalPath)

	script := fmt.Sprintf(`set -e
mkdir -p %s
if command -v curl >/dev/null 2>&1; then
  curl -fL --connect-timeout 15 -sS %s -o %s
elif command -v wget >/dev/null 2>&1; then
  wget -q --timeout=20 %s -O %s
else
  echo "neither curl nor wget is installed on VPS" >&2
  exit 1
fi
chmod 0644 %s
mv -f %s %s
`, dirEsc, urlEsc, tmpEsc, urlEsc, tmpEsc, tmpEsc, tmpEsc, finalEsc)

	dlDone := make(chan error, 1)
	var dlStderr string
	go func() {
		_, stderr, runErr := RunCommand(ctx, client, script)
		dlStderr = strings.TrimSpace(stderr)
		dlDone <- runErr
	}()

	startAt := time.Now()
	ticker := time.NewTicker(900 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case runErr := <-dlDone:
			if runErr != nil {
				cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				_, _, _ = RunCommand(cleanCtx, client, "rm -f "+tmpEsc)
				cancel()
				if dlStderr != "" {
					return "", fmt.Errorf("VPS download failed: %w (%s)", runErr, dlStderr)
				}
				return "", fmt.Errorf("VPS download failed: %w", runErr)
			}
			// 读取最终文件大小回报 100%。
			finalSize := statRemoteSize(ctx, client, finalPath)
			if onProgress != nil {
				elapsed := time.Since(startAt).Seconds()
				if elapsed < 0.1 {
					elapsed = 0.1
				}
				onProgress(TransferProgress{
					TransferredBytes: finalSize,
					TotalBytes:       finalSize,
					SpeedBytesPerSec: float64(finalSize) / elapsed,
				})
			}
			return finalPath, nil

		case <-ticker.C:
			if onProgress == nil {
				continue
			}
			curSize := statRemoteSize(ctx, client, tmpPath)
			if curSize > 0 {
				elapsed := time.Since(startAt).Seconds()
				if elapsed < 0.1 {
					elapsed = 0.1
				}
				onProgress(TransferProgress{
					TransferredBytes: curSize,
					TotalBytes:       totalBytes,
					SpeedBytesPerSec: float64(curSize) / elapsed,
				})
			}
		}
	}
}

func probeRemoteContentLength(ctx context.Context, client *gossh.Client, rawURL string) int64 {
	probeCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	cmd := fmt.Sprintf(`curl -fsSLI --connect-timeout 5 %s 2>/dev/null | tr -d '\r' | awk 'tolower($1)=="content-length:" {val=$2} END {print val}'`, shellSingleQuote(strings.TrimSpace(rawURL)))
	out, _, err := RunCommand(probeCtx, client, cmd)
	if err != nil {
		return 0
	}
	v, _ := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	if v < 0 {
		return 0
	}
	return v
}

func statRemoteSize(ctx context.Context, client *gossh.Client, remotePath string) int64 {
	statCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	out, _, err := RunCommand(statCtx, client, fmt.Sprintf(`stat -c %%s %s 2>/dev/null || echo 0`, shellSingleQuote(remotePath)))
	if err != nil {
		return 0
	}
	v, _ := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	if v < 0 {
		return 0
	}
	return v
}
