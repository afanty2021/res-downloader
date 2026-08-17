package core

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
	"github.com/matoous/go-nanoid/v2"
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

// torrentProxied 是"HTTP 代理是否生效"的唯一判定：UpstreamProxy 非空且 url.Parse 成功。
// ensureClient 的 HTTPProxy/NoDHT 与 filterUDPTrackers 的过滤键必须同据此函数——此前
// filter 键只看"非空"、NoDHT 只看"解析成功"，代理解析失败时出现"直连 + DHT 开 +
// UDP tracker 却被过滤"的矛盾态：用户以为走了代理，实际全部流量直连。
// 注意 url.Parse 对无 scheme 的垃圾串（如 "myproxy:8080"）会以 opaque 形式解析成功，
// 仍按代理处理（HTTPProxy 指向坏代理 → announce 失败，fail-closed，隐私安全方向）
func torrentProxied() (*url.URL, bool) {
	if globalConfig.UpstreamProxy == "" {
		return nil, false
	}
	u, err := url.Parse(globalConfig.UpstreamProxy)
	if err != nil {
		return nil, false
	}
	return u, true
}

// filterUDPTrackers 在配置 HTTP 代理时剔除 UDP tracker：UDP announce 不走代理，会泄露
// 真实 IP（与 ensureClient 禁 DHT 同因；局限：peer 间直连仍不经代理）。tier 内逐条过滤，
// 混合 tier（如 .torrent 的 announce-list [udp://a, http://b]）保留非 UDP 部分
func filterUDPTrackers(tiers [][]string, proxied bool) [][]string {
	if !proxied {
		return tiers
	}
	kept := make([][]string, 0, len(tiers))
	for _, tier := range tiers {
		urls := make([]string, 0, len(tier))
		for _, tr := range tier {
			if !strings.HasPrefix(tr, "udp://") {
				urls = append(urls, tr)
			}
		}
		if len(urls) > 0 {
			kept = append(kept, urls)
		}
	}
	return kept
}

const (
	torrentMetadataTimeout = 5 * time.Minute
	torrentProgressEvent   = "torrentProgress"
	torrentMetadataEvent   = "torrentMetadata"
)

// restoreGotInfoTimeout 是 restore 对 .torrent 任务的 GotInfo 等待上限；变量化便于测试
// 缩短（九评 F3 用例）。InfoBytes 由 AddTorrentOpt 同步校验，合法时返回前 GotInfo 已
// 关闭，超时即确定性损坏——30s 只是宽裕的兜底
var restoreGotInfoTimeout = 30 * time.Second

// torrentManagerOnce 的 var 声明加进 app.go 的 var 块（与 appOnce/resourceOnce/httpServerOnce
// 等其他单例变量并列，仓库惯例——它们都在 app.go 声明、各自文件里 init）；
// initTorrentManager / newTorrentManager 放 torrent.go，风格同 resource.go 的 nil 检查赋值（不用 sync.Once）
type TorrentManager struct {
	client   *torrent.Client
	tasks    sync.Map                            // Id -> *TorrentTask
	storages map[string]storage.ClientImplCloser // 按 BaseDir 缓存共享存储，防同目录 piece-completion 锁竞争
	mu       sync.Mutex                          // 保护 storages 与 client 懒初始化（并发首次 add 会竞写 client）
	// addMu 闭合并发添加同 infohash 双任务的 check-then-act 窗口（findByInfoHash 判存与
	// tasks.Store 之间）；锁序恒为 addMu → m.mu → task.mu 单向，任何路径不得反向获取
	addMu sync.Mutex
	// closed 由 m.mu 保护：OnExit 的 close() 置位后 rebuild 不得复活管理器
	// （换新 quit chan 重起进度循环、重开 client、经 restore 拉回任务）
	closed bool
	quit   chan struct{}
}

type TorrentTask struct {
	mu         sync.Mutex // 元数据 goroutine、进度 ticker、API handler 三方并发读写
	Id         string
	Uri        string // magnet 原文；add 即持久化，metadata 阶段重启恢复用
	InfoHash   string // HexString() 归一化 40 位小写 hex
	Name       string // 元数据前取 dn=；GotInfo 后改取 t.Name()（info 名）
	Status     string
	BaseDir    string // 添加时刻的 SaveDirectory
	SavePath   string // GotInfo 后 = Join(BaseDir, Name)
	Message    string
	Selected   []int            // nil = 全部
	t          *torrent.Torrent // 终态后置 nil，杜绝 Drop 后使用
	cancelMeta context.CancelFunc
	lastBytes  int64
	speed      int64
	hasFinal   bool // done 终态视图已缓存：t=nil 后 list/刷新页面仍显示 100% 而非清零
	finalView  TorrentTaskView
}

type TorrentTaskView struct {
	Id            string `json:"Id"`
	Name          string `json:"Name"`
	Status        string `json:"Status"`
	Progress      int    `json:"Progress"`
	TotalSize     int64  `json:"TotalSize"`
	CompletedSize int64  `json:"CompletedSize"`
	Speed         int64  `json:"Speed"`
	Peers         int    `json:"Peers"`
	SavePath      string `json:"SavePath"`
	Message       string `json:"Message"`
}

