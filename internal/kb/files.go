package kb

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"github.com/rateau/kblite/internal/agent"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Les fichiers de docs/ se lisent et s'écrivent ici directement, sans passer
// par la validation : c'est un humain (interface, API, CLI) qui écrit, ou un
// agent qui enregistre une mémoire.
//
// Les mémoires sont des notes courtes, un fait par fichier, rangées dans
// docs/memories/. Elles sont indexées et cherchables comme les fiches ; leur
// identifiant commence par "memories/".

const (
	KindDoc    = "doc"
	KindMemory = "memory"

	memoriesDir = "memories"
	maxFileSize = 1 << 20
)

func kindOf(id string) string {
	if strings.HasPrefix(id, memoriesDir+"/") {
		return KindMemory
	}
	return KindDoc
}

// FileInfo décrit un fichier de docs/.
type FileInfo struct {
	ID      string   `json:"id"`
	Title   string   `json:"title"`
	Kind    string   `json:"kind"`
	Tags    []string `json:"tags,omitempty"`
	Size    int64    `json:"size"`
	Updated string   `json:"updated"`
	// Excerpt : début du texte, sans titres ni balises, pour un aperçu.
	Excerpt string `json:"excerpt"`
	// Links : identifiants cités en [[lien]], pour dessiner le graphe.
	Links []string `json:"links,omitempty"`
}

// Files liste les fichiers Markdown de docs/, lus sur le disque, les plus
// récents d'abord.
func (k *KB) Files() ([]FileInfo, error) {
	files := []FileInfo{}
	err := filepath.WalkDir(k.DocsDir(), func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.HasPrefix(e.Name(), ".") && p != k.DocsDir() {
			if e.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			return nil
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		data, err := k.Box.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(k.DocsDir(), p)
		id := strings.TrimSuffix(filepath.ToSlash(rel), ".md")
		d := ParseDoc(id, data)
		files = append(files, FileInfo{
			ID: id, Title: d.Title, Kind: kindOf(id), Tags: d.Tags,
			Size: info.Size(), Updated: info.ModTime().UTC().Format(time.RFC3339),
			Excerpt: preview(d.Body, 200), Links: wikiLinks(d.Body),
		})
		return nil
	})
	sort.SliceStable(files, func(a, b int) bool { return files[a].Updated > files[b].Updated })
	return files, err
}

func (k *KB) filePath(id string) (string, error) {
	if err := checkID(id); err != nil {
		return "", err
	}
	return filepath.Join(k.DocsDir(), filepath.FromSlash(id)+".md"), nil
}

// ReadFile renvoie le contenu brut d'un fichier, en-tête compris.
func (k *KB) ReadFile(id string) (string, error) {
	p, err := k.filePath(id)
	if err != nil {
		return "", err
	}
	data, err := k.Box.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("%w : fichier %s", ErrNotFound, id)
	}
	return string(data), err
}

// WriteFile remplace le contenu brut d'un fichier existant, puis réindexe.
func (k *KB) WriteFile(id, content string) error {
	p, err := k.filePath(id)
	if err != nil {
		return err
	}
	if len(content) > maxFileSize {
		return fmt.Errorf("%w : fichier trop gros (1 Mo au plus)", ErrInvalid)
	}
	if strings.TrimSpace(content) == "" {
		return fmt.Errorf("%w : fichier vide ; pour le retirer, supprimez-le", ErrInvalid)
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if _, err := os.Stat(p); errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w : fichier %s", ErrNotFound, id)
	}
	if err := k.Box.WriteFile(p, []byte(content), 0o644); err != nil {
		return err
	}
	return k.afterWrite()
}

// DeleteFile supprime un fichier, puis réindexe.
func (k *KB) DeleteFile(id string) error {
	p, err := k.filePath(id)
	if err != nil {
		return err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if err := os.Remove(p); errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w : fichier %s", ErrNotFound, id)
	} else if err != nil {
		return err
	}
	return k.afterWrite()
}

// CreateDoc publie directement une fiche écrite par un humain, à la racine
// de docs/.
func (k *KB) CreateDoc(d Doc) (string, error) { return k.CreateDocIn("", d) }

