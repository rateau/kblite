package kb

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"unicode"

	"github.com/rateau/kblite/internal/agent"
)

func TestJudgeReasonUsesNoteLanguage(t *testing.T) {
	var sawLang atomic.Value
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct{ Content string } `json:"messages"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		system, user := req.Messages[0].Content, req.Messages[1].Content
		var out string
		if strings.HasPrefix(system, "You turn raw") {
			out = `{"entries":[{"title":"Comment résilier mon abonnement ?","aliases":["annuler"],"tags":["facturation"],"lang":"fr","body":"Depuis l'espace client, avec un préavis d'un mois."}],"questions":[]}`
		} else {
			var p struct {
				Lang     string `json:"lang"`
				Proposal struct {
					Lang string `json:"lang"`
				} `json:"proposal"`
			}
			json.Unmarshal([]byte(user), &p)
			lang := p.Lang
			if lang == "" {
				lang = p.Proposal.Lang
			}
			sawLang.Store(lang + "\n" + system)
			reason := "Already covered."
			sys := strings.ToLower(system)
			asked := strings.Contains(sys, "language of the proposal") || strings.Contains(sys, "langue de la note") || strings.Contains(sys, "in the language")
			if lang == "fr" && asked {
				reason = "Déjà couvert par la fiche existante."
			}
			out = `{"decision":"new","reason":"` + reason + `"}`
		}
		b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": out}}}})
		w.Write(b)
	}))
	defer llm.Close()
	t.Setenv("KB_LLM_BASE_URL", llm.URL)
	t.Setenv("KB_LLM_MODEL", "test")
	t.Setenv("KB_EMBED_MODEL", "")

	root := t.TempDir()
	if err := Init(root); err != nil {
		t.Fatal(err)
	}
	k, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()

	if _, err := k.Add(context.Background(), "Le client veut résilier son abonnement.", "ticket"); err != nil {
		t.Fatal(err)
	}
	items, err := k.Inbox()
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 {
		t.Fatalf("inbox: %+v", items)
	}
	got, _ := sawLang.Load().(string)
	if !strings.HasPrefix(got, "fr\n") {
		t.Fatalf("judge prompt did not receive note language fr: %q", got)
	}
	if !strings.Contains(items[0].Reason, "Déjà") && !looksFrench(items[0].Reason) {
		t.Fatalf("proposal reason should be in the note language (fr), got %q", items[0].Reason)
	}
}

func TestAddDuplicateQuestionsStayDroppedAcrossLLMWording(t *testing.T) {
	// Tester 6-run: extract wording, judge targets, and coverage replies vary.
	// Exact normalized content must yield 0 questions with no LLM coverage.
	// Near-duplicates must yield 0 questions unless coverage lists unanswered ids;
	// a failed or invalid coverage call also writes none.
	type run struct {
		title, body, question, judge, coverage string
		coverageStatus                         int
	}
	runs := []run{
		{"Comment résilier mon abonnement ?", "Depuis l'espace client, avec un préavis d'un mois.", "Quel est le préavis de résiliation ?", "duplicate", `{"unanswered":[]}`, 200},
		{"Comment  résilier mon abonnement ?", "Depuis l'espace client, avec un préavis d'un mois.", "Quel est le délai de préavis ?", "new", `{"unanswered":["q0"]}`, 200},
		{"COMMENT RÉSILIER MON ABONNEMENT ?", "depuis l'espace client, avec un preavis d'un mois.", "Combien de temps faut-il pour résilier ?", "duplicate", `not-json`, 200},
		{"Comment annuler mon abonnement ?", "On résilie depuis l'espace client, préavis d'un mois.", "Combien de temps de préavis pour résilier ?", "duplicate", `{"unanswered":[]}`, 200},
		{"Comment annuler mon abonnement ?", "On résilie depuis l'espace client, préavis d'un mois.", "Y a-t-il un préavis ?", "duplicate", ``, 500},
		{"Comment annuler mon abonnement ?", "On résilie depuis l'espace client, préavis d'un mois.", "Préavis ?", "duplicate", `{"oops":true}`, 200},
	}
	for i, tc := range runs {
		i, tc := i, tc
		llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Temperature *float64                   `json:"temperature"`
				Messages    []struct{ Content string } `json:"messages"`
			}
			json.NewDecoder(r.Body).Decode(&req)
			system := req.Messages[0].Content
			var out string
			switch {
			case strings.HasPrefix(system, "You turn raw"):
				out = fmt.Sprintf(`{"entries":[{"title":%q,"aliases":[],"tags":["facturation"],"lang":"fr","body":%q}],
				 "questions":[{"question":%q,"context":"Le ticket ne précise pas le préavis."}]}`, tc.title, tc.body, tc.question)
			case strings.Contains(system, "coverage check"):
				if req.Temperature == nil || *req.Temperature != 0 {
					t.Errorf("run %d: coverage call must use temperature 0", i)
				}
				if tc.coverageStatus != 200 {
					http.Error(w, "panne", tc.coverageStatus)
					return
				}
				out = tc.coverage
			default:
				out = fmt.Sprintf(`{"decision":%q,"target":"resilier","reason":"Déjà couvert."}`, tc.judge)
			}
			b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": out}}}})
			w.Write(b)
		}))
		t.Setenv("KB_LLM_BASE_URL", llm.URL)
		t.Setenv("KB_LLM_MODEL", "test")
		t.Setenv("KB_EMBED_MODEL", "")

		root := t.TempDir()
		if err := Init(root); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(root, "docs", "resilier.md"),
			[]byte("---\ntitle: Comment résilier mon abonnement ?\ntags: [facturation]\nlang: fr\n---\nDepuis l'espace client, avec un préavis d'un mois.\n"), 0o644)
		k, err := Open(root)
		if err != nil {
			t.Fatal(err)
		}
		res, err := k.Add(context.Background(), "Je veux résilier, quel préavis ?", "ticket")
		if err != nil {
			k.Close()
			llm.Close()
			t.Fatal(err)
		}
		n := 0
		for _, it := range res.Items {
			if it.Kind == KindQuestion {
				n++
			}
		}
		if n != 0 {
			k.Close()
			llm.Close()
			t.Fatalf("run %d: got %d question(s), want 0; items=%+v dups=%+v", i, n, res.Items, res.Duplicates)
		}
		k.Close()
		llm.Close()
	}
}

func TestAddMergeWritesZeroQuestionsEvenIfCoverageSaysUncovered(t *testing.T) {
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct{ Content string } `json:"messages"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		system := req.Messages[0].Content
		var out string
		switch {
		case strings.HasPrefix(system, "You turn raw"):
			out = `{"entries":[{"title":"Comment annuler mon abonnement ?","aliases":[],"tags":["facturation"],"lang":"fr","body":"Depuis l'espace client, préavis d'un mois, remboursement sous 14 jours."}],
			 "questions":[
			   {"question":"Quel est le préavis de résiliation ?","context":"Le ticket ne précise pas le préavis."},
			   {"question":"Le remboursement est-il automatique ?","context":"Le ticket parle d'un remboursement."}
			 ]}`
		case strings.Contains(system, "coverage check"):
			out = `{"unanswered":["q0","q1"]}`
		default:
			out = `{"decision":"merge","target":"resilier","body":"Depuis l'espace client, préavis d'un mois, remboursement sous 14 jours.","reason":"Ajoute le remboursement."}`
		}
		b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": out}}}})
		w.Write(b)
	}))
	defer llm.Close()
	t.Setenv("KB_LLM_BASE_URL", llm.URL)
	t.Setenv("KB_LLM_MODEL", "test")
	t.Setenv("KB_EMBED_MODEL", "")

	root := t.TempDir()
	if err := Init(root); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(root, "docs", "resilier.md"),
		[]byte("---\ntitle: Comment résilier mon abonnement ?\ntags: [facturation]\nlang: fr\n---\nDepuis l'espace client, avec un préavis d'un mois.\n"), 0o644)
	k, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	res, err := k.Add(context.Background(), "Annuler, préavis et remboursement ?", "ticket")
	if err != nil {
		t.Fatal(err)
	}
	merge := false
	for _, it := range res.Items {
		if it.Kind == KindMerge {
			merge = true
		}
		if it.Kind == KindQuestion {
			t.Fatalf("merge must create zero questions, got %+v", it)
		}
	}
	if !merge {
		t.Fatalf("expected a merge proposal: items=%+v dups=%+v", res.Items, res.Duplicates)
	}
}