type TorrentFileInfo struct {
	Index    int    `json:"Index"`
	Path     string `json:"Path"`
	Size     int64  `json:"Size"`
	Selected bool   `json:"Selected"`
}

// torrentManagerInitMu 防 config.go 的 rebuild 触发（setConfig 改 UpstreamProxy）与
// Startup 首调并发进入 check-then-act 窗口（torrentManagerOnce 的读-判-写非原子）建出双实例
var torrentManagerInitMu sync.Mutex

func initTorrentManager() *TorrentManager {
	torrentManagerInitMu.Lock()
	defer torrentManagerInitMu.Unlock()
	if torrentManagerOnce == nil {
		torrentManagerOnce = newTorrentManager()
		go torrentManagerOnce.progressLoop() // Task 6 实现
	}
	return torrentManagerOnce
}

// initTorrentManagerForTest 供测试构造隔离实例（不污染全局单例）
func initTorrentManagerForTest() *TorrentManager {
	return newTorrentManager()
}

func newTorrentManager() *TorrentManager {
	return &TorrentManager{
		storages: map[string]storage.ClientImplCloser{},
		quit:     make(chan struct{}),
	}
}

// newTorrentClientConfig 便于测试替换（如 ListenPort=0 随机端口，避免与运行中实例的 42069 冲突）
var newTorrentClientConfig = torrent.NewDefaultClientConfig

func (m *TorrentManager) ensureClient() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.client != nil {
		return nil
	}
	cfg := newTorrentClientConfig()
	cfg.Seed = false
	cfg.ListenPort = 0                 // 随机端口：默认 42069 会与本机其他 BT 客户端/应用实例冲突
	cfg.NoDefaultPortForwarding = true // 禁 UPnP 自动打洞：下载工具不应擅改用户路由器的端口映射
	// NewClient 对 nil DefaultStorage 会 storage.NewFile(cfg.DataDir) 兜底，且 NewFile 会
	// **立即**打开该目录的 piece-completion DB（file-client.go: NewFile→pieceCompletionForDir）
	// 并持有整个 client 生命周期。DataDir 绝不能指向 SaveDirectory：storageFor 会对同一目录
	// 再开一次，非 cgo 构建（bolt，如 Windows 交叉编译）第二次 open 按 flock 互斥超时失败，
	// 静默退化为内存版 piece-completion——重启/热重建后未完成 piece 全部重校验重下（九评 A）。
	// 指向持久化目录下的独立子目录：与任何 SaveDirectory 都不重叠（scanTorrentStates 跳过
	// 子目录，互不干扰），也不再往用户下载目录丢 .torrent.db。每个 AddTorrentOpt 均显式传
	// Storage，该兜底存储不会被真实使用
	cfg.DataDir = filepath.Join(torrentPersistDir(), "client-data")
	if u, ok := torrentProxied(); ok {
		cfg.HTTPProxy = http.ProxyURL(u) // 函数类型，不能直接赋 *url.URL
		// DHT 走 UDP，不经 HTTP 代理，会泄露真实 IP，配置代理时禁用；UDP tracker 同理，
		// 在 add/restore 的 tracker 合并处过滤 udp:// 条目（局限：peer 间直连仍不经代理）
		cfg.NoDHT = true
	} else if globalConfig.UpstreamProxy != "" {
		// 解析失败不致命：降级直连并留日志（原先静默忽略，用户无从得知代理未生效）；
		// 此刻 DHT 保持开启、UDP tracker 也不再过滤——与直连的实际行为一致
		_, err := url.Parse(globalConfig.UpstreamProxy)
		globalLogger.Esg(err, "解析 UpstreamProxy 失败，磁力客户端将直连")
	}
	cl, err := torrent.NewClient(cfg)
	if err != nil {
		return err
	}
	m.client = cl
	return nil
}

