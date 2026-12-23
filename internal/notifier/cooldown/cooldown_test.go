package cooldown

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/herdr/herdr-notice/internal/notifier/bark"
)

var testBaseTime = time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func newTestClock(now time.Time) *testClock {
	return &testClock{now: now}
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	return c.now
}

type recordingSink struct {
	mu    sync.Mutex
	notes []bark.Notification
	fail  int
	err   error
}

func (s *recordingSink) Enqueue(n bark.Notification) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail > 0 {
		s.fail--
		if s.err != nil {
			return s.err
		}
		return errors.New("sink unavailable")
	}
	s.notes = append(s.notes, n)
	return nil
}

func (s *recordingSink) snapshot() []bark.Notification {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]bark.Notification(nil), s.notes...)
}

func (s *recordingSink) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.notes)
}

func (s *recordingSink) setFail(count int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail = count
	s.err = err
}

func makeNote(
	machine, terminal, kind, state, title, body string,
	level bark.Level,
) bark.Notification {
	return bark.Notification{
		MessageID: fmt.Sprintf("%s:%s:%s:%s:%s", machine, terminal, kind, state, title),
		Audit: &bark.NotificationAudit{
			Terminal: terminal,
			Machine:  machine,
			Kind:     kind,
			State:    state,
			Title:    title,
		},
		Title:    title,
		Subtitle: terminal + " · " + state,
		Body:     body,
		Group:    "herdr-notice/" + machine,
		Level:    level,
		Sound:    "default",
	}
}

func mustNewNotifier(t *testing.T, next Enqueuer, opts Options) *Notifier {
	t.Helper()
	n, err := New(next, opts)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return n
}

func TestNewValidation(t *testing.T) {
	if _, err := New(nil, Options{}); err == nil {
		t.Fatal("New(nil) error = nil")
	}
	if _, err := New(&recordingSink{}, Options{Cooldown: -time.Second}); err == nil {
		t.Fatal("New(negative cooldown) error = nil")
	}
	if _, err := New(&recordingSink{}, Options{MaxPending: -1}); err == nil {
		t.Fatal("New(negative max pending) error = nil")
	}
	if _, err := New(&recordingSink{}, Options{SummaryMaxLines: 4}); err == nil {
		t.Fatal("New(summary lines > 3) error = nil")
	}
	if _, err := New(&recordingSink{}, Options{SummaryMaxChars: -1}); err == nil {
		t.Fatal("New(negative summary chars) error = nil")
	}
}

func TestFirstNotificationPassesThroughUnchanged(t *testing.T) {
	clock := newTestClock(testBaseTime)
	sink := &recordingSink{}
	notifier := mustNewNotifier(t, sink, Options{
		Cooldown: time.Minute,
		Now:      clock.Now,
	})

	badge := 3
	ttl := 120
	original := makeNote(
		"devbox", "t1", "main-done", "done",
		"✅ 主 Agent 完成 · devbox", "任务完成", bark.LevelActive,
	)
	original.MessageID = "original-message-id"
	original.Audit.Timestamp = testBaseTime
	original.Audit.TriggerReason = "working_completed"
	original.Icon = "https://example.com/icon.png"
	original.URL = "https://example.com/task"
	original.Image = "https://example.com/image.png"
	original.Badge = &badge
	original.TTL = &ttl
	original.Volume = "10"
	original.Call = "1"
	original.AutoCopy = "copied"
	original.Copy = "copy"
	original.IsArchive = "1"
	original.Sound = "alarm"

	if err := notifier.Enqueue(original); err != nil {
		t.Fatalf("Enqueue() error = %v", err)
	}
	notes := sink.snapshot()
	if len(notes) != 1 {
		t.Fatalf("downstream notifications = %d, want 1", len(notes))
	}
	if !reflect.DeepEqual(notes[0], original) {
		t.Fatalf("single notification was rewritten:\ngot  %+v\nwant %+v", notes[0], original)
	}
}