func TestAddSameTitleDifferentContentIsUpdate(t *testing.T) {
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct{ Content string } `json:"messages"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		system := req.Messages[0].Content
		var out string
		switch {
		case strings.HasPrefix(system, "You turn raw"):
			out = `{"entries":[{"title":"Comment résilier mon abonnement ?","aliases":[],"tags":["facturation"],"lang":"fr","body":"Depuis l'espace client, avec un préavis d'un mois. Le remboursement suit sous 14 jours."}],
			 "questions":[{"question":"Le remboursement est-il automatique ?","context":"Le nouveau texte mentionne un remboursement."}]}`
		case strings.Contains(system, "coverage check"):
			out = `{"unanswered":["q0"]}`
		default:
			out = `{"decision":"duplicate","target":"resilier","reason":"même titre"}`
		}
		b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": out}}}})
		w.Write(b)
	}))
	defer llm.Close()
	t.Setenv("KB_LLM_BASE_URL", llm.URL)
	t.Setenv("KB_LLM_MODEL", "test")
	t.Setenv("KB_EMBED_MODEL", "")

	root := t.TempDir()
	if err := Init(root); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(root, "docs", "resilier.md"),
		[]byte("---\ntitle: Comment résilier mon abonnement ?\ntags: [facturation]\nlang: fr\n---\nDepuis l'espace client, avec un préavis d'un mois.\n"), 0o644)
	k, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	res, err := k.Add(context.Background(), "La résiliation donne aussi droit à un remboursement sous 14 jours.", "ticket")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Duplicates) != 0 {
		t.Fatalf("same title with new content must be an update, not a duplicate: %+v", res.Duplicates)
	}
	merge := false
	for _, it := range res.Items {
		if it.Kind == KindMerge && it.Target == "resilier" {
			merge = true
		}
		if it.Kind == KindQuestion {
			t.Fatalf("same-title update must create zero questions: %+v", it)
		}
	}
	if !merge {
		t.Fatalf("expected a merge/update proposal: %+v", res.Items)
	}
}

func TestAddKeepsQuestionNotCoveredByDuplicate(t *testing.T) {
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct{ Content string } `json:"messages"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		system := req.Messages[0].Content
		var out string
		if strings.HasPrefix(system, "You turn raw") {
			out = `{"entries":[{"title":"Comment annuler mon abonnement ?","aliases":[],"tags":["facturation"],"lang":"fr","body":"Depuis l'espace client."}],
			 "questions":[{"question":"Quel est le tarif de résiliation ?","context":"Le ticket demande le prix."}]}`
		} else if strings.Contains(system, "coverage check") {
			out = `{"unanswered":["q0"]}`
		} else {
			out = `{"decision":"duplicate","target":"resilier","reason":"Déjà couvert."}`
		}
		b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": out}}}})
		w.Write(b)
	}))
	defer llm.Close()
	t.Setenv("KB_LLM_BASE_URL", llm.URL)
	t.Setenv("KB_LLM_MODEL", "test")
	t.Setenv("KB_EMBED_MODEL", "")

	root := t.TempDir()
	if err := Init(root); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(root, "docs", "resilier.md"),
		[]byte("---\ntitle: Comment résilier mon abonnement ?\ntags: [facturation]\nlang: fr\n---\nDepuis l'espace client, avec un préavis d'un mois.\n"), 0o644)
	k, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	res, err := k.Add(context.Background(), "Je veux résilier, quel tarif ?", "ticket")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Duplicates) != 1 {
		t.Fatalf("duplicates: %+v", res.Duplicates)
	}
	for _, it := range res.Items {
		if it.Kind == KindQuestion {
			t.Fatalf("duplicate must create zero questions: %+v", it)
		}
	}
}

