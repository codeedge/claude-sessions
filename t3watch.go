package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// t3 code 跟删。
//
// t3 code 删线程只是软删除：它在自己的 statev2.sqlite 里把线程标成 deleted，
// Claude Code 的 ~/.claude/projects/<项目>/<会话>.jsonl 一个字节都不动，
// 于是在我们这个列表里会一直留着一堆「已经没有线程的会话」。
//
// 这里跟着它的删除日志把会话收进我们自己的回收站——不直接 rm，
// 删错了还能从回收站恢复；已收藏、正在跑的都不动。
//
// 只读它的库（sqlite3 -readonly），不改 t3 的任何东西。
// 数据来源：
//
//	orchestration_events.event_type = 'thread.deleted'（只增日志，有自增 sequence）
//	orchestration_v2_projection_provider_threads.payload_json.nativeThreadRef.nativeId
//	  = Claude 会话 id
const (
	t3PollInterval = 30 * time.Minute
	t3QueryTimeout = 8 * time.Second
	t3CursorName   = "t3watch.json"
)

// t3Cursor 记着处理到哪条事件，写在 ~/.claude-sessions/t3watch.json
type t3Cursor struct {
	LastSequence int64  `json:"lastSequence"`
	UpdatedAt    string `json:"updatedAt"`
}

type t3Watcher struct {
	db      string
	path    string // 游标文件
	ix      *Index
	marks   *MarkStore
	seq     atomic.Int64
	mu      sync.Mutex
	stop    chan struct{}
	running bool
}

// newT3Watcher 建一个 watcher，但默认不跑：要不要跟删由设置里的开关决定。
// 没装 t3 / 没装 sqlite3 时 available() 为 false，开关会被前端置灰。
func newT3Watcher(stateDir string, ix *Index, marks *MarkStore) *t3Watcher {
	if os.Getenv("T3_SYNC") == "0" {
		return nil
	}
	db := os.Getenv("T3_STATE_DB")
	if db == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil
		}
		db = filepath.Join(home, ".t3", "userdata", "statev2.sqlite")
	}
	w := &t3Watcher{db: db, path: filepath.Join(stateDir, t3CursorName), ix: ix, marks: marks}
	w.load()
	return w
}

// available 表示本机确实能跟删：有 t3 的库，也有 sqlite3
func (w *t3Watcher) available() bool {
	if _, err := os.Stat(w.db); err != nil {
		return false
	}
	_, err := exec.LookPath("sqlite3")
	return err == nil
}

func (w *t3Watcher) load() {
	b, err := os.ReadFile(w.path)
	if err != nil {
		return
	}
	var c t3Cursor
	if json.Unmarshal(b, &c) == nil && c.LastSequence > 0 {
		w.seq.Store(c.LastSequence)
	}
}

func (w *t3Watcher) saveCursor(seq int64) {
	c := t3Cursor{LastSequence: seq, UpdatedAt: time.Now().Format(time.RFC3339)}
	b, err := json.Marshal(c)
	if err != nil {
		return
	}
	tmp := w.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return
	}
	if err := os.Rename(tmp, w.path); err != nil {
		log.Printf("t3 跟删: 游标写入失败: %v", err)
		return
	}
	w.seq.Store(seq)
}

