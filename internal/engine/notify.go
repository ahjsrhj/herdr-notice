package engine

import (
	"fmt"
	"strings"
	"time"

	"github.com/herdr/herdr-notice/internal/hc"
	"github.com/herdr/herdr-notice/internal/notifier/bark"
)

type notificationKind string

const (
	kindMainDone     notificationKind = "main-done"
	kindMainIdle     notificationKind = "main-idle"
	kindBlocked      notificationKind = "blocked"
	kindError        notificationKind = "error"
	kindAbnormalExit notificationKind = "abnormal-exit"
	kindLost         notificationKind = "lost"
	kindStuck        notificationKind = "stuck"
	kindShellDone    notificationKind = "shell-done"
)

const genericFallbackBody = "终端状态已更新，详情请在 herdr 中查看。"

type notificationCandidate struct {
	notification bark.Notification
	terminalKey  string
	needSummary  bool
	urgent       bool
}

func (e *Engine) buildCandidate(
	t *trackedTerminal,
	kind notificationKind,
	status *hc.Status,
	fallback string,
	messageID string,
) notificationCandidate {
	device := e.displayDevice(t.machine)
	prefix := sanitizeShort(titlePrefix(t.role, kind, status), 64)
	title := fitTitle(prefix, device, 100)
	subtitle := buildSubtitle(t, status)

	body := sanitizeSummary(fallback, e.summaryMaxLines, e.summaryMaxChars)
	if body == "" {
		body = genericFallbackBody
	}
	needSummary := false
	if summary := statusSummary(status, e.summaryMaxLines, e.summaryMaxChars); summary != "" {
		body = summary
	} else if e.fetchScreenSummary && e.screenReader != nil {
		needSummary = true
	}

	level := e.urgentLevel
	if kind == kindMainDone || kind == kindMainIdle || kind == kindShellDone {
		level = e.activeLevel
	}
	urgent := level == bark.LevelTimeSensitive || level == bark.LevelCritical

	n := bark.Notification{
		MessageID: messageID,
		Title:     title,
		Subtitle:  subtitle,
		Body:      body,
		Group:     e.groupName(device),
		Level:     level,
		Sound:     e.sound,
		Icon:      e.icon,
	}
	return notificationCandidate{
		notification: n,
		terminalKey:  t.key,
		needSummary:  needSummary,
		urgent:       urgent,
	}
}

func (e *Engine) displayDevice(machine string) string {
	device := sanitizeShort(machine, 80)
	if device == "" {
		return UnknownHost
	}
	return device
}

func (e *Engine) groupName(device string) string {
	prefix := sanitizeShort(e.groupPrefix, 64)
	prefix = strings.TrimRight(prefix, "/")
	if prefix == "" {
		prefix = "herdr-notice"
	}
	return prefix + "/" + device
}

func titlePrefix(role Role, kind notificationKind, status *hc.Status) string {
	roleName := roleLabel(role)
	switch kind {
	case kindMainDone:
		return "✅ " + roleName + " 完成"
	case kindMainIdle:
		return "✅ " + roleName + " 空闲"
	case kindBlocked:
		switch blockedKind(status) {
		case "permission":
			return "⛔ " + roleName + " 需要授权"
		case "question":
			return "❓ " + roleName + " 需要回答"
		case "auth":
			return "🔐 " + roleName + " 需要认证"
		default:
			return "⛔ " + roleName + " 已阻塞"
		}
	case kindError:
		return "❌ " + roleName + " 出错"
	case kindAbnormalExit:
		return "❌ " + roleName + " 异常退出"
	case kindLost:
		return "⚠️ " + roleName + " 失联"
	case kindStuck:
		return "⏳ 子 Agent 可能卡住"
	case kindShellDone:
		return "✅ 终端完成"
	default:
		return "🔔 " + roleName + " 状态更新"
	}
}

func roleLabel(role Role) string {
	switch role {
	case RoleMain:
		return "主 Agent"
	case RoleSubagent:
		return "子 Agent"
	default:
		return "终端"
	}
}

func fitTitle(prefix, device string, maxRunes int) string {
	device = sanitizeShort(device, 80)
	if device == "" {
		device = UnknownHost
	}
	suffix := " · " + device
	prefix = sanitizeShort(prefix, 80)
	if prefix == "" {
		return device
	}
	if maxRunes <= 0 {
		return prefix + suffix
	}
	maxPrefix := maxRunes - len([]rune(suffix))
	if maxPrefix < 1 {
		return device
	}
	prefixRunes := []rune(prefix)
	if len(prefixRunes) > maxPrefix {
		if maxPrefix == 1 {
			prefix = "…"
		} else {
			prefix = string(prefixRunes[:maxPrefix-1]) + "…"
		}
	}
	return prefix + suffix
}

