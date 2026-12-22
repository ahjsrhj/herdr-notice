package hc

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGoldenHC0123Replay(t *testing.T) {
	path := filepath.Join("testdata", "hc-0.1.23", "events.jsonl")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%q) error = %v", path, err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) < 10 {
		t.Fatalf("golden file has only %d lines", len(lines))
	}

	snapshot, err := decodeSnapshot([]byte(lines[0]))
	if err != nil {
		t.Fatalf("decodeSnapshot() error = %v", err)
	}
	if snapshot.Channel != nil {
		t.Fatalf("snapshot channel = %v, want nil", *snapshot.Channel)
	}
	if snapshot.Seq != 22458 || len(snapshot.Terminals) != 1 {
		t.Fatalf("snapshot = seq %d, %d terminals", snapshot.Seq, len(snapshot.Terminals))
	}
	terminal := snapshot.Terminals[0]
	if terminal.Address != "t6d" || terminal.Name == nil || *terminal.Name != "worker-foundation" {
		t.Fatalf("unexpected terminal identity: %+v", terminal)
	}
	if terminal.Parent == nil || *terminal.Parent != "t67" {
		t.Fatalf("unexpected terminal parent: %+v", terminal.Parent)
	}
	if terminal.Status == nil || terminal.Status.State != "working" || terminal.Status.App != "codex" {
		t.Fatalf("unexpected terminal status: %+v", terminal.Status)
	}
	if terminal.Labels["herdr.space"] == "" || terminal.Turn != 0 || !terminal.Reported {
		t.Fatalf("unexpected terminal fields: %+v", terminal)
	}
	if terminal.Foreground == nil || terminal.Foreground.Name != "codex" || terminal.Foreground.Pid != 15784 {
		t.Fatalf("unexpected foreground: %+v", terminal.Foreground)
	}

	eventCount := 0
	heartbeatCount := 0
	missedCount := 0
	unknownCount := 0

	for _, line := range lines[1:] {
		msg, err := decodeNotificationLine([]byte(line))
		if err != nil {
			t.Fatalf("decodeNotificationLine(%q) error = %v", line, err)
		}
		switch msg.Kind {
		case MessageHeartbeat:
			heartbeatCount++
			if msg.HeartbeatSeq != 22475 {
				t.Fatalf("heartbeat seq = %d, want 22475", msg.HeartbeatSeq)
			}
		case MessageMissed:
			missedCount++
			if msg.Snapshot == nil || msg.Snapshot.Seq != 22476 || len(msg.Snapshot.Terminals) != 1 {
				t.Fatalf("unexpected missed snapshot: %+v", msg.Snapshot)
			}
			if msg.Snapshot.Terminals[0].Address != "t6g" {
				t.Fatalf("missed terminal = %q", msg.Snapshot.Terminals[0].Address)
			}
		case MessageUnknown:
			unknownCount++
			if msg.RawMethod != "heartbeat_v2" {
				t.Fatalf("unknown method = %q", msg.RawMethod)
			}
		case MessageEvent:
			eventCount++
			ev := msg.Event
			if ev == nil {
				t.Fatal("event message has nil Event")
			}
			switch ev.Type {
			case EventTitle:
				if ev.Data.Title == "" {
					t.Fatal("title event has empty title")
				}
			case EventStatus:
				if !ev.Data.HasStatus {
					t.Fatalf("status event missing status presence: %s", line)
				}
				switch ev.Seq {
				case 22460:
					if ev.Data.Status == nil || ev.Data.Status.State != "working" {
						t.Fatalf("working status = %+v", ev.Data.Status)
					}
					if ev.Data.Reported == nil || !*ev.Data.Reported || ev.Data.StatusMS == nil {
						t.Fatalf("working status metadata = %+v", ev.Data)
					}
				case 22461:
					if ev.Data.Status == nil || ev.Data.Status.State != "blocked" ||
						ev.Data.Status.Kind == nil || *ev.Data.Status.Kind != "permission" {
						t.Fatalf("blocked status = %+v", ev.Data.Status)
					}
					if ev.Data.Status.Msg == "" || ev.Data.Status.Title != "授权" {
						t.Fatalf("blocked status text = %+v", ev.Data.Status)
					}
				case 22462:
					if ev.Data.Status != nil {
						t.Fatalf("cleared status = %+v, want nil", ev.Data.Status)
					}
				}
			case EventTurn:
				if ev.Data.Turn == nil || *ev.Data.Turn != 1 || ev.Data.State == nil || *ev.Data.State != "done" {
					t.Fatalf("turn event = %+v", ev.Data)
				}
			case EventLabels:
				if ev.Data.Labels["herdr.subagent"] != "true" {
					t.Fatalf("labels = %+v", ev.Data.Labels)
				}
				if ev.Data.Record == nil || ev.Data.Record.Address != "t6d" {
					t.Fatalf("labels record = %+v", ev.Data.Record)
				}
			case EventForeground:
				if ev.Data.Foreground == nil || ev.Data.Foreground.Name != "sh" || ev.Data.Foreground.Pid != 16143 {
					t.Fatalf("foreground event = %+v", ev.Data.Foreground)
				}
			case EventCreated, EventRestarted:
				if ev.Data.Terminal == nil {
					t.Fatalf("%s event missing terminal: %s", ev.Type, line)
				}
				if ev.Type == EventCreated && ev.Data.Terminal.Address != "t6f" {
					t.Fatalf("created terminal = %+v", ev.Data.Terminal)
				}
				if ev.Type == EventRestarted && (ev.Data.Terminal.Address != "t6g" || !ev.Data.Terminal.IsLive()) {
					t.Fatalf("restarted terminal = %+v", ev.Data.Terminal)
				}
			case EventKeep:
				if ev.Data.Keep == nil || !*ev.Data.Keep {
					t.Fatalf("keep event = %+v", ev.Data.Keep)
				}
			case EventSize:
				if ev.Data.Cols == nil || *ev.Data.Cols != 120 || ev.Data.Rows == nil || *ev.Data.Rows != 40 {
					t.Fatalf("size event = %+v", ev.Data)
				}
			case EventDoc:
				if ev.Data.DocName != "app" || ev.Data.Version == nil || *ev.Data.Version != 3 {
					t.Fatalf("doc event = %+v", ev.Data)
				}
			case EventFinished:
				if ev.Data.Reason == nil || *ev.Data.Reason != "exited" ||
					ev.Data.ExitCode == nil || *ev.Data.ExitCode != 0 || ev.Data.Signal != nil ||
					ev.Data.FinishedMS == nil {
					t.Fatalf("finished event = %+v", ev.Data)
				}
			case EventLost:
				if ev.Data.Reason == nil || *ev.Data.Reason != "holder_lost" || ev.Data.ExitCode != nil {
					t.Fatalf("lost event = %+v", ev.Data)
				}
			case EventRemoved:
				if !ev.Data.IsObject || ev.Data.Terminal != nil {
					t.Fatalf("removed event = %+v", ev.Data)
				}
			case "future_fact":
				if len(ev.Data.Raw) == 0 || !ev.Data.IsObject {
					t.Fatalf("unknown event did not preserve raw data: %+v", ev.Data)
				}
			default:
				t.Fatalf("unexpected event type %q", ev.Type)
			}
		default:
			t.Fatalf("unexpected message kind %q", msg.Kind)
		}
	}

	if eventCount != 16 || heartbeatCount != 1 || missedCount != 1 || unknownCount != 1 {
		t.Fatalf("counts = events %d, heartbeats %d, missed %d, unknown %d", eventCount, heartbeatCount, missedCount, unknownCount)
	}
}

