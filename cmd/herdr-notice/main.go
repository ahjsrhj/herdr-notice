package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/herdr/herdr-notice/internal/config"
	"github.com/herdr/herdr-notice/internal/engine"
	"github.com/herdr/herdr-notice/internal/hc"
	"github.com/herdr/herdr-notice/internal/notifier/bark"
	"github.com/herdr/herdr-notice/internal/service"
)

var (
	version   = "dev"
	commit    = "unknown"
	buildDate = "unknown"
)

type runtimeEngine interface {
	Run(context.Context) error
	Close() error
}

type notifier interface {
	Enqueue(bark.Notification) error
	Notify(context.Context, bark.Notification) error
	Shutdown(context.Context) error
}

// App holds the CLI dependencies. Tests can replace stdin/stdout, notifier,
// engine, service, hostname, and snapshot factories without touching the host.
type App struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer

	Version   string
	Commit    string
	BuildDate string
	Logger    *slog.Logger
	Context   context.Context

	NewNotifier    func(config.Config, *slog.Logger) (notifier, error)
	NewEngine      func(engine.Options) (runtimeEngine, error)
	ServiceFactory func(service.Options) (service.Manager, error)
	SignalContext  func(context.Context) (context.Context, context.CancelFunc)
	Executable     func() (string, error)
	EvalSymlinks   func(string) (string, error)
	Hostname       func() (string, error)
	IsTerminal     func(io.Reader) bool
	SnapshotLoader func(context.Context, config.Config, *slog.Logger) (*hc.Snapshot, error)
	StatusTimeout  time.Duration
}

// NewApp returns an App wired to the real operating system and service manager.
func NewApp() *App {
	return &App{
		Stdin:       os.Stdin,
		Stdout:      os.Stdout,
		Stderr:      os.Stderr,
		Version:     version,
		Commit:      commit,
		BuildDate:   buildDate,
		NewNotifier: newBarkNotifier,
		NewEngine: func(opts engine.Options) (runtimeEngine, error) {
			return engine.New(opts)
		},
		ServiceFactory: service.NewManager,
		SignalContext: func(parent context.Context) (context.Context, context.CancelFunc) {
			return signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
		},
		Executable:     os.Executable,
		EvalSymlinks:   filepath.EvalSymlinks,
		Hostname:       os.Hostname,
		IsTerminal:     defaultIsTerminal,
		SnapshotLoader: loadHCSnapshot,
		StatusTimeout:  5 * time.Second,
	}
}

func (a *App) ensureDefaults() {
	if a.Stdin == nil {
		a.Stdin = os.Stdin
	}
	if a.Stdout == nil {
		a.Stdout = os.Stdout
	}
	if a.Stderr == nil {
		a.Stderr = os.Stderr
	}
	if a.Version == "" {
		a.Version = version
	}
	if a.Commit == "" {
		a.Commit = commit
	}
	if a.BuildDate == "" {
		a.BuildDate = buildDate
	}
	if a.Context == nil {
		a.Context = context.Background()
	}
	if a.NewNotifier == nil {
		a.NewNotifier = newBarkNotifier
	}
	if a.NewEngine == nil {
		a.NewEngine = func(opts engine.Options) (runtimeEngine, error) {
			return engine.New(opts)
		}
	}
	if a.ServiceFactory == nil {
		a.ServiceFactory = service.NewManager
	}
	if a.SignalContext == nil {
		a.SignalContext = func(parent context.Context) (context.Context, context.CancelFunc) {
			return signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
		}
	}
	if a.Executable == nil {
		a.Executable = os.Executable
	}
	if a.EvalSymlinks == nil {
		a.EvalSymlinks = filepath.EvalSymlinks
	}
	if a.Hostname == nil {
		a.Hostname = os.Hostname
	}
	if a.IsTerminal == nil {
		a.IsTerminal = defaultIsTerminal
	}
	if a.SnapshotLoader == nil {
		a.SnapshotLoader = loadHCSnapshot
	}
	if a.StatusTimeout <= 0 {
		a.StatusTimeout = 5 * time.Second
	}
}

// Run executes one CLI invocation. It never calls os.Exit, which keeps the
// complete command surface testable.
func (a *App) Run(args []string) error {
	a.ensureDefaults()
	if len(args) == 0 {
		return a.cmdHelp(nil)
	}

	switch args[0] {
	case "run":
		return a.cmdRun(args[1:])
	case "init":
		return a.cmdInit(args[1:])
	case "test":
		return a.cmdTest(args[1:])
	case "status":
		return a.cmdStatus(args[1:])
	case "service":
		return a.cmdService(args[1:])
	case "version", "--version", "-version":
		return a.cmdVersion(args[1:])
	case "help", "--help", "-h":
		return a.cmdHelp(args[1:])
	default:
		return fmt.Errorf("未知命令 %q；运行 `herdr-notice help` 查看用法", args[0])
	}
}

