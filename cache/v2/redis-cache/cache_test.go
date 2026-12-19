package redis_cache

import (
    "bytes"
    "context"
    "errors"
    "fmt"
    "log/slog"
    "net"
    "strconv"
    "strings"
    "sync"
    "sync/atomic"
    "testing"
    "time"

    "github.com/Zzaniu/tool/cache/v2"
    "github.com/redis/go-redis/v9"
)

type fakeEntry struct {
    val     string
    ttl     time.Duration
    expires time.Time
}

type fakeRedis struct {
    mu           sync.Mutex
    entries      map[string]fakeEntry
    getCalls     int
    setCalls     int
    setAttempts  atomic.Int32
    delCalls     int
    pipeCalls    int
    lastTTLs     []time.Duration
    beforeCmd    func(ctx context.Context, cmd redis.Cmder) error
    beforePipe   func(ctx context.Context, cmds []redis.Cmder) error
    afterExecute func(cmd redis.Cmder)
}

func newFakeRedis(t *testing.T) (*fakeRedis, *redis.Client) {
    t.Helper()
    store := &fakeRedis{
        entries: make(map[string]fakeEntry),
    }
    client := redis.NewClient(&redis.Options{
        MaxRetries: -1,
        Dialer: func(context.Context, string, string) (net.Conn, error) {
            return nil, errors.New("unit tests must not connect to Redis")
        },
    })
    client.AddHook(store)
    t.Cleanup(func() { _ = client.Close() })
    return store, client
}

func (f *fakeRedis) DialHook(next redis.DialHook) redis.DialHook {
    return func(ctx context.Context, network, addr string) (net.Conn, error) {
        return nil, errors.New("unit tests must not connect to Redis")
    }
}

func (f *fakeRedis) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
    return func(ctx context.Context, cmd redis.Cmder) error {
        if strings.ToLower(cmd.Name()) == "set" || strings.ToLower(cmd.Name()) == "setnx" {
            f.setAttempts.Add(1)
        }
        if err := ctx.Err(); err != nil {
            cmd.SetErr(err)
            return err
        }
        f.mu.Lock()
        before := f.beforeCmd
        f.mu.Unlock()
        if before != nil {
            if err := before(ctx, cmd); err != nil {
                cmd.SetErr(err)
                return err
            }
        }
        err := f.execCmd(cmd)
        f.mu.Lock()
        after := f.afterExecute
        f.mu.Unlock()
        if after != nil {
            after(cmd)
        }
        return err
    }
}

func (f *fakeRedis) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
    return func(ctx context.Context, cmds []redis.Cmder) error {
        if err := ctx.Err(); err != nil {
            for _, cmd := range cmds {
                cmd.SetErr(err)
            }
            return err
        }
        f.mu.Lock()
        f.pipeCalls++
        beforePipe := f.beforePipe
        beforeCmd := f.beforeCmd
        f.mu.Unlock()
        if beforePipe != nil {
            if err := beforePipe(ctx, cmds); err != nil {
                for _, cmd := range cmds {
                    if cmd.Err() == nil {
                        cmd.SetErr(err)
                    }
                }
                return err
            }
        }
        var firstErr error
        for _, cmd := range cmds {
            if beforeCmd != nil {
                if err := beforeCmd(ctx, cmd); err != nil {
                    cmd.SetErr(err)
                    if firstErr == nil {
                        firstErr = err
                    }
                    continue
                }
            }
            if err := f.execCmd(cmd); err != nil && firstErr == nil {
                firstErr = err
            }
        }
        return firstErr
    }
}

func (f *fakeRedis) execCmd(cmd redis.Cmder) error {
    f.mu.Lock()
    defer f.mu.Unlock()

    now := time.Now()
    switch c := cmd.(type) {
    case *redis.StringCmd:
        if strings.ToLower(c.Name()) != "get" {
            err := fmt.Errorf("unsupported string cmd: %s", c.Name())
            c.SetErr(err)
            return err
        }
        f.getCalls++
        key := fmt.Sprint(c.Args()[1])
        entry, ok := f.entries[key]
        if ok && !entry.expires.IsZero() && !now.Before(entry.expires) {
            delete(f.entries, key)
            ok = false
        }
        if !ok {
            c.SetErr(redis.Nil)
            return redis.Nil
        }
        c.SetVal(entry.val)
        return nil

    case *redis.StatusCmd:
        if strings.ToLower(c.Name()) != "set" {
            err := fmt.Errorf("unsupported status cmd: %s", c.Name())
            c.SetErr(err)
            return err
        }
        f.setCalls++
        key, val, ttl, nx, err := parseSetArgs(c.Args())
        if err != nil {
            c.SetErr(err)
            return err
        }
        if nx && f.existsLocked(key, now) {
            c.SetErr(redis.Nil)
            return redis.Nil
        }
        f.storeLocked(key, val, ttl, now)
        c.SetVal("OK")
        return nil

    case *redis.BoolCmd:
        name := strings.ToLower(c.Name())
        if name != "set" && name != "setnx" {
            err := fmt.Errorf("unsupported bool cmd: %s", c.Name())
            c.SetErr(err)
            return err
        }
        f.setCalls++
        key, val, ttl, nx, err := parseSetArgs(c.Args())
        if err != nil {
            c.SetErr(err)
            return err
        }
        if name == "setnx" {
            nx = true
        }
        if nx && f.existsLocked(key, now) {
            c.SetVal(false)
            return nil
        }
        f.storeLocked(key, val, ttl, now)
        c.SetVal(true)
        return nil

    case *redis.IntCmd:
        if strings.ToLower(c.Name()) != "del" {
            err := fmt.Errorf("unsupported int cmd: %s", c.Name())
            c.SetErr(err)
            return err
        }
        f.delCalls++
        var deleted int64
        for _, arg := range c.Args()[1:] {
            key := fmt.Sprint(arg)
            if entry, ok := f.entries[key]; ok {
                if entry.expires.IsZero() || now.Before(entry.expires) {
                    deleted++
                }
                delete(f.entries, key)
            }
        }
        c.SetVal(deleted)
        return nil
    default:
        err := fmt.Errorf("unsupported cmd type: %T (%s)", cmd, cmd.Name())
        cmd.SetErr(err)
        return err
    }
}

func (f *fakeRedis) existsLocked(key string, now time.Time) bool {
    entry, ok := f.entries[key]
    if !ok {
        return false
    }
    if !entry.expires.IsZero() && !now.Before(entry.expires) {
        delete(f.entries, key)
        return false
    }
    return true
}

func (f *fakeRedis) storeLocked(key, val string, ttl time.Duration, now time.Time) {
    var exp time.Time
    if ttl > 0 {
        exp = now.Add(ttl)
    }
    f.entries[key] = fakeEntry{val: val, ttl: ttl, expires: exp}
    f.lastTTLs = append(f.lastTTLs, ttl)
}

func parseSetArgs(args []any) (key, val string, ttl time.Duration, nx bool, err error) {
    key = fmt.Sprint(args[1])
    val = fmt.Sprint(args[2])
    for i := 3; i < len(args); i++ {
        flag := strings.ToLower(fmt.Sprint(args[i]))
        switch flag {
        case "ex":
            if i+1 >= len(args) {
                return "", "", 0, false, fmt.Errorf("missing ex value")
            }
            n, convErr := toInt64(args[i+1])
            if convErr != nil {
                return "", "", 0, false, convErr
            }
            ttl = time.Duration(n) * time.Second
            i++
        case "px":
            if i+1 >= len(args) {
                return "", "", 0, false, fmt.Errorf("missing px value")
            }
            n, convErr := toInt64(args[i+1])
            if convErr != nil {
                return "", "", 0, false, convErr
            }
            ttl = time.Duration(n) * time.Millisecond
            i++
        case "nx":
            nx = true
        }
    }
    return key, val, ttl, nx, nil
}

func (f *fakeRedis) setRaw(key, val string, ttl time.Duration) {
    f.mu.Lock()
    defer f.mu.Unlock()
    var exp time.Time
    if ttl > 0 {
        exp = time.Now().Add(ttl)
    }
    f.entries[key] = fakeEntry{val: val, ttl: ttl, expires: exp}
}

func (f *fakeRedis) getRaw(key string) (string, bool) {
    f.mu.Lock()
    defer f.mu.Unlock()
    if !f.existsLocked(key, time.Now()) {
        return "", false
    }
    return f.entries[key].val, true
}

