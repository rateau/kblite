package kb

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/rateau/kblite/internal/agent"
	"github.com/rateau/kblite/internal/config"
	"github.com/rateau/kblite/internal/vault"
)

// KB est le cœur : CLI, API REST et MCP n'en sont que des façades.
//
// Arborescence d'une base :
//
//	kb.json         configuration
//	docs/           fiches publiées (source de vérité, à versionner dans Git)
//	docs/memories/  mémoires : notes courtes, écrites sans validation
//	inbox/          propositions en attente de validation
//	kb.db           index de recherche, reconstructible
//	kb.keys         trousseau, si la base est chiffrée
//
// Dans une base chiffrée, tout ce qui contient des données est chiffré : les
// fichiers de docs/ et inbox/ (vault.Box), et l'index (pages chiffrées). Les
// noms des nouveaux fichiers sont aléatoires, pour ne rien laisser deviner.
type KB struct {
	Root     string
	Cfg      config.Config
	Store    *Store
	Box      *vault.Box     // chiffre et déchiffre les fichiers ; en clair si la base ne l'est pas
	Keyring  *vault.Keyring // nil si la base n'est pas chiffrée
	Agent    *agent.Agent   // nil si aucun modèle n'est configuré
	Embedder *Embedder      // nil sans modèle d'embeddings : recherche par mots-clés seule

	mu    sync.Mutex // écritures de fichiers
	vecMu sync.Mutex // calcul des vecteurs
	anaMu sync.Mutex // analyse des sujets et des trous
	bg    sync.WaitGroup

	docVecMu    sync.Mutex
	docVecGen   int
	docVecModel string
	docVecs     map[string][]float32
}

// Erreurs que les façades traduisent en codes HTTP.
var (
	ErrNotFound = errors.New("introuvable")
	ErrInvalid  = errors.New("requête invalide")
)

var ErrNoAgent = errors.New("agent non configuré : renseigne llm.model (et llm.api_key) dans kb.json, " +
	"ou écris directement un fichier .md dans docs/")

func (k *KB) DocsDir() string  { return filepath.Join(k.Root, "docs") }
func (k *KB) InboxDir() string { return filepath.Join(k.Root, "inbox") }

const welcomeDoc = `---
title: Comment ajouter une fiche à la base ?
aliases: [écrire une fiche, créer un document, format des fiches]
tags: [kb]
lang: fr
---

Deux façons :

1. Écrire un fichier Markdown dans ` + "`docs/`" + ` avec un en-tête title, aliases, tags, lang et product, puis lancer ` + "`kb resync`" + `.
2. Donner du texte brut (ticket, note, page) à ` + "`kb add`" + ` : l'agent en tire des fiches, vérifie les doublons et dépose ses propositions dans ` + "`inbox/`" + `, à valider avec ` + "`kb inbox`" + `.
`

// Init crée une base vide, en clair, dans root.
func Init(root string) error { return initBase(root, nil, "") }

// InitEncrypted crée une base vide chiffrée, dont la clé de données est
// enveloppée pour r.
func InitEncrypted(root string, r vault.Recipient, label string) error {
	return initBase(root, &r, label)
}

func initBase(root string, r *vault.Recipient, label string) error {
	if _, err := os.Stat(filepath.Join(root, config.FileName)); err == nil {
		return fmt.Errorf("une base existe déjà dans %s", root)
	}
	box := vault.Plain()
	if r != nil {
		if err := os.MkdirAll(root, 0o755); err != nil {
			return err
		}
		kr, b, err := vault.NewKeyring(*r, label)
		if err != nil {
			return err
		}
		if err := kr.Save(filepath.Join(root, vault.KeyringFile)); err != nil {
			return err
		}
		box = b
	}
	for _, d := range []string{"docs", "inbox"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			return err
		}
	}
	cfg := config.Default()
	cfg.ID = NewBaseID()
	if err := config.Write(root, cfg); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("kb.db*\n"), 0o644); err != nil {
		return err
	}
	name := "ajouter-une-fiche"
	if box.Encrypted() {
		name = opaqueName()
	}
	return box.WriteFile(filepath.Join(root, "docs", name+".md"), []byte(welcomeDoc), 0o644)
}

