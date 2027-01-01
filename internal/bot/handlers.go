// Package bot - 核心路由调度中心
//
// 负责声明式路由组装、中间件挂载与全局命令注册：
// • 🌐 公共基础组: /start, /help, /id, /register, /guest
// • 🔔 订阅通知组: /sub, /mute
// • 💎 白名单会员组: /menu, /filter (及自选地区/限价按钮)
// • 👑 超级管理员组: /admin, /user, /check, /status, /broadcast (及管理按钮)
package bot

import (
	"fmt"
	"strings"
	"sync"
	"time"

	tele "gopkg.in/telebot.v4"

	"narwhal-monitor/internal/api"
	"narwhal-monitor/internal/filter"
)

type autoDeleteTracker struct {
	mu     sync.Mutex
	timers map[string]*time.Timer // "chatID:msgID" -> *time.Timer
}

type adminCacheEntry struct {
	adminIDs  map[int64]struct{}
	expiresAt time.Time
}

// Handler 集中管理 Telegram 命令路由分发与业务调度
type Handler struct {
	engine         *filter.Engine
	apiClient      *api.Client
	adminID        int64
	startTime      time.Time
	checkMu        sync.Mutex
	lastDirectPoll time.Time
	regMu          sync.Mutex
	regLast        map[int64]time.Time
	autoDeleter    autoDeleteTracker
	adminCacheMu   sync.RWMutex
	adminCache     map[int64]adminCacheEntry
}

// NewHandler 创建 Handler 实例
func NewHandler(engine *filter.Engine, apiClient *api.Client, adminID int64) *Handler {
	return &Handler{
		engine:    engine,
		apiClient: apiClient,
		adminID:   adminID,
		startTime: time.Now(),
		regLast:   make(map[int64]time.Time),
		autoDeleter: autoDeleteTracker{
			timers: make(map[string]*time.Timer),
		},
		adminCache: make(map[int64]adminCacheEntry),
	}
}

// scheduleAutoDelete 为指定消息安排或刷新定时静音自毁
func (h *Handler) scheduleAutoDelete(b tele.API, msg *tele.Message, d time.Duration) {
	if b == nil || msg == nil || msg.Chat == nil || d <= 0 {
		return
	}
	key := fmt.Sprintf("%d:%d", msg.Chat.ID, msg.ID)
	h.autoDeleter.mu.Lock()
	defer h.autoDeleter.mu.Unlock()

	if t, exists := h.autoDeleter.timers[key]; exists {
		t.Stop()
	}

	h.autoDeleter.timers[key] = time.AfterFunc(d, func() {
		h.autoDeleter.mu.Lock()
		delete(h.autoDeleter.timers, key)
		h.autoDeleter.mu.Unlock()

		_ = b.Delete(msg)
	})
}

// cancelAutoDelete 取消消息的自动销毁任务
func (h *Handler) cancelAutoDelete(msg *tele.Message) {
	if msg == nil || msg.Chat == nil {
		return
	}
	key := fmt.Sprintf("%d:%d", msg.Chat.ID, msg.ID)
	h.autoDeleter.mu.Lock()
	defer h.autoDeleter.mu.Unlock()

	if t, exists := h.autoDeleter.timers[key]; exists {
		t.Stop()
		delete(h.autoDeleter.timers, key)
	}
}

// replyAutoDelete 发出回显消息并在 30 秒后静默销毁回显（原命令不清理保持记录，私聊与群聊均生效）
func (h *Handler) replyAutoDelete(c tele.Context, text string, opt ...interface{}) error {
	msg, err := c.Bot().Send(c.Chat(), text, opt...)
	if err != nil {
		return err
	}
	h.scheduleAutoDelete(c.Bot(), msg, 30*time.Second)
	return nil
}

