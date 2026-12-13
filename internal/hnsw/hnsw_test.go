package hnsw

import (
	"math"

	"github.com/rateau/kblite/internal/quant"
	"math/rand/v2"
	"sort"
	"testing"
	"time"
)

// clustered imite des embeddings de texte : des vecteurs qui vivent près d'un
// sous-espace de faible dimension (les sujets), regroupés en grappes, plus du
// bruit. Des vecteurs uniformes en 1 536 dimensions seraient un cas d'école
// bien plus dur que la réalité, où aucun index approché n'a de sens.
func clustered(n, dim, intrinsic, clusters int, seed uint64) [][]float32 {
	return clusteredSpread(n, dim, intrinsic, clusters, 1, 0.05, seed)
}

// clusteredSpread règle la difficulté : spread écarte les points de leur
// grappe, noise ajoute du bruit dans toutes les dimensions.
func clusteredSpread(n, dim, intrinsic, clusters int, spread, noise float64, seed uint64) [][]float32 {
	r := rand.New(rand.NewPCG(seed, 1))
	basis := make([][]float32, intrinsic)
	for i := range basis {
		basis[i] = randVec(r, dim)
	}
	centers := make([][]float64, clusters)
	for i := range centers {
		centers[i] = make([]float64, intrinsic)
		for j := range centers[i] {
			centers[i][j] = r.NormFloat64()
		}
	}
	out := make([][]float32, n)
	for i := range out {
		c := centers[r.IntN(clusters)]
		v := make([]float32, dim)
		for j := 0; j < intrinsic; j++ {
			w := float32(c[j] + spread*r.NormFloat64())
			for d := range v {
				v[d] += w * basis[j][d]
			}
		}
		for d := range v {
			v[d] += float32(noise * r.NormFloat64())
		}
		out[i] = norm(v)
	}
	return out
}

func randVec(r *rand.Rand, dim int) []float32 {
	v := make([]float32, dim)
	for i := range v {
		v[i] = float32(r.NormFloat64())
	}
	return norm(v)
}

func norm(v []float32) []float32 {
	var s float64
	for _, x := range v {
		s += float64(x) * float64(x)
	}
	inv := float32(1 / math.Sqrt(s))
	for i := range v {
		v[i] *= inv
	}
	return v
}

func exact(vecs [][]float32, q []float32, k int, accept func(uint32) bool) []Result {
	var all []Result
	for i, v := range vecs {
		if accept == nil || accept(uint32(i)) {
			all = append(all, Result{uint32(i), dot(q, v)})
		}
	}
	sort.Slice(all, func(a, b int) bool { return all[a].Similarity > all[b].Similarity })
	if len(all) > k {
		all = all[:k]
	}
	return all
}

func recall(g *Graph, vecs, queries [][]float32, k, ef int, accept func(uint32) bool) float64 {
	hit, total := 0, 0
	for _, q := range queries {
		want := exact(vecs, q, k, accept)
		got := g.Search(Vectors(vecs).Query(q), k, ef, accept)
		in := map[uint32]bool{}
		for _, r := range got {
			in[r.ID] = true
			if accept != nil && !accept(r.ID) {
				panic("résultat refusé par le filtre")
			}
		}
		for _, r := range want {
			if in[r.ID] {
				hit++
			}
		}
		total += len(want)
	}
	return float64(hit) / float64(total)
}

func TestRecall(t *testing.T) {
	n, dim := 20000, 256
	if testing.Short() {
		n = 5000
	}
	all := clustered(n+200, dim, 64, 300, 7)
	vecs, queries := all[:n], all[n:]

	t0 := time.Now()
	g := Build(Vectors(vecs), len(vecs), DefaultM, DefaultEfConstruction, 0, nil)
	t.Logf("%d vecteurs × %d : construction %v", n, dim, time.Since(t0).Round(time.Millisecond))

	for _, c := range []struct {
		k, ef int
		min   float64
	}{{10, 64, 0.97}, {10, 200, 0.99}, {50, 200, 0.97}} {
		r := recall(g, vecs, queries, c.k, c.ef, nil)
		t.Logf("rappel@%d ef=%d : %.4f", c.k, c.ef, r)
		if r < c.min {
			t.Errorf("rappel@%d ef=%d = %.4f < %.2f", c.k, c.ef, r, c.min)
		}
	}

	// Filtre qui garde un nœud sur cinq : le parcours passe par les autres.
	fifth := func(i uint32) bool { return i%5 == 0 }
	r := recall(g, vecs, queries, 10, 200, fifth)
	t.Logf("rappel@10 ef=200 avec un filtre à 20 %% : %.4f", r)
	if r < 0.95 {
		t.Errorf("rappel filtré = %.4f", r)
	}
	// Les similarités renvoyées sont exactes.
	for _, res := range g.Search(Vectors(vecs).Query(queries[0]), 10, 100, nil) {
		if d := dot(queries[0], vecs[res.ID]); d != res.Similarity {
			t.Fatalf("similarité %v, attendu %v", res.Similarity, d)
		}
	}
}