func (f *fakeRedis) hasKey(key string) bool {
    _, ok := f.getRaw(key)
    return ok
}

func (f *fakeRedis) stats() (gets, sets, dels, pipes int) {
    f.mu.Lock()
    defer f.mu.Unlock()
    return f.getCalls, f.setCalls, f.delCalls, f.pipeCalls
}

func toInt64(v any) (int64, error) {
    switch x := v.(type) {
    case int:
        return int64(x), nil
    case int64:
        return x, nil
    case string:
        return strconv.ParseInt(x, 10, 64)
    default:
        return 0, fmt.Errorf("cannot convert %T to int64", v)
    }
}

func TestValidationAndNilSafety(t *testing.T) {
    ctx := context.Background()
    noopLoader := func(context.Context) (string, error) { return "v", nil }

    nilClientCache := NewRedisCache(nil, nil)
    if _, err := nilClientCache.Get(ctx, "k", noopLoader); !errors.Is(err, cache.ErrInvalidClient) {
        t.Fatalf("nil client Get = %v", err)
    }
    if err := nilClientCache.Set(ctx, "k", "v"); !errors.Is(err, cache.ErrInvalidClient) {
        t.Fatalf("nil client Set = %v", err)
    }
    if _, err := nilClientCache.MGet(ctx, "k"); !errors.Is(err, cache.ErrInvalidClient) {
        t.Fatalf("nil client MGet = %v", err)
    }
    if _, err := nilClientCache.Del(ctx, "k"); !errors.Is(err, cache.ErrInvalidClient) {
        t.Fatalf("nil client Del = %v", err)
    }
    if _, err := nilClientCache.MDel(ctx, "k"); !errors.Is(err, cache.ErrInvalidClient) {
        t.Fatalf("nil client MDel = %v", err)
    }

    _, client := newFakeRedis(t)
    c := NewRedisCache(client, WithOnError(nil))

    if _, err := c.Get(nil, "k", noopLoader); !errors.Is(err, cache.ErrInvalidContext) {
        t.Fatalf("nil ctx Get = %v", err)
    }
    if err := c.Set(nil, "k", "v"); !errors.Is(err, cache.ErrInvalidContext) {
        t.Fatalf("nil ctx Set = %v", err)
    }
    if _, err := c.MGet(nil, "k"); !errors.Is(err, cache.ErrInvalidContext) {
        t.Fatalf("nil ctx MGet = %v", err)
    }
    if _, err := c.Del(nil, "k"); !errors.Is(err, cache.ErrInvalidContext) {
        t.Fatalf("nil ctx Del = %v", err)
    }
    if _, err := c.MDel(nil, "k"); !errors.Is(err, cache.ErrInvalidContext) {
        t.Fatalf("nil ctx MDel = %v", err)
    }
    if err := c.Close(nil); !errors.Is(err, cache.ErrInvalidContext) {
        t.Fatalf("nil ctx Close = %v", err)
    }

    if _, err := c.Get(ctx, "", noopLoader); !errors.Is(err, cache.ErrInvalidKey) {
        t.Fatalf("empty key Get = %v", err)
    }
    if _, err := c.Get(ctx, "k", nil); !errors.Is(err, cache.ErrInvalidLoader) {
        t.Fatalf("nil loader Get = %v", err)
    }
    if err := c.Set(ctx, "", "v"); !errors.Is(err, cache.ErrInvalidKey) {
        t.Fatalf("empty key Set = %v", err)
    }
    if _, err := c.Del(ctx, ""); !errors.Is(err, cache.ErrInvalidKey) {
        t.Fatalf("empty key Del = %v", err)
    }

    // Invalid TTL cases
    if _, err := c.Get(ctx, "k", noopLoader, cache.WithTimeout(0)); !errors.Is(err, cache.ErrInvalidTTL) {
        t.Fatalf("zero timeout = %v", err)
    }
    if _, err := c.Get(ctx, "k", noopLoader, cache.WithTimeout(500*time.Microsecond)); !errors.Is(err, cache.ErrInvalidTTL) {
        t.Fatalf("sub-ms timeout = %v", err)
    }
    if _, err := c.Get(ctx, "k", noopLoader, cache.WithRandomTimeout(-time.Second)); !errors.Is(err, cache.ErrInvalidTTL) {
        t.Fatalf("negative random timeout = %v", err)
    }
    if _, err := c.Get(ctx, "k", noopLoader, cache.WithNotFoundTTL(-time.Second)); !errors.Is(err, cache.ErrInvalidTTL) {
        t.Fatalf("negative not-found ttl = %v", err)
    }
    if _, err := c.Get(ctx, "k", noopLoader, cache.WithNotFoundTTL(500*time.Microsecond)); !errors.Is(err, cache.ErrInvalidTTL) {
        t.Fatalf("sub-ms not-found ttl = %v", err)
    }

    // Nil call option must not panic
    if val, err := c.Get(ctx, "k-nil-opt", noopLoader, nil); err != nil || val != "v" {
        t.Fatalf("nil call opt Get = %q, %v", val, err)
    }
}

func TestTypedNilClientReturnsInvalidClient(t *testing.T) {
    ctx := context.Background()
    noopLoader := func(context.Context) (string, error) { return "v", nil }

    var typedNil *redis.Client
    rc := NewRedisCache(typedNil, WithDelayedDoubleDelete(50*time.Millisecond), WithOnError(nil)).(*redisCache)
    if rc.delayed != nil {
        t.Fatal("delayed deleter must not start for typed-nil client")
    }
    if _, err := rc.Get(ctx, "k", noopLoader); !errors.Is(err, cache.ErrInvalidClient) {
        t.Fatalf("typed-nil Get = %v, want ErrInvalidClient", err)
    }
    if err := rc.Set(ctx, "k", "v"); !errors.Is(err, cache.ErrInvalidClient) {
        t.Fatalf("typed-nil Set = %v, want ErrInvalidClient", err)
    }
    if _, err := rc.MGet(ctx, "k"); !errors.Is(err, cache.ErrInvalidClient) {
        t.Fatalf("typed-nil MGet = %v, want ErrInvalidClient", err)
    }
    if _, err := rc.Del(ctx, "k"); !errors.Is(err, cache.ErrInvalidClient) {
        t.Fatalf("typed-nil Del = %v, want ErrInvalidClient", err)
    }
    if _, err := rc.MDel(ctx, "k"); !errors.Is(err, cache.ErrInvalidClient) {
        t.Fatalf("typed-nil MDel = %v, want ErrInvalidClient", err)
    }
    if err := rc.Close(ctx); err != nil {
        t.Fatalf("typed-nil Close = %v", err)
    }
}

func TestGetHitMissSetAndLegacySentinelValue(t *testing.T) {
    ctx := context.Background()
    store, client := newFakeRedis(t)
    c := NewRedisCache(client, WithOnError(nil))

    loads := 0
    val, err := c.Get(ctx, "k1", func(context.Context) (string, error) {
        loads++
        return "-410", nil
    })
    if err != nil || val != "-410" || loads != 1 {
        t.Fatalf("first Get = %q, %v, loads=%d", val, err, loads)
    }

    // Legacy "-410" is now a normal business value, must hit cache without calling loader.
    val2, err := c.Get(ctx, "k1", func(context.Context) (string, error) {
        loads++
        return "other", nil
    })
    if err != nil || val2 != "-410" || loads != 1 {
        t.Fatalf("second Get = %q, %v, loads=%d", val2, err, loads)
    }

    if err := c.Set(ctx, "k2", "hello", cache.WithTimeout(5*time.Second), cache.WithRandomTimeout(0)); err != nil {
        t.Fatalf("Set failed: %v", err)
    }
    if got, err := c.Get(ctx, "k2", func(context.Context) (string, error) {
        t.Fatal("loader should not be called on cache hit")
        return "", nil
    }); err != nil || got != "hello" {
        t.Fatalf("Get after Set = %q, %v", got, err)
    }

    gets, sets, _, _ := store.stats()
    if gets != 3 || sets != 2 {
        t.Fatalf("unexpected stats gets=%d sets=%d", gets, sets)
    }
}

