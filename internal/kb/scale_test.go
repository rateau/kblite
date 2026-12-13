package kb

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// TestScale mesure l'index vectoriel à grande échelle, sur des vecteurs
// synthétiques en grappes : KB_BENCH_N=50000 go test -run Scale -v -timeout 30m ./internal/kb
func TestScale(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("KB_BENCH_N"))
	if n == 0 {
		t.Skip()
	}
	dim := 1536
	root := t.TempDir()
	Init(root)
	os.RemoveAll(filepath.Join(root, "docs"))
	os.MkdirAll(filepath.Join(root, "docs"), 0o755)
	for i := range n {
		d := Doc{Title: fmt.Sprintf("Question %d", i), Tags: []string{[]string{"rare", "a", "b", "c", "d", "e", "f", "g", "h", "i"}[i%10]}, Body: "Réponse."}
		os.WriteFile(filepath.Join(root, "docs", fmt.Sprintf("q%06d.md", i)), d.Markdown(), 0o644)
	}
	k, _ := Open(root)
	pool := synthVecs(n+100, dim, 1)
	items, _ := k.Store.MissingVectors("m", 1<<30)
	truth := map[string][]float32{}
	vecs := make([][]float32, len(items))
	for i, it := range items {
		vecs[i] = pool[i]
		truth[it.ID] = pool[i]
	}
	k.Store.PutVectors("m", items, vecs)
	k.Close()
	queries := pool[n:]
	b := &vecBase{t: t, model: "m", truth: truth}

	timeit := func(f func()) time.Duration { t0 := time.Now(); f(); return time.Since(t0) }
	lat := func(f Filter) time.Duration {
		d := timeit(func() {
			for _, q := range queries {
				k.Store.Nearest("m", q, f, 50)
			}
		})
		return d / time.Duration(len(queries))
	}

	t.Cleanup(func() { hnswMin, exactFilterFactor = 50000, 5000 })
	hnswMin = 1 << 30 // graphe désactivé
	k, _ = Open(root)
	b.k = k
	t.Logf("%d × %d, recherche exacte", n, dim)
	t.Logf("  premier chargement : %v", timeit(func() { k.Store.VectorIndex("m") }).Round(time.Millisecond))
	if st, _ := k.Store.VectorIndex("m"); true {
		t.Logf("  mémoire des vecteurs : %.0f Mo (%.0f Mo en float32)", float64(st.Bytes)/1e6, float64(st.Vectors*dim*4)/1e6)
	}
	t.Logf("  recherche : %v, filtrée (10 %%) : %v", lat(Filter{}).Round(time.Microsecond), lat(Filter{Tag: "rare"}).Round(time.Microsecond))

	hnswMin = 1000
	var built int
	t.Logf("HNSW, construction : %v", timeit(func() { built, _ = k.Store.BuildVectorIndex("m") }).Round(time.Second))
	_ = built
	t.Logf("  recherche : %v, filtrée 10 %% (exacte) : %v", lat(Filter{}).Round(time.Microsecond), lat(Filter{Tag: "rare"}).Round(time.Microsecond))
	exactFilterFactor = 0
	t.Logf("  filtrée 10 %% dans le graphe : %v, rappel@10 %.4f", lat(Filter{Tag: "rare"}).Round(time.Microsecond),
		b.recall(queries, Filter{Tag: "rare"}, func(id string) bool { return k.mustTags(t, id) == "rare" }))
	exactFilterFactor = 5000
	t.Logf("  rappel@10 : %.4f", b.recall(queries, Filter{}, nil))
	hit, tot := 0, 0
	for _, q := range queries {
		got, _ := k.Store.Nearest("m", q, Filter{}, 50)
		in := map[string]bool{}
		for _, g := range got {
			in[g.ID] = true
		}
		for _, id := range b.exact(normalize(q), 50, nil) {
			tot++
			if in[id] {
				hit++
			}
		}
	}
	t.Logf("  rappel@50 : %.4f", float64(hit)/float64(tot))
	var size int
	k.Store.db.QueryRow(`SELECT length(data) FROM vector_graphs`).Scan(&size)
	t.Logf("  graphe enregistré : %.1f Mo", float64(size)/1e6)
	k.Close()

	k, _ = Open(root)
	t.Logf("  réouverture, premier chargement avec le graphe : %v", timeit(func() { k.Store.VectorIndex("m") }).Round(time.Millisecond))
	st, _ := k.Store.VectorIndex("m")
	t.Logf("  %+v, reconstructions : %d", st, graphBuilds.Load())
	k.Close()
}