func TestCooldownBuffersAndAggregatesAtBoundary(t *testing.T) {
	clock := newTestClock(testBaseTime)
	sink := &recordingSink{}
	notifier := mustNewNotifier(t, sink, Options{
		Cooldown: time.Minute,
		Now:      clock.Now,
	})

	first := makeNote(
		"devbox", "t1", "main-done", "done",
		"✅ 主 Agent 完成 · devbox", "任务完成", bark.LevelActive,
	)
	if err := notifier.Enqueue(first); err != nil {
		t.Fatalf("Enqueue(first) error = %v", err)
	}

	clock.Advance(58 * time.Second)
	blocked := makeNote(
		"devbox", "t2", "blocked", "blocked:permission",
		"⛔ 主 Agent 需要授权 · devbox", "请求访问 /etc", bark.LevelTimeSensitive,
	)
	blocked.Sound = "alarm"
	blocked.Call = "1"
	if err := notifier.Enqueue(blocked); err != nil {
		t.Fatalf("Enqueue(blocked) error = %v", err)
	}
	if got := sink.count(); got != 1 {
		t.Fatalf("downstream after buffered notification = %d, want 1", got)
	}

	clock.Advance(time.Second)
	pendingDone := makeNote(
		"devbox", "t1", "main-done", "done",
		"✅ 主 Agent 完成 · devbox", "任务完成", bark.LevelActive,
	)
	if err := notifier.Enqueue(pendingDone); err != nil {
		t.Fatalf("Enqueue(pendingDone) error = %v", err)
	}

	clock.Advance(time.Second)
	duplicate := makeNote(
		"devbox", "t1", "main-done", "done",
		"✅ 主 Agent 完成 · devbox", "任务完成", bark.LevelActive,
	)
	if err := notifier.Enqueue(duplicate); err != nil {
		t.Fatalf("Enqueue(trigger) error = %v", err)
	}

	notes := sink.snapshot()
	if len(notes) != 2 {
		t.Fatalf("downstream notifications = %d, want 2", len(notes))
	}
	if !reflect.DeepEqual(notes[0], first) {
		t.Fatal("first notification was modified")
	}
	agg := notes[1]
	if agg.Title != "⚠️ 静默期汇总（3 条） · devbox" {
		t.Errorf("Title = %q", agg.Title)
	}
	if agg.Subtitle != "终端: t2、t1" {
		t.Errorf("Subtitle = %q", agg.Subtitle)
	}
	wantBody := "⛔ 主 Agent 需要授权 · t2：请求访问 /etc\n" +
		"✅ 主 Agent 完成 · t1：任务完成（×2）"
	if agg.Body != wantBody {
		t.Errorf("Body = %q\nwant    %q", agg.Body, wantBody)
	}
	if agg.Level != bark.LevelTimeSensitive {
		t.Errorf("Level = %q, want timeSensitive", agg.Level)
	}
	if agg.Sound != "alarm" || agg.Call != "1" {
		t.Errorf("reminder attributes = sound %q call %q, want highest-level attributes", agg.Sound, agg.Call)
	}
	if agg.Group != "herdr-notice/devbox" {
		t.Errorf("Group = %q", agg.Group)
	}
	if agg.Audit == nil || agg.Audit.Machine != "devbox" || agg.Audit.Kind != "cooldown-batch" {
		t.Errorf("Audit = %+v", agg.Audit)
	}
	if agg.Audit == nil || !agg.Audit.Timestamp.Equal(testBaseTime.Add(time.Minute)) {
		t.Errorf("Audit.Timestamp = %v, want %v", agg.Audit.Timestamp, testBaseTime.Add(time.Minute))
	}
	if agg.MessageID == "" || agg.MessageID == first.MessageID {
		t.Errorf("MessageID = %q, want aggregate ID", agg.MessageID)
	}
}

func TestBoundary59SecondsStillBuffers(t *testing.T) {
	clock := newTestClock(testBaseTime)
	sink := &recordingSink{}
	notifier := mustNewNotifier(t, sink, Options{
		Cooldown: time.Minute,
		Now:      clock.Now,
	})

	if err := notifier.Enqueue(makeNote(
		"devbox", "t0", "main-done", "done", "✅ 主 Agent 完成 · devbox", "first", bark.LevelActive,
	)); err != nil {
		t.Fatal(err)
	}

	clock.Advance(59 * time.Second)
	if err := notifier.Enqueue(makeNote(
		"devbox", "t1", "error", "error", "❌ 主 Agent 出错 · devbox", "second", bark.LevelTimeSensitive,
	)); err != nil {
		t.Fatal(err)
	}
	clock.Advance(999 * time.Millisecond)
	if err := notifier.Enqueue(makeNote(
		"devbox", "t2", "error", "error", "❌ 主 Agent 出错 · devbox", "third", bark.LevelTimeSensitive,
	)); err != nil {
		t.Fatal(err)
	}
	if got := sink.count(); got != 1 {
		t.Fatalf("downstream before 60s = %d, want 1", got)
	}

	clock.Advance(time.Millisecond)
	if err := notifier.Enqueue(makeNote(
		"devbox", "t3", "main-done", "done", "✅ 主 Agent 完成 · devbox", "trigger", bark.LevelActive,
	)); err != nil {
		t.Fatal(err)
	}
	notes := sink.snapshot()
	if len(notes) != 2 {
		t.Fatalf("downstream at exactly 60s = %d, want 2", len(notes))
	}
	if notes[1].Title != "⚠️ 静默期汇总（3 条） · devbox" {
		t.Fatalf("Title = %q, want 3-message aggregate", notes[1].Title)
	}
}