func TestGetSetNXDoesNotOverwriteConcurrentSet(t *testing.T) {
    ctx := context.Background()
    store, client := newFakeRedis(t)
    c := NewRedisCache(client, WithNotFoundTTL(30*time.Second), WithOnError(nil))

    // Case 1: slow Get returns stale value while concurrent Set writes newer value.
    started := make(chan struct{})
    release := make(chan struct{})
    done := make(chan struct{})
    var getVal string
    var getErr error
    go func() {
        defer close(done)
        getVal, getErr = c.Get(ctx, "race-val", func(context.Context) (string, error) {
            close(started)
            <-release
            return "stale-v1", nil
        })
    }()

    <-started
    if err := c.Set(ctx, "race-val", "fresh-v2"); err != nil {
        t.Fatalf("concurrent Set failed: %v", err)
    }
    close(release)
    <-done

    if getErr != nil || getVal != "stale-v1" {
        t.Fatalf("slow Get returned %q, %v", getVal, getErr)
    }
    if cached, ok := store.getRaw("race-val"); !ok || cached != "fresh-v2" {
        t.Fatalf("cached value = %q (ok=%v), want fresh-v2 (SetNX must not overwrite)", cached, ok)
    }

    // Case 2: slow Get returns ErrNotFound while concurrent Set writes valid new value.
    nfStarted := make(chan struct{})
    nfRelease := make(chan struct{})
    nfDone := make(chan struct{})
    var nfErr error
    go func() {
        defer close(nfDone)
        _, nfErr = c.Get(ctx, "race-nf", func(context.Context) (string, error) {
            close(nfStarted)
            <-nfRelease
            return "", cache.ErrNotFound
        })
    }()

    <-nfStarted
    if err := c.Set(ctx, "race-nf", "newly-created"); err != nil {
        t.Fatalf("concurrent Set for race-nf failed: %v", err)
    }
    close(nfRelease)
    <-nfDone

    if !errors.Is(nfErr, cache.ErrNotFound) {
        t.Fatalf("slow Get err = %v, want ErrNotFound", nfErr)
    }
    // Subsequent Get must see the real value instead of ErrNotFound placeholder.
    got, err := c.Get(ctx, "race-nf", func(context.Context) (string, error) {
        t.Fatal("loader should not be called; real value should remain cached")
        return "", nil
    })
    if err != nil || got != "newly-created" {
        t.Fatalf("subsequent Get = %q, %v; want newly-created, nil", got, err)
    }
}

func TestDefaultOnErrorUsesSlogAndCanDisable(t *testing.T) {
    ctx := context.Background()
    origLogger := slog.Default()
    t.Cleanup(func() { slog.SetDefault(origLogger) })

    var buf bytes.Buffer
    slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))

    store, client := newFakeRedis(t)
    store.beforeCmd = func(_ context.Context, cmd redis.Cmder) error {
        if strings.ToLower(cmd.Name()) == "set" {
            return errors.New("oom")
        }
        return nil
    }

    // Default config logs non-fatal write-back error via slog without leaking value
    cDefault := NewRedisCache(client)
    val, err := cDefault.Get(ctx, "secret-key", func(context.Context) (string, error) {
        return "super-secret-value", nil
    })
    if err != nil || val != "super-secret-value" {
        t.Fatalf("Get = %q, %v", val, err)
    }
    logged := buf.String()
    if !strings.Contains(logged, "redis cache non-fatal error") || !strings.Contains(logged, "oom") {
        t.Fatalf("expected slog warning, got %q", logged)
    }
    if strings.Contains(logged, "super-secret-value") {
        t.Fatalf("slog warning must not leak business value: %q", logged)
    }

    // WithOnError(nil) explicitly silences default slog output
    buf.Reset()
    cSilent := NewRedisCache(client, WithOnError(nil))
    if _, err := cSilent.Get(ctx, "silent-key", func(context.Context) (string, error) {
        return "v", nil
    }); err != nil {
        t.Fatalf("silent Get = %v", err)
    }
    if buf.Len() != 0 {
        t.Fatalf("expected no slog output with WithOnError(nil), got %q", buf.String())
    }
}

func TestDefaultFlightTimeoutProvidesDeadline(t *testing.T) {
    ctx := context.Background()
    _, client := newFakeRedis(t)

    // Default flightTimeout (30s) attaches a deadline to loader ctx
    cDefault := NewRedisCache(client, WithOnError(nil))
    var hasDeadline bool
    var remaining time.Duration
    _, err := cDefault.Get(ctx, "k-default-deadline", func(loadCtx context.Context) (string, error) {
        dl, ok := loadCtx.Deadline()
        hasDeadline = ok
        if ok {
            remaining = time.Until(dl)
        }
        return "ok", nil
    })
    if err != nil {
        t.Fatalf("Get failed: %v", err)
    }
    if !hasDeadline || remaining <= 20*time.Second || remaining > 31*time.Second {
        t.Fatalf("default flight deadline: has=%v remaining=%v, want ~30s", hasDeadline, remaining)
    }

    // WithFlightTimeout(0) disables default upper-bound deadline
    cNoTimeout := NewRedisCache(client, WithFlightTimeout(0), WithOnError(nil))
    hasDeadline = true
    _, err = cNoTimeout.Get(ctx, "k-no-deadline", func(loadCtx context.Context) (string, error) {
        _, hasDeadline = loadCtx.Deadline()
        return "ok", nil
    })
    if err != nil {
        t.Fatalf("Get with flightTimeout=0 failed: %v", err)
    }
    if hasDeadline {
        t.Fatal("expected no deadline when WithFlightTimeout(0) is set")
    }
}

func TestRandomTimeoutActuallyRandomizes(t *testing.T) {
    ctx := context.Background()
    store, client := newFakeRedis(t)
    c := NewRedisCache(client, WithOnError(nil))

    base := 10 * time.Second
    jitter := 5 * time.Second
    const samples = 30

    for i := range samples {
        key := fmt.Sprintf("rand:%d", i)
        if err := c.Set(ctx, key, "v", cache.WithTimeout(base), cache.WithRandomTimeout(jitter)); err != nil {
            t.Fatalf("Set failed: %v", err)
        }
    }

    store.mu.Lock()
    ttls := append([]time.Duration(nil), store.lastTTLs...)
    store.mu.Unlock()

    unique := make(map[time.Duration]struct{})
    for _, ttl := range ttls {
        if ttl < base || ttl >= base+jitter {
            t.Fatalf("ttl %v out of range [%v, %v)", ttl, base, base+jitter)
        }
        unique[ttl] = struct{}{}
    }
    if len(unique) < 2 {
        t.Fatalf("expected randomized TTLs across %d samples, got only %v", samples, unique)
    }

    // Zero jitter should produce exact base TTL.
    store.mu.Lock()
    store.lastTTLs = nil
    store.mu.Unlock()
    if err := c.Set(ctx, "exact", "v", cache.WithTimeout(base), cache.WithRandomTimeout(0)); err != nil {
        t.Fatalf("Set exact failed: %v", err)
    }
    store.mu.Lock()
    gotExact := store.lastTTLs[0]
    store.mu.Unlock()
    if gotExact != base {
        t.Fatalf("exact ttl = %v, want %v", gotExact, base)
    }
}

func TestConcurrentDifferentKeysNoRace(t *testing.T) {
    ctx := context.Background()
    _, client := newFakeRedis(t)
    c := NewRedisCache(client, WithDefaultTimeout(time.Minute), WithDefaultRandomTimeout(30*time.Second), WithOnError(nil))

    const workers = 32
    var wg sync.WaitGroup
    wg.Add(workers)
    for i := range workers {
        go func(id int) {
            defer wg.Done()
            for j := range 20 {
                key := fmt.Sprintf("k:%d:%d", id, j)
                val, err := c.Get(ctx, key, func(context.Context) (string, error) {
                    return fmt.Sprintf("v:%d:%d", id, j), nil
                })
                if err != nil || val != fmt.Sprintf("v:%d:%d", id, j) {
                    t.Errorf("Get(%s) = %q, %v", key, val, err)
                    return
                }
                if _, err := c.Del(ctx, key); err != nil {
                    t.Errorf("Del(%s) = %v", key, err)
                    return
                }
            }
        }(i)
    }
    wg.Wait()
}

