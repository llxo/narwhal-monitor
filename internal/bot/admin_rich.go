package bot

import (
	"fmt"
	"html"
	"strings"
	"time"

	"narwhal-monitor/internal/filter"
)

// renderAdminPanelRich 渲染超级管理员主控制台富文本。
func renderAdminPanelRich(authCount, subCount int, guestMode bool, maxGuests, guestCount int, adminID int64) string {
	guestStatus := "🔴 已关闭"
	if guestMode {
		guestStatus = "🟢 已开启"
	}
	limitStr := "不限"
	if maxGuests > 0 {
		limitStr = fmt.Sprintf("%d 人", maxGuests)
	}

	var sb strings.Builder
	sb.WriteString("<h3>👑 Narwhal Monitor 超级管理员控制台</h3>")
	sb.WriteString("<table>")
	sb.WriteString("<tr><th>项目</th><th>状态</th></tr>")
	sb.WriteString(fmt.Sprintf("<tr><td>正式白名单</td><td><b>%d</b> 个专属会话（推送中: %d）</td></tr>", authCount, subCount))
	sb.WriteString(fmt.Sprintf("<tr><td>游客模式</td><td>%s（名额: %s | 当前游客: <b>%d</b>）</td></tr>", guestStatus, limitStr, guestCount))
	sb.WriteString(fmt.Sprintf("<tr><td>超级管理员</td><td><code>%d</code>（您自身）</td></tr>", adminID))
	sb.WriteString("</table>")
	sb.WriteString("<details><summary>🛠️ 管理指令速查</summary><ul>")
	sb.WriteString("<li><code>/user add 123456789 张三</code> - 授权新用户为正式白名单</li>")
	sb.WriteString("<li><code>/user upgrade 123456789</code> - 将游客一键转为正式白名单</li>")
	sb.WriteString("<li><code>/user del 123456789</code> - 移除白名单或游客</li>")
	sb.WriteString("<li><code>/user guests</code> - 查看当前全部游客列表</li>")
	sb.WriteString("<li><code>/guest limit 20</code> - 设置游客限制数（0 为不限）</li>")
	sb.WriteString("<li><code>/status</code> - 查看系统监控与服务运行状态</li>")
	sb.WriteString("<li><code>/broadcast 系统维护通知</code> - 向全员群发系统维护广播</li>")
	sb.WriteString("</ul></details>")
	sb.WriteString("<p><i>💡 您可以直接点击下方快捷按钮进行操作。</i></p>")
	return sb.String()
}

// renderGuestAdminPanelRich 渲染游客模式管理中心富文本。
func renderGuestAdminPanelRich(guestMode bool, maxGuests, guestCount int) string {
	guestStatus := "🔴 已关闭（暂停新用户登记）"
	if guestMode {
		guestStatus = "🟢 已开启（对外开放体验）"
	}
	limitStr := "不限名额"
	remainingStr := "充足"
	if maxGuests > 0 {
		limitStr = fmt.Sprintf("%d 人", maxGuests)
		rem := maxGuests - guestCount
		if rem <= 0 {
			remainingStr = "已爆满（0 人）"
		} else {
			remainingStr = fmt.Sprintf("剩余 %d 个", rem)
		}
	}

	var sb strings.Builder
	sb.WriteString("<h3>🌐 Narwhal Monitor 游客模式管理中心</h3>")
	sb.WriteString("<table>")
	sb.WriteString("<tr><th>项目</th><th>状态</th></tr>")
	sb.WriteString(fmt.Sprintf("<tr><td>通道开关</td><td>%s</td></tr>", guestStatus))
	sb.WriteString(fmt.Sprintf("<tr><td>名额上限</td><td><b>%s</b></td></tr>", limitStr))
	sb.WriteString(fmt.Sprintf("<tr><td>活跃游客</td><td><b>%d</b> 人（%s）</td></tr>", guestCount, remainingStr))
	sb.WriteString("</table>")
	sb.WriteString("<details><summary>🛠️ 管理指令速查</summary><ul>")
	sb.WriteString("<li><code>/guest on</code> - 开启游客体验注册通道</li>")
	sb.WriteString("<li><code>/guest off</code> - 关闭游客体验注册通道</li>")
	sb.WriteString("<li><code>/guest limit 20</code> - 设置限制名额（0 为不限）</li>")
	sb.WriteString("<li><code>/user upgrade 123456789</code> - 一键转为正式白名单</li>")
	sb.WriteString("<li><code>/user del 123456789</code> - 移除游客并停用推送</li>")
	sb.WriteString("</ul></details>")
	sb.WriteString("<p><i>💡 您可以直接点击下方快捷按钮进行操作。</i></p>")
	return sb.String()
}

