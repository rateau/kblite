package kb

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/rateau/kblite/internal/config"
	"github.com/rateau/kblite/internal/vault"
)

// Opérations sur la clé d'une base : chiffrer une base en clair, changer de
// clé de données, exporter en clair. Elles réécrivent tous les fichiers et
// l'index : aucun autre processus (kb serve, kb mcp) ne doit tourner sur la
// base pendant ce temps.
//
// Chacune est reprenable : un arrêt en plein milieu laisse une base lisible
// (fichiers chiffrés et en clair mélangés, ou chiffrés avec l'ancienne et la
// nouvelle clé), et relancer la commande la termine.

type CryptStats struct {
	Files   int `json:"files"`   // fichiers chiffrés ou rechiffrés
	Renamed int `json:"renamed"` // fichiers renommés (noms lisibles devenus aléatoires)
	State   int `json:"state"`   // lignes de l'index conservées (journal, vecteurs…)
}

var (
	memoryDatePrefix = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}-`)
	inboxStampPrefix = regexp.MustCompile(`^\d{8}-\d{6}-`)
)

// Encrypt chiffre une base en clair (ou termine une migration interrompue).
// r reçoit la clé de données ; il est ignoré si la base a déjà un trousseau.
func Encrypt(root string, r vault.Recipient, label string) (CryptStats, error) {
	var st CryptStats
	if _, err := config.Load(root); err != nil {
		return st, err
	}
	if _, err := os.Stat(filepath.Join(root, "docs")); err != nil {
		return st, fmt.Errorf("pas de base dans %s", root)
	}
	box, kr, err := Unlock(root)
	if err != nil {
		return st, err
	}
	if kr == nil {
		// Le trousseau d'abord : à partir d'ici, tout ce qui est chiffré est lisible.
		if kr, box, err = vault.NewKeyring(r, label); err != nil {
			return st, err
		}
		if err := kr.Save(filepath.Join(root, vault.KeyringFile)); err != nil {
			return st, err
		}
	}

	// 1. Fichiers : chiffrer ce qui est en clair, sous un nom aléatoire.
	docMap, err := sealTree(filepath.Join(root, "docs"), box, &st, docName)
	if err != nil {
		return st, err
	}
	inboxMap, err := sealTree(filepath.Join(root, "inbox"), box, &st, inboxName)
	if err != nil {
		return st, err
	}
	// Les propositions de fusion visent une fiche par son identifiant.
	if len(docMap) > 0 {
		if err := remapInboxTargets(filepath.Join(root, "inbox"), box, docMap); err != nil {
			return st, err
		}
	}

	// 2. Index : s'il est en clair, en reprendre ce qui ne se reconstruit pas
	// (journal des recherches, vecteurs déjà payés, trous écartés), puis le
	// remplacer par un index chiffré.
	dbPath := filepath.Join(root, "kb.db")
	if plainDatabase(dbPath) {
		old, err := OpenStore(dbPath, nil)
		if err != nil {
			return st, err
		}
		state, err := old.exportState()
		old.Close()
		if err != nil {
			return st, err
		}
		state.remap(docMap, inboxMap)
		key, err := box.DatabaseKey(kr.DBKey)
		if err != nil {
			return st, err
		}
		if st.State, err = replaceIndex(dbPath, key, state); err != nil {
			return st, err
		}
	}
	return st, reindex(root)
}

// Rotate remplace la clé de données : nouvelle clé, enveloppée pour les mêmes
// destinataires, tous les fichiers et l'index rechiffrés, ancienne clé oubliée.
// C'est ce qui coupe vraiment l'accès à un destinataire retiré.
func Rotate(root string) (CryptStats, error) {
	var st CryptStats
	box, kr, err := Unlock(root)
	if err != nil {
		return st, err
	}
	if kr == nil {
		return st, vault.ErrNotEncrypted
	}
	krPath := filepath.Join(root, vault.KeyringFile)
	if len(kr.Keys) == 1 { // sinon, une rotation interrompue reprend avec sa nouvelle clé
		if err := kr.BeginRotation(box); err != nil {
			return st, err
		}
		if err := kr.Save(krPath); err != nil {
			return st, err
		}
	}
	cur := box.CurrentKeyID()
	for _, dir := range []string{"docs", "inbox"} {
		err := walkMarkdown(filepath.Join(root, dir), func(p, _ string) error {
			raw, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			if vault.SealedKeyID(raw) == cur {
				return nil
			}
			plain, err := box.Open(raw)
			if err != nil {
				return fmt.Errorf("%s : %w", p, err)
			}
			st.Files++
			return box.WriteFile(p, plain, 0o644)
		})
		if err != nil {
			return st, err
		}
	}
	if kr.DBKey != cur {
		dbPath := filepath.Join(root, "kb.db")
		old, err := openIndex(dbPath, box, kr)
		if err != nil {
			return st, err
		}
		state, err := old.exportState()
		old.Close()
		if err != nil {
			return st, err
		}
		key, err := box.DatabaseKey(cur)
		if err != nil {
			return st, err
		}
		if st.State, err = replaceIndex(dbPath, key, state); err != nil {
			return st, err
		}
		kr.DBKey = cur
		if err := kr.Save(krPath); err != nil {
			return st, err
		}
	}
	kr.FinishRotation(box)
	if err := kr.Save(krPath); err != nil {
		return st, err
	}
	return st, reindex(root)
}

// Export écrit une copie en clair des fiches et des mémoires dans out, sous
// des noms lisibles tirés des titres. C'est la porte de sortie : on garde ses
// données en Markdown, où qu'on aille.
func (k *KB) Export(out string) (int, error) {
	if err := os.MkdirAll(out, 0o755); err != nil {
		return 0, err
	}
	if entries, _ := os.ReadDir(out); len(entries) > 0 {
		return 0, fmt.Errorf("%s n'est pas vide", out)
	}
	n := 0
	err := walkMarkdown(k.DocsDir(), func(p, rel string) error {
		data, err := k.Box.ReadFile(p)
		if err != nil {
			return err
		}
		d := ParseDoc(strings.TrimSuffix(rel, ".md"), data)
		dir := filepath.Join(out, filepath.Dir(filepath.FromSlash(rel)))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		base := Slugify(d.Title)
		if strings.HasPrefix(rel, memoriesDir+"/") {
			if m := memoryDatePrefix.FindString(filepath.Base(rel)); m != "" {
				base = m + base
			}
		}
		name := base
		for i := 2; ; i++ {
			if _, err := os.Stat(filepath.Join(dir, name+".md")); errors.Is(err, os.ErrNotExist) {
				break
			}
			name = fmt.Sprintf("%s-%d", base, i)
		}
		n++
		return os.WriteFile(filepath.Join(dir, name+".md"), data, 0o644)
	})
	return n, err
}

// walkMarkdown appelle fn pour chaque fichier .md d'un dossier (fichiers et
// dossiers cachés exclus), avec son chemin relatif en barres obliques.
func walkMarkdown(dir string, fn func(path, rel string) error) error {
	return filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) && p == dir {
				return filepath.SkipDir
			}
			return err
		}
		if strings.HasPrefix(e.Name(), ".") && p != dir {
			if e.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		return fn(p, filepath.ToSlash(rel))
	})
}

// sealTree chiffre les fichiers encore en clair d'un dossier et leur donne un
// nom aléatoire (en gardant le dossier et le préfixe de date). Elle renvoie
// la correspondance ancien identifiant → nouveau.
func sealTree(dir string, box *vault.Box, st *CryptStats, rename func(rel string) string) (map[string]string, error) {
	moved := map[string]string{}
	err := walkMarkdown(dir, func(p, rel string) error {
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if vault.IsSealed(raw) {
			return nil
		}
		newRel := rename(rel)
		dst := filepath.Join(dir, filepath.FromSlash(newRel))
		for _, err := os.Stat(dst); err == nil; _, err = os.Stat(dst) {
			newRel = rename(rel)
			dst = filepath.Join(dir, filepath.FromSlash(newRel))
		}
		// Écrire le fichier chiffré avant de retirer l'original : un arrêt entre
		// les deux laisse un doublon, jamais une perte.
		if err := box.WriteFile(dst, raw, 0o644); err != nil {
			return err
		}
		if err := os.Remove(p); err != nil {
			return err
		}
		st.Files++
		st.Renamed++
		moved[strings.TrimSuffix(rel, ".md")] = strings.TrimSuffix(newRel, ".md")
		return nil
	})
	return moved, err
}

func docName(rel string) string {
	dir, base := pathSplit(rel)
	prefix := ""
	if dir == memoriesDir {
		prefix = memoryDatePrefix.FindString(base)
	}
	return pathJoin(dir, prefix+opaqueName()+".md")
}

func inboxName(rel string) string {
	dir, base := pathSplit(rel)
	return pathJoin(dir, inboxStampPrefix.FindString(base)+opaqueName()+".md")
}

func pathSplit(rel string) (dir, base string) {
	if i := strings.LastIndex(rel, "/"); i >= 0 {
		return rel[:i], rel[i+1:]
	}
	return "", rel
}

func pathJoin(dir, base string) string {
	if dir == "" {
		return base
	}
	return dir + "/" + base
}

func remapInboxTargets(dir string, box *vault.Box, docMap map[string]string) error {
	return walkMarkdown(dir, func(p, rel string) error {
		data, err := box.ReadFile(p)
		if err != nil {
			return err
		}
		d := ParseDoc(strings.TrimSuffix(rel, ".md"), data)
		changed := false
		for i, kv := range d.Extra {
			if kv[0] == "target" {
				if to, ok := docMap[unquote(kv[1])]; ok {
					d.Extra[i][1] = to
					changed = true
				}
			}
		}
		if !changed {
			return nil
		}
		d.ID = ""
		return box.WriteFile(p, d.Markdown(), 0o644)
	})
}

// replaceIndex construit un nouvel index chiffré à côté de l'ancien, y remet
// l'état conservé, puis prend sa place.
func replaceIndex(dbPath string, key []byte, state *dbState) (int, error) {
	tmp := dbPath + ".new"
	removeDB(tmp)
	s, err := OpenStore(tmp, key)
	if err != nil {
		return 0, err
	}
	n, err := s.importState(state)
	if cerr := s.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		removeDB(tmp)
		return 0, err
	}
	removeDB(dbPath)
	if err := os.Rename(tmp, dbPath); err != nil {
		return 0, err
	}
	return n, nil
}

func removeDB(path string) {
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		os.Remove(path + suffix)
	}
}

// reindex rouvre la base pour reconstruire l'index des fiches.
func reindex(root string) error {
	k, err := Open(root)
	if err != nil {
		return err
	}
	return k.Close()
}

// dbState est ce que l'index contient en plus des fichiers, et qui ne se
// reconstruit pas : le journal des recherches, les vecteurs (calculés par un
// service payant), les trous écartés, les noms de sujets et la dernière
// analyse.
type dbState struct {
	queries   [][]any
	vectors   [][]any
	dismissed [][]any
	topics    [][]any
	meta      [][]any
}

var stateTables = []struct {
	table, cols string
	field       func(*dbState) *[][]any
}{
	{"queries", "q, source, at, hits, top_id, model, vec", func(s *dbState) *[][]any { return &s.queries }},
	{"vectors", "id, model, hash, vec, updated", func(s *dbState) *[][]any { return &s.vectors }},
	{"dismissed_gaps", "key, at", func(s *dbState) *[][]any { return &s.dismissed }},
	{"topic_names", "key, name", func(s *dbState) *[][]any { return &s.topics }},
	{"meta", "key, value", func(s *dbState) *[][]any { return &s.meta }},
}

func (s *Store) exportState() (*dbState, error) {
	st := &dbState{}
	for _, t := range stateTables {
		rows, err := s.db.Query(`SELECT ` + t.cols + ` FROM ` + t.table)
		if err != nil {
			return nil, err
		}
		n := len(strings.Split(t.cols, ","))
		for rows.Next() {
			vals := make([]any, n)
			ptrs := make([]any, n)
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				rows.Close()
				return nil, err
			}
			*t.field(st) = append(*t.field(st), vals)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return st, nil
}

func (s *Store) importState(st *dbState) (int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	n := 0
	for _, t := range stateTables {
		cols := strings.Split(t.cols, ",")
		marks := strings.TrimSuffix(strings.Repeat("?, ", len(cols)), ", ")
		for _, row := range *t.field(st) {
			if _, err := tx.Exec(`INSERT OR REPLACE INTO `+t.table+` (`+t.cols+`) VALUES (`+marks+`)`, row...); err != nil {
				return 0, err
			}
			n++
		}
	}
	return n, tx.Commit()
}

// remap suit les renommages d'une migration. L'analyse et les noms de sujets
// reposent sur les anciens identifiants : on les oublie, la prochaine
// analyse les recalcule.
func (st *dbState) remap(docs, inbox map[string]string) {
	if len(docs) == 0 && len(inbox) == 0 {
		return
	}
	for _, row := range st.vectors {
		if to, ok := docs[asString(row[0])]; ok {
			row[0] = to
		}
	}
	for _, row := range st.queries {
		if to, ok := docs[asString(row[4])]; ok {
			row[4] = to
		}
	}
	kept := st.dismissed[:0]
	for _, row := range st.dismissed {
		key := asString(row[0])
		if id, ok := strings.CutPrefix(key, "question:"); ok {
			if to, moved := inbox[id]; moved {
				row[0] = "question:" + to
			}
		}
		kept = append(kept, row)
	}
	st.dismissed = kept
	st.topics = nil
	meta := st.meta[:0]
	for _, row := range st.meta {
		if asString(row[0]) != "analysis" {
			meta = append(meta, row)
		}
	}
	st.meta = meta
}

func asString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []byte:
		return string(x)
	}
	return ""
}
