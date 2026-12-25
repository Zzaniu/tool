package redis_cache

import (
    "context"
    "errors"
    "fmt"
    "strings"
    "sync"
    "sync/atomic"
    "testing"
    "testing/synctest"
    "time"

    "github.com/Zzaniu/tool/cache/v2"
    "github.com/redis/go-redis/v9"
)

func TestDelayedDeleteValidationAndCap(t *testing.T) {
    ctx := context.Background()

    // 1. Disabled instance: strict constraint + invalid delay validation without touching Redis
    storeOff, clientOff := newFakeRedis(t)
    cOff := NewRedisCache(clientOff, WithOnError(nil))
    if _, err := cOff.Del(ctx, "k1", cache.WithDeleteDelay(50*time.Millisecond)); !errors.Is(err, cache.ErrDelayedDeleteDisabled) {
        t.Fatalf("disabled Del with positive delay = %v, want ErrDelayedDeleteDisabled", err)
    }
    if _, err := cOff.MDel(ctx, []string{"k1"}, cache.WithDeleteDelay(50*time.Millisecond)); !errors.Is(err, cache.ErrDelayedDeleteDisabled) {
        t.Fatalf("disabled MDel with positive delay = %v, want ErrDelayedDeleteDisabled", err)
    }
    if _, err := cOff.Del(ctx, "k1", cache.WithDeleteDelay(-time.Millisecond)); !errors.Is(err, cache.ErrInvalidDelay) {
        t.Fatalf("disabled Del with negative delay = %v, want ErrInvalidDelay", err)
    }
    if _, err := cOff.Del(ctx, "k1", cache.WithDeleteDelay(cache.MaxDelayedDeleteDelay+time.Millisecond)); !errors.Is(err, cache.ErrInvalidDelay) {
        t.Fatalf("disabled Del with >30s delay = %v, want ErrInvalidDelay", err)
    }
    if _, _, dels, pipes := storeOff.stats(); dels != 0 || pipes != 0 {
        t.Fatalf("invalid/disabled Del must not touch Redis, got dels=%d pipes=%d", dels, pipes)
    }
    // Delay == 0 on disabled instance succeeds normally
    storeOff.setRaw("k-zero", "v", time.Minute)
    if ok, err := cOff.Del(ctx, "k-zero", cache.WithDeleteDelay(0)); err != nil || !ok {
        t.Fatalf("disabled Del with 0 delay = %v, %v", ok, err)
    }
    _ = cOff.Close(ctx)

    // 2. Negative instance delay disables delayed delete without causing ErrInvalidDelay on default Del
    _, clientNeg := newFakeRedis(t)
    rcNeg := NewRedisCache(clientNeg, WithDelayedDoubleDelete(-time.Second), WithOnError(nil)).(*redisCache)
    if rcNeg.delayed != nil {
        t.Fatal("negative instance delay must disable delayed deleter")
    }
    if _, err := rcNeg.Del(ctx, "k-neg"); err != nil {
        t.Fatalf("Del on negative instance delay failed: %v", err)
    }
    _ = rcNeg.Close(ctx)

    // 3. Instance delay > MaxDelayedDeleteDelay is clamped to MaxDelayedDeleteDelay (30s)
    _, clientCap := newFakeRedis(t)
    rcCap := NewRedisCache(clientCap, WithDelayedDoubleDelete(2*time.Minute), WithOnError(nil)).(*redisCache)
    if rcCap.cfg.delayedDeleteDelay != cache.MaxDelayedDeleteDelay {
        t.Fatalf("clamped delayedDeleteDelay = %v, want %v", rcCap.cfg.delayedDeleteDelay, cache.MaxDelayedDeleteDelay)
    }
    if resolved, err := rcCap.resolveDelDelay(); err != nil || resolved != cache.MaxDelayedDeleteDelay {
        t.Fatalf("resolveDelDelay = %v, %v; want %v, nil", resolved, err, cache.MaxDelayedDeleteDelay)
    }
    if resolved, err := rcCap.resolveDelDelay(nil, cache.WithDeleteDelay(10*time.Second)); err != nil || resolved != 10*time.Second {
        t.Fatalf("resolveDelDelay override = %v, %v; want 10s, nil", resolved, err)
    }
    _ = rcCap.Close(ctx)

    // 3b. Concurrent reuse of the SAME over-limit WithDelayedDoubleDelete option must have no data race (#41)
    sharedCapOpt := WithDelayedDoubleDelete(2 * time.Minute)
    var optWg sync.WaitGroup
    for range 8 {
        optWg.Add(1)
        go func() {
            defer optWg.Done()
            cfg := defaultConfig()
            sharedCapOpt(&cfg)
            if cfg.delayedDeleteDelay != cache.MaxDelayedDeleteDelay {
                t.Errorf("concurrent clamped delayedDeleteDelay = %v, want %v", cfg.delayedDeleteDelay, cache.MaxDelayedDeleteDelay)
            }
        }()
    }
    optWg.Wait()

    // 4. Enabled instance: invalid delay rejected without touching Redis; WithDeleteDelay(0) skips without canceling queued task
    storeOn, clientOn := newFakeRedis(t)
    cOn := NewRedisCache(clientOn,
        WithDelayedDoubleDelete(40*time.Millisecond),
        WithDelayedDeleteMaxRetries(0),
        WithOnError(nil),
    )
    if _, err := cOn.Del(ctx, "bad", cache.WithDeleteDelay(-time.Millisecond)); !errors.Is(err, cache.ErrInvalidDelay) {
        t.Fatalf("enabled Del negative delay = %v, want ErrInvalidDelay", err)
    }
    if _, err := cOn.Del(ctx, "bad", cache.WithDeleteDelay(cache.MaxDelayedDeleteDelay+time.Second)); !errors.Is(err, cache.ErrInvalidDelay) {
        t.Fatalf("enabled Del >30s delay = %v, want ErrInvalidDelay", err)
    }
    if _, err := cOn.MDel(ctx, []string{"bad"}, cache.WithDeleteDelay(cache.MaxDelayedDeleteDelay+time.Second)); !errors.Is(err, cache.ErrInvalidDelay) {
        t.Fatalf("enabled MDel >30s delay = %v, want ErrInvalidDelay", err)
    }
    if _, _, dels, pipes := storeOn.stats(); dels != 0 || pipes != 0 {
        t.Fatalf("invalid Del on enabled cache must not touch Redis, got dels=%d pipes=%d", dels, pipes)
    }

    // Del with WithDeleteDelay(0) does not enqueue a delayed delete
    storeOn.setRaw("skip-single", "v", time.Minute)
    if _, err := cOn.Del(ctx, "skip-single", cache.WithDeleteDelay(0)); err != nil {
        t.Fatalf("Del skip-single failed: %v", err)
    }
    storeOn.setRaw("skip-single", "stale-kept", time.Minute)

    // MDel with WithDeleteDelay(0) skips delayed delete cleanly
    storeOn.setRaw("skip-m1", "v", time.Minute)
    storeOn.setRaw("skip-m2", "v", time.Minute)
    if n, err := cOn.MDel(ctx, []string{"skip-m1", "skip-m2"}, cache.WithDeleteDelay(0)); err != nil || n != 2 {
        t.Fatalf("MDel skip = %d, %v", n, err)
    }
    storeOn.setRaw("skip-m1", "stale-m1", time.Minute)
    storeOn.setRaw("skip-m2", "stale-m2", time.Minute)

    // Existing queued task for "keep-queued" must NOT be canceled by a subsequent Del with WithDeleteDelay(0)
    if _, err := cOn.Del(ctx, "keep-queued"); err != nil {
        t.Fatalf("first Del keep-queued failed: %v", err)
    }
    if _, err := cOn.Del(ctx, "keep-queued", cache.WithDeleteDelay(0)); err != nil {
        t.Fatalf("second Del keep-queued(0) failed: %v", err)
    }
    storeOn.setRaw("keep-queued", "stale-removed", time.Minute)

    closeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
    defer cancel()
    if err := cOn.Close(closeCtx); err != nil {
        t.Fatalf("Close failed: %v", err)
    }
    if !storeOn.hasKey("skip-single") || !storeOn.hasKey("skip-m1") || !storeOn.hasKey("skip-m2") {
        t.Fatal("WithDeleteDelay(0) must skip delayed double delete")
    }
    if storeOn.hasKey("keep-queued") {
        t.Fatal("WithDeleteDelay(0) must not cancel an already-queued delayed delete")
    }
}

