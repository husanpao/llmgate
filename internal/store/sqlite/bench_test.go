package sqlite

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/husanpao/llmgate/internal/store"
)

func benchDB(b *testing.B) *DB {
	b.Helper()
	db, err := Open(filepath.Join(b.TempDir(), "bench.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = db.Close() })
	return db
}

func BenchmarkSettingGet(b *testing.B) {
	db := benchDB(b)
	if err := db.SetSetting("http_port", json.RawMessage("8080")); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, ok, err := db.Setting("http_port"); err != nil || !ok {
			b.Fatalf("read failed: %v", err)
		}
	}
}

func BenchmarkSettingGetParallel(b *testing.B) {
	db := benchDB(b)
	if err := db.SetSetting("http_port", json.RawMessage("8080")); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			_, _, _ = db.Setting("http_port")
		}
	})
}

func BenchmarkSettingSet(b *testing.B) {
	db := benchDB(b)
	raw := json.RawMessage("8080")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := db.SetSetting("http_port", raw); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkUserByUsername(b *testing.B) {
	db := benchDB(b)
	u := store.User{ID: "user_1", Username: "alice", PasswordHash: "h", Role: "admin", Enabled: true, CreatedAt: 1}
	if err := db.CreateUser(u); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := db.UserByUsername("alice"); err != nil {
			b.Fatal(err)
		}
	}
}
