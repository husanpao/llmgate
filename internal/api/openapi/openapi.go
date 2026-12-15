// Package openapi embeds the published API description, which doubles as the
// inventory of endpoints the gateway must answer. The console documentation
// page and the compatibility gate both read it from here.
package openapi

import (
	_ "embed"
	"encoding/json"
	"strings"
)

//go:embed openapi.json
var zh []byte

//go:embed openapi.en.json
var en []byte

// Doc returns the description in the requested language ("zh" or "en").
func Doc(lang string) []byte {
	if lang == "en" {
		return en
	}
	return zh
}

type document struct {
	Paths map[string]map[string]json.RawMessage `json:"paths"`
}

// Endpoints returns the documented "METHOD /path" keys, with templated
// segments kept as written (e.g. "/api/users/{id}").
func Endpoints() map[string]struct{} {
	out := map[string]struct{}{}
	var doc document
	if err := json.Unmarshal(zh, &doc); err != nil {
		return out
	}
	for path, ops := range doc.Paths {
		for method := range ops {
			out[strings.ToUpper(method)+" "+path] = struct{}{}
		}
	}
	return out
}