func TestDelayedDeleteDynamicDelayNoHeadOfLineAndTimerNotLost(t *testing.T) {
    ctx := context.Background()

    // 1. Dynamic delay: short delay (20ms) executes before earlier-enqueued long delay (350ms)
    store, client := newFakeRedis(t)
    deletedOrder := make(chan string, 4)
    var seenFast, seenSlow atomic.Int32
    store.afterExecute = func(cmd redis.Cmder) {
        if strings.ToLower(cmd.Name()) != "del" {
            return
        }
        key := fmt.Sprint(cmd.Args()[1])
        switch key {
        case "fast":
            if seenFast.Add(1) == 2 {
                deletedOrder <- "fast"
            }
        case "slow":
            if seenSlow.Add(1) == 2 {
                deletedOrder <- "slow"
            }
        }
    }

    c := NewRedisCache(client,
        WithDelayedDoubleDelete(100*time.Millisecond),
        WithDelayedDeleteMaxRetries(0),
        WithOnError(nil),
    )

    if _, err := c.Del(ctx, "slow", cache.WithDeleteDelay(350*time.Millisecond)); err != nil {
        t.Fatalf("Del slow failed: %v", err)
    }
    if _, err := c.Del(ctx, "fast", cache.WithDeleteDelay(20*time.Millisecond)); err != nil {
        t.Fatalf("Del fast failed: %v", err)
    }

    select {
    case first := <-deletedOrder:
        if first != "fast" {
            t.Fatalf("first delayed delete = %q, want fast (no head-of-line blocking)", first)
        }
    case <-time.After(time.Second):
        t.Fatal("timed out waiting for fast delayed delete")
    }
    closeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
    defer cancel()
    if err := c.Close(closeCtx); err != nil {
        t.Fatalf("Close failed: %v", err)
    }

    // 2. Heap top unchanged after wakeup must NOT lose timer firing (checked BEFORE Close) (#33, #43)
    firedA := make(chan struct{}, 1)
    cfg := defaultConfig()
    cfg.delayedDeleteDelay = 120 * time.Millisecond
    cfg.delayedMaxRetries = 0
    cfg.onError = nil

    d := newDelayedDeleter(cfg, func(_ context.Context, keys []string) error {
        for _, k := range keys {
            if k == "A" {
                select {
                case firedA <- struct{}{}:
                default:
                }
            }
        }
        return nil
    })
    defer func() {
        cCtx, cCancel := context.WithTimeout(ctx, 2*time.Second)
        defer cCancel()
        _ = d.Close(cCtx)
    }()

    d.Enqueue(ctx, []string{"A"}, 120*time.Millisecond)
    // Wait until scheduler has consumed A's wakeup and armed Timer for A
    waitUntil(t, time.Second, func() bool {
        return len(d.wakeupCh) == 0
    })
    time.Sleep(15 * time.Millisecond)
    select {
    case <-firedA:
        t.Fatal("A fired prematurely before B wakeup was tested")
    default:
    }

    // Enqueue later key B so scheduler wakes up via wakeupCh while heap top remains A
    d.Enqueue(ctx, []string{"B"}, 600*time.Millisecond)
    waitUntil(t, time.Second, func() bool {
        return len(d.wakeupCh) == 0
    })
    select {
    case <-firedA:
        t.Fatal("A fired before completing wakeup verification")
    default:
    }

    // A must fire on its own WITHOUT calling Close
    select {
    case <-firedA:
    case <-time.After(time.Second):
        t.Fatal("A timer firing was lost after wakeup with unchanged heap top")
    }
}

