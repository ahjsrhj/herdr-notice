package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/herdr/herdr-notice/internal/config"
)

func TestDecodeHCSnapshot(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		snapshot, err := decodeHCSnapshot([]byte(
			`{"channel":null,"seq":0,"terminals":[{"address":"t1","state":"live","title":"main"}]}`,
		))
		if err != nil {
			t.Fatalf("decodeHCSnapshot() error = %v", err)
		}
		if len(snapshot.Terminals) != 1 || snapshot.Terminals[0].Address != "t1" {
			t.Fatalf("snapshot = %+v", snapshot)
		}
	})

	tests := []struct {
		name string
		line string
		want string
	}{
		{
			name: "json rpc is not snapshot",
			line: `{"jsonrpc":"2.0","method":"event","params":{}}`,
			want: "不是快照",
		},
		{
			name: "missing seq",
			line: `{"terminals":[]}`,
			want: "seq",
		},
		{
			name: "null terminals",
			line: `{"seq":0,"terminals":null}`,
			want: "terminals",
		},
		{
			name: "terminal missing address",
			line: `{"seq":0,"terminals":[{"state":"live"}]}`,
			want: "address",
		},
		{
			name: "terminal missing state",
			line: `{"seq":0,"terminals":[{"address":"t1"}]}`,
			want: "state",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := decodeHCSnapshot([]byte(tt.line))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("decodeHCSnapshot() error = %v, want substring %q", err, tt.want)
			}
		})
	}
}

func TestLoadHCSnapshotMissingBinary(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.HC.Binary = filepath.Join(t.TempDir(), "missing-hc")
	_, err := loadHCSnapshot(context.Background(), cfg, nil)
	if err == nil {
		t.Fatal("loadHCSnapshot() error = nil, want start error")
	}
	if !strings.Contains(err.Error(), "启动 hc 失败") {
		t.Fatalf("error = %q, want start hc failure", err)
	}
}