func TestSingleflightDeduplication(t *testing.T) {
    ctx := context.Background()
    _, client := newFakeRedis(t)
    c := NewRedisCache(client, WithOnError(nil))

    var loads atomic.Int32
    started := make(chan struct{}, 1)
    release := make(chan struct{})

    const callers = 16
    var wg sync.WaitGroup
    wg.Add(callers)
    errs := make(chan error, callers)

    for range callers {
        go func() {
            defer wg.Done()
            val, err := c.Get(ctx, "hot", func(context.Context) (string, error) {
                if loads.Add(1) == 1 {
                    started <- struct{}{}
                }
                <-release
                return "hot-value", nil
            })
            if err != nil || val != "hot-value" {
                errs <- fmt.Errorf("got %q, %v", val, err)
            }
        }()
    }

    <-started
    time.Sleep(20 * time.Millisecond)
    close(release)
    wg.Wait()
    close(errs)

    for err := range errs {
        t.Fatal(err)
    }
    if got := loads.Load(); got != 1 {
        t.Fatalf("loader calls = %d, want 1", got)
    }
}

func TestSingleflightLeaderCancelDoesNotAbortWaiter(t *testing.T) {
    _, client := newFakeRedis(t)
    c := NewRedisCache(client, WithOnError(nil))

    loaderStarted := make(chan struct{})
    releaseLoader := make(chan struct{})
    var flightCanceled atomic.Bool

    loader := func(loadCtx context.Context) (string, error) {
        close(loaderStarted)
        select {
        case <-releaseLoader:
            return "fresh", nil
        case <-loadCtx.Done():
            flightCanceled.Store(true)
            return "", loadCtx.Err()
        }
    }

    leaderCtx, leaderCancel := context.WithCancel(context.Background())
    leaderErrCh := make(chan error, 1)
    go func() {
        _, err := c.Get(leaderCtx, "shared", loader)
        leaderErrCh <- err
    }()

    <-loaderStarted

    waiterResCh := make(chan string, 1)
    waiterErrCh := make(chan error, 1)
    go func() {
        v, err := c.Get(context.Background(), "shared", loader)
        waiterResCh <- v
        waiterErrCh <- err
    }()

    // Wait until waiter joins the in-flight call.
    time.Sleep(20 * time.Millisecond)
    leaderCancel()

    if err := <-leaderErrCh; !errors.Is(err, context.Canceled) {
        t.Fatalf("leader err = %v, want context.Canceled", err)
    }

    close(releaseLoader)
    if err := <-waiterErrCh; err != nil {
        t.Fatalf("waiter err = %v, want nil", err)
    }
    if val := <-waiterResCh; val != "fresh" {
        t.Fatalf("waiter val = %q, want fresh", val)
    }
    if flightCanceled.Load() {
        t.Fatal("flightCtx should not have been canceled while waiter remained")
    }
}

func TestSingleflightAllWaitersCancelAbortsLoader(t *testing.T) {
    _, client := newFakeRedis(t)
    c := NewRedisCache(client, WithOnError(nil))

    loaderStarted := make(chan struct{})
    loaderCanceled := make(chan struct{})

    loader := func(loadCtx context.Context) (string, error) {
        close(loaderStarted)
        <-loadCtx.Done()
        close(loaderCanceled)
        return "", loadCtx.Err()
    }

    ctx1, cancel1 := context.WithCancel(context.Background())
    ctx2, cancel2 := context.WithCancel(context.Background())
    err1Ch := make(chan error, 1)
    err2Ch := make(chan error, 1)

    go func() {
        _, err := c.Get(ctx1, "abort-key", loader)
        err1Ch <- err
    }()
    <-loaderStarted

    go func() {
        _, err := c.Get(ctx2, "abort-key", loader)
        err2Ch <- err
    }()
    time.Sleep(20 * time.Millisecond)

    // Cancel first caller: loader must still be running.
    cancel1()
    if err := <-err1Ch; !errors.Is(err, context.Canceled) {
        t.Fatalf("caller 1 err = %v", err)
    }
    select {
    case <-loaderCanceled:
        t.Fatal("loader canceled prematurely while caller 2 is still waiting")
    case <-time.After(20 * time.Millisecond):
    }

    // Cancel second (last) caller: loader must be canceled promptly.
    cancel2()
    if err := <-err2Ch; !errors.Is(err, context.Canceled) {
        t.Fatalf("caller 2 err = %v", err)
    }
    select {
    case <-loaderCanceled:
    case <-time.After(time.Second):
        t.Fatal("loader was not canceled after all waiters canceled")
    }

    // Subsequent caller should start a fresh flight and succeed.
    val, err := c.Get(context.Background(), "abort-key", func(context.Context) (string, error) {
        return "recovered", nil
    })
    if err != nil || val != "recovered" {
        t.Fatalf("subsequent Get = %q, %v", val, err)
    }
}

func TestSingleflightPanicAndFlightTimeout(t *testing.T) {
    _, client := newFakeRedis(t)
    c := NewRedisCache(client, WithFlightTimeout(50*time.Millisecond), WithOnError(nil))

    // Panic recovery
    if _, err := c.Get(context.Background(), "panic-key", func(context.Context) (string, error) {
        panic("boom")
    }); err == nil || !strings.Contains(err.Error(), "boom") {
        t.Fatalf("expected panic error, got %v", err)
    }

    // Subsequent call on same key works cleanly
    if val, err := c.Get(context.Background(), "panic-key", func(context.Context) (string, error) {
        return "ok", nil
    }); err != nil || val != "ok" {
        t.Fatalf("after panic Get = %q, %v", val, err)
    }

    // Flight timeout
    _, err := c.Get(context.Background(), "slow-key", func(loadCtx context.Context) (string, error) {
        <-loadCtx.Done()
        return "", loadCtx.Err()
    })
    if !errors.Is(err, context.DeadlineExceeded) {
        t.Fatalf("flight timeout err = %v, want DeadlineExceeded", err)
    }
}

func TestGetWriteBackAndReadErrorPolicies(t *testing.T) {
    ctx := context.Background()
    redisDown := errors.New("redis down")

    // 1. Write-back SETNX fails -> still returns DB result and reports error via OnError
    store, client := newFakeRedis(t)
    var reported []error
    c := NewRedisCache(client, WithOnError(func(_ context.Context, err error) {
        reported = append(reported, err)
    }))
    store.beforeCmd = func(_ context.Context, cmd redis.Cmder) error {
        if strings.ToLower(cmd.Name()) == "set" {
            return redisDown
        }
        return nil
    }
    val, err := c.Get(ctx, "k-write-fail", func(context.Context) (string, error) {
        return "from-db", nil
    })
    if err != nil || val != "from-db" {
        t.Fatalf("Get on SETNX failure = %q, %v; want from-db, nil", val, err)
    }
    if len(reported) != 1 || !errors.Is(reported[0], redisDown) {
        t.Fatalf("reported errors = %v, want redisDown", reported)
    }

    // 2. Read GET fails -> default fails fast without calling loader
    store.beforeCmd = func(_ context.Context, cmd redis.Cmder) error {
        if strings.ToLower(cmd.Name()) == "get" {
            return redisDown
        }
        return nil
    }
    loaderCalled := false
    _, err = c.Get(ctx, "k-read-fail", func(context.Context) (string, error) {
        loaderCalled = true
        return "from-db", nil
    })
    if !errors.Is(err, redisDown) || loaderCalled {
        t.Fatalf("default read failure = %v, loaderCalled=%v", err, loaderCalled)
    }

    // 3. Read GET fails with per-call fallback -> reports error and calls loader
    reported = nil
    val, err = c.Get(ctx, "k-read-fallback", func(context.Context) (string, error) {
        loaderCalled = true
        return "fallback-db", nil
    }, cache.WithFallbackOnCacheError(true))
    if err != nil || val != "fallback-db" || !loaderCalled {
        t.Fatalf("fallback read = %q, %v, loaderCalled=%v", val, err, loaderCalled)
    }
    if len(reported) != 1 || !errors.Is(reported[0], redisDown) {
        t.Fatalf("fallback reported = %v", reported)
    }

    // 4. Instance-level fallback
    reported = nil
    cFallback := NewRedisCache(client,
        WithFallbackOnCacheError(true),
        WithOnError(func(_ context.Context, err error) { reported = append(reported, err) }),
    )
    val, err = cFallback.Get(ctx, "k-inst-fallback", func(context.Context) (string, error) {
        return "inst-db", nil
    })
    if err != nil || val != "inst-db" || len(reported) != 1 {
        t.Fatalf("instance fallback = %q, %v, reported=%v", val, err, reported)
    }
}

