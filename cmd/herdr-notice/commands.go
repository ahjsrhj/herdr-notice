package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/herdr/herdr-notice/internal/config"
	"github.com/herdr/herdr-notice/internal/engine"
	"github.com/herdr/herdr-notice/internal/service"
)

const shutdownDrainTimeout = 5 * time.Second

type missingConfigError struct {
	path string
}

func (e *missingConfigError) Error() string {
	return fmt.Sprintf("未找到配置文件 %s；请先运行 `herdr-notice init`", e.path)
}

func (e *missingConfigError) Unwrap() error {
	return os.ErrNotExist
}

func loadRuntimeConfig(explicit string) (config.Config, string, error) {
	path, err := config.ResolveConfigPath(explicit)
	if err != nil {
		target, targetErr := config.InitConfigPath(explicit)
		if targetErr == nil {
			if _, statErr := os.Stat(target); errors.Is(statErr, os.ErrNotExist) {
				return config.Config{}, target, &missingConfigError{path: target}
			}
		}
		return config.Config{}, "", fmt.Errorf("解析配置路径失败: %w", err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return config.Config{}, path, &missingConfigError{path: path}
		}
		return config.Config{}, path, fmt.Errorf("加载配置失败: %w", err)
	}
	return cfg, path, nil
}

func (a *App) realExecutable() (string, error) {
	exe, err := a.Executable()
	if err != nil {
		return "", fmt.Errorf("解析当前可执行文件路径失败: %w", err)
	}
	abs, err := filepath.Abs(exe)
	if err != nil {
		return "", fmt.Errorf("解析当前可执行文件绝对路径失败: %w", err)
	}
	abs = filepath.Clean(abs)
	if a.EvalSymlinks != nil {
		if real, err := a.EvalSymlinks(abs); err == nil {
			if realAbs, absErr := filepath.Abs(real); absErr == nil {
				return filepath.Clean(realAbs), nil
			}
		}
	}
	return abs, nil
}