// getCommandArgs 解析并清洗命令参数，自动兼容并剔除可能附带在命令名或参数末尾的 @BotUsername
func getCommandArgs(c tele.Context) []string {
	if c == nil {
		return nil
	}
	text := strings.TrimSpace(c.Text())
	if text == "" {
		return nil
	}
	rawFields := strings.Fields(text)
	if len(rawFields) == 0 {
		return nil
	}

	myUsername := ""
	if bot, ok := c.Bot().(*tele.Bot); ok && bot.Me != nil {
		myUsername = strings.ToLower(bot.Me.Username)
	}

	result := make([]string, 0, len(rawFields))
	for i, field := range rawFields {
		// 第一个字段是指令本身 (如 /filter 或 /filter@bot)
		if i == 0 {
			if atIdx := strings.Index(field, "@"); atIdx != -1 {
				field = field[:atIdx]
			}
			result = append(result, field)
			continue
		}

		// 后续字段为参数
		if myUsername != "" {
			lowerField := strings.ToLower(field)
			// 1. 完全匹配 @bot，直接丢弃该 token
			if lowerField == "@"+myUsername {
				continue
			}
			// 2. 字段末尾带有 @bot (如 龟|甲骨文@narwhal_monitor_bot)
			atSuffix := "@" + myUsername
			if strings.HasSuffix(lowerField, atSuffix) {
				field = field[:len(field)-len(atSuffix)]
				if field == "" {
					continue
				}
			}
		}

		result = append(result, field)
	}

	return result
}

// RegisterRoutes 统一挂载全局门禁中间件与声明式路由分组
func (h *Handler) RegisterRoutes(b *tele.Bot) {
	// 1. 全局交互审计与消息防护中间件及富文本内嵌回调分发
	b.Use(h.LoggingMiddleware)
	b.Handle(tele.OnCallback, h.HandleRawAdminCallback)

	// 2. 🌐 公共基础组 (任何人均可访问，不设身份门槛)
	public := b.Group()
	public.Handle("/start", h.HandleStart)
	public.Handle("/help", h.HandleHelp)
	public.Handle("/id", h.HandleID)
	public.Handle("/register", h.HandleRegister)
	public.Handle("/guest", h.HandleGuest)

	// 3. 🔔 订阅通知控制组 (正式白名单与游客均可控制自身会话的推送与静音)
	subscriber := b.Group()
	subscriber.Use(h.RequireControlPermission)
	subscriber.Handle("/sub", h.HandleSub)
	subscriber.Handle("/mute", h.HandleMute)

	// 4. 💎 正式白名单会员专属组 (自选地区、限价、高级正则与内联交互按钮)
	member := b.Group()
	member.Use(h.RequireMember)
	member.Handle("/menu", h.HandleMenu)
	member.Handle("/filter", h.HandleFilter)
	member.Handle("/bw", h.HandleBandwidth)

	// 白名单内联交互按钮
	member.Handle(&tele.Btn{Unique: "btn_reg"}, h.HandleBtnRegion)
	member.Handle(&tele.Btn{Unique: "btn_price"}, h.HandleBtnPrice)
	member.Handle(&tele.Btn{Unique: "btn_sub_toggle"}, h.HandleBtnSubToggle)
	member.Handle(&tele.Btn{Unique: "btn_refresh"}, h.HandleBtnRefresh)
	member.Handle(&tele.Btn{Unique: "btn_close_menu"}, h.HandleBtnCloseMenu)
	member.Handle(&tele.Btn{Unique: "btn_rare_menu"}, h.HandleBtnRareMenu)
	member.Handle(&tele.Btn{Unique: "btn_rare_toggle"}, h.HandleBtnRareToggle)
	member.Handle(&tele.Btn{Unique: "btn_rare_all"}, h.HandleBtnRareAll)
	member.Handle(&tele.Btn{Unique: "btn_rare_clear"}, h.HandleBtnRareClear)
	member.Handle(&tele.Btn{Unique: "btn_menu_home"}, h.HandleBtnMenuHome)

	// 5. 👑 超级管理员专属组 (系统状态、用户授权、库存扫描与全局广播)
	admin := b.Group()
	admin.Use(h.RequireAdmin)
	admin.Handle("/admin", h.HandleAdmin)
	admin.Handle("/user", h.HandleUser)
	admin.Handle("/check", h.HandleCheck)
	admin.Handle("/status", h.HandleStatus)
	admin.Handle("/broadcast", h.HandleBroadcast)

	// 管理员专属内联按钮
	admin.Handle(&tele.Btn{Unique: "btn_admin_menu"}, h.HandleAdmin)
	admin.Handle(&tele.Btn{Unique: "btn_admin_toggle_guest"}, h.HandleBtnToggleGuest)
	admin.Handle(&tele.Btn{Unique: "btn_guest_toggle"}, h.HandleBtnToggleGuest)
	admin.Handle(&tele.Btn{Unique: "btn_admin_guests"}, h.HandleBtnAdminGuests)
	admin.Handle(&tele.Btn{Unique: "btn_admin_status"}, h.HandleStatus)
	admin.Handle(&tele.Btn{Unique: "btn_admin_stats"}, h.HandleStatus)
	admin.Handle(&tele.Btn{Unique: "btn_admin_user_list"}, h.HandleBtnAdminUserList)
	admin.Handle(&tele.Btn{Unique: "btn_admin_users"}, h.HandleBtnAdminUsers)
}

