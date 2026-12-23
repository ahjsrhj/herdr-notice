package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/herdr/herdr-notice/internal/config"
	"github.com/herdr/herdr-notice/internal/service"
)

type initOptions struct {
	configPath     string
	nonInteractive bool

	barkKey    string
	barkKeySet bool

	barkServer    string
	barkServerSet bool

	machineName    string
	machineNameSet bool

	scope    string
	scopeSet bool

	stuckTimeout    int
	stuckTimeoutSet bool

	sendTest    bool
	sendTestSet bool

	installService    bool
	installServiceSet bool
}

func (a *App) cmdInit(args []string) error {
	var opts initOptions
	fs := newCommandFlagSet("init", a.Stderr, initUsage)
	fs.StringVar(&opts.configPath, "config", "", "配置文件路径")
	fs.BoolVar(&opts.nonInteractive, "non-interactive", false, "不询问，直接按参数写入配置")
	fs.StringVar(&opts.barkKey, "bark-key", "", "Bark API Key 或完整 Bark URL")
	fs.StringVar(&opts.barkServer, "bark-server", "", "Bark 服务器基址")
	fs.StringVar(&opts.machineName, "machine-name", "", "本机设备名")
	fs.StringVar(&opts.scope, "scope", "", "多机范围: local 或 all")
	fs.IntVar(&opts.stuckTimeout, "stuck-timeout", 0, "子 Agent 静默卡住超时分钟数，0 表示关闭")
	fs.BoolVar(&opts.sendTest, "send-test", false, "写入配置后立即发送测试通知")
	fs.BoolVar(&opts.installService, "install-service", false, "写入配置后安装并启动守护进程")

	help, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if help {
		return nil
	}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "bark-key":
			opts.barkKeySet = true
		case "bark-server":
			opts.barkServerSet = true
		case "machine-name":
			opts.machineNameSet = true
		case "scope":
			opts.scopeSet = true
		case "stuck-timeout":
			opts.stuckTimeoutSet = true
		case "send-test":
			opts.sendTestSet = true
		case "install-service":
			opts.installServiceSet = true
		}
	})

	configPath, err := config.InitConfigPath(opts.configPath)
	if err != nil {
		return fmt.Errorf("确定配置路径失败: %w", err)
	}
	ctx := a.Context
	if ctx == nil {
		ctx = context.Background()
	}
	return a.runInit(ctx, configPath, opts)
}

