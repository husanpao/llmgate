package api

import "strings"

// unknownFieldsMessage is lg_api:describe({unknown_fields, L}, Lang).
func unknownFieldsMessage(fields []string, language string) string {
	joined := strings.Join(fields, ", ")
	if language == "en" {
		return "Unknown top-level fields: " + joined +
			" (extension settings such as rules/classifier belong under options)"
	}
	return "未知顶层字段: " + joined + "（rules/classifier 等扩展配置放在 options 下）"
}
