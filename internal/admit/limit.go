package admit

import "sync"

// Limit 是一条限额配置，对应 #lg_limit{}。字段 0 表示未配置（Erlang 的 undefined）。
type Limit struct {
	Scope       LimitScope
	RPM         int // 每分钟请求数
	TPM         int // 每分钟 token 数（输入 + 输出）
	MaxParallel int // 同时进行的请求数
}

// limitTicket 是限额阶段占用的凭据，Release 时按实际用量回补。
type limitTicket struct {
	minute int64
	est    int
	limits []Limit // 引用调用方 / Provider 的切片，生命周期内不可修改
	slotN  int
	slots  [4]LimitScope // 最多 3 条限额（key / route / key_route），固定数组避免热路径分配
}

// slotTable 精确维护 max_parallel 槽位（对应 ETS lg_limiter_slots）。
//
// 与 Erlang 的差异：Erlang 由 gen_server 监视请求进程，进程退出自动归还；
// Go 无法感知 goroutine 被放弃，调用方必须保证 Grant.Release 被执行（见 ALIGNMENT.md）。
type slotTable struct {
	mu     sync.Mutex
	counts map[LimitScope]int
}

// take 占用全部 max_parallel 槽位，成功时把占用的作用域写入 dst 并返回数量。
//
// 契约：LimitProvider 最多返回 3 条限额，因此 dst 容量足够；
// 违反契约（>4 条并发限额）时按并发已满处理（失败关闭，不泄漏槽位）。
func (s *slotTable) take(limits []Limit, dst *[4]LimitScope) (int, *LimitScope) {
	need := 0
	for i := range limits {
		if limits[i].MaxParallel > 0 {
			need++
		}
	}
	if need == 0 {
		return 0, nil
	}
	if need > len(dst) {
		scope := limits[0].Scope
		return 0, &scope
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.counts == nil {
		s.counts = make(map[LimitScope]int)
	}
	n := 0
	for i := range limits {
		lim := &limits[i]
		if lim.MaxParallel <= 0 {
			continue
		}
		if s.counts[lim.Scope] >= lim.MaxParallel {
			// 任一作用域满：已占的槽位全部回滚（lg_limiter:take_slots/2 的 free/1）
			for j := 0; j < n; j++ {
				s.dec(dst[j])
			}
			scope := lim.Scope
			return 0, &scope
		}
		s.counts[lim.Scope]++
		dst[n] = lim.Scope
		n++
	}
	return n, nil
}

func (s *slotTable) free(held []LimitScope) {
	if len(held) == 0 {
		return
	}
	s.mu.Lock()
	for _, sc := range held {
		s.dec(sc)
	}
	s.mu.Unlock()
}

// dec 必须在持有 s.mu 时调用。保留空 map，避免每个请求重新分配。
func (s *slotTable) dec(sc LimitScope) {
	if n := s.counts[sc]; n <= 1 {
		delete(s.counts, sc)
	} else {
		s.counts[sc] = n - 1
	}
}

// parallel 返回槽位占用数（测试 / 指标用）。
func (s *slotTable) parallel(sc LimitScope) int {
	s.mu.Lock()
	n := s.counts[sc]
	s.mu.Unlock()
	return n
}

// acquireLimits 对应 lg_limiter:acquire/2：
// 先检查全部 RPM / TPM（此时不计数），再占全部 max_parallel 槽位（失败整体回滚），
// 全部通过后才计数。
//
// 与 Erlang 的差异（有意收紧）：Erlang 的检查与计数不在同一原子步内，并发下允许少量超出；
// 这里把同一请求涉及的作用域按固定顺序加条带锁，RPM / TPM 也不会超限（见 ALIGNMENT.md）。
func (l *Limiter) acquireLimits(limits []Limit, est int, nowMS int64) (limitTicket, *Rejection) {
	ticket := limitTicket{minute: minuteOf(nowMS), est: est, limits: limits}
	if len(limits) == 0 {
		return ticket, nil
	}

	ids, n := l.lockRates(limits)
	defer l.unlockRates(ids, n)

	for i := range limits {
		lim := &limits[i]
		if lim.RPM > 0 {
			if windowValue(l.counters, lim.Scope, BucketRPM, nowMS)+1 > float64(lim.RPM) {
				return ticket, rateLimitedRejection(ReasonRPM, lim.Scope, retryToNextMinute(nowMS))
			}
		}
		if lim.TPM > 0 {
			cur := windowValue(l.counters, lim.Scope, BucketTPM, nowMS)
			// 单个请求估算就超过 TPM 且窗口为空时放行，避免永远无法调用。
			if !(cur+float64(est) <= float64(lim.TPM) || cur < 1) {
				return ticket, rateLimitedRejection(ReasonTPM, lim.Scope, retryToNextMinute(nowMS))
			}
		}
	}

	held, failed := l.slots.take(limits, &ticket.slots)
	if failed != nil {
		return ticket, rateLimitedRejection(ReasonParallel, *failed, 1000)
	}
	ticket.slotN = held

	m := ticket.minute
	for i := range limits {
		lim := &limits[i]
		if lim.RPM > 0 {
			l.counters.Add(BucketKey{Scope: lim.Scope, Kind: BucketRPM, Minute: m}, 1)
		}
		if lim.TPM > 0 && est > 0 {
			l.counters.Add(BucketKey{Scope: lim.Scope, Kind: BucketTPM, Minute: m}, int64(est))
		}
	}
	return ticket, nil
}

// limitStripes 是限额检查的条带锁数量。
const limitStripes = 64

// stripeOf 把作用域映射到条带；同一请求涉及的作用域按条带号升序加锁，避免死锁。
func stripeOf(scope LimitScope) uint32 {
	return bucketShard(BucketKey{Scope: scope, Kind: BucketRPM})
}

// lockRates 锁定请求涉及的全部作用域条带，返回排序后的条带号与实际数量。
// LimitProvider 的契约：最多返回 3 条（key / route / key_route），故固定 4 个槽位。
func (l *Limiter) lockRates(limits []Limit) ([4]uint32, int) {
	var ids [4]uint32
	n := 0
	for i := range limits {
		s := stripeOf(limits[i].Scope)
		dup := false
		for j := 0; j < n; j++ {
			if ids[j] == s {
				dup = true
				break
			}
		}
		if !dup && n < len(ids) {
			ids[n] = s
			n++
		}
	}
	for i := 1; i < n; i++ {
		for j := i; j > 0 && ids[j] < ids[j-1]; j-- {
			ids[j], ids[j-1] = ids[j-1], ids[j]
		}
	}
	for i := 0; i < n; i++ {
		l.rateMu[ids[i]].Lock()
	}
	return ids, n
}

func (l *Limiter) unlockRates(ids [4]uint32, n int) {
	for i := n - 1; i >= 0; i-- {
		l.rateMu[ids[i]].Unlock()
	}
}

// releaseTicket 归还槽位并按 delta 回补 TPM；拒绝路径用 delta = -est（实际用量 0）。
func (l *Limiter) releaseTicket(t *limitTicket, delta int) {
	if delta != 0 {
		for i := range t.limits {
			if t.limits[i].TPM > 0 {
				l.counters.Add(BucketKey{Scope: t.limits[i].Scope, Kind: BucketTPM, Minute: t.minute}, int64(delta))
			}
		}
	}
	l.slots.free(t.slots[:t.slotN])
}
