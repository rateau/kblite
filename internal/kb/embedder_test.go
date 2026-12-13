package kb

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Recherche par le sens avec le modèle local de test (Model2Vec, Unigram,
// 64 dimensions), sans aucun service externe.
func TestLocalEmbedder(t *testing.T) {
	model, _ := filepath.Abs("../embed/testdata/test-model-vocab-quantized")
	t.Setenv("KB_EMBED_MODEL", "local:"+model)
	t.Setenv("KB_LLM_MODEL", "")
	root := askBase(t)
	k, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	if k.Embedder == nil || k.Embedder.Model != "local:test-model-vocab-quantized" {
		t.Fatalf("embedder : %+v", k.Embedder)
	}
	n, err := k.SyncVectors(context.Background())
	if err != nil || n != 3 { // deux fiches et la fiche d'accueil
		t.Fatalf("vecteurs : %d %v", n, err)
	}
	hits, err := k.Search(context.Background(), "exporter les factures", Filter{}, 5)
	if err != nil || len(hits) == 0 || hits[0].ID != "factures" {
		t.Fatalf("recherche : %+v %v", hits, err)
	}
	found := false
	for _, h := range hits {
		found = found || h.Match == "both" || h.Match == "semantic"
	}
	if !found {
		t.Fatal("aucun résultat trouvé par le sens")
	}
}

// Un modèle local absent ne bloque pas la base : la recherche continue par
// mots-clés, et le message dit comment le télécharger.
func TestLocalEmbedderMissing(t *testing.T) {
	t.Setenv("KB_MODELS_DIR", t.TempDir())
	t.Setenv("KB_EMBED_MODEL", "local")
	k, err := Open(askBase(t))
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	if k.Embedder != nil {
		t.Fatal("modèle absent mais embedder actif")
	}
	if _, err := newEmbedder(k.Root, k.Cfg.Embed); err == nil || !strings.Contains(err.Error(), "kb model pull") {
		t.Fatalf("message : %v", err)
	}
	if _, err := os.Stat(filepath.Join(k.Root, "kb.db")); err != nil {
		t.Fatal(err)
	}
}
