package kb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func ids(hits []Hit) map[string]Hit {
	m := map[string]Hit{}
	for _, h := range hits {
		m[h.ID] = h
	}
	return m
}

// Un fait qui en remplace un autre, indiqué par l'appelant (l'agent qui
// appelle remember) : l'ancien passe dans l'historique.
func TestSupersedeExplicit(t *testing.T) {
	model, _ := filepath.Abs("../embed/testdata/test-model-vocab-quantized")
	t.Setenv("KB_EMBED_MODEL", "local:"+model) // la recherche par le sens doit aussi l'écarter
	t.Setenv("KB_LLM_MODEL", "")
	k, err := Open(askBase(t))
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	ctx := context.Background()

	old, err := k.Remember(ctx, Memory{Text: "Atul habite à Delhi.", Source: "test"})
	if err != nil {
		t.Fatal(err)
	}
	cur, err := k.Remember(ctx, Memory{Text: "Atul habite maintenant à Bangalore.", Source: "test", Replaces: []string{old.ID}})
	if err != nil || len(cur.Replaced) != 1 || cur.Replaced[0] != old.ID {
		t.Fatalf("remplacement : %+v %v", cur, err)
	}
	k.SyncVectors(ctx)

	d, _, _ := k.Store.Get(old.ID)
	if d.SupersededBy != cur.ID || d.Superseded == "" {
		t.Fatalf("ancienne mémoire : %+v", d)
	}
	if d, _, _ := k.Store.Get(cur.ID); len(d.Supersedes) != 1 || d.Created == "" {
		t.Fatalf("nouvelle mémoire : %+v", d)
	}

	hits, _ := k.Search(ctx, "Où habite Atul ?", Filter{}, 10)
	if got := ids(hits); got[old.ID].ID != "" || got[cur.ID].ID == "" {
		t.Fatalf("recherche : %v", hits)
	}
	hits, _ = k.Search(ctx, "Où habite Atul ?", Filter{History: true}, 10)
	if got := ids(hits); got[old.ID].SupersededBy != cur.ID || got[cur.ID].ID == "" {
		t.Fatalf("recherche avec historique : %v", hits)
	}
	list, _ := k.Store.List(Filter{Kind: KindMemory})
	if got := ids(list); got[old.ID].ID != "" {
		t.Fatal("la liste montre la mémoire remplacée")
	}

	// Refus : une fiche, une mémoire déjà remplacée, une mémoire inconnue.
	for _, bad := range []struct {
		id   string
		want error
	}{{"resilier", ErrInvalid}, {old.ID, ErrInvalid}, {"memories/absente", ErrNotFound}, {"../x", ErrInvalid}} {
		if _, err := k.Remember(ctx, Memory{Text: "Autre fait " + bad.id, Replaces: []string{bad.id}}); !errors.Is(err, bad.want) {
			t.Fatalf("remplacer %s : %v", bad.id, err)
		}
	}

	// Redire l'ancien fait en refait une mémoire actuelle, pas un doublon.
	back, err := k.Remember(ctx, Memory{Text: "Atul habite à Delhi.", Source: "test"})
	if err != nil || back.Existed || back.ID == old.ID {
		t.Fatalf("retour à Delhi : %+v %v", back, err)
	}
}