func (a *App) runInit(ctx context.Context, configPath string, opts initOptions) error {
	p := newPrompter(a.Stdin, a.Stdout)
	interactive := !opts.nonInteractive
	var err error
	if interactive && a.IsTerminal != nil && !a.IsTerminal(a.Stdin) {
		return errors.New("请在终端中运行 `herdr-notice init`，或使用 --non-interactive 提供参数")
	}

	if interactive {
		info, err := os.Stat(configPath)
		switch {
		case err == nil:
			if info.IsDir() {
				return fmt.Errorf("配置路径是目录: %s", configPath)
			}
			overwrite, err := p.yesNo(
				fmt.Sprintf("配置文件已存在: %s\n是否覆盖？[y/N] ", configPath),
				false,
			)
			if err != nil {
				return fmt.Errorf("读取覆盖确认失败: %w", err)
			}
			if !overwrite {
				fmt.Fprintln(a.Stdout, "已保留现有配置。")
				return nil
			}
		case !errors.Is(err, os.ErrNotExist):
			return fmt.Errorf("检查配置文件 %s 失败: %w", configPath, err)
		}
	}
	if !interactive && !opts.barkKeySet {
		return errors.New("--non-interactive 模式需要通过 --bark-key 提供 Bark API Key 或完整 Bark URL")
	}

	defaultHost := effectiveDeviceName(config.Config{}, a.Hostname)
	server := config.DefaultBarkServer
	if opts.barkServerSet {
		normalized, err := normalizeBarkServer(opts.barkServer)
		if err != nil {
			return fmt.Errorf("Bark 服务器无效: %w", err)
		}
		server = normalized
	} else if interactive {
		fmt.Fprintln(a.Stdout, "选择 Bark 服务器：")
		fmt.Fprintf(a.Stdout, "  1) 官方默认 (%s) [默认]\n", config.DefaultBarkServer)
		fmt.Fprintln(a.Stdout, "  2) 自建 Bark 服务器")
		choice, err := p.choose(
			"请选择 [1]: ",
			map[string]string{
				"1":        "official",
				"":         "official",
				"2":        "self-hosted",
				"official": "official",
				"self":     "self-hosted",
			},
			"1",
		)
		if err != nil {
			return fmt.Errorf("读取 Bark 服务器选择失败: %w", err)
		}
		if choice == "self-hosted" {
			server, err = p.promptServer()
			if err != nil {
				return err
			}
		}
	}
	var endpoint config.BarkEndpoint
	if opts.barkKeySet {
		endpoint, err = normalizeBarkKeyInput(opts.barkKey, server, a.Stdout)
		if err != nil {
			return fmt.Errorf("Bark API Key 无效: %w", err)
		}
	} else {
		for {
			raw, err := p.readLine("请输入 Bark API Key（可直接粘贴完整 Bark URL）: ")
			if err != nil {
				return fmt.Errorf("读取 Bark API Key 失败: %w", err)
			}
			if strings.TrimSpace(raw) == "" {
				fmt.Fprintln(a.Stdout, "Bark API Key 不能为空，请重新输入。")
				continue
			}
			endpoint, err = normalizeBarkKeyInput(raw, server, a.Stdout)
			if err != nil {
				fmt.Fprintf(a.Stdout, "输入无效: %v，请重新输入。\n", err)
				continue
			}
			break
		}
	}
	endpoint.Name = "primary"
	endpoint.Enabled = true
	warnPlaintextServer(a.Stdout, endpoint.Server)

	machineName := defaultHost
	if opts.machineNameSet {
		machineName = strings.TrimSpace(opts.machineName)
		if machineName == "" {
			machineName = defaultHost
		}
		if err := validateMachineName(machineName); err != nil {
			return err
		}
	} else if interactive {
		for {
			raw, err := p.readLine(fmt.Sprintf("本机设备名 [%s]: ", defaultHost))
			if err != nil {
				return fmt.Errorf("读取设备名失败: %w", err)
			}
			if raw == "" {
				raw = defaultHost
			}
			raw = strings.TrimSpace(raw)
			if err := validateMachineName(raw); err != nil {
				fmt.Fprintf(a.Stdout, "设备名无效: %v，请重新输入。\n", err)
				continue
			}
			machineName = raw
			break
		}
	}

	scope := config.ScopeLocal
	if opts.scopeSet {
		scope, err = normalizeScope(opts.scope)
		if err != nil {
			return err
		}
	} else if interactive {
		fmt.Fprintln(a.Stdout, "多机范围：")
		fmt.Fprintln(a.Stdout, "  1) 仅本机 local [推荐，多机不重复]")
		fmt.Fprintln(a.Stdout, "  2) 全部含远端 all")
		scope, err = p.choose(
			"请选择 [1]: ",
			map[string]string{
				"1":     config.ScopeLocal,
				"local": config.ScopeLocal,
				"2":     config.ScopeAll,
				"all":   config.ScopeAll,
			},
			"1",
		)
		if err != nil {
			return fmt.Errorf("读取多机范围失败: %w", err)
		}
	}

	timeoutMinutes := config.DefaultConfig().SubagentStuckTimeoutMinutes
	if opts.stuckTimeoutSet {
		if opts.stuckTimeout < 0 {
			return errors.New("子 Agent 静默卡住超时不能为负数")
		}
		timeoutMinutes = opts.stuckTimeout
	} else if interactive {
		for {
			raw, err := p.readLine(fmt.Sprintf(
				"子 Agent 静默卡住超时分钟数（0 关闭）[%d]: ",
				timeoutMinutes,
			))
			if err != nil {
				return fmt.Errorf("读取卡住超时失败: %w", err)
			}
			if raw == "" {
				break
			}
			parsed, parseErr := strconv.Atoi(raw)
			if parseErr != nil || parsed < 0 {
				fmt.Fprintln(a.Stdout, "请输入不小于 0 的整数。")
				continue
			}
			timeoutMinutes = parsed
			break
		}
	}

	cfg := config.DefaultConfig()
	cfg.MachineName = machineName
	cfg.Scope = scope
	cfg.SubagentStuckTimeoutMinutes = timeoutMinutes
	cfg.Bark.Endpoints = []config.BarkEndpoint{endpoint}

	fmt.Fprintln(a.Stdout, "配置摘要：")
	fmt.Fprintf(a.Stdout, "  配置路径: %s\n", configPath)
	fmt.Fprintf(a.Stdout, "  Bark: %s\n", maskedBarkEndpoint(endpoint))
	fmt.Fprintf(a.Stdout, "  设备名: %s\n", machineName)
	fmt.Fprintf(a.Stdout, "  多机范围: %s\n", scope)
	fmt.Fprintf(a.Stdout, "  通知冷却: %d 秒（0 关闭）\n", cfg.Notification.CooldownSeconds)
	if timeoutMinutes == 0 {
		fmt.Fprintln(a.Stdout, "  子 Agent 卡住超时: 0 分钟（关闭）")
	} else {
		fmt.Fprintf(a.Stdout, "  子 Agent 卡住超时: %d 分钟\n", timeoutMinutes)
	}

	if err := config.Save(configPath, cfg); err != nil {
		return fmt.Errorf("写入配置失败: %w", err)
	}
	fmt.Fprintf(a.Stdout, "配置已写入: %s\n", configPath)

	sendTest := false
	if opts.sendTestSet {
		sendTest = opts.sendTest
	} else if interactive {
		sendTest, err = p.yesNo("立即发送测试通知验证手机/手表？[Y/n] ", true)
		if err != nil {
			return fmt.Errorf("读取测试通知确认失败: %w", err)
		}
	}

	var testErr error
	if sendTest {
		testErr = a.sendInitTest(ctx, cfg)
		if testErr != nil {
			fmt.Fprintf(a.Stdout, "测试通知发送失败: %v\n", testErr)
		} else {
			fmt.Fprintln(a.Stdout, "测试通知已发送；请确认手机锁屏和 Apple Watch 是否收到。")
		}
	}

	installService := false
	if opts.installServiceSet {
		installService = opts.installService
	} else if interactive {
		installService, err = p.yesNo("立即安装并启动开机自启守护进程？[Y/n] ", true)
		if err != nil {
			return errors.Join(testErr, fmt.Errorf("读取守护进程安装确认失败: %w", err))
		}
	}

	var installErr error
	if installService {
		installErr = a.installServiceAfterInit(ctx, configPath)
	} else {
		fmt.Fprintf(
			a.Stdout,
			"稍后可运行 `herdr-notice service install --config %s` 安装守护进程。\n",
			configPath,
		)
	}
	return errors.Join(testErr, installErr)
}

