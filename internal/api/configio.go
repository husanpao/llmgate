package api

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/husanpao/llmgate/internal/config/exchange"
)

// ConfigExport implements POST /api/config/export: it re-seals every secret with
// a key derived from the passphrase and returns the document plus a download
// file name.
func (a *API) ConfigExport(w http.ResponseWriter, r *http.Request) {
	body, ok := a.readJSON(w, r)
	if !ok {
		return
	}
	passphrase, _ := body["passphrase"].(string)
	data, err := a.exchange.Export(passphrase)
	if err != nil {
		a.exchangeError(w, r, err)
		return
	}
	name := "litegate-config-" + time.Now().UTC().Format("2006-01-02T15:04:05.000Z") + ".json"
	name = strings.ReplaceAll(name, ":", "-")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	writeJSON(w, http.StatusOK, data)
}

// ConfigImport implements POST /api/config/import.
func (a *API) ConfigImport(w http.ResponseWriter, r *http.Request) {
	body, ok := a.readJSON(w, r)
	if !ok {
		return
	}
	mode := "merge"
	if raw, present := body["mode"]; present {
		value, ok := raw.(string)
		if !ok || (value != "merge" && value != "replace") {
			badRequest(w, "Invalid field: mode")
			return
		}
		mode = value
	}
	// A missing passphrase is treated as "not a config file", exactly like the
	// reference's guard on is_binary(Pass).
	passphrase, ok := body["passphrase"].(string)
	if !ok {
		badRequest(w, "Not a LiteGate config file")
		return
	}
	dryRun, _ := body["dry_run"].(bool)
	stats, err := a.exchange.Import(body["data"], passphrase, mode, dryRun)
	if err != nil {
		a.exchangeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

// exchangeError maps an exchange failure to the console error envelope: all
// validation and decryption failures are 400 invalid_request with the reference
// message.
func (a *API) exchangeError(w http.ResponseWriter, r *http.Request, err error) {
	var invalid *exchange.Error
	if errors.As(err, &invalid) {
		message := invalid.Msg
		if len(invalid.Unknown) > 0 {
			message = unknownFieldsMessage(invalid.Unknown, lang(r))
		}
		writeError(w, http.StatusBadRequest, "invalid_request", message)
		return
	}
	a.internal(w, err)
}