func (m *TorrentManager) storageFor(dir string) (storage.ClientImpl, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.storages[dir]; ok {
		return s, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	s := storage.NewFile(dir) // 单/多文件数据均在 <dir>/<torrentName>/ 下
	m.storages[dir] = s
	return s, nil
}

func (m *TorrentManager) findByInfoHash(ih string) *TorrentTask {
	var found *TorrentTask
	m.tasks.Range(func(_, v any) bool {
		if task := v.(*TorrentTask); task.InfoHash == ih {
			found = task
			return false
		}
		return true
	})
	return found
}

func (m *TorrentManager) add(uri, filePath string) (string, error) {
	m.addMu.Lock() // 闭合并发同 infohash 双任务的 check-then-act 窗口；锁序见 addMu 字段注释
	defer m.addMu.Unlock()
	return m.addNoLock(uri, filePath)
}

// addNoLock 是 add 的实现体，调用方必须已持 addMu。单独成函数是因为 rebuild 持 addMu
// 调 restore、restore 再重加 Uri-only 任务——若此处（或 restore）重取 addMu 会自己锁死自己
func (m *TorrentManager) addNoLock(uri, filePath string) (string, error) {
	var (
		infoHash       metainfo.Hash
		sourceTrackers [][]string
		displayName    string
		infoBytes      []byte
	)

	switch {
	case uri != "":
		mag, err := metainfo.ParseMagnetUri(uri)
		if err != nil {
			return "", fmt.Errorf("磁力链接不合法: %v", err)
		}
		infoHash = mag.InfoHash
		if len(mag.Trackers) > 0 {
			sourceTrackers = append(sourceTrackers, mag.Trackers)
		}
		displayName = mag.DisplayName
	case filePath != "":
		mi, err := metainfo.LoadFromFile(filePath) // 路径版；Load 接 io.Reader
		if err != nil {
			return "", fmt.Errorf("读取种子文件失败: %v", err)
		}
		infoHash = mi.HashInfoBytes() // .torrent 任务取 InfoHash，防 AddTorrentOpt 缺省 panic
		infoBytes = []byte(mi.InfoBytes)
		sourceTrackers = append(sourceTrackers, [][]string(mi.AnnounceList)...)
		if mi.Announce != "" {
			sourceTrackers = append(sourceTrackers, []string{mi.Announce})
		}
	default:
		return "", errors.New("uri 与 filePath 不能同时为空")
	}

	ihKey := infoHash.HexString() // base32 btih 亦归一为 40 位小写 hex
	if old := m.findByInfoHash(ihKey); old != nil {
		old.mu.Lock()
		oldStatus := old.Status
		old.mu.Unlock()
		if oldStatus != TorrentStatusError {
			return old.Id, nil // 幂等
		}
		// error 任务（元数据超时等）已死，spec 承诺"可重新添加"：先移除死任务再走全新添加；
		// 忽略 cancel 返回错误——最坏情形任务已出表，继续添加即可
		_ = m.cancel(old.Id, false)
	}

	baseDir := globalConfig.SaveDirectory
	if baseDir == "" {
		return "", errors.New("请先在设置中配置下载目录")
	}
	if err := m.ensureClient(); err != nil {
		return "", fmt.Errorf("创建下载客户端失败: %v", err)
	}
	// m.mu 下捕获 client 局部引用：正常路径调用方已持 addMu（与 rebuild/close 串行兜底），
	// 此处是给未来无锁调用方的纵深防御——裸读 m.client 撞上 rebuild/close 置 nil 是
	// nil 解引用 panic，会杀死整个 wails 进程
	m.mu.Lock()
	client := m.client
	m.mu.Unlock()
	if client == nil {
		return "", errors.New("下载客户端已关闭")
	}
	st, err := m.storageFor(baseDir)
	if err != nil {
		return "", err
	}

	opts := torrent.AddTorrentOpts{ // 该结构体无 Trackers/DisplayName 字段
		InfoHash: infoHash, // metainfo.Hash 是 infohash.T 的类型别名，直接赋值
		Storage:  st,
	}
	if infoBytes != nil {
		opts.InfoBytes = infoBytes
	}
	// AddTorrentOpt 实际签名返回 (t *Torrent, new bool) 两个值、无 error（v1.61.0，勿写三返回值）
	t, isNew := client.AddTorrentOpt(opts)
	if !isNew {
		// 合并入 client 内既有 torrent：加固 findByInfoHash 的 check-then-act 并发窗口
		if old := m.findByInfoHash(ihKey); old != nil {
			return old.Id, nil
		}
	}

	id, _ := gonanoid.New()
	task := &TorrentTask{
		Id:       id,
		Uri:      uri,
		InfoHash: ihKey,
		Name:     displayName,
		Status:   TorrentStatusMetadata,
		BaseDir:  baseDir,
		t:        t,
	}
	ctx, cancel := context.WithCancel(context.Background())
	task.cancelMeta = cancel
	m.tasks.Store(id, task)

	// tracker：add 后、等 GotInfo 前立即加——元数据阶段就要靠 tracker 找 peer（BEP 9）
	allTrackers := append(sourceTrackers, parseTrackerList(globalConfig.TorrentTrackers)...)
	_, proxied := torrentProxied() // 与 ensureClient 的 NoDHT 同键（防解析失败时的矛盾态）
	allTrackers = filterUDPTrackers(allTrackers, proxied)
	if len(allTrackers) > 0 {
		t.AddTrackers(allTrackers)
	}
	if displayName != "" {
		t.SetDisplayName(displayName) // 仅 info 不可用时生效，GotInfo 后以 t.Name() 为准
	}

	if err := saveTorrentState(torrentPersistDir(), task.state()); err != nil { // add 即持久化（metadata 阶段可恢复）
		globalLogger.Esg(err, "save torrent state on add")
	}

	go m.waitMetadata(ctx, task, t) // t 作参数传入，避免不持锁读 task.t 的数据竞态
	return id, nil
}

func (m *TorrentManager) waitMetadata(ctx context.Context, task *TorrentTask, t *torrent.Torrent) {
	defer task.cancelMeta() // GotInfo/超时正常结束时释放 ctx（cancel 幂等，迟到调用无害；不改取消语义）
	select {
	case <-t.GotInfo():
		dir := torrentPersistDir()
		task.mu.Lock()
		if task.t == nil || task.Status == TorrentStatusDone || task.Status == TorrentStatusError {
			task.mu.Unlock()
			return // 已取消，避免与 cancel 的 Drop 竞写
		}
		task.Name = task.t.Name() // info 名，不用 dn=：磁盘目录用 BestName，沿用 dn= 会指向错误路径
		task.SavePath = filepath.Join(task.BaseDir, task.Name)
		task.Status = TorrentStatusDownloading
		task.t.DownloadAll()    // 默认全选，用户可在弹窗改选（paused 恢复必经 .torrent 路径，不在此处理）
		mi := task.t.Metainfo() // 值类型
		payload := m.metadataPayloadLocked(task)
		// 持久化必须在锁内完成：否则 cancel 可在解锁后的写入窗口删完持久化又被写回，
		// 被取消的任务重启后复活重下
		if err := writeTorrentFile(dir, task.InfoHash, mi); err != nil {
			globalLogger.Esg(err, "write torrent file")
		}
		if err := saveTorrentState(dir, task.stateLocked()); err != nil {
			globalLogger.Esg(err, "save torrent state on gotinfo")
		}
		task.mu.Unlock()
		// 迟到的 GotInfo 事件同样不得复活已 cancel（出表）的任务——upsertTask 会插回
		// 幽灵行（与超时分支同因，评审 F5）
		if _, stillExists := m.tasks.Load(task.Id); stillExists {
			httpServerOnce.send(torrentMetadataEvent, payload)
		}
	case <-ctx.Done():
		return
	case <-time.After(torrentMetadataTimeout):
		task.mu.Lock()
		if task.t == nil {
			task.mu.Unlock()
			return // 已被 cancel
		}
		task.t.Drop() // 超时也要释放连接（停止 DHT/Tracker announce）
		task.t = nil
		task.Status = TorrentStatusError
		task.Message = "获取元数据超时"
		task.mu.Unlock()
		deleteTorrentState(torrentPersistDir(), task.InfoHash)
		// 迟到的超时事件不得复活已 cancel（出表）的任务——前端 upsertTask 会插回幽灵行（评审 F5）
		if _, stillExists := m.tasks.Load(task.Id); stillExists {
			m.emitTask(task)
		}
	}
}

// metadataPayloadLocked 构造 torrentMetadata 事件（调用方已持 task.mu 且 t != nil）
func (m *TorrentManager) metadataPayloadLocked(task *TorrentTask) map[string]any {
	files := make([]TorrentFileInfo, 0)
	selected := map[int]bool{}
	if task.Selected != nil {
		for _, i := range task.Selected {
			selected[i] = true
		}
	}
	for i, f := range task.t.Files() {
		files = append(files, TorrentFileInfo{
			Index: i, Path: f.Path(), Size: f.Length(),
			Selected: task.Selected == nil || selected[i],
		})
	}
	return map[string]any{
		"Id": task.Id, "Name": task.Name,
		"TotalSize": task.t.Length(), "Files": files,
	}
}

func (m *TorrentManager) emitTask(task *TorrentTask) {
	task.mu.Lock()
	view := task.snapshotLocked()
	task.mu.Unlock()
	httpServerOnce.send(torrentProgressEvent, view)
}

// selectedCompletionLocked 返回已勾选文件的总字节数与已完成字节数。
// 勾选全部（Selected==nil）时退化为全量；完成判定必须基于它而非 t.Length()/t.Complete()——
// 后两者不感知 piece 优先级，部分勾选任务会永久无法完成（评审 F1）。
// metadata 阶段（info 未就绪/Files 未初始化）返回 (0, 0)，与旧视图 Length/BytesCompleted
// 的 0 值一致，此时无任何文件进度可言
func (task *TorrentTask) selectedCompletionLocked() (total, completed int64) {
	if task.t == nil || task.Status == TorrentStatusMetadata {
		// 用 Status 门控而非 t.Info()：上游 setInfo 先发布 info（torrent.go:566）后才 initFiles
		// （:573），Info()!=nil 而 Files()==nil 的微秒级窗口会让 progressLoop panic 杀进程；
		// GotInfo 由 onSetInfo（torrent.go:604）close(gotMetainfoC) 触发，严格晚于 initFiles
		// （:573），转 Downloading 又严格晚于 GotInfo，故到达本函数计算分支时 Files() 必已就绪
		return 0, 0
	}
	// 勾选集合先建一次（O(files+selected)），勿在循环内逐文件 containsInt（O(files×selected)）；files() 同此模式
	selected := map[int]bool{}
	for _, i := range task.Selected {
		selected[i] = true
	}
	for i, f := range task.t.Files() {
		if task.Selected == nil || selected[i] {
			total += f.Length()
			completed += f.BytesCompleted()
		}
	}
	return total, completed
}

// snapshotLocked 生成进度视图；调用方必须已持 task.mu
func (task *TorrentTask) snapshotLocked() TorrentTaskView {
	if task.t == nil && task.hasFinal {
		return task.finalView // done 终态缓存，防 Drop 后 TotalSize/Progress 清零
	}
	view := TorrentTaskView{
		Id: task.Id, Name: task.Name, Status: task.Status,
		SavePath: task.SavePath, Message: task.Message, Speed: task.speed,
	}
	if task.t != nil {
		// selected-aware：部分勾选任务的进度条也能到 100%（Selected==nil 时与全量一致，评审 F1）
		view.TotalSize, view.CompletedSize = task.selectedCompletionLocked()
		view.Peers = task.t.Stats().ActivePeers
		if view.TotalSize > 0 {
			view.Progress = int(view.CompletedSize * 100 / view.TotalSize)
		} // TotalSize==0（metadata 阶段）Progress 保持 0，防除零
	}
	return view
}

func (task *TorrentTask) state() torrentState {
	task.mu.Lock()
	defer task.mu.Unlock()
	return task.stateLocked()
}

// stateLocked 调用方必须已持 task.mu（Mutex 不可重入，锁内调用 state() 会死锁）
func (task *TorrentTask) stateLocked() torrentState {
	return torrentState{
		Id: task.Id, Uri: task.Uri, InfoHash: task.InfoHash, Name: task.Name,
		Status: task.Status, Selected: task.Selected, SavePath: task.SavePath, BaseDir: task.BaseDir,
	}
}

func (m *TorrentManager) pause(id string) error {
	v, ok := m.tasks.Load(id)
	if !ok {
		return errors.New("任务不存在")
	}
	task := v.(*TorrentTask)
	task.mu.Lock()
	defer task.mu.Unlock()
	if task.Status != TorrentStatusDownloading || task.t == nil {
		return errors.New("当前状态不支持暂停")
	}
	task.t.DisallowDataDownload()
	task.Status = TorrentStatusPaused
	if err := saveTorrentState(torrentPersistDir(), task.stateLocked()); err != nil {
		// 不落盘则"paused 恢复"整套机制失效（spec §5.2 要求每次状态变更时更新）
		globalLogger.Esg(err, "save torrent state on pause")
	}
	return nil
}

func (m *TorrentManager) resume(id string) error {
	v, ok := m.tasks.Load(id)
	if !ok {
		return errors.New("任务不存在")
	}
	task := v.(*TorrentTask)
	task.mu.Lock()
	defer task.mu.Unlock()
	if task.Status != TorrentStatusPaused || task.t == nil {
		return errors.New("当前状态不支持恢复")
	}
	task.t.AllowDataDownload()
	task.Status = TorrentStatusDownloading
	if err := saveTorrentState(torrentPersistDir(), task.stateLocked()); err != nil {
		globalLogger.Esg(err, "save torrent state on resume")
	}
	return nil
}

func (m *TorrentManager) cancel(id string, removeData bool) error {
	v, ok := m.tasks.LoadAndDelete(id)
	if !ok {
		return errors.New("任务不存在")
	}
	task := v.(*TorrentTask)
	task.cancelMeta()
	task.mu.Lock()
	name := task.Name
	baseDir := task.BaseDir
	status := task.Status
	if task.t != nil {
		task.t.Drop()
		task.t = nil
	}
	task.mu.Unlock()
	deleteTorrentState(torrentPersistDir(), task.InfoHash)
	if removeData {
		// 允许清单：仅"磁盘上确实拥有数据"的状态（downloading/paused/done，Name 已是 info 名）可删。
		// metadata 与 error（元数据超时）阶段的任务磁盘上无任何数据，且 Name 是任意 dn= 文本——
		// safeJoin 只拦穿越不拦普通相对名，而 /api/* 曾对任意网页全开（现已加 Origin 门控，
		// middleware.go），恶意网页仍可能链式 add + 等待 5 分钟超时 + cancel(removeData) 点名删除
		// SaveDirectory 下的任意同名子目录。用允许清单而非黑名单，防止再漏终态。
		if status != TorrentStatusDownloading && status != TorrentStatusPaused && status != TorrentStatusDone {
			globalLogger.Esg(errors.New("task owns no data on disk"), "skip removeData: 磁盘上无该任务数据")
			return nil
		}
		if target, ok := safeJoin(baseDir, name); ok {
			_ = os.RemoveAll(target) // NewFile 布局下单/多文件统一在 <BaseDir>/<Name>/
		} else {
			globalLogger.Esg(fmt.Errorf("base=%q name=%q", baseDir, name), "skip removeData: 不安全的路径")
		}
	}
	return nil
}

func (m *TorrentManager) files(id string) ([]TorrentFileInfo, error) {
	v, ok := m.tasks.Load(id)
	if !ok {
		return nil, errors.New("任务不存在")
	}
	task := v.(*TorrentTask)
	task.mu.Lock()
	defer task.mu.Unlock()
	if task.t == nil || (task.Status != TorrentStatusDownloading && task.Status != TorrentStatusPaused) {
		return nil, errors.New("元数据未就绪") // t.Files() 在 info 前会 panic，必须门控
	}
	selected := map[int]bool{}
	for _, i := range task.Selected {
		selected[i] = true
	}
	out := make([]TorrentFileInfo, 0)
	for i, f := range task.t.Files() {
		out = append(out, TorrentFileInfo{
			Index: i, Path: f.Path(), Size: f.Length(),
			Selected: task.Selected == nil || selected[i],
		})
	}
	return out, nil
}

func (m *TorrentManager) selectFiles(id string, indexes []int) error {
	if len(indexes) == 0 {
		// 空数组会存成 Selected=nil（json/内存语义均反转成"全部勾选"），必须拒绝
		return errors.New("至少选择一个文件")
	}
	v, ok := m.tasks.Load(id)
	if !ok {
		return errors.New("任务不存在")
	}
	task := v.(*TorrentTask)
	task.mu.Lock()
	defer task.mu.Unlock()
	if task.t == nil || (task.Status != TorrentStatusDownloading && task.Status != TorrentStatusPaused) {
		return errors.New("元数据未就绪")
	}
	// B-1：DownloadAll 把每个 piece 抬到 piece 级 Normal 且该优先级粘滞（有效优先级 =
	// max(piece 级, 文件级)），仅靠下方的 SetPriority(File) 无法把未勾选文件降回 None——
	// 取消勾选形同虚设。CancelPieces(0, NumPieces) 清掉全部 piece 特有优先级（上游注释
	// 明言其语义），文件级优先级随即成为唯一决定者。持 task.mu 调用安全：CancelPieces
	// 获取的 client 锁在锁序中位于任何 task.mu 之内（现状 SetPriority 同此）
	task.t.CancelPieces(0, task.t.NumPieces())
	want := map[int]bool{}
	for _, i := range indexes {
		want[i] = true
	}
	for i, f := range task.t.Files() {
		if want[i] {
			f.SetPriority(torrent.PiecePriorityNormal)
		} else {
			f.SetPriority(torrent.PiecePriorityNone)
		}
	}
	task.Selected = indexes
	if err := saveTorrentState(torrentPersistDir(), task.stateLocked()); err != nil { // 已持锁，用 stateLocked
		globalLogger.Esg(err, "save torrent state on selectFiles")
	}
	return nil
}

func (m *TorrentManager) list() []TorrentTaskView {
	out := make([]TorrentTaskView, 0)
	m.tasks.Range(func(_, v any) bool {
		task := v.(*TorrentTask)
		task.mu.Lock()
		out = append(out, task.snapshotLocked())
		task.mu.Unlock()
		return true
	})
	return out
}

// progressLoop 每秒汇总活跃任务进度并推送；终态任务不轮询（防 Drop 后使用）
func (m *TorrentManager) progressLoop() {
	// 入口在 m.mu 下捕获 quit 并全程绑定该 chan：rebuild 会换新 chan，若每轮 select
	// 重读 m.quit，恰在换 chan 瞬间读到新 chan 的循环会永远等不到旧 chan 的关闭信号而失控
	m.mu.Lock()
	quit := m.quit
	m.mu.Unlock()
	if quit == nil {
		return // stopLoop 已先行（close 与 rebuild 尾部竞态）：nil chan 永不就绪，直接退出防僵尸循环
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-quit:
			return
		case <-ticker.C:
			m.tasks.Range(func(_, v any) bool {
				task := v.(*TorrentTask)
				task.mu.Lock()
				if task.t == nil {
					task.mu.Unlock() // 终态快照已随终态事件发出
					return true
				}
				// speed 与进度同口径（selCompleted delta）：全选时与全量 BytesCompleted 等价，
				// 部分勾选时不再把未勾选文件的（不存在的）流量计入速度
				selTotal, selCompleted := task.selectedCompletionLocked()
				delta := selCompleted - task.lastBytes
				if delta < 0 {
					delta = 0 // piece 校验重算或勾选变更可能回退
				}
				task.lastBytes = selCompleted
				task.speed = delta

				// 不用 t.Complete()：它要求全部 piece 完成而不感知优先级，部分勾选任务会永久卡在
				// downloading（评审 F1）；selTotal==0 表示用户取消勾选了全部文件，保持 downloading 不触发 done
				if task.Status == TorrentStatusDownloading && selTotal > 0 && selCompleted >= selTotal {
					task.Status = TorrentStatusDone
					task.speed = 0
					dir := torrentPersistDir()
					if err := saveTorrentState(dir, task.stateLocked()); err != nil { // 已持锁，用 stateLocked
						globalLogger.Esg(err, "save torrent state on done")
					}
					task.finalView = task.snapshotLocked() // 缓存终态视图：t=nil 后 list 仍返回 100% 而非清零
					task.hasFinal = true
					view := task.finalView
					task.t.Drop() // 停止做种，数据保留磁盘
					task.t = nil
					task.mu.Unlock()
					httpServerOnce.send(torrentProgressEvent, view)
					return true
				}
				view := task.snapshotLocked()
				task.mu.Unlock()
				httpServerOnce.send(torrentProgressEvent, view)
				return true
			})
		}
	}
}