func TestDelayedDeleteSameKeyMergeNormalAndBackoffAndDualFailure(t *testing.T) {
    ctx := context.Background()

    // 1. Hot key spam beyond queueSize does not trigger ErrDelayedQueueFull and runs once
    var hotExecs atomic.Int32
    var overflowCount atomic.Int32
    cfgHot := defaultConfig()
    cfgHot.delayedQueueSize = 2
    cfgHot.delayedMaxRetries = 0
    cfgHot.onError = func(_ context.Context, err error) {
        if errors.Is(err, cache.ErrDelayedQueueFull) {
            overflowCount.Add(1)
        }
    }
    dHot := newDelayedDeleter(cfgHot, func(_ context.Context, keys []string) error {
        hotExecs.Add(int32(len(keys)))
        return nil
    })
    for range 25 {
        dHot.Enqueue(ctx, []string{"hot"}, 30*time.Millisecond)
    }
    closeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
    defer cancel()
    if err := dHot.Close(closeCtx); err != nil {
        t.Fatalf("dHot Close failed: %v", err)
    }
    if overflowCount.Load() != 0 {
        t.Fatalf("hot key dedup triggered %d queue full errors, want 0", overflowCount.Load())
    }
    if hotExecs.Load() != 1 {
        t.Fatalf("hot key delayed executions = %d, want 1", hotExecs.Load())
    }

    // 2. Normal wait (retries == 0): long delay followed by short delay preserves later executeAt
    execAtCh := make(chan time.Time, 1)
    cfgNorm := defaultConfig()
    cfgNorm.delayedMaxRetries = 0
    cfgNorm.onError = nil
    dNorm := newDelayedDeleter(cfgNorm, func(_ context.Context, keys []string) error {
        execAtCh <- time.Now()
        return nil
    })
    start := time.Now()
    dNorm.Enqueue(ctx, []string{"k-norm"}, 180*time.Millisecond)
    dNorm.Enqueue(ctx, []string{"k-norm"}, 20*time.Millisecond)
    select {
    case ranAt := <-execAtCh:
        if elapsed := ranAt.Sub(start); elapsed < 150*time.Millisecond {
            t.Fatalf("normal merge executed too early: %v, want >= 150ms", elapsed)
        }
    case <-time.After(time.Second):
        t.Fatal("timed out waiting for k-norm")
    }
    _ = dNorm.Close(ctx)

    // 3. Failure backoff (retries > 0) overridden by fresh short Del (does not get dragged by long backoff)
    var attempts atomic.Int32
    firstFailed := make(chan struct{}, 1)
    secondRan := make(chan time.Time, 1)
    cfgOverride := defaultConfig()
    cfgOverride.delayedMaxRetries = 3
    cfgOverride.delayedRetryBase = 3 * time.Second
    cfgOverride.delayedRetryMax = 3 * time.Second
    cfgOverride.onError = nil
    dOverride := newDelayedDeleter(cfgOverride, func(_ context.Context, keys []string) error {
        if attempts.Add(1) == 1 {
            firstFailed <- struct{}{}
            return errors.New("boom")
        }
        secondRan <- time.Now()
        return nil
    })
    dOverride.Enqueue(ctx, []string{"k-retry"}, 15*time.Millisecond)
    select {
    case <-firstFailed:
    case <-time.After(time.Second):
        t.Fatal("timed out waiting for initial failure")
    }
    // Wait until failed item is back in heap with retries == 1
    waitUntil(t, time.Second, func() bool {
        dOverride.mu.Lock()
        defer dOverride.mu.Unlock()
        it := dOverride.index["k-retry"]
        return it != nil && it.retries == 1
    })

    freshStart := time.Now()
    dOverride.Enqueue(ctx, []string{"k-retry"}, 20*time.Millisecond)
    // Verify retries was reset to 0
    dOverride.mu.Lock()
    if it := dOverride.index["k-retry"]; it != nil && it.retries != 0 {
        dOverride.mu.Unlock()
        t.Fatalf("fresh Enqueue did not reset retries to 0, got %d", it.retries)
    }
    dOverride.mu.Unlock()

    select {
    case ranAt := <-secondRan:
        if elapsed := ranAt.Sub(freshStart); elapsed > 500*time.Millisecond {
            t.Fatalf("fresh Del was dragged by old backoff: elapsed=%v", elapsed)
        }
    case <-time.After(time.Second):
        t.Fatal("fresh short Del was dragged by 3s old backoff")
    }
    _ = dOverride.Close(ctx)

    // 4. Dual-failure interleave (#25): old retry (high retries, late executeAt) lands first,
    // then new task (low retries, early executeAt) fails -> heap keeps 1 entry with lower retries & earlier executeAt
    cfgDual := defaultConfig()
    cfgDual.delayedMaxRetries = 3
    cfgDual.delayedRetryBase = 100 * time.Millisecond
    cfgDual.delayedRetryMax = 5 * time.Second
    cfgDual.onError = nil
    dDual := &delayedDeleter{
        maxSize:    16,
        maxRetries: cfgDual.delayedMaxRetries,
        retryBase:  cfgDual.delayedRetryBase,
        retryMax:   cfgDual.delayedRetryMax,
        index:      make(map[string]*delayedDeleteItem),
    }

    now := time.Now()
    oldItem := &delayedDeleteItem{key: "A", retries: 2} // nextAttempt = 3 (backoff in [200ms, 400ms))
    newItem := &delayedDeleteItem{key: "A", retries: 0} // nextAttempt = 1 (backoff in [50ms, 100ms))

    ex1, dr1 := dDual.retryLocked([]*delayedDeleteItem{oldItem}, now)
    if ex1 != 0 || dr1 != 0 {
        t.Fatalf("old retryLocked = (%d, %d), want (0, 0)", ex1, dr1)
    }
    oldRetryAt := dDual.index["A"].executeAt

    ex2, dr2 := dDual.retryLocked([]*delayedDeleteItem{newItem}, now)
    if ex2 != 0 || dr2 != 0 {
        t.Fatalf("new retryLocked = (%d, %d), want (0, 0)", ex2, dr2)
    }
    if len(dDual.heap) != 1 {
        t.Fatalf("heap len = %d, want 1", len(dDual.heap))
    }
    merged := dDual.index["A"]
    if merged.retries != 1 {
        t.Fatalf("merged retries = %d, want 1 (preserve newer task's remaining retries)", merged.retries)
    }
    if !merged.executeAt.Before(oldRetryAt) {
        t.Fatalf("merged executeAt = %v, want earlier than oldRetryAt %v", merged.executeAt, oldRetryAt)
    }
}

