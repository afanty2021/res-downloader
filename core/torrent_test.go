package core

import (
	"encoding/base32"
	"encoding/hex"
	"path/filepath"
	"testing"
)

func TestSafeJoin(t *testing.T) {
	base := filepath.Join(t.TempDir(), "downloads")

	if p, ok := safeJoin(base, "../evil"); ok {
		t.Errorf("穿越路径应拒绝, got %q", p)
	}
	if p, ok := safeJoin(base, "/etc/passwd"); ok {
		t.Errorf("绝对路径应拒绝, got %q", p)
	}
	if p, ok := safeJoin(base, ""); ok {
		t.Errorf("空 name 应拒绝（Rel 返回 . 会删光 BaseDir）, got %q", p)
	}
	if p, ok := safeJoin(base, ".."); ok {
		t.Errorf(".. 应拒绝, got %q", p)
	}
	p, ok := safeJoin(base, "ubuntu-24.04")
	if !ok || p != filepath.Join(base, "ubuntu-24.04") {
		t.Errorf("正常相对名应放行, got %q ok=%v", p, ok)
	}
}

func TestParseTrackerList(t *testing.T) {
	got := parseTrackerList("\n udp://a.example:1337/announce \n\nhttp://b.example/announce\n")
	if len(got) != 2 || got[0][0] != "udp://a.example:1337/announce" || got[1][0] != "http://b.example/announce" {
		t.Fatalf("解析结果不符: %v", got)
	}
	if parseTrackerList("  \n ") != nil {
		t.Fatal("全空白应返回 nil")
	}
}

func TestTorrentStateRoundTrip(t *testing.T) {
	dir := t.TempDir()
	st := torrentState{
		Id: "abc", Uri: "magnet:?xt=urn:btih:aa", InfoHash: "aa",
		Name: "n", Status: TorrentStatusMetadata, Selected: []int{0, 2},
		SavePath: "/x/n", BaseDir: "/x",
	}
	if err := saveTorrentState(dir, st); err != nil {
		t.Fatal(err)
	}
	got, ok := loadTorrentState(dir, "aa")
	if !ok || got.Id != "abc" || len(got.Selected) != 2 || got.Selected[1] != 2 {
		t.Fatalf("round-trip 不符: %+v ok=%v", got, ok)
	}
	list := scanTorrentStates(dir)
	if len(list) != 1 || list[0].InfoHash != "aa" {
		t.Fatalf("扫描结果不符: %+v", list)
	}
	deleteTorrentState(dir, "aa")
	if _, ok := loadTorrentState(dir, "aa"); ok {
		t.Fatal("删除后不应再能加载")
	}
	if len(scanTorrentStates(dir)) != 0 {
		t.Fatal("删除后扫描应为空")
	}
}

func TestTorrentManagerAddDedupAndCancel(t *testing.T) {
	globalConfig = &Config{SaveDirectory: t.TempDir(), TorrentTrackers: ""}
	oldDir := torrentPersistDir
	torrentPersistDir = func() string { return t.TempDir() }
	defer func() { torrentPersistDir = oldDir }()

	m := initTorrentManagerForTest()
	defer m.close()

	uri := "magnet:?xt=urn:btih:0000000000000000000000000000000000000001&dn=test"
	id1, err := m.add(uri, "")
	if err != nil {
		t.Fatal(err)
	}
	if task := m.findByInfoHash("0000000000000000000000000000000000000001"); task == nil || task.Status != TorrentStatusMetadata {
		t.Fatal("添加后任务应处于 metadata 状态")
	}

	id2, _ := m.add(uri, "")
	if id1 != id2 {
		t.Fatalf("重复添加应幂等返回同一 Id: %s vs %s", id1, id2)
	}

	// base32 编码的同一 infohash 应命中同一条任务（HexString 归一化去重）
	ihBytes, _ := hex.DecodeString("0000000000000000000000000000000000000001")
	id3, _ := m.add("magnet:?xt=urn:btih:"+base32.StdEncoding.EncodeToString(ihBytes), "")
	if id3 != id1 {
		t.Fatalf("base32 btih 应归一为同一任务: %s vs %s", id3, id1)
	}

	if _, err := m.add("not-a-magnet", ""); err == nil {
		t.Fatal("非法磁力应报错")
	}
	if _, err := m.add("", ""); err == nil {
		t.Fatal("空入参应报错")
	}
	if _, err := m.add("", "/nonexistent/x.torrent"); err == nil {
		t.Fatal("不存在的种子文件应报错")
	}

	if err := m.cancel(id1, false); err != nil {
		t.Fatal(err)
	}
	if m.findByInfoHash("0000000000000000000000000000000000000001") != nil {
		t.Fatal("取消后任务应出表")
	}
}
