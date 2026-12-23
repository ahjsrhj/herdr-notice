package engine

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/herdr/herdr-notice/internal/config"
	"github.com/herdr/herdr-notice/internal/hc"
)

func TestRoleAndPolicyRecognition(t *testing.T) {
	cfg := testConfig()
	notifier := newFakeNotifier()
	engine := mustNewEngine(t, cfg, Options{
		Notifier: notifier,
		Clock:    newFakeClock(testBaseTime),
	})

	shell := liveTerminal("shell")

	parentChild := liveTerminal("parent-child")
	parentChild.Parent = ptr("t-main")
	parentChild.Reported = true
	parentChild.Status = status("working")

	labelChild := liveTerminal("label-child")
	labelChild.Labels = map[string]string{LabelSubagent: " TRUE "}
	labelChild.Reported = true
	labelChild.Status = status("working")

	statusMain := liveTerminal("status-main")
	statusMain.Status = status("working")

	reportedMain := liveTerminal("reported-main")
	reportedMain.Reported = true

	agentLabelMain := liveTerminal("agent-label-main")
	agentLabelMain.Labels = map[string]string{LabelAgent: "true"}

	mutedChild := liveTerminal("muted-child")
	mutedChild.Parent = ptr("p")
	mutedChild.Labels = map[string]string{LabelNotice: " MUTE "}

	stuckChild := liveTerminal("stuck-child")
	stuckChild.Parent = ptr("p")
	stuckChild.Labels = map[string]string{LabelNotice: "stuck-only"}

	allShell := liveTerminal("all-shell")
	allShell.Labels = map[string]string{LabelNotice: "ALL"}

	invalidPolicy := liveTerminal("invalid-policy")
	invalidPolicy.Parent = ptr("p")
	invalidPolicy.Labels = map[string]string{LabelNotice: "nonsense"}

	mustHandle(t, engine, snapshotMessage(
		shell,
		parentChild,
		labelChild,
		statusMain,
		reportedMain,
		agentLabelMain,
		mutedChild,
		stuckChild,
		allShell,
		invalidPolicy,
	))

	if got := notifier.count(); got != 0 {
		t.Fatalf("snapshot produced %d notifications, want 0", got)
	}

	snap := engine.Snapshot()
	want := map[string]struct {
		role   Role
		policy NoticePolicy
	}{
		"shell":            {RoleShell, PolicyDefault},
		"parent-child":     {RoleSubagent, PolicyDefault},
		"label-child":      {RoleSubagent, PolicyDefault},
		"status-main":      {RoleMain, PolicyDefault},
		"reported-main":    {RoleMain, PolicyDefault},
		"agent-label-main": {RoleMain, PolicyDefault},
		"muted-child":      {RoleSubagent, PolicyMute},
		"stuck-child":      {RoleSubagent, PolicyStuckOnly},
		"all-shell":        {RoleShell, PolicyAll},
		"invalid-policy":   {RoleSubagent, PolicyDefault},
	}
	if len(snap.Terminals) != len(want) {
		t.Fatalf("snapshot terminals = %d, want %d", len(snap.Terminals), len(want))
	}
	for address, expected := range want {
		got := findSnapshot(t, snap, address)
		if got.Role != expected.role || got.Policy != expected.policy {
			t.Errorf("%s role/policy = %s/%s, want %s/%s",
				address, got.Role, got.Policy, expected.role, expected.policy)
		}
	}
	if got := findSnapshot(t, snap, "parent-child"); got.Parent != "t-main" {
		t.Fatalf("parent-child parent = %q, want t-main", got.Parent)
	}
}

func TestLabelsRoleChangeResetsBaselineWithoutNotification(t *testing.T) {
	cfg := immediateBlockedConfig()
	notifier := newFakeNotifier()
	clock := newFakeClock(testBaseTime)
	engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

	shell := liveTerminal("t1")
	mustHandle(t, engine, snapshotMessage(shell))
	mustHandle(t, engine, eventMessage(labelsEvent("t1", map[string]string{LabelSubagent: "true"}, nil)))
	if got := notifier.count(); got != 0 {
		t.Fatalf("role change produced %d notifications, want 0", got)
	}
	if got := findSnapshot(t, engine.Snapshot(), "t1").Role; got != RoleSubagent {
		t.Fatalf("role after label = %s, want subagent", got)
	}

	mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "permission", "授权", "允许吗？"))))
	if got := notifier.count(); got != 1 {
		t.Fatalf("child blocked after role change produced %d notifications, want 1", got)
	}

	main := liveTerminal("t2")
	main.Reported = true
	main.Status = status("working")
	mustHandle(t, engine, snapshotMessage(main))
	clock.Advance(20 * time.Second)
	mustHandle(t, engine, eventMessage(labelsEvent("t2", map[string]string{LabelSubagent: "true"}, nil)))
	if got := notifier.count(); got != 1 {
		t.Fatalf("main-to-child label change produced a notification: %d", got)
	}
	mustHandle(t, engine, eventMessage(statusEvent("t2", status("done"))))
	if got := notifier.count(); got != 1 {
		t.Fatalf("child done after label change produced a notification: %d", got)
	}
}