func buildSubtitle(t *trackedTerminal, status *hc.Status) string {
	parts := make([]string, 0, 3)
	add := func(value string, maxRunes int) {
		value = sanitizeShort(value, maxRunes)
		if value == "" {
			return
		}
		for _, existing := range parts {
			if existing == value {
				return
			}
		}
		parts = append(parts, value)
	}

	add(terminalProjectName(t), 32)
	add(t.key, 48)
	if status != nil {
		switch {
		case blockedKind(status) != "":
			add(blockedKind(status), 60)
		case strings.TrimSpace(status.Title) != "":
			add(status.Title, 60)
		default:
			add(t.title, 60)
		}
	} else {
		add(t.title, 60)
	}
	if len(parts) == 0 {
		return ""
	}
	return truncateRunes(strings.Join(parts, " · "), 120)
}

func terminalProjectName(t *trackedTerminal) string {
	if name := projectName(t.foregroundCwd); name != "" {
		return name
	}
	if name := projectName(t.cwd); name != "" {
		return name
	}
	return projectNameFromWhere(t.labels["where"])
}

func projectNameFromWhere(where string) string {
	where = strings.TrimSpace(hc.StripANSI(where))
	if where == "" {
		return ""
	}
	slash := strings.LastIndex(where, "/")
	if slash <= 0 || slash >= len(where)-1 || where[slash-1] != ' ' || where[slash+1] != ' ' {
		return where
	}
	suffix := strings.TrimSpace(where[slash+1:])
	if suffix == "" || !isDigits(suffix) {
		return where
	}
	prefix := strings.TrimSpace(where[:slash])
	if prefix == "" {
		return where
	}
	if strings.ContainsAny(prefix, `/\`) {
		if name := projectName(prefix); name != "" {
			return name
		}
	}
	return prefix
}

func isDigits(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func projectName(cwd string) string {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return ""
	}
	cwd = strings.TrimRight(cwd, `/\`)
	if cwd == "" {
		return ""
	}
	slash := strings.LastIndexAny(cwd, `/\`)
	name := cwd[slash+1:]
	switch name {
	case "", ".", "..":
		return ""
	default:
		return name
	}
}

func blockedKind(status *hc.Status) string {
	if status == nil || status.Kind == nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(*status.Kind))
}

func statusSummary(status *hc.Status, maxLines, maxChars int) string {
	if status == nil {
		return ""
	}
	if msg := sanitizeSummary(status.Msg, maxLines, maxChars); msg != "" {
		return msg
	}
	return sanitizeSummary(status.Title, maxLines, maxChars)
}

func sanitizeSummary(text string, maxLines, maxChars int) string {
	if maxLines <= 0 {
		maxLines = 3
	}
	if maxLines > 3 {
		maxLines = 3
	}
	if maxChars <= 0 {
		maxChars = 280
	}
	return hc.SummarizeScreen(hc.StripANSI(text), maxLines, maxChars)
}

func sanitizeShort(text string, maxRunes int) string {
	text = hc.StripANSI(text)
	text = strings.Join(strings.Fields(text), " ")
	if text == "" {
		return ""
	}
	return truncateRunes(text, maxRunes)
}

func truncateRunes(text string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= maxRunes {
		return text
	}
	if maxRunes == 1 {
		return "…"
	}
	return string(runes[:maxRunes-1]) + "…"
}

func exitFallback(reason string, exitCode *int) string {
	reason = sanitizeShort(reason, 48)
	switch {
	case reason != "" && exitCode != nil:
		return fmt.Sprintf("异常退出（reason=%s，exit_code=%d）。", reason, *exitCode)
	case reason != "":
		return fmt.Sprintf("异常退出（reason=%s）。", reason)
	case exitCode != nil:
		return fmt.Sprintf("异常退出（exit_code=%d）。", *exitCode)
	default:
		return "异常退出，详情请在 herdr 中查看。"
	}
}

func stuckFallback(timeout time.Duration) string {
	if timeout <= 0 {
		return "长时间没有新活动，可能已经卡住。"
	}
	if timeout%time.Minute == 0 {
		return fmt.Sprintf("已超过 %d 分钟没有新活动，可能已经卡住。", int(timeout/time.Minute))
	}
	return fmt.Sprintf("已超过 %s 没有新活动，可能已经卡住。", timeout)
}