// Enable 打开跟删，然后每 30 分钟看一眼。
//
//	fromNow=true：用户在设置里刚打开，以当前序号为基线——关着这段时间里 t3 删的也不补
//	fromNow=false：服务启动时接着上次的游标继续，停机期间发生的删除照样补上
func (w *t3Watcher) Enable(fromNow bool) {
	w.mu.Lock()
	if w.running {
		w.mu.Unlock()
		return
	}
	if !w.available() {
		w.mu.Unlock()
		log.Printf("t3 跟删: 找不到 %s 或 sqlite3，未启用", w.db)
		return
	}
	stop := make(chan struct{})
	w.stop = stop
	w.running = true
	w.mu.Unlock()

	if (fromNow || w.seq.Load() == 0) && !w.baseline() {
		w.Disable()
		return
	}
	if fromNow {
		log.Printf("t3 跟删: 已启用（数据库 %s），从事件序号 %d 起生效，之前的删除不处理", w.db, w.seq.Load())
	} else {
		log.Printf("t3 跟删: 已恢复（数据库 %s），从事件序号 %d 继续", w.db, w.seq.Load())
	}

	go func() {
		// 先立刻看一次（服务重启后积着的删除不用等半小时），之后按间隔轮询
		w.tick()
		t := time.NewTicker(t3PollInterval)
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

// Disable 关掉跟删（设置里取消勾选）
func (w *t3Watcher) Disable() {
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
	log.Printf("t3 跟删: 已关闭")
}

// baseline 把游标对到当前最大事件序号：启用之前 t3 删掉的会话不动
func (w *t3Watcher) baseline() bool {
	var rows []struct {
		Seq int64 `json:"seq"`
	}
	if err := w.query(`select coalesce(max(sequence), 0) as seq from orchestration_events;`, &rows); err != nil {
		log.Printf("t3 跟删: 读取事件序号失败，先不启用: %v", err)
		return false
	}
	seq := int64(0)
	if len(rows) == 1 {
		seq = rows[0].Seq
	}
	w.saveCursor(seq)
	return true
}

func (w *t3Watcher) tick() {
	var rows []struct {
		Seq      int64  `json:"seq"`
		ThreadID string `json:"thread_id"`
	}
	seq := w.seq.Load()
	q := fmt.Sprintf(`select sequence as seq, stream_id as thread_id
		from orchestration_events
		where sequence > %d and event_type = 'thread.deleted'
		order by sequence limit 200;`, seq)
	if err := w.query(q, &rows); err != nil {
		// 库被锁 / t3 正在升级之类，下一轮再试，不要刷屏
		return
	}
	if len(rows) == 0 {
		// t3 重装会把库换掉，序号从 1 重新开始；比游标小就重新基线
		var maxRows []struct {
			Seq int64 `json:"seq"`
		}
		if err := w.query(`select coalesce(max(sequence), 0) as seq from orchestration_events;`, &maxRows); err == nil &&
			len(maxRows) == 1 && maxRows[0].Seq < w.seq.Load() {
			w.saveCursor(maxRows[0].Seq)
			log.Printf("t3 跟删: 事件序号回退（数据库被重建？），重新基线到 %d", maxRows[0].Seq)
		}
		return
	}

	for _, r := range rows {
		w.handleThread(r.ThreadID)
	}
	w.saveCursor(rows[len(rows)-1].Seq)
}

// handleThread 把一个被删线程对应的 Claude 会话收进回收站。
func (w *t3Watcher) handleThread(threadID string) {
	if !safeSQLValue(threadID) {
		return
	}
	var props []struct {
		NativeID  string `json:"native_id"`
		ThreadID  string `json:"thread_id"`
		DeletedAt string `json:"deleted_at"`
	}
	q := fmt.Sprintf(`select pt.thread_id as thread_id,
			json_extract(pt.payload_json, '$.nativeThreadRef.nativeId') as native_id,
			coalesce(t.deleted_at, '') as deleted_at
		from orchestration_v2_projection_provider_threads pt
		left join orchestration_v2_projection_threads t on t.thread_id = pt.thread_id
		where json_extract(pt.payload_json, '$.nativeThreadRef.nativeId') is not null
		  and (pt.thread_id = '%s' or json_extract(pt.payload_json, '$.nativeThreadRef.nativeId') in (
			select json_extract(p2.payload_json, '$.nativeThreadRef.nativeId')
			from orchestration_v2_projection_provider_threads p2 where p2.thread_id = '%s'
		  ));`, threadID, threadID)
	if err := w.query(q, &props); err != nil {
		log.Printf("t3 跟删: 查线程 %s 的会话失败: %v", threadID, err)
		return
	}

	// 同一个会话被多个 t3 线程绑定时，只要还有一个线程没删，就不动它
	native := ""
	for _, p := range props {
		if p.ThreadID == threadID {
			native = p.NativeID
			break
		}
	}
	if native == "" {
		return // t3 里不是 claudeAgent 的线程，或者会话 id 没记下来
	}
	for _, p := range props {
		if p.NativeID == native && p.DeletedAt == "" {
			log.Printf("t3 跟删: 会话 %s 还被线程 %s 使用，跳过", native, p.ThreadID)
			return
		}
	}
	w.deleteSession(native, threadID)
}

func (w *t3Watcher) deleteSession(id, threadID string) {
	info, ok := w.ix.Get(id)
	if !ok {
		// 刚开的会话 t3 里删得也快，这时我们可能还没扫到它；增量扫一次再判断
		w.ix.MaybeRescan(0)
		info, ok = w.ix.Get(id)
	}
	if !ok {
		log.Printf("t3 跟删: 会话 %s 不在索引里（已经删过 / 不在本机），跳过", id)
		return
	}
	if info.Running || w.ix.isRunning(id) {
		log.Printf("t3 跟删: %s（%s）还在运行，跳过", id, info.Title)
		return
	}
	if w.marks.Get(id).Starred {
		log.Printf("t3 跟删: %s（%s）已收藏，跳过", id, info.Title)
		return
	}
	deleted, errs := w.ix.Delete([]string{id})
	if len(deleted) == 1 {
		log.Printf("t3 跟删: 线程 %s 删了，会话 %s（%s）已移入回收站", threadID, id, info.Title)
	} else if msg, bad := errs[id]; bad {
		log.Printf("t3 跟删: 会话 %s 删除失败: %s", id, msg)
	}
}

// query 用 sqlite3 只读查询，返回 JSON 数组（sqlite3 >= 3.33 的 -json）。
// 不开事务、不加锁，t3 正在写也不受影响。
func (w *t3Watcher) query(sql string, dst any) error {
	ctx, cancel := context.WithTimeout(context.Background(), t3QueryTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sqlite3", "-readonly", "-json", w.db, sql)
	var out, errBuf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errBuf
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errBuf.String())
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("%s", msg)
	}
	body := bytes.TrimSpace(out.Bytes())
	if len(body) == 0 {
		return nil
	}
	return json.Unmarshal(body, dst)
}

// safeSQLValue 挡住拼接 SQL 时可能带进来的引号（id 只允许 uuid / 冒号 / 短横线）
var t3IDRe = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,120}$`)

func safeSQLValue(s string) bool { return t3IDRe.MatchString(s) }