// CreateDocIn publie une fiche dans un dossier de docs/ (créé au besoin) :
// « ringover » donne l'identifiant ringover/<nom>. Vide : à la racine.
func (k *KB) CreateDocIn(dir string, d Doc) (string, error) {
	dir = strings.Trim(strings.TrimSpace(dir), "/")
	if dir != "" {
		if err := checkID(dir); err != nil {
			return "", err
		}
	}
	d.Title, d.Body = strings.TrimSpace(d.Title), strings.TrimSpace(d.Body)
	if d.Title == "" || d.Body == "" {
		return "", fmt.Errorf("%w : une fiche a besoin d'un titre et d'un texte", ErrInvalid)
	}
	d.Tags, d.Aliases = clean(d.Tags), clean(d.Aliases)
	k.mu.Lock()
	defer k.mu.Unlock()
	id, err := k.writeNewDocIn(dir, d)
	if err != nil {
		return "", err
	}
	return id, k.afterWrite()
}

var wikiLink = regexp.MustCompile(`\[\[([^\]\n]+)\]\]`)

// wikiLinks renvoie les cibles des [[liens]] du texte, sans doublon.
func wikiLinks(body string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range wikiLink.FindAllStringSubmatch(body, -1) {
		t := strings.TrimSpace(m[1])
		if t, _, _ = strings.Cut(t, "|"); t != "" && !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

// preview renvoie le début du texte en une ligne, sans titres ni marques
// Markdown courantes, coupé à n caractères au plus sur une fin de mot.
func preview(body string, n int) string {
	var parts []string
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "```") {
			continue
		}
		line = strings.TrimLeft(line, "-*> ")
		parts = append(parts, line)
	}
	s := wikiLink.ReplaceAllString(strings.Join(parts, " "), "$1")
	s = strings.NewReplacer("**", "", "__", "", "`", "").Replace(s)
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	cut := string(r[:n])
	if i := strings.LastIndexByte(cut, ' '); i > n/2 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,;:") + "…"
}

// Memory est une mémoire à enregistrer.
type Memory struct {
	Text   string
	Title  string
	Tags   []string
	Source string
	// Replaces liste les mémoires que celle-ci rend caduques (« habite
	// maintenant à… »). Vide : kblite les cherche lui-même si un modèle est
	// configuré.
	Replaces []string
}

// RememberResult dit ce que Remember a fait.
type RememberResult struct {
	ID string `json:"id"`
	// Existed : la mémoire existait déjà (même texte, ou même information
	// selon le modèle) ; rien n'a été écrit.
	Existed bool `json:"existed"`
	// Replaced : mémoires passées dans l'historique, remplacées par celle-ci.
	Replaced []string `json:"replaced,omitempty"`
}

// Remember enregistre une mémoire. Une mémoire déjà connue n'est pas
// réécrite. Une mémoire qui en remplace d'autres les fait passer dans
// l'historique : elles restent lisibles et consultables, mais les recherches
// ne les renvoient plus par défaut.
func (k *KB) Remember(ctx context.Context, m Memory) (RememberResult, error) {
	text := strings.TrimSpace(m.Text)
	if text == "" {
		return RememberResult{}, fmt.Errorf("%w : mémoire vide", ErrInvalid)
	}
	if len(text) > maxFileSize/4 {
		return RememberResult{}, fmt.Errorf("%w : une mémoire tient en quelques phrases ; pour un texte long, créez une fiche", ErrInvalid)
	}
	title := strings.TrimSpace(m.Title)
	if title == "" {
		title = summaryTitle(text)
	}
	replaces := clean(m.Replaces)
	for _, id := range replaces {
		if err := k.checkReplaceable(id); err != nil {
			return RememberResult{}, err
		}
	}

	// Sans indication de l'appelant, le modèle compare la nouvelle mémoire aux
	// plus proches : même information (rien à écrire) ou fait mis à jour.
	if len(replaces) == 0 && k.Agent != nil {
		if dup, rep := k.detectSupersede(ctx, text); dup != "" {
			return RememberResult{ID: dup, Existed: true}, nil
		} else {
			replaces = rep
		}
	}

	k.mu.Lock()
	defer k.mu.Unlock()
	dir := filepath.Join(k.DocsDir(), memoriesDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return RememberResult{}, err
	}
	if id, ok := k.findMemory(dir, text); ok {
		return RememberResult{ID: id, Existed: true}, nil
	}

	now := time.Now().UTC()
	base := now.Format("2006-01-02") + "-" + k.newName(title)
	name := base
	for i := 2; ; i++ {
		if _, err := os.Stat(filepath.Join(dir, name+".md")); errors.Is(err, os.ErrNotExist) {
			break
		}
		name = fmt.Sprintf("%s-%d", base, i)
	}
	id := memoriesDir + "/" + name
	d := Doc{Title: title, Tags: clean(m.Tags), Body: text, Created: now.Format(time.RFC3339), Supersedes: replaces}
	if m.Source != "" {
		d.Extra = [][2]string{{"source", m.Source}}
	}
	if err := k.Box.WriteFile(filepath.Join(dir, name+".md"), d.Markdown(), 0o644); err != nil {
		return RememberResult{}, err
	}
	res := RememberResult{ID: id}
	for _, old := range replaces {
		if err := k.markSuperseded(old, id, now); err != nil {
			return res, err
		}
		res.Replaced = append(res.Replaced, old)
	}
	return res, k.afterWrite()
}

