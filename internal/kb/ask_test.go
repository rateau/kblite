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
)

// answerLLM imite le modèle qui rédige : il cite l'entrée 1 (et une entrée
// inexistante, qui doit disparaître), ou dit ne pas savoir si la question
// parle de fusée.
var calls atomic.Int32 // appels au faux modèle

func answerLLM(t *testing.T, down *atomic.Bool, seen *atomic.Value) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if down.Load() {
			http.Error(w, "panne", http.StatusBadGateway)
			return
		}
		var req struct {
			Messages []struct{ Content string } `json:"messages"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		user := req.Messages[1].Content
		seen.Store(user)
		out := `{"answer":"Depuis l'espace client, avec un préavis d'un mois [1][9].","used":[1,9,1],"found":true}`
		if strings.Contains(user, "fusée") {
			out = `{"answer":"La base ne contient pas cette information.","used":[2],"found":false}`
		}
		b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": out}}}})
		w.Write(b)
	}))
}

func askBase(t *testing.T) string {
	root := t.TempDir()
	if err := Init(root); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(root, "docs", "resilier.md"),
		[]byte("---\ntitle: Comment résilier mon abonnement ?\ntags: [facturation]\n---\nDepuis l'espace client, avec un préavis d'un mois.\n"), 0o644)
	os.WriteFile(filepath.Join(root, "docs", "factures.md"),
		[]byte("---\ntitle: Comment exporter mes factures ?\ntags: [facturation]\n---\nMenu Facturation, bouton Exporter.\n"), 0o644)
	return root
}

func TestAsk(t *testing.T) {
	var down atomic.Bool
	var seen atomic.Value
	llm := answerLLM(t, &down, &seen)
	defer llm.Close()
	t.Setenv("KB_LLM_BASE_URL", llm.URL)
	t.Setenv("KB_LLM_MODEL", "test")
	k, err := Open(askBase(t))
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	ctx := context.Background()

	a, err := k.Ask(ctx, "Comment résilier mon abonnement ?", SourceAPI, Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if a.Mode != "llm" || !a.Found || len(a.Sources) != 1 || a.Sources[0].ID != "resilier" {
		t.Fatalf("réponse : %+v", a)
	}
	if !strings.Contains(a.Answer, "[resilier]") || strings.Contains(a.Answer, "[9]") || strings.Contains(a.Answer, "[1]") {
		t.Fatalf("citations : %q", a.Answer)
	}
	if !strings.Contains(seen.Load().(string), "préavis d'un mois") {
		t.Fatal("le texte des fiches n'est pas donné au modèle")
	}

	// Le modèle lit les fiches et dit que la réponse n'y est pas : pas de
	// source, et la question compte comme une recherche sans réponse.
	a, err = k.Ask(ctx, "Comment résilier mon abonnement de fusée ?", SourceAPI, Filter{})
	if err != nil || a.Found || len(a.Sources) != 0 || a.Mode != "llm" {
		t.Fatalf("sans réponse : %+v %v", a, err)
	}
	var hits int
	k.Store.db.QueryRow(`SELECT hits FROM queries WHERE q LIKE '%fusée%'`).Scan(&hits)
	if hits != 0 {
		t.Fatalf("question sans réponse journalisée avec %d résultat(s)", hits)
	}

	// Rien de pertinent (un mot sur trois en commun) : réponse « pas dans la
	// base » sans appeler le modèle.
	before := calls.Load()
	a, err = k.Ask(ctx, "Comment résilier le contrat de ma fusée ?", SourceAPI, Filter{})
	if err != nil || a.Found || a.Mode != "abstain" || len(a.Sources) != 0 || calls.Load() != before {
		t.Fatalf("abstention : %+v %v, %d appel(s) au modèle", a, err, calls.Load()-before)
	}
	if a, _ := k.Ask(ctx, "recette du gâteau au chocolat", SourceAPI, Filter{}); a.Mode != "abstain" || calls.Load() != before {
		t.Fatalf("hors sujet : %+v", a)
	}

	// Modèle en panne : repli sur la meilleure fiche, avec un avertissement.
	down.Store(true)
	a, err = k.Ask(ctx, "exporter mes factures", SourceAPI, Filter{})
	if err != nil || a.Mode != "best_match" || a.Warning == "" || a.Sources[0].ID != "factures" || !strings.Contains(a.Answer, "bouton Exporter") {
		t.Fatalf("repli : %+v %v", a, err)
	}

	if _, err := k.Ask(ctx, "  ", SourceAPI, Filter{}); err == nil {
		t.Fatal("question vide acceptée")
	}
}

func TestAskWithoutLLM(t *testing.T) {
	t.Setenv("KB_LLM_MODEL", "")
	k, err := Open(askBase(t))
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	a, err := k.Ask(context.Background(), "exporter factures", SourceAPI, Filter{})
	if err != nil || a.Mode != "best_match" || !a.Found || a.Sources[0].ID != "factures" {
		t.Fatalf("sans modèle : %+v %v", a, err)
	}
	a, err = k.Ask(context.Background(), "xylophone quantique", SourceAPI, Filter{})
	if err != nil || a.Found || len(a.Sources) != 0 {
		t.Fatalf("rien trouvé : %+v %v", a, err)
	}
}
