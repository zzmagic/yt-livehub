package ssh

import (
	"testing"
)

func TestSanitizeVideoFilename(t *testing.T) {
	valid := []string{"loop.mp4", "2026_live-01.flv", "中文视频.mp4", "playlist.txt"}
	for _, name := range valid {
		got, err := SanitizeVideoFilename(name)
		if err != nil || got != name {
			t.Fatalf("expected valid filename %q, got %q err=%v", name, got, err)
		}
	}

	invalid := []string{"", " ", "..", ".", "../etc/passwd", "a/b.mp4", `a\b.mp4`, ".hidden.mp4"}
	for _, name := range invalid {
		if _, err := SanitizeVideoFilename(name); err == nil {
			t.Fatalf("expected invalid filename error for %q", name)
		}
	}
}

func TestInferFilenameFromURL(t *testing.T) {
	if got := InferFilenameFromURL("https://cdn.example.com/assets/demo%201.mp4?token=abc"); got != "demo 1.mp4" {
		t.Fatalf("got %q, want 'demo 1.mp4'", got)
	}
	if got := InferFilenameFromURL("https://cdn.example.com/"); got != "" {
		t.Fatalf("expected empty for root url, got %q", got)
	}
}

func TestParseVideoListOutput(t *testing.T) {
	raw := "__DISK__\t21474836480\t6442450944\t15032385536\n1048576\t1700000100\tfirst.mp4\n2097152\t1700000200\tsecond.mp4\n100\t1700000300\t../evil.mp4\n"
	files, disk := parseVideoListAndDiskOutput(raw)
	if len(files) != 2 {
		t.Fatalf("expected 2 valid files, got %d: %+v", len(files), files)
	}
	// 按修改时间倒序排列
	if files[0].Name != "second.mp4" || files[0].Path != RemoteVideosDir+"/second.mp4" {
		t.Fatalf("unexpected first file: %+v", files[0])
	}
	if disk == nil || disk.TotalBytes != 21474836480 || disk.AvailBytes != 15032385536 || disk.UsedPercent != 30 {
		t.Fatalf("unexpected disk usage: %+v", disk)
	}
}
