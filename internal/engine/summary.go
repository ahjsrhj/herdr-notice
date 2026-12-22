package engine

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/herdr/herdr-notice/internal/notifier/bark"
)

type summaryJob struct {
	ctx       context.Context
	candidate notificationCandidate
}

// summaryPool provides a bounded, priority-aware async screen-summary worker
// pool. Submitting a job never waits for hc read.
type summaryPool struct {
	ctx    context.Context
	cancel context.CancelFunc

	reader   ScreenReader
	notifier Notifier
	logger   *slog.Logger
	timeout  time.Duration
	maxLines int
	maxChars int
	capacity int
	wake     chan struct{}
	mu       sync.Mutex
	closed   bool
	urgent   []summaryJob
	normal   []summaryJob
	wg       sync.WaitGroup
}

func newSummaryPool(
	parent context.Context,
	workers int,
	capacity int,
	reader ScreenReader,
	notifier Notifier,
	logger *slog.Logger,
	timeout time.Duration,
	maxLines int,
	maxChars int,
) *summaryPool {
	if parent == nil {
		parent = context.Background()
	}
	if workers <= 0 {
		workers = 4
	}
	if capacity < workers {
		capacity = workers
	}
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	if logger == nil {
		logger = slog.Default()
	}
	ctx, cancel := context.WithCancel(parent)
	p := &summaryPool{
		ctx:      ctx,
		cancel:   cancel,
		reader:   reader,
		notifier: notifier,
		logger:   logger,
		timeout:  timeout,
		maxLines: maxLines,
		maxChars: maxChars,
		capacity: capacity,
		wake:     make(chan struct{}, 1),
	}
	for i := 0; i < workers; i++ {
		p.wg.Add(1)
		go p.worker()
	}
	return p
}

func (p *summaryPool) submit(ctx context.Context, candidate notificationCandidate) bool {
	if ctx == nil {
		ctx = context.Background()
	}
	p.mu.Lock()
	if p.closed || len(p.urgent)+len(p.normal) >= p.capacity {
		p.mu.Unlock()
		return false
	}
	job := summaryJob{ctx: ctx, candidate: candidate}
	if candidate.urgent {
		p.urgent = append(p.urgent, job)
	} else {
		p.normal = append(p.normal, job)
	}
	p.mu.Unlock()

	select {
	case p.wake <- struct{}{}:
	default:
	}
	return true
}

func (p *summaryPool) pop() (summaryJob, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.urgent) > 0 {
		job := p.urgent[0]
		p.urgent = p.urgent[1:]
		return job, true
	}
	if len(p.normal) > 0 {
		job := p.normal[0]
		p.normal = p.normal[1:]
		return job, true
	}
	return summaryJob{}, false
}

func (p *summaryPool) worker() {
	defer p.wg.Done()
	for {
		if p.ctx.Err() != nil {
			return
		}
		job, ok := p.pop()
		if !ok {
			select {
			case <-p.ctx.Done():
				return
			case <-p.wake:
				continue
			}
		}
		p.process(job)
	}
}

func (p *summaryPool) process(job summaryJob) {
	n := job.candidate.notification
	if job.candidate.needSummary && p.reader != nil {
		text, err := readSummary(p.ctx, job.ctx, p.timeout, p.reader, job.candidate.terminalKey)
		if err != nil {
			p.logger.Debug("screen summary read failed",
				"terminal", job.candidate.terminalKey,
				"error", err.Error(),
			)
		} else if summary := sanitizeSummary(text, p.maxLines, p.maxChars); summary != "" {
			n.Body = summary
		}
	}
	p.enqueue(n, job.candidate.terminalKey)
}

func (p *summaryPool) enqueue(n bark.Notification, terminal string) {
	if p.notifier == nil {
		return
	}
	if err := p.notifier.Enqueue(n); err != nil {
		logNotificationAudit(p.logger, n, "failed")
		p.logger.Warn("notification enqueue failed after screen summary",
			"terminal", terminal,
			"level", n.Level,
			"error", err.Error(),
		)
	}
}

func readSummary(
	poolCtx context.Context,
	jobCtx context.Context,
	timeout time.Duration,
	reader ScreenReader,
	terminal string,
) (string, error) {
	if jobCtx == nil {
		jobCtx = context.Background()
	}
	base, cancel := context.WithCancel(jobCtx)
	stop := context.AfterFunc(poolCtx, cancel)
	defer func() {
		stop()
		cancel()
	}()

	readCtx, cancelTimeout := context.WithTimeout(base, timeout)
	defer cancelTimeout()
	return reader.ReadScreenSummary(readCtx, terminal)
}

func (p *summaryPool) close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	p.mu.Unlock()
	p.cancel()
	p.wg.Wait()

	// A canceled screen read still produces a useful fallback notification.
	// Drain jobs that never reached a worker before shutdown as well.
	p.mu.Lock()
	queued := make([]summaryJob, 0, len(p.urgent)+len(p.normal))
	queued = append(queued, p.urgent...)
	queued = append(queued, p.normal...)
	p.urgent = nil
	p.normal = nil
	p.mu.Unlock()
	for _, job := range queued {
		p.enqueue(job.candidate.notification, job.candidate.terminalKey)
	}
}
