package core

import (
	"path/filepath"
	"strings"
)

// 磁力任务状态常量（Task 5 的 TorrentManager 消费；按计划提前落地以支撑 Task 4 测试）
const (
	TorrentStatusMetadata    = "metadata"
	TorrentStatusDownloading = "downloading"
	TorrentStatusPaused      = "paused"
	TorrentStatusDone        = "done"
	TorrentStatusError       = "error"
)

// safeJoin 校验 name 相对 base 无路径穿越后返回 join 结果。
// 拒绝：空 name（Rel 返回 "."，会导致 RemoveAll(base) 删光整个下载目录）、
// 绝对路径、Rel 结果为 ".." 或以 "../" 开头。
func safeJoin(base, name string) (string, bool) {
	if name == "" || filepath.IsAbs(name) {
		return "", false
	}
	joined := filepath.Join(base, name)
	rel, err := filepath.Rel(base, joined)
	if err != nil {
		return "", false
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return joined, true
}

// parseTrackerList 把换行分隔的 tracker 文本解析为 anacrolix 的 [][]string 形态
func parseTrackerList(text string) [][]string {
	var out [][]string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		out = append(out, []string{line})
	}
	return out
}
