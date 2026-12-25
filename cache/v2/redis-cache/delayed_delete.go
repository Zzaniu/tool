package redis_cache

import (
    "container/heap"
    "context"
    "fmt"
    "sync"
    "time"

    "github.com/Zzaniu/tool/cache/v2"
)

const defaultDelayedCoalesceWindow = 5 * time.Millisecond

type delayedDeleteItem struct {
    key       string
    executeAt time.Time
    retries   int // 当前执行轮次：0 为首次执行，1 为第 1 次重试，依此类推
    heapIdx   int
}

type delayedHeap []*delayedDeleteItem

func (h delayedHeap) Len() int           { return len(h) }
func (h delayedHeap) Less(i, j int) bool { return h[i].executeAt.Before(h[j].executeAt) }
func (h delayedHeap) Swap(i, j int) {
    h[i], h[j] = h[j], h[i]
    h[i].heapIdx = i
    h[j].heapIdx = j
}

func (h *delayedHeap) Push(x any) {
    item := x.(*delayedDeleteItem)
    item.heapIdx = len(*h)
    *h = append(*h, item)
}

func (h *delayedHeap) Pop() any {
    old := *h
    n := len(old)
    item := old[n-1]
    old[n-1] = nil
    item.heapIdx = -1
    *h = old[:n-1]
    return item
}

type delayedDeleter struct {
    timeout    time.Duration
    maxSize    int
    batchSize  int
    maxRetries int
    retryBase  time.Duration
    retryMax   time.Duration
    exec       func(ctx context.Context, keys []string) error
    onError    func(ctx context.Context, err error)

    mu          sync.Mutex
    closed      bool
    drained     bool
    abortErr    error
    heap        delayedHeap
    index       map[string]*delayedDeleteItem
    inFlight    int
    wakeupCh    chan struct{}
    batchCh     chan []*delayedDeleteItem
    baseCtx     context.Context
    baseCancel  context.CancelFunc
    workersDone chan struct{}
    wg          sync.WaitGroup
}

func newDelayedDeleter(
    cfg config,
    exec func(ctx context.Context, keys []string) error,
) *delayedDeleter {
    baseCtx, baseCancel := context.WithCancel(context.Background())

    d := &delayedDeleter{
        timeout:     cfg.delayedDeleteTimeout,
        maxSize:     cfg.delayedQueueSize,
        batchSize:   cfg.batchSize,
        maxRetries:  cfg.delayedMaxRetries,
        retryBase:   cfg.delayedRetryBase,
        retryMax:    cfg.delayedRetryMax,
        exec:        exec,
        onError:     cfg.onError,
        index:       make(map[string]*delayedDeleteItem),
        wakeupCh:    make(chan struct{}, 1),
        batchCh:     make(chan []*delayedDeleteItem, cfg.delayedWorkers),
        baseCtx:     baseCtx,
        baseCancel:  baseCancel,
        workersDone: make(chan struct{}),
    }

    d.wg.Add(1 + cfg.delayedWorkers)
    go d.runScheduler()
    for range cfg.delayedWorkers {
        go d.runWorker()
    }
    return d
}

func (d *delayedDeleter) Enqueue(ctx context.Context, keys []string, delay time.Duration) {
    if len(keys) == 0 || delay <= 0 {
        return
    }
    executeAt := time.Now().Add(delay)

    var (
        changed       bool
        overflowCount int
    )
    d.mu.Lock()
    if d.closed {
        d.mu.Unlock()
        return
    }
    for _, key := range keys {
        if item, exists := d.index[key]; exists {
            if item.retries > 0 || executeAt.After(item.executeAt) {
                item.executeAt = executeAt
                item.retries = 0
                heap.Fix(&d.heap, item.heapIdx)
                changed = true
            }
            continue
        }
        if len(d.heap) >= d.maxSize {
            overflowCount++
            continue
        }
        item := &delayedDeleteItem{
            key:       key,
            executeAt: executeAt,
        }
        heap.Push(&d.heap, item)
        d.index[key] = item
        changed = true
    }
    d.mu.Unlock()

    if changed {
        d.notifyWakeup()
    }
    if overflowCount > 0 {
        d.reportError(ctx, fmt.Errorf("redis cache delayed enqueue dropped %d key(s): %w", overflowCount, cache.ErrDelayedQueueFull))
    }
}

