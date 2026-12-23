package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode"

	"github.com/herdr/herdr-notice/internal/config"
	"github.com/herdr/herdr-notice/internal/engine"
	"github.com/herdr/herdr-notice/internal/hc"
	"github.com/herdr/herdr-notice/internal/notifier/bark"
	"github.com/herdr/herdr-notice/internal/notifier/cooldown"
)

func newBarkNotifier(cfg config.Config, logger *slog.Logger) (notifier, error) {
	endpoints := make([]bark.Endpoint, 0, len(cfg.Bark.Endpoints))
	for _, ep := range cfg.Bark.Endpoints {
		endpoints = append(endpoints, bark.Endpoint{
			Name:      ep.Name,
			Server:    ep.Server,
			DeviceKey: ep.DeviceKey,
			Enabled:   ep.Enabled,
		})
	}

	return bark.NewClient(endpoints, bark.Options{
		Timeout:        time.Duration(cfg.Delivery.TimeoutSeconds) * time.Second,
		QueueCapacity:  cfg.Delivery.QueueCapacity,
		MaxAttempts:    cfg.Delivery.MaxAttempts,
		InitialBackoff: time.Duration(cfg.Delivery.InitialBackoffSeconds) * time.Second,
		MaxBackoff:     time.Duration(cfg.Delivery.MaxBackoffSeconds) * time.Second,
		NoBackoff:      cfg.Delivery.InitialBackoffSeconds == 0,
		Logger:         logger,
	})
}

func newEngineNotifier(cfg config.Config, next notifier, hostname func() (string, error), logger *slog.Logger) (engine.Notifier, error) {
	cooldownSeconds := cfg.Notification.CooldownSeconds
	if cooldownSeconds < 0 {
		return nil, errors.New("notification.cooldown_seconds must not be negative")
	}
	if cooldownSeconds == 0 {
		return next, nil
	}
	return cooldown.New(next, cooldown.Options{
		Cooldown:        time.Duration(cooldownSeconds) * time.Second,
		SummaryMaxLines: cfg.Notification.SummaryMaxLines,
		SummaryMaxChars: cfg.Notification.SummaryMaxChars,
		DefaultMachine:  defaultMachineName(cfg, hostname),
		Logger:          logger,
	})
}

func shutdownNotifier(client notifier, timeout time.Duration) error {
	if client == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return client.Shutdown(ctx)
}

func defaultMachineName(cfg config.Config, hostname func() (string, error)) string {
	name := strings.TrimSpace(cfg.MachineName)
	if name == "" && hostname != nil {
		if host, err := hostname(); err == nil {
			name = strings.TrimSpace(host)
		}
	}
	return name
}

func effectiveDeviceName(cfg config.Config, hostname func() (string, error)) string {
	name := defaultMachineName(cfg, hostname)
	name = sanitizeDisplay(name, 80)
	if name == "" {
		return engine.UnknownHost
	}
	return name
}

func sanitizeDisplay(text string, maxRunes int) string {
	text = hc.StripANSI(text)
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, text)
	text = strings.Join(strings.Fields(text), " ")
	if text == "" || maxRunes <= 0 {
		return text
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

func notificationGroup(cfg config.Config, device string) string {
	prefix := strings.TrimRight(sanitizeDisplay(cfg.Notification.GroupPrefix, 64), "/")
	if prefix == "" {
		prefix = "herdr-notice"
	}
	return prefix + "/" + device
}

func activeNotificationLevel(cfg config.Config) bark.Level {
	if level := bark.Level(strings.TrimSpace(cfg.Notification.ActiveLevel)); level != "" {
		return level
	}
	return bark.LevelActive
}

func urgentNotificationLevel(cfg config.Config) bark.Level {
	if level := bark.Level(strings.TrimSpace(cfg.Notification.UrgentLevel)); level != "" {
		return level
	}
	return bark.LevelTimeSensitive
}

func initTestNotification(cfg config.Config, hostname func() (string, error)) bark.Notification {
	device := effectiveDeviceName(cfg, hostname)
	return bark.Notification{
		Title:    "🔔 herdr-notice 测试通知 · " + device,
		Subtitle: "初始化验证",
		Body:     "如果你在 iPhone 锁屏和 Apple Watch 上看到这条消息，说明 Bark 推送已配置成功。",
		Group:    notificationGroup(cfg, device),
		Level:    activeNotificationLevel(cfg),
		Sound:    cfg.Notification.Sound,
	}
}

func testNotification(kind string, cfg config.Config, hostname func() (string, error)) bark.Notification {
	device := effectiveDeviceName(cfg, hostname)
	switch kind {
	case "done":
		return bark.Notification{
			Title:    "✅ 主 Agent 完成 · " + device,
			Subtitle: "测试通知 · t-done",
			Body:     "主任务完成测试通知；用于验证手机与 Apple Watch 推送。",
			Group:    notificationGroup(cfg, device),
			Level:    activeNotificationLevel(cfg),
			Sound:    cfg.Notification.Sound,
		}
	case "stuck":
		return bark.Notification{
			Title:    "⏳ 子 Agent 可能卡住 · " + device,
			Subtitle: "测试通知 · t-stuck",
			Body:     "子 Agent 静默卡住测试通知；用于验证高优先级推送。",
			Group:    notificationGroup(cfg, device),
			Level:    urgentNotificationLevel(cfg),
			Sound:    cfg.Notification.Sound,
		}
	default:
		return initTestNotification(cfg, hostname)
	}
}

func maskSecret(secret string) string {
	runes := []rune(secret)
	switch {
	case len(runes) == 0:
		return "(未设置)"
	case len(runes) <= 4:
		return "***"
	case len(runes) <= 8:
		return string(runes[:1]) + "***" + string(runes[len(runes)-1:])
	default:
		return string(runes[:2]) + "***" + string(runes[len(runes)-2:])
	}
}

func maskedBarkEndpoint(ep config.BarkEndpoint) string {
	server := strings.TrimSpace(ep.Server)
	if server == "" {
		server = "(未设置服务器)"
	}
	state := "已启用"
	if !ep.Enabled {
		state = "已停用"
	}
	return fmt.Sprintf("%s [key: %s, %s]", server, maskSecret(ep.DeviceKey), state)
}