func main() {
	app := NewApp()
	if err := app.Run(os.Args[1:]); err != nil {
		fmt.Fprintf(app.Stderr, "错误: %v\n", err)
		os.Exit(1)
	}
}

func (a *App) logger(verbose bool) *slog.Logger {
	if a.Logger != nil {
		return a.Logger
	}
	level := slog.LevelInfo
	if verbose {
		level = slog.LevelDebug
	}
	return slog.New(slog.NewTextHandler(a.Stderr, &slog.HandlerOptions{Level: level}))
}

func newCommandFlagSet(name string, stderr io.Writer, usage string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, usage)
	}
	return fs
}

func parseFlags(fs *flag.FlagSet, args []string) (bool, error) {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return true, nil
		}
		return false, err
	}
	if fs.NArg() != 0 {
		return false, fmt.Errorf("%s 不接受额外参数: %v", fs.Name(), fs.Args())
	}
	return false, nil
}

func (a *App) cmdVersion(args []string) error {
	if len(args) > 0 {
		if args[0] == "-h" || args[0] == "--help" {
			fmt.Fprint(a.Stdout, "用法: herdr-notice version\n")
			return nil
		}
		return fmt.Errorf("version 不接受参数")
	}
	fmt.Fprintf(a.Stdout, "version: %s\n", a.Version)
	fmt.Fprintf(a.Stdout, "commit: %s\n", a.Commit)
	fmt.Fprintf(a.Stdout, "buildDate: %s\n", a.BuildDate)
	fmt.Fprintf(a.Stdout, "platform: %s/%s\n", runtime.GOOS, runtime.GOARCH)
	return nil
}

const topLevelUsage = `herdr-notice 将 herdr/hc 终端状态推送到 Bark，并镜像到 Apple Watch。

用法:
  herdr-notice run [--config PATH] [--verbose]
  herdr-notice init [--config PATH] [--non-interactive] [选项]
  herdr-notice test [--config PATH] [--kind done|stuck|all]
  herdr-notice status [--config PATH] [--json]
  herdr-notice service <install|uninstall|start|stop|restart|status> [--config PATH]
  herdr-notice version
  herdr-notice help [command]

常用命令:
  init     交互式创建配置，可测试推送并安装开机自启
  run      前台运行事件监听与通知守护进程
  test     同步发送测试通知
  status   查看配置、守护进程与 hc 终端快照
  service  管理 Linux/macOS/Windows 用户级自启动
`

const runUsage = `用法: herdr-notice run [--config PATH] [--verbose]

前台运行守护进程。收到 SIGINT/SIGTERM 后停止接入，并尽力排空通知队列。
`

const initUsage = `用法: herdr-notice init [--config PATH] [--non-interactive]
       [--bark-key KEY_OR_URL] [--bark-server URL] [--machine-name NAME]
       [--scope local|all] [--stuck-timeout MINUTES]
       [--send-test=true|false] [--install-service=true|false]

默认进入交互式向导；--non-interactive 用于自动化脚本，此时必须提供 --bark-key。
`

const testUsage = `用法: herdr-notice test [--config PATH] [--kind done|stuck|all]

同步发送测试通知。默认 kind=all：一条主 Agent 完成通知和一条子 Agent 卡住通知。
`

const statusUsage = `用法: herdr-notice status [--config PATH] [--json]

显示配置、脱敏 Bark endpoint、守护进程状态；hc 可达时展示经引擎识别后的终端快照。
`

const serviceUsage = `用法: herdr-notice service <install|uninstall|start|stop|restart|status> [--config PATH]

管理当前用户的开机自启守护进程。卸载不会删除二进制或配置。
`

func (a *App) cmdHelp(args []string) error {
	if len(args) == 0 {
		fmt.Fprint(a.Stdout, topLevelUsage)
		return nil
	}
	switch args[0] {
	case "run":
		fmt.Fprint(a.Stdout, runUsage)
	case "init":
		fmt.Fprint(a.Stdout, initUsage)
	case "test":
		fmt.Fprint(a.Stdout, testUsage)
	case "status":
		fmt.Fprint(a.Stdout, statusUsage)
	case "service":
		fmt.Fprint(a.Stdout, serviceUsage)
	case "version":
		fmt.Fprint(a.Stdout, "用法: herdr-notice version\n")
	default:
		return fmt.Errorf("未知帮助主题 %q", args[0])
	}
	return nil
}