// stopLoop 关闭进度循环的退出信号并置 nil；幂等（重复/并发调用不会 double-close panic）。
// close 与 rebuild 共用——quit 的生命周期随重建轮转，裸 close(m.quit) 迟早 panic
func (m *TorrentManager) stopLoop() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.quit != nil {
		close(m.quit)
		m.quit = nil
	}
}

func (m *TorrentManager) close() {
	// 全程持 addMu：与 add/startupRestore/rebuild 串行，防关闭进行中（client 置 nil 前）
	// 被塞进新任务或被 rebuild 交错；锁序保持 addMu → m.mu → task.mu 单向
	m.addMu.Lock()
	defer m.addMu.Unlock()

	m.mu.Lock()
	m.closed = true // rebuild 的哨兵：OnExit 后不得复活管理器
	m.mu.Unlock()
	m.stopLoop()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tasks.Range(func(_, v any) bool {
		task := v.(*TorrentTask)
		task.cancelMeta()
		task.mu.Lock()
		if task.t != nil {
			task.t.Drop()
			task.t = nil
		}
		task.mu.Unlock()
		return true
	})
	if m.client != nil {
		_ = m.client.Close()
		m.client = nil
	}
	for dir, s := range m.storages {
		_ = s.Close()
		delete(m.storages, dir)
	}
}