// adminMenuCommands 管理员专属命令菜单（公共命令 + 收敛后的管理入口，/guest 仅保留隐藏兼容）。
var adminMenuCommands = []tele.Command{
	{Text: "start", Description: "开启监控向导与欢迎信息"},
	{Text: "menu", Description: "打开交互式过滤菜单面板"},
	{Text: "bw", Description: "设置带宽过滤门槛"},
	{Text: "filter", Description: "查看或配置高级正则过滤规则"},
	{Text: "sub", Description: "切换推送通知 (开启/暂停)"},
	{Text: "mute", Description: "开启临时免打扰 (/mute 1h)"},
	{Text: "id", Description: "查看当前会话的 Chat ID"},
	{Text: "help", Description: "查看命令语法与使用教程"},
	{Text: "admin", Description: "👑 [管理] 打开管理控制台"},
	{Text: "check", Description: "👑 [管理] 查询当前在售库存与命中"},
	{Text: "status", Description: "👑 [管理] 查看系统运行状态"},
	{Text: "user", Description: "👑 [管理] 用户管理"},
	{Text: "broadcast", Description: "👑 [管理] 向全员群发系统维护广播"},
}

// HandleBtnAdminUserList 兼容旧白名单列表按钮回调，统一进入合并用户列表。
func (h *Handler) HandleBtnAdminUserList(c tele.Context) error {
	return h.HandleBtnAdminUsers(c)
}

// HandleRawAdminCallback 统一分发富文本内嵌管理按钮的 admin: 回调数据。
func (h *Handler) HandleRawAdminCallback(c tele.Context) error {
	if c.Callback() == nil {
		return nil
	}
	if strings.HasPrefix(c.Callback().Data, "admin:") && c.Chat().Type != tele.ChatPrivate {
		return c.Respond(&tele.CallbackResponse{Text: "⚠️ 管理操作仅限私聊", ShowAlert: true})
	}
	var handler tele.HandlerFunc
	switch c.Callback().Data {
	case "admin:users", "admin:user_list":
		handler = h.HandleBtnAdminUsers
	case "admin:guests":
		handler = h.HandleBtnAdminGuests
	case "admin:guest_panel":
		handler = h.HandleBtnAdminGuestPanel
	case "admin:toggle_guest":
		c.Callback().Unique = "btn_admin_toggle_guest"
		handler = h.HandleBtnToggleGuest
	case "admin:guest_toggle":
		c.Callback().Unique = "btn_guest_toggle"
		handler = h.HandleBtnToggleGuest
	case "admin:check":
		handler = h.HandleCheck
	case "admin:status":
		handler = h.HandleStatus
	case "admin:menu":
		handler = h.HandleAdmin
	default:
		return nil
	}
	return h.RequireAdmin(handler)(c)
}

func (h *Handler) registerAdminCommands(b tele.API, adminID int64) {
	if adminID == 0 {
		return
	}
	_ = b.SetCommands(adminMenuCommands, tele.CommandScope{Type: tele.CommandScopeChat, ChatID: adminID})
}