func TestNotFoundCachingAndPlaceholderConflict(t *testing.T) {
    ctx := context.Background()
    store, client := newFakeRedis(t)

    // 1. Default: NotFound caching disabled
    cDefault := NewRedisCache(client, WithOnError(nil))
    loads := 0
    for range 2 {
        _, err := cDefault.Get(ctx, "nf-disabled", func(context.Context) (string, error) {
            loads++
            return "", cache.ErrNotFound
        })
        if !errors.Is(err, cache.ErrNotFound) {
            t.Fatalf("expected ErrNotFound, got %v", err)
        }
    }
    if loads != 2 || store.hasKey("nf-disabled") {
        t.Fatalf("disabled NotFound should not cache: loads=%d, hasKey=%v", loads, store.hasKey("nf-disabled"))
    }

    // 2. Enabled with custom placeholder & TTL
    var reported []error
    cNF := NewRedisCache(client,
        WithNotFoundTTL(10*time.Second),
        WithNotFoundPlaceholder("__custom_nf__"),
        WithDefaultRandomTimeout(90*time.Second),
        WithOnError(func(_ context.Context, err error) { reported = append(reported, err) }),
    )

    loads = 0
    for range 2 {
        _, err := cNF.Get(ctx, "nf-enabled", func(context.Context) (string, error) {
            loads++
            return "", cache.ErrNotFound
        })
        if !errors.Is(err, cache.ErrNotFound) {
            t.Fatalf("expected ErrNotFound, got %v", err)
        }
    }
    if loads != 1 {
        t.Fatalf("enabled NotFound loader calls = %d, want 1", loads)
    }
    // Verify NotFound TTL jitter is bounded within [10s, 12s)
    store.mu.Lock()
    nfEntry := store.entries["nf-enabled"]
    store.mu.Unlock()
    if nfEntry.val != "__custom_nf__" || nfEntry.ttl < 10*time.Second || nfEntry.ttl >= 12*time.Second {
        t.Fatalf("unexpected NotFound entry: %+v", nfEntry)
    }

    // 3. Set rejects placeholder conflict
    if err := cNF.Set(ctx, "conflict-set", "__custom_nf__"); !errors.Is(err, cache.ErrPlaceholderConflict) {
        t.Fatalf("Set placeholder conflict err = %v", err)
    }

    // 4. Get loader returning placeholder skips caching and reports conflict
    val, err := cNF.Get(ctx, "conflict-get", func(context.Context) (string, error) {
        return "__custom_nf__", nil
    })
    if err != nil || val != "__custom_nf__" {
        t.Fatalf("Get placeholder conflict = %q, %v", val, err)
    }
    if store.hasKey("conflict-get") {
        t.Fatal("conflicting value must not be cached")
    }
    if len(reported) != 1 || !errors.Is(reported[0], cache.ErrPlaceholderConflict) {
        t.Fatalf("expected ErrPlaceholderConflict reported, got %v", reported)
    }

    // 5. Disabling placeholder via "" allows storing default placeholder literally
    cNoPlaceholder := NewRedisCache(client, WithNotFoundPlaceholder(""), WithOnError(nil))
    if err := cNoPlaceholder.Set(ctx, "literal-default", DefaultNotFoundPlaceholder); err != nil {
        t.Fatalf("Set with disabled placeholder failed: %v", err)
    }
    got, err := cNoPlaceholder.Get(ctx, "literal-default", func(context.Context) (string, error) {
        t.Fatal("should hit cache")
        return "", nil
    })
    if err != nil || got != DefaultNotFoundPlaceholder {
        t.Fatalf("Get with disabled placeholder = %q, %v", got, err)
    }
}

func TestMGetStructuredDedupChunkingAndErrorHandling(t *testing.T) {
    ctx := context.Background()
    store, client := newFakeRedis(t)
    c := NewRedisCache(client, WithBatchSize(2), WithOnError(nil))

    // Empty keys -> empty map, zero Redis calls
    emptyRes, err := c.MGet(ctx)
    if err != nil || len(emptyRes) != 0 {
        t.Fatalf("empty MGet = %v, %v", emptyRes, err)
    }
    if _, _, _, pipes := store.stats(); pipes != 0 {
        t.Fatalf("empty MGet should not call pipeline, got %d", pipes)
    }

    // Empty key inside list -> ErrInvalidKey
    if _, err := c.MGet(ctx, "a", ""); !errors.Is(err, cache.ErrInvalidKey) {
        t.Fatalf("MGet empty key err = %v", err)
    }

    store.setRaw("k1", "v1", time.Minute)
    store.setRaw("k2", DefaultNotFoundPlaceholder, time.Minute)
    store.setRaw("k4", "v4", time.Minute)

    // 4 unique keys with batchSize=2 -> 2 pipelines, duplicates deduplicated
    res, err := c.MGet(ctx, "k1", "k2", "k3", "k1", "k4", "k3")
    if err != nil {
        t.Fatalf("MGet failed: %v", err)
    }
    if len(res) != 4 {
        t.Fatalf("MGet len = %d, want 4", len(res))
    }
    if !res["k1"].Hit() || res["k1"].Value != "v1" {
        t.Fatalf("k1 = %+v", res["k1"])
    }
    if !res["k2"].NotFound() {
        t.Fatalf("k2 = %+v, want NotFound", res["k2"])
    }
    if !res["k3"].Miss() {
        t.Fatalf("k3 = %+v, want Miss", res["k3"])
    }
    if !res["k4"].Hit() || res["k4"].Value != "v4" {
        t.Fatalf("k4 = %+v", res["k4"])
    }
    gets, _, _, pipes := store.stats()
    if gets != 4 || pipes != 2 {
        t.Fatalf("stats gets=%d pipes=%d, want 4 and 2", gets, pipes)
    }

    // Real Redis error after a redis.Nil in same pipeline must NOT be masked
    boom := errors.New("slot moved")
    store.beforeCmd = func(_ context.Context, cmd redis.Cmder) error {
        if strings.ToLower(cmd.Name()) == "get" && fmt.Sprint(cmd.Args()[1]) == "k-err" {
            return boom
        }
        return nil
    }
    if resErr, err := c.MGet(ctx, "k-miss-first", "k-err"); resErr != nil || !errors.Is(err, boom) {
        t.Fatalf("MGet mixed nil+err = %v, %v; want nil, %v", resErr, err, boom)
    }
}

func TestDelNoSingleflightAndMDelChunking(t *testing.T) {
    ctx := context.Background()
    store, client := newFakeRedis(t)
    c := NewRedisCache(client, WithBatchSize(2), WithOnError(nil))

    // Del non-existent key returns false and does NOT create any key
    existed, err := c.Del(ctx, "absent")
    if err != nil || existed || store.hasKey("absent") {
        t.Fatalf("Del absent = %v, %v, hasKey=%v", existed, err, store.hasKey("absent"))
    }

    store.setRaw("present", "v", time.Minute)
    existed, err = c.Del(ctx, "present")
    if err != nil || !existed || store.hasKey("present") {
        t.Fatalf("Del present = %v, %v", existed, err)
    }

    // Verify concurrent Del calls are NOT coalesced by singleflight
    firstInDel := make(chan struct{})
    releaseFirst := make(chan struct{})
    var delSeq atomic.Int32
    store.beforeCmd = func(_ context.Context, cmd redis.Cmder) error {
        if strings.ToLower(cmd.Name()) == "del" && delSeq.Add(1) == 1 {
            close(firstInDel)
            <-releaseFirst
        }
        return nil
    }
    var wg sync.WaitGroup
    wg.Add(2)
    go func() {
        defer wg.Done()
        _, _ = c.Del(ctx, "concurrent-del")
    }()
    <-firstInDel
    go func() {
        defer wg.Done()
        _, _ = c.Del(ctx, "concurrent-del")
    }()
    time.Sleep(20 * time.Millisecond)
    close(releaseFirst)
    wg.Wait()
    if got := delSeq.Load(); got != 2 {
        t.Fatalf("concurrent Del executed %d times, want 2 (no singleflight)", got)
    }
    store.beforeCmd = nil

    // MDel empty, invalid, dedup, chunking
    if n, err := c.MDel(ctx); err != nil || n != 0 {
        t.Fatalf("empty MDel = %d, %v", n, err)
    }
    if _, err := c.MDel(ctx, "a", ""); !errors.Is(err, cache.ErrInvalidKey) {
        t.Fatalf("MDel empty key = %v", err)
    }
    store.setRaw("d1", "1", time.Minute)
    store.setRaw("d2", "2", time.Minute)
    store.setRaw("d3", "3", time.Minute)
    n, err := c.MDel(ctx, "d1", "d2", "d1", "d3", "d-missing")
    if err != nil || n != 3 {
        t.Fatalf("MDel = %d, %v, want 3", n, err)
    }
}

