package cache

import (
    "context"
    "errors"
    "testing"
    "time"
)

type stubCache struct {
    data map[string]string
    err  error
}

func newStubCache() *stubCache {
    return &stubCache{data: make(map[string]string)}
}

func (s *stubCache) Get(ctx context.Context, key string, loader Loader, opts ...Opts) (string, error) {
    if s.err != nil {
        return "", s.err
    }
    if v, ok := s.data[key]; ok {
        return v, nil
    }
    v, err := loader(ctx)
    if err != nil {
        return "", err
    }
    s.data[key] = v
    return v, nil
}

func (s *stubCache) Set(_ context.Context, key string, value string, _ ...Opts) error {
    if s.err != nil {
        return s.err
    }
    s.data[key] = value
    return nil
}

func (s *stubCache) MGet(_ context.Context, keys ...string) (map[string]Item, error) {
    res := make(map[string]Item, len(keys))
    for _, k := range keys {
        if v, ok := s.data[k]; ok {
            res[k] = Item{Value: v, Status: StatusHit}
        } else {
            res[k] = Item{Status: StatusMiss}
        }
    }
    return res, nil
}

func (s *stubCache) Del(_ context.Context, key string, _ ...DelOpts) (bool, error) {
    _, ok := s.data[key]
    delete(s.data, key)
    return ok, nil
}

func (s *stubCache) MDel(_ context.Context, keys []string, _ ...DelOpts) (int64, error) {
    var n int64
    for _, k := range keys {
        if _, ok := s.data[k]; ok {
            delete(s.data, k)
            n++
        }
    }
    return n, nil
}

func (s *stubCache) Close(context.Context) error { return nil }

func TestItemStatusHelpers(t *testing.T) {
    miss := Item{Status: StatusMiss}
    if !miss.Miss() || miss.Hit() || miss.NotFound() {
        t.Fatalf("unexpected miss helpers: %+v", miss)
    }
    hit := Item{Value: "v", Status: StatusHit}
    if !hit.Hit() || hit.Miss() || hit.NotFound() {
        t.Fatalf("unexpected hit helpers: %+v", hit)
    }
    nf := Item{Status: StatusNotFound}
    if !nf.NotFound() || nf.Hit() || nf.Miss() {
        t.Fatalf("unexpected not-found helpers: %+v", nf)
    }
}

func TestCallOptions(t *testing.T) {
    var opt CallOption
    for _, fn := range []Opts{
        WithTimeout(5 * time.Second),
        WithRandomTimeout(2 * time.Second),
        WithNotFoundTTL(30 * time.Second),
        WithFallbackOnCacheError(true),
    } {
        fn(&opt)
    }
    if opt.Timeout != 5*time.Second {
        t.Fatalf("Timeout = %v, want 5s", opt.Timeout)
    }
    if !opt.HasRandomTimeout || opt.RandomTimeout != 2*time.Second {
        t.Fatalf("RandomTimeout = %v (has=%v), want 2s", opt.RandomTimeout, opt.HasRandomTimeout)
    }
    if opt.NotFoundTTL != 30*time.Second {
        t.Fatalf("NotFoundTTL = %v, want 30s", opt.NotFoundTTL)
    }
    if !opt.FallbackOnCacheErr {
        t.Fatalf("FallbackOnCacheErr = %v, want true", opt.FallbackOnCacheErr)
    }

    delOpt := DelOption{Delay: 500 * time.Millisecond}
    WithDeleteDelay(200 * time.Millisecond)(&delOpt)
    if delOpt.Delay != 200*time.Millisecond {
        t.Fatalf("DelOption.Delay = %v, want 200ms", delOpt.Delay)
    }
    WithDeleteDelay(0)(&delOpt)
    if delOpt.Delay != 0 {
        t.Fatalf("DelOption.Delay = %v, want 0", delOpt.Delay)
    }
}

func TestGetAndSetJSON(t *testing.T) {
    type user struct {
        ID   int    `json:"id"`
        Name string `json:"name"`
    }
    ctx := context.Background()
    c := newStubCache()

    loads := 0
    got, err := GetJSON(ctx, c, "user:1", func(context.Context) (user, error) {
        loads++
        return user{ID: 1, Name: "alice"}, nil
    })
    if err != nil {
        t.Fatalf("GetJSON miss failed: %v", err)
    }
    if got != (user{ID: 1, Name: "alice"}) || loads != 1 {
        t.Fatalf("got = %+v, loads = %d", got, loads)
    }

    got2, err := GetJSON(ctx, c, "user:1", func(context.Context) (user, error) {
        loads++
        return user{ID: 2, Name: "bob"}, nil
    })
    if err != nil {
        t.Fatalf("GetJSON hit failed: %v", err)
    }
    if got2 != (user{ID: 1, Name: "alice"}) || loads != 1 {
        t.Fatalf("hit returned %+v, loads = %d", got2, loads)
    }

    if err := SetJSON(ctx, c, "user:2", user{ID: 2, Name: "bob"}); err != nil {
        t.Fatalf("SetJSON failed: %v", err)
    }
    got3, err := GetJSON(ctx, c, "user:2", func(context.Context) (user, error) {
        t.Fatal("loader should not be called on hit")
        return user{}, nil
    })
    if err != nil || got3 != (user{ID: 2, Name: "bob"}) {
        t.Fatalf("GetJSON after SetJSON = %+v, %v", got3, err)
    }
}

func TestGetTypedErrors(t *testing.T) {
    ctx := context.Background()
    c := newStubCache()

    if _, err := GetJSON[int](ctx, nil, "k", func(context.Context) (int, error) { return 1, nil }); !errors.Is(err, ErrInvalidClient) {
        t.Fatalf("nil cache err = %v, want ErrInvalidClient", err)
    }
    if _, err := GetTyped[int](ctx, c, "k", nil, func(context.Context) (int, error) { return 1, nil }); !errors.Is(err, ErrInvalidCodec) {
        t.Fatalf("nil codec err = %v, want ErrInvalidCodec", err)
    }
    if _, err := GetJSON[int](ctx, c, "k", nil); !errors.Is(err, ErrInvalidLoader) {
        t.Fatalf("nil loader err = %v, want ErrInvalidLoader", err)
    }
    if err := SetJSON[int](ctx, nil, "k", 1); !errors.Is(err, ErrInvalidClient) {
        t.Fatalf("SetJSON nil cache err = %v, want ErrInvalidClient", err)
    }
    if err := SetTyped[int](ctx, c, "k", 1, nil); !errors.Is(err, ErrInvalidCodec) {
        t.Fatalf("SetTyped nil codec err = %v, want ErrInvalidCodec", err)
    }

    // ErrNotFound passthrough
    if _, err := GetJSON[int](ctx, c, "missing", func(context.Context) (int, error) {
        return 0, ErrNotFound
    }); !errors.Is(err, ErrNotFound) {
        t.Fatalf("ErrNotFound passthrough = %v", err)
    }

    // Unmarshal error on corrupt cached payload
    c.data["bad"] = "{not-json"
    if _, err := GetJSON[map[string]int](ctx, c, "bad", func(context.Context) (map[string]int, error) {
        return nil, nil
    }); err == nil {
        t.Fatal("expected unmarshal error for corrupt JSON")
    }

    // Marshal error (channels cannot be marshaled to JSON)
    if err := SetJSON(ctx, c, "bad-marshal", make(chan int)); err == nil {
        t.Fatal("expected marshal error for chan")
    }
}
