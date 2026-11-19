package pve

import (
	"fmt"
	"strconv"
	"strings"
)

// Number 兼容 PVE 数值字段在 number/string/null 之间的漂移（同一字段在不同
// 接口/版本可能返回 5、"5" 或 null，如 uptime、mem）。零值 = 0，不做非法值
// 兜底（解析失败显式报错，避免静默把脏数据当 0）。
type Number float64

func (n *Number) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	switch {
	case s == "null" || s == "":
		*n = 0
		return nil
	case len(s) >= 2 && strings.HasPrefix(s, `"`) && strings.HasSuffix(s, `"`):
		s = s[1 : len(s)-1]
	}
	s = strings.TrimSpace(s)
	if s == "" {
		*n = 0
		return nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return fmt.Errorf("pve: decode number %q: %w", string(b), err)
	}
	*n = Number(f)
	return nil
}

// Float64 / Int64 读值。
func (n Number) Float64() float64 { return float64(n) }
func (n Number) Int64() int64     { return int64(n) }

// Bool 兼容 PVE 布尔字段在 true/false 与 0/1、"0"/"1" 之间的漂移
// （如 template、agent、vmstate）。非法值显式报错。
type Bool bool

func (v *Bool) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	switch s {
	case "null", "":
		*v = false
		return nil
	case "true", "1":
		*v = true
		return nil
	case "false", "0":
		*v = false
		return nil
	}
	if len(s) >= 2 && strings.HasPrefix(s, `"`) && strings.HasSuffix(s, `"`) {
		inner := strings.TrimSpace(s[1 : len(s)-1])
		switch inner {
		case "1", "true":
			*v = true
			return nil
		case "0", "false", "":
			*v = false
			return nil
		}
	}
	return fmt.Errorf("pve: decode bool %q", string(b))
}

func (v Bool) B() bool { return bool(v) }