func TestNoAutomaticFlushAfterCooldownExpires(t *testing.T) {
	clock := newTestClock(testBaseTime)
	sink := &recordingSink{}
	notifier := mustNewNotifier(t, sink, Options{
		Cooldown: time.Minute,
		Now:      clock.Now,
	})

	if err := notifier.Enqueue(makeNote(
		"devbox", "t1", "main-done", "done", "✅ 主 Agent 完成 · devbox", "first", bark.LevelActive,
	)); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Second)
	if err := notifier.Enqueue(makeNote(
		"devbox", "t2", "error", "error", "❌ 主 Agent 出错 · devbox", "buffered", bark.LevelTimeSensitive,
	)); err != nil {
		t.Fatal(err)
	}

	clock.Advance(10 * time.Minute)
	if got := sink.count(); got != 1 {
		t.Fatalf("downstream after idle expiry = %d, want 1 (no timer flush)", got)
	}

	if err := notifier.Enqueue(makeNote(
		"devbox", "t3", "main-done", "done", "✅ 主 Agent 完成 · devbox", "trigger", bark.LevelActive,
	)); err != nil {
		t.Fatal(err)
	}
	notes := sink.snapshot()
	if len(notes) != 2 {
		t.Fatalf("downstream after next trigger = %d, want 2", len(notes))
	}
	if notes[1].Title != "⚠️ 静默期汇总（2 条） · devbox" {
		t.Fatalf("Title = %q", notes[1].Title)
	}
}

func TestMultiMachineIsolation(t *testing.T) {
	clock := newTestClock(testBaseTime)
	sink := &recordingSink{}
	notifier := mustNewNotifier(t, sink, Options{
		Cooldown: time.Minute,
		Now:      clock.Now,
	})

	if err := notifier.Enqueue(makeNote(
		"devbox", "t1", "main-done", "done", "✅ 主 Agent 完成 · devbox", "devbox first", bark.LevelActive,
	)); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Second)
	if err := notifier.Enqueue(makeNote(
		"box", "box/t2", "main-done", "done", "✅ 主 Agent 完成 · box", "box first", bark.LevelActive,
	)); err != nil {
		t.Fatal(err)
	}
	if got := sink.count(); got != 2 {
		t.Fatalf("downstream after independent first sends = %d, want 2", got)
	}

	clock.Advance(time.Second)
	if err := notifier.Enqueue(makeNote(
		"devbox", "t3", "error", "error", "❌ 主 Agent 出错 · devbox", "devbox buffered", bark.LevelTimeSensitive,
	)); err != nil {
		t.Fatal(err)
	}
	if err := notifier.Enqueue(makeNote(
		"box", "box/t4", "error", "error", "❌ 主 Agent 出错 · box", "box buffered", bark.LevelTimeSensitive,
	)); err != nil {
		t.Fatal(err)
	}
	if got := sink.count(); got != 2 {
		t.Fatalf("downstream while both machines buffered = %d, want 2", got)
	}

	clock.Advance(58 * time.Second)
	if err := notifier.Enqueue(makeNote(
		"devbox", "t5", "main-done", "done", "✅ 主 Agent 完成 · devbox", "devbox trigger", bark.LevelActive,
	)); err != nil {
		t.Fatal(err)
	}
	notes := sink.snapshot()
	if len(notes) != 3 || notes[2].Title != "⚠️ 静默期汇总（2 条） · devbox" {
		t.Fatalf("devbox aggregate = %+v", notes[2:])
	}

	clock.Advance(time.Second)
	if err := notifier.Enqueue(makeNote(
		"box", "box/t6", "main-done", "done", "✅ 主 Agent 完成 · box", "box trigger", bark.LevelActive,
	)); err != nil {
		t.Fatal(err)
	}
	notes = sink.snapshot()
	if len(notes) != 4 || notes[3].Title != "⚠️ 静默期汇总（2 条） · box" {
		t.Fatalf("box aggregate = %+v", notes[3:])
	}
}

func TestPriorityPromotionAndReminderAttributes(t *testing.T) {
	clock := newTestClock(testBaseTime)
	sink := &recordingSink{}
	notifier := mustNewNotifier(t, sink, Options{
		Cooldown: time.Minute,
		Now:      clock.Now,
	})

	if err := notifier.Enqueue(makeNote(
		"devbox", "t0", "main-done", "done", "✅ 主 Agent 完成 · devbox", "first", bark.LevelActive,
	)); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Second)
	if err := notifier.Enqueue(makeNote(
		"devbox", "t1", "blocked", "blocked:permission",
		"⛔ 主 Agent 需要授权 · devbox", "older permission", bark.LevelActive,
	)); err != nil {
		t.Fatal(err)
	}

	badge := 7
	ttl := 300
	critical := makeNote(
		"devbox", "t1", "blocked", "blocked:permission",
		"⛔ 主 Agent 需要授权 · devbox", "权限请求升级", bark.LevelCritical,
	)
	critical.Sound = "critical-sound"
	critical.Call = "1"
	critical.Volume = "10"
	critical.Icon = "https://example.com/icon.png"
	critical.URL = "https://example.com/block"
	critical.Image = "https://example.com/image.png"
	critical.Badge = &badge
	critical.TTL = &ttl
	critical.AutoCopy = "copied"
	critical.Copy = "copy"
	critical.IsArchive = "1"
	clock.Advance(time.Second)
	if err := notifier.Enqueue(critical); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Second)
	if err := notifier.Enqueue(makeNote(
		"devbox", "t1", "blocked", "blocked:permission",
		"⛔ 主 Agent 需要授权 · devbox", "lower follow-up", bark.LevelActive,
	)); err != nil {
		t.Fatal(err)
	}

	clock.Advance(57 * time.Second)
	if err := notifier.Enqueue(makeNote(
		"devbox", "t2", "main-done", "done", "✅ 主 Agent 完成 · devbox", "trigger", bark.LevelActive,
	)); err != nil {
		t.Fatal(err)
	}

	notes := sink.snapshot()
	if len(notes) != 2 {
		t.Fatalf("downstream = %d, want 2", len(notes))
	}
	agg := notes[1]
	if agg.Level != bark.LevelCritical {
		t.Fatalf("Level = %q, want critical", agg.Level)
	}
	if agg.Title != "🚨 静默期汇总（4 条） · devbox" {
		t.Fatalf("Title = %q", agg.Title)
	}
	if agg.Sound != "critical-sound" || agg.Call != "1" || agg.Volume != "10" {
		t.Fatalf("attributes = %+v", agg)
	}
	if agg.Badge == nil || *agg.Badge != badge || agg.TTL == nil || *agg.TTL != ttl {
		t.Fatalf("Badge/TTL = %v/%v", agg.Badge, agg.TTL)
	}
	if agg.Icon != critical.Icon || agg.URL != critical.URL || agg.Image != critical.Image ||
		agg.AutoCopy != critical.AutoCopy || agg.Copy != critical.Copy || agg.IsArchive != critical.IsArchive {
		t.Fatalf("aggregate attributes not copied from critical notification: %+v", agg)
	}
	if !strings.Contains(agg.Body, "权限请求升级（×3）") {
		t.Fatalf("Body = %q, want folded critical content", agg.Body)
	}
}

