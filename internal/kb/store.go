package kb

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/rateau/kblite/internal/vault"
)

// Store est l'index de recherche. Il ne contient rien qui ne soit dans les
// fichiers Markdown : on peut le supprimer, il se reconstruit au prochain resync.
type Store struct {
	db  *sql.DB
	vec vecIndex
}

const schema = `
CREATE TABLE IF NOT EXISTS docs (
  id      TEXT PRIMARY KEY,
  title   TEXT NOT NULL,
  aliases TEXT NOT NULL,
  tags    TEXT NOT NULL,
  lang    TEXT NOT NULL,
  product TEXT NOT NULL,
  body    TEXT NOT NULL,
  hash    TEXT NOT NULL,
  mtime   INTEGER NOT NULL,
  size    INTEGER NOT NULL,
  created       TEXT NOT NULL DEFAULT '',
  supersedes    TEXT NOT NULL DEFAULT '',
  superseded_by TEXT NOT NULL DEFAULT '',
  superseded    TEXT NOT NULL DEFAULT ''
);
CREATE VIRTUAL TABLE IF NOT EXISTS docs_fts USING fts5(
  id UNINDEXED, title, aliases, tags, body,
  tokenize = 'unicode61 remove_diacritics 2'
);`

// OpenStore ouvre l'index ; key le chiffre (nil : index en clair).
func OpenStore(path string, key []byte) (*Store, error) {
	db, err := openDB(path, key)
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schema + vectorSchema + queriesSchema); err != nil {
		db.Close()
		return nil, fmt.Errorf("création de l'index : %w", err)
	}
	if err := migrateDocs(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("mise à jour de l'index : %w", err)
	}
	return &Store{db: db}, nil
}

// migrateDocs ajoute aux index d'avant la v0.10 les colonnes de l'historique
// des mémoires, et force la relecture des fichiers pour les remplir. Les
// vecteurs restent valides : l'empreinte relue sera la même.
func migrateDocs(db *sql.DB) error {
	rows, err := db.Query(`SELECT name FROM pragma_table_info('docs')`)
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for rows.Next() {
		var n string
		rows.Scan(&n)
		have[n] = true
	}
	rows.Close()
	added := false
	for _, c := range []string{"created", "supersedes", "superseded_by", "superseded"} {
		if !have[c] {
			if _, err := db.Exec(`ALTER TABLE docs ADD COLUMN ` + c + ` TEXT NOT NULL DEFAULT ''`); err != nil {
				return err
			}
			added = true
		}
	}
	if added {
		_, err = db.Exec(`UPDATE docs SET hash = '', mtime = 0`) // Resync relit un fichier dont la date a changé
	}
	return err
}

func (s *Store) Close() error {
	s.flushVectors()
	return s.db.Close()
}

type SyncStats struct {
	Added, Updated, Removed int
	Sealed                  int `json:"sealed,omitempty"` // fichiers en clair chiffrés au passage
}

// Resync aligne l'index sur le dossier docs. Chaque fichier est relu et
// comparé par empreinte : une date inchangée ne suffit pas, car certains
// systèmes de fichiers ne distinguent pas deux écritures dans la même
// seconde. Les fichiers sont lus à travers box ; dans une base chiffrée, un
// fichier encore en clair (déposé à la main) est chiffré sur place au passage.
func (s *Store) Resync(dir string, box *vault.Box) (SyncStats, error) {
	var st SyncStats
	type known struct {
		hash        string
		mtime, size int64
	}
	existing := map[string]known{}
	rows, err := s.db.Query(`SELECT id, hash, mtime, size FROM docs`)
	if err != nil {
		return st, err
	}
	for rows.Next() {
		var id string
		var k known
		if err := rows.Scan(&id, &k.hash, &k.mtime, &k.size); err != nil {
			rows.Close()
			return st, err
		}
		existing[id] = k
	}
	rows.Close()

	tx, err := s.db.Begin()
	if err != nil {
		return st, err
	}
	defer tx.Rollback()

	seen := map[string]bool{}
	err = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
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
		id := strings.TrimSuffix(filepath.ToSlash(rel), ".md")
		seen[id] = true

		info, err := e.Info()
		if err != nil {
			return err
		}
		k, ok := existing[id]
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		data, err := box.Open(raw)
		if err != nil {
			return fmt.Errorf("%s : %w", p, err)
		}
		if box.Encrypted() && !vault.IsSealed(raw) {
			if err := box.WriteFile(p, data, 0o644); err != nil {
				return err
			}
			if info, err = os.Stat(p); err != nil {
				return err
			}
			st.Sealed++
		}
		// L'empreinte porte sur le texte clair : rechiffrer un fichier (rotation
		// de clé) ne le fait pas passer pour modifié. On relit toujours le
		// fichier : certains systèmes de fichiers gardent la même date à la
		// seconde près quand la taille ne change pas.
		sum := sha256.Sum256(data)
		hash := hex.EncodeToString(sum[:])
		if ok && k.hash == hash {
			if k.mtime != info.ModTime().UnixNano() || k.size != info.Size() {
				_, err = tx.Exec(`UPDATE docs SET mtime = ?, size = ? WHERE id = ?`, info.ModTime().UnixNano(), info.Size(), id)
				return err
			}
			return nil
		}
		if err := upsert(tx, ParseDoc(id, data), hash, info.ModTime(), info.Size()); err != nil {
			return err
		}
		if ok {
			st.Updated++
		} else {
			st.Added++
		}
		return nil
	})
	if err != nil {
		return st, err
	}

	for id := range existing {
		if !seen[id] {
			if _, err := tx.Exec(`DELETE FROM docs WHERE id = ?`, id); err != nil {
				return st, err
			}
			if _, err := tx.Exec(`DELETE FROM docs_fts WHERE id = ?`, id); err != nil {
				return st, err
			}
			if _, err := tx.Exec(`DELETE FROM vectors WHERE id = ?`, id); err != nil {
				return st, err
			}
			st.Removed++
		}
	}
	return st, tx.Commit()
}

