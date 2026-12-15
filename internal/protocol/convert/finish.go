package convert

// Finish-reason mapping between the two protocols, mirroring
// lg_conv_resp:finish_a2o/1 and finish_o2a/1.

// FinishA2O maps an Anthropic stop_reason onto an OpenAI finish_reason.
// A nil stop_reason (still streaming) maps to nil; unknown values map to "stop".
func FinishA2O(reason *string) *string {
	if reason == nil {
		return nil
	}
	switch *reason {
	case "end_turn", "stop_sequence", "pause_turn":
		return strPtr("stop")
	case "max_tokens":
		return strPtr("length")
	case "tool_use":
		return strPtr("tool_calls")
	case "refusal":
		return strPtr("content_filter")
	default:
		return strPtr("stop")
	}
}

// FinishO2A maps an OpenAI finish_reason onto an Anthropic stop_reason.
// A nil finish_reason maps to nil; unknown values map to "end_turn".
func FinishO2A(reason *string) *string {
	if reason == nil {
		return nil
	}
	switch *reason {
	case "stop":
		return strPtr("end_turn")
	case "length":
		return strPtr("max_tokens")
	case "tool_calls", "function_call":
		return strPtr("tool_use")
	case "content_filter":
		return strPtr("refusal")
	default:
		return strPtr("end_turn")
	}
}

func strPtr(s string) *string { return &s }
