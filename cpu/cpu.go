package cpu

import (
    "errors"
    "sync"
    "sync/atomic"
    "time"

    pscpu "github.com/shirou/gopsutil/v3/cpu"
)

const (
    interval = time.Millisecond * 500
)

var (
    defaultOnce    sync.Once
    defaultMonitor *Monitor
)

type CPU interface {
    Usage() (u uint32, e error)
}

type psutilCPU struct {
    interval time.Duration
}

// Usage 获取指定时间窗口内的 CPU 总使用量（千分比，1000 表示 100%）
func (ps *psutilCPU) Usage() (u uint32, err error) {
    percents, err := pscpu.Percent(ps.interval, false)
    if err != nil {
        return 0, err
    }
    if len(percents) == 0 {
        return 0, errors.New("cpu: empty percent result")
    }
    if percents[0] > 0 {
        u = uint32(percents[0] * 10)
    }
    return u, nil
}

func newPsutilCPU(duration time.Duration) CPU {
    return &psutilCPU{interval: duration}
}

func defaultCPUCollector(pollInterval time.Duration) CPU {
    if stats, err := newCgroupCPU(); err == nil {
        return stats
    }
    return newPsutilCPU(pollInterval)
}

// Monitor 提供可显式启停的 CPU 使用率后台采样器，避免 init() 隐式协程泄漏。
// 请通过 NewMonitor 创建实例；对零值 Monitor 调用 Close 为安全的空操作。
type Monitor struct {
    stats    CPU
    interval time.Duration
    usage    atomic.Uint32
    stopCh   chan struct{}
    doneCh   chan struct{}
    stopOnce sync.Once
}

func normalizeInterval(pollInterval time.Duration) time.Duration {
    if pollInterval <= 0 {
        return interval
    }
    return pollInterval
}

// NewMonitor 创建并启动一个独立 CPU 采样器；不使用时应调用 Close() 释放后台协程。
// 首次采样在后台异步执行，不会阻塞 NewMonitor 或首次 ReadStat() 调用。
func NewMonitor(pollInterval time.Duration) *Monitor {
    return newMonitor(nil, pollInterval)
}

func newMonitorWithCPU(stats CPU, pollInterval time.Duration) *Monitor {
    return newMonitor(stats, pollInterval)
}

func newMonitor(stats CPU, pollInterval time.Duration) *Monitor {
    d := normalizeInterval(pollInterval)
    if stats == nil {
        stats = defaultCPUCollector(d)
    }
    m := &Monitor{
        stats:    stats,
        interval: d,
        stopCh:   make(chan struct{}),
        doneCh:   make(chan struct{}),
    }
    go m.loop()
    return m
}

func (m *Monitor) sample() {
    u, err := m.stats.Usage()
    if err == nil {
        // 允许真实回落至 0 时正常刷新
        m.usage.Store(u)
    }
}

func (m *Monitor) loop() {
    defer close(m.doneCh)
    m.sample()
    ticker := time.NewTicker(m.interval)
    defer ticker.Stop()
    for {
        select {
        case <-m.stopCh:
            return
        case <-ticker.C:
            m.sample()
        }
    }
}

// Usage 返回最近一次采样的 CPU 使用率（千分比，1000 表示 100%）。
func (m *Monitor) Usage() uint32 {
    return m.usage.Load()
}

// Close 停止后台采样协程并等待退出，重复调用与零值调用均安全。
func (m *Monitor) Close() {
    if m == nil || m.stopCh == nil {
        return
    }
    m.stopOnce.Do(func() {
        close(m.stopCh)
    })
    if m.doneCh != nil {
        <-m.doneCh
    }
}

func ensureDefaultMonitor() *Monitor {
    defaultOnce.Do(func() {
        defaultMonitor = NewMonitor(interval)
    })
    return defaultMonitor
}

type Stat struct {
    Usage uint32 // cpu use ratio (千分比，1000 表示 100%)
}

// ReadStat 读取全局默认采样器的最近一次 CPU 使用率（首次调用时懒启动采样器）。
func (s *Stat) ReadStat() {
    if s == nil {
        return
    }
    s.Usage = ensureDefaultMonitor().Usage()
}
