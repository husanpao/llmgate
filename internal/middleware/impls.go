package middleware

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

type implText struct {
	title       string
	description string
}

type implSpec struct {
	hooks    []string
	hooksFor func(options map[string]any) []string
	zh       implText
	en       implText
	example  map[string]any
	validate func(options map[string]any) error
	onReq    func(body map[string]any, ctx Context, options map[string]any) hookResult
	onEvent  func(ev map[string]any, ctx Context, options map[string]any) hookResult
	onResp   func(body map[string]any, ctx Context, options map[string]any) hookResult
}

type hookResult struct {
	continueRun bool
	body        map[string]any
	state       any
	event       map[string]any
	drop        bool
	reject      bool
	status      int
	message     string
	bad         string
}

func cont() hookResult { return hookResult{continueRun: true} }

// builtins is the implementation registry (lg_middleware:impls/0).
var builtins = map[string]*implSpec{
	"model_map": {
		hooks: []string{"on_request"},
		zh:    implText{"模型名映射", "把客户端请求的模型名换成另一个路由名，例如让客户端写死的 gpt-4o 实际走 fast 路由"},
		en:    implText{"Model name mapping", "Replace the model name a client requests with another route name, e.g. send a client's hard-coded gpt-4o to the fast route"},
		example: map[string]any{
			"mapping": map[string]any{"gpt-4o": "fast"},
		},
		validate: func(o map[string]any) error {
			raw, ok := o["mapping"].(map[string]any)
			if !ok {
				return fmt.Errorf("options.mapping is required")
			}
			for k, v := range raw {
				s, ok := v.(string)
				if k == "" || !ok || s == "" {
					return fmt.Errorf("mapping must map model names to model names")
				}
			}
			return nil
		},
		onReq: func(body map[string]any, _ Context, o map[string]any) hookResult {
			mapping, _ := o["mapping"].(map[string]any)
			model, _ := body["model"].(string)
			if to, ok := mapping[model].(string); ok && to != "" {
				out := clone(body)
				out["model"] = to
				return hookResult{body: out}
			}
			return cont()
		},
	},
	"param_override": {
		hooks: []string{"on_request"},
		zh:    implText{"请求参数改写", "给请求设置或删除字段，例如统一限制 max_tokens、去掉 temperature"},
		en:    implText{"Request parameter override", "Set or remove request fields, e.g. cap max_tokens everywhere or drop temperature"},
		example: map[string]any{
			"set":   map[string]any{"max_tokens": 4096},
			"unset": []any{"temperature"},
		},
		validate: func(o map[string]any) error {
			set, okSet := o["set"]
			if okSet {
				if _, ok := set.(map[string]any); !ok {
					return fmt.Errorf("set must be an object")
				}
			}
			var unset []any
			if raw, ok := o["unset"]; ok {
				list, ok := raw.([]any)
				if !ok {
					return fmt.Errorf("unset must be a list of field names")
				}
				unset = list
			}
			if len(asMap(set)) == 0 && len(unset) == 0 {
				return fmt.Errorf("set or unset is required")
			}
			touched := make([]string, 0, len(unset)+2)
			for k := range asMap(set) {
				touched = append(touched, k)
			}
			for _, item := range unset {
				s, ok := item.(string)
				if !ok {
					return fmt.Errorf("unset must be a list of field names")
				}
				touched = append(touched, s)
			}
			for _, f := range touched {
				switch f {
				case "model", "messages", "input":
					return fmt.Errorf("cannot change %s", f)
				}
			}
			if raw, ok := o["formats"]; ok {
				list, ok := raw.([]any)
				if !ok {
					return fmt.Errorf("formats must be a list")
				}
				for _, item := range list {
					s, _ := item.(string)
					if s != "openai" && s != "anthropic" && s != "responses" {
						return fmt.Errorf("unknown format: %s", s)
					}
				}
			}
			return nil
		},
		onReq: func(body map[string]any, ctx Context, o map[string]any) hookResult {
			if raw, ok := o["formats"]; ok {
				list, _ := raw.([]any)
				match := false
				for _, item := range list {
					if item == ctx.Format {
						match = true
					}
				}
				if !match {
					return cont()
				}
			}
			out := clone(body)
			for k, v := range asMap(o["set"]) {
				out[k] = v
			}
			if raw, ok := o["unset"]; ok {
				list, _ := raw.([]any)
				for _, item := range list {
					if key, ok := item.(string); ok {
						delete(out, key)
					}
				}
			}
			return hookResult{body: out}
		},
	},
	"system_prompt": {
		hooks: []string{"on_request"},
		zh:    implText{"追加系统提示", "给每个请求追加一段系统提示，例如统一要求用中文回答"},
		en:    implText{"Append system prompt", "Append a system prompt to every request, e.g. require answers in a particular language"},
		example: map[string]any{
			"text":     "请始终用简体中文回答。",
			"position": "append",
		},
		validate: func(o map[string]any) error {
			text, ok := o["text"].(string)
			if !ok || text == "" {
				return fmt.Errorf("options.text is required")
			}
			if pos, ok := o["position"]; ok {
				if pos != "append" && pos != "prepend" {
					return fmt.Errorf("position must be append or prepend")
				}
			}
			return nil
		},
		onReq: func(body map[string]any, ctx Context, o map[string]any) hookResult {
			text, _ := o["text"].(string)
			pos := "append"
			if v, ok := o["position"].(string); ok {
				pos = v
			}
			return hookResult{body: addSystem(body, ctx.Format, text, pos)}
		},
	},
	"word_guard": {
		hooks: []string{"on_request"},
		hooksFor: func(o map[string]any) []string {
			if mode, _ := o["mode"].(string); mode == "mask" {
				return []string{"on_event", "on_response"}
			}
			return []string{"on_request"}
		},
		zh: implText{"敏感词", "请求含敏感词时拒绝，或把回复里的敏感词替换成 ***"},
		en: implText{"Sensitive words", "Reject requests containing sensitive words, or replace them with *** in replies"},
		example: map[string]any{
			"words": []any{"示例敏感词"},
			"mode":  "reject",
		},
		validate: func(o map[string]any) error {
			raw, ok := o["words"].([]any)
			if !ok || len(raw) == 0 {
				return fmt.Errorf("options.words is required (non-empty list)")
			}
			for _, item := range raw {
				s, ok := item.(string)
				if !ok || s == "" {
					return fmt.Errorf("words must be non-empty strings")
				}
			}
			if mode, ok := o["mode"].(string); ok && mode != "reject" && mode != "mask" {
				return fmt.Errorf("mode must be reject or mask")
			}
			return nil
		},
		onReq: func(body map[string]any, ctx Context, o map[string]any) hookResult {
			mode, _ := o["mode"].(string)
			if mode == "mask" {
				return cont()
			}
			words := asStrings(o["words"])
			if hits(lastUserText(body, ctx.Format), words) {
				msg := "Request contains blocked content"
				if custom, ok := o["message"].(string); ok && custom != "" {
					msg = custom
				}
				return hookResult{reject: true, status: 400, message: msg}
			}
			return cont()
		},
		onEvent: func(ev map[string]any, ctx Context, o map[string]any) hookResult {
			text, ok := eventText(ev, ctx.Format)
			if !ok || text == "" {
				return cont()
			}
			masked := maskWords(text, asStrings(o["words"]))
			if masked == text {
				return cont()
			}
			return hookResult{event: setEventText(ev, ctx.Format, masked)}
		},
		onResp: func(body map[string]any, ctx Context, o map[string]any) hookResult {
			return hookResult{body: setResponseText(body, ctx.Format, func(t string) string {
				return maskWords(t, asStrings(o["words"]))
			})}
		},
	},
	"remote": {
		hooks:    []string{"on_request", "on_event", "on_response"},
		hooksFor: remoteHooks,
		zh:       implText{"远程节点", "调用远程 Erlang 节点上的中间件模块（分布式 erpc）；节点独立部署、独立升级"},
		en:       implText{"Remote node", "Call a middleware module on a remote Erlang node (distributed erpc); the node is deployed and upgraded independently"},
		example: map[string]any{
			"node":       "mw@127.0.0.1",
			"module":     "my_mw",
			"config":     map[string]any{},
			"events":     false,
			"timeout_ms": 200,
		},
		validate: validateRemote,
		// The Go build has no Erlang distribution: every hook fails open.
		onReq:   func(map[string]any, Context, map[string]any) hookResult { return cont() },
		onEvent: func(map[string]any, Context, map[string]any) hookResult { return cont() },
		onResp:  func(body map[string]any, _ Context, _ map[string]any) hookResult { return hookResult{body: body} },
	},
}