// rebuild 热重建磁力客户端：UpstreamProxy 配置变更后调用（当前仅此一项触发），
// 等价"重启应用"对磁力模块的效果（进程不退、其它功能不受影响）。
// 任务先清表、client 关闭后由 restore 从持久化全量恢复（连接断开、已下载数据经校验复用）。
func (m *TorrentManager) rebuild() {
	m.addMu.Lock() // 与并发 add/startupRestore/二次 rebuild/close 串行
	defer m.addMu.Unlock()

	// OnExit 已 close：不得复活管理器（换新 quit chan 重起进度循环、重开 client、
	// 经 restore 拉回任务——退出途中拉起的 goroutine/连接会泄漏到进程结束）
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.mu.Unlock()

	// 清任务表：先于关 client，让并发 pause/cancel 收到"任务不存在"而非对已关 client 竞写。
	// 不逐任务 Drop——client.Close 统一回收；cancelMeta 终止元数据等待 goroutine。
	// task.mu 下把 t 置 nil（与 close() 同一防御）：waitMetadata 的 GotInfo 分支在锁内复查
	// t==nil 即退出，否则 select 在 GotInfo 已就绪时可能不选 ctx.Done，对已关 client 调
	// DownloadAll 并把旧任务状态写回持久化、覆盖 restore 刚恢复的新任务
	m.tasks.Range(func(k, _ any) bool {
		if v, ok := m.tasks.LoadAndDelete(k); ok {
			task := v.(*TorrentTask)
			task.cancelMeta()
			task.mu.Lock()
			task.t = nil
			task.mu.Unlock()
		}
		return true
	})

	m.stopLoop()
	m.mu.Lock()
	if m.client != nil {
		_ = m.client.Close()
		m.client = nil
	}
	for dir, s := range m.storages { // 关闭 piece-completion DB，restore 将按需重开
		_ = s.Close()
		delete(m.storages, dir)
	}
	m.mu.Unlock()

	m.mu.Lock()
	m.quit = make(chan struct{}) // 新退出信号；老循环已绑定旧 chan，随其关闭自然退出
	m.mu.Unlock()
	go m.progressLoop()
	m.restore() // 内部走 addNoLock 路径，无死锁
}

