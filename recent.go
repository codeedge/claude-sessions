package main

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// 最近运行过的会话。
//
// WSL 因为内存不够被系统杀掉、或者直接重启之后，终端里的 claude 进程全没了，
// 想接着干活只能一个个回忆是哪个会话、再去列表里翻出来复制命令。
//
// 这里做一份「最近 1 小时跑过哪些会话」的记录：内存里跟着进程状态更新，
// 同时落到 ~/.claude-sessions/recent.json——因为服务自己也会跟着 WSL 一起重启，
// 只放内存的话正好在最需要它的时候没了。
//
// 记录里 running=true 表示进程还在；进程没了但没超过 1 小时的还在列表里，
// 只是标成「已断开」，方便直接复制 resume 命令接上。

const recentTTL = time.Hour

// recentSaveGap 是「时间戳没变但仍在跑」时最长多久落一次盘。
// 状态变化（新开 / 关掉 / 过期）会立刻落盘，不按这个间隔等。
const recentSaveGap = 30 * time.Second

type recentEntry struct {
	ID       string    `json:"id"`
	LastSeen time.Time `json:"lastSeen"`
	Running  bool      `json:"running"`
	// 落盘时顺手记一下，索引里万一已经没有这个会话了也还能显示名字
	Title   string `json:"title,omitempty"`
	CWD     string `json:"cwd,omitempty"`
	Project string `json:"project,omitempty"`
}

type recentFile struct {
	Version int            `json:"version"`
	Entries []*recentEntry `json:"entries"`
}

// RecentItem 是给前端的视图：标题、目录、resume 命令都拼好了。
type RecentItem struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	CWD      string `json:"cwd"`
	Project  string `json:"project"`
	Branch   string `json:"branch,omitempty"`
	LastSeen string `json:"lastSeen"`
	Running  bool   `json:"running"`
	Resume   string `json:"resume"`
}

type recentTracker struct {
	mu       sync.Mutex
	path     string
	entries  map[string]*recentEntry
	version  int64 // 每次「开 / 关 / 过期」自增，前端靠它决定要不要重取
	lastSave time.Time
}

func newRecentTracker(path string) *recentTracker {
	// 版本号从当前时间起算：服务重启后计数器归零的话，
	// 开着的页面可能「新版本号正好等于上次见过的」，于是不刷新
	t := &recentTracker{path: path, entries: map[string]*recentEntry{}, version: time.Now().Unix()}
	t.load()
	return t
}

func (t *recentTracker) load() {
	b, err := os.ReadFile(t.path)
	if err != nil {
		return
	}
	var f recentFile
	if json.Unmarshal(b, &f) != nil {
		return
	}
	now := time.Now()
	for _, e := range f.Entries {
		if e == nil || e.ID == "" || now.Sub(e.LastSeen) > recentTTL {
			continue
		}
		// 进程大概率已经跟着重启没了，等第一轮 Tick 核实；先不标成在跑
		e.Running = false
		t.entries[e.ID] = e
	}
}

// Tick 用当前「进程还活着」的会话集合刷新记录。
// live 来自 pid 文件（终端里的 claude）+ 网页里正在生成的那几轮，
// 后者只活几秒，光靠 5 秒采样会漏。
func (t *recentTracker) Tick(ix *Index, live map[string]bool) {
	now := time.Now()

	t.mu.Lock()
	defer t.mu.Unlock()

	changed := false
	structural := false
	for id := range live {
		// 索引里可能还没有（刚开的会话还没扫到），先记下来，等扫描到了再显示；
		// /subtask 那种 fork 出来的临时进程索引里永远没有，由 Snapshot 过滤掉
		info, ok := ix.Get(id)
		e := t.entries[id]
		if e == nil {
			e = &recentEntry{ID: id, LastSeen: now, Running: true}
			t.entries[id] = e
			t.version++
			changed, structural = true, true
		} else if !e.Running {
			e.Running = true
			t.version++
			changed, structural = true, true
		}
		if ok {
			e.Title, e.CWD, e.Project = info.Title, info.CWD, info.Project
		}
		if now.Sub(e.LastSeen) > recentSaveGap {
			e.LastSeen = now
			changed = true
		}
	}

	for id, e := range t.entries {
		if e.Running && !live[id] {
			e.Running = false
			e.LastSeen = now // 从「关掉」这一刻开始算保留期
			t.version++
			changed, structural = true, true
		}
		if now.Sub(e.LastSeen) > recentTTL {
			delete(t.entries, id)
			t.version++
			changed, structural = true, true
		}
	}

	if !changed {
		return
	}
	// 状态变化立刻落盘；只是时间戳在走的话每 30 秒一次就够
	if structural || time.Since(t.lastSave) > recentSaveGap {
		t.saveLocked()
	}
}

func (t *recentTracker) saveLocked() {
	f := recentFile{Version: 1}
	for _, e := range t.entries {
		f.Entries = append(f.Entries, e)
	}
	sort.Slice(f.Entries, func(i, j int) bool { return f.Entries[i].LastSeen.After(f.Entries[j].LastSeen) })
	b, err := json.Marshal(f)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(t.path), 0o755); err != nil {
		return
	}
	tmp := t.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		log.Printf("最近会话落盘失败: %v", err)
		return
	}
	if err := os.Rename(tmp, t.path); err != nil {
		log.Printf("最近会话落盘失败: %v", err)
		return
	}
	t.lastSave = time.Now()
}

func (t *recentTracker) Version() int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.version
}

// Snapshot 返回按「正在跑的在前、最近活跃在前」排好序的列表。
func (t *recentTracker) Snapshot(ix *Index) []RecentItem {
	t.mu.Lock()
	entries := make([]recentEntry, 0, len(t.entries))
	for _, e := range t.entries {
		entries = append(entries, *e)
	}
	t.mu.Unlock()

	now := time.Now()
	items := make([]RecentItem, 0, len(entries))
	for _, e := range entries {
		if now.Sub(e.LastSeen) > recentTTL {
			continue
		}
		info, inIndex := ix.Get(e.ID)
		if !inIndex {
			continue // 会话已经被删了（或者进了回收站），列表里就不留了
		}
		it := RecentItem{
			ID:       e.ID,
			Title:    e.Title,
			CWD:      e.CWD,
			Project:  e.Project,
			LastSeen: e.LastSeen.Format(time.RFC3339),
			Running:  e.Running,
		}
		if info.Title != "" {
			it.Title = info.Title
		}
		it.CWD, it.Project, it.Branch = info.CWD, info.Project, info.Branch
		if it.Title == "" {
			it.Title = e.ID
		}
		if it.CWD != "" {
			it.Resume = "cd " + it.CWD + " && claude --resume " + e.ID
		} else {
			it.Resume = "claude --resume " + e.ID
		}
		items = append(items, it)
	}

	sort.Slice(items, func(i, j int) bool {
		if items[i].Running != items[j].Running {
			return items[i].Running
		}
		return items[i].LastSeen > items[j].LastSeen
	})
	return items
}

// Mark 由网页聊天在进程起/停时直接调用：这类进程只活几秒，
// 靠 5 秒一次采样会漏。terminal 里开的会话仍然靠 Tick 采样。
func (t *recentTracker) Mark(ix *Index, id string, running bool) {
	now := time.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.entries[id]
	if e == nil {
		e = &recentEntry{ID: id}
		t.entries[id] = e
	}
	if info, ok := ix.Get(id); ok {
		e.Title, e.CWD, e.Project = info.Title, info.CWD, info.Project
	}
	e.Running = running
	e.LastSeen = now
	t.version++
	t.saveLocked()
}
