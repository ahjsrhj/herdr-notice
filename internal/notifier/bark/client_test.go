package bark

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func testNotification(title string, level Level) Notification {
	return Notification{
		Title:    title,
		Subtitle: "subtitle",
		Body:     "body",
		Group:    "herdr-notice/devbox",
		Level:    level,
		Sound:    "default",
		Icon:     "https://example.com/icon.png",
		URL:      "https://example.com/terminal",
	}
}

func newTestClient(t *testing.T, endpoints []Endpoint, opts Options) *Client {
	t.Helper()
	if opts.Logger == nil {
		opts.Logger = discardLogger()
	}
	if opts.Timeout == 0 {
		opts.Timeout = time.Second
	}
	if opts.MaxAttempts == 0 {
		opts.MaxAttempts = 1
	}
	if opts.InitialBackoff == 0 {
		opts.InitialBackoff = time.Millisecond
	}
	if opts.MaxBackoff == 0 {
		opts.MaxBackoff = 10 * time.Millisecond
	}
	opts.NoJitter = true
	client, err := NewClient(endpoints, opts)
	if err != nil {
		t.Fatalf("NewClient() error = %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = client.Shutdown(ctx)
	})
	return client
}

func TestNotifyPostsBarkPayload(t *testing.T) {
	var (
		mu       sync.Mutex
		requests int
		payload  map[string]any
		path     string
		method   string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		requests++
		path = r.URL.Path
		method = r.Method
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("Content-Type = %q, want application/json", ct)
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode payload: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"code":200,"message":"success"}`)
	}))
	defer server.Close()

	endpoint := Endpoint{
		Name:      "primary",
		Server:    server.URL + "/bark/",
		DeviceKey: "device-key-1",
		Enabled:   true,
	}
	client := newTestClient(t, []Endpoint{endpoint}, Options{})
	badge := 3
	ttl := 60
	n := testNotification("✅ 主 Agent 完成 · devbox", LevelActive)
	n.Badge = &badge
	n.TTL = &ttl

	if err := client.Notify(context.Background(), n); err != nil {
		t.Fatalf("Notify() error = %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if requests != 1 {
		t.Fatalf("requests = %d, want 1", requests)
	}
	if method != http.MethodPost || path != "/bark/push" {
		t.Fatalf("request = %s %s, want POST /bark/push", method, path)
	}
	want := map[string]any{
		"device_key": "device-key-1",
		"title":      "✅ 主 Agent 完成 · devbox",
		"subtitle":   "subtitle",
		"body":       "body",
		"group":      "herdr-notice/devbox",
		"level":      "active",
		"sound":      "default",
		"icon":       "https://example.com/icon.png",
		"url":        "https://example.com/terminal",
		"badge":      float64(3),
		"ttl":        float64(60),
	}
	for key, wantValue := range want {
		if got := payload[key]; got != wantValue {
			t.Errorf("payload[%q] = %#v, want %#v", key, got, wantValue)
		}
	}
}

func TestNotificationJSONIncludesEmptySound(t *testing.T) {
	n := testNotification("title", LevelActive)
	n.Sound = ""
	data, err := json.Marshal(pushPayload{DeviceKey: "key", Notification: n})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	value, ok := got["sound"]
	if !ok {
		t.Fatalf("payload missing sound field: %s", data)
	}
	if value != "" {
		t.Fatalf("sound = %#v, want empty string", value)
	}
	if _, ok := got["message_id"]; ok {
		t.Fatalf("internal message id leaked into payload: %s", data)
	}
}

func TestNotifyMultipleEndpointsConcurrent(t *testing.T) {
	successCh := make(chan struct{})
	releaseFailure := make(chan struct{})
	var (
		successOnce sync.Once
		successHits atomic.Int32
		failureHits atomic.Int32
	)

	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		failureHits.Add(1)
		<-releaseFailure
		http.Error(w, "down", http.StatusInternalServerError)
	}))
	defer failing.Close()

	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		successHits.Add(1)
		successOnce.Do(func() { close(successCh) })
		w.WriteHeader(http.StatusOK)
	}))
	defer healthy.Close()

	client := newTestClient(t, []Endpoint{
		{Name: "failing", Server: failing.URL, DeviceKey: "key-failing", Enabled: true},
		{Name: "healthy", Server: healthy.URL, DeviceKey: "key-healthy", Enabled: true},
	}, Options{
		EndpointMode:   EndpointsConcurrent,
		MaxAttempts:    1,
		InitialBackoff: time.Millisecond,
		MaxBackoff:     2 * time.Millisecond,
	})

	done := make(chan error, 1)
	go func() {
		done <- client.Notify(context.Background(), testNotification("multi", LevelTimeSensitive))
	}()

	select {
	case <-successCh:
	case <-time.After(500 * time.Millisecond):
		close(releaseFailure)
		t.Fatal("healthy endpoint was blocked by the failing endpoint")
	}
	close(releaseFailure)

	err := <-done
	if err == nil {
		t.Fatal("Notify() error = nil, want failing endpoint error")
	}
	if !strings.Contains(err.Error(), "failing") {
		t.Fatalf("error %q does not name failing endpoint", err)
	}
	for _, secret := range []string{"key-failing", "key-healthy", "/push"} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error %q leaked %q", err, secret)
		}
	}
	if successHits.Load() != 1 {
		t.Fatalf("healthy hits = %d, want 1", successHits.Load())
	}
	if failureHits.Load() != 1 {
		t.Fatalf("failing hits = %d, want 1", failureHits.Load())
	}
}

func TestSequentialEndpointsStillAttemptAll(t *testing.T) {
	var healthyHits atomic.Int32
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad", http.StatusBadRequest)
	}))
	defer failing.Close()
	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		healthyHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer healthy.Close()

	client := newTestClient(t, []Endpoint{
		{Name: "failing", Server: failing.URL, DeviceKey: "key-1", Enabled: true},
		{Name: "healthy", Server: healthy.URL, DeviceKey: "key-2", Enabled: true},
	}, Options{EndpointMode: EndpointsSequential, MaxAttempts: 3})

	err := client.Notify(context.Background(), testNotification("seq", LevelActive))
	if err == nil {
		t.Fatal("Notify() error = nil, want error from failing endpoint")
	}
	if healthyHits.Load() != 1 {
		t.Fatalf("healthy hits = %d, want 1", healthyHits.Load())
	}
}

func TestRetryRecovery(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		if n < 3 {
			http.Error(w, "temporary", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := newTestClient(t, []Endpoint{
		{Name: "primary", Server: server.URL, DeviceKey: "key", Enabled: true},
	}, Options{
		MaxAttempts:    4,
		InitialBackoff: 5 * time.Millisecond,
		MaxBackoff:     20 * time.Millisecond,
	})

	if err := client.Notify(context.Background(), testNotification("retry", LevelActive)); err != nil {
		t.Fatalf("Notify() error = %v", err)
	}
	if hits.Load() != 3 {
		t.Fatalf("hits = %d, want 3", hits.Load())
	}
}

func TestPermanent4xxIsNotRetried(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "bad request", http.StatusBadRequest)
	}))
	defer server.Close()

	client := newTestClient(t, []Endpoint{
		{Name: "primary", Server: server.URL, DeviceKey: "key", Enabled: true},
	}, Options{MaxAttempts: 5, InitialBackoff: time.Millisecond, MaxBackoff: time.Millisecond})

	if err := client.Notify(context.Background(), testNotification("permanent", LevelActive)); err == nil {
		t.Fatal("Notify() error = nil, want permanent error")
	}
	if hits.Load() != 1 {
		t.Fatalf("hits = %d, want 1", hits.Load())
	}
}

func TestTimeoutAbortsRequestAndRetries(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	defer server.Close()

	client := newTestClient(t, []Endpoint{
		{Name: "primary", Server: server.URL, DeviceKey: "key", Enabled: true},
	}, Options{
		Timeout:        30 * time.Millisecond,
		MaxAttempts:    2,
		InitialBackoff: 5 * time.Millisecond,
		MaxBackoff:     10 * time.Millisecond,
	})

	start := time.Now()
	err := client.Notify(context.Background(), testNotification("timeout", LevelActive))
	if err == nil {
		t.Fatal("Notify() error = nil, want timeout error")
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("timeout took %v, want < 500ms", elapsed)
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("error = %q, want timeout", err)
	}
	if hits.Load() != 2 {
		t.Fatalf("hits = %d, want 2", hits.Load())
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/push", http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()

	client := newTestClient(t, []Endpoint{
		{Name: "primary", Server: redirector.URL, DeviceKey: "key", Enabled: true},
	}, Options{MaxAttempts: 1})

	if err := client.Notify(context.Background(), testNotification("redirect", LevelActive)); err == nil {
		t.Fatal("Notify() error = nil, want redirect failure")
	}
	if targetHits.Load() != 0 {
		t.Fatalf("redirect target hits = %d, want 0", targetHits.Load())
	}
}

func TestBoundedQueueEvictsLowerPriority(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var (
		startedOnce sync.Once
		releaseOnce sync.Once
		mu          sync.Mutex
		titles      []string
	)
	releaseAll := func() {
		releaseOnce.Do(func() { close(release) })
	}
	defer releaseAll()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		title, _ := payload["title"].(string)
		startedOnce.Do(func() { close(started) })
		if title == "in-flight" {
			<-release
		}
		mu.Lock()
		titles = append(titles, title)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := newTestClient(t, []Endpoint{
		{Name: "primary", Server: server.URL, DeviceKey: "key", Enabled: true},
	}, Options{
		Workers:       1,
		QueueCapacity: 2,
		MaxAttempts:   1,
	})

	mustEnqueue := func(title string, level Level) {
		t.Helper()
		if err := client.Enqueue(testNotification(title, level)); err != nil {
			t.Fatalf("Enqueue(%q) error = %v", title, err)
		}
	}
	mustEnqueue("in-flight", LevelActive)
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("worker did not start first notification")
	}
	mustEnqueue("queued-old", LevelActive)
	mustEnqueue("queued-keep", LevelActive)
	mustEnqueue("urgent-new", LevelTimeSensitive)
	if got := client.QueueLen(); got != 2 {
		t.Fatalf("QueueLen() = %d, want 2", got)
	}
	releaseAll()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := client.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown() error = %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(titles) != 3 {
		t.Fatalf("delivered titles = %v, want 3", titles)
	}
	seen := make(map[string]bool, len(titles))
	for _, title := range titles {
		seen[title] = true
	}
	if seen["queued-old"] {
		t.Fatalf("oldest active message was not evicted: %v", titles)
	}
	if !seen["in-flight"] || !seen["queued-keep"] || !seen["urgent-new"] {
		t.Fatalf("missing expected messages: %v", titles)
	}
	if titles[1] != "urgent-new" {
		t.Fatalf("urgent message was not prioritized: %v", titles)
	}
}

func TestQueueFullDropsIncomingLowPriority(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var startedOnce sync.Once
	var releaseOnce sync.Once
	releaseAll := func() {
		releaseOnce.Do(func() { close(release) })
	}
	defer releaseAll()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		startedOnce.Do(func() { close(started) })
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := newTestClient(t, []Endpoint{
		{Name: "primary", Server: server.URL, DeviceKey: "key", Enabled: true},
	}, Options{Workers: 1, QueueCapacity: 1, MaxAttempts: 1})

	if err := client.Enqueue(testNotification("in-flight", LevelTimeSensitive)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("worker did not start")
	}
	if err := client.Enqueue(testNotification("urgent-queued", LevelTimeSensitive)); err != nil {
		t.Fatal(err)
	}
	err := client.Enqueue(testNotification("active-dropped", LevelActive))
	if !errors.Is(err, ErrQueueFull) {
		t.Fatalf("Enqueue(active) error = %v, want ErrQueueFull", err)
	}
	releaseAll()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := client.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown() error = %v", err)
	}
}

func TestGracefulShutdownDrainsQueue(t *testing.T) {
	var (
		mu        sync.Mutex
		delivered []string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		title, _ := payload["title"].(string)
		time.Sleep(10 * time.Millisecond)
		mu.Lock()
		delivered = append(delivered, title)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := newTestClient(t, []Endpoint{
		{Name: "primary", Server: server.URL, DeviceKey: "key", Enabled: true},
	}, Options{Workers: 1, QueueCapacity: 10, MaxAttempts: 1})

	for i := 0; i < 3; i++ {
		if err := client.Enqueue(testNotification(fmt.Sprintf("msg-%d", i), LevelActive)); err != nil {
			t.Fatalf("Enqueue(%d) error = %v", i, err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := client.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown() error = %v", err)
	}
	if err := client.Enqueue(testNotification("after-close", LevelActive)); !errors.Is(err, ErrClosed) {
		t.Fatalf("Enqueue after shutdown error = %v, want ErrClosed", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(delivered) != 3 {
		t.Fatalf("delivered = %v, want 3 messages", delivered)
	}
}

func TestShutdownDeadlineCancelsInFlightRequest(t *testing.T) {
	started := make(chan struct{})
	var startedOnce sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		startedOnce.Do(func() { close(started) })
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer server.Close()

	client := newTestClient(t, []Endpoint{
		{Name: "primary", Server: server.URL, DeviceKey: "key", Enabled: true},
	}, Options{Workers: 1, QueueCapacity: 2, MaxAttempts: 3, Timeout: 2 * time.Second})

	if err := client.Enqueue(testNotification("slow", LevelTimeSensitive)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("request did not start")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	err := client.Shutdown(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Shutdown() error = %v, want context.DeadlineExceeded", err)
	}
}

func TestValidationErrorsDoNotLeakSecrets(t *testing.T) {
	_, err := NewClient([]Endpoint{
		{Name: "primary", Server: "https://example.com", DeviceKey: "https://api.day.app/SECRETKEY", Enabled: true},
	}, Options{})
	if err == nil {
		t.Fatal("NewClient() error = nil")
	}
	if strings.Contains(err.Error(), "SECRETKEY") || strings.Contains(err.Error(), "/push") {
		t.Fatalf("error leaked sensitive value: %v", err)
	}

	_, err = NewClient([]Endpoint{
		{Name: "primary", Server: "ftp://example.com", DeviceKey: "key", Enabled: true},
	}, Options{})
	if err == nil || strings.Contains(err.Error(), "key") && strings.Contains(err.Error(), "device_key") {
		t.Fatalf("unexpected server validation error: %v", err)
	}
}

func TestEndpointPushURLPreservesPrefix(t *testing.T) {
	tests := []struct {
		server string
		want   string
	}{
		{server: "https://api.day.app", want: "https://api.day.app/push"},
		{server: "https://api.day.app/", want: "https://api.day.app/push"},
		{server: "https://bark.example.com/bark/", want: "https://bark.example.com/bark/push"},
		{server: "http://localhost:8080/prefix", want: "http://localhost:8080/prefix/push"},
	}
	for _, tt := range tests {
		got, err := endpointPushURL(tt.server)
		if err != nil {
			t.Fatalf("endpointPushURL(%q) error = %v", tt.server, err)
		}
		if got != tt.want {
			t.Fatalf("endpointPushURL(%q) = %q, want %q", tt.server, got, tt.want)
		}
	}
}

func TestBackoffSequence(t *testing.T) {
	client, err := NewClient([]Endpoint{
		{Name: "primary", Server: "https://api.day.app", DeviceKey: "key", Enabled: true},
	}, Options{
		InitialBackoff: 10 * time.Millisecond,
		MaxBackoff:     25 * time.Millisecond,
		NoJitter:       true,
		Logger:         discardLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = client.Shutdown(ctx)
	}()
	want := []time.Duration{10, 20, 25, 25, 25}
	for i, wantDelay := range want {
		got := client.backoff(i + 1)
		if got != wantDelay*time.Millisecond {
			t.Errorf("backoff(%d) = %v, want %v", i+1, got, wantDelay*time.Millisecond)
		}
	}
}

func TestNoBackoffDisablesRetryDelay(t *testing.T) {
	client, err := NewClient([]Endpoint{
		{Name: "primary", Server: "https://api.day.app", DeviceKey: "key", Enabled: true},
	}, Options{
		NoBackoff: true,
		Logger:    discardLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = client.Shutdown(ctx)
	}()
	if got := client.backoff(3); got != 0 {
		t.Fatalf("backoff with NoBackoff = %v, want 0", got)
	}
}

func TestParseRetryAfter(t *testing.T) {
	if got := parseRetryAfter("2"); got != 2*time.Second {
		t.Fatalf("parseRetryAfter(2) = %v, want 2s", got)
	}
	if got := parseRetryAfter("invalid"); got != 0 {
		t.Fatalf("parseRetryAfter(invalid) = %v, want 0", got)
	}
	future := time.Now().Add(2 * time.Second).UTC().Format(http.TimeFormat)
	if got := parseRetryAfter(future); got <= 0 || got > 3*time.Second {
		t.Fatalf("parseRetryAfter(future) = %v, want between 0 and 3s", got)
	}
	past := time.Now().Add(-time.Minute).UTC().Format(http.TimeFormat)
	if got := parseRetryAfter(past); got != 0 {
		t.Fatalf("parseRetryAfter(past) = %v, want 0", got)
	}
}

func TestNotifyValidatesNotification(t *testing.T) {
	client := newTestClient(t, []Endpoint{
		{Name: "primary", Server: "https://api.day.app", DeviceKey: "key", Enabled: true},
	}, Options{})
	for _, n := range []Notification{
		{Title: "", Body: "body", Level: LevelActive},
		{Title: "title", Body: "", Level: LevelActive},
		{Title: "title", Body: "body", Level: "bogus"},
	} {
		if err := client.Notify(context.Background(), n); err == nil {
			t.Fatalf("Notify(%+v) error = nil", n)
		}
	}
}
