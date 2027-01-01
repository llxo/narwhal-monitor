package storage

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"narwhal-monitor/internal/filter"
)

// TrackedMachineMsg 记录某台宿主机在各个 Chat 发送的最新消息卡片，用于原地编辑
type TrackedMachineMsg struct {
	MachineKey string         `json:"machine_key"`           // 机器唯一标识 (MachineID 或 MachineName)
	SentAt     time.Time      `json:"sent_at"`               // 首次推送或最近一次发新通知时间
	LastEditAt time.Time      `json:"last_edit_at"`          // 上次编辑时间 (防抖)
	SoldOutAt  time.Time      `json:"sold_out_at,omitempty"` // 进入全盘售罄状态的时间戳 (在售时为零值)
	MsgIDs     map[int64]int  `json:"msg_ids"`               // chatID -> messageID
	PlanStocks map[string]int `json:"plan_stocks"`           // planID -> 该卡片当时记录的库存数量
	IsSoldOut  bool           `json:"is_sold_out"`           // 该机器所有套餐是否均已售罄
}

// MonitorState 用于保存上一轮监控快照，防止重启重复刷屏
type MonitorState struct {
	PlanStocks   map[string]int                `json:"plan_stocks"`       // 套餐 ID -> 当前库存数量
	KnownPlanIDs map[string]bool               `json:"known_plan_ids"`    // 历史上见过的所有套餐 ID 集合 (防下架重上架误报全新)
	TrackedCards map[string]*TrackedMachineMsg `json:"tracked_cards"`     // machineKey -> 最新卡片追踪信息
	WalGen       uint64                        `json:"wal_gen,omitempty"` // 本快照对应的状态增量日志代际号
}

// StateDelta 表示一次增量状态变更，对应 state.wal 中的一行记录
type StateDelta struct {
	Gen          uint64                        `json:"gen,omitempty"` // 所属快照代际号，低于当前快照代际的旧记录在回放时忽略
	PlanStocks   map[string]int                `json:"plan_stocks,omitempty"`
	KnownPlanIDs []string                      `json:"known_plan_ids,omitempty"`
	Cards        map[string]*TrackedMachineMsg `json:"cards,omitempty"`
	DeleteCards  []string                      `json:"delete_cards,omitempty"`
}

// IsEmpty 判断增量是否没有任何实际变更
func (d *StateDelta) IsEmpty() bool {
	return d == nil || (len(d.PlanStocks) == 0 && len(d.KnownPlanIDs) == 0 && len(d.Cards) == 0 && len(d.DeleteCards) == 0)
}

// SystemSettings 保存全局系统运行参数（如游客模式开关与名额限制）
type SystemSettings struct {
	GuestModeEnabled bool `json:"guest_mode_enabled"` // 是否开启游客模式
	MaxGuests        int  `json:"max_guests"`         // 游客最大限制数 (<=0 表示不限制)
}

// Store 管理本地轻量文件存储（规则与状态）
type Store struct {
	mu          sync.Mutex
	dataDir     string
	rulePath    string
	statPath    string
	settingPath string
	walPath     string
	walSize     int64
	walGen      uint64
}

// NewStore 创建本地持久化存储器
func NewStore(dataDir string) (*Store, error) {
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		return nil, fmt.Errorf("创建数据目录失败: %w", err)
	}

	walPath := filepath.Join(dataDir, "state.wal")
	var walSize int64
	if info, err := os.Stat(walPath); err == nil {
		walSize = info.Size()
	}

	return &Store{
		dataDir:     dataDir,
		rulePath:    filepath.Join(dataDir, "rules.json"),
		statPath:    filepath.Join(dataDir, "state.json"),
		settingPath: filepath.Join(dataDir, "settings.json"),
		walPath:     walPath,
		walSize:     walSize,
	}, nil
}

// LoadRules 从 rules.json 加载所有用户的配置与规则
func (s *Store) LoadRules() (map[int64]*filter.ChatConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := os.ReadFile(s.rulePath)
	if os.IsNotExist(err) {
		return make(map[int64]*filter.ChatConfig), nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取 rules.json 失败: %w", err)
	}

	var configs map[int64]*filter.ChatConfig
	if err := json.Unmarshal(data, &configs); err != nil {
		return nil, fmt.Errorf("解析 rules.json 失败: %w", err)
	}

	if configs == nil {
		configs = make(map[int64]*filter.ChatConfig)
	}
	return configs, nil
}

