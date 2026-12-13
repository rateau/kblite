package kb

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/rateau/kblite/internal/agent"
)

// fakeEmbeddings imite /embeddings : chaque dimension correspond à un concept,
// si bien que des mots différents de même sens donnent des vecteurs proches.
func fakeEmbeddings(t *testing.T, fail *atomic.Bool, calls *atomic.Int32) *httptest.Server {
	concepts := [][]string{
		{"resilier", "resiliation", "annuler", "arreter", "mettre fin", "stopper"},
		{"facture", "facturation"},
		{"exporter", "telecharger", "export", "recuperer"},
		{"horaires", "heures", "joindre", "joignable", "ouvert"},
		{"support", "assistance", "service client"},
		{"abonnement", "contrat", "forfait"},
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if fail.Load() {
			http.Error(w, "panne", http.StatusInternalServerError)
			return
		}
		var req struct{ Input []string }
		json.NewDecoder(r.Body).Decode(&req)
		var data []map[string]any
		for i, text := range req.Input {
			text = accents.Replace(strings.ToLower(text))
			v := make([]float32, len(concepts)+1)
			for c, words := range concepts {
				for _, w := range words {
					v[c] += float32(strings.Count(text, w))
				}
			}
			v[len(concepts)] = 0.1
			data = append(data, map[string]any{"index": i, "embedding": v})
		}
		json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
}

func TestHybridSearch(t *testing.T) {
	var fail atomic.Bool
	var calls atomic.Int32
	emb := fakeEmbeddings(t, &fail, &calls)
	defer emb.Close()
	t.Setenv("KB_LLM_MODEL", "")
	t.Setenv("KB_EMBED_BASE_URL", emb.URL)
	t.Setenv("KB_EMBED_MODEL", "fake-embed")

	root := t.TempDir()
	Init(root)
	write := func(name, title, body string) {
		os.WriteFile(filepath.Join(root, "docs", name+".md"), []byte("---\ntitle: "+title+"\nlang: fr\n---\n"+body+"\n"), 0o644)
	}
	write("resilier", "Résilier mon abonnement", "Depuis l'espace client, rubrique Abonnement.")
	write("factures", "Exporter mes factures", "Menu Facturation, bouton Exporter.")
	write("horaires", "Quels sont les horaires du support ?", "Du lundi au vendredi, 9h-19h.")

	k, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	ctx := context.Background()

	n, err := k.SyncVectors(ctx)
	if err != nil || n != 4 {
		t.Fatalf("vecteurs : %d %v", n, err)
	}
	if n, _ := k.SyncVectors(ctx); n != 0 {
		t.Fatalf("aucun vecteur ne doit être recalculé, %d l'ont été", n)
	}

	// Aucun mot commun avec la fiche : seule la recherche par le sens la trouve.
	if hits, _ := k.Store.Search("quand joindre l'assistance", Filter{}, 5); len(hits) != 0 {
		t.Fatalf("la recherche par mots-clés ne devrait rien trouver : %+v", hits)
	}
	hits, err := k.Search(ctx, "quand joindre l'assistance", Filter{}, 3)
	if err != nil || len(hits) == 0 || hits[0].ID != "horaires" || hits[0].Match != "semantic" || hits[0].Title == "" {
		t.Fatalf("recherche par le sens : %+v %v", hits, err)
	}

	// Mots-clés et sens d'accord : la fiche est trouvée des deux façons.
	hits, _ = k.Search(ctx, "annuler mon abonnement", Filter{}, 3)
	if hits[0].ID != "resilier" || hits[0].Match != "both" {
		t.Fatalf("recherche hybride : %+v", hits)
	}

	// Les filtres s'appliquent aussi à la recherche par le sens.
	if hits, _ := k.Search(ctx, "quand joindre l'assistance", Filter{Lang: "en"}, 3); len(hits) != 0 {
		t.Fatalf("filtre de langue ignoré : %+v", hits)
	}

	// Les candidats au dédoublonnage profitent du sens.
	cands, _ := k.candidates(ctx, agentEntry("Comment mettre fin à mon contrat ?"))
	if len(cands) == 0 || cands[0].ID != "resilier" {
		t.Fatalf("candidats : %+v", cands)
	}

	// Une fiche modifiée est recalculée, une fiche supprimée disparaît.
	write("factures", "Exporter mes factures", "Menu Facturation, bouton Exporter, format CSV.")
	os.Remove(filepath.Join(root, "docs", "horaires.md"))
	k.Resync()
	if n, _ := k.SyncVectors(ctx); n != 1 {
		t.Fatalf("1 vecteur à recalculer, %d recalculés", n)
	}
	if hits, _ := k.Search(ctx, "quand joindre l'assistance", Filter{}, 5); containsID(hits, "horaires") {
		t.Fatalf("fiche supprimée encore trouvée : %+v", hits)
	}

	// Service d'embeddings en panne : la recherche continue en mots-clés.
	fail.Store(true)
	hits, err = k.Search(ctx, "exporter factures", Filter{}, 3)
	if err != nil || len(hits) == 0 || hits[0].ID != "factures" || hits[0].Match != "keyword" {
		t.Fatalf("repli sur les mots-clés : %+v %v", hits, err)
	}
}

func containsID(hits []Hit, id string) bool {
	for _, h := range hits {
		if h.ID == id {
			return true
		}
	}
	return false
}

func agentEntry(title string) agent.Entry { return agent.Entry{Title: title} }
