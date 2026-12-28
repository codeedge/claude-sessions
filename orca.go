package main

import (
	"encoding/json"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Orca 跟删。
//
// Orca 删掉一个聊天时，会把会话记录从 agent_session_records 里删掉，同时在
// agent_session_store_meta 里留一条墓碑：
//
//	key   = chat.deleted:<chatId>
//	value = {"chatId":…,"sessionIds":[…],"conversations":[{"provider":"claude",
//	         "providerSessionId":"<Claude 会话 id>"}]}
//
// Claude Code 的 ~/.claude/projects/<项目>/<会话>.jsonl 它不会动，所以这边会
// 一直留着。这里跟着墓碑把对应的会话收进我们的回收站——跟 t3 那套一个逻辑：
// 只读对方的库、跑着的和收藏的跳过、删是「移进回收站」不是 rm。
const (
	orcaPollInterval = 30 * time.Minute
	orcaStateName    = "orca-state.json"
	orcaTombstoneKey = "chat.deleted:"
)

type orcaState struct {
	Processed map[string]string `json:"processed"` // chatId -> 处理时间
	UpdatedAt string            `json:"updatedAt,omitempty"`
}

type orcaWatcher struct {
	db    string
	path  string
	ix    *Index
	marks *MarkStore

	mu        sync.Mutex
	scanMu    sync.Mutex // 同一时刻只跑一轮扫描（定时 + 立即同步可能撞上）
	stop      chan struct{}
	running   bool
	loaded    bool
	processed map[string]string
}

// newOrcaWatcher 建一个 watcher，默认不跑：要不要跟删由设置里的开关决定。
func newOrcaWatcher(stateDir string, ix *Index, marks *MarkStore) *orcaWatcher {
	if os.Getenv("ORCA_SYNC") == "0" {
		return nil
	}
	db := os.Getenv("ORCA_DB")
	if db == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil
		}
		db = filepath.Join(home, ".orca", "agent-session-domain.db")
	}
	w := &orcaWatcher{db: db, path: filepath.Join(stateDir, orcaStateName), ix: ix, marks: marks,
		processed: map[string]string{}}
	w.load()
	return w
}

// available 表示本机确实能跟删：有 Orca 的库，也有 sqlite3
func (w *orcaWatcher) available() bool {
	if _, err := os.Stat(w.db); err != nil {
		return false
	}
	_, err := exec.LookPath("sqlite3")
	return err == nil
}

func (w *orcaWatcher) load() {
	b, err := os.ReadFile(w.path)
	if err != nil {
		return
	}
	var st orcaState
	if json.Unmarshal(b, &st) != nil {
		return
	}
	w.loaded = true
	if st.Processed != nil {
		w.processed = st.Processed
	}
}

func (w *orcaWatcher) save() {
	st := orcaState{Processed: w.processed, UpdatedAt: time.Now().Format(time.RFC3339)}
	b, err := json.Marshal(st)
	if err != nil {
		return
	}
	tmp := w.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return
	}
	if err := os.Rename(tmp, w.path); err != nil {
		log.Printf("orca 跟删: 状态写入失败: %v", err)
	}
}

// Enable 打开跟删：先把积着的墓碑补一轮，之后每 30 分钟看一次。
// 只有从没跑过（没有状态文件）才把现有墓碑全部标记为已处理，不回溯历史；
// 之后关了再开、或者服务重启，都按已处理记录继续——关着期间删的会补上。
func (w *orcaWatcher) Enable(interval time.Duration) {
	w.mu.Lock()
	if w.running {
		w.mu.Unlock()
		return
	}
	if !w.available() {
		w.mu.Unlock()
		log.Printf("orca 跟删: 找不到 %s 或 sqlite3，未启用", w.db)
		return
	}
	stop := make(chan struct{})
	w.stop = stop
	w.running = true
	fresh := !w.loaded
	w.mu.Unlock()

	if interval <= 0 {
		interval = orcaPollInterval
	}
	if fresh {
		if n := w.baseline(); n < 0 {
			w.Disable()
			return
		} else {
			log.Printf("orca 跟删: 已启用（数据库 %s），已有 %d 条删除记录不处理；每 %s一轮", w.db, n, fmtInterval(interval))
		}
	} else {
		log.Printf("orca 跟删: 已启用（数据库 %s），按已处理记录继续，关着期间的删除会补上；每 %s一轮", w.db, fmtInterval(interval))
	}

	go func() {
		// 先立刻看一次，之后每 30 分钟一轮
		w.tick()
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				w.tick()
			}
		}
	}()
}