// Sans indication de l'appelant, le modèle de la base détecte le fait
// remplacé ; ask reçoit l'historique et peut répondre « avant ».
func TestSupersedeDetected(t *testing.T) {
	var asked atomic.Value
	var llmCalls atomic.Int32
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		llmCalls.Add(1)
		var req struct {
			Messages []struct{ Content string } `json:"messages"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		sys, user := req.Messages[0].Content, req.Messages[1].Content
		out := `{}`
		switch {
		case strings.HasPrefix(sys, "A new memory"):
			switch {
			case strings.Contains(user, "maintenant à Bangalore") && strings.Contains(user, "à Delhi"):
				out = `{"duplicate_of":0,"replaces":[1]}`
			case strings.Contains(user, "réside à Bangalore") && strings.Contains(user, "maintenant à Bangalore"):
				out = `{"duplicate_of":1,"replaces":[]}`
			default:
				out = `{"duplicate_of":0,"replaces":[]}`
			}
		case strings.HasPrefix(sys, "You answer"):
			asked.Store(user)
			// Cite l'entrée actuelle sur Bangalore et l'ancienne sur Delhi.
			cur, past := 0, 0
			for _, line := range strings.Split(user, "\n") {
				var n int
				if _, err := fmt.Sscanf(line, "[%d]", &n); err != nil {
					continue
				}
				if strings.Contains(line, "ANCIENNE") {
					past = n
				} else if strings.Contains(line, "Bangalore") {
					cur = n
				}
			}
			out = fmt.Sprintf(`{"answer":"Atul habite à Bangalore [%d] ; avant, à Delhi [%d].","used":[%d,%d],"found":true}`, cur, past, cur, past)
		}
		b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": out}}}})
		w.Write(b)
	}))
	defer llm.Close()
	t.Setenv("KB_LLM_BASE_URL", llm.URL)
	t.Setenv("KB_LLM_MODEL", "test")
	t.Setenv("KB_EMBED_MODEL", "")
	k, err := Open(askBase(t))
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	ctx := context.Background()

	old, _ := k.Remember(ctx, Memory{Text: "Atul habite à Delhi.", Source: "test"})
	other, _ := k.Remember(ctx, Memory{Text: "Atul travaille chez Acme.", Source: "test"})
	cur, err := k.Remember(ctx, Memory{Text: "Atul habite maintenant à Bangalore.", Source: "test"})
	if err != nil || len(cur.Replaced) != 1 || cur.Replaced[0] != old.ID {
		t.Fatalf("détection : %+v %v", cur, err)
	}
	if d, _, _ := k.Store.Get(other.ID); d.SupersededBy != "" {
		t.Fatal("une mémoire voisine mais différente a été remplacée")
	}
	dup, err := k.Remember(ctx, Memory{Text: "Atul réside à Bangalore.", Source: "test"})
	if err != nil || !dup.Existed || dup.ID != cur.ID {
		t.Fatalf("même information : %+v %v", dup, err)
	}

	a, err := k.Ask(ctx, "Où habite Atul ?", SourceAPI, Filter{})
	if err != nil || a.Mode != "llm" {
		t.Fatalf("ask : %+v %v", a, err)
	}
	user, _ := asked.Load().(string)
	if !strings.Contains(user, "Bangalore") || !strings.Contains(user, "Delhi") || !strings.Contains(user, "ANCIENNE") {
		t.Fatalf("le modèle n'a pas reçu l'historique :\n%s", user)
	}
	if !strings.Contains(a.Answer, "["+cur.ID+"]") || !strings.Contains(a.Answer, "["+old.ID+"]") {
		t.Fatalf("citations : %s", a.Answer)
	}
}

// Une base créée avant l'historique des mémoires gagne les colonnes au
// premier lancement, et les remplit.
func TestMigrateDocsColumns(t *testing.T) {
	t.Setenv("KB_LLM_MODEL", "")
	t.Setenv("KB_EMBED_MODEL", "")
	root := askBase(t)
	k, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	old, _ := k.Remember(context.Background(), Memory{Text: "Atul habite à Delhi."})
	cur, _ := k.Remember(context.Background(), Memory{Text: "Atul habite à Bangalore.", Replaces: []string{old.ID}})
	for _, c := range []string{"created", "supersedes", "superseded_by", "superseded"} {
		if _, err := k.Store.db.Exec(`ALTER TABLE docs DROP COLUMN ` + c); err != nil {
			t.Fatal(err)
		}
	}
	k.Close()
	if k, err = Open(root); err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	if d, _, _ := k.Store.Get(old.ID); d.SupersededBy != cur.ID {
		t.Fatalf("après migration : %+v", d)
	}
}
