// Package bot - 平台监控、库存扫描与运维管理
//
// 负责库存实时检索、平台运行状态透视与管理员广播运维：
// • /check     - 立即扫描平台实时在售库存与命中套餐 (快照瞬时检索)
// • /status    - 查看系统监控、物理内存与 Narwhal 账户运行状态
// • /broadcast - 向全体活跃订阅会话群发系统维护广播
//
// 【管理按钮】:
// • btn_admin_menu: 打开管理员主面板
// • btn_admin_toggle_guest: 一键开关游客模式
// • btn_admin_guests: 查看全部游客列表
// • btn_admin_status: 刷新运行状态
// • btn_admin_user_list: 查看正式白名单列表
package bot

import (
	"context"
	"fmt"
	"html"
	"log"
	"os"
	"runtime"
	"sort"
	"strings"
	"time"

	tele "gopkg.in/telebot.v4"

	"narwhal-monitor/internal/api"
	"narwhal-monitor/internal/filter"
)

// planToPayload 将平台套餐转换为过滤引擎使用的统一载荷。
func planToPayload(p api.PublicPlan) filter.ItemPayload {
	fullDesc := p.MachineDescription
	if p.Description != "" {
		if fullDesc != "" {
			fullDesc += " " + p.Description
		} else {
			fullDesc = p.Description
		}
	}
	return filter.ItemPayload{
		Type:        "plan",
		ID:          p.ID,
		Title:       p.Name,
		Description: fullDesc,
		Region:      p.MachineRegion,
		Price:       p.PriceMonthly,
		CPU:         p.CPU,
		RamMB:       p.RamMB,
		DiskGB:      p.DiskGB,
		Bandwidth:   p.BandwidthMbps,
		MachineName: p.MachineName,
		Tags:        p.MachineTags,
		Remaining:   p.Remaining,
	}
}

// HandleCheck /check 立即扫描并返回当前符合条件的在售套餐（管理员专属）
func (h *Handler) HandleCheck(c tele.Context) error {
	chatID := c.Chat().ID
	senderID := c.Sender().ID
	isCallback := c.Callback() != nil
	if isCallback {
		_ = c.Respond(&tele.CallbackResponse{Text: "正在扫描库存..."})
	}

	log.Printf("[指令执行] 管理员 %d 执行 /check 扫描实时在售套餐", senderID)

	if h.apiClient == nil {
		return sendRichNotice(c, "❌ API 未就绪")
	}

	plans, cacheTime := h.apiClient.GetCachedPlans()
	if len(plans) == 0 {
		h.checkMu.Lock()
		// 双重检查锁定：若并发请求排队期间前序请求已完成拉取并建立缓存，直接复用
		plans, cacheTime = h.apiClient.GetCachedPlans()
		if len(plans) == 0 {
			if time.Since(h.lastDirectPoll) < 10*time.Second {
				h.checkMu.Unlock()
				return sendRichNotice(c, "⏳ 库存数据同步中，请稍后重试")
			}
			h.lastDirectPoll = time.Now()

			var msgWait *tele.Message
			if !isCallback {
				msgWait, _ = sendRichMsg(c, "<p>🔍 正在扫描库存...</p>")
			}

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			var err error
			plans, err = h.apiClient.GetPlans(ctx)
			cancel()

			if msgWait != nil {
				_ = c.Bot().Delete(msgWait)
			}

			if err != nil {
				h.checkMu.Unlock()
				return sendRichNotice(c, fmt.Sprintf("❌ 获取库存失败: %s", html.EscapeString(err.Error())))
			}
			cacheTime = time.Now()
		}
		h.checkMu.Unlock()
	}

	// 统计地区库存与符合条件的套餐
	regionStock := make(map[string]int)
	var matchedPlans []api.PublicPlan

	for _, p := range plans {
		if p.SoldOut || p.RamInsufficient {
			continue
		}
		reg := strings.ToUpper(p.MachineRegion)
		regionStock[reg]++

		// 构建虚拟 Payload 送入过滤引擎检验
		payload := planToPayload(p)

		if h.engine.Evaluate(chatID, &payload) {
			matchedPlans = append(matchedPlans, p)
		}
	}

	var sb strings.Builder
	sb.WriteString("<h3>📊 实时库存</h3>")
	sb.WriteString("<h4>🌍 在售机房</h4>")
	if len(regionStock) == 0 {
		sb.WriteString("<p><i>暂无在售</i></p>")
	} else {
		var regions []string
		for reg := range regionStock {
			regions = append(regions, reg)
		}
		sort.Strings(regions)
		sb.WriteString("<table><tr><th>地区</th><th>代码</th><th>在售</th></tr>")
		for _, reg := range regions {
			flag := GetRegionFlag(reg)
			name := GetRegionName(reg)
			sb.WriteString(fmt.Sprintf("<tr><td>%s %s</td><td><code>%s</code></td><td><b>%d</b> 款</td></tr>",
				flag, html.EscapeString(name), html.EscapeString(reg), regionStock[reg]))
		}
		sb.WriteString("</table>")
	}

	sb.WriteString("<h4>🎯 命中套餐</h4>")
	if len(matchedPlans) == 0 {
		sb.WriteString("<p><i>无命中套餐</i></p>")
	} else {
		sb.WriteString("<table><tr><th>地区</th><th>套餐</th><th>月付</th><th>规格</th><th>库存</th></tr>")
		limit := len(matchedPlans)
		if limit > 6 {
			limit = 6
		}
		for i := 0; i < limit; i++ {
			p := matchedPlans[i]
			stockStr := "充足"
			if p.Remaining > 0 {
				stockStr = fmt.Sprintf("仅剩 %d 台", p.Remaining)
			}
			regFlag := GetRegionFlag(p.MachineRegion)
			sb.WriteString(fmt.Sprintf("<tr><td>%s</td><td><b>%s</b></td><td>%s</td><td>%dc/%dM/%dG</td><td><code>%s</code></td></tr>",
				regFlag, html.EscapeString(p.Name), formatPrice(p.PriceMonthly),
				p.CPU, p.RamMB, p.DiskGB, html.EscapeString(stockStr)))
		}
		sb.WriteString("</table>")
		if len(matchedPlans) > 6 {
			sb.WriteString(fmt.Sprintf("<p><i>另有 %d 款未展示</i></p>", len(matchedPlans)-6))
		}
	}
	sb.WriteString(fmt.Sprintf("<footer>⏰ %s</footer>", cacheTime.Format("15:04:05")))
	return sendRich(c, sb.String())
}