func TestAddDropsQuestionsAlreadyAnsweredByDuplicate(t *testing.T) {
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct{ Content string } `json:"messages"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		system := req.Messages[0].Content
		var out string
		if strings.HasPrefix(system, "You turn raw") {
			out = `{"entries":[{"title":"Comment résilier mon abonnement ?","aliases":[],"tags":["facturation"],"lang":"fr","body":"Depuis l'espace client, avec un préavis d'un mois."}],
			 "questions":[
			   {"question":"Quel est le préavis de résiliation ?","context":"Le ticket ne précise pas le préavis."},
			   {"question":"Quel est le préavis de résiliation ?","context":"Doublon de la même question."}
			 ]}`
		} else {
			out = `{"decision":"duplicate","target":"resilier","reason":"Déjà couvert."}`
		}
		b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": out}}}})
		w.Write(b)
	}))
	defer llm.Close()
	t.Setenv("KB_LLM_BASE_URL", llm.URL)
	t.Setenv("KB_LLM_MODEL", "test")
	t.Setenv("KB_EMBED_MODEL", "")

	root := t.TempDir()
	if err := Init(root); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(root, "docs", "resilier.md"),
		[]byte("---\ntitle: Comment résilier mon abonnement ?\ntags: [facturation]\nlang: fr\n---\nDepuis l'espace client, avec un préavis d'un mois.\n"), 0o644)

	k, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()

	res, err := k.Add(context.Background(), "Je veux résilier, quel préavis ?", "ticket")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Duplicates) != 1 {
		t.Fatalf("duplicates: %+v", res.Duplicates)
	}
	for _, it := range res.Items {
		if it.Kind == KindQuestion {
			t.Fatalf("redundant question kept after duplicate: %+v", it)
		}
	}
	items, _ := k.Inbox()
	for _, it := range items {
		if it.Kind == KindQuestion {
			t.Fatalf("inbox still has redundant question: %+v", it)
		}
	}
}

func TestResyncCountsNoteWrittenAfterOpen(t *testing.T) {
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
	defer k.Close()
	if err := os.WriteFile(filepath.Join(root, "docs", "note-qa.md"),
		[]byte("---\ntitle: Note QA\nlang: fr\n---\nLe préavis est d'un mois.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := k.Resync()
	if err != nil {
		t.Fatal(err)
	}
	if st.Added < 1 {
		t.Fatalf("resync added %d, want the new note counted", st.Added)
	}
	if hits, _ := k.Store.Search("préavis", Filter{}, 5); len(hits) == 0 {
		t.Fatal("note should be indexed")
	}
}

func TestOpenStillIndexesOnStartup(t *testing.T) {
	t.Setenv("KB_LLM_MODEL", "")
	root := t.TempDir()
	Init(root)
	os.WriteFile(filepath.Join(root, "docs", "note-qa.md"),
		[]byte("---\ntitle: Note QA\n---\nTexte indexé à l'ouverture.\n"), 0o644)
	k, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	if hits, _ := k.Store.Search("indexé", Filter{}, 5); len(hits) == 0 {
		t.Fatal("Open should still index docs")
	}
}

func TestAnalyzeGroupingIsDeterministicAndExplained(t *testing.T) {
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

	a1, err := k.Analyze(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	a2, err := k.Analyze(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if a1.Mode != "tags" {
		t.Fatalf("without embeddings, grouping must use tags, got %s", a1.Mode)
	}
	if why := groupingWhy(a1); why == "" {
		t.Fatal("analysis must explain the grouping strategy")
	} else if !strings.Contains(strings.ToLower(why), "tag") {
		t.Fatalf("mode explanation should mention tags: %q", why)
	}
	if topicFingerprint(a1) != topicFingerprint(a2) {
		t.Fatalf("grouping changed between runs:\n%s\n%s", topicFingerprint(a1), topicFingerprint(a2))
	}
}

func TestAnalyzeDoesNotCallEmbedderWhenVectorsExist(t *testing.T) {
	var fail atomic.Bool
	var calls atomic.Int32
	emb := fakeEmbeddings(t, &fail, &calls)
	defer emb.Close()
	t.Setenv("KB_LLM_MODEL", "")
	t.Setenv("KB_EMBED_BASE_URL", emb.URL)
	t.Setenv("KB_EMBED_MODEL", "fake-embed")

	root := t.TempDir()
	Init(root)
	writeDoc(t, root, "exporter", "Exporter mes factures", "facturation", "Menu Facturation, bouton Exporter.")
	writeDoc(t, root, "horaires", "Horaires du support", "support", "Du lundi au vendredi.")
	k, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	ctx := context.Background()
	if _, err := k.SyncVectors(ctx); err != nil {
		t.Fatal(err)
	}
	before := calls.Load()
	if _, err := k.Analyze(ctx); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != before {
		t.Fatalf("analyze called the embedder %d extra time(s) while vectors already existed", calls.Load()-before)
	}
}

func TestAnalyzeBySenseIsDeterministic(t *testing.T) {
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

	k, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	ctx := context.Background()
	if _, err := k.SyncVectors(ctx); err != nil {
		t.Fatal(err)
	}
	a1, err := k.Analyze(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a2, err := k.Analyze(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if a1.Mode != "sens" {
		t.Fatalf("with embeddings covering every fiche, grouping must use meaning, got %s (%s)", a1.Mode, groupingWhy(a1))
	}
	why := strings.ToLower(groupingWhy(a1))
	if why == "" || !strings.Contains(why, "sens") && !strings.Contains(why, "mean") {
		t.Fatalf("sense grouping must be explained: %q", groupingWhy(a1))
	}
	if topicFingerprint(a1) != topicFingerprint(a2) {
		t.Fatalf("sense grouping changed between runs:\n%s\n%s", topicFingerprint(a1), topicFingerprint(a2))
	}
}

func topicFingerprint(a *Analysis) string {
	var b strings.Builder
	b.WriteString(a.Mode)
	var walk func([]*Topic)
	walk = func(ts []*Topic) {
		for _, t := range ts {
			b.WriteByte('|')
			b.WriteString(t.ID)
			b.WriteByte(':')
			b.WriteString(strings.Join(t.Docs, ","))
			walk(t.Children)
		}
	}
	walk(a.Topics)
	return b.String()
}

func looksFrench(s string) bool {
	s = strings.ToLower(s)
	for _, w := range []string{"déjà", "deja", "couvert", "fiche", "préavis", "le ", "la ", "une "} {
		if strings.Contains(s, w) {
			return true
		}
	}
	for _, r := range s {
		if r > unicode.MaxASCII {
			return true
		}
	}
	return false
}

func groupingWhy(a *Analysis) string {
	if a == nil {
		return ""
	}
	b, _ := json.Marshal(a)
	var m map[string]any
	json.Unmarshal(b, &m)
	s, _ := m["mode_why"].(string)
	return s
}

func TestAgentJudgeReceivesLang(t *testing.T) {
	var payload string
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct{ Content string } `json:"messages"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		payload = req.Messages[0].Content + "\n" + req.Messages[1].Content
		b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": `{"decision":"new","reason":"Sujet distinct."}`}}}})
		w.Write(b)
	}))
	defer llm.Close()
	a := &agent.Agent{LLM: agent.NewClient(llm.URL, "", "test")}
	_, err := a.Judge(context.Background(), agent.Entry{Title: "Comment résilier ?", Body: "Depuis l'espace client.", Lang: ""},
		[]agent.Candidate{{ID: "x", Title: "Autre", Body: "Autre sujet."}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(payload, `"lang": "fr"`) && !strings.Contains(payload, `"lang":"fr"`) {
		t.Fatalf("judge payload missing lang: %s", payload)
	}
	if !strings.Contains(strings.ToLower(payload), "language") && !strings.Contains(payload, "lang") {
		t.Fatalf("judge prompt should require the note language: %s", payload)
	}
}
