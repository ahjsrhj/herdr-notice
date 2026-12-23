package cooldown

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/herdr/herdr-notice/internal/notifier/bark"
	"github.com/herdr/herdr-notice/internal/notifytext"
)

func (n *Notifier) buildBatch(state *machineState, machine string, now time.Time) bark.Notification {
	entries := state.pending.sortedEntries()
	highest := highestEntry(entries)
	total := state.pending.total

	title := batchTitle(machine, total, highest.level, titleMaxRunes)
	subtitle := batchSubtitle(entries)
	body := batchBody(entries, total, n.opts.SummaryMaxLines, n.opts.SummaryMaxChars)

	state.seq++
	rep := highest.notification
	out := bark.Notification{
		MessageID: fmt.Sprintf("cooldown:%s:%d:%d", strings.ToLower(machine), now.UnixNano(), state.seq),
		Audit: &bark.NotificationAudit{
			Terminal:      highest.rawTerminal,
			Machine:       machine,
			Timestamp:     now,
			Kind:          "cooldown-batch",
			State:         "batched",
			Title:         title,
			TriggerReason: "cooldown_window_elapsed",
		},
		Title:     title,
		Subtitle:  subtitle,
		Body:      body,
		Group:     rep.Group,
		Level:     rep.Level,
		Sound:     rep.Sound,
		Icon:      rep.Icon,
		URL:       rep.URL,
		Image:     rep.Image,
		Badge:     cloneInt(rep.Badge),
		TTL:       cloneInt(rep.TTL),
		Volume:    rep.Volume,
		Call:      rep.Call,
		AutoCopy:  rep.AutoCopy,
		Copy:      rep.Copy,
		IsArchive: rep.IsArchive,
	}
	if out.Group == "" {
		for _, entry := range entries {
			if entry.notification.Group != "" {
				out.Group = entry.notification.Group
				break
			}
		}
	}
	return out
}

func (b *pendingBuffer) sortedEntries() []pendingEntry {
	entries := append([]pendingEntry(nil), b.entries...)
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].levelRank != entries[j].levelRank {
			return entries[i].levelRank > entries[j].levelRank
		}
		if !entries[i].lastSeenAt.Equal(entries[j].lastSeenAt) {
			return entries[i].lastSeenAt.After(entries[j].lastSeenAt)
		}
		return entries[i].seq > entries[j].seq
	})
	return entries
}

func highestEntry(entries []pendingEntry) pendingEntry {
	best := entries[0]
	for _, entry := range entries[1:] {
		if entry.levelRank > best.levelRank {
			best = entry
			continue
		}
		if entry.levelRank == best.levelRank &&
			(entry.repAt.After(best.repAt) ||
				(entry.repAt.Equal(best.repAt) && entry.repSeq > best.repSeq)) {
			best = entry
		}
	}
	return best
}

func batchTitle(device string, total int, highest bark.Level, maxRunes int) string {
	icon := "🔔"
	switch highest {
	case bark.LevelCritical:
		icon = "🚨"
	case bark.LevelTimeSensitive:
		icon = "⚠️"
	case bark.LevelPassive:
		icon = "🔕"
	}
	prefix := fmt.Sprintf("%s 静默期汇总（%d 条）", icon, total)
	return notifytext.FitTitle(prefix, device, maxRunes)
}

func batchSubtitle(entries []pendingEntry) string {
	seen := make(map[string]struct{}, len(entries))
	terminals := make([]string, 0, len(entries))
	for _, entry := range entries {
		terminal := entry.terminal
		if terminal == "" {
			continue
		}
		if _, ok := seen[terminal]; ok {
			continue
		}
		seen[terminal] = struct{}{}
		terminals = append(terminals, terminal)
	}
	if len(terminals) == 0 {
		return ""
	}
	return notifytext.TruncateRunes("终端: "+strings.Join(terminals, "、"), subtitleMaxRunes)
}

func batchBody(entries []pendingEntry, total, maxLines, maxChars int) string {
	if maxLines < 1 {
		maxLines = 1
	}
	if maxLines > 3 {
		maxLines = 3
	}
	if maxChars <= 0 {
		maxChars = defaultSummaryMaxChars
	}
	if len(entries) == 0 {
		return notifytext.TruncateRunes(fmt.Sprintf("静默期共 %d 条通知", total), maxChars)
	}

	lines := make([]string, len(entries))
	represented := make([]int, len(entries)+1)
	for i, entry := range entries {
		lines[i] = entryLine(entry)
		represented[i+1] = represented[i] + entry.count
	}

	maxEntries := len(entries)
	if maxEntries > maxLines {
		maxEntries = maxLines
	}
	for k := maxEntries; k >= 1; k-- {
		remaining := total - represented[k]
		if body, ok := composeBatchLines(lines[:k], remaining, maxLines, maxChars); ok {
			return body
		}
	}
	return truncateBatchLine(lines[0], total-entries[0].count, maxLines, maxChars)
}

func entryLine(entry pendingEntry) string {
	var b strings.Builder
	if entry.label != "" {
		b.WriteString(entry.label)
		b.WriteString(" · ")
	}
	b.WriteString(entry.terminal)
	if entry.text != "" && entry.text != entry.label {
		b.WriteString("：")
		b.WriteString(entry.text)
	}
	if entry.count > 1 {
		fmt.Fprintf(&b, "（×%d）", entry.count)
	}
	return b.String()
}

func composeBatchLines(lines []string, remaining, maxLines, maxChars int) (string, bool) {
	footer := ""
	if remaining > 0 {
		footer = fmt.Sprintf("…另有 %d 条", remaining)
	}
	var body string
	switch {
	case footer == "":
		body = strings.Join(lines, "\n")
	case maxLines == 1:
		body = strings.Join(lines, "；") + "；" + footer
	default:
		if len(lines) >= maxLines {
			return "", false
		}
		body = strings.Join(lines, "\n") + "\n" + footer
	}
	if len([]rune(body)) > maxChars {
		return "", false
	}
	return body, true
}

func truncateBatchLine(line string, remaining, maxLines, maxChars int) string {
	footer := ""
	if remaining > 0 {
		footer = fmt.Sprintf("…另有 %d 条", remaining)
	}
	if footer == "" {
		return notifytext.TruncateRunes(line, maxChars)
	}
	if maxLines == 1 {
		const sep = "；"
		budget := maxChars - len([]rune(footer)) - len([]rune(sep))
		if budget < 1 {
			return notifytext.TruncateRunes(footer, maxChars)
		}
		return notifytext.TruncateRunes(line, budget) + sep + footer
	}
	budget := maxChars - len([]rune(footer)) - 1
	if budget < 1 {
		return notifytext.TruncateRunes(footer, maxChars)
	}
	return notifytext.TruncateRunes(line, budget) + "\n" + footer
}

func cloneInt(value *int) *int {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}
