package service

import (
	"context"
	"encoding/binary"
	"fmt"
	"slices"
	"testing"
	"unicode/utf16"
)

type commandCall struct {
	name string
	args []string
}

type fakeCommandRunner struct {
	calls   []commandCall
	respond func(name string, args []string) ([]byte, error)
}

func (f *fakeCommandRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.calls = append(f.calls, commandCall{
		name: name,
		args: append([]string(nil), args...),
	})
	if f.respond != nil {
		return f.respond(name, args)
	}
	return nil, nil
}

func assertCommandCall(t *testing.T, runner *fakeCommandRunner, index int, name string, args ...string) {
	t.Helper()
	if index >= len(runner.calls) {
		t.Fatalf("command call %d missing; got %d calls: %#v", index, len(runner.calls), runner.calls)
	}
	call := runner.calls[index]
	if call.name != name || !slices.Equal(call.args, args) {
		t.Fatalf("command call %d = %s %#v, want %s %#v", index, call.name, call.args, name, args)
	}
}

func decodeUTF16LEWithBOM(t *testing.T, data []byte) string {
	t.Helper()
	if len(data) < 2 || data[0] != 0xff || data[1] != 0xfe {
		t.Fatalf("missing UTF-16LE BOM: %x", data)
	}
	if (len(data)-2)%2 != 0 {
		t.Fatalf("odd UTF-16LE payload length: %d", len(data))
	}
	units := make([]uint16, (len(data)-2)/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(data[2+i*2:])
	}
	return string(utf16.Decode(units))
}

func unexpectedCommand(name string, args []string) error {
	return fmt.Errorf("unexpected command: %s %#v", name, args)
}
