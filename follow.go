package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// 外部应用的「跟删」共用的小工具：只读查它们的 sqlite，把会话收进我们的回收站。

const sqliteQueryTimeout = 8 * time.Second

// sqliteQueryJSON 用 sqlite3 只读查询，返回 JSON 数组（sqlite3 >= 3.33 的 -json）。
// 不开事务、不加锁，对方正在写也不受影响。
func sqliteQueryJSON(db, sql string, dst any) error {
	ctx, cancel := context.WithTimeout(context.Background(), sqliteQueryTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sqlite3", "-readonly", "-json", db, sql)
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
var idValueRe = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,120}$`)

func safeSQLValue(s string) bool { return idValueRe.MatchString(s) }

// followDelete 是 t3 / Orca 共用的删除动作：把外部应用里已经删掉的会话
// 移进我们的回收站。跑着的、收藏的都跳过；不 rm 任何文件。
// 第二个返回值表示「处理完了」（跳过的也算处理完，避免每轮重试）。
func followDelete(ix *Index, marks *MarkStore, id, source, label, why string) bool {
	info, ok := ix.Get(id)
	if !ok {
		// 刚开的会话对方可能删得也快，这时我们还没扫到；增量扫一次再判断
		ix.MaybeRescan(0)
		info, ok = ix.Get(id)
	}
	if !ok {
		log.Printf("%s: 会话 %s 不在索引里（已经删过 / 不在本机），跳过", label, id)
		return true
	}
	if info.Running || ix.isRunning(id) {
		log.Printf("%s: %s（%s）还在运行，跳过", label, id, info.Title)
		return false // 下一次再试，跑完再删
	}
	if marks.Get(id).Starred {
		log.Printf("%s: %s（%s）已收藏，跳过", label, id, info.Title)
		return true
	}
	deleted, errs := ix.DeleteFrom([]string{id}, source)
	if len(deleted) == 1 {
		log.Printf("%s: %s 删了，会话 %s（%s）已移入回收站", label, why, id, info.Title)
		return true
	}
	if msg, bad := errs[id]; bad {
		log.Printf("%s: 会话 %s 删除失败: %s", label, id, msg)
		return false
	}
	return true
}

// dbStamp 是「这个 sqlite 有没有被动过」的指纹：主库 + WAL/SHM 的大小和 mtime。
// 只 stat，不打开库，几微秒。
func dbStamp(db string) string {
	var b strings.Builder
	for _, p := range []string{db, db + "-wal", db + "-shm"} {
		if fi, err := os.Stat(p); err == nil {
			fmt.Fprintf(&b, "%d:%d|", fi.Size(), fi.ModTime().UnixNano())
		}
	}
	return b.String()
}

// watchLoop 每隔 fast 看一眼对方的数据库有没有变：
// 变了就立刻跑一次 scan（删除基本是秒级生效），另外每 slow 兜底跑一次。
func watchLoop(db string, stop <-chan struct{}, fast, slow time.Duration, scan func()) {
	last := dbStamp(db)
	lastScan := time.Now()
	t := time.NewTicker(fast)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			st := dbStamp(db)
			if st == last && time.Since(lastScan) < slow {
				continue
			}
			last = st
			lastScan = time.Now()
			scan()
		}
	}
}