// SaveRules 将用户的配置与过滤规则原子写入 rules.json
func (s *Store) SaveRules(configs map[int64]*filter.ChatConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := json.MarshalIndent(configs, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化规则失败: %w", err)
	}

	tmpFile := s.rulePath + ".tmp"
	if err := os.WriteFile(tmpFile, data, 0644); err != nil {
		return fmt.Errorf("写入临时规则文件失败: %w", err)
	}

	if err := os.Rename(tmpFile, s.rulePath); err != nil {
		return fmt.Errorf("原子替换 rules.json 失败: %w", err)
	}

	return nil
}

// LoadState 加载监控快照状态，并回放未合并的状态增量日志
func (s *Store) LoadState() (*MonitorState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	state := &MonitorState{
		PlanStocks:   make(map[string]int),
		KnownPlanIDs: make(map[string]bool),
		TrackedCards: make(map[string]*TrackedMachineMsg),
	}

	data, err := os.ReadFile(s.statPath)
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("读取 state.json 失败: %w", err)
	}
	if err == nil {
		if err := json.Unmarshal(data, state); err != nil {
			return nil, fmt.Errorf("解析 state.json 失败: %w", err)
		}
		if state.PlanStocks == nil {
			state.PlanStocks = make(map[string]int)
		}
		if state.KnownPlanIDs == nil {
			state.KnownPlanIDs = make(map[string]bool)
		}
		if state.TrackedCards == nil {
			state.TrackedCards = make(map[string]*TrackedMachineMsg)
		}
		// 将历史 PlanStocks 自动灌入 KnownPlanIDs，确保平滑兼容
		for id := range state.PlanStocks {
			state.KnownPlanIDs[id] = true
		}
	}

	if err := s.replayStateLogLocked(state); err != nil {
		return nil, err
	}
	return state, nil
}

// replayStateLogLocked 回放 state.wal 中的增量记录：
// 忽略已合并进快照的旧代际记录，以及崩溃时可能留下的不完整末行；中间行损坏则报错。
func (s *Store) replayStateLogLocked(state *MonitorState) error {
	gen := state.WalGen
	data, err := os.ReadFile(s.walPath)
	if os.IsNotExist(err) {
		s.walGen = gen
		return nil
	}
	if err != nil {
		return fmt.Errorf("读取 state.wal 失败: %w", err)
	}
	lines := bytes.Split(data, []byte("\n"))
	for i, raw := range lines {
		line := bytes.TrimSpace(raw)
		if len(line) == 0 {
			continue
		}
		var delta StateDelta
		if err := json.Unmarshal(line, &delta); err != nil {
			if i == len(lines)-1 {
				log.Printf("[存储警告] 忽略崩溃遗留的不完整状态增量日志末行: %v", err)
				continue
			}
			return fmt.Errorf("解析 state.wal 第 %d 行失败: %w", i+1, err)
		}
		if delta.Gen < state.WalGen {
			// 该记录已合并进当前快照（典型场景：快照替换后、WAL 清空前进程崩溃）
			continue
		}
		if delta.Gen > gen {
			gen = delta.Gen
		}
		applyStateDelta(state, &delta)
	}
	s.walGen = gen
	state.WalGen = gen
	return nil
}

func applyStateDelta(state *MonitorState, delta *StateDelta) {
	for id, stock := range delta.PlanStocks {
		state.PlanStocks[id] = stock
		state.KnownPlanIDs[id] = true
	}
	for _, id := range delta.KnownPlanIDs {
		state.KnownPlanIDs[id] = true
	}
	for key, card := range delta.Cards {
		if card != nil {
			state.TrackedCards[key] = card
		}
	}
	for _, key := range delta.DeleteCards {
		delete(state.TrackedCards, key)
	}
}