func TestCloseRejectsSubsequentOperations(t *testing.T) {
    ctx := context.Background()
    store, client := newFakeRedis(t)
    noopLoader := func(context.Context) (string, error) { return "v", nil }

    // Even when delayed double delete is disabled, Close closes the instance
    c := NewRedisCache(client, WithOnError(nil))
    if err := c.Close(ctx); err != nil {
        t.Fatalf("Close failed: %v", err)
    }
    if err := c.Close(ctx); err != nil {
        t.Fatalf("second Close failed: %v", err)
    }

    if _, err := c.Get(ctx, "k", noopLoader); !errors.Is(err, cache.ErrClosed) {
        t.Fatalf("Get after Close = %v, want ErrClosed", err)
    }
    if err := c.Set(ctx, "k", "v"); !errors.Is(err, cache.ErrClosed) {
        t.Fatalf("Set after Close = %v, want ErrClosed", err)
    }
    if _, err := c.MGet(ctx, "k"); !errors.Is(err, cache.ErrClosed) {
        t.Fatalf("MGet after Close = %v, want ErrClosed", err)
    }
    if _, err := c.Del(ctx, "k"); !errors.Is(err, cache.ErrClosed) {
        t.Fatalf("Del after Close = %v, want ErrClosed", err)
    }
    if _, err := c.MDel(ctx, "k"); !errors.Is(err, cache.ErrClosed) {
        t.Fatalf("MDel after Close = %v, want ErrClosed", err)
    }

    // Underlying external client was never hit after Close and remains usable directly
    gets, sets, dels, pipes := store.stats()
    if gets != 0 || sets != 0 || dels != 0 || pipes != 0 {
        t.Fatalf("expected 0 Redis calls after Close, got gets=%d sets=%d dels=%d pipes=%d", gets, sets, dels, pipes)
    }
    if err := client.Set(ctx, "ext", "ok", time.Minute).Err(); err != nil {
        t.Fatalf("external client should remain usable after cache Close: %v", err)
    }
}

func TestDelayedDoubleDeleteAndGracefulClose(t *testing.T) {
    ctx := context.Background()
    store, client := newFakeRedis(t)

    // 1. Disabled by default: delayed is nil
    cOff := NewRedisCache(client, WithOnError(nil)).(*redisCache)
    if cOff.delayed != nil {
        t.Fatal("delayed deleter should be nil when disabled")
    }
    if err := cOff.Close(ctx); err != nil {
        t.Fatalf("Close when disabled = %v", err)
    }

    // 2. Enabled: executes second delete after delay
    cOn := NewRedisCache(client,
        WithDelayedDoubleDelete(40*time.Millisecond),
        WithDelayedDeleteWorkers(2),
        WithOnError(nil),
    )

    store.setRaw("race-key", "v1", time.Minute)
    if _, err := cOn.Del(ctx, "race-key"); err != nil {
        t.Fatalf("Del failed: %v", err)
    }
    // Simulate slow reader writing stale value right after first Del
    store.setRaw("race-key", "stale-v1", time.Minute)

    // Wait for delayed second delete (or drain via Close)
    closeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
    defer cancel()
    if err := cOn.Close(closeCtx); err != nil {
        t.Fatalf("Close failed: %v", err)
    }
    if store.hasKey("race-key") {
        t.Fatal("stale-v1 should have been removed by delayed double delete before Close returned")
    }

    // Idempotent Close
    if err := cOn.Close(ctx); err != nil {
        t.Fatalf("second Close failed: %v", err)
    }
}

func TestDelayedDoubleDeleteMDelAndQueueFull(t *testing.T) {
    ctx := context.Background()
    store, client := newFakeRedis(t)

    var errMu sync.Mutex
    var reported []error
    recordErr := func(_ context.Context, err error) {
        errMu.Lock()
        reported = append(reported, err)
        errMu.Unlock()
    }

    // Queue size 1, 1 worker, relatively long delay so queue fills up deterministically.
    c := NewRedisCache(client,
        WithDelayedDoubleDelete(80*time.Millisecond),
        WithDelayedDeleteQueueSize(1),
        WithDelayedDeleteWorkers(1),
        WithOnError(recordErr),
    )

    // Fire 5 deletes rapidly: worker grabs 1st, 2nd sits in buffer, remaining overflow non-blockingly.
    for i := range 5 {
        key := fmt.Sprintf("q:%d", i)
        store.setRaw(key, "v", time.Minute)
        if _, err := c.Del(ctx, key); err != nil {
            t.Fatalf("Del %s failed: %v", key, err)
        }
    }

    errMu.Lock()
    queueFullCount := 0
    for _, err := range reported {
        if errors.Is(err, cache.ErrDelayedQueueFull) {
            queueFullCount++
        }
    }
    errMu.Unlock()
    if queueFullCount == 0 {
        t.Fatalf("expected ErrDelayedQueueFull to be reported, got %v", reported)
    }

    // Close with short timeout returns DeadlineExceeded
    shortCtx, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
    defer cancel()
    if err := c.Close(shortCtx); !errors.Is(err, context.DeadlineExceeded) {
        t.Fatalf("Close short timeout = %v, want DeadlineExceeded", err)
    }

    // Del after Close returns ErrClosed directly without touching Redis
    store.setRaw("after-close", "v", time.Minute)
    if ok, err := c.Del(ctx, "after-close"); ok || !errors.Is(err, cache.ErrClosed) {
        t.Fatalf("Del after Close = %v, %v; want false, ErrClosed", ok, err)
    }
    if !store.hasKey("after-close") {
        t.Fatal("Del after Close must not touch Redis")
    }
}

func TestDelayedDoubleDeleteConcurrentDelAndClose(t *testing.T) {
    ctx := context.Background()
    _, client := newFakeRedis(t)

    c := NewRedisCache(client,
        WithDelayedDoubleDelete(5*time.Millisecond),
        WithDelayedDeleteQueueSize(64),
        WithDelayedDeleteWorkers(2),
        WithOnError(nil),
    )

    var wg sync.WaitGroup
    for i := range 16 {
        wg.Add(1)
        go func(id int) {
            defer wg.Done()
            for j := range 20 {
                _, err := c.Del(ctx, fmt.Sprintf("k:%d:%d", id, j))
                if err != nil && !errors.Is(err, cache.ErrClosed) {
                    t.Errorf("unexpected Del error: %v", err)
                    return
                }
            }
        }(i)
    }
    time.Sleep(5 * time.Millisecond)
    closeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
    defer cancel()
    if err := c.Close(closeCtx); err != nil {
        t.Fatalf("Close failed: %v", err)
    }
    wg.Wait()
}

