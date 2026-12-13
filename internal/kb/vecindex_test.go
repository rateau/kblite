package kb

import (
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/rateau/kblite/internal/hnsw"
)

// lowThreshold abaisse le seuil du graphe et le facteur qui envoie les
// recherches filtrées en exact (petit : le graphe sert même filtré).
func lowThreshold(t *testing.T, min, factor int) {
	oldMin, oldFactor := hnswMin, exactFilterFactor
	hnswMin, exactFilterFactor = min, factor
	t.Cleanup(func() { hnswMin, exactFilterFactor = oldMin, oldFactor })
}

// synthVecs : vecteurs en grappes autour d'un sous-espace, comme des
// embeddings de texte (voir internal/hnsw).
func synthVecs(n, dim int, seed uint64) [][]float32 {
	r := rand.New(rand.NewPCG(seed, 2))
	const intrinsic, clusters = 24, 40
	basis := make([][]float64, intrinsic)
	for i := range basis {
		basis[i] = make([]float64, dim)
		for d := range basis[i] {
			basis[i][d] = r.NormFloat64()
		}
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
		for j := range intrinsic {
			w := c[j] + r.NormFloat64()
			for d := range v {
				v[d] += float32(w * basis[j][d])
			}
		}
		for d := range v {
			v[d] += float32(0.1 * r.NormFloat64())
		}
		out[i] = normalize(v)
	}
	return out
}

type vecBase struct {
	t     *testing.T
	root  string
	k     *KB
	model string
	truth map[string][]float32 // vecteur courant de chaque fiche
}

