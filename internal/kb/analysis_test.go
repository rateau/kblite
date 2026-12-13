package kb

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func writeDoc(t *testing.T, root, name, title, tags, body string) {
	t.Helper()
	front := "---\ntitle: " + title + "\nlang: fr\n"
	if tags != "" {
		front += "tags: [" + tags + "]\n"
	}
	if err := os.WriteFile(filepath.Join(root, "docs", name+".md"), []byte(front+"---\n"+body+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func logSearch(k *KB, q, source string) {
	hits, _ := k.Search(context.Background(), q, Filter{}, 5)
	k.LogQuery(q, source, hits)
}

func TestAnalysisBySense(t *testing.T) {
	var fail atomic.Bool
	var calls atomic.Int32
	emb := fakeEmbeddings(t, &fail, &calls)
	defer emb.Close()
	t.Setenv("KB_LLM_MODEL", "")
	t.Setenv("KB_EMBED_BASE_URL", emb.URL)
	t.Setenv("KB_EMBED_MODEL", "fake-embed")

	root := t.TempDir()
	Init(root)
	os.Remove(filepath.Join(root, "docs", "ajouter-une-fiche.md"))
	writeDoc(t, root, "resilier", "Résilier mon abonnement", "facturation", "Depuis l'espace client, rubrique Abonnement.")
	writeDoc(t, root, "annuler", "Annuler le contrat", "facturation", "Le contrat s'arrête à la fin du mois.")
	writeDoc(t, root, "exporter", "Exporter mes factures", "facturation", "Menu Facturation, bouton Exporter.")
	writeDoc(t, root, "telecharger", "Télécharger une facture", "facturation", "Chaque facture se télécharge en PDF.")
	writeDoc(t, root, "horaires", "Horaires du support", "support", "Le support est joignable de 9 h à 19 h.")
	writeDoc(t, root, "joindre", "Joindre l'assistance", "support", "L'assistance répond par chat et par téléphone.")
	os.MkdirAll(filepath.Join(root, "docs", "memories"), 0o755)
	os.WriteFile(filepath.Join(root, "docs", "memories", "note.md"), []byte("---\ntitle: Note\n---\nAnnuler le contrat Acme.\n"), 0o644)

	k, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	ctx := context.Background()
	k.SyncVectors(ctx)

	logSearch(k, "annuler mon contrat", SourceAPI)
	logSearch(k, "annuler mon contrat", SourceAPI) // même recherche dans la minute : comptée une fois
	logSearch(k, "quand joindre l'assistance", SourceMCP)
	logSearch(k, "changer mon mot de passe", SourceAPI)
	logSearch(k, "changer le mot de passe", SourceMCP)
	k.LogQuery("ab", SourceAPI, nil) // trop court : ignoré

	// Question de l'agent restée sans réponse depuis plus d'une semaine.
	os.WriteFile(filepath.Join(k.InboxDir(), "20260101-000000-q.md"),
		[]byte("---\ntitle: Les factures de 2019 sont-elles disponibles ?\nkind: question\ncreated: 2026-01-01T00:00:00Z\n---\nLe ticket ne le dit pas.\n"), 0o644)

	a, err := k.Analyze(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if a.Mode != "sens" || a.Docs != 6 || a.Queries != 4 {
		t.Fatalf("analyse : mode %s, %d fiches, %d recherches", a.Mode, a.Docs, a.Queries)
	}

	// Chaque fiche est dans un et un seul sujet ; les mémoires n'y sont pas.
	seen := map[string]int{}
	demand := a.Unclassified
	for _, top := range a.Topics {
		if top.Name == "" || top.ID == "" {
			t.Fatalf("sujet sans nom : %+v", top)
		}
		demand += top.Demand
		for _, id := range top.Docs {
			seen[id]++
		}
	}
	if len(seen) != 6 || seen["memories/note"] != 0 {
		t.Fatalf("répartition des fiches : %v", seen)
	}
	for id, n := range seen {
		if n != 1 {
			t.Fatalf("%s dans %d sujets", id, n)
		}
	}
	if demand != 4 {
		t.Fatalf("demande totale %d, attendu 4", demand)
	}

	// Les deux recherches sur le mot de passe forment un seul trou.
	var search, question *Gap
	for i := range a.Gaps {
		switch a.Gaps[i].Kind {
		case "search":
			search = &a.Gaps[i]
		case "question":
			question = &a.Gaps[i]
		}
	}
	if search == nil || search.Count != 2 || !strings.Contains(search.Label, "mot de passe") || len(search.Examples) != 1 {
		t.Fatalf("trou de recherche : %+v (tous : %+v)", search, a.Gaps)
	}
	if question == nil || question.Ref != "20260101-000000-q" {
		t.Fatalf("trou de question : %+v", question)
	}

	// L'instantané est rangé, et un trou écarté ne revient pas.
	if err := k.DismissGap(search.Key); err != nil {
		t.Fatal(err)
	}
	saved, _ := k.LoadAnalysis()
	if saved == nil || len(saved.Gaps) != len(a.Gaps)-1 {
		t.Fatalf("instantané après écartement : %+v", saved)
	}
	a2, _ := k.Analyze(ctx)
	for _, g := range a2.Gaps {
		if g.Key == search.Key {
			t.Fatal("trou écarté revenu à l'analyse suivante")
		}
	}
}

func TestAnalysisByTags(t *testing.T) {
	t.Setenv("KB_LLM_MODEL", "")
	t.Setenv("KB_EMBED_MODEL", "")
	root := t.TempDir()
	Init(root)
	writeDoc(t, root, "exporter", "Exporter mes factures", "facturation", "Menu Facturation, bouton Exporter.")
	writeDoc(t, root, "horaires", "Horaires du support", "support", "Du lundi au vendredi.")
	k, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	logSearch(k, "exporter factures", SourceAPI)
	logSearch(k, "zzzz inconnu", SourceAPI)

	a, err := k.Analyze(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]*Topic{}
	for _, top := range a.Topics {
		names[top.Name] = top
	}
	if a.Mode != "tags" || names["Facturation"] == nil || names["Support"] == nil || names["Kb"] == nil {
		t.Fatalf("sujets par tags : %+v", a.Topics)
	}
	if names["Facturation"].Demand != 1 || a.Unclassified != 1 {
		t.Fatalf("demande : facturation %d, non classées %d", names["Facturation"].Demand, a.Unclassified)
	}
	if len(a.Gaps) != 1 || a.Gaps[0].Label != "zzzz inconnu" {
		t.Fatalf("trous : %+v", a.Gaps)
	}
}

func TestQueryLogDisabled(t *testing.T) {
	k := openTestKB(t)
	k.Cfg.Analysis.LogQueries = false
	k.LogQuery("exporter mes factures", SourceAPI, nil)
	if qs, _ := k.Store.recentQueries(timeZero, ""); len(qs) != 0 {
		t.Fatalf("recherche enregistrée malgré le réglage : %+v", qs)
	}
}

var timeZero = time.Unix(0, 0)