// startupRestore 启动恢复：先取 addMu 再 restore，与 rebuild（改 UpstreamProxy 触发）串行——
// 不串行时启动恢复会撞进 rebuild 的拆除窗口：轻则任务被加进已 Close 的死 client（僵尸任务，
// GotInfo 照常但永不传输），重则裸读 m.client 撞上置 nil 直接 panic 杀死整个 wails 进程
func (m *TorrentManager) startupRestore() {
	m.addMu.Lock()
	defer m.addMu.Unlock()
	m.restore()
}

// restore 启动时扫描持久化目录重建任务表：
//   - 有配套 .torrent：AddTorrentOpt 恢复（磁盘已有数据自动按校验复用）
//   - 仅有 Uri：重新走磁力添加流程
func (m *TorrentManager) restore() {
	dir := torrentPersistDir()
	for _, st := range scanTorrentStates(dir) {
		if _, exists := m.tasks.Load(st.Id); exists {
			continue
		}
		var ih metainfo.Hash
		if err := ih.FromHexString(st.InfoHash); err != nil {
			globalLogger.Esg(err, "restore: 非法 infohash %s", st.InfoHash)
			continue
		}
		if ih.IsZero() {
			globalLogger.Esg(errors.New(st.InfoHash), "restore: 零 infohash 跳过（防 AddTorrentOpt panic）")
			continue
		}

		mi, loadErr := metainfo.LoadFromFile(filepath.Join(dir, st.InfoHash+".torrent"))
		if loadErr == nil {
			// .torrent 完整恢复路径
			baseDir := st.BaseDir
			if baseDir == "" {
				baseDir = globalConfig.SaveDirectory
			}
			if err := m.ensureClient(); err != nil {
				// client 级失败会连累后续所有任务，中止整个循环（storageFor 的单目录失败只跳过当前任务）
				globalLogger.Esg(err, "restore: 创建 client 失败")
				return
			}
			store, err := m.storageFor(baseDir)
			if err != nil {
				globalLogger.Esg(err, "restore: 存储目录失败")
				continue
			}
			// 与 addNoLock 同因：m.mu 下捕获 client 局部引用，防无锁调用方撞上
			// rebuild/close 拆 client 的 nil 解引用（启动路径由 startupRestore 持
			// addMu 串行兜底，此处为纵深防御）
			m.mu.Lock()
			client := m.client
			m.mu.Unlock()
			if client == nil {
				globalLogger.Esg(errors.New(st.InfoHash), "restore: client 已被拆除，跳过任务")
				continue
			}
			// AddTorrentOpt 实际签名返回 (t, new) 两个值、无 error（v1.61.0，勿写三返回值）
			t, _ := client.AddTorrentOpt(torrent.AddTorrentOpts{
				InfoHash:  ih, // 必填
				InfoBytes: []byte(mi.InfoBytes),
				Storage:   store,
			})
			trackers := parseTrackerList(globalConfig.TorrentTrackers)
			trackers = append(trackers, [][]string(mi.AnnounceList)...) // .torrent 自带 tracker 是磁力路径拿不到的新来源
			_, proxied := torrentProxied()                             // 与 ensureClient 的 NoDHT 同键（防解析失败时的矛盾态）
			trackers = filterUDPTrackers(trackers, proxied)
			if len(trackers) > 0 {
				t.AddTrackers(trackers)
			}
			// 超时分支 = 种子确定性损坏：InfoBytes 由 AddTorrentOpt 同步校验（bencode 反序列化
			// 与 validateInfo，如 pieces 长度非 20 倍数），合法则返回前 GotInfo 已关闭；损坏时
			// 校验错误被上游丢弃（client.go AddTorrentOpt 不接 setInfoBytesLocked 的 err），info
			// 永不就绪。必须 Drop——否则该 torrent 永久驻留 client，继续 DHT/tracker announce，
			// 无任务行、用户不可见不可取消（僵尸）；同时删除持久化——该 .torrent 永远恢复不出来，
			// 留着只会让每次启动/热重建都在 addMu 下串行白等一轮超时（九评 F3）。
			// 磁盘上已下载的数据不受影响
			select {
			case <-t.GotInfo():
			case <-time.After(restoreGotInfoTimeout):
				globalLogger.Esg(errors.New(st.InfoHash), "restore: GotInfo 超时（种子损坏，丢弃持久化）")
				t.Drop()
				deleteTorrentState(dir, st.InfoHash)
				continue
			}

			task := &TorrentTask{
				Id: st.Id, InfoHash: st.InfoHash, Selected: st.Selected,
				Status: TorrentStatusDownloading, BaseDir: baseDir, t: t,
			}
			// ctx 本身不用（不启动 waitMetadata），但 cancelMeta 必须非 nil——close() 会无条件调用
			_, cancel := context.WithCancel(context.Background())
			task.cancelMeta = cancel
			m.tasks.Store(st.Id, task)

			task.mu.Lock()
			task.Name = t.Name() // info 已可用，SetDisplayName 是 no-op
			task.SavePath = filepath.Join(task.BaseDir, task.Name)
			for i, f := range t.Files() {
				if st.Selected == nil || containsInt(st.Selected, i) {
					f.SetPriority(torrent.PiecePriorityNormal)
				} else {
					f.SetPriority(torrent.PiecePriorityNone)
				}
			}
			if st.Status == TorrentStatusPaused {
				t.DisallowDataDownload() // 先设优先级再 Disallow，保持 paused 语义
				task.Status = TorrentStatusPaused
			} else if st.Status == TorrentStatusDone {
				task.Status = TorrentStatusDone
				task.finalView = task.snapshotLocked() // 缓存终态视图（t=nil 后仍显示 100%）
				task.hasFinal = true
				view := task.finalView
				t.Drop()
				task.t = nil
				task.mu.Unlock()
				httpServerOnce.send(torrentProgressEvent, view)
				continue
			} else {
				// B-1：Selected != nil 时文件优先级已在上方设好（Normal 驱动下载），
				// DownloadAll 会把全部 piece 顶回 piece 级 Normal（粘滞），勾选随即失效
				if st.Selected == nil {
					t.DownloadAll()
				}
			}
			task.mu.Unlock()
			continue
		}
		// 仅有 Uri（元数据未就绪即退出）：重新走磁力流程。
		// 用 addNoLock 而非 add：rebuild 持 addMu 调用本函数，add 重取 addMu 会死锁
		if st.Uri != "" {
			if _, err := m.addNoLock(st.Uri, ""); err != nil {
				// 重加失败几乎都是瞬态（下载目录暂不可用、client 创建失败），与 .torrent 路径的
				// storageFor 失败同级：保留状态，下次启动/热重建自动重试；旧代码删除后继续，
				// client 级故障持续期间会连环删光全部 Uri-only 状态——把"暂时加不回来"升级成
				// "永久丢失任务条目"（九评 F2）。Uri 均在 add 时经 ParseMagnetUri 校验，不存在
				// "永久非法"形态，重试不会无限失败在同一份坏输入上
				globalLogger.Esg(err, "restore: 重加磁力失败（保留状态待下次恢复重试） %s", st.Uri)
			}
		} else {
			// .torrent 加载失败且 Uri 为空：任务在此被静默丢弃，不留日志则完全无迹可循（评审 F3）
			globalLogger.Esg(loadErr, "restore: .torrent 加载失败且 Uri 为空，任务被丢弃 %s", st.InfoHash)
		}
	}
}

func containsInt(list []int, v int) bool {
	for _, i := range list {
		if i == v {
			return true
		}
	}
	return false
}