func defaultIsTerminal(in io.Reader) bool {
	file, ok := in.(*os.File)
	if !ok {
		// Injected readers are test/embedding inputs and are treated as
		// interactive; only real redirected standard input is rejected.
		return true
	}
	info, err := file.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}

func (a *App) sendInitTest(ctx context.Context, cfg config.Config) error {
	client, err := a.NewNotifier(cfg, a.logger(false))
	if err != nil {
		return fmt.Errorf("创建 Bark 客户端失败: %w", err)
	}
	notifyErr := client.Notify(ctx, initTestNotification(cfg, a.Hostname))
	shutdownErr := shutdownNotifier(client, 2*time.Second)
	if notifyErr != nil {
		return fmt.Errorf("测试通知发送失败（配置已保存）: %w", notifyErr)
	}
	if shutdownErr != nil {
		return fmt.Errorf("关闭 Bark 客户端失败: %w", shutdownErr)
	}
	return nil
}

func (a *App) installServiceAfterInit(ctx context.Context, configPath string) error {
	exe, err := a.realExecutable()
	if err != nil {
		return err
	}
	absConfig, err := filepath.Abs(configPath)
	if err != nil {
		return fmt.Errorf("解析配置绝对路径失败: %w", err)
	}
	mgr, err := a.ServiceFactory(service.Options{
		BinaryPath: exe,
		ConfigPath: absConfig,
		Output:     a.Stderr,
	})
	if err != nil {
		return fmt.Errorf("创建守护进程管理器失败: %w", err)
	}
	if err := mgr.Install(ctx); err != nil {
		fmt.Fprintf(a.Stderr, "守护进程安装失败（配置已保留）: %v\n", err)
		return fmt.Errorf("安装守护进程失败: %w", err)
	}
	fmt.Fprintln(a.Stdout, "守护进程已安装并启动。")
	status, err := mgr.Status(ctx)
	if err != nil {
		fmt.Fprintf(a.Stderr, "守护进程状态查询失败: %v\n", err)
		return nil
	}
	writeServiceStatus(a.Stdout, "守护进程状态", status)
	return nil
}

