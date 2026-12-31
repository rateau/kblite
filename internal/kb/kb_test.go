package kb

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDocRoundTrip(t *testing.T) {
	src := "---\ntitle: Comment résilier : mode d'emploi ?\naliases: [annuler, \"mettre fin\"]\ntags: [facturation]\nlang: fr\nowner: support\n---\n\nCorps **gras**.\n"
	d := ParseDoc("a/b", []byte(src))
	if d.Title != "Comment résilier : mode d'emploi ?" || len(d.Aliases) != 2 || d.Aliases[1] != "mettre fin" || d.Lang != "fr" {
		t.Fatalf("parse : %+v", d)
	}
	if d.extra("owner") != "support" {
		t.Fatalf("clé inconnue perdue : %+v", d.Extra)
	}
	again := ParseDoc("a/b", d.Markdown())
	if again.Title != d.Title || again.Body != d.Body || strings.Join(again.Aliases, "|") != "annuler|mettre fin" || again.extra("owner") != "support" {
		t.Fatalf("aller-retour : %+v", again)
	}
	if got := ParseDoc("x", []byte("# Titre\n\ntexte")).Title; got != "Titre" {
		t.Fatalf("titre depuis # : %q", got)
	}
}

func TestSlugAndCheckID(t *testing.T) {
	if s := Slugify("Comment résilier l'offre Æther ?"); s != "comment-resilier-l-offre-aether" {
		t.Fatalf("slug : %q", s)
	}
	for _, bad := range []string{"../x", "/etc/passwd", "a/../../b", ".git/config", ""} {
		if checkID(bad) == nil {
			t.Fatalf("id accepté à tort : %q", bad)
		}
	}
	if checkID("facturation/resilier") != nil {
		t.Fatal("id valide refusé")
	}
}

