// Package bot - 用户账号体系与游客生命周期
//
// 负责处理游客模式注册与退出、游客控制台以及管理员对用户的授权管理：
// • /register - 快速登记加入游客体验模式
// • /guest    - 游客模式控制台（管理员展示管理面板，游客展示个人状态，访客引导开通）
// • /user     - 超级管理员专属用户管理 (/user add|del|upgrade|downgrade|list|guests)
package bot

import (
	"fmt"
	"html"
	"log"
	"strconv"
	"strings"
	"time"

	tele "gopkg.in/telebot.v4"
)

// HandleRegister /register 快速登记加入游客体验模式
func (h *Handler) HandleRegister(c tele.Context) error {
	chatID := c.Chat().ID
	senderID := c.Sender().ID

	// 游客体验限制：仅限在与 Bot 的私聊中开通
	if c.Chat().Type != tele.ChatPrivate {
		return h.replyAutoDelete(c, "⚠️ 游客体验模式仅限在与 Bot 的【个人私聊】中开通，群组会话暂不支持注册为游客。\n如需在群组中使用监控，请将群组 ID 发送给超级管理员开通专属白名单。", tele.ModeHTML)
	}

	// 1. 若是超级管理员
	if h.isAdmin(c) {
		return sendRichNotice(c, "👑 您是管理员，无需注册游客。")
	}

	// 2. 若是正式白名单
	if h.engine.IsAuthorized(chatID) || h.engine.IsAuthorized(senderID) {
		return h.replyAutoDelete(c, "💎 您已拥有【正式白名单会员】权限，享有 39 地区自选与高级过滤特权，无需降级为游客。", tele.ModeHTML)
	}

	// 频控保护：避免用户短时间内高频狂刷
	h.regMu.Lock()
	last := h.regLast[senderID]
	if time.Since(last) < 3*time.Second {
		h.regMu.Unlock()
		return h.replyAutoDelete(c, "⏳ 操作过于频繁，请稍候再试。")
	}
	h.regLast[senderID] = time.Now()
	h.regMu.Unlock()

	// 3. 执行游客注册
	userRemark := c.Sender().Username
	if userRemark == "" {
		userRemark = c.Sender().FirstName
	}
	cfg, isNew, err := h.engine.RegisterGuest(chatID, userRemark)
	if err != nil {
		log.Printf("[游客注册拒绝] 用户 %d (@%s) 注册未通过: %v", chatID, userRemark, err)
		return h.replyAutoDelete(c, fmt.Sprintf("⚠️ <b>注册未成功:</b> %s", html.EscapeString(err.Error())), tele.ModeHTML)
	}

	// 若已是游客且此前重复触发
	if !isNew {
		statusStr := "🟢 接收中"
		if !cfg.Subscribed {
			statusStr = "🔕 已暂停"
		}
		return h.replyAutoDelete(c, fmt.Sprintf("ℹ️ <b>您当前已是【Narwhal 游客用户】</b>\n\n"+
			"• <b>推送通道:</b> 🟢 默认激活（全量未过滤上新与补货）\n"+
			"• <b>推送状态:</b> %s\n"+
			"• <b>推送管理:</b> 发送 /sub 切换开启/暂停，发送 <code>/guest leave</code> 注销退出\n\n"+
			"<i>💡 游客模式为全量广播体验；自选地区与高级过滤仅对【正式白名单会员】开放。</i>", statusStr), tele.ModeHTML)
	}

	log.Printf("[游客注册成功] 用户 %d (@%s) 成功登记为新游客 (当前总游客: %d 人)", chatID, userRemark, h.engine.GetGuestCount())

	// 仅首次新注册时异步向超级管理员推送通知
	if h.adminID != 0 && chatID != h.adminID {
		go func() {
			guestCount := h.engine.GetGuestCount()
			maxGuests := h.engine.GetMaxGuests()
			limitDesc := "不限"
			if maxGuests > 0 {
				limitDesc = fmt.Sprintf("%d人", maxGuests)
			}
			adminNotify := fmt.Sprintf("<h3>🔔 新游客</h3>"+
				"<p>ID: <code>%d</code> (@%s)</p>"+
				"<p>游客: <b>%d</b> / %s</p>"+
				"<p>管理: <code>/user upgrade %d</code> · <code>/user del %d</code></p>",
				chatID, html.EscapeString(userRemark), guestCount, limitDesc, chatID, chatID)
			_ = sendRichTo(c.Bot(), &tele.Chat{ID: h.adminID}, adminNotify)
		}()
	}

	return h.replyAutoDelete(c, "🎉 <b>恭喜！您已成功登记为【Narwhal 游客用户】</b>\n\n"+
		"• <b>推送通道:</b> 🟢 默认激活（接收平台<b>全部未过滤</b>的上新与补货通知）\n"+
		"• <b>推送管理:</b> 发送 /sub 即可一键开启/暂停，发送 <code>/guest leave</code> 可注销退出\n\n"+
		"<i>💡 游客模式为全量广播体验；自选地区与高级过滤仅对【正式白名单会员】开放。</i>", tele.ModeHTML)
}

