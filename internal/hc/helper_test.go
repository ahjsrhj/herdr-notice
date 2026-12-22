package hc

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	helperSnapshotT1  = `{"channel":null,"seq":100,"terminals":[{"address":"t1","argv":["sh"],"cols":80,"created_ms":1,"cwd":"/tmp","die_with_parent":false,"exit_code":null,"finished_ms":null,"identity":"","keep":false,"labels":{},"name":"probe","notify":true,"parent":null,"pid":100,"reason":null,"reported":false,"rm":false,"rows":24,"screen":"exact","signal":null,"state":"live","status":null,"status_ms":null,"template":null,"title":"","turn":0}]}`
	helperTitleEvent  = `{"jsonrpc":"2.0","method":"event","params":{"data":{"title":"helper event"},"seq":101,"terminal":"t1","type":"title"}}`
	helperStatusEvent = `{"jsonrpc":"2.0","method":"event","params":{"data":{"records":{},"reported":true,"status":{"state":"working"},"status_ms":1000},"seq":102,"terminal":"t1","type":"status"}}`
	helperMissed      = `{"jsonrpc":"2.0","method":"missed","params":{"seq":103,"terminals":[]}}`
	helperHeartbeat   = `{"jsonrpc":"2.0","method":"heartbeat","params":{"seq":200}}`
)

func newHelperCommandFactory(t *testing.T, scenario string) (func(context.Context, string, ...string) *exec.Cmd, string) {
	t.Helper()
	dir := t.TempDir()
	factory := func(ctx context.Context, _ string, args ...string) *exec.Cmd {
		childArgs := append([]string{"-test.run=TestHCProcessHelper", "--"}, args...)
		cmd := exec.CommandContext(ctx, os.Args[0], childArgs...)
		cmd.Env = append(os.Environ(),
			"GO_WANT_HC_HELPER=1",
			"HC_HELPER_SCENARIO="+scenario,
			"HC_HELPER_DIR="+dir,
		)
		return cmd
	}
	return factory, dir
}

func helperRunCount(dir string) int {
	data, err := os.ReadFile(filepath.Join(dir, "runs"))
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	return n
}

func helperPID(dir string) int {
	data, err := os.ReadFile(filepath.Join(dir, "pid"))
	if err != nil {
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	return pid
}

func helperNextRun(dir string) int {
	n := helperRunCount(dir) + 1
	_ = os.WriteFile(filepath.Join(dir, "runs"), []byte(strconv.Itoa(n)), 0o600)
	return n
}

func helperWritePID(dir string) {
	_ = os.WriteFile(filepath.Join(dir, "pid"), []byte(strconv.Itoa(os.Getpid())), 0o600)
}

func argsAfterDashDash(args []string) []string {
	for i, arg := range args {
		if arg == "--" {
			return args[i+1:]
		}
	}
	return nil
}

// TestHCProcessHelper is invoked as a child process by stream/read tests.
func TestHCProcessHelper(t *testing.T) {
	if os.Getenv("GO_WANT_HC_HELPER") != "1" {
		return
	}
	scenario := os.Getenv("HC_HELPER_SCENARIO")
	dir := os.Getenv("HC_HELPER_DIR")
	args := argsAfterDashDash(os.Args)

	printLine := func(line string) {
		_, _ = fmt.Fprintln(os.Stdout, line)
	}

	switch scenario {
	case "events-reconnect":
		run := helperNextRun(dir)
		helperWritePID(dir)
		printLine(helperSnapshotT1)
		printLine(helperTitleEvent)
		if run == 1 {
			os.Exit(1)
		}
		printLine(helperStatusEvent)
		time.Sleep(30 * time.Second)
		os.Exit(0)
	case "events-missed":
		run := helperNextRun(dir)
		helperWritePID(dir)
		printLine(helperSnapshotT1)
		printLine(helperTitleEvent)
		if run == 1 {
			printLine(helperMissed)
			time.Sleep(30 * time.Second)
			os.Exit(0)
		}
		printLine(helperStatusEvent)
		time.Sleep(30 * time.Second)
		os.Exit(0)
	case "events-heartbeat":
		helperNextRun(dir)
		helperWritePID(dir)
		printLine(helperSnapshotT1)
		for {
			printLine(helperHeartbeat)
			time.Sleep(10 * time.Millisecond)
		}
	case "events-silent":
		helperNextRun(dir)
		helperWritePID(dir)
		printLine(helperSnapshotT1)
		time.Sleep(30 * time.Second)
		os.Exit(0)
	case "events-invalid-first":
		run := helperNextRun(dir)
		helperWritePID(dir)
		if run == 1 {
			printLine(helperTitleEvent)
			time.Sleep(50 * time.Millisecond)
			os.Exit(1)
		}
		printLine(helperSnapshotT1)
		printLine(helperTitleEvent)
		time.Sleep(30 * time.Second)
		os.Exit(0)
	case "events-backoff":
		helperNextRun(dir)
		helperWritePID(dir)
		printLine(helperSnapshotT1)
		os.Exit(0)
	case "events-stable":
		helperNextRun(dir)
		helperWritePID(dir)
		printLine(helperSnapshotT1)
		time.Sleep(30 * time.Millisecond)
		os.Exit(0)
	case "events-ctx-cancel":
		helperNextRun(dir)
		helperWritePID(dir)
		printLine(helperSnapshotT1)
		time.Sleep(30 * time.Second)
		os.Exit(0)
	case "read-ok":
		if len(args) != 4 || args[0] != "read" || args[1] != "t7" || args[2] != "--lines" || args[3] != "15" {
			_, _ = fmt.Fprintln(os.Stderr, "unexpected read args")
			os.Exit(2)
		}
		printLine("\x1b[32mfirst line\x1b[0m")
		printLine("")
		printLine("second   line")
		printLine("third line")
		printLine("$ ")
		os.Exit(0)
	case "read-empty":
		if len(args) != 4 || args[0] != "read" || args[1] != "t7" || args[2] != "--lines" || args[3] != "15" {
			os.Exit(2)
		}
		os.Exit(0)
	case "read-snapshot":
		if len(args) != 4 || args[0] != "read" || args[1] != "t7" || args[2] != "--lines" || args[3] != "15" {
			_, _ = fmt.Fprintln(os.Stderr, "unexpected read args")
			os.Exit(2)
		}
		_, _ = fmt.Fprint(os.Stdout,
			"\x1b[36mheader one\x1b[0m   \r\n"+
				"\x1b[36mheader two\x1b[0m\t \r\n"+
				"middle "+strings.Repeat("x", 300)+"   \r\n"+
				"line four   \r\n"+
				"\x1b[32mstatus: working\x1b[0m\t\r\n"+
				"\x1b[2m> input\x1b[0m   ",
		)
		os.Exit(0)
	case "read-error":
		_, _ = fmt.Fprintln(os.Stderr, "\x1b[31mboom\x1b[0m")
		os.Exit(2)
	case "read-not-found":
		_, _ = fmt.Fprintln(os.Stderr, `{"error":{"kind":"not_found","message":"no terminal \"t7\""}}`)
		os.Exit(2)
	case "read-sleep":
		time.Sleep(30 * time.Second)
		os.Exit(0)
	default:
		_, _ = fmt.Fprintf(os.Stderr, "unknown helper scenario %q\n", scenario)
		os.Exit(2)
	}
}