func TestScopeLocalIgnoresRemoteMirrors(t *testing.T) {
	cfg := testConfig()
	cfg.Scope = config.ScopeLocal
	notifier := newFakeNotifier()
	clock := newFakeClock(testBaseTime)
	engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

	local := liveTerminal("t7")
	local.Reported = true
	local.Status = status("working")

	remote := liveTerminal("box/t7")
	remote.Reported = true
	remote.Status = status("working")

	mustHandle(t, engine, snapshotMessage(local, remote))
	snap := engine.Snapshot()
	if len(snap.Terminals) != 1 || snap.Terminals[0].Address != "t7" {
		t.Fatalf("local snapshot terminals = %+v, want only t7", snap.Terminals)
	}

	clock.Advance(20 * time.Second)
	mustHandle(t, engine, eventMessage(statusEvent("box/t7", status("done"))))
	if got := notifier.count(); got != 0 {
		t.Fatalf("remote terminal in local scope produced %d notifications, want 0", got)
	}

	mustHandle(t, engine, eventMessage(statusEvent("t7", status("done"))))
	notes := notifier.snapshot()
	if len(notes) != 1 {
		t.Fatalf("local completion notifications = %d, want 1", len(notes))
	}
	if !strings.Contains(notes[0].Title, "devbox") {
		t.Fatalf("local notification title = %q, want devbox", notes[0].Title)
	}
}

func TestScopeAllMachinesAllowDenyAndRemoteDeviceName(t *testing.T) {
	cfg := testConfig()
	cfg.Scope = config.ScopeAll
	cfg.MachineName = "center"
	cfg.Machines.Allow = []string{" Box ", "DevBox"}
	cfg.Machines.Deny = []string{"box"}

	notifier := newFakeNotifier()
	clock := newFakeClock(testBaseTime)
	engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

	localCenter := liveTerminal("t0")
	localCenter.Reported = true
	localCenter.Status = status("working")

	denied := liveTerminal("box/t7")
	denied.Reported = true
	denied.Status = status("working")

	allowed := liveTerminal("devbox/t8")
	allowed.Reported = true
	allowed.Status = status("working")
	allowed.Cwd = "/work/project-alpha"
	allowed.Title = "修复构建"

	mustHandle(t, engine, snapshotMessage(localCenter, denied, allowed))
	snap := engine.Snapshot()
	if len(snap.Terminals) != 1 || snap.Terminals[0].Address != "devbox/t8" {
		t.Fatalf("filtered snapshot = %+v, want only devbox/t8", snap.Terminals)
	}
	state := snap.Terminals[0]
	if !state.Remote || state.Machine != "devbox" {
		t.Fatalf("remote terminal machine/remote = %q/%v, want devbox/true", state.Machine, state.Remote)
	}

	clock.Advance(20 * time.Second)
	mustHandle(t, engine, eventMessage(statusEvent("devbox/t8", status("done"))))
	notes := notifier.snapshot()
	if len(notes) != 1 {
		t.Fatalf("notifications = %d, want 1", len(notes))
	}
	n := notes[0]
	if n.Title != "✅ 主 Agent 完成 · devbox" {
		t.Errorf("title = %q, want remote device devbox", n.Title)
	}
	if n.Group != "herdr-notice/devbox" {
		t.Errorf("group = %q, want herdr-notice/devbox", n.Group)
	}
	if !strings.Contains(n.Subtitle, "devbox/t8") || !strings.Contains(n.Subtitle, "project-alpha") {
		t.Errorf("subtitle = %q, want project and full remote address", n.Subtitle)
	}
}

