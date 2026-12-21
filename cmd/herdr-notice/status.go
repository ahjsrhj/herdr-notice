package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/herdr/herdr-notice/internal/engine"
	"github.com/herdr/herdr-notice/internal/service"
)

type statusEndpoint struct {
	Name    string `json:"name"`
	Server  string `json:"server"`
	KeyMask string `json:"key_masked"`
	Enabled bool   `json:"enabled"`
}

type statusHC struct {
	Available bool                      `json:"available"`
	Error     string                    `json:"error,omitempty"`
	Terminals []engine.TerminalSnapshot `json:"terminals"`
}

type statusReport struct {
	ConfigPath    string                `json:"config_path"`
	DeviceName    string                `json:"device_name"`
	Scope         string                `json:"scope"`
	BarkEndpoints []statusEndpoint      `json:"bark_endpoints"`
	Service       service.ServiceStatus `json:"service"`
	ServiceError  string                `json:"service_error,omitempty"`
	HC            statusHC              `json:"hc"`
}

func (a *App) cmdStatus(args []string) error {
	var (
		configPath string
		asJSON     bool
	)
	fs := newCommandFlagSet("status", a.Stderr, statusUsage)
	fs.StringVar(&configPath, "config", "", "配置文件路径")
	fs.BoolVar(&asJSON, "json", false, "以 JSON 输出")
	help, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if help {
		return nil
	}

	cfg, resolvedPath, err := loadRuntimeConfig(configPath)
	if err != nil {
		return err
	}
	ctx := a.Context
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := a.StatusTimeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}

	report := statusReport{
		ConfigPath:    resolvedPath,
		DeviceName:    effectiveDeviceName(cfg, a.Hostname),
		Scope:         cfg.Scope,
		BarkEndpoints: make([]statusEndpoint, 0, len(cfg.Bark.Endpoints)),
		HC: statusHC{
			Terminals: make([]engine.TerminalSnapshot, 0),
		},
	}
	for _, ep := range cfg.Bark.Endpoints {
		report.BarkEndpoints = append(report.BarkEndpoints, statusEndpoint{
			Name:    ep.Name,
			Server:  ep.Server,
			KeyMask: maskSecret(ep.DeviceKey),
			Enabled: ep.Enabled,
		})
	}

	exe, exeErr := a.realExecutable()
	if exeErr != nil {
		report.ServiceError = sanitizeDisplay(exeErr.Error(), 300)
	} else {
		mgr, managerErr := a.ServiceFactory(service.Options{
			BinaryPath: exe,
			ConfigPath: resolvedPath,
			Output:     a.Stderr,
		})
		if managerErr != nil {
			report.ServiceError = sanitizeDisplay(managerErr.Error(), 300)
		} else {
			serviceCtx, cancel := context.WithTimeout(ctx, timeout)
			status, statusErr := mgr.Status(serviceCtx)
			cancel()
			report.Service = status
			if statusErr != nil {
				report.ServiceError = sanitizeDisplay(statusErr.Error(), 300)
			}
		}
	}

	logger := a.logger(false)
	snapshotCtx, cancel := context.WithTimeout(ctx, timeout)
	rawSnapshot, snapshotErr := a.SnapshotLoader(snapshotCtx, cfg, logger)
	cancel()
	if snapshotErr != nil {
		report.HC.Error = sanitizeDisplay(snapshotErr.Error(), 300)
	} else if rawSnapshot == nil {
		report.HC.Error = "hc 未返回快照"
	} else {
		eng, engineErr := engine.New(engine.Options{
			Config:   cfg,
			Stream:   &fixedSnapshotStream{snapshot: rawSnapshot},
			Hostname: a.Hostname,
			Logger:   logger,
		})
		if engineErr != nil {
			report.HC.Error = sanitizeDisplay(engineErr.Error(), 300)
		} else {
			runErr := eng.Run(ctx)
			closeErr := eng.Close()
			switch {
			case runErr != nil:
				report.HC.Error = sanitizeDisplay(runErr.Error(), 300)
			case closeErr != nil:
				report.HC.Error = sanitizeDisplay(closeErr.Error(), 300)
			default:
				report.HC.Available = true
				report.HC.Terminals = eng.Snapshot().Terminals
			}
		}
	}

	if asJSON {
		encoder := json.NewEncoder(a.Stdout)
		encoder.SetIndent("", "  ")
		encoder.SetEscapeHTML(false)
		return encoder.Encode(report)
	}

	fmt.Fprintf(a.Stdout, "配置路径: %s\n", report.ConfigPath)
	fmt.Fprintf(a.Stdout, "设备名: %s\n", report.DeviceName)
	fmt.Fprintf(a.Stdout, "多机范围: %s\n", report.Scope)
	fmt.Fprintln(a.Stdout, "Bark endpoints:")
	for _, ep := range report.BarkEndpoints {
		fmt.Fprintf(
			a.Stdout,
			"  - %s: %s [key: %s, %s]\n",
			sanitizeDisplay(ep.Name, 64),
			ep.Server,
			ep.KeyMask,
			enabledText(ep.Enabled),
		)
	}
	if report.ServiceError != "" {
		fmt.Fprintf(a.Stdout, "守护进程状态: 不可用（%s）\n", report.ServiceError)
	} else {
		writeServiceStatus(a.Stdout, "守护进程状态", report.Service)
	}
	if !report.HC.Available {
		fmt.Fprintf(a.Stdout, "hc: 不可达（%s）\n", report.HC.Error)
		return nil
	}
	fmt.Fprintf(a.Stdout, "hc 终端: %d\n", len(report.HC.Terminals))
	if len(report.HC.Terminals) == 0 {
		fmt.Fprintln(a.Stdout, "  （未识别到终端）")
		return nil
	}
	for _, terminal := range report.HC.Terminals {
		fmt.Fprintf(
			a.Stdout,
			"  - %s | role=%s | policy=%s | status=%s\n",
			sanitizeDisplay(terminal.Address, 80),
			terminal.Role,
			terminal.Policy,
			terminalStatusLabel(terminal),
		)
	}
	return nil
}

func enabledText(enabled bool) string {
	if enabled {
		return "已启用"
	}
	return "已停用"
}

func terminalStatusLabel(terminal engine.TerminalSnapshot) string {
	if terminal.CurrentStatus != nil && strings.TrimSpace(terminal.CurrentStatus.State) != "" {
		return sanitizeDisplay(terminal.CurrentStatus.State, 32)
	}
	if terminal.LastStatus != nil && strings.TrimSpace(terminal.LastStatus.State) != "" {
		return "last=" + sanitizeDisplay(terminal.LastStatus.State, 32)
	}
	return "-"
}