// renderUserListRich 渲染正式白名单列表富文本。
func renderUserListRich(auths []filter.ChatConfig, adminID int64) string {
	var sb strings.Builder
	sb.WriteString("<h3>📋 当前授权白名单列表</h3>")
	sb.WriteString(fmt.Sprintf("<p>共 <b>%d</b> 个会话</p>", len(auths)))

	now := time.Now()
	for i, cfg := range auths {
		roleIcon := "👤"
		if cfg.ChatID == adminID {
			roleIcon = "👑"
		} else if cfg.ChatID < 0 {
			roleIcon = "👥"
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
		priceStr := "不限价"
		if cfg.QuickMaxPrice > 0 {
			priceStr = fmt.Sprintf("≤%g$", cfg.QuickMaxPrice)
		}

		sb.WriteString("<details><summary>")
		sb.WriteString(fmt.Sprintf("<b>#%d</b> %s <code>%d</code>", i+1, roleIcon, cfg.ChatID))
		if cfg.Remark != "" {
			sb.WriteString(" · " + html.EscapeString(cfg.Remark))
		}
		sb.WriteString("</summary><ul>")
		sb.WriteString(fmt.Sprintf("<li>状态: %s</li>", statusStr))
		sb.WriteString(fmt.Sprintf("<li>规则: %d 条</li>", len(cfg.Rules)))
		sb.WriteString(fmt.Sprintf("<li>地区偏好: <code>%s</code></li>", regStr))
		sb.WriteString(fmt.Sprintf("<li>价格上限: <code>%s</code></li>", priceStr))
		sb.WriteString("</ul></details>")
	}
	return sb.String()
}

// renderGuestListRich 渲染游客列表富文本。
func renderGuestListRich(guests []*filter.ChatConfig) string {
	var sb strings.Builder
	sb.WriteString("<h3>👥 当前游客白名单列表</h3>")
	sb.WriteString(fmt.Sprintf("<p>共 <b>%d</b> 个游客</p>", len(guests)))

	for i, cfg := range guests {
		statusStr := "🔔 接收中"
		if !cfg.Subscribed {
			statusStr = "🔕 已暂停"
		}
		sb.WriteString("<details><summary>")
		sb.WriteString(fmt.Sprintf("<b>#%d</b> 👤 <code>%d</code>", i+1, cfg.ChatID))
		if cfg.Remark != "" {
			sb.WriteString(" · @" + html.EscapeString(cfg.Remark))
		}
		sb.WriteString("</summary><ul>")
		sb.WriteString("<li>身份: 游客（全量未过滤）</li>")
		sb.WriteString(fmt.Sprintf("<li>状态: %s</li>", statusStr))
		sb.WriteString(fmt.Sprintf("<li>转正命令: <code>/user upgrade %d</code></li>", cfg.ChatID))
		sb.WriteString("</ul></details>")
	}
	return sb.String()
}

// renderAdminWelcomeRich 渲染超级管理员 /start 欢迎页富文本。
func renderAdminWelcomeRich(chatID int64) string {
	return fmt.Sprintf(`<h3>👑 Narwhal Cloud 超级管理员控制台</h3>
<table><tr><th>项目</th><th>信息</th></tr><tr><td>超级管理员 ID</td><td><code>%d</code>（您自身）</td></tr></table>
<details><summary>🛠️ 管理员特权指令速查</summary><ul>
<li><code>/admin</code> - 打开管理员专属主控制面板</li>
<li><code>/check</code> - 立即扫描平台实时在售库存与命中套餐</li>
<li><code>/status</code> - 查看系统监控、物理内存与账户运行状态</li>
<li><code>/user</code> - 白名单授权、转正与删除管理</li>
<li><code>/guest</code> - 游客模式开关与名额配额控制</li>
<li><code>/broadcast 系统维护通知</code> - 向全体活跃订阅会话群发广播</li>
</ul></details>
<p><i>💡 发送 /admin 可调出控制台面板快速点按操作。</i></p>`, chatID)
}

// renderAdminHelpRich 渲染超级管理员 /help 帮助页富文本。
func renderAdminHelpRich() string {
	return `<h3>📖 Narwhal Monitor 命令与过滤指南</h3>
<h4>1. 基础与监控</h4>
<ul>
<li><code>/menu</code> - 调出交互式按钮控制台</li>
<li><code>/id</code> - 查看当前会话 Chat ID</li>
<li><code>/sub</code> - 一键快速切换通知推送（开启/暂停）</li>
</ul>
<h4>2. 规则快速过滤命令（点击复制）</h4>
<ul>
<li><code>/bw 50</code> - 设置带宽门槛（亦支持 <code>/bw 20 1000</code>、<code>/bw 0</code> 清除）</li>
<li><code>/mute 1h</code> - 临时免打扰 1 小时（<code>/mute 0</code> 解除）</li>
<li><code>/filter list</code> - 查看当前已生效的规则列表</li>
<li><code>/filter regex 优化|cn2|9929|cmi</code> - 快速添加正向正则（满足才推）</li>
<li><code>/filter exclude 实验|无v4|纯v6</code> - 快速添加反向正则（满足则丢弃）</li>
<li><code>/filter add price&lt;=0.5 ram&gt;=256m</code> - 添加复合过滤规则</li>
<li><code>/filter del r1001</code> - 删除指定规则</li>
<li><code>/filter clear</code> - 清空所有自定义规则</li>
</ul>
<h4>3. 实用语法示例</h4>
<ul>
<li><code>/filter regex 64m|128m</code>（监控 64M 或 128M 规格）</li>
<li><code>/filter regex 双栈|v4|端口</code>（监控带 IPv4 端口映射的 NAT 节点）</li>
<li><code>/filter add ram&lt;=128m price&lt;=0.3</code>（内存 ≤128M 且月付 ≤$0.3）</li>
<li><code>/filter add price&lt;=1 region=HK,JP</code>（限定香港或日本且月付 ≤1$）</li>
</ul>
<details><summary>4. 👑 超级管理员特权指令</summary><ul>
<li><code>/check</code> - 立即扫描平台当前在售库存与命中套餐</li>
<li><code>/status</code> - 查看系统监控运行状态与物理内存</li>
<li><code>/admin</code> - 打开超级管理员控制面板</li>
<li><code>/user add 123456789 张三</code> - 授权新用户并激活订阅</li>
<li><code>/user del 123456789</code> - 移除白名单或游客并停用推送</li>
<li><code>/user list</code> - 查看完整白名单列表</li>
<li><code>/guest limit 20</code> - 设置游客限制数（0 为不限）</li>
<li><code>/broadcast 系统维护通知</code> - 向全员群发维护广播</li>
</ul></details>`
}
