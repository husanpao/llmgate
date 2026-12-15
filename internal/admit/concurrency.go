package admit

import (
	"context"
	"sync"
	"time"
)

// WaitOutcome 是排队等待名额的结果。
type WaitOutcome uint8

const (
	// WaitGranted 拿到名额（立即或排队后）。
	WaitGranted WaitOutcome = iota + 1
	// WaitTimeout 排队超时（queue_wait_ms）。
	WaitTimeout
	// WaitFull 队列已满（queue_limit）。
	WaitFull
	// WaitClientClosed 等待期间客户端断开（idle 回调返回错误或 ctx 取消）。
	WaitClientClosed
)

// String 便于日志。
func (o WaitOutcome) String() string {
	switch o {
	case WaitGranted:
		return "granted"
	case WaitTimeout:
		return "timeout"
	case WaitFull:
		return "full"
	case WaitClientClosed:
		return "client_closed"
	default:
		return "unknown"
	}
}

// ConcurrencyLimiter 管理凭证级 max_concurrency 与 FIFO 排队，对应 lg_conc。
//
// 与 Erlang 的差异：Erlang 监视占用者进程与排队者进程，进程退出自动归还 / 出队；
// Go 版由调用方保证 Grant.Release 与 ctx 取消，见 ALIGNMENT.md。
type ConcurrencyLimiter struct {
	mu         sync.Mutex
	states     map[string]*concState
	queueLimit int
	queueWait  time.Duration
}

type concState struct {
	inflight int
	queue    []*concWaiter
}

type concWaiter struct {
	ready   chan struct{}
	cred    string
	max     int
	granted bool
	queued  bool
}

// NewConcurrencyLimiter 创建凭证并发限制器。
// queueLimit <= 0 时按 Erlang 默认 32；queueWait <= 0 时按 30s（lg_config 的 queue_limit / queue_wait_ms）。
func NewConcurrencyLimiter(queueLimit int, queueWait time.Duration) *ConcurrencyLimiter {
	if queueLimit <= 0 {
		queueLimit = 32
	}
	if queueWait <= 0 {
		queueWait = 30 * time.Second
	}
	return &ConcurrencyLimiter{queueLimit: queueLimit, queueWait: queueWait}
}

// Acquire 立即占用一个名额，不排队：ok | busy（lg_conc:acquire/2）。
// 队列非空时不插队（对应 inflight(C) < Max andalso queue_len(C) =:= 0）。
func (c *ConcurrencyLimiter) Acquire(credentialID string, max int) bool {
	if max <= 0 {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.stateLocked(credentialID)
	if st.inflight < max && len(st.queue) == 0 {
		st.inflight++
		return true
	}
	return false
}

// Wait 排队等待一个名额，对应 lg_conc:wait/4：
//   - 队列为空且有名额：立即授予；
//   - 队列非空且已达 queue_limit：返回 WaitFull；
//   - 否则入队，最多等待 queueWait（或 ctx 结束）。
//
// idle 在等待期间每 250ms 调用一次（流式保活）；返回非 nil 表示客户端已断开。
func (c *ConcurrencyLimiter) Wait(ctx context.Context, credentialID string, max int, idle func() error) WaitOutcome {
	if max <= 0 {
		return WaitGranted
	}
	if ctx == nil {
		ctx = context.Background()
	}

	c.mu.Lock()
	st := c.stateLocked(credentialID)
	if len(st.queue) == 0 && st.inflight < max {
		st.inflight++
		c.mu.Unlock()
		return WaitGranted
	}
	if len(st.queue) >= c.queueLimit {
		// 与 Erlang 相同：queue_limit 只在队列非空时判定
		c.mu.Unlock()
		return WaitFull
	}
	w := &concWaiter{ready: make(chan struct{}), cred: credentialID, max: max, queued: true}
	st.queue = append(st.queue, w)
	c.mu.Unlock()

	timer := time.NewTimer(c.queueWait)
	defer timer.Stop()

	var tick *time.Ticker
	var idleC <-chan time.Time
	if idle != nil {
		tick = time.NewTicker(250 * time.Millisecond)
		idleC = tick.C
		defer tick.Stop()
	}

	for {
		select {
		case <-w.ready:
			return WaitGranted
		case <-ctx.Done():
			if c.cancel(w) {
				c.Release(credentialID)
			}
			return WaitClientClosed
		case <-timer.C:
			if c.cancel(w) {
				// 取消前恰好被授予：名额归调用方所有（lg_conc:await_grant/5 的 granted 分支）
				return WaitGranted
			}
			return WaitTimeout
		case <-idleC:
			if err := idle(); err != nil {
				if c.cancel(w) {
					c.Release(credentialID)
				}
				return WaitClientClosed
			}
		}
	}
}

// Release 归还一个名额并把空位按 FIFO 交给队首。
func (c *ConcurrencyLimiter) Release(credentialID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.states[credentialID]
	if st == nil {
		return
	}
	if st.inflight > 0 {
		st.inflight--
	}
	c.drainLocked(st)
}

// Inflight 返回在途请求数（指标 / 测试用）。
func (c *ConcurrencyLimiter) Inflight(credentialID string) int {
	c.mu.Lock()
	n := 0
	if st := c.states[credentialID]; st != nil {
		n = st.inflight
	}
	c.mu.Unlock()
	return n
}

// Queued 返回排队数（指标 / 测试用）。
func (c *ConcurrencyLimiter) Queued(credentialID string) int {
	c.mu.Lock()
	n := 0
	if st := c.states[credentialID]; st != nil {
		n = len(st.queue)
	}
	c.mu.Unlock()
	return n
}

func (c *ConcurrencyLimiter) stateLocked(credentialID string) *concState {
	if c.states == nil {
		c.states = make(map[string]*concState)
	}
	st := c.states[credentialID]
	if st == nil {
		st = &concState{}
		c.states[credentialID] = st
	}
	return st
}

func (c *ConcurrencyLimiter) drainLocked(st *concState) {
	for len(st.queue) > 0 && st.inflight < st.queue[0].max {
		w := st.queue[0]
		st.queue[0] = nil
		st.queue = st.queue[1:]
		w.queued = false
		w.granted = true
		st.inflight++
		close(w.ready)
	}
	if len(st.queue) == 0 {
		st.queue = nil
	}
}

func (c *ConcurrencyLimiter) cancel(w *concWaiter) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if w.granted {
		return true
	}
	if !w.queued {
		return false
	}
	st := c.states[w.cred]
	if st == nil {
		w.queued = false
		return false
	}
	for i, q := range st.queue {
		if q == w {
			st.queue = append(st.queue[:i], st.queue[i+1:]...)
			break
		}
	}
	w.queued = false
	if len(st.queue) == 0 {
		st.queue = nil
	}
	return false
}
