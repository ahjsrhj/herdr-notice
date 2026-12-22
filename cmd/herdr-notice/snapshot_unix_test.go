//go:build !windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/herdr/herdr-notice/internal/config"
)

func TestLoadHCSnapshotKeepsStdinOpenAndStopsAfterFirstSnapshot(t *testing.T) {
	scriptPath := filepath.Join(t.TempDir(), "fake-hc")
	script := `#!/bin/sh
if [ ! -p /dev/fd/0 ]; then
  echo "stdin is not an open pipe" >&2
  exit 3
fi
printf '%s\n' '{"channel":null,"seq":0,"terminals":[{"address":"t1","state":"live","title":"main"}]}'
exec cat >/dev/null
`
	if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	cfg := config.DefaultConfig()
	cfg.HC.Binary = scriptPath
	snapshot, err := loadHCSnapshot(context.Background(), cfg, nil)
	if err != nil {
		t.Fatalf("loadHCSnapshot() error = %v", err)
	}
	if len(snapshot.Terminals) != 1 || snapshot.Terminals[0].Address != "t1" {
		t.Fatalf("snapshot = %+v", snapshot)
	}
}

func TestLoadHCSnapshotResolvesHCFromHomeLocalBin(t *testing.T) {
	home := t.TempDir()
	scriptPath := filepath.Join(home, ".local", "bin", "hc")
	script := `#!/bin/sh
printf '%s\n' '{"channel":null,"seq":0,"terminals":[{"address":"t1","state":"live","title":"main"}]}'
exec cat >/dev/null
`
	if err := os.MkdirAll(filepath.Dir(scriptPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", home)

	cfg := config.DefaultConfig()
	snapshot, err := loadHCSnapshot(context.Background(), cfg, nil)
	if err != nil {
		t.Fatalf("loadHCSnapshot() error = %v", err)
	}
	if len(snapshot.Terminals) != 1 || snapshot.Terminals[0].Address != "t1" {
		t.Fatalf("snapshot = %+v", snapshot)
	}
}
