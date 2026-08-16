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
	return os.WriteFile(filepath.Join(dir, st.InfoHash+".json"), data, 0o644)
}

func loadTorrentState(dir, infoHash string) (torrentState, bool) {
	var st torrentState
	data, err := os.ReadFile(filepath.Join(dir, infoHash+".json"))
	if err != nil {
		return st, false
	}
	if err := json.Unmarshal(data, &st); err != nil {
		return st, false
	}
	return st, true
}

func deleteTorrentState(dir, infoHash string) {
	_ = os.Remove(filepath.Join(dir, infoHash+".json"))
	_ = os.Remove(filepath.Join(dir, infoHash+".torrent"))
}

// writeTorrentFile 落盘元数据（Metainfo 返回值类型，经 mi.Write 写出）
func writeTorrentFile(dir, infoHash string, mi metainfo.MetaInfo) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.Create(filepath.Join(dir, infoHash+".torrent"))
	if err != nil {
		return err
	}
	defer f.Close()
	return mi.Write(f)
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