// HandleStatus /status 监控与服务健康度概览 (超级管理员专属)
func (h *Handler) HandleStatus(c tele.Context) error {
	if c.Callback() != nil {
		_ = c.Respond()
	}
	if c.Chat().Type != tele.ChatPrivate {
		return sendRichNotice(c, "⚠️ /status 仅限私聊使用。")
	}

	uptime := time.Since(h.startTime).Truncate(time.Second)
	auths := h.engine.GetAllAuthorizedChats()
	subs := h.engine.GetAllSubscribedChats()
	guests := h.engine.GetAllGuestChats()

	var userCount, groupCount int
	for _, cfg := range auths {
		if cfg.ChatID < 0 {
			groupCount++
		} else {
			userCount++
		}
	}

	authStatus := "公开"
	if h.apiClient != nil && h.apiClient.HasAuth() {
		authStatus = "已认证"
	}

	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	allocMB := float64(m.Alloc) / 1024 / 1024

	memDesc := fmt.Sprintf("堆 %.2f MB", allocMB)
	if data, err := os.ReadFile("/proc/self/statm"); err == nil {
		var total, resident int64
		if n, _ := fmt.Sscanf(string(data), "%d %d", &total, &resident); n >= 2 {
			rssMB := float64(resident*int64(os.Getpagesize())) / 1024 / 1024
			memDesc = fmt.Sprintf("RSS %.1f MB", rssMB)
		}
	}

	var sb strings.Builder
	sb.WriteString("<h3>📊 服务状态</h3>")
	sb.WriteString("<table><tr><th>项目</th><th>值</th></tr>")
	sb.WriteString(fmt.Sprintf("<tr><td>运行时长</td><td>%s</td></tr>", uptime))
	sb.WriteString(fmt.Sprintf("<tr><td>订阅</td><td><b>%d</b>（白名单 %d | 游客 %d）</td></tr>", len(subs), len(auths), len(guests)))
	sb.WriteString(fmt.Sprintf("<tr><td>白名单</td><td>%d（个人 %d | 群组 %d）</td></tr>", len(auths), userCount, groupCount))
	sb.WriteString(fmt.Sprintf("<tr><td>API</td><td>%s</td></tr>", authStatus))
	sb.WriteString(fmt.Sprintf("<tr><td>内存</td><td>%s</td></tr>", memDesc))
	sb.WriteString(fmt.Sprintf("<tr><td>协程</td><td>%d</td></tr>", runtime.NumGoroutine()))
	sb.WriteString("</table>")

	if h.apiClient != nil && h.apiClient.HasAuth() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if me, err := h.apiClient.GetMe(ctx); err == nil {
			sb.WriteString("<h4>🐳 账户</h4>")
			sb.WriteString("<table>")
			sb.WriteString(fmt.Sprintf("<tr><td>邮箱</td><td>%s</td></tr>", html.EscapeString(me.Email)))
			sb.WriteString(fmt.Sprintf("<tr><td>余额</td><td>$%.2f</td></tr>", me.AvailableBalance))
			sb.WriteString("</table>")
		}
	}
	return sendRich(c, sb.String())
}

