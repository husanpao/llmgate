package admit

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("等待条件超时")
}

func TestConcurrencyAcquireBusy(t *testing.T) {
	c := NewConcurrencyLimiter(8, time.Second)
	if !c.Acquire("c", 1) {
		t.Fatal("首个名额应立即可用")
	}
	if c.Acquire("c", 1) {
		t.Fatal("名额已满时应返回 busy")
	}
	if n := c.Inflight("c"); n != 1 {
		t.Fatalf("在途 = %d，期望 1", n)
	}
	c.Release("c")
	if n := c.Inflight("c"); n != 0 {
		t.Fatalf("释放后在途 = %d，期望 0", n)
	}
	// 无持有者时释放是幂等的
	c.Release("c")
	if n := c.Inflight("c"); n != 0 {
		t.Fatalf("重复释放后在途 = %d，期望 0", n)
	}
}

func TestConcurrencyQueueFIFO(t *testing.T) {
	c := NewConcurrencyLimiter(8, 2*time.Second)
	ctx := context.Background()
	if out := c.Wait(ctx, "c", 1, nil); out != WaitGranted {
		t.Fatalf("首个请求 = %s，期望 granted", out)
	}

	var mu sync.Mutex
	var order []int
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if out := c.Wait(ctx, "c", 1, nil); out == WaitGranted {
				mu.Lock()
				order = append(order, i)
				mu.Unlock()
				c.Release("c")
			}
		}(i)
		waitFor(t, func() bool { return c.Queued("c") == i+1 })
	}

	c.Release("c")
	wg.Wait()
	if !reflect.DeepEqual(order, []int{0, 1, 2}) {
		t.Fatalf("授予顺序 = %v，期望 FIFO [0 1 2]", order)
	}
	if n := c.Inflight("c"); n != 0 {
		t.Fatalf("结束后在途 = %d，期望 0", n)
	}
	if n := c.Queued("c"); n != 0 {
		t.Fatalf("结束后排队 = %d，期望 0", n)
	}
}

func TestConcurrencyTimeout(t *testing.T) {
	c := NewConcurrencyLimiter(8, 50*time.Millisecond)
	if !c.Acquire("c", 1) {
		t.Fatal("占用失败")
	}
	start := time.Now()
	out := c.Wait(context.Background(), "c", 1, nil)
	elapsed := time.Since(start)
	if out != WaitTimeout {
		t.Fatalf("结果 = %s，期望 timeout", out)
	}
	if elapsed < 45*time.Millisecond || elapsed > time.Second {
		t.Fatalf("等待 %v，期望约 50ms", elapsed)
	}
	if n := c.Queued("c"); n != 0 {
		t.Fatalf("超时后排队 = %d，期望 0", n)
	}
	c.Release("c")
}

func TestConcurrencyQueueFull(t *testing.T) {
	c := NewConcurrencyLimiter(1, time.Second)
	if !c.Acquire("c", 1) {
		t.Fatal("占用失败")
	}
	done := make(chan WaitOutcome, 1)
	go func() { done <- c.Wait(context.Background(), "c", 1, nil) }()
	waitFor(t, func() bool { return c.Queued("c") == 1 })

	start := time.Now()
	out := c.Wait(context.Background(), "c", 1, nil)
	if out != WaitFull {
		t.Fatalf("结果 = %s，期望 full", out)
	}
	if time.Since(start) > 100*time.Millisecond {
		t.Fatal("队列已满时应立即返回，不应等待")
	}

	c.Release("c")
	if got := <-done; got != WaitGranted {
		t.Fatalf("排队者 = %s，期望 granted", got)
	}
	c.Release("c")
}

func TestConcurrencyClientClosed(t *testing.T) {
	c := NewConcurrencyLimiter(8, time.Second)
	if !c.Acquire("c", 1) {
		t.Fatal("占用失败")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan WaitOutcome, 1)
	go func() { done <- c.Wait(ctx, "c", 1, nil) }()
	waitFor(t, func() bool { return c.Queued("c") == 1 })

	cancel()
	if got := <-done; got != WaitClientClosed {
		t.Fatalf("结果 = %s，期望 client_closed", got)
	}
	waitFor(t, func() bool { return c.Queued("c") == 0 })
	c.Release("c")
}

func TestConcurrencyIdleCloses(t *testing.T) {
	c := NewConcurrencyLimiter(8, time.Second)
	if !c.Acquire("c", 1) {
		t.Fatal("占用失败")
	}
	out := c.Wait(context.Background(), "c", 1, func() error { return errors.New("client gone") })
	if out != WaitClientClosed {
		t.Fatalf("结果 = %s，期望 client_closed", out)
	}
	if n := c.Queued("c"); n != 0 {
		t.Fatalf("退出后排队 = %d，期望 0", n)
	}
	c.Release("c")
}

func TestConcurrencyAcquireNoJumpQueue(t *testing.T) {
	c := NewConcurrencyLimiter(8, time.Second)
	if !c.Acquire("c", 1) {
		t.Fatal("占用失败")
	}
	done := make(chan WaitOutcome, 1)
	go func() { done <- c.Wait(context.Background(), "c", 1, nil) }()
	waitFor(t, func() bool { return c.Queued("c") == 1 })

	// lg_conc:acquire/2 要求队列为空，否则返回 busy（不插队）
	if c.Acquire("c", 2) {
		t.Fatal("队列非空时 acquire 应返回 busy")
	}
	c.Release("c")
	if got := <-done; got != WaitGranted {
		t.Fatalf("排队者 = %s，期望 granted", got)
	}
	c.Release("c")
}

// 端到端：max_concurrency=2 时，10 个并发请求全部成功且同时在途不超过 2。
func TestLimiterConcurrencyCap(t *testing.T) {
	clk := newFakeClock(testBase)
	l := New(Options{Clock: clk, QueueWait: 5 * time.Second})
	tgt := Target{CredentialID: "c", UpstreamModel: "m", MaxConcurrency: 2}

	var wg sync.WaitGroup
	var maxSeen int64
	var granted int64
	errs := make(chan *Rejection, 10)
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			g, rej := l.Admit(context.Background(), &Request{KeyID: "k", Target: tgt})
			if rej != nil {
				errs <- rej
				return
			}
			atomic.AddInt64(&granted, 1)
			updateMax(&maxSeen, int64(l.Inflight("c")))
			time.Sleep(2 * time.Millisecond)
			g.Release(0)
		}()
	}
	wg.Wait()
	close(errs)
	for rej := range errs {
		t.Fatalf("不应被拒绝: %v", rej)
	}
	if granted != 10 {
		t.Fatalf("成功 = %d，期望 10", granted)
	}
	if maxSeen > 2 {
		t.Fatalf("同时在途峰值 = %d，超过上限 2", maxSeen)
	}
	if n := l.Inflight("c"); n != 0 {
		t.Fatalf("结束后在途 = %d，期望 0", n)
	}
}

func updateMax(p *int64, v int64) {
	for {
		old := atomic.LoadInt64(p)
		if v <= old || atomic.CompareAndSwapInt64(p, old, v) {
			return
		}
	}
}