func TestDelayedDeleteOnErrorReceivesUncanceledCtxAndConcurrentCloseAbort(t *testing.T) {
    ctx := context.Background()

    // 1. Delayed delete error callback receives non-canceled context
    store, client := newFakeRedis(t)
    var cbCtxErr atomic.Value
    cbCalled := make(chan struct{}, 1)
    var delCount atomic.Int32
    store.beforeCmd = func(_ context.Context, cmd redis.Cmder) error {
        if strings.ToLower(cmd.Name()) == "del" && delCount.Add(1) == 2 {
            return errors.New("delayed del failed")
        }
        return nil
    }
    c1 := NewRedisCache(client,
        WithDelayedDoubleDelete(15*time.Millisecond),
        WithOnError(func(cbCtx context.Context, err error) {
            if cbCtx.Err() != nil {
                cbCtxErr.Store(cbCtx.Err())
            } else {
                cbCtxErr.Store(errors.New("ok-uncanceled"))
            }
            select {
            case cbCalled <- struct{}{}:
            default:
            }
        }),
    )
    if _, err := c1.Del(ctx, "k-err-ctx"); err != nil {
        t.Fatalf("Del failed: %v", err)
    }
    select {
    case <-cbCalled:
    case <-time.After(time.Second):
        t.Fatal("OnError was not called on delayed delete failure")
    }
    if v := cbCtxErr.Load(); v == nil || v.(error).Error() != "ok-uncanceled" {
        t.Fatalf("OnError received canceled ctx: %v", v)
    }
    _ = c1.Close(ctx)

    // 2. Concurrent short-timeout Close aborting drain must not make long-timeout Close return nil
    _, client2 := newFakeRedis(t)
    c2 := NewRedisCache(client2,
        WithDelayedDoubleDelete(200*time.Millisecond),
        WithOnError(nil),
    )
    if _, err := c2.Del(ctx, "k-slow-drain"); err != nil {
        t.Fatalf("Del failed: %v", err)
    }

    longErrCh := make(chan error, 1)
    go func() {
        longCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
        defer cancel()
        longErrCh <- c2.Close(longCtx)
    }()

    time.Sleep(15 * time.Millisecond)
    shortCtx, shortCancel := context.WithTimeout(ctx, 10*time.Millisecond)
    defer shortCancel()
    if err := c2.Close(shortCtx); !errors.Is(err, context.DeadlineExceeded) {
        t.Fatalf("short Close = %v, want DeadlineExceeded", err)
    }
    if err := <-longErrCh; !errors.Is(err, context.DeadlineExceeded) {
        t.Fatalf("long Close after short abort = %v, want DeadlineExceeded (must not return nil)", err)
    }
}

func TestMDelPartialFailureCountsAndEnqueuesSucceededKeys(t *testing.T) {
    ctx := context.Background()
    store, client := newFakeRedis(t)
    store.setRaw("A", "1", time.Minute)
    store.setRaw("B", "2", time.Minute)
    store.setRaw("C", "3", time.Minute)
    // D does not exist initially (DEL succeeds returning 0)

    midErr := errors.New("B failed")
    var failB atomic.Bool
    failB.Store(true)
    store.beforeCmd = func(_ context.Context, cmd redis.Cmder) error {
        if failB.Load() && strings.ToLower(cmd.Name()) == "del" && fmt.Sprint(cmd.Args()[1]) == "B" {
            return midErr
        }
        return nil
    }

    c := NewRedisCache(client,
        WithDelayedDoubleDelete(30*time.Millisecond),
        WithOnError(nil),
    )

    deleted, err := c.MDel(ctx, "A", "B", "C", "D")
    if !errors.Is(err, midErr) {
        t.Fatalf("MDel err = %v, want %v", err, midErr)
    }
    if deleted != 2 {
        t.Fatalf("MDel confirmed deleted = %d, want 2 (A and C)", deleted)
    }

    // Re-inject stale values on A, B, C, D to verify delayed delete removes A, C, D (not B)
    failB.Store(false)
    store.setRaw("A", "stale-A", time.Minute)
    store.setRaw("B", "keep-B", time.Minute)
    store.setRaw("C", "stale-C", time.Minute)
    store.setRaw("D", "stale-D", time.Minute)

    closeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
    defer cancel()
    if err := c.Close(closeCtx); err != nil {
        t.Fatalf("Close failed: %v", err)
    }
    if store.hasKey("A") || store.hasKey("C") || store.hasKey("D") {
        t.Fatalf("expected A, C, D deleted by delayed double delete (A=%v C=%v D=%v)",
            store.hasKey("A"), store.hasKey("C"), store.hasKey("D"))
    }
    if !store.hasKey("B") {
        t.Fatal("failed key B should not have been enqueued for delayed delete")
    }
}

func TestFlightTimeoutUnblocksUncancelableLoaderAndSkipsLateWriteBack(t *testing.T) {
    cases := []struct {
        name    string
        loadVal string
        loadErr error
    }{
        {name: "late-normal-value", loadVal: "stale-from-old", loadErr: nil},
        {name: "late-not-found-placeholder", loadVal: "", loadErr: cache.ErrNotFound},
    }

    for _, tc := range cases {
        t.Run(tc.name, func(t *testing.T) {
            store, client := newFakeRedis(t)
            rc := NewRedisCache(client,
                WithFlightTimeout(40*time.Millisecond),
                WithNotFoundTTL(30*time.Second),
                WithOnError(nil),
            ).(*redisCache)

            oldStarted := make(chan struct{})
            releaseOld := make(chan struct{})

            // 1. Old loader ignores ctx cancellation completely
            oldErrCh := make(chan error, 1)
            go func() {
                _, err := rc.Get(context.Background(), "stuck-key", func(context.Context) (string, error) {
                    close(oldStarted)
                    <-releaseOld
                    return tc.loadVal, tc.loadErr
                })
                oldErrCh <- err
            }()
            <-oldStarted

            // Grab the active old flightCall so we can deterministically wait for its goroutine exit
            rc.flight.mu.Lock()
            oldCall := rc.flight.calls["stuck-key"]
            rc.flight.mu.Unlock()
            if oldCall == nil {
                t.Fatal("expected active old flightCall")
            }

            // Waiter must unblock promptly with DeadlineExceeded
            select {
            case err := <-oldErrCh:
                if !errors.Is(err, context.DeadlineExceeded) {
                    t.Fatalf("stuck flight err = %v, want DeadlineExceeded", err)
                }
            case <-time.After(time.Second):
                t.Fatal("waiter hung indefinitely on uncancellable loader")
            }

            // 2. Start new flight and pause its loader while cache is STILL EMPTY
            newStarted := make(chan struct{})
            releaseNew := make(chan struct{})
            newResCh := make(chan string, 1)
            newErrCh := make(chan error, 1)
            go func() {
                val, err := rc.Get(context.Background(), "stuck-key", func(context.Context) (string, error) {
                    close(newStarted)
                    <-releaseNew
                    return "fresh-v2", nil
                })
                newResCh <- val
                newErrCh <- err
            }()
            <-newStarted

            // 3. Release old loader and wait deterministically until its flight goroutine fully exits
            close(releaseOld)
            select {
            case <-oldCall.exited:
            case <-time.After(time.Second):
                t.Fatal("old flight goroutine did not exit")
            }

            // Verify ZERO write attempts (recorded before ProcessHook ctx.Err check) while cache is empty
            if attempts := store.setAttempts.Load(); attempts != 0 {
                t.Fatalf("late timed-out loader attempted %d Redis SET(s), want 0", attempts)
            }
            if store.hasKey("stuck-key") {
                t.Fatal("cache must remain empty before new loader finishes")
            }

            // 4. Release new loader and verify only new value is written exactly once
            close(releaseNew)
            if err := <-newErrCh; err != nil {
                t.Fatalf("new flight err = %v", err)
            }
            if val := <-newResCh; val != "fresh-v2" {
                t.Fatalf("new flight val = %q, want fresh-v2", val)
            }
            if attempts := store.setAttempts.Load(); attempts != 1 {
                t.Fatalf("total SET attempts = %d, want 1", attempts)
            }
            if _, sets, _, _ := store.stats(); sets != 1 {
                t.Fatalf("total executed SET calls = %d, want 1", sets)
            }
            if cached, ok := store.getRaw("stuck-key"); !ok || cached != "fresh-v2" {
                t.Fatalf("cached value = %q (ok=%v), want fresh-v2", cached, ok)
            }
        })
    }
}

func waitForFlightWaiters(t *testing.T, rc *redisCache, key string, want int) *flightCall {
    t.Helper()
    deadline := time.Now().Add(time.Second)
    for time.Now().Before(deadline) {
        rc.flight.mu.Lock()
        c := rc.flight.calls[key]
        if c != nil && c.waiters == want {
            rc.flight.mu.Unlock()
            return c
        }
        rc.flight.mu.Unlock()
        time.Sleep(time.Millisecond)
    }
    t.Fatalf("timed out waiting for %d waiters on key %q", want, key)
    return nil
}