// HandleGuest /guest 游客模式智能控制台与状态中心 (根据调用者身份自适应呈现)
func (h *Handler) HandleGuest(c tele.Context) error {
	// 游客控制台与管理面板仅限在私聊中操作，防止群聊泄露游客隐私与管理控制按钮
	if c.Chat().Type != tele.ChatPrivate {
		return c.Send("⚠️ 游客体验模式与管理控制台仅限在与 Bot 的【个人私聊】中进行操作。")
	}

	chatID := c.Chat().ID
	senderID := c.Sender().ID
	args := getCommandArgs(c)

	// ==========================================
	// 场景 1: 超级管理员操作与管理控制面板
	// ==========================================
	if h.isAdmin(c) {
		// 若带有子参数，智能解析管理命令
		if len(args) > 1 {
			sub := strings.ToLower(args[1])
			// 1.1 纯数字智能解析 (例如 /guest 20 代替 /guest limit 20)
			if num, err := strconv.Atoi(sub); err == nil && num >= 0 {
				h.engine.SetMaxGuests(num)
				limitStr := "不限制"
				if num > 0 {
					limitStr = fmt.Sprintf("%d 人", num)
				}
				log.Printf("[系统配置] 管理员 %d 调整游客名额上限为: %s", senderID, limitStr)
				return sendRichNotice(c, fmt.Sprintf("✅ 游客上限: <b>%s</b>", limitStr))
			}

			// 1.2 /guest limit <数字>
			if sub == "limit" {
				if len(args) < 3 {
					limit := h.engine.GetMaxGuests()
					limitStr := "不限制"
					if limit > 0 {
						limitStr = fmt.Sprintf("%d 人", limit)
					}
					return sendRich(c, fmt.Sprintf("<p>游客上限: <b>%s</b></p><p>用法: <code>/guest limit &lt;N&gt;</code></p>", limitStr))
				}
				num, err := strconv.Atoi(args[2])
				if err != nil || num < 0 {
					return sendRichNotice(c, "❌ 人数必须为 ≥ 0 的整数")
				}
				h.engine.SetMaxGuests(num)
				limitStr := "不限制"
				if num > 0 {
					limitStr = fmt.Sprintf("%d 人", num)
				}
				log.Printf("[系统配置] 管理员 %d 调整游客名额上限为: %s", senderID, limitStr)
				return sendRichNotice(c, fmt.Sprintf("✅ 游客上限: <b>%s</b>", limitStr))
			}

			// 1.3 /guest on | open
			if sub == "on" || sub == "open" {
				h.engine.SetGuestModeEnabled(true)
				log.Printf("[系统配置] 管理员 %d 开启游客模式", senderID)
				return sendRichNotice(c, "✅ 游客模式已开启")
			}

			// 1.4 /guest off | close
			if sub == "off" || sub == "close" {
				h.engine.SetGuestModeEnabled(false)
				log.Printf("[系统配置] 管理员 %d 关闭游客模式", senderID)
				return sendRichNotice(c, "🛑 游客模式已关闭")
			}

			// 1.5 /guest list | guests (查看游客列表)
			if sub == "list" || sub == "guests" {
				return h.HandleBtnAdminGuests(c)
			}
		}

		// 管理员无参数输入 /guest 时，展示精美的【游客模式配置面板】与状态概览
		guestMode := h.engine.IsGuestModeEnabled()
		maxGuests := h.engine.GetMaxGuests()
		guestCount := h.engine.GetGuestCount()
		adminPanelText := renderGuestAdminPanelRich(guestMode, maxGuests, guestCount)
		return sendRich(c, adminPanelText)
	}

	// ==========================================
	// 场景 2: 游客主动退出命令: /guest leave
	// ==========================================
	if len(args) > 1 {
		sub := strings.ToLower(args[1])
		if sub == "leave" || sub == "exit" || sub == "quit" || sub == "off" {
			if h.engine.UnregisterGuest(chatID) || h.engine.UnregisterGuest(senderID) {
				log.Printf("[游客退出] 用户 %d 主动注销游客", senderID)
				return h.replyAutoDelete(c, "👋 您已成功退出游客名单，停止接收全量补货推送。\n<i>(后续随时可再次发送 /register 重新加入体验)</i>", tele.ModeHTML)
			}
			return h.replyAutoDelete(c, "您当前未登记为游客。", tele.ModeHTML)
		}
	}

	// ==========================================
	// 场景 3: 正式白名单会员调用 /guest
	// ==========================================
	if h.engine.IsAuthorized(chatID) || h.engine.IsAuthorized(senderID) {
		return h.replyAutoDelete(c, "💎 <b>您当前已拥有【正式白名单会员】权限</b>\n\n"+
			"• 您已拥有正式白名单会员权限，无需重复开通。\n\n"+
			"<i>💡 发送 /menu 打开您的专属定制面板，发送 /sub 可随时启闭推送。</i>", tele.ModeHTML)
	}

	// ==========================================
	// 场景 4: 已经是游客的用户调用 /guest (展示我的游客状态)
	// ==========================================
	if h.engine.IsGuest(chatID) || h.engine.IsGuest(senderID) {
		cfg := h.engine.GetChatConfig(chatID)
		statusStr := "🔔 正常推送中"
		if !cfg.Subscribed {
			statusStr = "🔕 已暂停推送"
		}

		return h.replyAutoDelete(c, fmt.Sprintf("👤 <b>【Narwhal 游客模式当前状态】</b>\n\n"+
			"• <b>身份权限:</b> 👤 游客体验模式\n"+
			"• <b>您的 ID:</b> <code>%d</code>\n"+
			"• <b>推送通道:</b> 🟢 平台全部未过滤补货广播\n"+
			"• <b>推送状态:</b> %s\n\n"+
			"<b>🛠️ 常用指令速查:</b>\n"+
			"• /sub - 快速切换开启/暂停推送\n"+
			"• <code>/mute 1h</code> - 开启临时免打扰 1 小时\n"+
			"• <code>/guest leave</code> - 注销并退出游客名单\n\n"+
			"<i>💡 提示: 自选地区/限价/正则过滤仅对【正式白名单会员】开放。如需专属定制，请将您的 ID 发送给管理员申请转正！</i>", chatID, statusStr), tele.ModeHTML)
	}

	// ==========================================
	// 场景 5: 未注册新访客调用 /guest (介绍游客模式并引导注册)
	// ==========================================
	guestAvailable := h.engine.IsGuestModeEnabled()
	statusTip := "🟢 当前开放体验中"
	if !guestAvailable {
		statusTip = "🔴 当前暂未开放注册 (请联系管理员)"
	}

	return h.replyAutoDelete(c, fmt.Sprintf("👋 <b>【Narwhal Cloud 游客体验模式说明】</b>\n\n"+
		"• <b>通道特性:</b> 接收平台全部未过滤的最新补货与上新推送\n"+
		"• <b>当前状态:</b> %s\n\n"+
		"🚀 <b>如何开通体验？</b>\n"+
		"直接发送 /register 即可一键登记开通，激活补货推送。\n\n"+
		"<i>💡 注: 如需定制地区、限价或带宽过滤，可联系管理员开通正式白名单。</i>", statusTip), tele.ModeHTML)
}

