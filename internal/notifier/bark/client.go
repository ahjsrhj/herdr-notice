package bark

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var (
	ErrClosed    = errors.New("bark: notifier is closed")
	ErrQueueFull = errors.New("bark: queue is full")
)

type EndpointDeliveryMode int

const (
	EndpointsConcurrent EndpointDeliveryMode = iota
	EndpointsSequential
)

type Notifier interface {
	Enqueue(n Notification) error
	Notify(ctx context.Context, n Notification) error
	Shutdown(ctx context.Context) error
}

type Options struct {
	Timeout        time.Duration // default 10s
	QueueCapacity  int           // default 256
	MaxAttempts    int           // default 8
	InitialBackoff time.Duration // default 1s
	MaxBackoff     time.Duration // default 60s
	Workers        int           // default 4
	EndpointMode   EndpointDeliveryMode
	Jitter         float64 // default 0.2 when neither Jitter nor NoJitter is set
	NoJitter       bool
	NoBackoff      bool // disables retry delay (maps initial_backoff_seconds = 0)
	Rand           *rand.Rand
	Logger         *slog.Logger
	HTTPClient     *http.Client
}

type queuedNotification struct {
	id       string
	message  Notification
	priority priority
}

type Client struct {
	endpoints  []Endpoint
	enabled    []Endpoint
	opts       Options
	httpClient *http.Client
	logger     *slog.Logger
	rand       *rand.Rand
	randMu     sync.Mutex

	mu        sync.Mutex
	queue     []queuedNotification
	closed    bool
	notifyCh  chan struct{}
	closedCh  chan struct{}
	closeOnce sync.Once

	runCtx context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	done   chan struct{}

	nextID atomic.Uint64
}

// NewClient builds a Bark client with a bounded queue and worker pool.
func NewClient(endpoints []Endpoint, opts Options) (*Client, error) {
	normalized, err := normalizeOptions(opts)
	if err != nil {
		return nil, err
	}
	if err := validateEndpoints(endpoints); err != nil {
		return nil, err
	}

	enabled := make([]Endpoint, 0, len(endpoints))
	for _, ep := range endpoints {
		if ep.Enabled {
			enabled = append(enabled, ep)
		}
	}
	runCtx, cancel := context.WithCancel(context.Background())
	c := &Client{
		endpoints:  append([]Endpoint(nil), endpoints...),
		enabled:    enabled,
		opts:       normalized,
		httpClient: normalized.HTTPClient,
		logger:     normalized.Logger,
		rand:       normalized.Rand,
		notifyCh:   make(chan struct{}, 1),
		closedCh:   make(chan struct{}),
		runCtx:     runCtx,
		cancel:     cancel,
		done:       make(chan struct{}),
	}
	c.opts.HTTPClient = nil

	for i := 0; i < c.opts.Workers; i++ {
		c.wg.Add(1)
		go c.worker()
	}
	go func() {
		c.wg.Wait()
		close(c.done)
	}()
	return c, nil
}