func TestDuplicateFoldingUsesLatestContentAndCount(t *testing.T) {
	clock := newTestClock(testBaseTime)
	sink := &recordingSink{}
	notifier := mustNewNotifier(t, sink, Options{
		Cooldown: time.Minute,
		Now:      clock.Now,
	})

	if err := notifier.Enqueue(makeNote(
		"devbox", "t0", "main-done", "done", "✅ 主 Agent 完成 · devbox", "sent", bark.LevelActive,
	)); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 3; i++ {
		clock.Advance(time.Second)
		if err := notifier.Enqueue(makeNote(
			"devbox", "t1", "error", "error",
			"❌ 主 Agent 出错 · devbox", fmt.Sprintf("failure %d", i), bark.LevelTimeSensitive,
		)); err != nil {
			t.Fatal(err)
		}
	}
	clock.Advance(57 * time.Second)
	if err := notifier.Enqueue(makeNote(
		"devbox", "t2", "main-done", "done", "✅ 主 Agent 完成 · devbox", "trigger", bark.LevelActive,
	)); err != nil {
		t.Fatal(err)
	}

	notes := sink.snapshot()
	if len(notes) != 2 {
		t.Fatalf("downstream = %d, want 2", len(notes))
	}
	agg := notes[1]
	if agg.Title != "⚠️ 静默期汇总（4 条） · devbox" {
		t.Fatalf("Title = %q", agg.Title)
	}
	wantLine := "❌ 主 Agent 出错 · t1：failure 3（×3）"
	if !strings.Contains(agg.Body, wantLine) {
		t.Fatalf("Body = %q, want folded line %q", agg.Body, wantLine)
	}
	if strings.Contains(agg.Body, "failure 1") || strings.Contains(agg.Body, "failure 2") {
		t.Fatalf("Body kept older folded content: %q", agg.Body)
	}
}

func TestPendingCapRetainsHighestPriorityAndNewest(t *testing.T) {
	clock := newTestClock(testBaseTime)
	sink := &recordingSink{}
	notifier := mustNewNotifier(t, sink, Options{
		Cooldown:   time.Minute,
		MaxPending: 4,
		Now:        clock.Now,
	})

	if err := notifier.Enqueue(makeNote(
		"devbox", "t0", "main-done", "done", "✅ 主 Agent 完成 · devbox", "sent", bark.LevelActive,
	)); err != nil {
		t.Fatal(err)
	}

	type input struct {
		terminal string
		level    bark.Level
		title    string
	}
	inputs := []input{
		{"t1", bark.LevelPassive, "🔕 旧低优先级"},
		{"t2", bark.LevelActive, "🔔 较旧活跃"},
		{"t3", bark.LevelActive, "🔔 活跃中"},
		{"t4", bark.LevelActive, "🔔 新活跃"},
		{"t5", bark.LevelTimeSensitive, "⚠️ 高优先级一"},
		{"t6", bark.LevelActive, "🔔 最新活跃"},
		{"t7", bark.LevelTimeSensitive, "⚠️ 高优先级二"},
		{"t8", bark.LevelPassive, "🔕 新低优先级"},
	}
	for _, in := range inputs {
		clock.Advance(time.Second)
		if err := notifier.Enqueue(makeNote(
			"devbox", in.terminal, "error", "error",
			in.title+" · devbox", in.terminal+" body", in.level,
		)); err != nil {
			t.Fatal(err)
		}
	}

	state := notifier.stateFor("devbox")
	state.mu.Lock()
	entries := append([]pendingEntry(nil), state.pending.entries...)
	total := state.pending.total
	omitted := state.pending.omitted
	state.mu.Unlock()

	if len(entries) > 4 {
		t.Fatalf("pending entries = %d, want <= 4", len(entries))
	}
	if total != 8 {
		t.Fatalf("pending total = %d, want 8", total)
	}
	if omitted != 4 {
		t.Fatalf("pending omitted = %d, want 4", omitted)
	}
	retained := make(map[string]bool)
	for _, entry := range entries {
		retained[entry.terminal] = true
	}
	for _, want := range []string{"t4", "t5", "t6", "t7"} {
		if !retained[want] {
			t.Fatalf("retained terminals = %v, want %s kept", retained, want)
		}
	}
	for _, dropped := range []string{"t1", "t2", "t3", "t8"} {
		if retained[dropped] {
			t.Fatalf("retained terminals = %v, want %s evicted/dropped", retained, dropped)
		}
	}

	clock.Advance(60 * time.Second)
	if err := notifier.Enqueue(makeNote(
		"devbox", "t9", "main-done", "done", "✅ 主 Agent 完成 · devbox", "trigger", bark.LevelActive,
	)); err != nil {
		t.Fatal(err)
	}
	notes := sink.snapshot()
	if len(notes) != 2 {
		t.Fatalf("downstream = %d, want 2", len(notes))
	}
	agg := notes[1]
	if agg.Title != "⚠️ 静默期汇总（9 条） · devbox" {
		t.Fatalf("Title = %q", agg.Title)
	}
	for _, want := range []string{"⚠️ 高优先级二 · t7", "⚠️ 高优先级一 · t5", "…另有 7 条"} {
		if !strings.Contains(agg.Body, want) {
			t.Fatalf("Body = %q, want %q", agg.Body, want)
		}
	}
}

