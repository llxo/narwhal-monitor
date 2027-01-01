package storage

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"time"

	bolt "go.etcd.io/bbolt"

	"narwhal-monitor/internal/filter"
)

const (
	dbFileName      = "narwhal.db"
	schemaVersion   = "1"
	metaInitialized = "initialized"
	metaSchema      = "schema_version"
	metaSettings    = "settings"

	bucketMetaName       = "meta"
	bucketPlanStocksName = "plan_stocks"
	bucketKnownPlansName = "known_plans"
	bucketCardsName      = "cards"
	bucketCardMsgsName   = "card_msgs"
	bucketRulesName      = "rules"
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
	PlanStocks   map[string]int                `json:"plan_stocks"`    // 套餐 ID -> 当前库存数量
	KnownPlanIDs map[string]bool               `json:"known_plan_ids"` // 历史上见过的所有套餐 ID 集合 (防下架重上架误报全新)
	TrackedCards map[string]*TrackedMachineMsg `json:"tracked_cards"`  // machineKey -> 最新卡片追踪信息
}

// StateDelta 表示一次增量状态变更，写入 bbolt 事务
type StateDelta struct {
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

// Store 管理本地 bbolt 数据库（监控状态、规则与全局设置）
type Store struct {
	db      *bolt.DB
	dataDir string
}

// NewStore 创建并打开本地 bbolt 存储，首次启动时自动迁移旧版 JSON/WAL 文件
func NewStore(dataDir string) (*Store, error) {
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		return nil, fmt.Errorf("创建数据目录失败: %w", err)
	}

	dbPath := filepath.Join(dataDir, dbFileName)
	db, err := bolt.Open(dbPath, 0600, &bolt.Options{Timeout: 2 * time.Second})
	if err != nil {
		return nil, fmt.Errorf("打开 bbolt 数据库失败: %w", err)
	}

	s := &Store{db: db, dataDir: dataDir}
	if err := s.ensureBuckets(); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := s.migrateLegacyIfNeeded(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Close 关闭数据库
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *Store) ensureBuckets() error {
	names := []string{
		bucketMetaName,
		bucketPlanStocksName,
		bucketKnownPlansName,
		bucketCardsName,
		bucketCardMsgsName,
		bucketRulesName,
	}
	err := s.db.Update(func(tx *bolt.Tx) error {
		for _, name := range names {
			if _, err := tx.CreateBucketIfNotExists([]byte(name)); err != nil {
				return fmt.Errorf("创建 bucket %s 失败: %w", name, err)
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("初始化数据库结构失败: %w", err)
	}
	return nil
}

// migrateLegacyIfNeeded 首次启动时把旧版 JSON/WAL 数据导入 bbolt；旧文件保留用于回滚
func (s *Store) migrateLegacyIfNeeded() error {
	var need bool
	if err := s.db.View(func(tx *bolt.Tx) error {
		meta := tx.Bucket([]byte(bucketMetaName))
		need = meta == nil || meta.Get([]byte(metaInitialized)) == nil
		return nil
	}); err != nil {
		return fmt.Errorf("检查数据库初始化状态失败: %w", err)
	}
	if !need {
		return nil
	}

	legacyState, hasState, err := loadLegacyState(s.dataDir)
	if err != nil {
		return fmt.Errorf("迁移旧版状态失败: %w", err)
	}
	legacyRules, hasRules, err := loadLegacyRules(s.dataDir)
	if err != nil {
		return fmt.Errorf("迁移旧版规则失败: %w", err)
	}
	legacySettings, hasSettings, err := loadLegacySettings(s.dataDir)
	if err != nil {
		return fmt.Errorf("迁移旧版系统配置失败: %w", err)
	}

	err = s.db.Update(func(tx *bolt.Tx) error {
		meta := tx.Bucket([]byte(bucketMetaName))
		if meta.Get([]byte(metaInitialized)) != nil {
			return nil
		}
		if hasState {
			if err := writeFullStateTx(tx, legacyState); err != nil {
				return err
			}
		}
		if hasRules {
			if err := writeRulesTx(tx, legacyRules); err != nil {
				return err
			}
		}
		if hasSettings {
			if err := putSettingsTx(tx, legacySettings); err != nil {
				return err
			}
		}
		if err := meta.Put([]byte(metaSchema), []byte(schemaVersion)); err != nil {
			return err
		}
		return meta.Put([]byte(metaInitialized), []byte("1"))
	})
	if err != nil {
		return fmt.Errorf("写入迁移数据失败: %w", err)
	}
	if hasState || hasRules || hasSettings {
		log.Printf("[存储] 已将旧版 JSON/WAL 数据迁移到 bbolt 数据库，旧文件保留用于回滚")
	}
	return nil
}

// legacyMonitorState / legacyStateDelta 仅用于读取旧版 state.json 与 state.wal
type legacyMonitorState struct {
	PlanStocks   map[string]int                `json:"plan_stocks"`
	KnownPlanIDs map[string]bool               `json:"known_plan_ids"`
	TrackedCards map[string]*TrackedMachineMsg `json:"tracked_cards"`
	WalGen       uint64                        `json:"wal_gen,omitempty"`
}

type legacyStateDelta struct {
	Gen          uint64                        `json:"gen,omitempty"`
	PlanStocks   map[string]int                `json:"plan_stocks,omitempty"`
	KnownPlanIDs []string                      `json:"known_plan_ids,omitempty"`
	Cards        map[string]*TrackedMachineMsg `json:"cards,omitempty"`
	DeleteCards  []string                      `json:"delete_cards,omitempty"`
}

func loadLegacyState(dataDir string) (*MonitorState, bool, error) {
	statePath := filepath.Join(dataDir, "state.json")
	stateData, stateErr := os.ReadFile(statePath)
	hasState := stateErr == nil
	if stateErr != nil && !os.IsNotExist(stateErr) {
		return nil, false, fmt.Errorf("读取 state.json 失败: %w", stateErr)
	}
	walPath := filepath.Join(dataDir, "state.wal")
	walData, walErr := os.ReadFile(walPath)
	hasWal := walErr == nil
	if walErr != nil && !os.IsNotExist(walErr) {
		return nil, false, fmt.Errorf("读取 state.wal 失败: %w", walErr)
	}
	if !hasState && !hasWal {
		return nil, false, nil
	}

	ls := legacyMonitorState{
		PlanStocks:   make(map[string]int),
		KnownPlanIDs: make(map[string]bool),
		TrackedCards: make(map[string]*TrackedMachineMsg),
	}
	if hasState {
		if err := json.Unmarshal(stateData, &ls); err != nil {
			return nil, false, fmt.Errorf("解析 state.json 失败: %w", err)
		}
	}
	if ls.PlanStocks == nil {
		ls.PlanStocks = make(map[string]int)
	}
	if ls.KnownPlanIDs == nil {
		ls.KnownPlanIDs = make(map[string]bool)
	}
	if ls.TrackedCards == nil {
		ls.TrackedCards = make(map[string]*TrackedMachineMsg)
	}
	for id := range ls.PlanStocks {
		ls.KnownPlanIDs[id] = true
	}

	if len(walData) > 0 {
		lines := bytes.Split(walData, []byte("\n"))
		for i, raw := range lines {
			line := bytes.TrimSpace(raw)
			if len(line) == 0 {
				continue
			}
			var delta legacyStateDelta
			if err := json.Unmarshal(line, &delta); err != nil {
				if i == len(lines)-1 {
					log.Printf("[存储警告] 迁移时忽略崩溃遗留的不完整 WAL 末行: %v", err)
					continue
				}
				return nil, false, fmt.Errorf("解析 state.wal 第 %d 行失败: %w", i+1, err)
			}
			if delta.Gen < ls.WalGen {
				continue
			}
			applyLegacyDelta(&ls, &delta)
		}
	}

	return &MonitorState{
		PlanStocks:   ls.PlanStocks,
		KnownPlanIDs: ls.KnownPlanIDs,
		TrackedCards: ls.TrackedCards,
	}, true, nil
}

func applyLegacyDelta(state *legacyMonitorState, delta *legacyStateDelta) {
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

func loadLegacyRules(dataDir string) (map[int64]*filter.ChatConfig, bool, error) {
	data, err := os.ReadFile(filepath.Join(dataDir, "rules.json"))
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("读取 rules.json 失败: %w", err)
	}
	var configs map[int64]*filter.ChatConfig
	if err := json.Unmarshal(data, &configs); err != nil {
		return nil, false, fmt.Errorf("解析 rules.json 失败: %w", err)
	}
	if configs == nil {
		configs = make(map[int64]*filter.ChatConfig)
	}
	return configs, true, nil
}

func loadLegacySettings(dataDir string) (*SystemSettings, bool, error) {
	data, err := os.ReadFile(filepath.Join(dataDir, "settings.json"))
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("读取 settings.json 失败: %w", err)
	}
	var settings SystemSettings
	if err := json.Unmarshal(data, &settings); err != nil {
		return nil, false, fmt.Errorf("解析 settings.json 失败: %w", err)
	}
	return &settings, true, nil
}

// LoadState 从 bbolt 加载完整监控状态
func (s *Store) LoadState() (*MonitorState, error) {
	state := &MonitorState{
		PlanStocks:   make(map[string]int),
		KnownPlanIDs: make(map[string]bool),
		TrackedCards: make(map[string]*TrackedMachineMsg),
	}

	err := s.db.View(func(tx *bolt.Tx) error {
		if b := tx.Bucket([]byte(bucketPlanStocksName)); b != nil {
			if err := b.ForEach(func(k, v []byte) error {
				stock, err := strconv.Atoi(string(v))
				if err != nil {
					return fmt.Errorf("解析套餐 %s 库存失败: %w", k, err)
				}
				state.PlanStocks[string(k)] = stock
				return nil
			}); err != nil {
				return err
			}
		}

		if b := tx.Bucket([]byte(bucketKnownPlansName)); b != nil {
			if err := b.ForEach(func(k, _ []byte) error {
				state.KnownPlanIDs[string(k)] = true
				return nil
			}); err != nil {
				return err
			}
		}

		if b := tx.Bucket([]byte(bucketCardsName)); b != nil {
			if err := b.ForEach(func(k, v []byte) error {
				var card TrackedMachineMsg
				if err := json.Unmarshal(v, &card); err != nil {
					return fmt.Errorf("解析卡片 %s 失败: %w", k, err)
				}
				if card.MachineKey == "" {
					card.MachineKey = string(k)
				}
				if card.MsgIDs == nil {
					card.MsgIDs = make(map[int64]int)
				}
				if card.PlanStocks == nil {
					card.PlanStocks = make(map[string]int)
				}
				state.TrackedCards[string(k)] = &card
				return nil
			}); err != nil {
				return err
			}
		}

		if b := tx.Bucket([]byte(bucketCardMsgsName)); b != nil {
			if err := b.ForEach(func(k, v []byte) error {
				sep := bytes.IndexByte(k, 0)
				if sep <= 0 {
					return fmt.Errorf("无效的卡片消息键: %q", k)
				}
				machineKey := string(k[:sep])
				chatID, err := strconv.ParseInt(string(k[sep+1:]), 10, 64)
				if err != nil {
					return fmt.Errorf("解析卡片消息 chatID 失败: %w", err)
				}
				msgID, err := strconv.Atoi(string(v))
				if err != nil {
					return fmt.Errorf("解析卡片消息 msgID 失败: %w", err)
				}
				if card := state.TrackedCards[machineKey]; card != nil {
					card.MsgIDs[chatID] = msgID
				}
				return nil
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("加载状态失败: %w", err)
	}
	return state, nil
}

// SaveState 用完整状态同步 bbolt（冷启动、增量失败回退时使用）
func (s *Store) SaveState(state *MonitorState) error {
	if state == nil {
		return nil
	}
	err := s.db.Update(func(tx *bolt.Tx) error {
		return writeFullStateTx(tx, state)
	})
	if err != nil {
		return fmt.Errorf("保存完整状态失败: %w", err)
	}
	return nil
}

func writeFullStateTx(tx *bolt.Tx, state *MonitorState) error {
	for _, name := range []string{
		bucketPlanStocksName,
		bucketKnownPlansName,
		bucketCardsName,
		bucketCardMsgsName,
	} {
		if err := resetBucket(tx, []byte(name)); err != nil {
			return fmt.Errorf("重置 bucket %s 失败: %w", name, err)
		}
	}

	planStocks := tx.Bucket([]byte(bucketPlanStocksName))
	for id, stock := range state.PlanStocks {
		if err := planStocks.Put([]byte(id), []byte(strconv.Itoa(stock))); err != nil {
			return err
		}
	}
	knownPlans := tx.Bucket([]byte(bucketKnownPlansName))
	for id := range state.KnownPlanIDs {
		if err := knownPlans.Put([]byte(id), []byte("1")); err != nil {
			return err
		}
	}
	for machineKey, card := range state.TrackedCards {
		if card == nil {
			continue
		}
		if err := putCardTx(tx, machineKey, card); err != nil {
			return err
		}
	}
	return nil
}

func resetBucket(tx *bolt.Tx, name []byte) error {
	if err := tx.DeleteBucket(name); err != nil && err != bolt.ErrBucketNotFound {
		return err
	}
	_, err := tx.CreateBucket(name)
	return err
}

// ApplyStateDelta 在一个 bbolt 事务内只写入本次变化的键
func (s *Store) ApplyStateDelta(delta *StateDelta) error {
	if delta == nil || delta.IsEmpty() {
		return nil
	}
	err := s.db.Update(func(tx *bolt.Tx) error {
		planStocks := tx.Bucket([]byte(bucketPlanStocksName))
		knownPlans := tx.Bucket([]byte(bucketKnownPlansName))
		for id, stock := range delta.PlanStocks {
			if err := planStocks.Put([]byte(id), []byte(strconv.Itoa(stock))); err != nil {
				return err
			}
			if err := knownPlans.Put([]byte(id), []byte("1")); err != nil {
				return err
			}
		}
		for _, id := range delta.KnownPlanIDs {
			if err := knownPlans.Put([]byte(id), []byte("1")); err != nil {
				return err
			}
		}
		for machineKey, card := range delta.Cards {
			if err := putCardTx(tx, machineKey, card); err != nil {
				return err
			}
		}
		for _, machineKey := range delta.DeleteCards {
			if err := deleteCardTx(tx, machineKey); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("写入状态增量失败: %w", err)
	}
	return nil
}

func cardMsgKey(machineKey string, chatID int64) []byte {
	return []byte(machineKey + "\x00" + strconv.FormatInt(chatID, 10))
}

func putCardTx(tx *bolt.Tx, machineKey string, card *TrackedMachineMsg) error {
	if card == nil {
		return deleteCardTx(tx, machineKey)
	}
	cards := tx.Bucket([]byte(bucketCardsName))
	msgs := tx.Bucket([]byte(bucketCardMsgsName))

	metaCard := *card
	metaCard.MachineKey = machineKey
	metaCard.MsgIDs = nil
	data, err := json.Marshal(&metaCard)
	if err != nil {
		return fmt.Errorf("序列化卡片 %s 失败: %w", machineKey, err)
	}
	if !bytes.Equal(cards.Get([]byte(machineKey)), data) {
		if err := cards.Put([]byte(machineKey), data); err != nil {
			return err
		}
	}

	seen := make(map[int64]struct{}, len(card.MsgIDs))
	prefix := []byte(machineKey + "\x00")
	for chatID, msgID := range card.MsgIDs {
		seen[chatID] = struct{}{}
		key := cardMsgKey(machineKey, chatID)
		value := []byte(strconv.Itoa(msgID))
		if !bytes.Equal(msgs.Get(key), value) {
			if err := msgs.Put(key, value); err != nil {
				return err
			}
		}
	}

	var stale [][]byte
	c := msgs.Cursor()
	for k, _ := c.Seek(prefix); k != nil && bytes.HasPrefix(k, prefix); k, _ = c.Next() {
		chatID, err := strconv.ParseInt(string(k[len(prefix):]), 10, 64)
		if err == nil {
			if _, ok := seen[chatID]; ok {
				continue
			}
		}
		stale = append(stale, append([]byte(nil), k...))
	}
	for _, k := range stale {
		if err := msgs.Delete(k); err != nil {
			return err
		}
	}
	return nil
}

func deleteCardTx(tx *bolt.Tx, machineKey string) error {
	if err := tx.Bucket([]byte(bucketCardsName)).Delete([]byte(machineKey)); err != nil {
		return err
	}
	msgs := tx.Bucket([]byte(bucketCardMsgsName))
	prefix := []byte(machineKey + "\x00")
	var keys [][]byte
	c := msgs.Cursor()
	for k, _ := c.Seek(prefix); k != nil && bytes.HasPrefix(k, prefix); k, _ = c.Next() {
		keys = append(keys, append([]byte(nil), k...))
	}
	for _, k := range keys {
		if err := msgs.Delete(k); err != nil {
			return err
		}
	}
	return nil
}

// LoadRules 从 bbolt 加载所有用户的配置与规则
func (s *Store) LoadRules() (map[int64]*filter.ChatConfig, error) {
	result := make(map[int64]*filter.ChatConfig)
	err := s.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(bucketRulesName))
		if b == nil {
			return nil
		}
		return b.ForEach(func(k, v []byte) error {
			chatID, err := strconv.ParseInt(string(k), 10, 64)
			if err != nil {
				return fmt.Errorf("解析规则 ChatID 失败: %w", err)
			}
			var cfg filter.ChatConfig
			if err := json.Unmarshal(v, &cfg); err != nil {
				return fmt.Errorf("解析 Chat %d 规则失败: %w", chatID, err)
			}
			result[chatID] = &cfg
			return nil
		})
	})
	if err != nil {
		return nil, fmt.Errorf("加载规则失败: %w", err)
	}
	return result, nil
}

// SaveRules 将用户的配置与过滤规则同步写入 bbolt
func (s *Store) SaveRules(configs map[int64]*filter.ChatConfig) error {
	err := s.db.Update(func(tx *bolt.Tx) error {
		return writeRulesTx(tx, configs)
	})
	if err != nil {
		return fmt.Errorf("保存规则失败: %w", err)
	}
	return nil
}

func writeRulesTx(tx *bolt.Tx, configs map[int64]*filter.ChatConfig) error {
	encoded := make(map[string][]byte, len(configs))
	for chatID, cfg := range configs {
		if cfg == nil {
			continue
		}
		data, err := json.Marshal(cfg)
		if err != nil {
			return fmt.Errorf("序列化 Chat %d 规则失败: %w", chatID, err)
		}
		encoded[strconv.FormatInt(chatID, 10)] = data
	}

	b := tx.Bucket([]byte(bucketRulesName))
	var stale [][]byte
	if err := b.ForEach(func(k, _ []byte) error {
		if _, ok := encoded[string(k)]; !ok {
			stale = append(stale, append([]byte(nil), k...))
		}
		return nil
	}); err != nil {
		return err
	}
	for _, k := range stale {
		if err := b.Delete(k); err != nil {
			return err
		}
	}
	for key, data := range encoded {
		if bytes.Equal(b.Get([]byte(key)), data) {
			continue
		}
		if err := b.Put([]byte(key), data); err != nil {
			return err
		}
	}
	return nil
}

// LoadSettings 从 bbolt 读取全局系统配置
func (s *Store) LoadSettings() (*SystemSettings, error) {
	var settings SystemSettings
	err := s.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(bucketMetaName))
		if b == nil {
			return nil
		}
		data := b.Get([]byte(metaSettings))
		if data == nil {
			return nil
		}
		return json.Unmarshal(data, &settings)
	})
	if err != nil {
		return nil, fmt.Errorf("加载系统配置失败: %w", err)
	}
	return &settings, nil
}

// SaveSettings 全局系统配置写入 bbolt
func (s *Store) SaveSettings(settings *SystemSettings) error {
	err := s.db.Update(func(tx *bolt.Tx) error {
		return putSettingsTx(tx, settings)
	})
	if err != nil {
		return fmt.Errorf("保存系统配置失败: %w", err)
	}
	return nil
}

func putSettingsTx(tx *bolt.Tx, settings *SystemSettings) error {
	if settings == nil {
		settings = &SystemSettings{}
	}
	data, err := json.Marshal(settings)
	if err != nil {
		return fmt.Errorf("序列化系统配置失败: %w", err)
	}
	b := tx.Bucket([]byte(bucketMetaName))
	key := []byte(metaSettings)
	if bytes.Equal(b.Get(key), data) {
		return nil
	}
	return b.Put(key, data)
}
