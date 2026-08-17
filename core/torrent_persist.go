package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/anacrolix/torrent/metainfo"
)

// torrentState 是落盘的任务状态（<infohash>.json），add 成功即写入
type torrentState struct {
	Id       string `json:"Id"`
	Uri      string `json:"Uri"`
	InfoHash string `json:"InfoHash"`
	Name     string `json:"Name"`
	Status   string `json:"Status"`
	Selected []int  `json:"Selected"`
	SavePath string `json:"SavePath"`
	BaseDir  string `json:"BaseDir"`
}

// 函数变量便于测试替换为临时目录；复用 appOnce.UserDir（与 config.json 同级），勿硬编码路径
var torrentPersistDir = func() string {
	return filepath.Join(appOnce.UserDir, "torrents")
}

func saveTorrentState(dir string, st torrentState) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	// 临时文件 + rename 原子替换：os.WriteFile 直写中途崩溃会留下半截 json，
	// 恢复时 unmarshal 失败被静默丢弃（评审 F3）；rename 前不 fsync，原子性已覆盖主要崩溃窗口
	path := filepath.Join(dir, st.InfoHash+".json")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func loadTorrentState(dir, infoHash string) (torrentState, bool) {
	var st torrentState
	data, err := os.ReadFile(filepath.Join(dir, infoHash+".json"))
	if err != nil {
		return st, false
	}
	if err := json.Unmarshal(data, &st); err != nil {
		// 文件存在但内容损坏：不再静默跳过，至少留一条日志可循（评审 F3 同类）
		globalLogger.Esg(err, "损坏的任务状态文件（将跳过）: %s", infoHash)
		return st, false
	}
	return st, true
}

func deleteTorrentState(dir, infoHash string) {
	_ = os.Remove(filepath.Join(dir, infoHash+".json"))
	_ = os.Remove(filepath.Join(dir, infoHash+".torrent"))
}

// writeTorrentFile 落盘元数据（Metainfo 返回值类型，经 mi.Write 写出）。
// 临时文件 + rename 原子替换：os.Create 直写目标路径中途崩溃会留下损坏的 .torrent，
// 恢复时 LoadFromFile 失败导致任务被丢弃（评审 F3）
func writeTorrentFile(dir, infoHash string, mi metainfo.MetaInfo) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(dir, infoHash+".torrent")
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if err := mi.Write(f); err == nil {
		err = f.Close()
	} else {
		f.Close()
	}
	if err != nil {
		_ = os.Remove(tmp) // 半截临时文件清理；目标路径未动
		return err
	}
	return os.Rename(tmp, path)
}

func scanTorrentStates(dir string) []torrentState {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []torrentState
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		if st, ok := loadTorrentState(dir, strings.TrimSuffix(e.Name(), ".json")); ok {
			out = append(out, st)
		}
	}
	return out
}
