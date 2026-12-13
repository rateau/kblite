package embed

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPull(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		name, ok := strings.CutPrefix(r.URL.Path, "/minishlab/test/resolve/main/")
		if !ok {
			http.NotFound(w, r)
			return
		}
		http.ServeFile(w, r, filepath.Join("testdata/test-model-vocab-quantized", name))
	}))
	defer srv.Close()
	t.Setenv("HF_ENDPOINT", srv.URL)
	t.Setenv("KB_MODELS_DIR", t.TempDir())

	dir, err := Pull(context.Background(), "minishlab/test", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(dir, "minishlab__test") {
		t.Fatalf("dossier : %s", dir)
	}
	m, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	m.Close()
	before := hits.Load()
	if _, err := Pull(context.Background(), "minishlab/test", nil); err != nil || hits.Load() != before {
		t.Fatalf("second téléchargement : %v, %d requêtes de plus", err, hits.Load()-before)
	}
	for _, bad := range []string{"../etc", "seul", "a/b/c"} {
		if _, err := Pull(context.Background(), bad, nil); err == nil {
			t.Fatalf("nom accepté : %q", bad)
		}
	}
	if _, err := Pull(context.Background(), "minishlab/absent", nil); err == nil {
		t.Fatal("modèle absent accepté")
	}
	entries, _ := os.ReadDir(filepath.Join(os.Getenv("KB_MODELS_DIR"), "minishlab__absent"))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".dl-") {
			t.Fatal("fichier temporaire laissé")
		}
	}
}
