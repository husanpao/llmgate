package catalog

// protocolFromNPM maps a models.dev npm package to the gateway protocol and its
// default base URL, mirroring lg_catalog_protocol:from_npm/1. Supported SDKs are
// OpenAI-compatible passthroughs; unlisted ones (Bedrock, ...) are unsupported.
func protocolFromNPM(npm string) (protocol string, baseURL string, ok bool) {
	switch npm {
	case "@ai-sdk/anthropic":
		return "anthropic", "https://api.anthropic.com", true
	case "@ai-sdk/openai":
		return "openai", "https://api.openai.com/v1", true
	case "@ai-sdk/openai-compatible":
		return "openai", "", true
	case "@openrouter/ai-sdk-provider":
		return "openai", "https://openrouter.ai/api/v1", true
	case "@ai-sdk/deepinfra":
		return "openai", "https://api.deepinfra.com/v1/openai", true
	case "@ai-sdk/cerebras":
		return "openai", "https://api.cerebras.ai/v1", true
	case "@ai-sdk/groq":
		return "openai", "https://api.groq.com/openai/v1", true
	case "@ai-sdk/xai":
		return "openai", "https://api.x.ai/v1", true
	case "@ai-sdk/mistral":
		return "openai", "https://api.mistral.ai/v1", true
	case "@ai-sdk/togetherai":
		return "openai", "https://api.together.xyz/v1", true
	case "@ai-sdk/fireworks":
		return "openai", "https://api.fireworks.ai/inference/v1", true
	case "@ai-sdk/perplexity":
		return "openai", "https://api.perplexity.ai", true
	case "@ai-sdk/deepseek":
		return "openai", "https://api.deepseek.com", true
	case "venice-ai-sdk-provider":
		return "openai", "https://api.venice.ai/api/v1", true
	case "@aihubmix/ai-sdk-provider":
		return "openai", "https://aihubmix.com/v1", true
	// Gemini's OpenAI-compatible endpoint.
	case "@ai-sdk/google":
		return "openai", "https://generativelanguage.googleapis.com/v1beta/openai", true
	default:
		return "", "", false
	}
}
