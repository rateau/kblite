package kb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Une proposition attend une décision humaine. Trois sortes :
//   - new      : nouvelle fiche
//   - merge    : réécriture d'une fiche existante (Target)
//   - question : information manquante ou contradictoire ; la réponse devient une fiche
const (
	KindNew      = "new"
	KindMerge    = "merge"
	KindQuestion = "question"
)

type Item struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Target  string `json:"target,omitempty"`
	Reason  string `json:"reason,omitempty"`
	Source  string `json:"source,omitempty"`
	Created string `json:"created"`
	Doc     Doc    `json:"doc"`               // pour une question : Title = question, Body = contexte
	Current *Doc   `json:"current,omitempty"` // pour une fusion : la fiche actuelle
}

// Les propositions sont des fichiers Markdown dans inbox/, lisibles et
// éditables à la main ; les métadonnées vivent dans le frontmatter.
func (k *KB) writeItem(it Item) (Item, error) {
	if it.Created == "" {
		it.Created = time.Now().UTC().Format(time.RFC3339)
	}
	base := time.Now().UTC().Format("20060102-150405") + "-" + k.newName(it.Doc.Title)
	it.ID = base
	for i := 2; ; i++ {
		if _, err := os.Stat(k.itemPath(it.ID)); errors.Is(err, os.ErrNotExist) {
			break
		}
		it.ID = fmt.Sprintf("%s-%d", base, i)
	}
	d := it.Doc
	d.Extra = [][2]string{{"kind", it.Kind}, {"created", it.Created}}
	for _, kv := range [][2]string{{"target", it.Target}, {"reason", it.Reason}, {"source", it.Source}} {
		if kv[1] != "" {
			d.Extra = append(d.Extra, kv)
		}
	}
	if err := k.Box.WriteFile(k.itemPath(it.ID), d.Markdown(), 0o644); err != nil {
		return it, err
	}
	return it, nil
}

func (k *KB) itemPath(id string) string {
	return filepath.Join(k.InboxDir(), id+".md")
}

func (k *KB) InboxItem(id string) (Item, error) {
	if err := checkID(id); err != nil || strings.Contains(id, "/") {
		return Item{}, fmt.Errorf("%w : proposition %s", ErrNotFound, id)
	}
	data, err := k.Box.ReadFile(k.itemPath(id))
	if errors.Is(err, os.ErrNotExist) {
		return Item{}, fmt.Errorf("%w : proposition %s", ErrNotFound, id)
	}
	if err != nil {
		return Item{}, err
	}
	d := ParseDoc(id, data)
	it := Item{
		ID: id, Kind: d.extra("kind"), Target: d.extra("target"), Reason: d.extra("reason"),
		Source: d.extra("source"), Created: d.extra("created"),
	}
	d.ID, d.Extra = "", nil
	it.Doc = d
	if it.Kind == KindMerge {
		if cur, ok, _ := k.Store.Get(it.Target); ok {
			it.Current = &cur
		}
	}
	return it, nil
}

// Inbox liste les propositions, les plus anciennes d'abord.
func (k *KB) Inbox() ([]Item, error) {
	entries, err := os.ReadDir(k.InboxDir())
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".md") && !strings.HasPrefix(e.Name(), ".") {
			names = append(names, strings.TrimSuffix(e.Name(), ".md"))
		}
	}
	sort.Strings(names)
	items := []Item{}
	for _, n := range names {
		it, err := k.InboxItem(n)
		if err != nil {
			return nil, err
		}
		items = append(items, it)
	}
	return items, nil
}

// Edits porte les corrections faites à la relecture. Un champ vide (ou une
// liste nil) garde la valeur proposée ; une liste vide non nil la vide.
// Pour une fusion, Tags et Aliases remplacent ceux de la fiche finale.
type Edits struct {
	Title   string   `json:"title"`
	Body    string   `json:"body"`
	Answer  string   `json:"answer"` // obligatoire pour une question
	Tags    []string `json:"tags"`
	Aliases []string `json:"aliases"`
}

