package sre

import (
    "errors"
    "math"
    "sync"
    "testing"
    "time"

    "github.com/Zzaniu/tool/window"
)

func TestSreBreakerInvalidOptions(t *testing.T) {
    for _, badK := range []float64{0, -1, math.NaN(), math.Inf(1)} {
        b := NewSreBreaker(nil, WithK(badK))
        if b.k != defaultK {
            t.Fatalf("WithK(%v) got k=%v, want default %v", badK, b.k, defaultK)
        }
    }
}

func TestSreBreakerTripAndRecover(t *testing.T) {
    // Use generous bucket duration (40ms * 5 = 200ms window) to avoid scheduling jitter under -race
    b := NewSreBreaker(
        WithK(1.25),
        WithRequest(5),
        WithPolicyOption(window.WithBucket(5), window.WithBucketDuration(40*time.Millisecond)),
    )

    // Below request threshold -> always allowed
    for range 4 {
        b.MarkFailed()
    }
    time.Sleep(50 * time.Millisecond)
    if err := b.Allow(); err != nil {
        t.Fatalf("below threshold should allow, got %v", err)
    }

    // Record heavy failures -> once bucket slides, breaker should reject most requests
    for range 100 {
        b.MarkFailed()
    }
    time.Sleep(50 * time.Millisecond)

    rejected := 0
    for range 50 {
        if err := b.Allow(); errors.Is(err, ErrNotAllowed) {
            rejected++
        }
    }
    if rejected == 0 {
        t.Fatal("expected circuit breaker to reject requests under 100% failure rate")
    }

    // Wait for entire window (200ms) to expire -> breaker recovers automatically
    time.Sleep(240 * time.Millisecond)
    if err := b.Allow(); err != nil {
        t.Fatalf("after window expiration expected allow, got %v", err)
    }
}

func TestSreBreakerConcurrentNoRace(t *testing.T) {
    b := NewSreBreaker(
        WithPolicyOption(window.WithBucket(4), window.WithBucketDuration(5*time.Millisecond)),
    )
    var wg sync.WaitGroup
    for i := range 8 {
        wg.Add(1)
        go func(id int) {
            defer wg.Done()
            for j := range 100 {
                _ = b.Allow()
                if (id+j)%2 == 0 {
                    b.MarkSuccess()
                } else {
                    b.MarkFailed()
                }
            }
        }(i)
    }
    wg.Wait()
}
