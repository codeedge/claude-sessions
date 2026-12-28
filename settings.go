package main

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// 默认选项：优先用本程序保存的设置，没设置就跟随 Claude CLI 的配置。
// 注意只读取白名单字段，绝不把 settings.json 里的 token 之类带出去。

type chatDefaults struct {
	Model          string `json:"model"`
	Effort         string `json:"effort"`
	PermissionMode string `json:"permissionMode"`
}

type settingsResponse struct {
	chatDefaults
	// CLI 里读到的值，方便前端提示"当前跟随 CLI"
	CLI chatDefaults `json:"cli"`
	// CLI 配置里写的原始值（可能是 sonnet 这类别名）
	CLIRaw chatDefaults `json:"cliRaw"`
	// 哪些项是用户自己设过、覆盖了 CLI
	Overrides chatDefaults `json:"overrides"`
	// 以 root 跑时 Claude Code 不允许 bypassPermissions，前端据此禁用那一项
	Root bool `json:"root,omitempty"`
	// 是否跟着 t3 code / Orca 一起删会话（都默认关）
	T3Sync   bool `json:"t3Sync"`
	OrcaSync bool `json:"orcaSync"`
	// 本机有没有可用的库；没有就把对应开关置灰
	T3Available   bool `json:"t3Available"`
	OrcaAvailable bool `json:"orcaAvailable"`
	// 跟删检查间隔（分钟），默认 30
	SyncMinutes int `json:"syncMinutes"`
}

// settingsData 是真正落盘的内容：聊天默认值 + 几个开关
type settingsData struct {
	chatDefaults
	T3Sync      bool `json:"t3Sync,omitempty"`
	OrcaSync    bool `json:"orcaSync,omitempty"`
	SyncMinutes int  `json:"syncMinutes,omitempty"` // 跟删的检查间隔（分钟）
}

const (
	defaultSyncMinutes = 30
	minSyncMinutes     = 1
	maxSyncMinutes     = 1440 // 一天
)

// syncInterval 是跟删实际用的间隔：没设或越界就回落到默认值。
func (d settingsData) syncInterval() time.Duration {
	m := d.SyncMinutes
	if m < minSyncMinutes || m > maxSyncMinutes {
		m = defaultSyncMinutes
	}
	return time.Duration(m) * time.Minute
}

type settingsStore struct {
	path string
}

func newSettingsStore(stateDir string) *settingsStore {
	return &settingsStore{path: filepath.Join(stateDir, "settings.json")}
}

func (st *settingsStore) load() settingsData {
	var d settingsData
	b, err := os.ReadFile(st.path)
	if err != nil {
		return d
	}
	_ = json.Unmarshal(b, &d)
	return d
}

func (st *settingsStore) save(d settingsData) error {
	b, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	tmp := st.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, st.path)
}

// readCLIDefaults 从 ~/.claude/settings.json 里取模型和权限模式。
// 这里的 env 里有 token，只挑模型别名和强度这几个键，别的一概不读。
func (s *Server) readCLIDefaults() (chatDefaults, chatDefaults) {
	var eff, raw chatDefaults
	b, err := os.ReadFile(filepath.Join(s.ix.home, "settings.json"))
	if err != nil {
		return eff, raw
	}
	var cfg struct {
		Model       string            `json:"model"`
		Effort      string            `json:"effort"`
		Env         map[string]string `json:"env"`
		Permissions struct {
			DefaultMode string `json:"defaultMode"`
		} `json:"permissions"`
	}
	if json.Unmarshal(b, &cfg) != nil {
		return eff, raw
	}

	raw.Model = strings.TrimSpace(cfg.Model)
	if raw.Model == "default" {
		raw.Model = ""
	}
	raw.Effort = strings.TrimSpace(cfg.Effort)
	raw.PermissionMode = strings.TrimSpace(cfg.Permissions.DefaultMode)

	// 别名 → 真实模型（这台机器上 sonnet 实际指向 deepseek-v4.1-flash）
	alias := map[string]string{
		"sonnet": firstNonEmpty(cfg.Env["ANTHROPIC_DEFAULT_SONNET_MODEL_NAME"], cfg.Env["ANTHROPIC_DEFAULT_SONNET_MODEL"]),
		"opus":   firstNonEmpty(cfg.Env["ANTHROPIC_DEFAULT_OPUS_MODEL_NAME"], cfg.Env["ANTHROPIC_DEFAULT_OPUS_MODEL"]),
		"haiku":  firstNonEmpty(cfg.Env["ANTHROPIC_DEFAULT_HAIKU_MODEL_NAME"], cfg.Env["ANTHROPIC_DEFAULT_HAIKU_MODEL"]),
		"fable":  firstNonEmpty(cfg.Env["ANTHROPIC_DEFAULT_FABLE_MODEL_NAME"], cfg.Env["ANTHROPIC_DEFAULT_FABLE_MODEL"]),
	}

	eff.Model = raw.Model
	if eff.Model == "" {
		eff.Model = strings.TrimSpace(cfg.Env["ANTHROPIC_MODEL"])
	}
	if real, ok := alias[eff.Model]; ok && real != "" {
		eff.Model = real
	}
	eff.Effort = raw.Effort
	if eff.Effort == "" {
		eff.Effort = strings.TrimSpace(cfg.Env["CLAUDE_CODE_EFFORT_LEVEL"])
	}
	eff.PermissionMode = raw.PermissionMode
	if eff.PermissionMode == "" {
		// CLI 不给 --permission-mode 时实际是 auto（会话文件里第一条
		// permission-mode 记录就能看到），这里跟着它走
		eff.PermissionMode = "auto"
	}
	return eff, raw
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	cli, raw := s.readCLIDefaults()
	ov := s.settings.load()

	eff := cli
	if ov.Model != "" {
		eff.Model = ov.Model
	}
	if ov.Effort != "" {
		eff.Effort = ov.Effort
	}
	if ov.PermissionMode != "" {
		eff.PermissionMode = ov.PermissionMode
	}
	writeJSON(w, 200, settingsResponse{
		chatDefaults: eff, CLI: cli, CLIRaw: raw, Overrides: ov.chatDefaults,
		Root:   os.Geteuid() == 0,
		T3Sync: ov.T3Sync, T3Available: s.t3 != nil && s.t3.available(),
		OrcaSync: ov.OrcaSync, OrcaAvailable: s.orca != nil && s.orca.available(),
		SyncMinutes: int(ov.syncInterval() / time.Minute),
	})
}