func (d *delayedDeleter) runScheduler() {
    defer d.wg.Done()
    defer close(d.batchCh)

    timer := time.NewTimer(time.Hour)
    timer.Stop()
    defer timer.Stop()

    for {
        if d.baseCtx.Err() != nil {
            return
        }

        var (
            batch   []*delayedDeleteItem
            timerCh <-chan time.Time
        )

        d.mu.Lock()
        if len(d.heap) == 0 {
            done := d.closed && d.inFlight == 0
            d.mu.Unlock()
            if done {
                return
            }
        } else {
            now := time.Now()
            wakeAt := d.heap[0].executeAt.Add(defaultDelayedCoalesceWindow)
            if wait := wakeAt.Sub(now); wait > 0 {
                d.mu.Unlock()
                timer.Reset(wait)
                timerCh = timer.C
            } else {
                batch = make([]*delayedDeleteItem, 0, min(len(d.heap), d.batchSize))
                for len(d.heap) > 0 && len(batch) < d.batchSize && !d.heap[0].executeAt.After(now) {
                    item := heap.Pop(&d.heap).(*delayedDeleteItem)
                    delete(d.index, item.key)
                    batch = append(batch, item)
                }
                d.inFlight++
                d.mu.Unlock()
                timer.Stop()
            }
        }

        if len(batch) > 0 {
            select {
            case d.batchCh <- batch:
            case <-d.baseCtx.Done():
                return
            }
            continue
        }

        select {
        case <-timerCh:
        case <-d.wakeupCh:
        case <-d.baseCtx.Done():
            return
        }
    }
}

func (d *delayedDeleter) runWorker() {
    defer d.wg.Done()
    for batch := range d.batchCh {
        if d.baseCtx.Err() != nil {
            return
        }

        keys := make([]string, len(batch))
        for i, item := range batch {
            keys[i] = item.key
        }

        execCtx, cancel := context.WithTimeout(d.baseCtx, d.timeout)
        err := d.exec(execCtx, keys)
        reportCtx := context.WithoutCancel(execCtx)
        cancel()

        var exhaustedCount, droppedCount int
        d.mu.Lock()
        if err != nil && d.baseCtx.Err() == nil {
            exhaustedCount, droppedCount = d.retryLocked(batch, time.Now())
        }
        d.inFlight--
        d.mu.Unlock()

        d.notifyWakeup()

        if exhaustedCount > 0 {
            d.reportError(reportCtx, fmt.Errorf(
                "redis cache delayed del exhausted retries for %d of %d key(s): %w",
                exhaustedCount, len(batch), err,
            ))
        }
        if droppedCount > 0 {
            d.reportError(reportCtx, fmt.Errorf(
                "redis cache delayed del retry dropped for %d of %d key(s) (%w): %w",
                droppedCount, len(batch), cache.ErrDelayedQueueFull, err,
            ))
        }
    }
}

func (d *delayedDeleter) retryLocked(batch []*delayedDeleteItem, now time.Time) (exhaustedCount, droppedCount int) {
    var (
        lastAttempt int
        lastRetryAt time.Time
    )
    for _, item := range batch {
        if item.retries >= d.maxRetries {
            exhaustedCount++
            continue
        }
        nextAttempt := item.retries + 1
        if nextAttempt != lastAttempt {
            lastAttempt = nextAttempt
            lastRetryAt = now.Add(d.nextBackoff(nextAttempt))
        }
        retryAt := lastRetryAt

        if existing, exists := d.index[item.key]; exists {
            if existing.retries == 0 {
                continue
            }
            if nextAttempt < existing.retries {
                existing.retries = nextAttempt
            }
            if retryAt.Before(existing.executeAt) {
                existing.executeAt = retryAt
                heap.Fix(&d.heap, existing.heapIdx)
            }
            continue
        }
        if len(d.heap) >= d.maxSize {
            droppedCount++
            continue
        }
        item.retries = nextAttempt
        item.executeAt = retryAt
        heap.Push(&d.heap, item)
        d.index[item.key] = item
    }
    return exhaustedCount, droppedCount
}

func (d *delayedDeleter) nextBackoff(attempt int) time.Duration {
    backoff := d.retryBase
    for i := 1; i < attempt; i++ {
        if backoff > d.retryMax/2 {
            backoff = d.retryMax
            break
        }
        backoff *= 2
    }
    half := backoff / 2
    if half <= 0 {
        return backoff
    }
    return computeTTL(half, backoff-half)
}

func (d *delayedDeleter) notifyWakeup() {
    select {
    case d.wakeupCh <- struct{}{}:
    default:
    }
}

func (d *delayedDeleter) Close(ctx context.Context) error {
    if ctx == nil {
        return cache.ErrInvalidContext
    }

    d.mu.Lock()
    if !d.closed {
        d.closed = true
        go func() {
            d.wg.Wait()
            d.mu.Lock()
            d.drained = true
            d.mu.Unlock()
            d.baseCancel()
            close(d.workersDone)
        }()
    }
    d.mu.Unlock()
    d.notifyWakeup()

    select {
    case <-d.workersDone:
        d.mu.Lock()
        err := d.abortErr
        d.mu.Unlock()
        return err
    case <-ctx.Done():
        err := ctx.Err()
        d.mu.Lock()
        if d.drained {
            finalErr := d.abortErr
            d.mu.Unlock()
            return finalErr
        }
        if d.abortErr == nil {
            d.abortErr = err
        }
        d.mu.Unlock()
        d.baseCancel()
        return err
    }
}

func (d *delayedDeleter) reportError(ctx context.Context, err error) {
    if d.onError != nil && err != nil {
        d.onError(ctx, err)
    }
}
