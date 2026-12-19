package cpu

import (
    "bufio"
    "errors"
    "fmt"
    "io"
    "os"
    "strconv"
    "strings"
)

func readFile(path string) (string, error) {
    contents, err := os.ReadFile(path)
    if err != nil {
        return "", err
    }
    return strings.TrimSpace(string(contents)), nil
}

func parseUint(s string) (uint64, error) {
    v, err := strconv.ParseUint(s, 10, 64)
    if err != nil {
        intValue, intErr := strconv.ParseInt(s, 10, 64)
        // 1. Handle negative values greater than MinInt64
        // 2. Handle negative values lesser than MinInt64
        var numErr *strconv.NumError
        if intErr == nil && intValue < 0 {
            return 0, nil
        } else if errors.As(intErr, &numErr) &&
            numErr.Err == strconv.ErrRange &&
            intValue < 0 {
            return 0, nil
        }
        return 0, err
    }
    return v, nil
}

// ParseUintList parses and validates the specified string as the value
// found in some cgroup file (e.g. cpuset.cpus, cpuset.mems).
func ParseUintList(val string) (map[int]bool, error) {
    val = strings.TrimSpace(val)
    if val == "" {
        return map[int]bool{}, nil
    }

    availableInts := make(map[int]bool)
    split := strings.Split(val, ",")
    errInvalidFormat := fmt.Errorf("os/stat: invalid format: %s", val)
    for _, r := range split {
        r = strings.TrimSpace(r)
        if r == "" {
            return nil, errInvalidFormat
        }
        if !strings.Contains(r, "-") {
            v, err := strconv.Atoi(r)
            if err != nil || v < 0 {
                return nil, errInvalidFormat
            }
            availableInts[v] = true
        } else {
            bounds := strings.SplitN(r, "-", 2)
            minVal, err := strconv.Atoi(strings.TrimSpace(bounds[0]))
            if err != nil || minVal < 0 {
                return nil, errInvalidFormat
            }
            maxVal, err := strconv.Atoi(strings.TrimSpace(bounds[1]))
            if err != nil || maxVal < minVal {
                return nil, errInvalidFormat
            }
            for i := minVal; i <= maxVal; i++ {
                availableInts[i] = true
            }
        }
    }
    return availableInts, nil
}

func readLines(filename string) ([]string, error) {
    return readLinesOffsetN(filename, 0, -1)
}

func readLinesOffsetN(filename string, offset uint, n int) ([]string, error) {
    f, err := os.Open(filename)
    if err != nil {
        return nil, err
    }
    defer f.Close()

    var ret []string
    r := bufio.NewReader(f)
    for i := 0; i < n+int(offset) || n < 0; i++ {
        line, readErr := r.ReadString('\n')
        if readErr != nil && !errors.Is(readErr, io.EOF) {
            return ret, readErr
        }
        if errors.Is(readErr, io.EOF) && line == "" {
            break
        }
        if i >= int(offset) {
            ret = append(ret, strings.TrimRight(line, "\r\n"))
        }
        if errors.Is(readErr, io.EOF) {
            break
        }
    }

    return ret, nil
}