func (a *App) cmdRun(args []string) error {
	var (
		configPath string
		verbose    bool
	)
	fs := newCommandFlagSet("run", a.Stderr, runUsage)
	fs.StringVar(&configPath, "config", "", "配置文件路径")
	fs.BoolVar(&verbose, "verbose", false, "输出调试日志")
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
	logger := a.logger(verbose)
	client, err := a.NewNotifier(cfg, logger)
	if err != nil {
		return fmt.Errorf("初始化 Bark 客户端失败: %w", err)
	}
	engineNotifier, err := newEngineNotifier(cfg, client, a.Hostname, logger)
	if err != nil {
		_ = shutdownNotifier(client, 2*time.Second)
		return fmt.Errorf("初始化通知冷却器失败: %w", err)
	}

	eng, err := a.NewEngine(engine.Options{
		Config:             cfg,
		Notifier:           engineNotifier,
		ScreenReader:       engine.NewHCScreenReader(cfg),
		FetchScreenSummary: true,
		NotifyOnIdle:       true,
		Hostname:           a.Hostname,
		Logger:             logger,
	})
	if err != nil {
		_ = shutdownNotifier(client, 2*time.Second)
		return fmt.Errorf("初始化引擎失败: %w", err)
	}

	parent := a.Context
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := a.SignalContext(parent)
	defer cancel()

	logger.Info("herdr-notice started", "config", resolvedPath, "scope", cfg.Scope)
	errCh := make(chan error, 1)
	go func() {
		errCh <- eng.Run(ctx)
	}()

	runErr := <-errCh
	closeErr := eng.Close()
	shutdownErr := shutdownNotifier(client, shutdownDrainTimeout)

	var errs []error
	if runErr != nil && !errors.Is(runErr, context.Canceled) {
		errs = append(errs, fmt.Errorf("运行失败: %w", runErr))
	}
	if closeErr != nil {
		errs = append(errs, fmt.Errorf("关闭引擎失败: %w", closeErr))
	}
	if shutdownErr != nil {
		errs = append(errs, fmt.Errorf("排空通知队列失败: %w", shutdownErr))
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	logger.Info("herdr-notice stopped", "config", resolvedPath)
	return nil
}

func (a *App) cmdTest(args []string) error {
	var (
		configPath string
		kind       string
	)
	fs := newCommandFlagSet("test", a.Stderr, testUsage)
	fs.StringVar(&configPath, "config", "", "配置文件路径")
	fs.StringVar(&kind, "kind", "all", "测试类型: done、stuck 或 all")
	help, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if help {
		return nil
	}
	switch kind {
	case "done", "stuck", "all":
	default:
		return fmt.Errorf("--kind 必须是 done、stuck 或 all")
	}

	cfg, _, err := loadRuntimeConfig(configPath)
	if err != nil {
		return err
	}
	client, err := a.NewNotifier(cfg, a.logger(false))
	if err != nil {
		return fmt.Errorf("初始化 Bark 客户端失败: %w", err)
	}

	kinds := []string{kind}
	if kind == "all" {
		kinds = []string{"done", "stuck"}
	}
	ctx := a.Context
	if ctx == nil {
		ctx = context.Background()
	}
	endpoints := enabledEndpointSummary(cfg)
	var errs []error
	for _, item := range kinds {
		label := testKindLabel(item)
		n := testNotification(item, cfg, a.Hostname)
		if err := client.Notify(ctx, n); err != nil {
			fmt.Fprintf(a.Stderr, "发送失败 [%s]: %v\n", label, err)
			errs = append(errs, fmt.Errorf("发送 %s 测试通知失败: %w", label, err))
			continue
		}
		fmt.Fprintf(a.Stdout, "已发送测试通知 [%s] -> %s\n", label, endpoints)
	}
	if err := shutdownNotifier(client, shutdownDrainTimeout); err != nil {
		errs = append(errs, fmt.Errorf("关闭 Bark 客户端失败: %w", err))
	}
	return errors.Join(errs...)
}

func testKindLabel(kind string) string {
	switch kind {
	case "done":
		return "主任务完成"
	case "stuck":
		return "子任务卡住"
	default:
		return kind
	}
}

func enabledEndpointSummary(cfg config.Config) string {
	parts := make([]string, 0, len(cfg.Bark.Endpoints))
	for _, ep := range cfg.Bark.Endpoints {
		if ep.Enabled {
			parts = append(parts, maskedBarkEndpoint(ep))
		}
	}
	if len(parts) == 0 {
		return "(无已启用 endpoint)"
	}
	return strings.Join(parts, "；")
}

func (a *App) cmdService(args []string) error {
	if len(args) == 0 {
		fmt.Fprint(a.Stdout, serviceUsage)
		return nil
	}
	if args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(a.Stdout, serviceUsage)
		return nil
	}
	action := args[0]
	switch action {
	case "install", "uninstall", "start", "stop", "restart", "status":
	default:
		return fmt.Errorf("未知 service 子命令 %q", action)
	}

	var configPath string
	fs := newCommandFlagSet("service "+action, a.Stderr, serviceUsage)
	fs.StringVar(&configPath, "config", "", "配置文件路径")
	help, err := parseFlags(fs, args[1:])
	if err != nil {
		return err
	}
	if help {
		return nil
	}

	target, err := config.ResolveConfigPath(configPath)
	if err != nil {
		fallback, fallbackErr := config.InitConfigPath(configPath)
		if fallbackErr != nil {
			return fmt.Errorf("确定配置路径失败: %w", fallbackErr)
		}
		if action == "install" {
			if _, statErr := os.Stat(fallback); errors.Is(statErr, os.ErrNotExist) {
				return &missingConfigError{path: fallback}
			}
			return fmt.Errorf("解析配置路径失败: %w", err)
		}
		target = fallback
	}
	absConfig, err := filepath.Abs(target)
	if err != nil {
		return fmt.Errorf("解析配置绝对路径失败: %w", err)
	}
	absConfig = filepath.Clean(absConfig)

	if action == "install" {
		if _, err := config.Load(absConfig); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return &missingConfigError{path: absConfig}
			}
			return fmt.Errorf("配置校验失败: %w", err)
		}
	}

	exe, err := a.realExecutable()
	if err != nil {
		return err
	}
	mgr, err := a.ServiceFactory(service.Options{
		BinaryPath: exe,
		ConfigPath: absConfig,
		Output:     a.Stderr,
	})
	if err != nil {
		return fmt.Errorf("创建守护进程管理器失败: %w", err)
	}
	ctx := a.Context
	if ctx == nil {
		ctx = context.Background()
	}

	if action == "status" {
		status, err := mgr.Status(ctx)
		if err != nil {
			if status.State != "" || status.Platform != "" {
				writeServiceStatus(a.Stdout, "守护进程状态", status)
			}
			return fmt.Errorf("查询守护进程状态失败: %w", err)
		}
		writeServiceStatus(a.Stdout, "守护进程状态", status)
		return nil
	}

	switch action {
	case "install":
		err = mgr.Install(ctx)
	case "uninstall":
		err = mgr.Uninstall(ctx)
	case "start":
		err = mgr.Start(ctx)
	case "stop":
		err = mgr.Stop(ctx)
	case "restart":
		err = mgr.Restart(ctx)
	}
	if err != nil {
		return fmt.Errorf("service %s 失败: %w", action, err)
	}

	switch action {
	case "install":
		fmt.Fprintln(a.Stdout, "守护进程已安装并启动。")
	case "uninstall":
		fmt.Fprintln(a.Stdout, "守护进程已卸载；二进制和配置已保留。")
	case "start":
		fmt.Fprintln(a.Stdout, "守护进程已启动。")
	case "stop":
		fmt.Fprintln(a.Stdout, "守护进程已停止。")
	case "restart":
		fmt.Fprintln(a.Stdout, "守护进程已重启。")
	}

	status, statusErr := mgr.Status(ctx)
	if statusErr != nil {
		fmt.Fprintf(a.Stderr, "查询守护进程状态失败: %v\n", statusErr)
		return nil
	}
	writeServiceStatus(a.Stdout, "守护进程状态", status)
	return nil
}

func writeServiceStatus(w io.Writer, title string, status service.ServiceStatus) {
	if title != "" {
		fmt.Fprintf(w, "%s:\n", title)
	}
	fmt.Fprintf(w, "  状态: %s\n", fallbackText(status.State, "unknown"))
	fmt.Fprintf(w, "  平台: %s\n", fallbackText(status.Platform.String(), "unknown"))
	fmt.Fprintf(w, "  已安装: %s\n", yesNoText(status.Installed))
	fmt.Fprintf(w, "  已启用: %s\n", yesNoText(status.Enabled))
	fmt.Fprintf(w, "  运行中: %s\n", yesNoText(status.Running))
	if status.PID > 0 {
		fmt.Fprintf(w, "  PID: %d\n", status.PID)
	}
	if status.DefinitionPath != "" {
		fmt.Fprintf(w, "  定义文件: %s\n", status.DefinitionPath)
	}
	for _, hint := range status.Hints {
		fmt.Fprintf(w, "  提示: %s\n", hint)
	}
}

func fallbackText(value, fallback string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return fallback
	}
	return value
}

func yesNoText(value bool) string {
	if value {
		return "是"
	}
	return "否"
}