func TestDownstreamFailureRecovery(t *testing.T) {
	clock := newTestClock(testBaseTime)
	sink := &recordingSink{}
	notifier := mustNewNotifier(t, sink, Options{
		Cooldown: time.Minute,
		Now:      clock.Now,
	})

	sink.setFail(1, errors.New("queue full"))
	first := makeNote(
		"devbox", "t1", "main-done", "done", "✅ 主 Agent 完成 · devbox", "first", bark.LevelActive,
	)
	if err := notifier.Enqueue(first); err == nil {
		t.Fatal("Enqueue(first) error = nil, want failure")
	}
	if got := sink.count(); got != 0 {
		t.Fatalf("downstream after failure = %d, want 0", got)
	}

	clock.Advance(time.Second)
	if err := notifier.Enqueue(makeNote(
		"devbox", "t2", "error", "error", "❌ 主 Agent 出错 · devbox", "second", bark.LevelTimeSensitive,
	)); err != nil {
		t.Fatalf("Enqueue(retry) error = %v", err)
	}
	notes := sink.snapshot()
	if len(notes) != 1 {
		t.Fatalf("downstream after retry = %d, want 1", len(notes))
	}
	if notes[0].Title != "⚠️ 静默期汇总（2 条） · devbox" {
		t.Fatalf("retry Title = %q", notes[0].Title)
	}
	if !strings.Contains(notes[0].Body, "first") || !strings.Contains(notes[0].Body, "second") {
		t.Fatalf("retry Body = %q, want both failed and new messages", notes[0].Body)
	}

	clock.Advance(time.Second)
	if err := notifier.Enqueue(makeNote(
		"devbox", "t3", "error", "error", "❌ 主 Agent 出错 · devbox", "third", bark.LevelTimeSensitive,
	)); err != nil {
		t.Fatal(err)
	}
	sink.setFail(1, errors.New("queue full"))
	clock.Advance(59 * time.Second)
	if err := notifier.Enqueue(makeNote(
		"devbox", "t4", "error", "error", "❌ 主 Agent 出错 · devbox", "fourth", bark.LevelTimeSensitive,
	)); err == nil {
		t.Fatal("Enqueue(batch failure) error = nil, want failure")
	}
	if got := sink.count(); got != 1 {
		t.Fatalf("downstream after batch failure = %d, want 1", got)
	}

	clock.Advance(time.Second)
	if err := notifier.Enqueue(makeNote(
		"devbox", "t5", "main-done", "done", "✅ 主 Agent 完成 · devbox", "fifth", bark.LevelActive,
	)); err != nil {
		t.Fatalf("Enqueue(after batch failure) error = %v", err)
	}
	notes = sink.snapshot()
	if len(notes) != 2 {
		t.Fatalf("downstream after recovered batch = %d, want 2", len(notes))
	}
	if notes[1].Title != "⚠️ 静默期汇总（3 条） · devbox" {
		t.Fatalf("recovered aggregate Title = %q", notes[1].Title)
	}
	for _, want := range []string{"third", "fourth", "fifth"} {
		if !strings.Contains(notes[1].Body, want) {
			t.Fatalf("recovered Body = %q, want %q", notes[1].Body, want)
		}
	}

	clock.Advance(61 * time.Second)
	last := makeNote(
		"devbox", "t6", "main-done", "done", "✅ 主 Agent 完成 · devbox", "alone", bark.LevelActive,
	)
	if err := notifier.Enqueue(last); err != nil {
		t.Fatal(err)
	}
	notes = sink.snapshot()
	if len(notes) != 3 || !reflect.DeepEqual(notes[2], last) {
		t.Fatalf("fast-path after recovery = %+v", notes[2:])
	}
}