func newVecBase(t *testing.T, encrypted bool, n int) *vecBase {
	root := t.TempDir()
	if encrypted {
		id := isolateKeys(t)
		if err := InitEncrypted(root, id.Recipient(), "test"); err != nil {
			t.Fatal(err)
		}
	} else if err := Init(root); err != nil {
		t.Fatal(err)
	}
	b := &vecBase{t: t, root: root, model: "synth", truth: map[string][]float32{}}
	box, _, err := Unlock(root)
	if err != nil {
		t.Fatal(err)
	}
	os.RemoveAll(filepath.Join(root, "docs"))
	os.MkdirAll(filepath.Join(root, "docs"), 0o755)
	for i := range n {
		tag := "commun"
		if i%10 == 0 {
			tag = "rare"
		}
		d := Doc{Title: fmt.Sprintf("Question %d", i), Tags: []string{tag}, Body: fmt.Sprintf("Réponse %d.", i)}
		if err := box.WriteFile(filepath.Join(root, "docs", fmt.Sprintf("q%05d.md", i)), d.Markdown(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if b.k, err = Open(root); err != nil {
		t.Fatal(err)
	}
	b.embed(synthVecs(n+500, 64, 1))
	return b
}

// embed donne un vecteur à toutes les fiches qui n'en ont pas, en piochant
// dans pool.
func (b *vecBase) embed(pool [][]float32) {
	b.t.Helper()
	items, err := b.k.Store.MissingVectors(b.model, 1<<20)
	if err != nil {
		b.t.Fatal(err)
	}
	vecs := make([][]float32, len(items))
	base := len(b.truth)
	for i, it := range items {
		vecs[i] = pool[(base+i)%len(pool)]
		b.truth[it.ID] = vecs[i]
	}
	if err := b.k.Store.PutVectors(b.model, items, vecs); err != nil {
		b.t.Fatal(err)
	}
}

func (b *vecBase) exact(q []float32, k int, keep func(id string) bool) []string {
	var all []scored
	for id, v := range b.truth {
		if keep == nil || keep(id) {
			all = append(all, scored{id, hnsw.Dot(q, v)})
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Similarity > all[j].Similarity })
	var ids []string
	for _, s := range all[:min(k, len(all))] {
		ids = append(ids, s.ID)
	}
	return ids
}

func (b *vecBase) recall(queries [][]float32, f Filter, keep func(string) bool) float64 {
	b.t.Helper()
	hit, total := 0, 0
	for _, q := range queries {
		got, err := b.k.Store.Nearest(b.model, q, f, 10)
		if err != nil {
			b.t.Fatal(err)
		}
		in := map[string]bool{}
		for i, g := range got {
			if keep != nil && !keep(g.ID) {
				b.t.Fatalf("%s ne passe pas le filtre", g.ID)
			}
			if _, ok := b.truth[g.ID]; !ok {
				b.t.Fatalf("%s n'existe plus", g.ID)
			}
			if i > 0 && g.Similarity > got[i-1].Similarity {
				b.t.Fatal("résultats mal triés")
			}
			// Similarités calculées sur les codes int8 : à 0,01 près.
			if want := hnsw.Dot(normalize(q), b.truth[g.ID]); math.Abs(float64(want-g.Similarity)) > 0.01 {
				b.t.Fatalf("similarité %v, attendu %v", g.Similarity, want)
			}
			in[g.ID] = true
		}
		for _, id := range b.exact(normalize(q), 10, keep) {
			total++
			if in[id] {
				hit++
			}
		}
	}
	return float64(hit) / float64(total)
}

func (b *vecBase) stats() VectorIndexStats {
	st, err := b.k.Store.VectorIndex(b.model)
	if err != nil {
		b.t.Fatal(err)
	}
	return st
}

func TestVectorIndexHNSW(t *testing.T) {
	for _, encrypted := range []bool{false, true} {
		t.Run(fmt.Sprintf("chiffré=%v", encrypted), func(t *testing.T) {
			lowThreshold(t, 1000, 10)
			b := newVecBase(t, encrypted, 3000)
			queries := synthVecs(60, 64, 99)
			rare := func(id string) bool { return b.k.mustTags(t, id) == "rare" }

			// Commande ponctuelle : pas de construction en arrière-plan.
			if st := b.stats(); st.Vectors != 3000 || st.Graph {
				t.Fatalf("avant construction : %+v", st)
			}
			if r := b.recall(queries, Filter{}, nil); r < 0.98 {
				t.Fatalf("recherche exacte : rappel %.3f", r)
			}
			builds := graphBuilds.Load()
			if n, err := b.k.Store.BuildVectorIndex(b.model); err != nil || n != 3000 {
				t.Fatalf("construction : %d, %v", n, err)
			}
			if st := b.stats(); !st.Graph {
				t.Fatalf("après construction : %+v", st)
			}
			if r := b.recall(queries, Filter{}, nil); r < 0.97 {
				t.Fatalf("graphe : rappel@10 %.3f", r)
			}
			// 300 fiches « rare » sur 3 000, facteur 10 : parcours filtré du graphe.
			if r := b.recall(queries, Filter{Tag: "rare"}, rare); r < 0.95 {
				t.Fatalf("graphe filtré : rappel@10 %.3f", r)
			}

			// Modifications : 20 fiches réécrites, 10 supprimées. L'index suit
			// sans reconstruire.
			box := b.k.Box
			for i := 0; i < 20; i++ {
				d := Doc{Title: fmt.Sprintf("Question %d révisée", i), Tags: []string{"commun"}, Body: "Nouvelle réponse."}
				box.WriteFile(filepath.Join(b.root, "docs", fmt.Sprintf("q%05d.md", i)), d.Markdown(), 0o644)
			}
			for i := 20; i < 30; i++ {
				os.Remove(filepath.Join(b.root, "docs", fmt.Sprintf("q%05d.md", i)))
				delete(b.truth, fmt.Sprintf("q%05d", i))
			}
			if _, err := b.k.Resync(); err != nil {
				t.Fatal(err)
			}
			b.embed(synthVecs(20, 64, 77))
			if st := b.stats(); !st.Graph || st.Vectors != 2990 || st.Dead != 30 {
				t.Fatalf("après modifications : %+v", st)
			}
			if r := b.recall(append(queries, synthVecs(20, 64, 77)...), Filter{}, nil); r < 0.97 {
				t.Fatalf("après modifications : rappel@10 %.3f", r)
			}
			if graphBuilds.Load() != builds+1 {
				t.Fatal("reconstruction inutile")
			}

			// Réouverture : le graphe enregistré (et ses ajouts) est relu.
			if err := b.k.Close(); err != nil {
				t.Fatal(err)
			}
			var err error
			if b.k, err = Open(b.root); err != nil {
				t.Fatal(err)
			}
			if st := b.stats(); !st.Graph || st.Vectors != 2990 {
				t.Fatalf("après réouverture : %+v", st)
			}
			if r := b.recall(queries, Filter{}, nil); r < 0.97 {
				t.Fatalf("après réouverture : rappel@10 %.3f", r)
			}
			if graphBuilds.Load() != builds+1 {
				t.Fatal("graphe reconstruit au lieu d'être relu")
			}

			// Un tiers des fiches supprimées : en arrière-plan, le graphe est
			// reconstruit sans les morts.
			b.k.Store.SetBackgroundIndex(true)
			for i := 30; i < 1030; i++ {
				os.Remove(filepath.Join(b.root, "docs", fmt.Sprintf("q%05d.md", i)))
				delete(b.truth, fmt.Sprintf("q%05d", i))
			}
			if _, err := b.k.Resync(); err != nil {
				t.Fatal(err)
			}
			if r := b.recall(queries, Filter{}, nil); r < 0.97 { // pendant la reconstruction
				t.Fatalf("pendant la compaction : rappel@10 %.3f", r)
			}
			b.k.Store.vec.buildWG.Wait()
			if st := b.stats(); !st.Graph || st.Vectors != 1990 || st.Dead != 0 {
				t.Fatalf("après compaction : %+v", st)
			}
			if r := b.recall(queries, Filter{}, nil); r < 0.97 {
				t.Fatalf("après compaction : rappel@10 %.3f", r)
			}

			// Sous le seuil, retour à la recherche exacte.
			hnswMin = 5000
			if r := b.recall(queries, Filter{}, nil); r < 0.98 {
				t.Fatalf("sous le seuil : rappel %.3f", r)
			}
			b.k.Close()
		})
	}
}

// Un graphe enregistré illisible n'empêche pas de chercher : il est ignoré.
func TestVectorGraphCorrupt(t *testing.T) {
	lowThreshold(t, 500, 10)
	b := newVecBase(t, false, 800)
	if _, err := b.k.Store.BuildVectorIndex(b.model); err != nil {
		t.Fatal(err)
	}
	b.k.Close()
	k, err := Open(b.root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k.Store.db.Exec(`UPDATE vector_graphs SET data = substr(data, 1, length(data) - 10)`); err != nil {
		t.Fatal(err)
	}
	b.k = k
	if st := b.stats(); st.Graph || st.Vectors != 800 {
		t.Fatalf("graphe tronqué : %+v", st)
	}
	if r := b.recall(synthVecs(10, 64, 5), Filter{}, nil); r < 0.98 {
		t.Fatalf("rappel %.3f", r)
	}
	k.Close()
}

func (k *KB) mustTags(t *testing.T, id string) string {
	d, ok, err := k.Store.Get(id)
	if err != nil || !ok {
		t.Fatalf("%s : %v", id, err)
	}
	return d.Tags[0]
}