func TestDelayedDeleteInFlightInterleaveDrainsCleanly(t *testing.T) {
    ctx := context.Background()

    w1Started := make(chan struct{}, 1)
    releaseW1 := make(chan struct{})
    w2Done := make(chan struct{}, 1)
    var callNum atomic.Int32

    cfg := defaultConfig()
    cfg.delayedWorkers = 2
    cfg.delayedMaxRetries = 2
    cfg.delayedRetryBase = 10 * time.Millisecond
    cfg.delayedRetryMax = 20 * time.Millisecond
    cfg.onError = nil

    d := newDelayedDeleter(cfg, func(_ context.Context, keys []string) error {
        seq := callNum.Add(1)
        switch seq {
        case 1:
            // Worker 1 blocks while holding old task for "A"
            w1Started <- struct{}{}
            <-releaseW1
            return errors.New("old worker failed")
        case 2:
            // Worker 2 executes newer task for "A" and succeeds
            w2Done <- struct{}{}
            return nil
        default:
            // Retry from Worker 1 succeeds
            return nil
        }
    })

    d.Enqueue(ctx, []string{"A"}, 10*time.Millisecond)
    select {
    case <-w1Started:
    case <-time.After(time.Second):
        t.Fatal("worker 1 did not start")
    }

    // Enqueue newer "A" while worker 1 is still in-flight; wait for worker 2 to pop and finish it
    d.Enqueue(ctx, []string{"A"}, 10*time.Millisecond)
    select {
    case <-w2Done:
    case <-time.After(time.Second):
        t.Fatal("worker 2 did not finish newer task")
    }

    // Now release worker 1 to fail -> "A" is no longer in heap, so old retry re-enqueues and drains cleanly
    close(releaseW1)
    closeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
    defer cancel()
    if err := d.Close(closeCtx); err != nil {
        t.Fatalf("Close failed: %v", err)
    }
    if got := callNum.Load(); got != 3 {
        t.Fatalf("total exec calls = %d, want 3 (old fail + new ok + old retry ok)", got)
    }
}

