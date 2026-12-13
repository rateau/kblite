package embed

import (
	"encoding/json"
	"math"
	"os"
	"testing"
)

type reference struct {
	Corpus []string `json:"corpus"`
	Models map[string]struct {
		IDs        [][]int     `json:"ids"`
		Embeddings [][]float64 `json:"embeddings"`
	} `json:"models"`
}

func loadReference(t *testing.T) reference {
	data, err := os.ReadFile("testdata/reference.json")
	if err != nil {
		t.Fatal(err)
	}
	var r reference
	if err := json.Unmarshal(data, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

// TestMatchesReference compare tokens et vecteurs à ceux de la bibliothèque
// de référence (tokenizers 0.23 et model2vec 0.13, voir testdata), sur des
// textes choisis pour piéger : accents, ponctuation, emoji, chinois,
// caractères de contrôle, tokens spéciaux écrits en clair, textes très longs.
func TestMatchesReference(t *testing.T) {
	ref := loadReference(t)
	for name, want := range ref.Models {
		t.Run(name, func(t *testing.T) {
			m, err := Load("testdata/" + name)
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			for i, text := range ref.Corpus {
				got := m.tok.Encode(text)
				if !equalInts(got, want.IDs[i]) {
					t.Errorf("tokens de %.40q :\n  obtenu  %v\n  attendu %v", text, head(got), head(want.IDs[i]))
				}
			}
			// La référence rend les vecteurs d'un modèle float16 arrondis en
			// float16 ; les nôtres restent en float32.
			tol := 1e-5
			if m.table.dtype == "F16" {
				tol = 1e-3
			}
			embs := m.Embed(ref.Corpus)
			for i, e := range embs {
				w := want.Embeddings[i]
				if len(e) != len(w) {
					t.Fatalf("dimension %d, attendu %d", len(e), len(w))
				}
				for d := range e {
					if math.Abs(float64(e[d])-w[d]) > tol*math.Max(1, math.Abs(w[d])) {
						t.Errorf("vecteur de %.40q, dimension %d : %v, attendu %v", ref.Corpus[i], d, e[d], w[d])
						break
					}
				}
			}
		})
	}
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func head(x []int) []int {
	if len(x) > 30 {
		return x[:30]
	}
	return x
}

// TestSentencePieceReference : tokenizers de type XLM-R (normalisation
// SentencePiece compilée, Metaspace, Unigram, avec et sans repli sur les
// octets), produits par l'outil officiel à partir d'un modèle SentencePiece
// entraîné pour l'occasion.
func TestSentencePieceReference(t *testing.T) {
	data, err := os.ReadFile("testdata/reference-spm.json")
	if err != nil {
		t.Fatal(err)
	}
	var ref map[string]json.RawMessage
	json.Unmarshal(data, &ref)
	var corpus []string
	json.Unmarshal(ref["corpus"], &corpus)
	for _, name := range []string{"spm", "spm-byte-fallback"} {
		t.Run(name, func(t *testing.T) {
			var want [][]int
			json.Unmarshal(ref[name], &want)
			raw, err := os.ReadFile("testdata/" + name + "/tokenizer.json")
			if err != nil {
				t.Fatal(err)
			}
			tok, err := loadTokenizer(raw)
			if err != nil {
				t.Fatal(err)
			}
			for i, text := range corpus {
				if got := tok.Encode(text); !equalInts(got, want[i]) {
					t.Errorf("tokens de %.40q :\n  obtenu  %v\n  attendu %v", text, head(got), head(want[i]))
				}
			}
		})
	}
}

func BenchmarkEmbedFiche(b *testing.B) {
	m, err := Load("testdata/test-model-vocab-quantized")
	if err != nil {
		b.Fatal(err)
	}
	defer m.Close()
	text := "Comment résilier mon abonnement ? Depuis l'espace client, rubrique Abonnement, ou par courrier " +
		"recommandé avec un préavis d'un mois. La résiliation prend effet à la fin de la période en cours ; " +
		"les numéros peuvent être portés chez un autre opérateur avant la date de fin, en demandant le RIO au 3179. " +
		"Les factures restent disponibles dans l'espace client pendant trois ans après la résiliation."
	b.SetBytes(int64(len(text)))
	for b.Loop() {
		m.Embed([]string{text})
	}
}