// HandleBroadcast /broadcast <消息内容> 向所有白名单授权且订阅的会话群发通知
func (h *Handler) HandleBroadcast(c tele.Context) error {
	if c.Chat().Type != tele.ChatPrivate {
		return sendRichNotice(c, "⚠️ <code>/broadcast</code> 仅限私聊使用。")
	}

	rawText := strings.TrimSpace(c.Text())
	firstSpace := strings.IndexAny(rawText, " \t\n")
	if firstSpace == -1 {
		return sendRichNotice(c, "❌ 用法: <code>/broadcast &lt;内容&gt;</code>")
	}

	msgContent := strings.TrimSpace(rawText[firstSpace:])
	if msgContent == "" {
		return sendRichNotice(c, "❌ 内容不能为空")
	}
	subscribers := h.engine.GetAllSubscribedChats()
	if len(subscribers) == 0 {
		return sendRichNotice(c, "⚠️ 暂无订阅会话")
	}

	broadcastMsg := fmt.Sprintf("📢 <b>【系统全员广播】</b>\n\n%s\n\n⏰ <i>发布时间: %s</i>",
		html.EscapeString(msgContent),
		time.Now().Format("2006-01-02 15:04:05"))

	successCount := 0
	failCount := 0

	log.Printf("[全员广播] 管理员 %d 触发广播，当前订阅列表(%d人): %v，内容: %s", c.Sender().ID, len(subscribers), subscribers, msgContent)

	for _, chatID := range subscribers {
		sentMsg, err := c.Bot().Send(&tele.Chat{ID: chatID}, broadcastMsg, tele.ModeHTML)
		if err != nil {
			failCount++

			// 检查 Telegram 429 Flood Wait 熔断退避
			if floodWait := parseFloodWait(err); floodWait > 0 {
				log.Printf("[广播熔断] 触发 Telegram 429 Flood Wait，暂停广播 %v", floodWait)
				time.Sleep(floodWait)
			}

			errStr := strings.ToLower(err.Error())
			log.Printf("[广播详情] Chat %d 发送失败: %v", chatID, err)
			if strings.Contains(errStr, "blocked") || strings.Contains(errStr, "deactivated") || strings.Contains(errStr, "chat not found") {
				if h.engine.IsGuest(chatID) {
					h.engine.UnregisterGuest(chatID)
					log.Printf("[广播自愈] 检测到游客 Chat %d 已拉黑或注销，已自动注销并释放名额", chatID)
				} else {
					h.engine.SetSubscribed(chatID, false)
					log.Printf("[广播自愈] 检测到白名单 Chat %d 已拉黑或注销，已自动暂停其推送订阅", chatID)
				}
			}
		} else {
			successCount++
			msgID := 0
			if sentMsg != nil {
				msgID = sentMsg.ID
			}
			log.Printf("[广播详情] Chat %d 发送成功 (消息ID: %d)", chatID, msgID)
		}
		// 频率控制：间隔 40ms 发信，限制全局广播在 25 msg/s 内，彻底杜绝 Telegram 429 Flood Wait
		time.Sleep(40 * time.Millisecond)
	}
	log.Printf("[全员广播结束] 成功: %d, 失败: %d", successCount, failCount)

	return sendRich(c, fmt.Sprintf("<p>✅ 广播完成：成功 <b>%d</b>，失败 <b>%d</b></p>", successCount, failCount))
}

