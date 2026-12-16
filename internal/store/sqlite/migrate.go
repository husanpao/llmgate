package sqlite

import (
	"database/sql"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/husanpao/llmgate/internal/config"
)

type migration struct {
	version int
	name    string
	body    string
}

// migrate applies every embedded migration whose version is above the current
// PRAGMA user_version. Before an upgrade it writes a consistent copy of the
// database to <data_dir>/backups so a failed upgrade is always recoverable.
func migrate(db *sql.DB, dataDir string) error {
	entries, err := fs.ReadDir(migrationFS, "migrations")
	if err != nil {
		return err
	}
	var migrations []migration
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		ver, err := strconv.Atoi(strings.SplitN(e.Name(), "_", 2)[0])
		if err != nil {
			return fmt.Errorf("migration %s: bad version prefix", e.Name())
		}
		// embed.FS paths always use forward slashes; filepath.Join would emit
		// backslashes on Windows and make the lookup fail.
		body, err := fs.ReadFile(migrationFS, path.Join("migrations", e.Name()))
		if err != nil {
			return err
		}
		migrations = append(migrations, migration{version: ver, name: e.Name(), body: string(body)})
	}
	sort.Slice(migrations, func(i, j int) bool { return migrations[i].version < migrations[j].version })

	var current int
	if err := db.QueryRow("PRAGMA user_version").Scan(&current); err != nil {
		return err
	}
	if len(migrations) == 0 || current >= migrations[len(migrations)-1].version {
		return nil
	}

	if current > 0 {
		if err := backupBeforeMigration(db, dataDir, current); err != nil {
			return fmt.Errorf("backup before migration: %w", err)
		}
	}

	for _, m := range migrations {
		if m.version <= current {
			continue
		}
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(m.body); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("migration %s: %w", m.name, err)
		}
		if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", m.version)); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("migration %s: set version: %w", m.name, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("migration %s: commit: %w", m.name, err)
		}
		slog.Info("applied database migration", "file", m.name, "version", m.version)
	}
	return nil
}

func backupBeforeMigration(db *sql.DB, dataDir string, version int) error {
	dir := filepath.Join(dataDir, "backups")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	name := fmt.Sprintf("pre-migrate-v%d-%s.db", version, time.Now().UTC().Format("20060102T150405Z"))
	path := filepath.Join(dir, name)
	if _, err := db.Exec("VACUUM INTO ?", path); err != nil {
		return err
	}
	slog.Info("database backed up before migration", "path", path)
	return nil
}

// ensure the config package is used for its SettingsStore signature check.
var _ config.SettingsStore = (*DB)(nil)