func TestDecodeSnapshotAndProtocolErrors(t *testing.T) {
	if snap, err := decodeSnapshot([]byte(`{"channel":null,"seq":0,"terminals":[]}`)); err != nil {
		t.Fatalf("valid empty snapshot error = %v", err)
	} else if snap.Terminals == nil || len(snap.Terminals) != 0 {
		t.Fatalf("empty snapshot terminals = %#v", snap.Terminals)
	}

	snapshotErrors := []string{
		`not json`,
		`{"jsonrpc":"2.0","method":"event","params":{}}`,
		`{"seq":1}`,
		`{"seq":1,"terminals":null}`,
		`{"seq":"one","terminals":[]}`,
		`{"seq":1,"terminals":[{}]}`,
		`{"seq":1,"terminals":[{"address":"t1"}]}`,
	}
	for _, line := range snapshotErrors {
		if _, err := decodeSnapshot([]byte(line)); err == nil {
			t.Errorf("decodeSnapshot(%q) error = nil", line)
		}
	}

	notificationErrors := []string{
		`not json`,
		`{"jsonrpc":"1.0","method":"heartbeat","params":{"seq":1}}`,
		`{"jsonrpc":"2.0","params":{}}`,
		`{"jsonrpc":"2.0","method":"event","params":{"type":"title","seq":1,"data":{}}}`,
		`{"jsonrpc":"2.0","method":"event","params":{"type":"status","seq":1,"data":{"status":"working"}}}`,
		`{"jsonrpc":"2.0","method":"event","params":{"type":"status","seq":1,"data":{"status":{}}}}`,
		`{"jsonrpc":"2.0","method":"event","params":{"type":"created","seq":1,"data":{}}}`,
		`{"jsonrpc":"2.0","method":"event","params":{"type":"created","seq":1,"data":{"address":"","state":"live"}}}`,
		`{"jsonrpc":"2.0","method":"event","params":{"type":"finished","seq":1,"data":{}}}`,
		`{"jsonrpc":"2.0","method":"event","params":{"type":"finished","seq":1,"data":{"reason":null}}}`,
		`{"jsonrpc":"2.0","method":"heartbeat","params":{}}`,
		`{"jsonrpc":"2.0","method":"missed","params":{}}`,
		`{"jsonrpc":"2.0","method":"event","params":{"type":"title","seq":1}}`,
	}
	for _, line := range notificationErrors {
		if _, err := decodeNotificationLine([]byte(line)); err == nil {
			t.Errorf("decodeNotificationLine(%q) error = nil", line)
		}
	}

	valid := []string{
		`{"jsonrpc":"2.0","method":"event","params":{"type":"removed","seq":1,"data":{}}}`,
		`{"jsonrpc":"2.0","method":"event","params":{"type":"future_fact","seq":1,"data":{"status":"not-an-object"}}}`,
		`{"jsonrpc":"2.0","method":"future_method","params":null}`,
	}
	for _, line := range valid {
		if _, err := decodeNotificationLine([]byte(line)); err != nil {
			t.Errorf("decodeNotificationLine(%q) error = %v", line, err)
		}
	}
}

