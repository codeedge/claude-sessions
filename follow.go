package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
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
func followDelete(ix *Index, marks *MarkStore, id, source, label, why string) (handled, deleted bool) {
	info, ok := ix.Get(id)
	if !ok {
		// 刚开的会话对方可能删得也快，这时我们还没扫到；增量扫一次再判断
		ix.MaybeRescan(0)
		info, ok = ix.Get(id)
	}
	if !ok {
		log.Printf("%s: 会话 %s 不在索引里（已经删过 / 不在本机），跳过", label, id)
		return true, false
	}
	if info.Running || ix.isRunning(id) {
		log.Printf("%s: %s（%s）还在运行，跳过", label, id, info.Title)
		return false, false // 下一次再试，跑完再删
	}
	if marks.Get(id).Starred {
		log.Printf("%s: %s（%s）已收藏，跳过", label, id, info.Title)
		return true, false
	}
	done, errs := ix.DeleteFrom([]string{id}, source)
	if len(done) == 1 {
		log.Printf("%s: %s 删了，会话 %s（%s）已移入回收站", label, why, id, info.Title)
		return true, true
	}
	if msg, bad := errs[id]; bad {
		log.Printf("%s: 会话 %s 删除失败: %s", label, id, msg)
		return false, false
	}
	return true, false
}

// fmtInterval 把间隔写成人话："30 分钟" / "1 小时"
func fmtInterval(d time.Duration) string {
	if d >= time.Hour && d%time.Hour == 0 {
		return fmt.Sprintf("%d 小时", int(d/time.Hour))
	}
	if d >= time.Minute {
		return fmt.Sprintf("%d 分钟", int(d/time.Minute))
	}
	return fmt.Sprintf("%d 秒", int(d/time.Second))
}