func TestScopeAllDenyWinsAndEmptyAllowAllowsAll(t *testing.T) {
	cfg := testConfig()
	cfg.Scope = config.ScopeAll
	cfg.MachineName = "center"
	cfg.Machines.Deny = []string{"bad"}

	notifier := newFakeNotifier()
	engine := mustNewEngine(t, cfg, Options{Notifier: notifier})

	local := liveTerminal("t1")
	local.Reported = true
	good := liveTerminal("good/t2")
	good.Reported = true
	bad := liveTerminal("BAD/t3")
	bad.Reported = true

	mustHandle(t, engine, snapshotMessage(local, good, bad))
	snap := engine.Snapshot()
	if len(snap.Terminals) != 2 {
		t.Fatalf("terminals = %+v, want local and good remote", snap.Terminals)
	}
	for _, terminal := range snap.Terminals {
		if strings.HasPrefix(terminal.Address, "BAD/") {
			t.Fatalf("denied terminal was tracked: %+v", terminal)
		}
	}
}

func TestLocalDeviceNameUsesMachineNameOrHostname(t *testing.T) {
	t.Run("machine name wins", func(t *testing.T) {
		cfg := testConfig()
		cfg.MachineName = "devbox"
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		engine := mustNewEngine(t, cfg, Options{
			Notifier: notifier,
			Clock:    clock,
			Hostname: func() (string, error) { return "ignored-host", nil },
		})

		t1 := liveTerminal("t1")
		t1.Reported = true
		t1.Status = status("working")
		mustHandle(t, engine, snapshotMessage(t1))
		clock.Advance(20 * time.Second)
		mustHandle(t, engine, eventMessage(statusEvent("t1", status("done"))))

		n := notifier.wait(t, time.Second)
		if !strings.Contains(n.Title, "devbox") {
			t.Fatalf("title = %q, want machine_name devbox", n.Title)
		}
	})

	t.Run("hostname fallback", func(t *testing.T) {
		cfg := testConfig()
		cfg.MachineName = ""
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		engine := mustNewEngine(t, cfg, Options{
			Notifier: notifier,
			Clock:    clock,
			Hostname: func() (string, error) { return "host-a", nil },
		})

		t1 := liveTerminal("t1")
		t1.Reported = true
		t1.Status = status("working")
		mustHandle(t, engine, snapshotMessage(t1))
		clock.Advance(20 * time.Second)
		mustHandle(t, engine, eventMessage(statusEvent("t1", status("done"))))

		n := notifier.wait(t, time.Second)
		if !strings.Contains(n.Title, "host-a") {
			t.Fatalf("title = %q, want hostname host-a", n.Title)
		}
	})

	t.Run("hostname error uses unknown-host", func(t *testing.T) {
		cfg := testConfig()
		cfg.MachineName = ""
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		engine := mustNewEngine(t, cfg, Options{
			Notifier: notifier,
			Clock:    clock,
			Hostname: func() (string, error) { return "", errors.New("no hostname") },
		})

		t1 := liveTerminal("t1")
		t1.Reported = true
		t1.Status = status("working")
		mustHandle(t, engine, snapshotMessage(t1))
		clock.Advance(20 * time.Second)
		mustHandle(t, engine, eventMessage(statusEvent("t1", status("done"))))

		n := notifier.wait(t, time.Second)
		if !strings.Contains(n.Title, UnknownHost) {
			t.Fatalf("title = %q, want fallback %s", n.Title, UnknownHost)
		}
	})
}

func TestSnapshotIsSortedAndDeepCopied(t *testing.T) {
	cfg := testConfig()
	engine := mustNewEngine(t, cfg, Options{})

	z := liveTerminal("z")
	z.Labels = map[string]string{"k": "v"}
	z.Reported = true
	z.Status = statusWith("blocked", "permission", "授权", "请允许")
	a := liveTerminal("a")

	mustHandle(t, engine, snapshotMessage(z, a))
	snap := engine.Snapshot()
	if len(snap.Terminals) != 2 || snap.Terminals[0].Address != "a" || snap.Terminals[1].Address != "z" {
		t.Fatalf("snapshot order = %+v, want a then z", snap.Terminals)
	}

	zSnap := findSnapshot(t, snap, "z")
	zSnap.Labels["k"] = "mutated"
	*zSnap.CurrentStatus.Kind = "mutated"
	*zSnap.CurrentStatus = hc.Status{State: "idle"}

	again := findSnapshot(t, engine.Snapshot(), "z")
	if again.Labels["k"] != "v" {
		t.Fatalf("snapshot labels were aliased: %+v", again.Labels)
	}
	if again.CurrentStatus == nil || again.CurrentStatus.State != "blocked" || blockedKind(again.CurrentStatus) != "permission" {
		t.Fatalf("snapshot status was aliased: %+v", again.CurrentStatus)
	}
}
