package kb

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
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

// CreateDoc publie directement une fiche écrite par un humain.
func (k *KB) CreateDoc(d Doc) (string, error) {
	d.Title, d.Body = strings.TrimSpace(d.Title), strings.TrimSpace(d.Body)
	if d.Title == "" || d.Body == "" {
		return "", fmt.Errorf("%w : une fiche a besoin d'un titre et d'un texte", ErrInvalid)
	}
	d.Tags, d.Aliases = clean(d.Tags), clean(d.Aliases)
	k.mu.Lock()
	defer k.mu.Unlock()
	id, err := k.writeNewDoc(d)
	if err != nil {
		return "", err
	}
	return id, k.afterWrite()
}

// Remember enregistre une mémoire. Une mémoire au texte identique à une
// mémoire existante n'est pas réécrite : on renvoie l'existante.
func (k *KB) Remember(text, title string, tags []string, source string) (id string, existed bool, err error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return "", false, fmt.Errorf("%w : mémoire vide", ErrInvalid)
	}
	if len(text) > maxFileSize/4 {
		return "", false, fmt.Errorf("%w : une mémoire tient en quelques phrases ; pour un texte long, créez une fiche", ErrInvalid)
	}
	title = strings.TrimSpace(title)
	if title == "" {
		title = summaryTitle(text)
	}

	k.mu.Lock()
	defer k.mu.Unlock()
	dir := filepath.Join(k.DocsDir(), memoriesDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", false, err
	}
	if id, ok := k.findMemory(dir, text); ok {
		return id, true, nil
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
	d := Doc{Title: title, Tags: clean(tags), Body: text}
	d.Extra = [][2]string{{"created", now.Format(time.RFC3339)}}
	if source != "" {
		d.Extra = append(d.Extra, [2]string{"source", source})
	}
	if err := k.Box.WriteFile(filepath.Join(dir, name+".md"), d.Markdown(), 0o644); err != nil {
		return "", false, err
	}
	return memoriesDir + "/" + name, false, k.afterWrite()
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
		if sha256.Sum256([]byte(normalizeSpace(ParseDoc(id, data).Body))) == want {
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
