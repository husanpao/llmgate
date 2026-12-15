// Package backup snapshot the configuration to <data_dir>/backups/ on a
// schedule (lg_backup). Snapshots are encrypted with the configured
// backup_passphrase through the config export, and rolled over by backup_keep.
package backup

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/husanpao/llmgate/internal/config"
	"github.com/husanpao/llmgate/internal/store/sqlite"
)

var namePattern = regexp.MustCompile(`^litegate-backup-\d{8}-\d{6}(-\d{3})?\.json$`)

// ErrInvalidName rejects names outside the backup directory convention.
var ErrInvalidName = errors.New("invalid_name")

// ErrNotFound reports a missing backup file.
var ErrNotFound = errors.New("not_found")

// ErrPassphrase reports a missing or too short backup passphrase.
var ErrPassphrase = errors.New("Invalid setting: backup_passphrase")

// ExportFunc writes the configuration document encrypted with passphrase.
type ExportFunc func(passphrase string) (map[string]any, error)

// Options wires the service.
type Options struct {
	Config *config.Resolver
	Store  *sqlite.DB
	Export ExportFunc
	Logger *slog.Logger
	Now    func() time.Time
}

// Service manages the backup directory.
type Service struct {
	cfg    *config.Resolver
	db     *sqlite.DB
	export ExportFunc
	log    *slog.Logger
	now    func() time.Time
}

// New builds the service.
func New(o Options) *Service {
	log := o.Logger
	if log == nil {
		log = slog.Default()
	}
	now := o.Now
	if now == nil {
		now = time.Now
	}
	return &Service{cfg: o.Config, db: o.Store, export: o.Export, log: log, now: now}
}

func (s *Service) dir() string {
	return filepath.Join(s.cfg.DataDir(), "backups")
}

// Enabled reports backup_enabled.
func (s *Service) Enabled() bool { return s.cfg.Bool("backup_enabled") }

// Status returns the latest run result from the meta table, or nil.
func (s *Service) Status() any {
	if s.db == nil {
		return nil
	}
	var raw string
	err := s.db.SQLDB().QueryRow(`SELECT value FROM meta WHERE key = 'backup'`).Scan(&raw)
	if err != nil {
		return nil
	}
	var out any
	if json.Unmarshal([]byte(raw), &out) != nil {
		return nil
	}
	return out
}

// List returns the backups newest first.
func (s *Service) List() []map[string]any {
	files := s.files()
	out := make([]map[string]any, 0, len(files))
	for _, f := range files {
		out = append(out, map[string]any{"file": f.name, "size": f.size, "mtime": f.mtime})
	}
	return out
}

type backupFile struct {
	name  string
	size  int64
	mtime int64
}

func (s *Service) files() []backupFile {
	entries, err := os.ReadDir(s.dir())
	if err != nil {
		return nil
	}
	out := make([]backupFile, 0, len(entries))
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !namePattern.MatchString(name) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, backupFile{name: name, size: info.Size(), mtime: info.ModTime().UnixMilli()})
	}
	// The name carries a timestamp, so lexical order is newest first.
	sort.Slice(out, func(i, j int) bool { return out[i].name > out[j].name })
	return out
}

// Run writes one snapshot immediately.
func (s *Service) Run() (map[string]any, error) {
	passphrase := s.cfg.Str("backup_passphrase")
	if len(passphrase) < 8 {
		s.finish(nil, ErrPassphrase)
		return nil, ErrPassphrase
	}
	if s.export == nil {
		err := errors.New("config export is not available")
		s.finish(nil, err)
		return nil, err
	}
	doc, err := s.export(passphrase)
	if err != nil {
		s.finish(nil, err)
		return nil, err
	}
	data, err := json.Marshal(doc)
	if err != nil {
		s.finish(nil, err)
		return nil, err
	}
	name := s.name()
	if err := os.MkdirAll(s.dir(), 0o755); err != nil {
		err = fmt.Errorf("backup dir: %w", err)
		s.finish(nil, err)
		return nil, err
	}
	tmp := filepath.Join(s.dir(), name+".tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		_ = os.Remove(tmp)
		err = fmt.Errorf("write: %w", err)
		s.finish(nil, err)
		return nil, err
	}
	if err := os.Rename(tmp, filepath.Join(s.dir(), name)); err != nil {
		_ = os.Remove(tmp)
		err = fmt.Errorf("rename: %w", err)
		s.finish(nil, err)
		return nil, err
	}
	s.prune()
	info := map[string]any{"file": name, "size": len(data)}
	s.finish(info, nil)
	return info, nil
}

// Delete removes one backup by name.
func (s *Service) Delete(name string) error {
	if !namePattern.MatchString(name) {
		return ErrInvalidName
	}
	err := os.Remove(filepath.Join(s.dir(), name))
	if errors.Is(err, os.ErrNotExist) {
		return ErrNotFound
	}
	return err
}

// name builds the exact-to-the-millisecond file name (local time).
func (s *Service) name() string {
	for {
		name := "litegate-backup-" + s.now().Format("20060102-150405-000") + ".json"
		if _, err := os.Stat(filepath.Join(s.dir(), name)); errors.Is(err, os.ErrNotExist) {
			return name
		}
		time.Sleep(time.Millisecond)
	}
}

// prune keeps the newest backup_keep files.
func (s *Service) prune() {
	files := s.files()
	keep := int(s.cfg.Int("backup_keep"))
	if keep < 1 {
		keep = 1
	}
	for i := keep; i < len(files); i++ {
		_ = os.Remove(filepath.Join(s.dir(), files[i].name))
	}
}

func (s *Service) finish(info map[string]any, err error) {
	status := map[string]any{"at": s.now().UnixMilli(), "ok": err == nil}
	if err == nil {
		status["file"] = info["file"]
		status["size"] = info["size"]
		s.log.Info("config backup written", "file", info["file"], "size", info["size"])
	} else {
		status["error"] = err.Error()
		s.log.Error("config backup failed", "error", err)
	}
	if s.db == nil {
		return
	}
	raw, _ := json.Marshal(status)
	_, _ = s.db.SQLDB().Exec(`INSERT INTO meta (key, value) VALUES ('backup', ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, string(raw))
}

// Message renders the API error text of a failure.
func Message(err error) string {
	switch {
	case errors.Is(err, ErrInvalidName):
		return "invalid_name"
	case errors.Is(err, ErrNotFound):
		return "not_found"
	case errors.Is(err, ErrPassphrase):
		return "Invalid setting: backup_passphrase"
	}
	text := err.Error()
	if strings.HasPrefix(text, "write:") || strings.HasPrefix(text, "rename:") ||
		strings.HasPrefix(text, "backup dir:") {
		return text
	}
	return text
}