func TestEventDataRoundTripPreservesClearStatus(t *testing.T) {
	raw := []byte(`{"records":{},"reported":true,"status":null,"status_ms":123}`)
	var data EventData
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if !data.HasStatus || data.Status != nil || data.Reported == nil || !*data.Reported {
		t.Fatalf("decoded clear status = %+v", data)
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(encoded, &got); err != nil {
		t.Fatal(err)
	}
	if value, ok := got["status"]; !ok || value != nil {
		t.Fatalf("encoded clear status = %s", encoded)
	}

	reported := true
	statusMS := uint64(456)
	manual := EventData{HasStatus: true, Reported: &reported, StatusMS: &statusMS}
	encoded, err = json.Marshal(manual)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(encoded, &got); err != nil {
		t.Fatal(err)
	}
	if value, ok := got["status"]; !ok || value != nil {
		t.Fatalf("manually encoded clear status = %s", encoded)
	}
}

func TestEventJSONRoundTrip(t *testing.T) {
	line := `{"type":"status","terminal":"t1","seq":5,"data":{"status":null,"records":{},"reported":true,"status_ms":9}}`
	var event Event
	if err := json.Unmarshal([]byte(line), &event); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if event.Type != EventStatus || event.Terminal != "t1" || event.Seq != 5 || !event.Data.HasStatus || event.Data.Status != nil {
		t.Fatalf("decoded event = %+v", event)
	}
	encoded, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	var roundTrip Event
	if err := json.Unmarshal(encoded, &roundTrip); err != nil {
		t.Fatalf("round-trip Unmarshal() error = %v", err)
	}
	if roundTrip.Type != event.Type || roundTrip.Seq != event.Seq || !roundTrip.Data.HasStatus || roundTrip.Data.Status != nil {
		t.Fatalf("round-trip event = %+v", roundTrip)
	}
}

func TestTerminalHelpers(t *testing.T) {
	local := Terminal{Address: "t7", State: "live"}
	remote := Terminal{Address: "box/t7", State: "finished"}
	if !local.IsLive() || local.IsRemote() {
		t.Fatalf("local terminal helpers = live %v remote %v", local.IsLive(), local.IsRemote())
	}
	if remote.IsLive() || !remote.IsRemote() {
		t.Fatalf("remote terminal helpers = live %v remote %v", remote.IsLive(), remote.IsRemote())
	}
}

func TestForegroundEventUsesTopLevelData(t *testing.T) {
	line := `{"jsonrpc":"2.0","method":"event","params":{"type":"foreground","terminal":"t10d","seq":42,"data":{"argv":["agy"],"cwd":"/Users/rhj/Works/Access/v3/vtn-mpa-v3","name":"agy","pid":4242}}}`
	msg, err := decodeNotificationLine([]byte(line))
	if err != nil {
		t.Fatalf("decodeNotificationLine() error = %v", err)
	}
	if msg.Kind != MessageEvent || msg.Event == nil {
		t.Fatalf("message = %+v, want event", msg)
	}
	event := msg.Event
	if event.Type != EventForeground || event.Terminal != "t10d" || event.Seq != 42 {
		t.Fatalf("event header = %+v", event)
	}
	foreground := event.Data.Foreground
	if foreground == nil {
		t.Fatalf("event foreground = nil; data = %s", event.Data.Raw)
	}
	if foreground.Cwd != "/Users/rhj/Works/Access/v3/vtn-mpa-v3" ||
		foreground.Name != "agy" ||
		len(foreground.Argv) != 1 ||
		foreground.Argv[0] != "agy" ||
		foreground.Pid != 4242 {
		t.Fatalf("event foreground = %+v", foreground)
	}
}

func TestSnapshotTerminalCarriesForegroundCwd(t *testing.T) {
	line := `{"channel":null,"seq":1,"terminals":[{"address":"t10d","cwd":"/Users/rhj/Works/Access/v3/vtn-int-h5","foreground":{"argv":["agy"],"cwd":"/Users/rhj/Works/Access/v3/vtn-mpa-v3","name":"agy","pid":4242},"state":"live"}]}`
	snapshot, err := decodeSnapshot([]byte(line))
	if err != nil {
		t.Fatalf("decodeSnapshot() error = %v", err)
	}
	if len(snapshot.Terminals) != 1 {
		t.Fatalf("terminals = %+v, want 1", snapshot.Terminals)
	}
	terminal := snapshot.Terminals[0]
	if terminal.Cwd != "/Users/rhj/Works/Access/v3/vtn-int-h5" {
		t.Fatalf("terminal cwd = %q", terminal.Cwd)
	}
	if terminal.Foreground == nil || terminal.Foreground.Cwd != "/Users/rhj/Works/Access/v3/vtn-mpa-v3" {
		t.Fatalf("terminal foreground = %+v", terminal.Foreground)
	}
}