// Approve publie une proposition, avec les corrections éventuelles, et
// renvoie l'identifiant de la fiche écrite.
func (k *KB) Approve(id string, e Edits) (string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()

	it, err := k.InboxItem(id)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(e.Title) != "" {
		it.Doc.Title = strings.TrimSpace(e.Title)
	}
	if strings.TrimSpace(e.Body) != "" {
		it.Doc.Body = e.Body
	}
	if e.Tags != nil {
		it.Doc.Tags = clean(e.Tags)
	}
	if e.Aliases != nil {
		it.Doc.Aliases = clean(e.Aliases)
	}
	answer := e.Answer

	var docID string
	switch it.Kind {
	case KindNew:
		docID, err = k.writeNewDoc(it.Doc)
	case KindQuestion:
		if strings.TrimSpace(answer) == "" {
			return "", fmt.Errorf("%w : une question se publie avec une réponse", ErrInvalid)
		}
		d := it.Doc
		d.Body = answer
		docID, err = k.writeNewDoc(d)
	case KindMerge:
		docID = it.Target
		err = k.mergeInto(it.Target, it.Doc, e)
	default:
		return "", fmt.Errorf("%w : type de proposition inconnu %q", ErrInvalid, it.Kind)
	}
	if err != nil {
		return "", err
	}
	if err := os.Remove(k.itemPath(id)); err != nil {
		return "", err
	}
	if _, err = k.Store.Resync(k.DocsDir(), k.Box); err != nil {
		return "", err
	}
	k.syncVectorsQuiet(context.Background()) // la fiche est trouvable par le sens tout de suite
	return docID, nil
}

func (k *KB) Reject(id string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if _, err := k.InboxItem(id); err != nil {
		return err
	}
	return os.Remove(k.itemPath(id))
}

func (k *KB) writeNewDoc(d Doc) (string, error) { return k.writeNewDocIn("", d) }

// writeNewDocIn écrit une nouvelle fiche dans le dossier dir de docs/ (vide :
// la racine), sous un nom libre.
func (k *KB) writeNewDocIn(dir string, d Doc) (string, error) {
	base := k.newName(d.Title)
	if dir != "" {
		if err := os.MkdirAll(filepath.Join(k.DocsDir(), filepath.FromSlash(dir)), 0o755); err != nil {
			return "", err
		}
		base = dir + "/" + base
	}
	id := base
	for i := 2; ; i++ {
		if _, err := os.Stat(filepath.Join(k.DocsDir(), id+".md")); errors.Is(err, os.ErrNotExist) {
			break
		}
		id = fmt.Sprintf("%s-%d", base, i)
	}
	d.ID, d.Extra = id, nil
	return id, k.Box.WriteFile(filepath.Join(k.DocsDir(), id+".md"), d.Markdown(), 0o644)
}

// mergeInto remplace le corps de la fiche cible et ajoute les reformulations
// et tags nouveaux (ou applique ceux corrigés à la relecture), sans toucher
// au reste du frontmatter.
func (k *KB) mergeInto(target string, proposal Doc, e Edits) error {
	if err := checkID(target); err != nil {
		return err
	}
	p := filepath.Join(k.DocsDir(), filepath.FromSlash(target)+".md")
	data, err := k.Box.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w : fiche à fusionner %s", ErrNotFound, target)
	} else if err != nil {
		return err
	}
	cur := ParseDoc(target, data)
	cur.Body = proposal.Body
	if strings.TrimSpace(e.Title) != "" {
		cur.Title = strings.TrimSpace(e.Title)
	}
	if e.Aliases != nil {
		cur.Aliases = proposal.Aliases
	} else {
		cur.Aliases = union(cur.Aliases, proposal.Aliases)
	}
	if e.Tags != nil {
		cur.Tags = proposal.Tags
	} else {
		cur.Tags = union(cur.Tags, proposal.Tags)
	}
	return k.Box.WriteFile(p, cur.Markdown(), 0o644)
}

func clean(items []string) []string {
	out := []string{}
	for _, s := range union(items, nil) {
		out = append(out, strings.TrimSpace(s))
	}
	return out
}

func union(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range append(append([]string{}, a...), b...) {
		key := strings.ToLower(strings.TrimSpace(s))
		if key != "" && !seen[key] {
			seen[key] = true
			out = append(out, s)
		}
	}
	return out
}