// TestHardRecall : 128 dimensions intrinsèques et grappes qui se chevauchent,
// bien plus dur que des embeddings de texte. Sert de garde-fou, pas de vitrine.
func TestHardRecall(t *testing.T) {
	if testing.Short() {
		t.Skip()
	}
	all := clusteredSpread(10200, 256, 128, 300, 2, 0.1, 9)
	vecs, queries := all[:10000], all[10000:]
	g := Build(Vectors(vecs), len(vecs), DefaultM, DefaultEfConstruction, 0, nil)
	r10, r50 := recall(g, vecs, queries, 10, 200, nil), recall(g, vecs, queries, 50, 200, nil)
	t.Logf("cas dur, ef=200 : rappel@10 %.4f, rappel@50 %.4f", r10, r50)
	if r10 < 0.95 || r50 < 0.9 {
		t.Errorf("rappel trop bas sur le cas dur")
	}
}

// TestRecallInt8 : graphe construit et parcouru sur des vecteurs compressés
// en int8, comparé à la vérité en float32. Rappel mesuré avant tout
// recalcul exact des candidats.
func TestRecallInt8(t *testing.T) {
	n, dim := 10000, 256
	if testing.Short() {
		n = 3000
	}
	all := clustered(n+200, dim, 64, 300, 11)
	vecs, queries := all[:n], all[n:]
	st := quant.NewStore(dim)
	for _, v := range vecs {
		st.Append(v)
	}
	g := Build(st, n, DefaultM, DefaultEfConstruction, 0, nil)
	hit, total := 0, 0
	for _, q := range queries {
		want := exact(vecs, q, 10, nil)
		in := map[uint32]bool{}
		for _, r := range g.Search(st.Query(q).Sim, 40, 200, nil) {
			in[r.ID] = true
		}
		for _, w := range want {
			total++
			if in[w.ID] {
				hit++
			}
		}
	}
	r := float64(hit) / float64(total)
	t.Logf("int8, %d × %d : les 10 vrais voisins sont parmi les 40 candidats dans %.4f des cas", n, dim, r)
	if r < 0.99 {
		t.Fatalf("rappel int8 : %.4f", r)
	}
}

func TestAddMatchesBuild(t *testing.T) {
	all := clustered(3100, 64, 16, 50, 3)
	vecs, queries := all[:3000], all[3000:]
	g := New(Vectors(vecs), DefaultM, DefaultEfConstruction)
	for range vecs {
		g.Add()
	}
	if r := recall(g, vecs, queries, 10, 100, nil); r < 0.97 {
		t.Fatalf("rappel après Add : %.4f", r)
	}
	// Ajout incrémental après une construction parallèle.
	b := Build(Vectors(vecs), 2000, DefaultM, DefaultEfConstruction, 4, nil)
	for range vecs[2000:] {
		b.Add()
	}
	if r := recall(b, vecs, queries, 10, 100, nil); r < 0.97 {
		t.Fatalf("rappel après Build puis Add : %.4f", r)
	}
}

func TestMarshal(t *testing.T) {
	all := clustered(2100, 64, 16, 50, 5)
	vecs, queries := all[:2000], all[2000:]
	g := Build(Vectors(vecs), len(vecs), DefaultM, DefaultEfConstruction, 0, nil)
	data := g.MarshalBinary()
	h, err := UnmarshalGraph(data, Vectors(vecs), len(vecs))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range queries[:20] {
		a, b := g.Search(Vectors(vecs).Query(q), 10, 64, nil), h.Search(Vectors(vecs).Query(q), 10, 64, nil)
		for i := range a {
			if a[i] != b[i] {
				t.Fatalf("résultats différents après relecture")
			}
		}
	}
	if _, err := UnmarshalGraph(data, Vectors(vecs[:10]), 10); err == nil {
		t.Fatal("nombre de vecteurs différent accepté")
	}
	if _, err := UnmarshalGraph(data[:len(data)-3], Vectors(vecs), len(vecs)); err == nil {
		t.Fatal("graphe tronqué accepté")
	}

	// 5 % des vecteurs disparus : le graphe est contourné sans planter et
	// garde un bon rappel sur ce qui reste.
	holes := make([][]float32, len(vecs))
	copy(holes, vecs)
	for i := 1; i < len(holes); i += 20 {
		holes[i] = nil
	}
	h, err = UnmarshalGraph(data, Vectors(holes), len(holes))
	if err != nil {
		t.Fatal(err)
	}
	if !h.Healthy() {
		t.Skip("point d'entrée tombé dans un trou")
	}
	alive := func(i uint32) bool { return holes[i] != nil }
	if r := recall(h, vecs, queries, 10, 100, alive); r < 0.95 {
		t.Fatalf("rappel avec des trous : %.4f", r)
	}
	grown := append(Vectors(holes), vecs[:8]...)
	h2, err := UnmarshalGraph(data, grown, len(holes))
	if err != nil {
		t.Fatal(err)
	}
	for range 8 {
		h2.Add() // l'ajout continue de marcher
	}
}

func TestEmpty(t *testing.T) {
	v := Vectors{{1, 0}}
	g := New(v, 0, 0)
	if g.Search(v.Query([]float32{1, 0}), 5, 10, nil) != nil {
		t.Fatal("graphe vide")
	}
	g.Add()
	if r := g.Search(v.Query([]float32{1, 0}), 5, 10, nil); len(r) != 1 || r[0].ID != 0 {
		t.Fatalf("un seul nœud : %v", r)
	}
	if b := Build(Vectors{}, 0, 0, 0, 0, nil); b.Len() != 0 {
		t.Fatal("Build vide")
	}
}

func BenchmarkDot1536(b *testing.B) {
	r := rand.New(rand.NewPCG(1, 1))
	x, y := randVec(r, 1536), randVec(r, 1536)
	for b.Loop() {
		dot(x, y)
	}
}
