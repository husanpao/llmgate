package config

import "testing"

func BenchmarkGetCached(b *testing.B) {
	r := New()
	r.Get("http_port")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if r.Int("http_port") != 4000 {
			b.Fatal("unexpected value")
		}
	}
}

func BenchmarkGetParallel(b *testing.B) {
	r := New()
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			_ = r.Bool("console_auth")
		}
	})
}

func BenchmarkAll(b *testing.B) {
	r := New()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if len(r.All()) != 87 {
			b.Fatal("unexpected entry count")
		}
	}
}