func TestDelayedDeleteCoalesceBatchingAndSharedRetryBackoff(t *testing.T) {
    ctx := context.Background()

    // 1. Coalesce window merges staggered single-key Enqueues into batched execution without early deletion (#49)
    type batchRecord struct {
        keys  []string
        ranAt time.Time
    }
    var records []batchRecord
    cfg := defaultConfig()
    cfg.batchSize = 3
    cfg.delayedWorkers = 1
    cfg.delayedMaxRetries = 0
    cfg.onError = nil

    d := newDelayedDeleter(cfg, func(_ context.Context, keys []string) error {
        records = append(records, batchRecord{keys: append([]string(nil), keys...), ranAt: time.Now()})
        return nil
    })

    const delay = 30 * time.Millisecond
    enqueuedAt := make(map[string]time.Time, 5)
    for i := range 5 {
        k := fmt.Sprintf("b:%d", i)
        enqueuedAt[k] = time.Now()
        d.Enqueue(ctx, []string{k}, delay)
        time.Sleep(time.Millisecond)
    }

    closeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
    defer cancel()
    if err := d.Close(closeCtx); err != nil {
        t.Fatalf("Close failed: %v", err)
    }

    seenKeys := make(map[string]int, 5)
    sawBatched := false
    for _, rec := range records {
        if len(rec.keys) > cfg.batchSize {
            t.Fatalf("batch size %d exceeded max %d", len(rec.keys), cfg.batchSize)
        }
        if len(rec.keys) > 1 {
            sawBatched = true
        }
        for _, k := range rec.keys {
            seenKeys[k]++
            if rec.ranAt.Before(enqueuedAt[k].Add(delay)) {
                t.Fatalf("key %s deleted early: ranAt=%v, expected >= %v", k, rec.ranAt, enqueuedAt[k].Add(delay))
            }
        }
    }
    if len(seenKeys) != 5 {
        t.Fatalf("unique executed keys = %d, want 5 (%v)", len(seenKeys), seenKeys)
    }
    for i := range 5 {
        k := fmt.Sprintf("b:%d", i)
        if seenKeys[k] != 1 {
            t.Fatalf("key %s executed %d times, want 1", k, seenKeys[k])
        }
    }
    if !sawBatched {
        t.Fatalf("expected coalesce window to merge keys into batches, got %d batches", len(records))
    }

    // 2. End-to-end MDel background Pipeline failure retries full batch of 3 keys together (#42)
    storePipe, clientPipe := newFakeRedis(t)
    var (
        pipeMu     sync.Mutex
        pipeSeq    int
        bgPipeKeys []map[string]struct{}
    )
    storePipe.beforePipe = func(_ context.Context, cmds []redis.Cmder) error {
        pipeMu.Lock()
        defer pipeMu.Unlock()
        pipeSeq++
        if pipeSeq == 1 {
            // Sync MDel succeeds
            return nil
        }
        keySet := make(map[string]struct{}, len(cmds))
        for _, cmd := range cmds {
            if strings.ToLower(cmd.Name()) == "del" {
                keySet[fmt.Sprint(cmd.Args()[1])] = struct{}{}
            }
        }
        bgPipeKeys = append(bgPipeKeys, keySet)
        if pipeSeq == 2 {
            // First background Pipeline fails
            return errors.New("pipeline transient error")
        }
        return nil
    }
    var pipeErrCount atomic.Int32
    cPipe := NewRedisCache(clientPipe,
        WithDelayedDoubleDelete(20*time.Millisecond),
        WithDelayedDeleteMaxRetries(2),
        WithDelayedDeleteRetryBackoff(15*time.Millisecond, 30*time.Millisecond),
        WithOnError(func(context.Context, error) { pipeErrCount.Add(1) }),
    )
    wantKeys := []string{"p1", "p2", "p3"}
    for _, k := range wantKeys {
        storePipe.setRaw(k, "v", time.Minute)
    }
    if n, err := cPipe.MDel(ctx, wantKeys); err != nil || n != 3 {
        t.Fatalf("MDel = %d, %v; want 3, nil", n, err)
    }
    // Re-inject stale values to verify background retry actually removes all 3 keys
    for _, k := range wantKeys {
        storePipe.setRaw(k, "stale", time.Minute)
    }
    closeCtxPipe, cancelPipe := context.WithTimeout(ctx, 2*time.Second)
    defer cancelPipe()
    if err := cPipe.Close(closeCtxPipe); err != nil {
        t.Fatalf("cPipe Close failed: %v", err)
    }
    if pipeErrCount.Load() != 0 {
        t.Fatalf("expected 0 onError callbacks after pipeline retry recovery, got %d", pipeErrCount.Load())
    }
    for _, k := range wantKeys {
        if storePipe.hasKey(k) {
            t.Fatalf("stale key %s was not removed by background pipeline retry", k)
        }
    }
    if len(bgPipeKeys) != 2 {
        t.Fatalf("background pipeline calls = %d, want 2 (1 failure + 1 retry)", len(bgPipeKeys))
    }
    for idx, set := range bgPipeKeys {
        if len(set) != len(wantKeys) {
            t.Fatalf("background pipeline #%d keys = %v, want %v", idx+1, set, wantKeys)
        }
        for _, k := range wantKeys {
            if _, ok := set[k]; !ok {
                t.Fatalf("background pipeline #%d missing key %q: %v", idx+1, k, set)
            }
        }
    }

    // 3. Full batch of same-round retries shares one retry target timestamp
    dShare := &delayedDeleter{
        maxSize:    16,
        maxRetries: 3,
        retryBase:  100 * time.Millisecond,
        retryMax:   5 * time.Second,
        index:      make(map[string]*delayedDeleteItem),
    }
    batch := []*delayedDeleteItem{
        {key: "k1", retries: 0},
        {key: "k2", retries: 0},
        {key: "k3", retries: 0},
    }
    ex, dr := dShare.retryLocked(batch, time.Now())
    if ex != 0 || dr != 0 {
        t.Fatalf("retryLocked = (%d, %d), want (0, 0)", ex, dr)
    }
    t0 := dShare.index["k1"].executeAt
    for _, k := range []string{"k2", "k3"} {
        if !dShare.index[k].executeAt.Equal(t0) {
            t.Fatalf("same-round batch keys diverged: k1=%v %s=%v", t0, k, dShare.index[k].executeAt)
        }
    }
}