// Unlock lit le trousseau d'une base et l'ouvre avec les identités
// disponibles. Une base sans trousseau est en clair : kr est nil.
func Unlock(root string) (box *vault.Box, kr *vault.Keyring, err error) {
	kr, err = vault.LoadKeyring(filepath.Join(root, vault.KeyringFile))
	if errors.Is(err, os.ErrNotExist) {
		return vault.Plain(), nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	ids, err := vault.Identities()
	if err != nil {
		return nil, nil, err
	}
	box, err = kr.Unlock(ids)
	return box, kr, err
}

// opaqueName tire un nom de fichier aléatoire (60 bits), pour une base chiffrée.
func opaqueName() string { return strings.ReplaceAll(NewBaseID(), "-", "") }

// newName choisit le nom d'un nouveau fichier : lisible dans une base en
// clair, aléatoire dans une base chiffrée.
func (k *KB) newName(title string) string {
	if k.Box.Encrypted() {
		return opaqueName()
	}
	return Slugify(title)
}

// Open ouvre la base et met l'index à jour.
func Open(root string) (*KB, error) { return openKB(root, true) }

// OpenWithoutResync ouvre la base sans réindexer docs/. `kb resync` s'en
// sert pour afficher le décompte réel du premier passage.
func OpenWithoutResync(root string) (*KB, error) { return openKB(root, false) }

func openKB(root string, resync bool) (*KB, error) {
	cfg, err := config.Load(root)
	if err != nil {
		return nil, err
	}
	if cfg.LegacyPublicLLMCleared() {
		fmt.Fprintf(os.Stderr, "kb.json : ancien base_url public hérité de kb init effacé ; renseignez llm.base_url, ou allow_public_llm=true / KB_ALLOW_PUBLIC_LLM=1 pour un endpoint public\n")
	}
	if err := cfg.CheckLLM(); err != nil {
		log.Printf("modèle de langage désactivé : %v ; search et resync restent en mots-clés", err)
	}
	if err := cfg.CheckEmbed(); err != nil {
		log.Printf("recherche par le sens désactivée : %v ; mots-clés seuls", err)
	}
	if _, err := os.Stat(filepath.Join(root, "docs")); err != nil {
		return nil, fmt.Errorf("pas de base dans %s : lance d'abord `kb init`", root)
	}
	if err := os.MkdirAll(filepath.Join(root, "inbox"), 0o755); err != nil {
		return nil, err
	}
	box, kr, err := Unlock(root)
	if err != nil {
		return nil, err
	}
	dbPath := filepath.Join(root, "kb.db")
	if kr != nil && plainDatabase(dbPath) {
		return nil, errors.New("index en clair dans une base chiffrée : une migration a été interrompue, " +
			"relancez `kb encrypt` pour la terminer")
	}
	store, err := openIndex(dbPath, box, kr)
	if err != nil {
		return nil, err
	}
	k := &KB{Root: root, Cfg: cfg, Store: store, Box: box, Keyring: kr}
	if cfg.LLM.Model != "" && cfg.CheckLLM() == nil {
		k.Agent = &agent.Agent{LLM: agent.NewClient(cfg.LLM.BaseURL, cfg.LLM.APIKey, cfg.LLM.Model)}
	}
	if cfg.Embed.Model != "" && cfg.CheckEmbed() == nil {
		e, err := newEmbedder(root, cfg.Embed)
		if err != nil {
			log.Printf("recherche par le sens désactivée : %v", err)
		} else {
			k.Embedder = e
		}
	}
	if resync {
		if _, err := k.Resync(); err != nil {
			store.Close()
			return nil, err
		}
	}
	return k, nil
}

// Close attend la fin des calculs lancés en arrière-plan, puis ferme l'index.
func (k *KB) Close() error {
	k.bg.Wait()
	return k.Store.Close()
}

func (k *KB) Resync() (SyncStats, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.Store.Resync(k.DocsDir(), k.Box)
}

// openIndex ouvre l'index avec la clé que désigne le trousseau ; si une
// rotation a été interrompue au mauvais moment, il essaie les autres clés
// déverrouillées.
func openIndex(path string, box *vault.Box, kr *vault.Keyring) (*Store, error) {
	if kr == nil {
		return OpenStore(path, nil)
	}
	ids := []string{kr.DBKey}
	for _, id := range box.KeyIDs() {
		if id != kr.DBKey {
			ids = append(ids, id)
		}
	}
	var first error
	for _, id := range ids {
		key, err := box.DatabaseKey(id)
		if err != nil {
			continue
		}
		s, err := OpenStore(path, key)
		if err == nil {
			return s, nil
		}
		if first == nil {
			first = err
		}
	}
	return nil, fmt.Errorf("index chiffré illisible (%w) ; s'il est endommagé, "+
		"supprimez kb.db* : il se reconstruit depuis les fichiers", first)
}

// plainDatabase dit si un fichier est une base SQLite en clair.
func plainDatabase(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, 16)
	n, _ := f.Read(head)
	return string(head[:n]) == "SQLite format 3\x00"
}