func normalizeBarkServer(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("服务器地址不能为空")
	}
	endpoint, err := config.NormalizeBarkEndpointWithServer("validation-key", raw)
	if err != nil {
		return "", err
	}
	return endpoint.Server, nil
}

func normalizeBarkKeyInput(raw, selectedServer string, out io.Writer) (config.BarkEndpoint, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return config.BarkEndpoint{}, errors.New("Bark API Key 不能为空")
	}
	if strings.Contains(raw, "://") {
		endpoint, err := config.NormalizeBarkEndpoint(raw)
		if err != nil {
			return config.BarkEndpoint{}, err
		}
		if endpoint.Server != strings.TrimRight(selectedServer, "/") {
			fmt.Fprintf(out, "已从完整 Bark URL 识别服务器: %s\n", endpoint.Server)
		}
		return endpoint, nil
	}
	return config.NormalizeBarkEndpointWithServer(raw, selectedServer)
}

func warnPlaintextServer(w io.Writer, server string) {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(server)), "http://") {
		fmt.Fprintln(w, "警告: 当前 Bark 服务器使用 HTTP 明文传输，建议使用 HTTPS。")
	}
}

func validateMachineName(name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("设备名不能为空")
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return errors.New("设备名不能包含控制字符")
		}
	}
	return nil
}

func normalizeScope(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case config.ScopeLocal, "1":
		return config.ScopeLocal, nil
	case config.ScopeAll, "2":
		return config.ScopeAll, nil
	default:
		return "", fmt.Errorf("scope 必须是 %q 或 %q", config.ScopeLocal, config.ScopeAll)
	}
}

type prompter struct {
	reader *bufio.Reader
	out    io.Writer
}

func newPrompter(in io.Reader, out io.Writer) *prompter {
	if in == nil {
		in = strings.NewReader("")
	}
	if out == nil {
		out = io.Discard
	}
	return &prompter{
		reader: bufio.NewReaderSize(in, 64*1024),
		out:    out,
	}
}

func (p *prompter) readLine(prompt string) (string, error) {
	fmt.Fprint(p.out, prompt)
	line, err := p.reader.ReadString('\n')
	if err != nil {
		if errors.Is(err, io.EOF) {
			line = strings.TrimRight(line, "\r\n")
			if strings.TrimSpace(line) == "" {
				return "", errors.New("输入已结束")
			}
			return strings.TrimSpace(line), nil
		}
		return "", err
	}
	return strings.TrimSpace(strings.TrimRight(line, "\r\n")), nil
}

func (p *prompter) yesNo(prompt string, defaultYes bool) (bool, error) {
	for {
		raw, err := p.readLine(prompt)
		if err != nil {
			return false, err
		}
		if raw == "" {
			return defaultYes, nil
		}
		switch strings.ToLower(raw) {
		case "y", "yes", "true", "1", "是":
			return true, nil
		case "n", "no", "false", "0", "否":
			return false, nil
		default:
			fmt.Fprintln(p.out, "请输入 y 或 n。")
		}
	}
}

func (p *prompter) choose(prompt string, choices map[string]string, defaultValue string) (string, error) {
	for {
		raw, err := p.readLine(prompt)
		if err != nil {
			return "", err
		}
		key := strings.ToLower(strings.TrimSpace(raw))
		if key == "" {
			key = defaultValue
		}
		if value, ok := choices[key]; ok {
			return value, nil
		}
		fmt.Fprintln(p.out, "输入无效，请重新选择。")
	}
}

func (p *prompter) promptServer() (string, error) {
	for {
		raw, err := p.readLine("请输入自建 Bark 服务器基址（可含路径前缀）: ")
		if err != nil {
			return "", fmt.Errorf("读取 Bark 服务器失败: %w", err)
		}
		server, err := normalizeBarkServer(raw)
		if err != nil {
			fmt.Fprintf(p.out, "服务器无效: %v，请重新输入。\n", err)
			continue
		}
		return server, nil
	}
}