func TestStormCapBoundsMemoryUnderRepeatedFailures(t *testing.T) {
	clock := newTestClock(testBaseTime)
	sink := &recordingSink{}
	notifier := mustNewNotifier(t, sink, Options{
		Cooldown:   time.Minute,
		MaxPending: 4,
		Now:        clock.Now,
	})
	sink.setFail(10000, errors.New("queue full"))

	for i := 0; i < 200; i++ {
		_ = notifier.Enqueue(makeNote(
			"devbox", fmt.Sprintf("t%d", i), "error", "error",
			fmt.Sprintf("❌ 主 Agent 出错 · devbox"), fmt.Sprintf("failure %d", i), bark.LevelTimeSensitive,
		))
	}

	state := notifier.stateFor("devbox")
	state.mu.Lock()
	entryCount := len(state.pending.entries)
	total := state.pending.total
	omitted := state.pending.omitted
	state.mu.Unlock()

	if entryCount > 4 {
		t.Fatalf("pending entries = %d, want <= 4", entryCount)
	}
	if total != 200 {
		t.Fatalf("pending total = %d, want 200", total)
	}
	if omitted != 196 {
		t.Fatalf("pending omitted = %d, want 196", omitted)
	}

	sink.setFail(0, nil)
	if err := notifier.Enqueue(makeNote(
		"devbox", "trigger", "main-done", "done", "✅ 主 Agent 完成 · devbox", "trigger", bark.LevelActive,
	)); err != nil {
		t.Fatalf("Enqueue(recovery) error = %v", err)
	}
	notes := sink.snapshot()
	if len(notes) != 1 {
		t.Fatalf("downstream after recovery = %d, want 1", len(notes))
	}
	if notes[0].Title != "⚠️ 静默期汇总（201 条） · devbox" {
		t.Fatalf("Title = %q", notes[0].Title)
	}
	if !strings.Contains(notes[0].Body, "…另有 199 条") {
		t.Fatalf("Body = %q, want omitted count", notes[0].Body)
	}
}

func TestCooldownDisabledPassesThrough(t *testing.T) {
	sink := &recordingSink{}
	notifier := mustNewNotifier(t, sink, Options{Cooldown: 0})
	for i := 0; i < 5; i++ {
		n := makeNote(
			"devbox", "t1", "error", "error",
			"❌ 主 Agent 出错 · devbox", fmt.Sprintf("body %d", i), bark.LevelTimeSensitive,
		)
		if err := notifier.Enqueue(n); err != nil {
			t.Fatalf("Enqueue() error = %v", err)
		}
	}
	notes := sink.snapshot()
	if len(notes) != 5 {
		t.Fatalf("downstream = %d, want 5", len(notes))
	}

	wantErr := errors.New("downstream failure")
	sink.setFail(1, wantErr)
	if err := notifier.Enqueue(makeNote(
		"devbox", "t1", "error", "error", "❌ 主 Agent 出错 · devbox", "fail", bark.LevelTimeSensitive,
	)); !errors.Is(err, wantErr) {
		t.Fatalf("Enqueue() error = %v, want %v", err, wantErr)
	}
}

func TestAggregateTruncationRespectsRuneAndLineLimits(t *testing.T) {
	for _, maxLines := range []int{1, 2, 3} {
		t.Run(fmt.Sprintf("maxLines=%d", maxLines), func(t *testing.T) {
			clock := newTestClock(testBaseTime)
			sink := &recordingSink{}
			notifier := mustNewNotifier(t, sink, Options{
				Cooldown:        time.Minute,
				SummaryMaxLines: maxLines,
				SummaryMaxChars: 48,
				Now:             clock.Now,
			})

			if err := notifier.Enqueue(makeNote(
				"devbox", "t0", "main-done", "done", "✅ 主 Agent 完成 · devbox", "sent", bark.LevelActive,
			)); err != nil {
				t.Fatal(err)
			}
			longTerminal := "terminal-😀-名称-" + strings.Repeat("长", 20)
			for i := 1; i <= 5; i++ {
				clock.Advance(time.Second)
				body := fmt.Sprintf(
					"\x1b[31m第%d条\x1b[0m 😀 %s\x00",
					i,
					strings.Repeat("很长的中文内容", 10),
				)
				if err := notifier.Enqueue(makeNote(
					"devbox", fmt.Sprintf("%s-%d", longTerminal, i),
					"error", "error",
					fmt.Sprintf("❌ 主 Agent 出错 %d · devbox", i),
					body, bark.LevelTimeSensitive,
				)); err != nil {
					t.Fatal(err)
				}
			}
			clock.Advance(55 * time.Second)
			if err := notifier.Enqueue(makeNote(
				"devbox", "trigger", "main-done", "done",
				"✅ 主 Agent 完成 · devbox", "trigger", bark.LevelActive,
			)); err != nil {
				t.Fatal(err)
			}

			notes := sink.snapshot()
			if len(notes) != 2 {
				t.Fatalf("downstream = %d, want 2", len(notes))
			}
			agg := notes[1]
			if !utf8.ValidString(agg.Title) || !utf8.ValidString(agg.Subtitle) || !utf8.ValidString(agg.Body) {
				t.Fatal("aggregate contains invalid UTF-8")
			}
			if len([]rune(agg.Title)) > 100 {
				t.Fatalf("Title runes = %d, want <= 100", len([]rune(agg.Title)))
			}
			if len([]rune(agg.Subtitle)) > 120 {
				t.Fatalf("Subtitle runes = %d, want <= 120", len([]rune(agg.Subtitle)))
			}
			if len([]rune(agg.Body)) > 48 {
				t.Fatalf("Body runes = %d, want <= 48: %q", len([]rune(agg.Body)), agg.Body)
			}
			if lines := strings.Count(agg.Body, "\n") + 1; lines > maxLines {
				t.Fatalf("Body lines = %d, want <= %d: %q", lines, maxLines, agg.Body)
			}
			if strings.Contains(agg.Body, "\x1b") {
				t.Fatalf("Body contains ANSI escape: %q", agg.Body)
			}
			for _, r := range agg.Body {
				if r != '\n' && unicode.IsControl(r) {
					t.Fatalf("Body contains control rune %U: %q", r, agg.Body)
				}
			}
			if !strings.Contains(agg.Body, "…另有 ") {
				t.Fatalf("Body = %q, want omission footer", agg.Body)
			}
			if !strings.HasSuffix(agg.Title, " · devbox") {
				t.Fatalf("Title = %q, want device suffix preserved", agg.Title)
			}
		})
	}
}

