package bot

import (
	"fmt"
	"html"
	"strings"
	"time"

	"narwhal-monitor/internal/filter"
)

// renderAdminPanelRich 渲染超级管理员主控制台富文本（摘要直接显示在消息正文）。
func renderAdminPanelRich(authCount, subCount int, guestMode bool, maxGuests, guestCount int, adminID int64, stockSummary, statusSummary string) string {
	guestLabel := "🔴 关闭"
	if guestMode {
		guestLabel = "开启"
	}
	limitStr := "不限"
	if maxGuests > 0 {
		limitStr = fmt.Sprintf("%d", maxGuests)
	}
	totalUsers := authCount + guestCount

	var sb strings.Builder
	sb.WriteString("<h3>👑 管理控制台</h3>")
	sb.WriteString(fmt.Sprintf("<p>管理员 <code>%d</code></p>", adminID))
	sb.WriteString(fmt.Sprintf("<p>👥 用户：<b>%d</b>（白名单 %d · 游客 %d · 推送中 %d）</p>", totalUsers, authCount, guestCount, subCount))
	sb.WriteString(fmt.Sprintf("<p>🌐 游客：%s · <b>%d</b> / %s</p>", guestLabel, guestCount, limitStr))
	sb.WriteString(fmt.Sprintf("<p>📦 库存：%s</p>", stockSummary))
	sb.WriteString(fmt.Sprintf("<p>📊 状态：%s</p>", statusSummary))
	sb.WriteString(`<p><tg-button type="callback_data" data="admin:users">👥 用户</tg-button> <tg-button type="callback_data" data="admin:guest_panel">🌐 游客</tg-button> <tg-button type="callback_data" data="admin:check">📦 库存</tg-button> <tg-button type="callback_data" data="admin:status">📊 状态</tg-button></p>`)
	return sb.String()
}

// renderGuestAdminPanelRich 渲染游客模式管理中心富文本。
func renderGuestAdminPanelRich(guestMode bool, maxGuests, guestCount int) string {
	guestStatus := "🔴 关闭"
	if guestMode {
		guestStatus = "开启"
	}
	limitStr := "不限"
	if maxGuests > 0 {
		limitStr = fmt.Sprintf("%d", maxGuests)
	}
	guestRow := fmt.Sprintf("<b>%d</b> / %s", guestCount, limitStr)
	if maxGuests > 0 {
		rem := maxGuests - guestCount
		if rem <= 0 {
			guestRow += "（已满）"
		} else {
			guestRow += fmt.Sprintf("（剩余 %d）", rem)
		}
	}

	var sb strings.Builder
	sb.WriteString("<h3>🌐 游客</h3>")
	sb.WriteString(fmt.Sprintf("<p>开关 %s</p>", guestStatus))
	sb.WriteString(fmt.Sprintf("<p>游客 %s</p>", guestRow))
	sb.WriteString(`<p><tg-button type="callback_data" data="admin:guest_toggle">🌐 切换开关</tg-button> <tg-button type="callback_data" data="admin:users">👥 用户</tg-button></p>`)
	sb.WriteString("<p><i>名额调整: <code>/guest limit N</code>（0 为不限）</i></p>")
	return sb.String()
}