// Running 表示轮询是不是开着
func (w *orcaWatcher) Running() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.running
}

func (w *orcaWatcher) Disable() {
	w.mu.Lock()
	if !w.running {
		w.mu.Unlock()
		return
	}
	if w.stop != nil {
		close(w.stop)
		w.stop = nil
	}
	w.running = false
	w.mu.Unlock()
	log.Printf("orca 跟删: 已关闭")
}

// baseline 把当前已有的墓碑全部标记成已处理，返回条数（-1 表示读失败）
func (w *orcaWatcher) baseline() int {
	rows, err := w.tombstones()
	if err != nil {
		log.Printf("orca 跟删: 读取删除记录失败，先不启用: %v", err)
		return -1
	}
	w.mu.Lock()
	for _, r := range rows {
		w.processed[r.ChatID] = time.Now().Format(time.RFC3339)
	}
	w.loaded = true
	w.mu.Unlock()
	w.save()
	return len(rows)
}

type orcaTombstone struct {
	ChatID string
	Value  string
}

func (w *orcaWatcher) tombstones() ([]orcaTombstone, error) {
	var rows []struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	}
	q := `select key, value from agent_session_store_meta where key like 'chat.deleted:%'`
	if err := sqliteQueryJSON(w.db, q, &rows); err != nil {
		return nil, err
	}
	out := make([]orcaTombstone, 0, len(rows))
	for _, r := range rows {
		chatID := strings.TrimPrefix(r.Key, orcaTombstoneKey)
		if chatID == "" || !safeSQLValue(chatID) {
			continue
		}
		out = append(out, orcaTombstone{ChatID: chatID, Value: r.Value})
	}
	return out, nil
}

// SyncNow 立刻扫一轮（顶栏「立即同步」用），返回这次删掉几个会话
func (w *orcaWatcher) SyncNow() int {
	w.scanMu.Lock()
	defer w.scanMu.Unlock()
	return w.tickLocked()
}

func (w *orcaWatcher) tick() {
	w.scanMu.Lock()
	defer w.scanMu.Unlock()
	w.tickLocked()
}

func (w *orcaWatcher) tickLocked() int {
	rows, err := w.tombstones()
	if err != nil {
		// 库被锁 / Orca 正在升级之类，下一轮再试，不刷屏
		return 0
	}
	n := 0
	for _, r := range rows {
		w.mu.Lock()
		_, done := w.processed[r.ChatID]
		w.mu.Unlock()
		if done {
			continue
		}
		n += w.handle(r)
	}
	return n
}

func (w *orcaWatcher) handle(t orcaTombstone) int {
	var rec struct {
		ChatID        string   `json:"chatId"`
		SessionIDs    []string `json:"sessionIds"`
		Conversations []struct {
			Provider          string `json:"provider"`
			ProviderSessionID string `json:"providerSessionId"`
		} `json:"conversations"`
	}
	handled := true
	deleted := 0
	if err := json.Unmarshal([]byte(t.Value), &rec); err == nil {
		for _, c := range rec.Conversations {
			if !isClaudeProvider(c.Provider) || c.ProviderSessionID == "" {
				continue
			}
			ok, del := followDelete(w.ix, w.marks, c.ProviderSessionID, "orca", "orca 跟删", "聊天 "+t.ChatID)
			if del {
				deleted++
			}
			if !ok {
				handled = false // 还在跑，下一轮再处理
			}
		}
	}
	if !handled {
		return 0
	}
	w.mu.Lock()
	w.processed[t.ChatID] = time.Now().Format(time.RFC3339)
	w.loaded = true
	w.mu.Unlock()
	w.save()
	return deleted
}

func isClaudeProvider(p string) bool {
	p = strings.ToLower(p)
	return p == "claude" || strings.HasPrefix(p, "claude-") || strings.HasPrefix(p, "claudeagent")
}