func TestStructuredTimestampOrdersEntries(t *testing.T) {
	clock := newTestClock(testBaseTime)
	sink := &recordingSink{}
	notifier := mustNewNotifier(t, sink, Options{
		Cooldown: time.Minute,
		Now:      clock.Now,
	})

	if err := notifier.Enqueue(makeNote(
		"devbox", "t0", "main-done", "done", "✅ 主 Agent 完成 · devbox", "sent", bark.LevelActive,
	)); err != nil {
		t.Fatal(err)
	}

	older := makeNote(
		"devbox", "t1", "error", "error", "❌ 主 Agent 出错 · devbox", "older", bark.LevelTimeSensitive,
	)
	older.Audit.Timestamp = testBaseTime.Add(10 * time.Second)
	newer := makeNote(
		"devbox", "t2", "error", "error", "❌ 主 Agent 出错 · devbox", "newer", bark.LevelTimeSensitive,
	)
	newer.Audit.Timestamp = testBaseTime.Add(30 * time.Second)

	clock.Advance(5 * time.Second)
	if err := notifier.Enqueue(older); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Second)
	if err := notifier.Enqueue(newer); err != nil {
		t.Fatal(err)
	}
	clock.Advance(55 * time.Second)
	if err := notifier.Enqueue(makeNote(
		"devbox", "t3", "main-done", "done", "✅ 主 Agent 完成 · devbox", "trigger", bark.LevelActive,
	)); err != nil {
		t.Fatal(err)
	}

	notes := sink.snapshot()
	if len(notes) != 2 {
		t.Fatalf("downstream = %d, want 2", len(notes))
	}
	body := notes[1].Body
	if strings.Index(body, "t2") > strings.Index(body, "t1") {
		t.Fatalf("Body = %q, want newer Audit.Timestamp entry first", body)
	}
}

func TestMachineFallbackFromNotificationMetadata(t *testing.T) {
	t.Run("default machine", func(t *testing.T) {
		clock := newTestClock(testBaseTime)
		sink := &recordingSink{}
		notifier := mustNewNotifier(t, sink, Options{
			Cooldown:       time.Minute,
			DefaultMachine: "fallback-host",
			Now:            clock.Now,
		})
		if err := notifier.Enqueue(bark.Notification{
			Title: "🔔 状态更新 · fallback-host",
			Body:  "first",
			Level: bark.LevelActive,
		}); err != nil {
			t.Fatal(err)
		}
		clock.Advance(time.Second)
		if err := notifier.Enqueue(bark.Notification{
			Title: "🔔 状态更新 · fallback-host",
			Body:  "second",
			Level: bark.LevelActive,
		}); err != nil {
			t.Fatal(err)
		}
		clock.Advance(59 * time.Second)
		if err := notifier.Enqueue(bark.Notification{
			Title: "🔔 状态更新 · fallback-host",
			Body:  "trigger",
			Level: bark.LevelActive,
		}); err != nil {
			t.Fatal(err)
		}
		notes := sink.snapshot()
		if len(notes) != 2 {
			t.Fatalf("downstream = %d, want 2", len(notes))
		}
		if notes[1].Title != "🔔 静默期汇总（2 条） · fallback-host" {
			t.Fatalf("Title = %q", notes[1].Title)
		}
		if notes[1].Audit == nil || notes[1].Audit.Machine != "fallback-host" {
			t.Fatalf("Audit = %+v", notes[1].Audit)
		}
	})

	t.Run("unknown host", func(t *testing.T) {
		clock := newTestClock(testBaseTime)
		sink := &recordingSink{}
		notifier := mustNewNotifier(t, sink, Options{
			Cooldown: time.Minute,
			Now:      clock.Now,
		})
		for i := 0; i < 2; i++ {
			if err := notifier.Enqueue(bark.Notification{
				Title: "状态更新",
				Body:  fmt.Sprintf("body %d", i),
				Level: bark.LevelActive,
			}); err != nil {
				t.Fatal(err)
			}
			clock.Advance(time.Second)
		}
		clock.Advance(58 * time.Second)
		if err := notifier.Enqueue(bark.Notification{
			Title: "状态更新",
			Body:  "trigger",
			Level: bark.LevelActive,
		}); err != nil {
			t.Fatal(err)
		}
		notes := sink.snapshot()
		if len(notes) != 2 || !strings.HasSuffix(notes[1].Title, " · "+UnknownHost) {
			t.Fatalf("aggregate = %+v", notes[1:])
		}
	})
}

