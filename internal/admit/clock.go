package admit

import (
	"context"
	"time"
)

// Clock 提供 UTC epoch 毫秒时间戳，对应 lg_time:now_ms/0。
// 实现必须并发安全；测试可注入手动时钟。
type Clock interface {
	NowMS() int64
}

// SystemClock 是使用系统时钟的默认实现。
var SystemClock Clock = systemClock{}

type systemClock struct{}

func (systemClock) NowMS() int64 { return time.Now().UnixMilli() }

// Sleeper 休眠指定时长并支持取消；默认实现使用 time.Timer。
// 仅用于测试注入，生产路径不应覆盖。
type Sleeper func(ctx context.Context, d time.Duration) error

func realSleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
