package core

import (
	"context"
	"crypto/sha1"
	"encoding/base32"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
)

// TestMain 包级全局生效（含 http_test.go）：测试 client 一律随机监听端口，
// 不得占用 anacrolix 默认 42069——开发机上常开着应用实例
func TestMain(m *testing.M) {
	newTorrentClientConfig = func() *torrent.ClientConfig {
		cfg := torrent.NewDefaultClientConfig()
		cfg.ListenPort = 0 // 随机端口：测试不得占用 anacrolix 默认 42069
		return cfg
	}
	os.Exit(m.Run())
}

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

// TestTorrentProxied 回归九评 F-B：代理判定必须单一来源——解析失败的代理串曾导致
// "客户端直连 + DHT 开 + UDP tracker 却按代理模式被过滤"的矛盾态（filter 键只看非空、
// NoDHT 键只看解析成功）。torrentProxied 是唯一判定，add/restore/ensureClient 三处同据它。
func TestTorrentProxied(t *testing.T) {
	old := globalConfig
	defer func() { globalConfig = old }()

	globalConfig = &Config{}
	if _, ok := torrentProxied(); ok {
		t.Fatal("未配置代理时应为非代理态")
	}

	globalConfig.UpstreamProxy = "http://127.0.0.1:8899"
	u, ok := torrentProxied()
	if !ok || u == nil || u.Host != "127.0.0.1:8899" {
		t.Fatalf("合法代理应解析成功, got u=%v ok=%v", u, ok)
	}

	// 带空格的代理串 url.Parse 报错：必须与 NoDHT 同判为非代理态（直连时 DHT 开、
	// UDP tracker 不过滤才是自洽行为）
	globalConfig.UpstreamProxy = "http://a b:8899"
	if _, ok := torrentProxied(); ok {
		t.Fatal("解析失败的代理串必须判为非代理态（与 NoDHT 同键）")
	}

	// 无 scheme 垃圾串以 opaque 形式解析成功：按代理处理（fail-closed，不泄露直连流量）
	globalConfig.UpstreamProxy = "myproxy:8080"
	if _, ok := torrentProxied(); !ok {
		t.Fatal("opaque 解析成功的代理串应按代理处理（fail-closed）")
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

func TestTorrentManagerStateGating(t *testing.T) {
	globalConfig = &Config{SaveDirectory: t.TempDir(), TorrentTrackers: ""}
	if globalLogger == nil {
		globalLogger = NewLogger(false, "") // stdout；cancel 拒绝分支经 Esg 记日志，nil 会 panic
	}
	oldDir := torrentPersistDir
	torrentPersistDir = func() string { return t.TempDir() }
	defer func() { torrentPersistDir = oldDir }()

	m := initTorrentManagerForTest()
	defer m.close()

	id, _ := m.add("magnet:?xt=urn:btih:0000000000000000000000000000000000000002&dn=gate", "")
	if err := m.pause(id); err == nil {
		t.Fatal("metadata 阶段 pause 应被拒绝")
	}
	if err := m.resume(id); err == nil {
		t.Fatal("metadata 阶段 resume 应被拒绝")
	}
	if _, err := m.files(id); err == nil {
		t.Fatal("metadata 阶段 files 应被拒绝（t.Files() 会 panic）")
	}
	if err := m.selectFiles(id, []int{0}); err == nil {
		t.Fatal("metadata 阶段 selectFiles 应被拒绝")
	}
	if views := m.list(); len(views) != 1 || views[0].Status != TorrentStatusMetadata || views[0].Progress != 0 {
		t.Fatalf("list 视图不符: %+v", views)
	}
	// removeData 防护：metadata 阶段任务 Name 为任意 dn=，即使 SaveDirectory 下恰有
	// 同名子目录（模拟恶意网页链式 add+cancel），也绝不能删（error 超时任务同被允许清单拦截）
	sentinelDir := filepath.Join(globalConfig.SaveDirectory, "gate")
	if err := os.MkdirAll(sentinelDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sentinelFile := filepath.Join(sentinelDir, "keep.txt")
	if err := os.WriteFile(sentinelFile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.cancel(id, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sentinelFile); err != nil {
		t.Fatal("metadata 阶段 removeData 不应删除 dn= 同名目录")
	}
}

func TestTorrentManagerRestore(t *testing.T) {
	dataDir := t.TempDir()
	oldDir := torrentPersistDir
	torrentPersistDir = func() string { return dataDir }
	defer func() { torrentPersistDir = oldDir }()
	globalConfig = &Config{SaveDirectory: t.TempDir(), TorrentTrackers: ""}

	// 预置一份持久化状态（模拟上次运行残留）
	st := torrentState{
		Id: "old1", Uri: "magnet:?xt=urn:btih:0000000000000000000000000000000000000003&dn=restore",
		InfoHash: "0000000000000000000000000000000000000003", Name: "restore",
		Status: TorrentStatusDownloading, BaseDir: globalConfig.SaveDirectory,
	}
	if err := saveTorrentState(dataDir, st); err != nil {
		t.Fatal(err)
	}

	m := initTorrentManagerForTest()
	defer m.close()
	m.restore()

	task := m.findByInfoHash("0000000000000000000000000000000000000003")
	if task == nil {
		t.Fatal("restore 后任务应入表")
	}
	task.mu.Lock()
	status, ih := task.Status, task.InfoHash
	task.mu.Unlock()
	if status != TorrentStatusMetadata {
		t.Fatalf("Uri-only 恢复应重新进入 metadata 等待, got %s", status)
	}
	if ih != "0000000000000000000000000000000000000003" || ih == "" {
		t.Fatal("恢复路径 InfoHash 必非零且与持久化一致")
	}
}

func TestTorrentManagerRestorePausedTorrentFile(t *testing.T) {
	dataDir := t.TempDir()
	oldDir := torrentPersistDir
	torrentPersistDir = func() string { return dataDir }
	defer func() { torrentPersistDir = oldDir }()
	saveDir := t.TempDir()
	globalConfig = &Config{SaveDirectory: saveDir, TorrentTrackers: ""}

	// 离线构造单文件最小种子：单 piece（sha1 已知），AddTorrentOpt 提供 InfoBytes 后 GotInfo 立即完成
	piece := []byte("data")
	pieceSha := sha1.Sum(piece)
	info := metainfo.Info{
		Name: "paused-file", Length: int64(len(piece)),
		PieceLength: 16384, Pieces: pieceSha[:],
	}
	infoBytes, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	infoSha := sha1.Sum(infoBytes)
	ihHex := metainfo.Hash(infoSha).HexString()

	st := torrentState{
		Id: "paused1", InfoHash: ihHex, Name: "paused-file",
		Status: TorrentStatusPaused, Selected: []int{0},
		BaseDir: saveDir, SavePath: filepath.Join(saveDir, "paused-file"),
	}
	if err := saveTorrentState(dataDir, st); err != nil {
		t.Fatal(err)
	}
	if err := writeTorrentFile(dataDir, ihHex, metainfo.MetaInfo{InfoBytes: infoBytes}); err != nil {
		t.Fatal(err)
	}

	m := initTorrentManagerForTest()
	defer m.close()
	m.restore()

	task := m.findByInfoHash(ihHex)
	if task == nil {
		t.Fatal("restore 后任务应入表")
	}
	task.mu.Lock()
	status, name := task.Status, task.Name
	task.mu.Unlock()
	if status != TorrentStatusPaused {
		t.Fatalf("paused 任务恢复后应仍 paused, got %s", status)
	}
	if name != "paused-file" {
		t.Fatalf("恢复后 Name 应为 info 名, got %s", name)
	}
}

// TestTorrentSelectedCompletionPartial 回归评审 F1：完成判定必须基于已勾选文件，
// 而非 t.Length()/t.Complete() 全量——selectFiles 把未勾选文件置 PiecePriorityNone 后
// 其 piece 永不下载，旧的全量判定永远不满足，部分勾选任务会永久卡在 downloading。
// 经 restore() 的 AddTorrentOpt(InfoBytes) 离线添加（GotInfo 立即，且不触发前端事件发送）。
func TestTorrentSelectedCompletionPartial(t *testing.T) {
	dataDir := t.TempDir()
	oldDir := torrentPersistDir
	torrentPersistDir = func() string { return dataDir }
	defer func() { torrentPersistDir = oldDir }()
	saveDir := t.TempDir()
	globalConfig = &Config{SaveDirectory: saveDir, TorrentTrackers: ""}
	if globalLogger == nil {
		globalLogger = NewLogger(false, "")
	}

	// 双文件双 piece 种子：file1="aaaa"（4B，piece1=sha1("aaaa")）、file2="bbbb"（4B，piece2）
	p1 := sha1.Sum([]byte("aaaa"))
	p2 := sha1.Sum([]byte("bbbb"))
	pieces := make([]byte, 0, len(p1)+len(p2))
	pieces = append(pieces, p1[:]...)
	pieces = append(pieces, p2[:]...)
	info := metainfo.Info{
		Name: "sel-files", PieceLength: 4, Pieces: pieces,
		Files: []metainfo.FileInfo{
			{Path: []string{"f1.bin"}, Length: 4},
			{Path: []string{"f2.bin"}, Length: 4},
		},
	}
	infoBytes, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	infoSha := sha1.Sum(infoBytes)
	ihHex := metainfo.Hash(infoSha).HexString()

	st := torrentState{
		Id: "sel1", InfoHash: ihHex, Name: "sel-files",
		Status: TorrentStatusDownloading, BaseDir: saveDir, // Selected 留 nil = 全部勾选
	}
	if err := saveTorrentState(dataDir, st); err != nil {
		t.Fatal(err)
	}
	if err := writeTorrentFile(dataDir, ihHex, metainfo.MetaInfo{InfoBytes: infoBytes}); err != nil {
		t.Fatal(err)
	}

	m := initTorrentManagerForTest()
	defer m.close()
	m.restore()

	task := m.findByInfoHash(ihHex)
	if task == nil {
		t.Fatal("restore 后任务应入表")
	}
	task.mu.Lock()
	total, completed := task.selectedCompletionLocked()
	task.mu.Unlock()
	if total != 8 || completed != 0 {
		t.Fatalf("Selected=nil 应退化为全量 (8, 0), got (%d, %d)", total, completed)
	}

	if err := m.selectFiles(task.Id, []int{0}); err != nil {
		t.Fatal(err)
	}
	task.mu.Lock()
	total, completed = task.selectedCompletionLocked()
	fullLength := task.t.Length() // 锁内读取，证明全量与选中量的差异真实存在
	task.mu.Unlock()
	if total != 4 || completed != 0 {
		t.Fatalf("只勾选 file1 时 total 必须只算勾选文件 (4, 0), got (%d, %d)", total, completed)
	}
	if fullLength != 8 {
		t.Fatalf("t.Length() 仍是全量 8（与选中量 4 的差异正是原 bug 核心）, got %d", fullLength)
	}
}

// rebuild 测试共用注意：rebuild 会 go progressLoop()，该循环每秒对活跃任务经
// httpServerOnce.send 调 EventsEmit(appOnce.ctx)；测试二进制 appOnce 为 nil（wails ctx
// 不存在），首个 tick 即 nil 解引用/log.Fatalf 杀掉整个测试进程（同 http_test.go 的预赋值
// 注释）。故 rebuild 返回后必须立即 stopLoop——窗口内只剩 restore 的纯本地 IO，远短于 1s tick。
func TestTorrentManagerRebuildKeepsTasks(t *testing.T) {
	dataDir := t.TempDir()
	oldDir := torrentPersistDir
	torrentPersistDir = func() string { return dataDir }
	defer func() { torrentPersistDir = oldDir }()
	saveDir := t.TempDir()
	globalConfig = &Config{SaveDirectory: saveDir, TorrentTrackers: ""}
	if globalLogger == nil {
		globalLogger = NewLogger(false, "")
	}

	// 双文件双 piece 种子（沿用 F1/B-1 回归的 fixture 模式）：file1="aaaa"、file2="bbbb"
	p1 := sha1.Sum([]byte("aaaa"))
	p2 := sha1.Sum([]byte("bbbb"))
	pieces := make([]byte, 0, len(p1)+len(p2))
	pieces = append(pieces, p1[:]...)
	pieces = append(pieces, p2[:]...)
	info := metainfo.Info{
		Name: "rebuild-files", PieceLength: 4, Pieces: pieces,
		Files: []metainfo.FileInfo{
			{Path: []string{"f1.bin"}, Length: 4},
			{Path: []string{"f2.bin"}, Length: 4},
		},
	}
	infoBytes, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	infoSha := sha1.Sum(infoBytes)
	ihHex := metainfo.Hash(infoSha).HexString()

	// 持久化一个 paused 的 .torrent 任务
	st := torrentState{
		Id: "rb1", InfoHash: ihHex, Name: "rebuild-files",
		Status: TorrentStatusPaused, Selected: []int{0},
		BaseDir: saveDir,
	}
	if err := saveTorrentState(dataDir, st); err != nil {
		t.Fatal(err)
	}
	if err := writeTorrentFile(dataDir, ihHex, metainfo.MetaInfo{InfoBytes: infoBytes}); err != nil {
		t.Fatal(err)
	}
	// 持久化一个 Uri-only 磁力任务（元数据未就绪即退出的形态；伪造 infohash 无真实 peer，
	// 恢复后停留在 metadata，断言因此确定）
	uriState := torrentState{
		Id: "rb2", Uri: "magnet:?xt=urn:btih:0000000000000000000000000000000000000005&dn=rebuild-uri",
		InfoHash: "0000000000000000000000000000000000000005",
		Status:   TorrentStatusMetadata, BaseDir: saveDir,
	}
	if err := saveTorrentState(dataDir, uriState); err != nil {
		t.Fatal(err)
	}

	m := initTorrentManagerForTest()
	defer m.close()
	m.rebuild()
	m.stopLoop() // 见函数头注释：抢在首个 1s tick 前停循环

	paused := m.findByInfoHash(ihHex)
	if paused == nil {
		t.Fatal("rebuild 后 paused 任务应从持久化恢复入表")
	}
	paused.mu.Lock()
	pausedStatus := paused.Status
	paused.mu.Unlock()
	if pausedStatus != TorrentStatusPaused {
		t.Fatalf("rebuild 后 paused 任务应仍 paused, got %s", pausedStatus)
	}

	uriTask := m.findByInfoHash("0000000000000000000000000000000000000005")
	if uriTask == nil {
		t.Fatal("rebuild 后 Uri-only 任务应经重加恢复入表")
	}
	uriTask.mu.Lock()
	uriStatus := uriTask.Status
	uriTask.mu.Unlock()
	if uriStatus != TorrentStatusMetadata {
		t.Fatalf("Uri-only 任务 rebuild 后应重新进入 metadata 等待, got %s", uriStatus)
	}
}

func TestTorrentManagerRebuildRecreatesClient(t *testing.T) {
	// 持久化目录必须固定为一个已创建的目录：rebuild 前后各读一次 torrentPersistDir()，
	// 若每次调用现开 t.TempDir() 会拿到两个不同目录，restore 扫描不到 rebuild 前写入的状态
	dataDir := t.TempDir()
	globalConfig = &Config{SaveDirectory: t.TempDir(), TorrentTrackers: ""}
	if globalLogger == nil {
		globalLogger = NewLogger(false, "")
	}
	oldDir := torrentPersistDir
	torrentPersistDir = func() string { return dataDir }
	defer func() { torrentPersistDir = oldDir }()

	m := initTorrentManagerForTest()
	defer m.close()

	// addNoLock 触发 ensureClient 懒建（测试直接调它本身也是对 add 拆分后原子性的回归）
	if _, err := m.addNoLock("magnet:?xt=urn:btih:0000000000000000000000000000000000000004&dn=rebuild", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	clientA := m.client
	m.mu.Unlock()
	if clientA == nil {
		t.Fatal("addNoLock 后应已懒建 client")
	}

	m.rebuild()
	m.stopLoop() // 见 TestTorrentManagerRebuildKeepsTasks 函数头注释

	m.mu.Lock()
	clientB := m.client
	m.mu.Unlock()
	if clientB == nil {
		t.Fatal("rebuild 后 restore 的 addNoLock 应已重建 client")
	}
	if clientA == clientB {
		t.Fatal("rebuild 后 client 必须是新实例（UpstreamProxy 变更才会生效）")
	}
}

// TestTorrentSelectFilesCancelsStickyPiecePriority 回归 B-1：DownloadAll 会把全部 piece 抬到
// piece 级 Normal 且该优先级粘滞（有效优先级 = max(piece 级, 文件级)），仅靠 SetPriority(File)
// 无法把未勾选文件降回 None——取消勾选形同虚设。修复在 selectFiles 设文件优先级前先
// CancelPieces 清掉 piece 特有优先级。经 restore() 的 Selected=nil + DownloadAll 路径构造
// 粘滞态后验证（不启动 waitMetadata，不发前端事件）。
func TestTorrentSelectFilesCancelsStickyPiecePriority(t *testing.T) {
	dataDir := t.TempDir()
	oldDir := torrentPersistDir
	torrentPersistDir = func() string { return dataDir }
	defer func() { torrentPersistDir = oldDir }()
	saveDir := t.TempDir()
	globalConfig = &Config{SaveDirectory: saveDir, TorrentTrackers: ""}
	if globalLogger == nil {
		globalLogger = NewLogger(false, "")
	}

	// 双文件双 piece 种子（与 F1 回归同构）：file1="aaaa"（piece0）、file2="bbbb"（piece1），
	// PieceLength=4 使文件与 piece 一一对应，断言可直接落到 PieceState
	p1 := sha1.Sum([]byte("aaaa"))
	p2 := sha1.Sum([]byte("bbbb"))
	pieces := make([]byte, 0, len(p1)+len(p2))
	pieces = append(pieces, p1[:]...)
	pieces = append(pieces, p2[:]...)
	info := metainfo.Info{
		Name: "sticky-files", PieceLength: 4, Pieces: pieces,
		Files: []metainfo.FileInfo{
			{Path: []string{"f1.bin"}, Length: 4},
			{Path: []string{"f2.bin"}, Length: 4},
		},
	}
	infoBytes, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	infoSha := sha1.Sum(infoBytes)
	ihHex := metainfo.Hash(infoSha).HexString()

	// Selected=nil + downloading → restore 走 DownloadAll()，全部 piece 被抬到 piece 级 Normal
	// （这正是修复前用户"先全选下载、后取消勾选"会进入的粘滞态）
	st := torrentState{
		Id: "sticky1", InfoHash: ihHex, Name: "sticky-files",
		Status: TorrentStatusDownloading, BaseDir: saveDir,
	}
	if err := saveTorrentState(dataDir, st); err != nil {
		t.Fatal(err)
	}
	if err := writeTorrentFile(dataDir, ihHex, metainfo.MetaInfo{InfoBytes: infoBytes}); err != nil {
		t.Fatal(err)
	}

	m := initTorrentManagerForTest()
	defer m.close()
	m.restore()

	task := m.findByInfoHash(ihHex)
	if task == nil {
		t.Fatal("restore 后任务应入表")
	}

	// 空选拒绝：空数组会存成 Selected=nil，语义反转为"全部勾选"
	if err := m.selectFiles(task.Id, []int{}); err == nil {
		t.Fatal("空勾选列表应返回 error")
	}

	// 只勾 file1：file2 所在 piece（index 1）必须真正降回 None（修复前因 DownloadAll 的
	// 粘滞 piece 优先级仍为 Normal——正是 B-1），file1 的 piece0 保持 Normal
	if err := m.selectFiles(task.Id, []int{0}); err != nil {
		t.Fatal(err)
	}
	// piece 有效优先级在异步存储完成校验（storageCompletionOk）落定前会被上游
	// ignoreForRequests 钳为 None（piece.effectivePriority 语义），selectFiles 后立即
	// 读取有一定概率把 p0 误读成 None（本用例在干净树上亦偶发 flaky，根因即此）。
	// 轮询等终态落定：p0 必为 Normal（f0 文件级驱动）、p1 必为 None（B-1 修复点）
	deadline := time.Now().Add(5 * time.Second)
	for {
		task.mu.Lock()
		p0 := task.t.PieceState(0).Priority
		p1Priority := task.t.PieceState(1).Priority
		task.mu.Unlock()
		if p0 == torrent.PiecePriorityNormal && p1Priority == torrent.PiecePriorityNone {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("勾选文件 piece 应保持 Normal 且未勾选应为 None, got p0=%v p1=%v", p0, p1Priority)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestRestoreUriOnlyTransientFailureKeepsState 回归九评 F2：Uri-only 任务重加失败（瞬态：
// 下载目录为空/暂不可用、client 创建失败等）必须保留状态文件。旧代码删除后继续——
// restore 期间 client 级故障持续时会连环删光全部 Uri-only 状态，把"暂时加不回来"
// 升级成"永久丢失任务条目"，且热重建使该路径在运行期可达。
func TestRestoreUriOnlyTransientFailureKeepsState(t *testing.T) {
	dataDir := t.TempDir()
	oldDir := torrentPersistDir
	torrentPersistDir = func() string { return dataDir }
	defer func() { torrentPersistDir = oldDir }()
	// SaveDirectory 为空 → addNoLock 必失败（瞬态错误的最简形态）
	globalConfig = &Config{SaveDirectory: "", TorrentTrackers: ""}
	if globalLogger == nil {
		globalLogger = NewLogger(false, "")
	}

	ihHex := "2222222222222222222222222222222222222222"
	st := torrentState{
		Id: "keep1", Uri: "magnet:?xt=urn:btih:" + ihHex + "&dn=keep",
		InfoHash: ihHex, Status: TorrentStatusMetadata,
	}
	if err := saveTorrentState(dataDir, st); err != nil {
		t.Fatal(err)
	}

	m := initTorrentManagerForTest()
	defer m.close()
	m.restore()

	if _, ok := loadTorrentState(dataDir, ihHex); !ok {
		t.Fatal("瞬态失败后状态文件必须保留（下次启动/热重建自动重试）")
	}
}

// TestRestoreCorruptTorrentDropped 回归九评 F3：.torrent 信封可解析但 info bytes 过不了
// 校验（bencode 反序列化或 validateInfo，如 pieces 长度非 20 倍数——旧版非原子写遗留的
// 损坏形态）时，AddTorrentOpt 静默丢弃 setInfoBytesLocked 的错误（client.go 不接其 err），
// GotInfo 永不关闭——旧代码超时分支只 continue 不 Drop，坏种子成为永久驻留 client 的
// 僵尸 torrent（继续 announce、无任务行不可取消），且每次启动/热重建都串行白等一轮超时。
// 注意 v1-only infohash 与 info bytes 不符在 hashInfoBytes 中不报错（嵌套 if 落空返回
// nil，info 照设）——构造损坏必须走 validateInfo 失败路径。
func TestRestoreCorruptTorrentDropped(t *testing.T) {
	dataDir := t.TempDir()
	oldDir := torrentPersistDir
	torrentPersistDir = func() string { return dataDir }
	defer func() { torrentPersistDir = oldDir }()
	saveDir := t.TempDir()
	globalConfig = &Config{SaveDirectory: saveDir, TorrentTrackers: ""}
	if globalLogger == nil {
		globalLogger = NewLogger(false, "")
	}

	// 坏种子：字段类型均合法（bencode 反序列化通过），但 pieces 5 字节非 20 倍数 →
	// validateInfo 报 "pieces has invalid length" → setInfo 失败 → info 永不就绪
	badInfo := metainfo.Info{Name: "bad-files", Length: 4, PieceLength: 4, Pieces: []byte("xxxxx")}
	badInfoBytes, err := bencode.Marshal(badInfo)
	if err != nil {
		t.Fatal(err)
	}
	infoSha := sha1.Sum(badInfoBytes)
	ihHex := metainfo.Hash(infoSha).HexString() // 用坏 info 的真实哈希，键名与内容自洽
	st := torrentState{Id: "bad1", InfoHash: ihHex, Status: TorrentStatusDownloading, BaseDir: saveDir}
	if err := saveTorrentState(dataDir, st); err != nil {
		t.Fatal(err)
	}
	if err := writeTorrentFile(dataDir, ihHex, metainfo.MetaInfo{InfoBytes: badInfoBytes}); err != nil {
		t.Fatal(err)
	}

	oldTimeout := restoreGotInfoTimeout
	restoreGotInfoTimeout = 200 * time.Millisecond
	defer func() { restoreGotInfoTimeout = oldTimeout }()

	m := initTorrentManagerForTest()
	defer m.close()
	m.restore()

	// 持久化已删（否则下次启动/热重建再白等一轮超时）
	if _, ok := loadTorrentState(dataDir, ihHex); ok {
		t.Fatal("确定性损坏的种子状态应被删除")
	}
	if _, err := os.Stat(filepath.Join(dataDir, ihHex+".torrent")); !os.IsNotExist(err) {
		t.Fatal("确定性损坏的 .torrent 应被删除")
	}
	// 僵尸 torrent 已 Drop（client 内不残留、不可见不可取消的问题源头已消除）
	m.mu.Lock()
	cl := m.client
	m.mu.Unlock()
	if cl == nil {
		t.Fatal("restore 应已建 client")
	}
	if n := len(cl.Torrents()); n != 0 {
		t.Fatalf("坏种子必须 Drop，client 内不应残留 torrent, got %d", n)
	}
	if m.findByInfoHash(ihHex) != nil {
		t.Fatal("坏种子不应入表")
	}
}

// TestProgressLoopMarksDone 回归九评测试缺口：此前所有 rebuild/restore 系测试都在首个
// 1s tick 前 stopLoop，progressLoop 的完成判定（downloading → done 迁移、终态视图缓存、
// 持久化、Drop 停做种）从未被任何测试真实驱动——把完成判定改回旧的全量判定整套测试仍全绿。
// 本用例预置"磁盘数据 + piece 完成标记"，让 restore 后 selectedCompletion 立即满量，
// 真实跑过 tick 断言全部终态副作用。
func TestProgressLoopMarksDone(t *testing.T) {
	dataDir := t.TempDir()
	oldDir := torrentPersistDir
	torrentPersistDir = func() string { return dataDir }
	defer func() { torrentPersistDir = oldDir }()
	saveDir := t.TempDir()
	globalConfig = &Config{SaveDirectory: saveDir, TorrentTrackers: ""}
	if globalLogger == nil {
		globalLogger = NewLogger(false, "")
	}

	infoBytes, ihHex := buildTwoFileTorrent(t, "tick-done")
	var info metainfo.Info
	if err := bencode.Unmarshal(infoBytes, &info); err != nil {
		t.Fatal(err)
	}
	// 磁盘数据（file 布局 <saveDir>/<name>/<path>）+ piece 完成标记（client 添加 torrent
	// 时从完成 DB 初始化 piece 状态，不对磁盘重哈希校验）
	contents := []string{"aaaa", "bbbb"}
	for i, f := range info.Files {
		p := filepath.Join(saveDir, info.Name, filepath.Join(f.Path...))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(contents[i]), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var ih metainfo.Hash
	if err := ih.FromHexString(ihHex); err != nil {
		t.Fatal(err)
	}
	s := storage.NewFile(saveDir)
	ti, err := s.OpenTorrent(context.Background(), &info, ih)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < info.NumPieces(); i++ {
		if err := ti.Piece(info.Piece(i)).MarkComplete(); err != nil {
			t.Fatal(err)
		}
	}
	ti.Close()
	s.Close() // 先于 restore 关闭，避免与 storageFor 打开同一完成 DB 竞争

	st := torrentState{Id: "tick1", InfoHash: ihHex, Name: "tick-done", Status: TorrentStatusDownloading, BaseDir: saveDir}
	if err := saveTorrentState(dataDir, st); err != nil {
		t.Fatal(err)
	}
	if err := writeTorrentFile(dataDir, ihHex, metainfo.MetaInfo{InfoBytes: infoBytes}); err != nil {
		t.Fatal(err)
	}

	m := initTorrentManagerForTest()
	defer m.close()
	m.startupRestore()

	task := m.findByInfoHash(ihHex)
	if task == nil {
		t.Fatal("restore 后任务应入表")
	}
	// 手动起进度循环（newTorrentManager 不自动起；事件发送被 send 的未就绪守卫静默丢弃）
	go m.progressLoop()
	defer m.stopLoop()

	deadline := time.Now().Add(5 * time.Second)
	for {
		task.mu.Lock()
		status, tAlive, hasFinal := task.Status, task.t != nil, task.hasFinal
		task.mu.Unlock()
		if status == TorrentStatusDone {
			if tAlive {
				t.Fatal("done 后 task.t 必须 Drop 置 nil（停做种）")
			}
			if !hasFinal {
				t.Fatal("done 应缓存终态视图（t=nil 后 list 仍显示 100%）")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("progressLoop 应在首个 tick 将已完成任务迁移为 done, got %s", status)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// done 迁移同步持久化（重启后按 done 恢复，不再误判 downloading）
	got, ok := loadTorrentState(dataDir, ihHex)
	if !ok || got.Status != TorrentStatusDone {
		t.Fatalf("done 迁移应同步持久化, got %+v ok=%v", got, ok)
	}
}

// buildTwoFileTorrent 离线构造双文件双 piece 最小种子（file1="aaaa"→piece0、file2="bbbb"→piece1，
// PieceLength=4 使文件与 piece 一一对应），返回 infoBytes 与 infohash hex。八评重建系列测试共用。
func buildTwoFileTorrent(t *testing.T, name string) (infoBytes []byte, ihHex string) {
	t.Helper()
	p1 := sha1.Sum([]byte("aaaa"))
	p2 := sha1.Sum([]byte("bbbb"))
	pieces := make([]byte, 0, len(p1)+len(p2))
	pieces = append(pieces, p1[:]...)
	pieces = append(pieces, p2[:]...)
	info := metainfo.Info{
		Name: name, PieceLength: 4, Pieces: pieces,
		Files: []metainfo.FileInfo{
			{Path: []string{"f1.bin"}, Length: 4},
			{Path: []string{"f2.bin"}, Length: 4},
		},
	}
	infoBytes, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	infoSha := sha1.Sum(infoBytes)
	return infoBytes, metainfo.Hash(infoSha).HexString()
}

// TestRebuildKeepsSelectedPriority 回归八评测试缺口：Selected 优先级必须穿过重建保持
// （B-1 经 restore 的回归路径）。持久化 Selected=[0] 的双文件双 piece 任务 →
// startupRestore 后 piece0=Normal/piece1=None → rebuild 后再次断言勾选未被顶回全选。
func TestRebuildKeepsSelectedPriority(t *testing.T) {
	dataDir := t.TempDir()
	oldDir := torrentPersistDir
	torrentPersistDir = func() string { return dataDir }
	defer func() { torrentPersistDir = oldDir }()
	saveDir := t.TempDir()
	globalConfig = &Config{SaveDirectory: saveDir, TorrentTrackers: ""}
	if globalLogger == nil {
		globalLogger = NewLogger(false, "")
	}

	infoBytes, ihHex := buildTwoFileTorrent(t, "keep-sel")
	st := torrentState{
		Id: "keep1", InfoHash: ihHex, Name: "keep-sel",
		Status: TorrentStatusDownloading, Selected: []int{0}, BaseDir: saveDir,
	}
	if err := saveTorrentState(dataDir, st); err != nil {
		t.Fatal(err)
	}
	if err := writeTorrentFile(dataDir, ihHex, metainfo.MetaInfo{InfoBytes: infoBytes}); err != nil {
		t.Fatal(err)
	}

	m := initTorrentManagerForTest()
	defer m.close()
	m.startupRestore() // 走 Startup 的真实路径（持 addMu），而非裸 restore

	assertPriorities := func(stage string) {
		t.Helper()
		task := m.findByInfoHash(ihHex)
		if task == nil {
			t.Fatalf("%s: 任务应在表中", stage)
		}
		// piece 有效优先级在存储完成校验（storageCompletionOk）落定前会被上游暂钳为
		// None，轮询等终态（同 TestTorrentSelectFilesCancelsStickyPiecePriority 的说明）
		deadline := time.Now().Add(5 * time.Second)
		for {
			task.mu.Lock()
			p0 := task.t.PieceState(0).Priority
			p1Priority := task.t.PieceState(1).Priority
			task.mu.Unlock()
			if p0 == torrent.PiecePriorityNormal && p1Priority == torrent.PiecePriorityNone {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: 勾选优先级未保持（B-1 经 restore 的回归路径）, p0=%v p1=%v", stage, p0, p1Priority)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	assertPriorities("startupRestore 后")

	m.rebuild()
	m.stopLoop() // 见 TestTorrentManagerRebuildKeepsTasks 函数头注释
	assertPriorities("rebuild 后")
}

// TestRebuildDoneTaskNotRestarted 回归八评测试缺口：done 任务重建后不得重启下载——
// restore 的 done 分支只缓存终态视图并 Drop（restore 会经 httpServerOnce.send 发终态事件，
// 测试二进制 appOnce 为 nil，send 的未就绪守卫将其静默丢弃）。
func TestRebuildDoneTaskNotRestarted(t *testing.T) {
	dataDir := t.TempDir()
	oldDir := torrentPersistDir
	torrentPersistDir = func() string { return dataDir }
	defer func() { torrentPersistDir = oldDir }()
	saveDir := t.TempDir()
	globalConfig = &Config{SaveDirectory: saveDir, TorrentTrackers: ""}
	if globalLogger == nil {
		globalLogger = NewLogger(false, "")
	}

	infoBytes, ihHex := buildTwoFileTorrent(t, "done-files")
	st := torrentState{
		Id: "done1", InfoHash: ihHex, Name: "done-files",
		Status: TorrentStatusDone, BaseDir: saveDir, // Selected 留 nil = 全部
	}
	if err := saveTorrentState(dataDir, st); err != nil {
		t.Fatal(err)
	}
	if err := writeTorrentFile(dataDir, ihHex, metainfo.MetaInfo{InfoBytes: infoBytes}); err != nil {
		t.Fatal(err)
	}

	m := initTorrentManagerForTest()
	defer m.close()
	m.rebuild()
	m.stopLoop() // 见 TestTorrentManagerRebuildKeepsTasks 函数头注释

	task := m.findByInfoHash(ihHex)
	if task == nil {
		t.Fatal("rebuild 后 done 任务应经 restore 恢复入表（终态视图展示用）")
	}
	task.mu.Lock()
	status, tAlive := task.Status, task.t != nil
	task.mu.Unlock()
	if status != TorrentStatusDone {
		t.Fatalf("done 任务重建后应仍为 done, got %s", status)
	}
	if tAlive {
		t.Fatal("done 任务重建后不得重启下载（task.t 必须为 nil，restore 的 done 分支已 Drop）")
	}
}

// TestDoubleRebuild 回归八评测试缺口：连续两次 rebuild 不 panic（quit chan 轮转、
// 二次 rebuild 与首走完全同路径），Uri-only 任务仍在表且重新进入 metadata 等待。
func TestDoubleRebuild(t *testing.T) {
	dataDir := t.TempDir()
	oldDir := torrentPersistDir
	torrentPersistDir = func() string { return dataDir }
	defer func() { torrentPersistDir = oldDir }()
	saveDir := t.TempDir()
	globalConfig = &Config{SaveDirectory: saveDir, TorrentTrackers: ""}
	if globalLogger == nil {
		globalLogger = NewLogger(false, "")
	}

	// Uri-only 磁力任务（伪造 infohash 无真实 peer，恢复后停留在 metadata，断言因此确定）
	uriState := torrentState{
		Id: "dbl1", Uri: "magnet:?xt=urn:btih:0000000000000000000000000000000000000006&dn=double",
		InfoHash: "0000000000000000000000000000000000000006",
		Status:   TorrentStatusMetadata, BaseDir: saveDir,
	}
	if err := saveTorrentState(dataDir, uriState); err != nil {
		t.Fatal(err)
	}

	m := initTorrentManagerForTest()
	defer m.close()
	m.rebuild()
	m.stopLoop() // 见 TestTorrentManagerRebuildKeepsTasks 函数头注释
	m.rebuild()  // 二次 rebuild：quit 已轮转一次，验证无 double-close/僵尸循环
	m.stopLoop()

	task := m.findByInfoHash("0000000000000000000000000000000000000006")
	if task == nil {
		t.Fatal("两次 rebuild 后 Uri-only 任务应仍在表")
	}
	task.mu.Lock()
	status := task.Status
	task.mu.Unlock()
	if status != TorrentStatusMetadata {
		t.Fatalf("Uri-only 任务两次 rebuild 后应重新进入 metadata 等待, got %s", status)
	}
}

// TestCloseThenRebuildNoRevive 回归八评测试缺口：OnExit close 后 rebuild 不得复活管理器——
// closed 哨兵使 rebuild 直接返回，不得换新 quit chan 重起进度循环、不得恢复任务入表。
// 本测试不 defer close（close 本身是被测路径，close 后无资源需要再回收）。
func TestCloseThenRebuildNoRevive(t *testing.T) {
	dataDir := t.TempDir()
	oldDir := torrentPersistDir
	torrentPersistDir = func() string { return dataDir }
	defer func() { torrentPersistDir = oldDir }()
	globalConfig = &Config{SaveDirectory: t.TempDir(), TorrentTrackers: ""}
	if globalLogger == nil {
		globalLogger = NewLogger(false, "")
	}

	m := initTorrentManagerForTest()
	// addNoLock 伪造磁力触发 client 懒建并持久化（rebuild 若复活会经 restore 拉回该任务）
	if _, err := m.addNoLock("magnet:?xt=urn:btih:0000000000000000000000000000000000000007&dn=closed", ""); err != nil {
		t.Fatal(err)
	}

	m.close()
	m.rebuild() // close 后的 rebuild：closed 哨兵应使其直接返回

	m.mu.Lock()
	closed, quit := m.closed, m.quit
	m.mu.Unlock()
	if !closed {
		t.Fatal("close 后 closed 哨兵应已置位")
	}
	if quit != nil {
		t.Fatal("close 后 rebuild 不得换新 quit chan 复活进度循环")
	}
	// close 保留任务条目（终态视图展示），但 t 已 Drop 置 nil；rebuild 若未被哨兵拦截会经
	// restore 重新 AddTorrentOpt 拉活 torrent——t 必须仍为 nil
	task := m.findByInfoHash("0000000000000000000000000000000000000007")
	if task == nil {
		t.Fatal("close 后任务条目应保留（终态视图），不应被清除")
	}
	task.mu.Lock()
	tAlive := task.t != nil
	task.mu.Unlock()
	if tAlive {
		t.Fatal("close 后 rebuild 不得经 restore 重新拉活 torrent（task.t 应保持 nil）")
	}
}

// TestRebuildConcurrentWithAdd 回归八评测试缺口（-race 下跑）：并发 add 与 rebuild 不得
// 数据竞态、不得 panic。goroutine 故意不持 addMu 直接调 addNoLock——模拟"未来无锁调用方"，
// 正是 addNoLock 内 m.mu 下捕获 client（纵深防御）覆盖的场景：修复前 -race 直接报
// m.client 的读写竞态、运气差时 nil 解引用 panic 杀死测试进程。正常 API 路径（add/
// startupRestore/rebuild 自身）由 addMu 串行兜底，本测试防守的是防御层本身。
func TestRebuildConcurrentWithAdd(t *testing.T) {
	dataDir := t.TempDir()
	oldDir := torrentPersistDir
	torrentPersistDir = func() string { return dataDir }
	defer func() { torrentPersistDir = oldDir }()
	saveDir := t.TempDir()
	globalConfig = &Config{SaveDirectory: saveDir, TorrentTrackers: ""}
	if globalLogger == nil {
		globalLogger = NewLogger(false, "")
	}

	m := initTorrentManagerForTest()
	defer m.close()

	const goroutines = 5
	const iterations = 100
	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			// %040d 的十进制数字同为合法 hex，各 goroutine 独立 infohash（重复 uri 幂等去重）；
			// 从 g+1 起——g=0 会拼出全零 infohash，anacrolix AddTorrentOpt 对其 panicif.Zero
			uri := fmt.Sprintf("magnet:?xt=urn:btih:%040d&dn=conc", g+1)
			for i := 0; i < iterations; i++ {
				// 错误不影响断言：client 被 rebuild 拆除瞬间的防御性拒绝是预期分支
				_, _ = m.addNoLock(uri, "")
			}
		}(g)
	}

	time.Sleep(2 * time.Millisecond) // 让 goroutine 先跑起来，确保与 rebuild 真重叠
	m.rebuild()
	m.stopLoop() // 见 TestTorrentManagerRebuildKeepsTasks 函数头注释
	wg.Wait()

	if n := len(m.list()); n == 0 {
		t.Fatal("并发 rebuild 后任务表不应为空")
	}
}