func TestConcurrentSameMachineBoundarySendsOnce(t *testing.T) {
	clock := newTestClock(testBaseTime)
	sink := &recordingSink{}
	notifier := mustNewNotifier(t, sink, Options{
		Cooldown: time.Minute,
		Now:      clock.Now,
	})

	if err := notifier.Enqueue(makeNote(
		"devbox", "t0", "main-done", "done", "✅ 主 Agent 完成 · devbox", "sent", bark.LevelActive,
	)); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Second)
	if err := notifier.Enqueue(makeNote(
		"devbox", "t1", "error", "error", "❌ 主 Agent 出错 · devbox", "buffered", bark.LevelTimeSensitive,
	)); err != nil {
		t.Fatal(err)
	}
	clock.Advance(59 * time.Second)

	const workers = 20
	start := make(chan struct{})
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			errs <- notifier.Enqueue(makeNote(
				"devbox", fmt.Sprintf("c%d", i), "error", "error",
				"❌ 主 Agent 出错 · devbox", fmt.Sprintf("concurrent %d", i), bark.LevelTimeSensitive,
			))
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Enqueue() error = %v", err)
		}
	}

	notes := sink.snapshot()
	if len(notes) != 2 {
		t.Fatalf("downstream after concurrent boundary = %d, want 2", len(notes))
	}
	if notes[1].Title != "⚠️ 静默期汇总（2 条） · devbox" {
		t.Fatalf("aggregate Title = %q", notes[1].Title)
	}

	state := notifier.stateFor("devbox")
	state.mu.Lock()
	pendingTotal := state.pending.total
	state.mu.Unlock()
	if pendingTotal != workers-1 {
		t.Fatalf("pending total after concurrent boundary = %d, want %d", pendingTotal, workers-1)
	}

	clock.Advance(time.Minute)
	if err := notifier.Enqueue(makeNote(
		"devbox", "last", "main-done", "done", "✅ 主 Agent 完成 · devbox", "trigger", bark.LevelActive,
	)); err != nil {
		t.Fatal(err)
	}
	notes = sink.snapshot()
	if len(notes) != 3 || notes[2].Title != "⚠️ 静默期汇总（20 条） · devbox" {
		t.Fatalf("second aggregate = %+v", notes[2:])
	}
}

type blockingSink struct {
	entered chan string
	release chan struct{}
	mu      sync.Mutex
	notes   []bark.Notification
}

func (s *blockingSink) Enqueue(n bark.Notification) error {
	machine := ""
	if n.Audit != nil {
		machine = n.Audit.Machine
	}
	if machine == "slow" {
		s.entered <- machine
		<-s.release
	}
	s.mu.Lock()
	s.notes = append(s.notes, n)
	s.mu.Unlock()
	return nil
}

func (s *blockingSink) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.notes)
}

func TestDifferentMachinesDoNotBlockEachOther(t *testing.T) {
	clock := newTestClock(testBaseTime)
	sink := &blockingSink{
		entered: make(chan string, 1),
		release: make(chan struct{}),
	}
	notifier := mustNewNotifier(t, sink, Options{
		Cooldown: time.Minute,
		Now:      clock.Now,
	})

	slowDone := make(chan error, 1)
	go func() {
		slowDone <- notifier.Enqueue(makeNote(
			"slow", "t1", "main-done", "done", "✅ 主 Agent 完成 · slow", "slow", bark.LevelActive,
		))
	}()
	select {
	case <-sink.entered:
	case <-time.After(time.Second):
		t.Fatal("slow machine did not enter downstream Enqueue")
	}

	fastDone := make(chan error, 1)
	go func() {
		fastDone <- notifier.Enqueue(makeNote(
			"fast", "t2", "main-done", "done", "✅ 主 Agent 完成 · fast", "fast", bark.LevelActive,
		))
	}()
	select {
	case err := <-fastDone:
		if err != nil {
			t.Fatalf("fast Enqueue() error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("fast machine was blocked by slow machine")
	}

	close(sink.release)
	select {
	case err := <-slowDone:
		if err != nil {
			t.Fatalf("slow Enqueue() error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("slow Enqueue() did not finish")
	}
	if got := sink.count(); got != 2 {
		t.Fatalf("downstream notes = %d, want 2", got)
	}
}