func TestDelayedDeleteRetryCountsExhaustionAndQueueFullOnRetry(t *testing.T) {
    ctx := context.Background()

    // 1. Exact background execution counts for maxRetries = 0, 1, 3 -> 1, 2, 4 executions + 1 final error each
    for _, tc := range []struct {
        maxRetries int
        wantExecs  int32
    }{
        {maxRetries: 0, wantExecs: 1},
        {maxRetries: 1, wantExecs: 2},
        {maxRetries: 3, wantExecs: 4},
    } {
        t.Run(fmt.Sprintf("maxRetries=%d", tc.maxRetries), func(t *testing.T) {
            store, client := newFakeRedis(t)
            var totalDels atomic.Int32
            failErr := errors.New("redis down")
            store.beforeCmd = func(_ context.Context, cmd redis.Cmder) error {
                if strings.ToLower(cmd.Name()) == "del" && totalDels.Add(1) > 1 {
                    return failErr
                }
                return nil
            }

            var (
                errMu      sync.Mutex
                errCount   int
                cbCtxValid bool
                lastErr    error
            )
            c := NewRedisCache(client,
                WithDelayedDoubleDelete(10*time.Millisecond),
                WithDelayedDeleteMaxRetries(tc.maxRetries),
                WithDelayedDeleteRetryBackoff(10*time.Millisecond, 20*time.Millisecond),
                WithOnError(func(cbCtx context.Context, err error) {
                    errMu.Lock()
                    errCount++
                    cbCtxValid = cbCtx.Err() == nil
                    lastErr = err
                    errMu.Unlock()
                }),
            )

            if _, err := c.Del(ctx, "k"); err != nil {
                t.Fatalf("sync Del failed: %v", err)
            }
            closeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
            defer cancel()
            if err := c.Close(closeCtx); err != nil {
                t.Fatalf("Close failed: %v", err)
            }

            // totalDels includes 1 sync Del + background executions
            bgExecs := totalDels.Load() - 1
            if bgExecs != tc.wantExecs {
                t.Fatalf("background execs = %d, want %d", bgExecs, tc.wantExecs)
            }
            errMu.Lock()
            defer errMu.Unlock()
            if errCount != 1 {
                t.Fatalf("onError count = %d, want 1", errCount)
            }
            if !cbCtxValid || !errors.Is(lastErr, failErr) {
                t.Fatalf("onError ctxValid=%v err=%v", cbCtxValid, lastErr)
            }
        })
    }

    // 2. Transient failure (fails twice, succeeds on 3rd attempt): key deleted, 0 onError calls
    storeOk, clientOk := newFakeRedis(t)
    var delsOk atomic.Int32
    storeOk.beforeCmd = func(_ context.Context, cmd redis.Cmder) error {
        if strings.ToLower(cmd.Name()) == "del" {
            n := delsOk.Add(1)
            if n == 2 || n == 3 {
                return errors.New("transient")
            }
        }
        return nil
    }
    var transientErrs atomic.Int32
    cOk := NewRedisCache(clientOk,
        WithDelayedDoubleDelete(10*time.Millisecond),
        WithDelayedDeleteMaxRetries(3),
        WithDelayedDeleteRetryBackoff(10*time.Millisecond, 20*time.Millisecond),
        WithOnError(func(context.Context, error) { transientErrs.Add(1) }),
    )
    if _, err := cOk.Del(ctx, "k-recover"); err != nil {
        t.Fatalf("Del failed: %v", err)
    }
    storeOk.setRaw("k-recover", "stale", time.Minute)
    closeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
    defer cancel()
    if err := cOk.Close(closeCtx); err != nil {
        t.Fatalf("Close failed: %v", err)
    }
    if storeOk.hasKey("k-recover") {
        t.Fatal("k-recover should have been deleted on 3rd background attempt")
    }
    if transientErrs.Load() != 0 {
        t.Fatalf("expected 0 onError calls after recovery, got %d", transientErrs.Load())
    }

    // 3. MDel with 1 free slot left in heap: existing key updates, 1 new key enters, rest drop with caller ctx, first-delete count unchanged
    type ctxKey struct{}
    reqCtx := context.WithValue(ctx, ctxKey{}, "req-123")
    storeFull, clientFull := newFakeRedis(t)
    var (
        fullErrMu sync.Mutex
        fullErrs  []error
        fullCtxOK bool
    )
    cFull := NewRedisCache(clientFull,
        WithDelayedDoubleDelete(200*time.Millisecond),
        WithDelayedDeleteQueueSize(2),
        WithDelayedDeleteMaxRetries(0),
        WithOnError(func(cbCtx context.Context, err error) {
            fullErrMu.Lock()
            fullErrs = append(fullErrs, err)
            if cbCtx.Value(ctxKey{}) == "req-123" {
                fullCtxOK = true
            }
            fullErrMu.Unlock()
        }),
    )
    if _, err := cFull.Del(ctx, "a"); err != nil {
        t.Fatalf("Del a failed: %v", err)
    }
    storeFull.setRaw("a", "1", time.Minute)
    storeFull.setRaw("b", "2", time.Minute)
    storeFull.setRaw("c", "3", time.Minute)
    deleted, err := cFull.MDel(reqCtx, []string{"a", "b", "c"})
    if err != nil || deleted != 3 {
        t.Fatalf("MDel = %d, %v; want 3, nil", deleted, err)
    }
    fullErrMu.Lock()
    gotFullErrs := append([]error(nil), fullErrs...)
    gotFullCtxOK := fullCtxOK
    fullErrMu.Unlock()
    if len(gotFullErrs) != 1 || !errors.Is(gotFullErrs[0], cache.ErrDelayedQueueFull) || !strings.Contains(gotFullErrs[0].Error(), "dropped 1 key(s)") || !gotFullCtxOK {
        t.Fatalf("MDel overflow report: errs=%v ctxOK=%v", gotFullErrs, gotFullCtxOK)
    }
    rcFull := cFull.(*redisCache)
    rcFull.delayed.mu.Lock()
    hasA := rcFull.delayed.index["a"] != nil
    hasB := rcFull.delayed.index["b"] != nil
    hasC := rcFull.delayed.index["c"] != nil
    rcFull.delayed.mu.Unlock()
    if !hasA || !hasB || hasC {
        t.Fatalf("unexpected heap membership: a=%v b=%v c=%v; want true, true, false", hasA, hasB, hasC)
    }
    shortCtx, shortCancel := context.WithTimeout(ctx, 10*time.Millisecond)
    defer shortCancel()
    _ = cFull.Close(shortCtx)

    // 4. Background retry re-enqueue hits full heap -> wraps both ErrDelayedQueueFull and original error
    origErr := errors.New("backend fail")
    inFlightStarted := make(chan struct{}, 1)
    releaseInFlight := make(chan struct{})
    var (
        retryDropMu  sync.Mutex
        retryDropErr error
    )
    cfgRetryFull := defaultConfig()
    cfgRetryFull.delayedQueueSize = 2
    cfgRetryFull.delayedWorkers = 1
    cfgRetryFull.delayedMaxRetries = 2
    cfgRetryFull.delayedRetryBase = 10 * time.Millisecond
    cfgRetryFull.delayedRetryMax = 20 * time.Millisecond
    cfgRetryFull.onError = func(cbCtx context.Context, err error) {
        if cbCtx.Err() != nil {
            t.Errorf("retry drop callback received canceled ctx: %v", cbCtx.Err())
        }
        retryDropMu.Lock()
        retryDropErr = err
        retryDropMu.Unlock()
    }
    var execSeq atomic.Int32
    dRetryFull := newDelayedDeleter(cfgRetryFull, func(_ context.Context, keys []string) error {
        if execSeq.Add(1) == 1 {
            inFlightStarted <- struct{}{}
            <-releaseInFlight
            return origErr
        }
        return nil
    })
    dRetryFull.Enqueue(ctx, []string{"x"}, 10*time.Millisecond)
    select {
    case <-inFlightStarted:
    case <-time.After(time.Second):
        t.Fatal("in-flight batch did not start")
    }
    // Fill heap to maxSize=2 while "x" is in-flight
    dRetryFull.Enqueue(ctx, []string{"y", "z"}, 30*time.Millisecond)
    // Release "x" to fail -> retry re-enqueue drops because heap is full
    close(releaseInFlight)

    closeCtx2, cancel2 := context.WithTimeout(ctx, 2*time.Second)
    defer cancel2()
    if err := dRetryFull.Close(closeCtx2); err != nil {
        t.Fatalf("dRetryFull Close failed: %v", err)
    }
    retryDropMu.Lock()
    gotDropErr := retryDropErr
    retryDropMu.Unlock()
    if !errors.Is(gotDropErr, cache.ErrDelayedQueueFull) || !errors.Is(gotDropErr, origErr) {
        t.Fatalf("retry drop error = %v, want both ErrDelayedQueueFull and origErr", gotDropErr)
    }
}

