package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTorrentTrackersDefaultAndMerge(t *testing.T) {
	// initConfig → NewStorage → appOnce.UserDir：测试二进制中必须先注入临时目录，
	// 否则 nil 解引用 panic，且会写开发者真实 config.json
	globalConfig = nil
	appOnce = &App{UserDir: t.TempDir()}
	defer func() { appOnce = nil; globalConfig = nil }()

	cfg := initConfig()
	if cfg.TorrentTrackers == "" || !strings.Contains(cfg.TorrentTrackers, "tracker.opentrackr.org") {
		t.Fatalf("TorrentTrackers 默认值缺失或不符: %q", cfg.TorrentTrackers)
	}

	// setConfig 持久化断言：自定义值应写进 config.json
	cfg.TorrentTrackers = "udp://custom.example/announce"
	cfg.setConfig(*cfg)
	raw, err := os.ReadFile(filepath.Join(appOnce.UserDir, "config.json"))
	if err != nil || !strings.Contains(string(raw), "udp://custom.example/announce") {
		t.Fatalf("setConfig 未持久化 TorrentTrackers: err=%v", err)
	}
}