func normalizeOptions(opts Options) (Options, error) {
	if opts.Timeout < 0 {
		return Options{}, errors.New("bark: timeout must not be negative")
	}
	if opts.Timeout == 0 {
		opts.Timeout = 10 * time.Second
	}
	if opts.QueueCapacity < 0 {
		return Options{}, errors.New("bark: queue capacity must not be negative")
	}
	if opts.QueueCapacity == 0 {
		opts.QueueCapacity = 256
	}
	if opts.MaxAttempts < 0 {
		return Options{}, errors.New("bark: max attempts must not be negative")
	}
	if opts.MaxAttempts == 0 {
		opts.MaxAttempts = 8
	}
	if opts.InitialBackoff < 0 {
		return Options{}, errors.New("bark: initial backoff must not be negative")
	}
	if opts.MaxBackoff < 0 {
		return Options{}, errors.New("bark: max backoff must not be negative")
	}
	if opts.NoBackoff {
		opts.InitialBackoff = 0
		opts.MaxBackoff = 0
	} else {
		if opts.InitialBackoff == 0 {
			opts.InitialBackoff = time.Second
		}
		if opts.MaxBackoff == 0 {
			opts.MaxBackoff = 60 * time.Second
		}
		if opts.MaxBackoff < opts.InitialBackoff {
			return Options{}, errors.New("bark: max backoff must be greater than or equal to initial backoff")
		}
	}
	if opts.Workers < 0 {
		return Options{}, errors.New("bark: workers must not be negative")
	}
	if opts.Workers == 0 {
		opts.Workers = 4
	}
	if opts.EndpointMode != EndpointsConcurrent && opts.EndpointMode != EndpointsSequential {
		return Options{}, errors.New("bark: invalid endpoint delivery mode")
	}
	if opts.Jitter < 0 || opts.Jitter > 1 {
		return Options{}, errors.New("bark: jitter must be between 0 and 1")
	}
	if opts.NoJitter {
		opts.Jitter = 0
	} else if opts.Jitter == 0 {
		opts.Jitter = 0.2
	}
	if opts.Rand == nil {
		opts.Rand = rand.New(rand.NewSource(time.Now().UnixNano()))
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{}
	} else {
		cloned := *opts.HTTPClient
		opts.HTTPClient = &cloned
	}
	if opts.HTTPClient.Timeout <= 0 {
		opts.HTTPClient.Timeout = opts.Timeout
	}
	if opts.HTTPClient.CheckRedirect == nil {
		opts.HTTPClient.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
	} else {
		original := opts.HTTPClient.CheckRedirect
		opts.HTTPClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			if len(via) > 0 && !sameOrigin(req.URL, via[0].URL) {
				return http.ErrUseLastResponse
			}
			return original(req, via)
		}
	}
	return opts, nil
}

func sameOrigin(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Host, b.Host)
}

// Enqueue adds a notification without blocking. When the bounded queue is
// full, lower-priority messages are evicted first. If the incoming message
// cannot be accepted, ErrQueueFull is returned.
func (c *Client) Enqueue(n Notification) error {
	normalized, err := n.normalize()
	if err != nil {
		return err
	}
	if normalized.MessageID == "" {
		normalized.MessageID = c.newMessageID()
	}
	incoming := queuedNotification{
		id:       normalized.MessageID,
		message:  normalized,
		priority: priorityFor(normalized.Level),
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ErrClosed
	}
	if len(c.queue) < c.opts.QueueCapacity {
		c.queue = append(c.queue, incoming)
		c.mu.Unlock()
		c.signal()
		return nil
	}

	evicted, accepted := c.makeRoomLocked(incoming.priority)
	if accepted {
		c.queue = append(c.queue, incoming)
	}
	remaining := len(c.queue)
	c.mu.Unlock()

	if evicted != nil {
		c.logger.Warn("bark queue full; evicted older notification",
			"dropped_id", evicted.id,
			"dropped_level", evicted.message.Level,
			"incoming_id", incoming.id,
			"incoming_level", incoming.message.Level,
			"queue_len", remaining,
			"capacity", c.opts.QueueCapacity,
		)
	}
	if !accepted {
		c.logger.Warn("bark queue full; dropped incoming notification",
			"dropped_id", incoming.id,
			"dropped_level", incoming.message.Level,
			"queue_len", remaining,
			"capacity", c.opts.QueueCapacity,
		)
		return ErrQueueFull
	}
	c.signal()
	return nil
}

func (c *Client) makeRoomLocked(incoming priority) (*queuedNotification, bool) {
	for i := range c.queue {
		if c.queue[i].priority < incoming {
			evicted := c.queue[i]
			c.queue = append(c.queue[:i], c.queue[i+1:]...)
			return &evicted, true
		}
	}
	for i := range c.queue {
		if c.queue[i].priority == incoming {
			evicted := c.queue[i]
			c.queue = append(c.queue[:i], c.queue[i+1:]...)
			return &evicted, true
		}
	}
	return nil, false
}

