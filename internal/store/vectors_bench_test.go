package store

import (
	"context"
	"math/rand"
	"testing"
)

// BenchmarkMeaningHits100k: the SPEC §14 search target is < 100 ms at 100k notes.
func BenchmarkMeaningHits100k(b *testing.B) {
	s := openTest(b, b.TempDir())
	defer s.Close()
	ctx := context.Background()
	const n, dim = 100_000, 384
	r := rand.New(rand.NewSource(1))
	vec := func() []float32 {
		v := make([]float32, dim)
		var norm float32
		for i := range v {
			v[i] = r.Float32() - 0.5
			norm += v[i] * v[i]
		}
		return v
	}
	tx, _ := s.db.Begin()
	tx.Exec(`INSERT INTO users (id, name, created_at) VALUES (1, 'u', 0) ON CONFLICT DO NOTHING`)
	tx.Exec(`INSERT INTO projects (id, user_id, key, created_at) VALUES (1, 1, '/p', 0)`)
	for i := 1; i <= n; i++ {
		tx.Exec(`INSERT INTO notes (id, user_id, project_id, tool, type, title, source, created_at, updated_at) VALUES (?, 1, 1, 'codex', 'change', 't', 'explicit', 0, 0)`, i)
		tx.Exec(`INSERT INTO note_vectors (note_id, model, vec) VALUES (?, 'm', ?)`, i, encodeVector(vec()))
	}
	if err := tx.Commit(); err != nil {
		b.Fatal(err)
	}
	q := SearchQuery{Vector: vec(), Model: "m", MinScore: 0.27}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := s.meaningHits(ctx, LocalUserID, q); err != nil {
			b.Fatal(err)
		}
	}
}
