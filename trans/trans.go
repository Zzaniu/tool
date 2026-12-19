package trans

import (
    "crypto/md5"
    "crypto/rand"
    "fmt"
    "io"
    "net/netip"
    "runtime"
    "strconv"
    "strings"
)

const (
    MaxUint63 = uint64(1) << 63
    Salt      = "!DZbcw#@1RAh4JMrTxc6O@5Zq6fPCEjSWkjPX1^iK6amuDu0UkvMJXsd&N8Rfuvr"
)

// GenCode 生成一个指定位数的数字随机验证码（基于 crypto/rand，支持任意正数长度 n）。
func GenCode(n int) string {
    if n <= 0 {
        return ""
    }
    digits := make([]byte, n)
    buf := make([]byte, n*2)
    filled := 0
    for filled < n {
        if _, err := rand.Read(buf); err != nil {
            panic(fmt.Errorf("trans.GenCode rand.Read: %w", err))
        }
        for _, b := range buf {
            // 250 是 10 的整数倍，拒绝 >= 250 的字节以保证 0-9 均匀分布无取模偏差
            if b >= 250 {
                continue
            }
            digits[filled] = '0' + b%10
            filled++
            if filled == n {
                break
            }
        }
    }
    return string(digits)
}

// GetLogInfo 获取调用此方法所在的文件、方法名、行号
func GetLogInfo(skip int) string {
    pc, file, line, ok := runtime.Caller(skip)
    if ok {
        fn := runtime.FuncForPC(pc).Name()
        fns := strings.Split(fn, ".")
        fn = fns[len(fns)-1]

        return fmt.Sprintf("%v %v():%v", file, fn, line)
    }
    return ""
}

func MapString2Interface(m map[string]string) map[string]interface{} {
    ret := make(map[string]interface{}, len(m))
    for k, v := range m {
        ret[k] = interface{}(v)
    }
    return ret
}

// MustAtoi string to int
func MustAtoi(s string) int {
    i, err := strconv.Atoi(s)
    if err != nil {
        panic(err)
    }
    return i
}

// ParseIPv4ToInt64 严格校验 IPv4 字符串并转为最高位置 1 的负 int64。
func ParseIPv4ToInt64(ip string) (int64, error) {
    addr, err := netip.ParseAddr(ip)
    if err != nil || !addr.Is4() {
        return 0, fmt.Errorf("invalid IPv4 address: %q", ip)
    }
    b := addr.As4()
    ipInt := MaxUint63 |
        (uint64(b[0]) << 24) |
        (uint64(b[1]) << 16) |
        (uint64(b[2]) << 8) |
        uint64(b[3])
    return int64(ipInt), nil
}

// IpToInt64 将 IPv4 字符串转成负的 int64（最高位置 1），非法 IPv4 会 panic。
// 如需不 panic 的版本，请使用 ParseIPv4ToInt64。
func IpToInt64(ip string) int64 {
    v, err := ParseIPv4ToInt64(ip)
    if err != nil {
        panic(err)
    }
    return v
}

// Int64ToIP 将一个最高位为 1 的 int64 转成 IPv4 字符串
func Int64ToIP(ipInt64 int64) string {
    ipUint64 := uint64(ipInt64) & (MaxUint63 - 1)
    ipUint64Slice := make([]string, 4)
    ipUint64Slice[0] = strconv.FormatUint((ipUint64>>24)&255, 10)
    ipUint64Slice[1] = strconv.FormatUint((ipUint64>>16)&255, 10)
    ipUint64Slice[2] = strconv.FormatUint((ipUint64>>8)&255, 10)
    ipUint64Slice[3] = strconv.FormatUint(ipUint64&255, 10)
    return strings.Join(ipUint64Slice, ".")
}

// EncryptMd5 md5 加盐哈希
func EncryptMd5(str string) (res string) {
    m5 := md5.New()
    _, _ = io.WriteString(m5, Salt)
    _, _ = io.WriteString(m5, str)
    hash := m5.Sum(nil)
    res = fmt.Sprintf("%x", hash)
    return
}