func TestDelayedDeleteCloseBoundariesAndAbortExit(t *testing.T) {
    ctx := context.Background()

    // 1. Scheduler blocked sending to full batchCh while worker is held in exec;
    // Close timeout must make scheduler exit and close batchCh WITHOUT worker freeing a slot (#50)
    synctest.Test(t, func(t *testing.T) {
        wBusy := make(chan struct{}, 1)
        releaseExec := make(chan struct{})
        cfg1 := defaultConfig()
        cfg1.batchSize = 1
        cfg1.delayedWorkers = 1
        cfg1.delayedMaxRetries = 0
        cfg1.onError = nil
        d1 := newDelayedDeleter(cfg1, func(execCtx context.Context, _ []string) error {
            select {
            case wBusy <- struct{}{}:
            default:
            }
            <-execCtx.Done()
            <-releaseExec
            return execCtx.Err()
        })
        // batchSize=1, batchCh cap=1 -> 1st in worker, 2nd fills batchCh, 3rd blocks scheduler on send
        d1.Enqueue(ctx, []string{"k1", "k2", "k3"}, 10*time.Millisecond)
        <-wBusy
        synctest.Wait()

        shortCtx1, cancel1 := context.WithTimeout(ctx, 20*time.Millisecond)
        defer cancel1()
        if err := d1.Close(shortCtx1); !errors.Is(err, context.DeadlineExceeded) {
            t.Errorf("d1 Close = %v, want DeadlineExceeded", err)
        }
        synctest.Wait()

        // Drain the 1 buffered batch; channel must already be closed with no 3rd batch sent.
        if _, ok := <-d1.batchCh; !ok {
            t.Error("expected 1 buffered batch before channel close")
        } else {
            select {
            case extra, ok := <-d1.batchCh:
                if ok {
                    t.Errorf("scheduler sent unexpected 3rd batch after cancel: %v", extra)
                }
            default:
                t.Error("d1.batchCh was not closed by scheduler upon cancel")
            }
        }

        close(releaseExec)
        <-d1.workersDone
    })

    // 2. Heap empty while 1 batch is held in exec; scheduler already processed Close wakeup and went back to waiting;
    // Close timeout must make scheduler exit and close batchCh WITHOUT worker calling notifyWakeup (#26, #50)
    synctest.Test(t, func(t *testing.T) {
        inExec2 := make(chan struct{}, 1)
        releaseExec := make(chan struct{})
        cfg2 := defaultConfig()
        cfg2.delayedWorkers = 1
        cfg2.delayedMaxRetries = 0
        cfg2.onError = nil
        d2 := newDelayedDeleter(cfg2, func(execCtx context.Context, _ []string) error {
            select {
            case inExec2 <- struct{}{}:
            default:
            }
            <-execCtx.Done()
            <-releaseExec
            return execCtx.Err()
        })
        d2.Enqueue(ctx, []string{"only"}, 10*time.Millisecond)
        <-inExec2
        synctest.Wait()

        shortCtx2, cancel2 := context.WithTimeout(ctx, 40*time.Millisecond)
        defer cancel2()
        if err := d2.Close(shortCtx2); !errors.Is(err, context.DeadlineExceeded) {
            t.Errorf("d2 Close = %v, want DeadlineExceeded", err)
        }
        synctest.Wait()

        select {
        case extra, ok := <-d2.batchCh:
            if ok {
                t.Errorf("unexpected batch in d2.batchCh: %v", extra)
            }
        default:
            t.Error("d2.batchCh was not closed by scheduler waiting on empty heap")
        }

        close(releaseExec)
        <-d2.workersDone
    })

    // 3. Concurrent Del passes checkReady before Close finishes, then sync Del completes after Close:
    // sync Del succeeds, Enqueue silently drops, and NO ErrClosed is reported to onError (#18)
    store3, client3 := newFakeRedis(t)
    inSyncDel := make(chan struct{}, 1)
    releaseSyncDel := make(chan struct{})
    store3.beforeCmd = func(_ context.Context, cmd redis.Cmder) error {
        if strings.ToLower(cmd.Name()) == "del" {
            inSyncDel <- struct{}{}
            <-releaseSyncDel
        }
        return nil
    }
    var reportedErrs atomic.Int32
    c3 := NewRedisCache(client3,
        WithDelayedDoubleDelete(20*time.Millisecond),
        WithOnError(func(context.Context, error) { reportedErrs.Add(1) }),
    )
    delDone := make(chan error, 1)
    go func() {
        _, err := c3.Del(ctx, "race-close")
        delDone <- err
    }()
    select {
    case <-inSyncDel:
    case <-time.After(time.Second):
        t.Fatal("Del did not reach Redis")
    }
    if err := c3.Close(ctx); err != nil {
        t.Fatalf("c3 Close failed: %v", err)
    }
    close(releaseSyncDel)
    if err := <-delDone; err != nil {
        t.Fatalf("in-flight sync Del should succeed, got %v", err)
    }
    if reportedErrs.Load() != 0 {
        t.Fatalf("expected 0 onError callbacks on silent drop after Close, got %d", reportedErrs.Load())
    }
}

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool) {
    t.Helper()
    deadline := time.Now().Add(timeout)
    for time.Now().Before(deadline) {
        if cond() {
            return
        }
        time.Sleep(time.Millisecond)
    }
    t.Fatal("timed out waiting for condition")
}

