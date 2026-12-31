package kb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	var exactN, nearN, updateN, newN int
	var cover []agent.Candidate
	for _, e := range x.Entries {
		it, dup, kind, err := k.proposeClassified(ctx, e, source)
		if err != nil {
			return res, err
		}
		switch kind {
		case classExact:
			exactN++
			res.Duplicates = append(res.Duplicates, *dup)
		case classNear:
			nearN++
			res.Duplicates = append(res.Duplicates, *dup)
			if d, ok := k.docCandidate(dup.Target); ok {
				cover = append(cover, d)
			}
		case classUpdate:
			updateN++
			res.Items = append(res.Items, it)
			if d, ok := k.docCandidate(it.Target); ok {
				cover = append(cover, d)
			}
		default:
			newN++
			res.Items = append(res.Items, it)
		}
	}
	qs := dedupeQuestions(x.Questions)
	writeQ := qs
	switch {
	case len(qs) == 0:
		writeQ = nil
	case exactN > 0 && nearN == 0 && updateN == 0 && newN == 0:
		// Exact duplicate: write no extractor questions, and do not call the LLM.
		writeQ = nil
	case nearN > 0 || updateN > 0:
		ids, err := k.Agent.Unanswered(ctx, qs, cover)
		if err != nil {
			writeQ = nil
			break
		}
		keep := map[string]bool{}
		for _, id := range ids {
			keep[id] = true
		}
		writeQ = nil
		for i, q := range qs {
			if keep[fmt.Sprintf("q%d", i)] {
				writeQ = append(writeQ, q)
			}
		}
	}
	for _, q := range writeQ {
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

func foldText(s string) string {
	return accents.Replace(strings.ToLower(s))
}

func normalizeContent(s string) string {
	return strings.Join(strings.Fields(foldText(s)), " ")
}

func contentHash(title, body string) string {
	sum := sha256.Sum256([]byte(normalizeContent(title) + "\n" + normalizeContent(body)))
	return hex.EncodeToString(sum[:])
}

func bodyHash(body string) string {
	sum := sha256.Sum256([]byte(normalizeContent(body)))
	return hex.EncodeToString(sum[:])
}

const (
	classNew = iota
	classExact
	classNear
	classUpdate
)

func (k *KB) publishedDocs() ([]Doc, error) {
	hits, err := k.Store.List(Filter{Kind: KindDoc})
	if err != nil {
		return nil, err
	}
	var docs []Doc
	for _, h := range hits {
		d, ok, err := k.Store.Get(h.ID)
		if err != nil {
			return nil, err
		}
		if ok {
			docs = append(docs, d)
		}
	}
	return docs, nil
}

func (k *KB) exactDuplicate(e agent.Entry) (Doc, bool, error) {
	docs, err := k.publishedDocs()
	if err != nil {
		return Doc{}, false, err
	}
	wantFull, wantBody, wantTitle := contentHash(e.Title, e.Body), bodyHash(e.Body), normalizeContent(e.Title)
	for _, d := range docs {
		sameBody := bodyHash(d.Body) == wantBody
		if contentHash(d.Title, d.Body) == wantFull || sameBody || (normalizeContent(d.Title) == wantTitle && sameBody) {
			return d, true, nil
		}
	}
	return Doc{}, false, nil
}

func (k *KB) sameTitleDoc(e agent.Entry) (Doc, bool, error) {
	docs, err := k.publishedDocs()
	if err != nil {
		return Doc{}, false, err
	}
	want := normalizeContent(e.Title)
	if want == "" {
		return Doc{}, false, nil
	}
	for _, d := range docs {
		if normalizeContent(d.Title) == want {
			return d, true, nil
		}
	}
	return Doc{}, false, nil
}

func (k *KB) docCandidate(id string) (agent.Candidate, bool) {
	d, ok, err := k.Store.Get(id)
	if err != nil || !ok {
		return agent.Candidate{}, false
	}
	return agent.Candidate{ID: d.ID, Title: d.Title, Aliases: d.Aliases, Body: d.Body}, true
}

// Propose dépose une fiche dans inbox/. Si l'agent est disponible, il la
// compare d'abord aux fiches proches : doublon (rien n'est écrit), fusion,
// ou nouvelle fiche. Sans agent, la fiche est proposée telle quelle.
func (k *KB) Propose(ctx context.Context, e agent.Entry, source string) (Item, *Duplicate, error) {
	it, dup, _, err := k.proposeClassified(ctx, e, source)
	return it, dup, err
}

func (k *KB) proposeClassified(ctx context.Context, e agent.Entry, source string) (Item, *Duplicate, int, error) {
	if strings.TrimSpace(e.Title) == "" || strings.TrimSpace(e.Body) == "" {
		return Item{}, nil, classNew, fmt.Errorf("%w : une fiche a besoin d'un titre et d'un corps", ErrInvalid)
	}
	doc := Doc{Title: e.Title, Aliases: e.Aliases, Tags: e.Tags, Lang: e.Lang, Product: e.Product, Body: e.Body}
	it := Item{Kind: KindNew, Source: source, Doc: doc}
	kind := classNew

	if k.Agent != nil {
		if d, ok, err := k.exactDuplicate(e); err != nil {
			return Item{}, nil, classNew, err
		} else if ok {
			return Item{}, &Duplicate{Title: e.Title, Target: d.ID, Reason: "même contenu qu'une fiche existante"}, classExact, nil
		}
		if d, ok, err := k.sameTitleDoc(e); err != nil {
			return Item{}, nil, classNew, err
		} else if ok {
			it.Kind, it.Target, it.Reason = KindMerge, d.ID, "même titre, contenu mis à jour"
			kind = classUpdate
		} else {
			candidates, err := k.candidates(ctx, e)
			if err != nil {
				return Item{}, nil, classNew, err
			}
			if len(candidates) > 0 {
				dec, err := k.Agent.Judge(ctx, e, candidates)
				if err != nil {
					return Item{}, nil, classNew, err
				}
				switch dec.Decision {
				case "duplicate":
					return Item{}, &Duplicate{Title: e.Title, Target: dec.Target, Reason: dec.Reason}, classNear, nil
				case "merge":
					it.Kind, it.Target, it.Reason = KindMerge, dec.Target, dec.Reason
					it.Doc.Body = dec.Body
					kind = classUpdate
				default:
					it.Reason = dec.Reason
				}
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
	return it, nil, kind, err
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
