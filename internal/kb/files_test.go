package kb

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func openTestKB(t *testing.T) *KB {
	t.Helper()
	t.Setenv("KB_LLM_MODEL", "")
	t.Setenv("KB_EMBED_MODEL", "")
	root := t.TempDir()
	if err := Init(root); err != nil {
		t.Fatal(err)
	}
	k, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { k.Close() })
	return k
}

func TestFilesAndDocs(t *testing.T) {
	k := openTestKB(t)

	id, err := k.CreateDoc(Doc{Title: "Quels sont les horaires du support ?", Body: "Du lundi au vendredi, 9 h à 19 h.", Tags: []string{"support", " support"}})
	if err != nil || id != "quels-sont-les-horaires-du-support" {
		t.Fatalf("création : %q %v", id, err)
	}
	if hits, _ := k.Store.Search("horaires support", Filter{}, 5); len(hits) == 0 || hits[0].ID != id || hits[0].Kind != KindDoc {
		t.Fatalf("fiche créée introuvable : %+v", hits)
	}
	if _, err := k.CreateDoc(Doc{Title: "Sans texte"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("fiche sans texte acceptée : %v", err)
	}

	raw, err := k.ReadFile(id)
	if err != nil || !strings.Contains(raw, "tags: [support]") || !strings.HasPrefix(raw, "---\n") {
		t.Fatalf("lecture brute : %q %v", raw, err)
	}
	edited := strings.Replace(raw, "19 h", "18 h", 1)
	if err := k.WriteFile(id, edited); err != nil {
		t.Fatal(err)
	}
	if d, _, _ := k.Store.Get(id); !strings.Contains(d.Body, "18 h") {
		t.Fatalf("modification non indexée : %+v", d)
	}
	if err := k.WriteFile("nouveau", "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("écriture d'un fichier inexistant : %v", err)
	}
	if err := k.WriteFile(id, "  "); !errors.Is(err, ErrInvalid) {
		t.Fatalf("fichier vidé accepté : %v", err)
	}
	for _, bad := range []string{"../kb", "../../etc/passwd", ".hidden"} {
		if _, err := k.ReadFile(bad); !errors.Is(err, ErrInvalid) {
			t.Fatalf("chemin accepté à tort : %q %v", bad, err)
		}
	}

	files, err := k.Files()
	if err != nil || len(files) != 2 {
		t.Fatalf("liste : %+v %v", files, err)
	}

	if err := k.DeleteFile(id); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := k.Store.Get(id); ok {
		t.Fatal("fiche supprimée encore indexée")
	}
	if err := k.DeleteFile(id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("double suppression : %v", err)
	}
}

func TestMemories(t *testing.T) {
	k := openTestKB(t)

	res, err := k.Remember(context.Background(), Memory{Text: "Le client Acme préfère être rappelé le matin, avant 11 h.", Tags: []string{"acme"}, Source: "test"})
	id, existed := res.ID, res.Existed
	if err != nil || existed || !strings.HasPrefix(id, "memories/") {
		t.Fatalf("mémoire : %q %v %v", id, existed, err)
	}
	res, err = k.Remember(context.Background(), Memory{Text: "  Le client Acme préfère être rappelé\nle matin, avant 11 h. ", Title: "autre titre", Source: "test"})
	again, existed := res.ID, res.Existed
	if err != nil || !existed || again != id {
		t.Fatalf("doublon non détecté : %q %v %v", again, existed, err)
	}

	d, ok, _ := k.Store.Get(id)
	if !ok || d.Title != "Le client Acme préfère être rappelé le matin,…" || strings.Join(d.Tags, ",") != "acme" {
		t.Fatalf("mémoire indexée : %+v", d)
	}
	raw, _ := k.ReadFile(id)
	if !strings.Contains(raw, "source: test") || !strings.Contains(raw, "created: ") {
		t.Fatalf("en-tête de la mémoire : %q", raw)
	}

	// Les mémoires se cherchent, et se filtrent.
	ctx := context.Background()
	if hits, _ := k.Search(ctx, "rappeler Acme matin", Filter{}, 5); len(hits) == 0 || hits[0].ID != id || hits[0].Kind != KindMemory {
		t.Fatalf("mémoire introuvable : %+v", hits)
	}
	if hits, _ := k.Search(ctx, "rappeler Acme matin", Filter{Kind: KindDoc}, 5); len(hits) != 0 {
		t.Fatalf("filtre fiches ignoré : %+v", hits)
	}
	if hits, _ := k.Store.List(Filter{Kind: KindMemory}); len(hits) != 1 || hits[0].ID != id {
		t.Fatalf("liste des mémoires : %+v", hits)
	}

	if _, err := k.Remember(context.Background(), Memory{Text: "   ", Source: ""}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("mémoire vide acceptée : %v", err)
	}
}

func TestCreateDocInFolder(t *testing.T) {
	k := openTestKB(t)

	id, err := k.CreateDocIn("ringover", Doc{Title: "Stack technique", Body: "Go, SQLite. Voir [[ringover/qui-suis-je]] et [[ringover/qui-suis-je]]."})
	if err != nil || id != "ringover/stack-technique" {
		t.Fatalf("création dans un dossier : %q %v", id, err)
	}
	if id2, err := k.CreateDocIn("/ringover/", Doc{Title: "Stack technique", Body: "Autre texte."}); err != nil || id2 != "ringover/stack-technique-2" {
		t.Fatalf("doublon de nom : %q %v", id2, err)
	}
	for _, bad := range []string{"../x", ".cache", "a/../../b"} {
		if _, err := k.CreateDocIn(bad, Doc{Title: "x", Body: "y"}); !errors.Is(err, ErrInvalid) {
			t.Fatalf("dossier accepté à tort : %q %v", bad, err)
		}
	}

	files, err := k.Files()
	if err != nil {
		t.Fatal(err)
	}
	var got *FileInfo
	for i := range files {
		if files[i].ID == id {
			got = &files[i]
		}
	}
	if got == nil {
		t.Fatalf("fiche absente de la liste : %+v", files)
	}
	if got.Excerpt != "Go, SQLite. Voir ringover/qui-suis-je et ringover/qui-suis-je." {
		t.Fatalf("aperçu : %q", got.Excerpt)
	}
	if len(got.Links) != 1 || got.Links[0] != "ringover/qui-suis-je" {
		t.Fatalf("liens : %+v", got.Links)
	}
}

func TestPreview(t *testing.T) {
	body := "# Titre\n\n- **Un** point\n```\ncode\n" + strings.Repeat("mot ", 80)
	p := preview(body, 40)
	if strings.Contains(p, "#") || strings.Contains(p, "**") || !strings.HasSuffix(p, "…") || len([]rune(p)) > 41 {
		t.Fatalf("aperçu : %q", p)
	}
}