// HandleUser 管理员专属白名单用户管理指令
func (h *Handler) HandleUser(c tele.Context) error {
	if c.Chat().Type != tele.ChatPrivate {
		return sendRichNotice(c, "⚠️ /user 仅限私聊使用。")
	}

	args := getCommandArgs(c)
	if len(args) <= 1 {
		usage := `<h3>👤 用户管理</h3><ul>
<li><code>/user add &lt;ID&gt; [备注]</code></li>
<li><code>/user upgrade &lt;ID&gt;</code></li>
<li><code>/user downgrade &lt;ID&gt;</code></li>
<li><code>/user del &lt;ID&gt;</code></li>
<li>/user list - 统一用户列表</li></ul><p><i>游客与名额请通过 /admin → 游客 管理。</i></p>`
		return sendRich(c, usage)
	}

	subCmd := strings.ToLower(args[1])
	switch subCmd {
	case "add":
		if len(args) < 3 {
			return sendRichNotice(c, "❌ 用法: <code>/user add &lt;ID&gt; [备注]</code>")
		}
		targetID, err := strconv.ParseInt(args[2], 10, 64)
		if err != nil {
			return sendRichNotice(c, "❌ ID 必须为数字")
		}
		remark := ""
		if len(args) >= 4 {
			remark = strings.Join(args[3:], " ")
		}
		h.engine.AuthorizeChat(targetID, remark)

		// 若为私聊用户 (ID > 0)，尝试主动私发开通问候
		if targetID > 0 {
			go func() {
				_, _ = c.Bot().Send(&tele.Chat{ID: targetID},
					"🎉 <b>管理员已为您开通 Narwhal Cloud 监控正式权限！</b>\n\n"+
						"• 发送 /menu 即可打开控制台定制地区与价格\n"+
						"• 发送 <code>/bw 50</code> 设置带宽门槛\n"+
						"• 发送 <code>/filter regex 优化</code> 定制高级正则\n"+
						"• 发送 /help 查看完整帮助\n\n"+
						"<i>💡 您的专属监控已自动开启，有符合您偏好的补货将在此第一时间推送！</i>", tele.ModeHTML)
			}()
		}

		remarkDesc := ""
		if remark != "" {
			remarkDesc = fmt.Sprintf(" (备注: %s)", html.EscapeString(remark))
		}
		log.Printf("[权限管理] 管理员将用户 %d 加入正式白名单%s", targetID, remarkDesc)
		return sendRichNotice(c, fmt.Sprintf("✅ 已加入白名单: <code>%d</code>%s", targetID, remarkDesc))

	case "upgrade":
		if len(args) < 3 {
			return sendRichNotice(c, "❌ 用法: <code>/user upgrade &lt;ID&gt;</code>")
		}
		targetID, err := strconv.ParseInt(args[2], 10, 64)
		if err != nil {
			return sendRichNotice(c, "❌ ID 必须为数字")
		}
		if h.engine.UpgradeGuestToAuth(targetID) {
			log.Printf("[权限管理] 管理员将游客 %d 转正为正式白名单", targetID)
			if targetID > 0 {
				go func() {
					_, _ = c.Bot().Send(&tele.Chat{ID: targetID},
						"🎉 <b>恭喜！管理员已将您升级为【正式白名单会员】！</b>\n\n"+
							"• 您已解锁专属过滤特权！\n"+
							"• 发送 /menu 自由定制地区与价格上限\n"+
							"• 发送 <code>/bw 50</code> 过滤带宽门槛\n"+
							"• 发送 <code>/filter regex 优化</code> 定制线路高级正则", tele.ModeHTML)
				}()
			}
			return sendRichNotice(c, fmt.Sprintf("✅ 已将 <code>%d</code> 转正", targetID))
		}
		return sendRichNotice(c, fmt.Sprintf("❌ 未找到 <code>%d</code>", targetID))

	case "downgrade":
		if len(args) < 3 {
			return sendRichNotice(c, "❌ 用法: <code>/user downgrade &lt;ID&gt;</code>")
		}
		targetID, err := strconv.ParseInt(args[2], 10, 64)
		if err != nil {
			return sendRichNotice(c, "❌ ID 必须为数字")
		}
		if targetID == h.adminID {
			return sendRichNotice(c, "⚠️ 不能降级管理员")
		}
		if targetID < 0 {
			return sendRichNotice(c, "⚠️ 群组不能降级为游客")
		}
		if h.engine.DowngradeAuthToGuest(targetID) {
			log.Printf("[权限管理] 管理员将用户 %d 降级为游客模式", targetID)
			return sendRichNotice(c, fmt.Sprintf("✅ 已将 <code>%d</code> 降为游客", targetID))
		}
		return sendRichNotice(c, fmt.Sprintf("❌ 未找到 <code>%d</code>", targetID))

	case "guests", "guest":
		return h.HandleBtnAdminGuests(c)

	case "del", "rm", "delete":
		if len(args) < 3 {
			return sendRichNotice(c, "❌ 用法: <code>/user del &lt;ID&gt;</code>")
		}
		targetID, err := strconv.ParseInt(args[2], 10, 64)
		if err != nil {
			return sendRichNotice(c, "❌ ID 必须为数字")
		}
		if targetID == h.adminID {
			return sendRichNotice(c, "⚠️ 不能移除管理员")
		}
		if h.engine.RevokeChat(targetID) {
			return sendRichNotice(c, fmt.Sprintf("✅ 已将 <code>%d</code> 移出白名单/游客", targetID))
		}
		return sendRichNotice(c, fmt.Sprintf("❌ 未找到 <code>%d</code>", targetID))

	case "list":
		auths := h.engine.GetAllAuthorizedChats()
		guests := h.engine.GetAllGuestChats()
		if len(auths)+len(guests) == 0 {
			return sendRichNotice(c, "👥 暂无用户")
		}

		return sendRich(c, renderAllUsersRich(auths, guests, h.adminID))

	default:
		return sendRichNotice(c, "❌ 未知子命令，发送 /user 查看用法")
	}
}