// Notify sends synchronously to every enabled endpoint, independently applying
// retry and timeout policy. It does not use the bounded queue.
func (c *Client) Notify(ctx context.Context, n Notification) error {
	if ctx == nil {
		ctx = context.Background()
	}
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return ErrClosed
	}

	normalized, err := n.normalize()
	if err != nil {
		return err
	}
	if normalized.MessageID == "" {
		normalized.MessageID = c.newMessageID()
	}
	return c.deliverToEndpoints(ctx, normalized)
}

// Shutdown stops accepting new work and drains the queue. If ctx expires
// first, in-flight retries and queued work are canceled and ctx.Err() is
// returned.
func (c *Client) Shutdown(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.closed = true
		c.mu.Unlock()
		close(c.closedCh)
		c.signal()
	})

	select {
	case <-c.done:
		c.cancel()
		return nil
	case <-ctx.Done():
		c.mu.Lock()
		remaining := len(c.queue)
		c.mu.Unlock()
		c.cancel()
		<-c.done
		if remaining > 0 {
			c.logger.Warn("bark shutdown deadline exceeded; dropped queued notifications", "remaining", remaining)
		}
		return ctx.Err()
	}
}

// QueueLen returns the number of notifications waiting for a worker.
func (c *Client) QueueLen() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.queue)
}

func (c *Client) signal() {
	select {
	case c.notifyCh <- struct{}{}:
	default:
	}
}

func (c *Client) newMessageID() string {
	return fmt.Sprintf("bark-%d", c.nextID.Add(1))
}

func (c *Client) worker() {
	defer c.wg.Done()
	for {
		item, ok := c.pop()
		if ok {
			if err := c.deliverToEndpoints(c.runCtx, item.message); err != nil {
				if !errors.Is(err, context.Canceled) {
					c.logger.Warn("bark notification failed",
						"message_id", item.id,
						"level", item.message.Level,
						"error", err.Error(),
					)
				}
			}
			continue
		}

		c.mu.Lock()
		closed := c.closed
		c.mu.Unlock()
		if closed {
			return
		}

		select {
		case <-c.notifyCh:
		case <-c.closedCh:
		case <-c.runCtx.Done():
			return
		}
	}
}

func (c *Client) pop() (queuedNotification, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.queue) == 0 {
		return queuedNotification{}, false
	}
	best := 0
	for i := 1; i < len(c.queue); i++ {
		if c.queue[i].priority > c.queue[best].priority {
			best = i
		}
	}
	item := c.queue[best]
	c.queue = append(c.queue[:best], c.queue[best+1:]...)
	return item, true
}

func (c *Client) deliverToEndpoints(ctx context.Context, n Notification) error {
	if len(c.enabled) == 0 {
		err := errors.New("bark: no enabled endpoints")
		c.logDeliveryAudit(n, err)
		return err
	}
	results := make([]error, len(c.enabled))
	if c.opts.EndpointMode == EndpointsSequential {
		for i, ep := range c.enabled {
			results[i] = c.deliverEndpointWithLog(ctx, ep, n)
		}
	} else {
		var wg sync.WaitGroup
		for i, ep := range c.enabled {
			wg.Add(1)
			go func(i int, ep Endpoint) {
				defer wg.Done()
				results[i] = c.deliverEndpointWithLog(ctx, ep, n)
			}(i, ep)
		}
		wg.Wait()
	}
	err := errors.Join(results...)
	c.logDeliveryAudit(n, err)
	return err
}

func (c *Client) logDeliveryAudit(n Notification, err error) {
	result := "sent"
	if err != nil {
		result = "failed"
	}
	attrs := []any{
		"message_id", n.MessageID,
		"title", n.Title,
		"level", n.Level,
		"result", result,
	}
	if audit := n.Audit; audit != nil {
		attrs = append(attrs,
			"terminal", audit.Terminal,
			"machine", audit.Machine,
			"kind", audit.Kind,
			"state", audit.State,
			"silent_age", audit.SilentAge.String(),
			"last_activity_age", audit.LastActivityAge.String(),
			"trigger_reason", audit.TriggerReason,
		)
		if !audit.Timestamp.IsZero() {
			attrs = append(attrs, "timestamp", audit.Timestamp.Format(time.RFC3339Nano))
		}
	}
	c.logger.Info("notification delivery audit", attrs...)
}

