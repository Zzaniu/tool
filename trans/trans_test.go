package trans

import (
    "crypto/md5"
    "fmt"
    "strings"
    "sync"
    "testing"
)

func TestGenCode(t *testing.T) {
    if got := GenCode(0); got != "" {
        t.Fatalf("GenCode(0) = %q, want empty", got)
    }
    if got := GenCode(-3); got != "" {
        t.Fatalf("GenCode(-3) = %q, want empty", got)
    }
    for _, n := range []int{1, 4, 6, 7, 10, 16, 32} {
        code := GenCode(n)
        if len(code) != n {
            t.Fatalf("GenCode(%d) len = %d (%q)", n, len(code), code)
        }
        for i := 0; i < len(code); i++ {
            if code[i] < '0' || code[i] > '9' {
                t.Fatalf("GenCode(%d) has non-digit %q in %q", n, code[i], code)
            }
        }
    }

    // Concurrent calls must not collide trivially and must be race-free
    var mu sync.Mutex
    seen := make(map[string]struct{})
    var wg sync.WaitGroup
    for range 16 {
        wg.Add(1)
        go func() {
            defer wg.Done()
            for range 20 {
                c := GenCode(12)
                mu.Lock()
                seen[c] = struct{}{}
                mu.Unlock()
            }
        }()
    }
    wg.Wait()
    if len(seen) < 300 {
        t.Fatalf("expected high uniqueness across 320 12-digit codes, got %d", len(seen))
    }
}

func TestIPv4Conversion(t *testing.T) {
    cases := []string{"0.0.0.0", "127.0.0.1", "192.168.1.100", "255.255.255.255"}
    for _, ip := range cases {
        v, err := ParseIPv4ToInt64(ip)
        if err != nil {
            t.Fatalf("ParseIPv4ToInt64(%q) err = %v", ip, err)
        }
        if v >= 0 {
            t.Fatalf("expected negative int64 for %q, got %d", ip, v)
        }
        if got := Int64ToIP(v); got != ip {
            t.Fatalf("roundtrip %q -> %d -> %q", ip, v, got)
        }
        if got := IpToInt64(ip); got != v {
            t.Fatalf("IpToInt64(%q) = %d, want %d", ip, got, v)
        }
    }

    invalid := []string{"", "1.2.3", "1.2.3.4.5", "256.0.0.1", "-1.0.0.1", "::1", "::ffff:127.0.0.1", "abc"}
    for _, ip := range invalid {
        if _, err := ParseIPv4ToInt64(ip); err == nil {
            t.Fatalf("ParseIPv4ToInt64(%q) expected error, got nil", ip)
        }
        panicked := false
        func() {
            defer func() {
                if recover() != nil {
                    panicked = true
                }
            }()
            _ = IpToInt64(ip)
        }()
        if !panicked {
            t.Fatalf("IpToInt64(%q) expected panic", ip)
        }
    }
}

func TestEncryptMd5AndHelpers(t *testing.T) {
    input := "hello-world-123"
    want := fmt.Sprintf("%x", md5.Sum([]byte(Salt+input)))
    if got := EncryptMd5(input); got != want {
        t.Fatalf("EncryptMd5 = %q, want %q", got, want)
    }
    if got := EncryptMd5(""); got != fmt.Sprintf("%x", md5.Sum([]byte(Salt))) {
        t.Fatalf("EncryptMd5 empty mismatch: %q", got)
    }

    m := MapString2Interface(map[string]string{"a": "1", "b": "2"})
    if len(m) != 2 || m["a"] != "1" || m["b"] != "2" {
        t.Fatalf("MapString2Interface = %v", m)
    }
    if MustAtoi("42") != 42 {
        t.Fatal("MustAtoi(42) failed")
    }
    info := GetLogInfo(0)
    if !strings.Contains(info, "trans.go") {
        t.Fatalf("GetLogInfo(0) = %q", info)
    }
}