type Duplicate struct {
	Title  string `json:"title"`
	Target string `json:"target"`
	Reason string `json:"reason"`
}

type AddResult struct {
	Items      []Item      `json:"items"`
	Duplicates []Duplicate `json:"duplicates"`
}

// Add confie du texte brut à l'agent : il en extrait des fiches, écarte les
// doublons, prépare les fusions et pose ses questions. Rien n'est publié :
// tout atterrit dans inbox/.
func (k *KB) Add(ctx context.Context, raw, source string) (AddResult, error) {
	res := AddResult{Items: []Item{}, Duplicates: []Duplicate{}}
	if k.Agent == nil {
		if err := k.Cfg.CheckLLM(); err != nil {
			return res, err
		}
		return res, ErrNoAgent
	}
	if strings.TrimSpace(raw) == "" {
		return res, fmt.Errorf("%w : texte vide", ErrInvalid)
	}
	k.syncVectorsQuiet(ctx) // pour que la détection de doublons voie toutes les fiches
	x, err := k.Agent.Extract(ctx, raw)
	if err != nil {
		return res, err
	}
	// Chaque question tirée du texte compte comme une demande pour la carte des sujets.
	for _, e := range x.Entries {
		hits, _ := k.Store.Search(e.Title, Filter{Kind: KindDoc}, 1)
		k.LogQuery(e.Title, SourceTicket, hits)
	}
	for _, e := range x.Entries {
		it, dup, err := k.Propose(ctx, e, source)
		if err != nil {
			return res, err
		}
		if dup != nil {
			res.Duplicates = append(res.Duplicates, *dup)
		} else {
			res.Items = append(res.Items, it)
		}
	}
	for _, q := range dedupeQuestions(x.Questions) {
		if k.questionCoveredByDuplicates(q, res.Duplicates) {
			continue
		}
		k.mu.Lock()
		it, err := k.writeItem(Item{
			Kind: KindQuestion, Source: source,
			Doc: Doc{Title: q.Question, Body: q.Context},
		})
		k.mu.Unlock()
		if err != nil {
			return res, err
		}
		res.Items = append(res.Items, it)
	}
	return res, nil
}

// dedupeQuestions drops empty or repeated questions from one extraction.
func dedupeQuestions(qs []agent.Question) []agent.Question {
	seen := map[string]bool{}
	var out []agent.Question
	for _, q := range qs {
		key := strings.ToLower(strings.Join(strings.Fields(q.Question), " "))
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, q)
	}
	return out
}

// questionCoveredByDuplicates skips a question whose answer is already in a
// fiche that made the extracted entry a duplicate. The extractor only sees
// the raw note, so it may ask for a fact the knowledge base already holds.
func (k *KB) questionCoveredByDuplicates(q agent.Question, dups []Duplicate) bool {
	if len(dups) == 0 {
		return false
	}
	needles := significantWords(q.Question)
	if len(needles) == 0 {
		// A duplicate already answers a question with no content words
		// ("Préavis ?" still has one; empty leftovers are covered).
		return true
	}
	for _, d := range dups {
		doc, ok, err := k.Store.Get(d.Target)
		if err != nil || !ok {
			continue
		}
		hayWords := significantWords(doc.Title + " " + doc.Body + " " + strings.Join(doc.Aliases, " "))
		hay := foldText(doc.Title + " " + doc.Body + " " + strings.Join(doc.Aliases, " "))
		hits := 0
		for _, w := range needles {
			if wordCovered(w, hay, hayWords) {
				hits++
			}
		}
		if hits > 0 && hits*2 >= len(needles) {
			return true
		}
	}
	return false
}

func foldText(s string) string {
	return accents.Replace(strings.ToLower(s))
}

func wordCovered(needle, hay string, hayWords []string) bool {
	if strings.Contains(hay, needle) {
		return true
	}
	for _, w := range hayWords {
		if stemMatch(needle, w) {
			return true
		}
	}
	return false
}