func (c *Client) deliverEndpointWithLog(ctx context.Context, ep Endpoint, n Notification) error {
	attempts, err := c.deliverEndpoint(ctx, ep, n)
	if err != nil {
		return err
	}
	c.logger.Debug("bark notification delivered",
		"endpoint", ep.Name,
		"message_id", n.MessageID,
		"level", n.Level,
		"attempts", attempts,
	)
	return nil
}

func (c *Client) deliverEndpoint(ctx context.Context, ep Endpoint, n Notification) (int, error) {
	pushURL, err := endpointPushURL(ep.Server)
	if err != nil {
		return 0, fmt.Errorf("bark: endpoint %q: %s", ep.Name, err.Error())
	}
	payload, err := json.Marshal(pushPayload{DeviceKey: ep.DeviceKey, Notification: n})
	if err != nil {
		return 0, fmt.Errorf("bark: endpoint %q: encode payload: %w", ep.Name, err)
	}

	attempts := 0
	for {
		if err := ctx.Err(); err != nil {
			return attempts, fmt.Errorf("bark: endpoint %q: %w", ep.Name, err)
		}
		attempts++
		retryable, retryAfter, err := c.postOnce(ctx, pushURL, payload)
		if err == nil {
			return attempts, nil
		}
		if !retryable || attempts >= c.opts.MaxAttempts {
			return attempts, fmt.Errorf("bark: endpoint %q: %s (after %d attempt(s))", ep.Name, err.Error(), attempts)
		}

		delay := c.backoff(attempts)
		if retryAfter > delay {
			delay = retryAfter
		}
		if delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return attempts, fmt.Errorf("bark: endpoint %q: %w", ep.Name, ctx.Err())
			case <-timer.C:
			}
		}
	}
}

func (c *Client) postOnce(ctx context.Context, pushURL string, payload []byte) (bool, time.Duration, error) {
	attemptCtx, cancel := context.WithTimeout(ctx, c.opts.Timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(attemptCtx, http.MethodPost, pushURL, bytes.NewReader(payload))
	if err != nil {
		return false, 0, errors.New("invalid HTTP request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return false, 0, ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(attemptCtx.Err(), context.DeadlineExceeded) {
			return true, 0, errors.New("request timed out")
		}
		return true, 0, errors.New("network error")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return false, 0, nil
	}

	err = fmt.Errorf("HTTP status %d", resp.StatusCode)
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable {
		return true, parseRetryAfter(resp.Header.Get("Retry-After")), err
	}
	if resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode >= 500 {
		return true, 0, err
	}
	return false, 0, err
}

func (c *Client) backoff(attempt int) time.Duration {
	if c.opts.InitialBackoff <= 0 || c.opts.MaxBackoff <= 0 {
		return 0
	}
	delay := c.opts.InitialBackoff
	for i := 1; i < attempt; i++ {
		if delay >= c.opts.MaxBackoff/2 {
			delay = c.opts.MaxBackoff
			break
		}
		delay *= 2
	}
	if delay > c.opts.MaxBackoff {
		delay = c.opts.MaxBackoff
	}
	if c.opts.Jitter > 0 && delay > 0 {
		c.randMu.Lock()
		f := c.rand.Float64()
		c.randMu.Unlock()
		factor := 1 - c.opts.Jitter + 2*c.opts.Jitter*f
		delay = time.Duration(float64(delay) * factor)
		if delay > c.opts.MaxBackoff {
			delay = c.opts.MaxBackoff
		}
	}
	return delay
}

func parseRetryAfter(value string) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if seconds, err := strconv.Atoi(value); err == nil {
		if seconds > 0 {
			if int64(seconds) > int64((24*time.Hour)/time.Second) {
				return 24 * time.Hour
			}
			return time.Duration(seconds) * time.Second
		}
		return 0
	}
	if when, err := http.ParseTime(value); err == nil {
		if d := time.Until(when); d > 0 {
			if d > 24*time.Hour {
				return 24 * time.Hour
			}
			return d
		}
	}
	return 0
}