func (s *Server) handleSaveSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		chatDefaults
		T3Sync      *bool `json:"t3Sync"`
		OrcaSync    *bool `json:"orcaSync"`
		SyncMinutes *int  `json:"syncMinutes"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&req); err != nil {
		writeErr(w, 400, "请求体解析失败")
		return
	}
	req.Model = strings.TrimSpace(req.Model)
	req.Effort = strings.TrimSpace(req.Effort)
	req.PermissionMode = strings.TrimSpace(req.PermissionMode)
	// root 下这个模式一用就挂，别让它再被存进去
	if req.PermissionMode == "bypassPermissions" && os.Geteuid() == 0 {
		writeErr(w, 400, "以 root 运行时不支持「跳过全部权限」，请选「自动接受编辑」")
		return
	}
	cur := s.settings.load()
	next := settingsData{chatDefaults: req.chatDefaults, T3Sync: cur.T3Sync, OrcaSync: cur.OrcaSync,
		SyncMinutes: int(cur.syncInterval() / time.Minute)}
	if req.T3Sync != nil {
		next.T3Sync = *req.T3Sync
	}
	if req.OrcaSync != nil {
		next.OrcaSync = *req.OrcaSync
	}
	if req.SyncMinutes != nil {
		m := *req.SyncMinutes
		if m < minSyncMinutes {
			m = minSyncMinutes
		}
		if m > maxSyncMinutes {
			m = maxSyncMinutes
		}
		next.SyncMinutes = m
	}
	if next.T3Sync && (s.t3 == nil || !s.t3.available()) {
		writeErr(w, 400, "没找到 t3 code 的数据库（~/.t3/userdata/statev2.sqlite）或 sqlite3，无法开启")
		return
	}
	if next.OrcaSync && (s.orca == nil || !s.orca.available()) {
		writeErr(w, 400, "没找到 Orca 的数据库（~/.orca/agent-session-domain.db）或 sqlite3，无法开启")
		return
	}
	if err := s.settings.save(next); err != nil {
		writeErr(w, 500, "保存失败: "+err.Error())
		return
	}
	// 间隔变了要重启轮询才生效；开关状态没变、间隔也没变就别动它（免得刷日志）
	iv := next.syncInterval()
	ivChanged := iv != s.appliedInterval
	if s.t3 != nil {
		if !next.T3Sync {
			s.t3.Disable()
		} else if !s.t3.Running() || ivChanged {
			s.t3.Disable()
			s.t3.Enable(iv)
		}
	}
	if s.orca != nil {
		if !next.OrcaSync {
			s.orca.Disable()
		} else if !s.orca.Running() || ivChanged {
			s.orca.Disable()
			s.orca.Enable(iv)
		}
	}
	s.appliedInterval = iv
	writeJSON(w, 200, map[string]any{"ok": true})
}