// checkReplaceable vérifie qu'une mémoire peut être remplacée.
func (k *KB) checkReplaceable(id string) error {
	if err := checkID(id); err != nil {
		return err
	}
	if kindOf(id) != KindMemory {
		return fmt.Errorf("%w : %s n'est pas une mémoire ; seules les mémoires se remplacent", ErrInvalid, id)
	}
	d, ok, err := k.Store.Get(id)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w : mémoire %s introuvable", ErrNotFound, id)
	}
	if d.SupersededBy != "" {
		return fmt.Errorf("%w : %s est déjà remplacée par %s", ErrInvalid, id, d.SupersededBy)
	}
	return nil
}

// markSuperseded passe une mémoire dans l'historique ; appelé sous k.mu.
func (k *KB) markSuperseded(id, by string, at time.Time) error {
	path := filepath.Join(k.DocsDir(), filepath.FromSlash(id)+".md")
	data, err := k.Box.ReadFile(path)
	if err != nil {
		return err
	}
	d := ParseDoc(id, data)
	d.SupersededBy, d.Superseded = by, at.Format(time.RFC3339)
	return k.Box.WriteFile(path, d.Markdown(), 0o644)
}

// detectSupersede demande au modèle si text redit une mémoire existante
// (renvoie son identifiant) ou en rend certaines caduques. En cas d'erreur
// du modèle, la mémoire est simplement ajoutée.
func (k *KB) detectSupersede(ctx context.Context, text string) (duplicate string, replaces []string) {
	hits, err := k.Search(ctx, text, Filter{Kind: KindMemory}, 6)
	if err != nil || len(hits) == 0 {
		return "", nil
	}
	var cands []agent.Passage
	var ids []string
	for _, h := range hits {
		d, ok, err := k.Store.Get(h.ID)
		if err != nil || !ok {
			continue
		}
		cands = append(cands, agent.Passage{Title: d.Title, Body: d.Body, Note: dateOf(d.Created)})
		ids = append(ids, d.ID)
	}
	if len(cands) == 0 {
		return "", nil
	}
	r, err := k.Agent.Supersede(ctx, text, cands)
	if err != nil {
		log.Printf("détection des mémoires remplacées indisponible : %v", err)
		return "", nil
	}
	if r.DuplicateOf > 0 {
		return ids[r.DuplicateOf-1], nil
	}
	for _, n := range r.Replaces {
		if k.checkReplaceable(ids[n-1]) == nil {
			replaces = append(replaces, ids[n-1])
		}
	}
	return "", replaces
}

// dateOf garde la date (AAAA-MM-JJ) d'un horodatage RFC 3339.
func dateOf(ts string) string {
	if len(ts) >= 10 {
		return ts[:10]
	}
	return ts
}

func (k *KB) findMemory(dir, text string) (string, bool) {
	want := sha256.Sum256([]byte(normalizeSpace(text)))
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		data, err := k.Box.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		id := memoriesDir + "/" + strings.TrimSuffix(e.Name(), ".md")
		d := ParseDoc(id, data)
		// Une mémoire remplacée ne compte pas : redire un ancien fait (« Atul
		// habite de nouveau à Delhi ») en fait une mémoire actuelle.
		if d.SupersededBy == "" && sha256.Sum256([]byte(normalizeSpace(d.Body))) == want {
			return id, true
		}
	}
	return "", false
}

func normalizeSpace(s string) string { return strings.Join(strings.Fields(s), " ") }

// summaryTitle tire un titre des premiers mots d'une mémoire.
func summaryTitle(text string) string {
	words := strings.Fields(strings.SplitN(text, "\n", 2)[0])
	if len(words) > 8 {
		return strings.Join(words[:8], " ") + "…"
	}
	return strings.Join(words, " ")
}

// afterWrite réindexe après une écriture ; appelé sous k.mu. Les vecteurs
// sont recalculés en arrière-plan pour ne pas faire attendre l'appelant.
func (k *KB) afterWrite() error {
	if _, err := k.Store.Resync(k.DocsDir(), k.Box); err != nil {
		return err
	}
	if k.Embedder != nil {
		k.bg.Add(1)
		go func() {
			defer k.bg.Done()
			k.syncVectorsQuiet(context.Background())
		}()
	}
	return nil
}