func stemMatch(a, b string) bool {
	if a == b {
		return true
	}
	ra, rb := []rune(a), []rune(b)
	n := len(ra)
	if len(rb) < n {
		n = len(rb)
	}
	if n < 5 {
		return false
	}
	return string(ra[:n]) == string(rb[:n]) || strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}

func significantWords(s string) []string {
	stop := map[string]bool{
		"quel": true, "quelle": true, "quels": true, "quelles": true, "est": true, "le": true, "la": true,
		"les": true, "un": true, "une": true, "des": true, "de": true, "du": true, "the": true, "a": true,
		"an": true, "of": true, "is": true, "what": true, "how": true, "pour": true, "dans": true,
		"combien": true, "temps": true, "faut": true, "delai": true, "duree": true, "avec": true,
		"comment": true, "when": true, "does": true, "have": true,
		"this": true, "that": true, "from": true, "your": true, "mon": true, "ma": true, "mes": true,
	}
	var out []string
	seen := map[string]bool{}
	for _, w := range strings.FieldsFunc(foldText(s), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	}) {
		if len([]rune(w)) < 4 || stop[w] || seen[w] {
			continue
		}
		seen[w] = true
		out = append(out, w)
	}
	return out
}

func matchingCandidate(e agent.Entry, candidates []agent.Candidate) string {
	want := foldText(e.Title)
	if want == "" {
		return ""
	}
	for _, c := range candidates {
		if foldText(c.Title) == want {
			return c.ID
		}
	}
	return ""
}

// Propose dépose une fiche dans inbox/. Si l'agent est disponible, il la
// compare d'abord aux fiches proches : doublon (rien n'est écrit), fusion,
// ou nouvelle fiche. Sans agent, la fiche est proposée telle quelle.
func (k *KB) Propose(ctx context.Context, e agent.Entry, source string) (Item, *Duplicate, error) {
	if strings.TrimSpace(e.Title) == "" || strings.TrimSpace(e.Body) == "" {
		return Item{}, nil, fmt.Errorf("%w : une fiche a besoin d'un titre et d'un corps", ErrInvalid)
	}
	doc := Doc{Title: e.Title, Aliases: e.Aliases, Tags: e.Tags, Lang: e.Lang, Product: e.Product, Body: e.Body}
	it := Item{Kind: KindNew, Source: source, Doc: doc}

	if k.Agent != nil {
		candidates, err := k.candidates(ctx, e)
		if err != nil {
			return Item{}, nil, err
		}
		if id := matchingCandidate(e, candidates); id != "" {
			return Item{}, &Duplicate{Title: e.Title, Target: id, Reason: "même titre qu'une fiche existante"}, nil
		}
		if len(candidates) > 0 {
			d, err := k.Agent.Judge(ctx, e, candidates)
			if err != nil {
				return Item{}, nil, err
			}
			switch d.Decision {
			case "duplicate":
				return Item{}, &Duplicate{Title: e.Title, Target: d.Target, Reason: d.Reason}, nil
			case "merge":
				it.Kind, it.Target, it.Reason = KindMerge, d.Target, d.Reason
				it.Doc.Body = d.Body
			default:
				it.Reason = d.Reason
			}
		}
	}

	k.mu.Lock()
	defer k.mu.Unlock()
	it, err := k.writeItem(it)
	if err == nil && it.Kind == KindMerge {
		if cur, ok, _ := k.Store.Get(it.Target); ok {
			it.Current = &cur
		}
	}
	return it, nil, err
}

// candidates cherche les 3 fiches les plus proches, par mots-clés et par le
// sens. C'est la recherche, pas le LLM, qui repère les doublons potentiels :
// le LLM ne fait que trancher sur ces quelques candidats.
func (k *KB) candidates(ctx context.Context, e agent.Entry) ([]agent.Candidate, error) {
	hits, err := k.Search(ctx, e.Title+" "+strings.Join(e.Aliases, " "), Filter{Kind: KindDoc}, 3)
	if err != nil {
		return nil, err
	}
	var out []agent.Candidate
	for _, h := range hits {
		d, ok, err := k.Store.Get(h.ID)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, agent.Candidate{ID: d.ID, Title: d.Title, Aliases: d.Aliases, Body: d.Body})
		}
	}
	return out, nil
}