func TestFlightTimeoutConsistentResultAcrossWaiters(t *testing.T) {
    type outcome struct {
        val string
        err error
    }
    const waiters = 8

    // 1. Success commits first: all 8 waiters join same flight, 1 loader call, all receive value
    t.Run("success-commits-first", func(t *testing.T) {
        _, client := newFakeRedis(t)
        rc := NewRedisCache(client, WithFlightTimeout(time.Second), WithOnError(nil)).(*redisCache)

        var loaderCalls atomic.Int32
        release := make(chan struct{})
        results := make([]outcome, waiters)
        var wg sync.WaitGroup
        wg.Add(waiters)
        for i := range waiters {
            go func(idx int) {
                defer wg.Done()
                v, err := rc.Get(context.Background(), "k-ok", func(context.Context) (string, error) {
                    loaderCalls.Add(1)
                    <-release
                    return "ok-value", nil
                })
                results[idx] = outcome{val: v, err: err}
            }(i)
        }

        waitForFlightWaiters(t, rc, "k-ok", waiters)
        close(release)
        wg.Wait()

        if got := loaderCalls.Load(); got != 1 {
            t.Fatalf("loaderCalls = %d, want 1", got)
        }
        for i, r := range results {
            if r.err != nil || r.val != "ok-value" {
                t.Fatalf("waiter %d = (%q, %v), want (ok-value, nil)", i, r.val, r.err)
            }
        }
    })

    // 2. Timeout commits first: all 8 waiters join same flight, 1 loader call, all get DeadlineExceeded,
    // and late old loader exit does not disturb a subsequent flight.
    t.Run("timeout-commits-first", func(t *testing.T) {
        _, client := newFakeRedis(t)
        rc := NewRedisCache(client, WithFlightTimeout(40*time.Millisecond), WithOnError(nil)).(*redisCache)

        var loaderCalls atomic.Int32
        release := make(chan struct{})
        results := make([]outcome, waiters)
        var wg sync.WaitGroup
        wg.Add(waiters)
        for i := range waiters {
            go func(idx int) {
                defer wg.Done()
                v, err := rc.Get(context.Background(), "k-timeout", func(context.Context) (string, error) {
                    loaderCalls.Add(1)
                    <-release
                    return "too-late", nil
                })
                results[idx] = outcome{val: v, err: err}
            }(i)
        }

        oldCall := waitForFlightWaiters(t, rc, "k-timeout", waiters)
        wg.Wait()

        if got := loaderCalls.Load(); got != 1 {
            t.Fatalf("loaderCalls = %d, want 1", got)
        }
        for i, r := range results {
            if !errors.Is(r.err, context.DeadlineExceeded) || r.val != "" {
                t.Fatalf("waiter %d = (%q, %v), want (\"\", DeadlineExceeded)", i, r.val, r.err)
            }
        }

        close(release)
        <-oldCall.exited

        // Subsequent flight works cleanly
        if v, err := rc.Get(context.Background(), "k-timeout", func(context.Context) (string, error) {
            return "recovered", nil
        }); err != nil || v != "recovered" {
            t.Fatalf("subsequent Get = (%q, %v), want (recovered, nil)", v, err)
        }
    })

    // 3. Timeout occurs during write-back boundary: first-commit wins and all waiters observe identical result
    t.Run("boundary-during-writeback-first-commit-wins", func(t *testing.T) {
        store, client := newFakeRedis(t)
        rc := NewRedisCache(client, WithFlightTimeout(50*time.Millisecond), WithOnError(nil)).(*redisCache)

        inSet := make(chan struct{}, 1)
        releaseSet := make(chan struct{})
        var releaseSetOnce sync.Once
        closeReleaseSet := func() { releaseSetOnce.Do(func() { close(releaseSet) }) }
        defer closeReleaseSet()

        store.beforeCmd = func(_ context.Context, cmd redis.Cmder) error {
            if strings.ToLower(cmd.Name()) == "set" {
                select {
                case inSet <- struct{}{}:
                default:
                }
                <-releaseSet
            }
            return nil
        }

        var loaderCalls atomic.Int32
        releaseLoader := make(chan struct{})
        var releaseLoaderOnce sync.Once
        closeReleaseLoader := func() { releaseLoaderOnce.Do(func() { close(releaseLoader) }) }
        defer closeReleaseLoader()

        results := make([]outcome, waiters)
        var wg sync.WaitGroup
        wg.Add(waiters)
        for i := range waiters {
            go func(idx int) {
                defer wg.Done()
                v, err := rc.Get(context.Background(), "k-boundary", func(context.Context) (string, error) {
                    loaderCalls.Add(1)
                    <-releaseLoader
                    return "db-val", nil
                })
                results[idx] = outcome{val: v, err: err}
            }(i)
        }

        waitForFlightWaiters(t, rc, "k-boundary", waiters)
        closeReleaseLoader()

        select {
        case <-inSet:
        case <-time.After(time.Second):
            closeReleaseSet()
            wg.Wait()
            t.Fatal("timed out waiting for flight to enter Redis SET write-back stage")
        }

        // Release SET right as timeout fires -> all waiters must get either ("db-val", nil) or ("", DeadlineExceeded)
        time.Sleep(55 * time.Millisecond)
        closeReleaseSet()
        wg.Wait()

        if got := loaderCalls.Load(); got != 1 {
            t.Fatalf("loaderCalls = %d, want 1", got)
        }
        first := results[0]
        validSuccess := first.err == nil && first.val == "db-val"
        validTimeout := errors.Is(first.err, context.DeadlineExceeded) && first.val == ""
        if !validSuccess && !validTimeout {
            t.Fatalf("unexpected outcome: (%q, %v); want (\"db-val\", nil) or (\"\", DeadlineExceeded)", first.val, first.err)
        }
        for i := 1; i < waiters; i++ {
            if results[i].val != first.val || !errors.Is(results[i].err, first.err) {
                t.Fatalf("inconsistent waiter outcome: waiter0=(%q, %v) waiter%d=(%q, %v)",
                    first.val, first.err, i, results[i].val, results[i].err)
            }
        }
    })
}

func TestCloseAfterDrainRemainsNilEvenWithCanceledContext(t *testing.T) {
    ctx := context.Background()
    _, client := newFakeRedis(t)
    c := NewRedisCache(client,
        WithDelayedDoubleDelete(10*time.Millisecond),
        WithOnError(nil),
    )
    if _, err := c.Del(ctx, "k-drain"); err != nil {
        t.Fatalf("Del failed: %v", err)
    }
    if err := c.Close(ctx); err != nil {
        t.Fatalf("initial Close failed: %v", err)
    }

    canceledCtx, cancel := context.WithCancel(ctx)
    cancel()
    for range 100 {
        if err := c.Close(canceledCtx); err != nil {
            t.Fatalf("Close(canceledCtx) after clean drain = %v, want nil", err)
        }
        if err := c.Close(ctx); err != nil {
            t.Fatalf("Close(bg) after canceled Close = %v, want nil", err)
        }
    }
}

func TestDefaultRandomTimeoutCappedAt20PercentForShortTTL(t *testing.T) {
    ctx := context.Background()
    store, client := newFakeRedis(t)
    c := NewRedisCache(client, WithOnError(nil)) // default random timeout is 90s

    // Short 5s TTL without explicit WithRandomTimeout -> capped within [5s, 6s)
    for i := range 20 {
        key := fmt.Sprintf("short:%d", i)
        if err := c.Set(ctx, key, "v", cache.WithTimeout(5*time.Second)); err != nil {
            t.Fatalf("Set failed: %v", err)
        }
    }
    store.mu.Lock()
    shortTTLs := append([]time.Duration(nil), store.lastTTLs...)
    store.lastTTLs = nil
    store.mu.Unlock()
    for _, ttl := range shortTTLs {
        if ttl < 5*time.Second || ttl >= 6*time.Second {
            t.Fatalf("short TTL %v exceeded 20%% default jitter cap [5s, 6s)", ttl)
        }
    }

    // Explicit WithRandomTimeout(3s) overrides the 20% default cap
    var sawAbove6s bool
    for i := range 30 {
        key := fmt.Sprintf("explicit:%d", i)
        if err := c.Set(ctx, key, "v", cache.WithTimeout(5*time.Second), cache.WithRandomTimeout(3*time.Second)); err != nil {
            t.Fatalf("Set explicit failed: %v", err)
        }
    }
    store.mu.Lock()
    explicitTTLs := append([]time.Duration(nil), store.lastTTLs...)
    store.mu.Unlock()
    for _, ttl := range explicitTTLs {
        if ttl < 5*time.Second || ttl >= 8*time.Second {
            t.Fatalf("explicit TTL %v out of [5s, 8s)", ttl)
        }
        if ttl >= 6*time.Second {
            sawAbove6s = true
        }
    }
    if !sawAbove6s {
        t.Fatal("expected explicit WithRandomTimeout(3s) to exceed 20% cap")
    }
}