var (
	nodePattern   = regexp.MustCompile(`^[A-Za-z0-9_.-]+@[A-Za-z0-9_.-]+$`)
	modulePattern = regexp.MustCompile(`^[a-z][A-Za-z0-9_]*$`)
)

func validateRemote(o map[string]any) error {
	node, okNode := o["node"].(string)
	module, okMod := o["module"].(string)
	if !okNode || !okMod || node == "" || module == "" {
		return fmt.Errorf("options.node and options.module are required")
	}
	if !nodePattern.MatchString(node) {
		return fmt.Errorf("node must look like name@host")
	}
	if !modulePattern.MatchString(module) {
		return fmt.Errorf("module must be an Erlang module name")
	}
	if raw, ok := o["config"]; ok {
		if _, ok := raw.(map[string]any); !ok {
			return fmt.Errorf("config must be an object")
		}
	}
	if raw, ok := o["events"]; ok {
		if _, ok := raw.(bool); !ok {
			return fmt.Errorf("events must be true or false")
		}
	}
	if raw, ok := o["timeout_ms"]; ok {
		n, ok := toInt(raw)
		if !ok || n < 1 || n > 5000 {
			return fmt.Errorf("timeout_ms must be 1..5000")
		}
	}
	return nil
}

func remoteHooks(o map[string]any) []string {
	if v, _ := o["events"].(bool); v {
		return []string{"on_request", "on_event", "on_response"}
	}
	return []string{"on_request", "on_response"}
}

