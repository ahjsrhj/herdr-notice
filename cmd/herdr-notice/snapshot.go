package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"sync"
	"time"

	"github.com/herdr/herdr-notice/internal/config"
	"github.com/herdr/herdr-notice/internal/hc"
)

const (
	snapshotFetchTimeout = 5 * time.Second
	snapshotMaxLineBytes = 8 << 20
)

type fixedSnapshotStream struct {
	snapshot *hc.Snapshot
}

func (s *fixedSnapshotStream) Run(ctx context.Context, emit func(hc.StreamMessage) error) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if s.snapshot == nil {
		return errors.New("snapshot is nil")
	}
	return emit(hc.StreamMessage{
		Kind:       hc.MessageSnapshot,
		Snapshot:   s.snapshot,
		ReceivedAt: time.Now(),
	})
}

func loadHCSnapshot(ctx context.Context, cfg config.Config, logger *slog.Logger) (*hc.Snapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	hcBin, err := hc.ResolveBinary(cfg.HC.Binary)
	if err != nil {
		return nil, fmt.Errorf("启动 hc 失败: %w", err)
	}

	fetchCtx, cancel := context.WithTimeout(ctx, snapshotFetchTimeout)
	defer cancel()

	cmd := exec.CommandContext(fetchCtx, hcBin, "events", "--json")
	cmd.WaitDelay = 250 * time.Millisecond
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("创建 hc 输入管道失败: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("创建 hc 输出管道失败: %w", err)
	}
	stderr := &limitedBuffer{limit: 64 << 10}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, fmt.Errorf("启动 hc 失败: %w", err)
	}
	defer func() {
		cancel()
		_ = stdin.Close()
		_ = stdout.Close()
		_ = cmd.Wait()
	}()

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), snapshotMaxLineBytes)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		snapshot, err := decodeHCSnapshot(line)
		if err != nil {
			return nil, err
		}
		if logger != nil {
			logger.Debug("hc status snapshot received", "terminals", len(snapshot.Terminals))
		}
		return snapshot, nil
	}
	if err := scanner.Err(); err != nil {
		if fetchCtx.Err() != nil {
			return nil, fmt.Errorf("读取 hc 快照超时: %w", fetchCtx.Err())
		}
		return nil, fmt.Errorf("读取 hc 快照失败: %w", err)
	}
	if fetchCtx.Err() != nil {
		return nil, fmt.Errorf("hc 快照请求超时: %w", fetchCtx.Err())
	}
	detail := sanitizeDisplay(stderr.String(), 240)
	if detail != "" {
		return nil, fmt.Errorf("hc 未返回快照: %s", detail)
	}
	return nil, errors.New("hc 未返回快照")
}

func decodeHCSnapshot(line []byte) (*hc.Snapshot, error) {
	var probe struct {
		JSONRPC   string          `json:"jsonrpc"`
		Method    string          `json:"method"`
		Seq       *uint64         `json:"seq"`
		Terminals json.RawMessage `json:"terminals"`
	}
	if err := json.Unmarshal(line, &probe); err != nil {
		return nil, errors.New("hc 首行不是有效快照 JSON")
	}
	if probe.JSONRPC != "" || probe.Method != "" {
		return nil, errors.New("hc 首行不是快照")
	}
	if probe.Seq == nil {
		return nil, errors.New("hc 快照缺少 seq")
	}
	terminals := bytes.TrimSpace(probe.Terminals)
	if len(terminals) == 0 || bytes.Equal(terminals, []byte("null")) {
		return nil, errors.New("hc 快照缺少 terminals 数组")
	}

	var snapshot hc.Snapshot
	if err := json.Unmarshal(line, &snapshot); err != nil {
		return nil, fmt.Errorf("解析 hc 快照失败: %w", err)
	}
	if snapshot.Terminals == nil {
		snapshot.Terminals = []hc.Terminal{}
	}
	for i := range snapshot.Terminals {
		if snapshot.Terminals[i].Address == "" {
			return nil, fmt.Errorf("hc 快照终端[%d]缺少 address", i)
		}
		if snapshot.Terminals[i].State == "" {
			return nil, fmt.Errorf("hc 快照终端[%d]缺少 state", i)
		}
	}
	return &snapshot, nil
}

type limitedBuffer struct {
	mu    sync.Mutex
	buf   []byte
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.limit <= 0 {
		return len(p), nil
	}
	if len(p) >= b.limit {
		b.buf = append(b.buf[:0], p[len(p)-b.limit:]...)
		return len(p), nil
	}
	if len(b.buf)+len(p) > b.limit {
		drop := len(b.buf) + len(p) - b.limit
		b.buf = append(b.buf[:0], b.buf[drop:]...)
	}
	b.buf = append(b.buf, p...)
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}