// HandleAdmin /admin 超级管理员主控制台
func (h *Handler) HandleAdmin(c tele.Context) error {
	if c.Chat().Type != tele.ChatPrivate {
		return sendRichNotice(c, "⚠️ /admin 仅限私聊使用。")
	}

	// 动态激活管理员特权菜单
	go h.registerAdminCommands(c.Bot(), c.Sender().ID)

	auths := h.engine.GetAllAuthorizedChats()
	subs := h.engine.GetAllSubscribedChats()
	guestMode := h.engine.IsGuestModeEnabled()
	guestCount := h.engine.GetGuestCount()

	stockSummary := "暂无缓存"
	if h.apiClient != nil {
		if plans, _ := h.apiClient.GetCachedPlans(); len(plans) > 0 {
			onSale, matched := 0, 0
			for _, p := range plans {
				if p.SoldOut || p.RamInsufficient {
					continue
				}
				onSale++
				payload := planToPayload(p)
				if h.engine.Evaluate(c.Chat().ID, &payload) {
					matched++
				}
			}
			stockSummary = fmt.Sprintf("在售 <b>%d</b> 款 · 命中 <b>%d</b> 款", onSale, matched)
		}
	}

	apiState := "公开"
	if h.apiClient != nil && h.apiClient.HasAuth() {
		apiState = "已认证"
	}
	statusSummary := fmt.Sprintf("运行 %s · API %s", time.Since(h.startTime).Truncate(time.Second), apiState)

	text := renderAdminPanelRich(len(auths), len(subs), guestMode, h.engine.GetMaxGuests(), guestCount, h.adminID, stockSummary, statusSummary)

	return sendRich(c, text)
}

// HandleBtnToggleGuest 控制台切换游客模式回调（仅 toast 提示新状态，不刷新面板）。
func (h *Handler) HandleBtnToggleGuest(c tele.Context) error {
	newStatus := !h.engine.IsGuestModeEnabled()
	h.engine.SetGuestModeEnabled(newStatus)
	log.Printf("[系统配置] 管理员通过控制台切换游客模式为: %v", newStatus)

	state := "已关闭"
	if newStatus {
		state = "已开启"
	}
	limitStr := "不限"
	if maxGuests := h.engine.GetMaxGuests(); maxGuests > 0 {
		limitStr = fmt.Sprintf("%d", maxGuests)
	}
	msg := fmt.Sprintf("游客开关：%s · %d/%s", state, h.engine.GetGuestCount(), limitStr)
	_ = c.Respond(&tele.CallbackResponse{Text: msg})
	return nil
}

// HandleBtnAdminGuestPanel 打开游客模式管理面板回调（发送新消息）。
func (h *Handler) HandleBtnAdminGuestPanel(c tele.Context) error {
	_ = c.Respond()
	text := renderGuestAdminPanelRich(h.engine.IsGuestModeEnabled(), h.engine.GetMaxGuests(), h.engine.GetGuestCount())
	return sendRich(c, text)
}

// HandleBtnAdminUsers 控制台查看全部用户回调（发送新消息）。
func (h *Handler) HandleBtnAdminUsers(c tele.Context) error {
	if c.Chat().Type != tele.ChatPrivate {
		return c.Respond(&tele.CallbackResponse{Text: "⚠️ 仅限私聊查看", ShowAlert: true})
	}
	if c.Callback() != nil {
		_ = c.Respond()
	}
	auths := h.engine.GetAllAuthorizedChats()
	guests := h.engine.GetAllGuestChats()
	if len(auths)+len(guests) == 0 {
		return sendRichNotice(c, "👥 暂无用户")
	}
	return sendRich(c, renderAllUsersRich(auths, guests, h.adminID))
}

// HandleBtnAdminGuests 兼容旧游客列表入口，统一进入合并用户列表。
func (h *Handler) HandleBtnAdminGuests(c tele.Context) error {
	return h.HandleBtnAdminUsers(c)
}