func validateOptions(impl string, options map[string]any) error {
	spec, ok := builtins[impl]
	if !ok {
		return &Error{Invalid: "impl"}
	}
	if spec.validate == nil {
		return nil
	}
	if err := spec.validate(options); err != nil {
		return &Error{Message: fmt.Sprintf("{invalid_options,<<%q>>}", err.Error())}
	}
	return nil
}

func clone(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	if m == nil {
		return map[string]any{}
	}
	return m
}

func asStrings(v any) []string {
	list, _ := v.([]any)
	out := make([]string, 0, len(list))
	for _, item := range list {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// ---------------------------------------------------------------- hooks -----

func lastUserText(body map[string]any, format string) string {
	messages := body["messages"]
	if format == "responses" {
		if input, ok := body["input"].(string); ok {
			return input
		}
		messages = body["input"]
	}
	list, _ := messages.([]any)
	last := ""
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok || m["role"] != "user" {
			continue
		}
		last = contentText(m["content"])
	}
	return last
}

func contentText(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []any:
		parts := make([]string, 0, len(x))
		for _, item := range x {
			b, ok := item.(map[string]any)
			if !ok {
				continue
			}
			typ, _ := b["type"].(string)
			if typ != "text" && typ != "input_text" && typ != "output_text" {
				continue
			}
			if text, ok := b["text"].(string); ok {
				parts = append(parts, text)
			}
		}
		return strings.Join(parts, "\n")
	default:
		return ""
	}
}

func addSystem(body map[string]any, format, text, position string) map[string]any {
	out := clone(body)
	switch format {
	case "anthropic":
		var blocks []any
		switch sys := out["system"].(type) {
		case string:
			if sys != "" {
				blocks = []any{map[string]any{"type": "text", "text": sys}}
			}
		case []any:
			blocks = sys
		}
		block := map[string]any{"type": "text", "text": text}
		if position == "prepend" {
			out["system"] = append([]any{block}, blocks...)
		} else {
			out["system"] = append(blocks, block)
		}
	case "responses":
		current, _ := out["instructions"].(string)
		if current == "" {
			out["instructions"] = text
		} else if position == "prepend" {
			out["instructions"] = text + "\n\n" + current
		} else {
			out["instructions"] = current + "\n\n" + text
		}
	default:
		list, _ := out["messages"].([]any)
		sys := map[string]any{"role": "system", "content": text}
		if position == "prepend" {
			out["messages"] = append([]any{sys}, list...)
			return out
		}
		split := 0
		for split < len(list) {
			m, ok := list[split].(map[string]any)
			if !ok || (m["role"] != "system" && m["role"] != "developer") {
				break
			}
			split++
		}
		next := make([]any, 0, len(list)+1)
		next = append(next, list[:split]...)
		next = append(next, sys)
		next = append(next, list[split:]...)
		out["messages"] = next
	}
	return out
}

