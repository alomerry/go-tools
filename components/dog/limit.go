package dog

import "unicode/utf8"

// 字段长度上限，与 components/cat/point.go 逐项对齐：dog 的 span 属性与事件名
// 同样是聚合维度/明细字段，不设上限会让日志全文、大响应把报表维度撑爆。
const (
	// maxProblemType 事件名（错误类别）上限，cat maxProblemType。
	maxProblemType = 128
	// maxProblemMessage 错误 message 上限，cat maxProblemMessage。
	maxProblemMessage = 512
	// maxEventData 事件 data 上限，cat maxEventData。
	maxEventData = 2048
	// maxDataValue 事务 AddData 单值上限，cat maxDataValue。
	maxDataValue = 1024
)

// truncateString 按字节数截断并回退到 UTF-8 字符边界（不切断多字节字符），
// 与 cat.truncateString 同语义。
func truncateString(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(s) <= max {
		return s
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max]
}