// renderAllUsersRich 渲染合并后的管理员/白名单/游客列表富文本。
func renderAllUsersRich(auths []filter.ChatConfig, guests []*filter.ChatConfig, adminID int64) string {
	total := len(auths) + len(guests)
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("<h3>👥 用户（%d）</h3>", total))

	now := time.Now()
	idx := 0
	for _, cfg := range auths {
		idx++
		roleIcon := "👤"
		roleLabel := "白名单"
		if cfg.ChatID == adminID {
			roleIcon = "👑"
			roleLabel = "管理员"
		} else if cfg.ChatID < 0 {
			roleIcon = "👥"
			roleLabel = "群组"
		}

		statusStr := "🔔 接收中"
		if !cfg.Subscribed {
			statusStr = "🔕 已暂停"
		} else if !cfg.MutedUntil.IsZero() && now.Before(cfg.MutedUntil) {
			statusStr = "🟡 静音中"
		}

		regStr := "全地区"
		if len(cfg.QuickRegions) > 0 {
			regions := make([]string, len(cfg.QuickRegions))
			for j, r := range cfg.QuickRegions {
				regions[j] = html.EscapeString(r)
			}
			regStr = strings.Join(regions, ", ")
		}
		priceStr := "不限"
		if cfg.QuickMaxPrice > 0 {
			priceStr = fmt.Sprintf("≤%g$", cfg.QuickMaxPrice)
		}

		sb.WriteString("<details><summary>")
		sb.WriteString(fmt.Sprintf("<b>#%d</b> %s <code>%d</code> · %s", idx, roleIcon, cfg.ChatID, roleLabel))
		if cfg.Remark != "" {
			sb.WriteString(" · " + html.EscapeString(cfg.Remark))
		}
		sb.WriteString("</summary><ul>")
		sb.WriteString(fmt.Sprintf("<li>状态: %s</li>", statusStr))
		sb.WriteString(fmt.Sprintf("<li>规则: %d 条</li>", len(cfg.Rules)))
		sb.WriteString(fmt.Sprintf("<li>地区: <code>%s</code> | 限价: <code>%s</code></li>", regStr, priceStr))
		if cfg.ChatID != adminID {
			if cfg.ChatID < 0 {
				sb.WriteString(fmt.Sprintf("<li>操作: <code>/user del %d</code></li>", cfg.ChatID))
			} else {
				sb.WriteString(fmt.Sprintf("<li>操作: <code>/user downgrade %d</code> · <code>/user del %d</code></li>", cfg.ChatID, cfg.ChatID))
			}
		}
		sb.WriteString("</ul></details>")
	}
	for _, cfg := range guests {
		if cfg == nil {
			continue
		}
		idx++
		statusStr := "🔔 接收中"
		if !cfg.Subscribed {
			statusStr = "🔕 已暂停"
		}
		sb.WriteString("<details><summary>")
		sb.WriteString(fmt.Sprintf("<b>#%d</b> 👤 <code>%d</code> · 游客", idx, cfg.ChatID))
		if cfg.Remark != "" {
			sb.WriteString(" · @" + html.EscapeString(cfg.Remark))
		}
		sb.WriteString("</summary><ul>")
		sb.WriteString(fmt.Sprintf("<li>状态: %s</li>", statusStr))
		sb.WriteString(fmt.Sprintf("<li>操作: <code>/user upgrade %d</code> · <code>/user del %d</code></li>", cfg.ChatID, cfg.ChatID))
		sb.WriteString("</ul></details>")
	}
	return sb.String()
}

// renderAdminWelcomeRich 渲染超级管理员 /start 欢迎页富文本（仅入口导航）。
func renderAdminWelcomeRich(chatID int64) string {
	return fmt.Sprintf(`<h3>👑 管理控制台</h3>
<p>管理员 ID: <code>%d</code></p>
<p>入口: /admin · 帮助: /help</p>`, chatID)
}

// renderAdminHelpRich 渲染超级管理员 /help 帮助页富文本（唯一完整命令表）。
func renderAdminHelpRich() string {
	return `<h3>📖 命令指南</h3>
<h4>基础</h4>
<ul>
<li>/start - 开启向导与欢迎信息</li>
<li>/menu - 交互式控制台</li>
<li>/id - 会话 ID</li>
<li>/sub - 推送开关</li>
</ul>
<h4>过滤规则</h4>
<ul>
<li><code>/bw 50</code> - 带宽门槛</li>
<li><code>/mute 1h</code> - 临时免打扰</li>
<li><code>/filter list</code> - 规则列表</li>
<li><code>/filter regex 优化|cn2|9929|cmi</code> - 正向正则</li>
<li><code>/filter exclude 实验|无v4|纯v6</code> - 排除正则</li>
<li><code>/filter add price&lt;=0.5 ram&gt;=256m</code> - 复合规则</li>
<li><code>/filter del r1001</code> - 删除规则</li>
<li><code>/filter clear</code> - 清空规则</li>
</ul>
<h4>示例</h4>
<ul>
<li><code>/filter regex 64m|128m</code> - 64M/128M</li>
<li><code>/filter regex 双栈|v4|端口</code> - IPv4 端口 NAT</li>
<li><code>/filter add ram&lt;=128m price&lt;=0.3</code> - ≤128M 且 ≤$0.3</li>
<li><code>/filter add price&lt;=1 region=HK,JP</code> - 港/日且 ≤$1</li>
</ul>
<h4>管理员</h4>
<ul>
<li>/admin - 管理控制台</li>
<li>/user list - 统一用户列表</li>
<li><code>/user add &lt;ID&gt; [备注]</code> - 授权白名单</li>
<li><code>/user upgrade &lt;ID&gt;</code> - 游客转正</li>
<li><code>/user downgrade &lt;ID&gt;</code> - 降为游客</li>
<li><code>/user del &lt;ID&gt;</code> - 移除用户</li>
<li>/check - 库存扫描</li>
<li>/status - 运行状态</li>
<li><code>/broadcast &lt;内容&gt;</code> - 全员广播</li>
</ul>`
}