// fakeLLM imite une API compatible OpenAI : extraction de fiches, puis
// jugement des doublons d'après le titre proposé.
func fakeLLM(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct{ Content string } `json:"messages"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		system, user := req.Messages[0].Content, req.Messages[1].Content
		var out string
		if strings.HasPrefix(system, "You turn raw") {
			out = `{"entries":[
			  {"title":"Comment résilier mon abonnement ?","aliases":["annuler le contrat"],"tags":["facturation"],"lang":"fr","body":"Depuis l'espace client, ou par courrier avec un préavis d'un mois."},
			  {"title":"Comment exporter mes factures ?","aliases":["télécharger les factures"],"tags":["facturation"],"lang":"fr","body":"Menu Facturation, bouton Exporter."},
			  {"title":"Résilier un abonnement","aliases":[],"tags":[],"lang":"fr","body":"Depuis l'espace client."}
			],"questions":[{"question":"Quel est le délai de remboursement ?","context":"Le ticket mentionne un remboursement sans délai."}]}`
		} else if strings.Contains(system, "coverage check") {
			out = `{"unanswered":["q0"]}`
		} else {
			var p struct {
				Proposal struct{ Title string } `json:"proposal"`
			}
			json.Unmarshal([]byte(user), &p)
			switch p.Proposal.Title {
			case "Comment résilier mon abonnement ?":
				out = `{"decision":"merge","target":"resilier-mon-abonnement","body":"Depuis l'espace client, ou par courrier avec un préavis d'un mois.","reason":"Ajoute le préavis."}`
			case "Résilier un abonnement":
				out = `{"decision":"duplicate","target":"resilier-mon-abonnement","reason":"Déjà couvert."}`
			default:
				out = `{"decision":"new","reason":"Autre sujet."}`
			}
		}
		b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": out}}}})
		w.Write(b)
	}))
}

func TestAgentFlow(t *testing.T) {
	llm := fakeLLM(t)
	defer llm.Close()
	t.Setenv("KB_LLM_BASE_URL", llm.URL)
	t.Setenv("KB_LLM_MODEL", "test")

	root := t.TempDir()
	if err := Init(root); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(root, "docs", "resilier-mon-abonnement.md"),
		[]byte("---\ntitle: Résilier mon abonnement\ntags: [facturation]\nlang: fr\n---\nDepuis l'espace client.\n"), 0o644)

	k, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()

	// Recherche insensible aux accents.
	hits, err := k.Store.Search("resilier abonnement", Filter{}, 5)
	if err != nil || len(hits) == 0 || hits[0].ID != "resilier-mon-abonnement" {
		t.Fatalf("recherche : %+v %v", hits, err)
	}

	res, err := k.Add(context.Background(), "ticket brut", "ticket 42")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 2 || len(res.Duplicates) != 1 {
		t.Fatalf("add : %d propositions, %d doublons", len(res.Items), len(res.Duplicates))
	}

	kinds := map[string]Item{}
	items, _ := k.Inbox()
	for _, it := range items {
		kinds[it.Kind] = it
	}
	merge, ok := kinds[KindMerge]
	if !ok || merge.Target != "resilier-mon-abonnement" || merge.Current == nil {
		t.Fatalf("fusion attendue : %+v", items)
	}

	if _, err := k.Approve(merge.ID, Edits{}); err != nil {
		t.Fatal(err)
	}
	d, _, _ := k.Store.Get("resilier-mon-abonnement")
	if !strings.Contains(d.Body, "préavis") || strings.Join(d.Aliases, "|") != "annuler le contrat" {
		t.Fatalf("fusion non appliquée : %+v", d)
	}

	qit, err := k.writeItem(Item{Kind: KindQuestion, Source: "ticket 42", Doc: Doc{Title: "Quel est le délai de remboursement ?", Body: "Le ticket mentionne un remboursement sans délai."}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k.Approve(qit.ID, Edits{}); err == nil {
		t.Fatal("une question sans réponse ne doit pas être publiée")
	}
	qid, err := k.Approve(qit.ID, Edits{Answer: "Sous 14 jours."})
	if err != nil {
		t.Fatal(err)
	}
	if q, _, _ := k.Store.Get(qid); q.Body != "Sous 14 jours." {
		t.Fatalf("réponse non publiée : %+v", q)
	}

	nid, err := k.Approve(kinds[KindNew].ID, Edits{
		Title: "Comment exporter mes factures en CSV ?", Body: "Menu Facturation, puis Exporter en CSV.",
		Tags: []string{"facturation", "export", "export "}, Aliases: []string{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if d, _, _ := k.Store.Get(nid); d.Title != "Comment exporter mes factures en CSV ?" || strings.Join(d.Tags, "|") != "facturation|export" || len(d.Aliases) != 0 {
		t.Fatalf("corrections non appliquées : %+v", d)
	}
	if f, _ := k.Store.Facets(); strings.Join(f.Tags, "|") != "export|facturation|kb" || strings.Join(f.Langs, "|") != "fr" {
		t.Fatalf("facettes : %+v", f)
	}
	if hits, _ := k.Store.Search("exporter factures csv", Filter{}, 1); len(hits) != 1 || hits[0].ID != nid {
		t.Fatalf("nouvelle fiche introuvable : %+v", hits)
	}
	if left, _ := k.Inbox(); len(left) != 0 {
		t.Fatalf("inbox non vidée : %+v", left)
	}
}

func TestNoAgent(t *testing.T) {
	t.Setenv("KB_LLM_MODEL", "")
	root := t.TempDir()
	Init(root)
	k, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	if id, err := ParseBaseID(k.Cfg.ID); err != nil || id != k.Cfg.ID {
		t.Fatalf("kb init doit attribuer un identifiant de base : %q %v", k.Cfg.ID, err)
	}
	if _, err := k.Add(context.Background(), "x", ""); err != ErrNoAgent {
		t.Fatalf("attendu ErrNoAgent, obtenu %v", err)
	}
	if hits, _ := k.Store.Search("ajouter une fiche", Filter{}, 1); len(hits) != 1 {
		t.Fatal("la fiche d'accueil doit être indexée")
	}
}

func TestFTSQuery(t *testing.T) {
	got := ftsQuery(`comment créer un doc IP 4G "x" OR NEAR(a*)`)
	want := `"comment" OR "créer" OR "doc" OR "IP" OR "4G" OR "OR" OR "NEAR"`
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestBaseID(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 2000; i++ {
		id := NewBaseID()
		if len(id) != 14 || id[4] != '-' || id[9] != '-' {
			t.Fatalf("format : %q", id)
		}
		if canon, err := ParseBaseID(id); err != nil || canon != id {
			t.Fatalf("aller-retour : %q → %q %v", id, canon, err)
		}
		if seen[id] {
			t.Fatalf("doublon : %q", id)
		}
		seen[id] = true
	}
	for in, want := range map[string]string{
		"K7M2 9QDX H4FN":  "k7m2-9qdx-h4fn",
		"k7m29qdxh4fn":    "k7m2-9qdx-h4fn",
		"k7mz-9qdx-h4fn":  "k7mz-9qdx-h4fn",
		"oo1i-lab2-cd34":  "0011-1ab2-cd34",
		" k7m2-9qdx-h4fn": "k7m2-9qdx-h4fn",
	} {
		if got, err := ParseBaseID(in); err != nil || got != want {
			t.Fatalf("%q → %q %v, attendu %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "k7m2-9qdx", "k7m2-9qdx-h4fnx", "k7m2-9qdx-h4fu", "k7m2.9qdx.h4fn", "k7m2-9qdx-h4fé"} {
		if _, err := ParseBaseID(bad); err == nil {
			t.Fatalf("accepté à tort : %q", bad)
		}
	}
}
