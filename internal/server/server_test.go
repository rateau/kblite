package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rateau/kblite/internal/kb"
)

// Une fiche créée par l'API avec "dir" est rangée dans ce dossier, et la
// liste des fichiers donne son aperçu et ses liens.
func TestCreateDocInDir(t *testing.T) {
	t.Setenv("KB_LLM_MODEL", "")
	t.Setenv("KB_EMBED_MODEL", "")
	t.Setenv("KB_TOKEN", "")
	root := t.TempDir()
	if err := kb.Init(root); err != nil {
		t.Fatal(err)
	}
	k, err := kb.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	h := Handler(k, "test")

	call := func(method, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		return rec
	}

	rec := call(http.MethodPost, "/api/docs", `{"title": "Qui suis-je", "body": "Ludo. Voir [[perso/velo]].", "dir": "perso"}`)
	var created struct{ ID string }
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &created) != nil || created.ID != "perso/qui-suis-je" {
		t.Fatalf("création : %d %s", rec.Code, rec.Body)
	}
	if rec := call(http.MethodPost, "/api/docs", `{"title": "x", "body": "y", "dir": "../hors"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("dossier hors de docs/ accepté : %d %s", rec.Code, rec.Body)
	}

	rec = call(http.MethodGet, "/api/files", "")
	var files []kb.FileInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &files); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if f.ID == created.ID {
			if f.Excerpt != "Ludo. Voir perso/velo." || len(f.Links) != 1 || f.Links[0] != "perso/velo" {
				t.Fatalf("fichier : %+v", f)
			}
			return
		}
	}
	t.Fatalf("fiche absente de /api/files : %s", rec.Body)
}
