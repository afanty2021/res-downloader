package core

import (
	"crypto/sha1"
	"encoding/base32"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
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
