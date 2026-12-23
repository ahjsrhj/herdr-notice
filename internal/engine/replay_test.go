package engine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/herdr/herdr-notice/internal/hc"
	"github.com/herdr/herdr-notice/internal/notifier/bark"
)

func readReplayMessages(t *testing.T, path string) []hc.StreamMessage {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("open replay file: %v", err)
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 4<<20)
	var messages []hc.StreamMessage
	first := true
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		if first {
			var snapshot hc.Snapshot
			if err := json.Unmarshal(line, &snapshot); err != nil {
				t.Fatalf("decode snapshot: %v", err)
			}
			messages = append(messages, hc.StreamMessage{
				Kind:     hc.MessageSnapshot,
				Snapshot: &snapshot,
			})
			first = false
			continue
		}

		var envelope struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(line, &envelope); err != nil {
			t.Fatalf("decode JSON-RPC line: %v", err)
		}
		switch envelope.Method {
		case "event":
			var event hc.Event
			if err := json.Unmarshal(envelope.Params, &event); err != nil {
				t.Fatalf("decode event: %v", err)
			}
			messages = append(messages, hc.StreamMessage{
				Kind:  hc.MessageEvent,
				Event: &event,
			})
		case "heartbeat":
			var params struct {
				Seq uint64 `json:"seq"`
			}
			if err := json.Unmarshal(envelope.Params, &params); err != nil {
				t.Fatalf("decode heartbeat: %v", err)
			}
			messages = append(messages, hc.StreamMessage{
				Kind:         hc.MessageHeartbeat,
				HeartbeatSeq: params.Seq,
			})
		case "missed":
			var snapshot hc.Snapshot
			if err := json.Unmarshal(envelope.Params, &snapshot); err != nil {
				t.Fatalf("decode missed snapshot: %v", err)
			}
			messages = append(messages, hc.StreamMessage{
				Kind:     hc.MessageMissed,
				Snapshot: &snapshot,
			})
		default:
			messages = append(messages, hc.StreamMessage{
				Kind:      hc.MessageUnknown,
				RawMethod: envelope.Method,
			})
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan replay file: %v", err)
	}
	return messages
}

func TestReplayRealHCSample(t *testing.T) {
	path := filepath.Join("..", "hc", "testdata", "hc-0.1.23", "events.jsonl")
	messages := readReplayMessages(t, path)
	if len(messages) != 20 {
		t.Fatalf("replay messages = %d, want 20", len(messages))
	}

	cfg := immediateBlockedConfig()
	cfg.Scope = "local"
	cfg.SubagentStuckTimeoutMinutes = 0
	notifier := newFakeNotifier()
	clock := newFakeClock(testBaseTime)
	stream := &scriptedStream{messages: messages}
	engine := mustNewEngine(t, cfg, Options{
		Notifier: notifier,
		Clock:    clock,
		Stream:   stream,
	})

	if err := engine.Run(context.Background()); err != nil {
		t.Fatalf("Engine.Run() error = %v", err)
	}

	notes := notifier.snapshot()
	if len(notes) != 1 {
		t.Fatalf("real replay notifications = %d, want 1: %+v", len(notes), notes)
	}
	n := notes[0]
	if n.Title != "⛔ 子 Agent 需要授权 · devbox" {
		t.Errorf("title = %q", n.Title)
	}
	if n.Subtitle != "herdr-notice · t6d · permission" {
		t.Errorf("subtitle = %q", n.Subtitle)
	}
	if n.Body != "需要允许访问工作区外的目录。" {
		t.Errorf("body = %q", n.Body)
	}
	if n.Group != "herdr-notice/devbox" {
		t.Errorf("group = %q", n.Group)
	}
	if n.Level != bark.LevelTimeSensitive {
		t.Errorf("level = %q, want timeSensitive", n.Level)
	}
	if n.Sound != "default" {
		t.Errorf("sound = %q, want default", n.Sound)
	}
	if n.MessageID == "" || !strings.Contains(n.MessageID, "t6d") {
		t.Errorf("message ID = %q, want terminal-qualified ID", n.MessageID)
	}

	snap := engine.Snapshot()
	// The final missed snapshot contains only t6g, so replacement drops t6d
	// and t6f without synthesizing lost notifications.
	if len(snap.Terminals) != 1 {
		t.Fatalf("final snapshot terminals = %+v, want only t6g", snap.Terminals)
	}
	shell := findSnapshot(t, snap, "t6g")
	if shell.Role != RoleShell || shell.Terminated || shell.Lifecycle != 1 {
		t.Fatalf("t6g snapshot = %+v", shell)
	}
	if !shell.LastActivityAt.Equal(testBaseTime) {
		t.Fatalf("replay activity time = %v, want injected clock %v", shell.LastActivityAt, testBaseTime)
	}
}

func TestReplayRealHCSampleHandleMessage(t *testing.T) {
	path := filepath.Join("..", "hc", "testdata", "hc-0.1.23", "events.jsonl")
	messages := readReplayMessages(t, path)

	cfg := immediateBlockedConfig()
	cfg.Scope = "local"
	cfg.SubagentStuckTimeoutMinutes = 0
	notifier := newFakeNotifier()
	clock := newFakeClock(testBaseTime)
	engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

	for _, message := range messages {
		if err := engine.HandleMessage(context.Background(), message); err != nil {
			t.Fatalf("HandleMessage(%s) error = %v", message.Kind, err)
		}
	}
	if got := notifier.count(); got != 1 {
		t.Fatalf("HandleMessage replay notifications = %d, want 1", got)
	}
}