// writeFileSync 写入文件并刷盘，供快照临时文件在原子替换前使用
func writeFileSync(path string, data []byte, perm os.FileMode) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// SaveState 原子保存监控快照状态
func (s *Store) SaveState(state *MonitorState) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	// 快照代际号必须严格递增：WAL 中低于该代际的旧记录在回放时会被忽略，
	// 从而覆盖“快照已替换但 WAL 尚未清空”的崩溃窗口。
	newGen := s.walGen + 1
	if newGen == 0 {
		newGen = 1
	}
	snapshot := *state
	snapshot.WalGen = newGen

	data, err := json.Marshal(&snapshot)
	if err != nil {
		return fmt.Errorf("序列化状态失败: %w", err)
	}

	tmpFile := s.statPath + ".tmp"
	if err := writeFileSync(tmpFile, data, 0644); err != nil {
		return fmt.Errorf("写入临时状态文件失败: %w", err)
	}

	if err := os.Rename(tmpFile, s.statPath); err != nil {
		return fmt.Errorf("原子替换 state.json 失败: %w", err)
	}
	s.walGen = newGen
	if err := os.Truncate(s.walPath, 0); err != nil && !os.IsNotExist(err) {
		// 快照已带新代际号，残留旧 WAL 不会污染回放结果，留待下次快照重试清理
		log.Printf("[存储警告] 清空状态增量日志失败，继续保留旧日志等待下次快照清理: %v", err)
		if info, statErr := os.Stat(s.walPath); statErr == nil {
			s.walSize = info.Size()
		}
	} else {
		s.walSize = 0
	}

	return nil
}

// AppendStateDelta 追加一条增量状态变更到 state.wal
func (s *Store) AppendStateDelta(delta *StateDelta) error {
	if delta == nil || delta.IsEmpty() {
		return nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	record := *delta
	record.Gen = s.walGen
	line, err := json.Marshal(&record)
	if err != nil {
		return fmt.Errorf("序列化状态增量失败: %w", err)
	}
	line = append(line, '\n')
	beforeSize := s.walSize
	if beforeSize > 0 {
		if rf, err := os.Open(s.walPath); err == nil {
			var last [1]byte
			if _, err := rf.ReadAt(last[:], beforeSize-1); err == nil && last[0] != '\n' {
				line = append([]byte{'\n'}, line...)
			}
			_ = rf.Close()
		}
	}

	f, err := os.OpenFile(s.walPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		return fmt.Errorf("打开状态增量日志失败: %w", err)
	}
	n, writeErr := f.Write(line)
	var syncErr error
	if writeErr == nil {
		syncErr = f.Sync()
	}
	closeErr := f.Close()

	var errs []error
	if writeErr != nil {
		errs = append(errs, fmt.Errorf("写入状态增量日志失败: %w", writeErr))
	}
	if syncErr != nil {
		errs = append(errs, fmt.Errorf("刷盘状态增量日志失败: %w", syncErr))
	}
	if closeErr != nil {
		errs = append(errs, fmt.Errorf("关闭状态增量日志失败: %w", closeErr))
	}
	if writeErr == nil && syncErr == nil && closeErr == nil && n != len(line) {
		errs = append(errs, fmt.Errorf("状态增量日志写入不完整: %d/%d", n, len(line)))
	}
	if len(errs) > 0 {
		// 回滚本次可能写入的半行，避免影响后续追加与回放
		if truncErr := os.Truncate(s.walPath, beforeSize); truncErr != nil {
			if info, statErr := os.Stat(s.walPath); statErr == nil {
				s.walSize = info.Size()
			}
			return fmt.Errorf("%v（回滚不完整写入失败: %v）", errs[0], truncErr)
		}
		s.walSize = beforeSize
		return errs[0]
	}
	s.walSize += int64(n)
	return nil
}

// StateLogSize 返回当前增量日志文件大小
func (s *Store) StateLogSize() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.walSize
}

// LoadSettings 从 settings.json 读取全局系统配置
func (s *Store) LoadSettings() (*SystemSettings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := os.ReadFile(s.settingPath)
	if os.IsNotExist(err) {
		return &SystemSettings{
			GuestModeEnabled: false,
			MaxGuests:        0,
		}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取 settings.json 失败: %w", err)
	}

	var settings SystemSettings
	if err := json.Unmarshal(data, &settings); err != nil {
		return nil, fmt.Errorf("解析 settings.json 失败: %w", err)
	}
	return &settings, nil
}

// SaveSettings 原子持久化写入全局系统配置
func (s *Store) SaveSettings(settings *SystemSettings) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化系统配置失败: %w", err)
	}

	tmpFile := s.settingPath + ".tmp"
	if err := os.WriteFile(tmpFile, data, 0644); err != nil {
		return fmt.Errorf("写入临时系统配置文件失败: %w", err)
	}

	if err := os.Rename(tmpFile, s.settingPath); err != nil {
		return fmt.Errorf("原子替换 settings.json 失败: %w", err)
	}

	return nil
}