func upsert(tx *sql.Tx, d Doc, hash string, mtime time.Time, size int64) error {
	aliases, tags := strings.Join(d.Aliases, ", "), strings.Join(d.Tags, ", ")
	if _, err := tx.Exec(`DELETE FROM docs_fts WHERE id = ?`, d.ID); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO docs_fts (id, title, aliases, tags, body) VALUES (?, ?, ?, ?, ?)`,
		d.ID, d.Title, aliases, tags, d.Body); err != nil {
		return err
	}
	_, err := tx.Exec(`INSERT INTO docs (id, title, aliases, tags, lang, product, body, hash, mtime, size,
		  created, supersedes, superseded_by, superseded)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET title=excluded.title, aliases=excluded.aliases, tags=excluded.tags,
		  lang=excluded.lang, product=excluded.product, body=excluded.body, hash=excluded.hash,
		  mtime=excluded.mtime, size=excluded.size, created=excluded.created, supersedes=excluded.supersedes,
		  superseded_by=excluded.superseded_by, superseded=excluded.superseded`,
		d.ID, d.Title, aliases, tags, d.Lang, d.Product, d.Body, hash, mtime.UnixNano(), size,
		d.Created, strings.Join(d.Supersedes, ", "), d.SupersededBy, d.Superseded)
	return err
}

type Hit struct {
	ID      string   `json:"id"`
	Title   string   `json:"title"`
	Tags    []string `json:"tags,omitempty"`
	Snippet string   `json:"snippet"` // passages trouvés entourés de **

	// Match dit comment la fiche a été trouvée : "keyword", "semantic" ou "both".
	Match string `json:"match,omitempty"`
	// Similarity est la similarité cosinus avec la requête (recherche par le sens).
	Similarity float32 `json:"similarity,omitempty"`
	// Kind vaut "doc" pour une fiche, "memory" pour une mémoire.
	Kind string `json:"kind"`
	// SupersededBy : mémoire remplacée (historique), par celle-ci.
	SupersededBy string `json:"superseded_by,omitempty"`
}

type Filter struct {
	Lang, Product, Tag string
	Kind               string // "doc" (fiches), "memory" (mémoires), ou vide pour tout
	// History inclut les mémoires remplacées, écartées par défaut.
	History bool
}

// Search fait une recherche BM25. Le titre pèse plus que les reformulations,
// qui pèsent plus que les tags, qui pèsent plus que le corps.
func (s *Store) Search(query string, f Filter, limit int) ([]Hit, error) {
	match := ftsQuery(query)
	if match == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 50 {
		limit = 10
	}
	rows, err := s.db.Query(`
		SELECT d.id, d.title, d.tags, snippet(docs_fts, 4, '**', '**', '…', 24), d.superseded_by
		FROM docs_fts JOIN docs d ON d.id = docs_fts.id
		WHERE docs_fts MATCH ?
		  AND (? = '' OR d.lang = ?) AND (? = '' OR d.product = ?)
		  AND (? = '' OR (', ' || d.tags || ', ') LIKE '%, ' || ? || ', %')
		  AND (? = '' OR (CASE WHEN d.id LIKE 'memories/%' THEN 'memory' ELSE 'doc' END) = ?)
		  AND (? OR d.superseded_by = '')
		ORDER BY bm25(docs_fts, 0, 10.0, 5.0, 3.0, 1.0)
		LIMIT ?`,
		match, f.Lang, f.Lang, f.Product, f.Product, f.Tag, f.Tag, f.Kind, f.Kind, f.History, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var hits []Hit
	for rows.Next() {
		var h Hit
		var tags string
		if err := rows.Scan(&h.ID, &h.Title, &tags, &h.Snippet, &h.SupersededBy); err != nil {
			return nil, err
		}
		h.Tags, h.Kind = splitList(tags), kindOf(h.ID)
		h.Match = "keyword"
		hits = append(hits, h)
	}
	return hits, rows.Err()
}

// ftsQuery transforme une question libre en requête FTS5 sûre : chaque mot
// est mis entre guillemets et les mots sont reliés par OR, le classement BM25
// fait remonter les documents qui en contiennent le plus. Les mots de moins de
// 3 lettres (un, de, le…) sont ignorés, sauf les sigles (IP, CB) et les nombres.
func ftsQuery(q string) string {
	words := strings.FieldsFunc(q, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	var parts []string
	for _, w := range words {
		short := len([]rune(w)) < 3
		acronym := strings.ToUpper(w) == w && strings.ToLower(w) != w
		hasDigit := strings.IndexFunc(w, unicode.IsDigit) >= 0
		if !short || acronym || hasDigit {
			parts = append(parts, `"`+w+`"`)
		}
	}
	return strings.Join(parts, " OR ")
}

func (s *Store) Get(id string) (Doc, bool, error) {
	var d Doc
	var aliases, tags, supersedes string
	err := s.db.QueryRow(`SELECT id, title, aliases, tags, lang, product, body, created, supersedes, superseded_by, superseded
		FROM docs WHERE id = ?`, id).
		Scan(&d.ID, &d.Title, &aliases, &tags, &d.Lang, &d.Product, &d.Body, &d.Created, &supersedes, &d.SupersededBy, &d.Superseded)
	if err == sql.ErrNoRows {
		return d, false, nil
	}
	d.Aliases, d.Tags, d.Supersedes = splitList(aliases), splitList(tags), splitList(supersedes)
	return d, err == nil, err
}

func (s *Store) List(f Filter) ([]Hit, error) {
	rows, err := s.db.Query(`
		SELECT id, title, tags FROM docs
		WHERE (? = '' OR lang = ?) AND (? = '' OR product = ?)
		  AND (? = '' OR (', ' || tags || ', ') LIKE '%, ' || ? || ', %')
		  AND (? = '' OR (CASE WHEN id LIKE 'memories/%' THEN 'memory' ELSE 'doc' END) = ?)
		  AND (? OR superseded_by = '')
		ORDER BY id`,
		f.Lang, f.Lang, f.Product, f.Product, f.Tag, f.Tag, f.Kind, f.Kind, f.History)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	hits := []Hit{}
	for rows.Next() {
		var h Hit
		var tags string
		if err := rows.Scan(&h.ID, &h.Title, &tags); err != nil {
			return nil, err
		}
		h.Tags, h.Kind = splitList(tags), kindOf(h.ID)
		hits = append(hits, h)
	}
	return hits, rows.Err()
}

// Facets liste les valeurs utilisées, pour proposer des filtres.
type Facets struct {
	Langs    []string `json:"langs"`
	Products []string `json:"products"`
	Tags     []string `json:"tags"`
}

func (s *Store) Facets() (Facets, error) {
	f := Facets{Langs: []string{}, Products: []string{}, Tags: []string{}}
	rows, err := s.db.Query(`SELECT lang, product, tags FROM docs`)
	if err != nil {
		return f, err
	}
	defer rows.Close()
	seen := map[string]bool{}
	add := func(list *[]string, kind, v string) {
		if v != "" && !seen[kind+v] {
			seen[kind+v] = true
			*list = append(*list, v)
		}
	}
	for rows.Next() {
		var lang, product, tags string
		if err := rows.Scan(&lang, &product, &tags); err != nil {
			return f, err
		}
		add(&f.Langs, "l", lang)
		add(&f.Products, "p", product)
		for _, t := range splitList(tags) {
			add(&f.Tags, "t", t)
		}
	}
	sort.Strings(f.Langs)
	sort.Strings(f.Products)
	sort.Strings(f.Tags)
	return f, rows.Err()
}

func splitList(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ", ")
}