type wholeBatchFailHook struct {
    failErr  error
    pipeHits atomic.Int32
    cmdHits  atomic.Int32
}

func (h *wholeBatchFailHook) DialHook(next redis.DialHook) redis.DialHook {
    return next
}

func (h *wholeBatchFailHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
    return func(ctx context.Context, cmd redis.Cmder) error {
        h.cmdHits.Add(1)
        return next(ctx, cmd)
    }
}

func (h *wholeBatchFailHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
    return func(ctx context.Context, cmds []redis.Cmder) error {
        // Intercept only the first pipeline and return a whole-batch error WITHOUT setting per-cmd errors.
        if h.pipeHits.Add(1) == 1 {
            return h.failErr
        }
        return next(ctx, cmds)
    }
}

func TestMDelWholeBatchPipelineErrorDoesNotEnqueueDelayedDelete(t *testing.T) {
    ctx := context.Background()
    store := &fakeRedis{entries: make(map[string]fakeEntry)}
    store.setRaw("A", "1", time.Minute)
    store.setRaw("B", "2", time.Minute)

    wholeErr := errors.New("pipeline intercepted before send")
    hook := &wholeBatchFailHook{failErr: wholeErr}
    // Register hook BEFORE store so it intercepts ProcessPipelineHook without setting per-cmd errors.
    cClient := redis.NewClient(&redis.Options{
        MaxRetries: -1,
    })
    cClient.AddHook(hook)
    cClient.AddHook(store)
    t.Cleanup(func() { _ = cClient.Close() })

    c := NewRedisCache(cClient,
        WithDelayedDoubleDelete(20*time.Millisecond),
        WithDelayedDeleteMaxRetries(0),
        WithOnError(nil),
    )

    deleted, err := c.MDel(ctx, []string{"A", "B"})
    if !errors.Is(err, wholeErr) {
        t.Fatalf("MDel err = %v, want %v", err, wholeErr)
    }
    if deleted != 0 {
        t.Fatalf("MDel deleted = %d, want 0", deleted)
    }

    closeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
    defer cancel()
    if err := c.Close(closeCtx); err != nil {
        t.Fatalf("Close failed: %v", err)
    }
    if got := hook.pipeHits.Load(); got != 1 {
        t.Fatalf("pipeline hits = %d, want 1 (no background delayed delete)", got)
    }
    if got := hook.cmdHits.Load(); got != 0 {
        t.Fatalf("single cmd hits = %d, want 0 (no background delayed delete)", got)
    }
    if !store.hasKey("A") || !store.hasKey("B") {
        t.Fatal("A and B must remain untouched when initial MDel pipeline failed before send")
    }
}