func hitWord(text, word string) bool {
	return strings.Contains(strings.ToLower(text), strings.ToLower(word))
}

func hits(text string, words []string) bool {
	for _, w := range words {
		if hitWord(text, w) {
			return true
		}
	}
	return false
}

func maskWords(text string, words []string) string {
	for _, w := range words {
		if w == "" {
			continue
		}
		re := regexp.MustCompile("(?i)" + regexp.QuoteMeta(w))
		text = re.ReplaceAllString(text, "***")
	}
	return text
}

// eventText extracts the streamed text delta, when the event carries one.
func eventText(ev map[string]any, format string) (string, bool) {
	data, ok := ev["data"].(map[string]any)
	if !ok {
		return "", false
	}
	switch format {
	case "anthropic":
		if data["type"] != "content_block_delta" {
			return "", false
		}
		delta, _ := data["delta"].(map[string]any)
		if delta["type"] != "text_delta" {
			return "", false
		}
		text, ok := delta["text"].(string)
		return text, ok
	case "responses":
		if data["type"] != "response.output_text.delta" {
			return "", false
		}
		text, ok := data["delta"].(string)
		return text, ok
	default:
		choices, _ := data["choices"].([]any)
		if len(choices) == 0 {
			return "", false
		}
		first, _ := choices[0].(map[string]any)
		delta, _ := first["delta"].(map[string]any)
		text, ok := delta["content"].(string)
		return text, ok
	}
}

func setEventText(ev map[string]any, format, text string) map[string]any {
	data, _ := ev["data"].(map[string]any)
	if data == nil {
		return ev
	}
	switch format {
	case "anthropic":
		delta, _ := data["delta"].(map[string]any)
		if delta == nil || delta["type"] != "text_delta" {
			return ev
		}
		delta["text"] = text
	case "responses":
		if data["type"] != "response.output_text.delta" {
			return ev
		}
		data["delta"] = text
	default:
		choices, _ := data["choices"].([]any)
		if len(choices) == 0 {
			return ev
		}
		first, _ := choices[0].(map[string]any)
		delta, _ := first["delta"].(map[string]any)
		if delta == nil {
			return ev
		}
		delta["content"] = text
	}
	return map[string]any{"event": ev["event"], "data": data}
}

func setResponseText(body map[string]any, format string, fn func(string) string) map[string]any {
	out := clone(body)
	switch format {
	case "anthropic":
		blocks, _ := out["content"].([]any)
		for _, item := range blocks {
			b, ok := item.(map[string]any)
			if !ok || b["type"] != "text" {
				continue
			}
			if text, ok := b["text"].(string); ok {
				b["text"] = fn(text)
			}
		}
	case "responses":
		output, _ := out["output"].([]any)
		for _, item := range output {
			o, ok := item.(map[string]any)
			if !ok || o["type"] != "message" {
				continue
			}
			blocks, _ := o["content"].([]any)
			for _, part := range blocks {
				b, ok := part.(map[string]any)
				if !ok || b["type"] != "output_text" {
					continue
				}
				if text, ok := b["text"].(string); ok {
					b["text"] = fn(text)
				}
			}
		}
		if text, ok := out["output_text"].(string); ok {
			out["output_text"] = fn(text)
		}
	default:
		choices, _ := out["choices"].([]any)
		for _, item := range choices {
			c, ok := item.(map[string]any)
			if !ok {
				continue
			}
			message, _ := c["message"].(map[string]any)
			if message == nil {
				continue
			}
			if text, ok := message["content"].(string); ok {
				message["content"] = fn(text)
			}
		}
	}
	return out
}

var _ = json.Marshal
