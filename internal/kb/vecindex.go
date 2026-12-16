package kb

import (
	"database/sql"
	"encoding/binary"
	"errors"
	"log"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rateau/kblite/internal/hnsw"
	"github.com/rateau/kblite/internal/quant"
)

// L'index vectoriel en mémoire.
//
// Les vecteurs y sont gardés compressés en int8 (quant) : 1,5 Ko par fiche en
// 1 536 dimensions au lieu de 6, et les similarités sont calculées sur ces
// codes. Mesuré sur des vecteurs en grappes : erreur de 0,001 à 0,003 sur la
// similarité, et 99,2 à 99,8 % du vrai classement retrouvé ; ce qui échappe,
// ce sont des quasi-égalités (moins de 0,002 d'écart). Relire les candidats
// en float32 dans kb.db pour les noter exactement a été essayé : à 50 000
// fiches, cela coûtait 10 ms par recherche (les vecteurs ne tiennent plus
// dans le cache de SQLite) pour départager ces seules quasi-égalités.
//
// Sous le seuil (50 000 vecteurs par modèle par défaut), la recherche est
// exacte : on compare la requête à tous les vecteurs. 10 000 vecteurs en
// 1 536 dimensions prennent quelques millisecondes.
//
// Au-delà, un graphe HNSW prend le relais. Il est construit en arrière-plan
// par les processus qui durent (kb serve, kb mcp) ou par kb resync, puis
// enregistré dans kb.db (donc chiffré avec elle) pour que les processus
// suivants le relisent au lieu de le reconstruire. Pendant la construction, la
// recherche reste exacte. Les similarités sont toujours exactes : seul le
// rappel est approché (mesuré au-dessus de 99 % sur des vecteurs en grappes).
//
// L'index suit la table vectors de façon incrémentale : à chaque changement,
// seuls les vecteurs nouveaux ou modifiés sont relus, ajoutés au graphe, et
// les anciens sont marqués morts. Quand les morts dépassent le quart des
// vivants, l'index est compacté (et le graphe reconstruit).

// hnswMin est le nombre de vecteurs à partir duquel le graphe sert ; 0 le
// désactive. KB_HNSW_MIN le règle.
var hnswMin = envInt("KB_HNSW_MIN", 50000)

const (
	hnswEf         = 200 // candidats explorés par recherche : rappel@50 > 99 % en grappes
	graphSaveEvery = 10 * time.Minute
)

// Avec un filtre, le graphe doit contourner les nœuds refusés : son coût
// croît comme total / retenus, alors qu'une recherche exacte sur les seuls
// vecteurs retenus coûte retenus. Mesuré à 50 000 × 1 536, une recherche dans
// le graphe vaut environ 5 000 comparaisons exactes ; on choisit donc l'exact
// quand retenus² ≤ exactFilterFactor × total (à 50 000 : jusqu'à ~16 000
// retenus ; à un million : ~70 000).
var exactFilterFactor = 5000

// graphBuilds compte les constructions du graphe (pour les tests).
var graphBuilds atomic.Int32

func envInt(name string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil && v >= 0 {
		return v
	}
	return def
}

type vecIndex struct {
	mu         sync.Mutex
	model      string
	generation string
	d          *vecData
	epoch      int  // change à chaque remplacement de d, pour écarter une construction périmée
	background bool // construire le graphe en arrière-plan (processus qui durent)
	building   bool
	closed     bool
	dirty      bool // graphe modifié depuis le dernier enregistrement
	savedAt    time.Time
	buildWG    sync.WaitGroup
}

// vecData : un emplacement par vecteur, dans l'ordre des nœuds du graphe.
// Un emplacement mort reste en place (le graphe passe par lui) jusqu'à la
// compaction.
type vecData struct {
	dim     int
	ids     []string
	hashes  []string
	updated []int64
	meta    []vecMeta
	store   *quant.Store // codes int8 ; sans vecteur : disparu depuis l'enregistrement du graphe
	dead    []bool
	pos     map[string]int // emplacement vivant de chaque fiche
	live    int
	graph   *hnsw.Graph
}

type vecMeta struct {
	lang, product, tags string
	superseded          bool // mémoire remplacée (historique)
}

type scored struct {
	ID         string
	Similarity float32
}

type vecRow struct {
	id, hash string
	updated  int64
	meta     vecMeta
	vec      []float32
}

func newVecData(dim int) *vecData {
	return &vecData{dim: dim, store: quant.NewStore(dim), pos: map[string]int{}}
}

func (d *vecData) add(r vecRow) int {
	if r.vec != nil {
		if d.dim == 0 && d.store.Len() == 0 {
			d.dim = len(r.vec)
			d.store = quant.NewStore(d.dim)
		} else if len(r.vec) != d.dim {
			return -1 // autre dimension : vecteur ignoré
		}
	}
	i := len(d.ids)
	d.ids = append(d.ids, r.id)
	d.hashes = append(d.hashes, r.hash)
	d.updated = append(d.updated, r.updated)
	d.meta = append(d.meta, r.meta)
	d.store.Append(r.vec)
	d.dead = append(d.dead, r.vec == nil)
	if r.vec != nil {
		d.pos[r.id] = i
		d.live++
	}
	return i
}

func (d *vecData) kill(i int) {
	if d.dead[i] {
		return
	}
	d.dead[i] = true
	d.live--
	if d.pos[d.ids[i]] == i {
		delete(d.pos, d.ids[i])
	}
}

func (d *vecData) deadCount() int { return len(d.ids) - d.live }

// compacted renvoie les vecteurs vivants, sans graphe.
func (d *vecData) compacted() *vecData {
	n := newVecData(d.dim)
	for i := range d.ids {
		if !d.dead[i] {
			n.ids = append(n.ids, d.ids[i])
			n.hashes = append(n.hashes, d.hashes[i])
			n.updated = append(n.updated, d.updated[i])
			n.meta = append(n.meta, d.meta[i])
			n.store.AppendFrom(d.store, uint32(i))
			n.dead = append(n.dead, false)
			n.pos[d.ids[i]] = len(n.ids) - 1
			n.live++
		}
	}
	return n
}

// SetBackgroundIndex autorise la construction du graphe en arrière-plan. Les
// commandes ponctuelles (kb search) ne la lancent pas : elles finiraient
// avant elle.
func (s *Store) SetBackgroundIndex(on bool) {
	s.vec.mu.Lock()
	s.vec.background = on
	s.vec.mu.Unlock()
}

// refresh met l'index en mémoire à jour ; ix.mu doit être tenu.
func (s *Store) refresh(model string) error {
	ix := &s.vec
	var gen string
	if err := s.db.QueryRow(`SELECT gen FROM vector_gen WHERE id = 1`).Scan(&gen); err != nil {
		return err
	}
	switch {
	case ix.d == nil || model != ix.model:
		d, err := s.loadAll(model)
		if err != nil {
			return err
		}
		ix.d, ix.model, ix.dirty = d, model, false
		ix.epoch++
	case gen != ix.generation:
		if err := s.applyChanges(model); err != nil {
			return err
		}
	}
	ix.generation = gen
	d := ix.d
	if d.graph == nil && !ix.building && d.deadCount() > d.live/4 {
		ix.d = d.compacted()
		ix.epoch++
	}
	if ix.dirty && time.Since(ix.savedAt) > graphSaveEvery {
		s.saveGraphLocked()
	}
	if ix.background {
		s.maybeBuildLocked(false)
	}
	return nil
}

// loadAll lit tous les vecteurs du modèle et, s'il existe, le graphe
// enregistré ; les vecteurs absents du graphe y sont ajoutés.
func (s *Store) loadAll(model string) (*vecData, error) {
	rows, err := s.db.Query(`
		SELECT v.id, v.hash, v.updated, v.vec, d.lang, d.product, d.tags, d.superseded_by != '' FROM vectors v
		JOIN docs d ON d.id = v.id AND d.hash = v.hash
		WHERE v.model = ?`, model)
	if err != nil {
		return nil, err
	}
	byID := map[string]vecRow{}
	var order []string
	dim := 0
	for rows.Next() {
		var r vecRow
		var blob []byte
		if err := rows.Scan(&r.id, &r.hash, &r.updated, &blob, &r.meta.lang, &r.meta.product, &r.meta.tags, &r.meta.superseded); err != nil {
			rows.Close()
			return nil, err
		}
		r.vec = decodeVec(blob)
		if dim == 0 {
			dim = len(r.vec)
		}
		byID[r.id] = r
		order = append(order, r.id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Strings(order)

	d := newVecData(dim)
	if hnswMin > 0 && len(byID) >= hnswMin {
		if g, err := s.loadGraph(model, d, byID); err != nil {
			log.Printf("index HNSW enregistré périmé (%v) : il sera reconstruit", err)
			d = newVecData(dim)
		} else if g != nil {
			// Trop de vecteurs nouveaux ou disparus : mieux vaut reconstruire.
			missing := 0
			for _, id := range order {
				if _, in := d.pos[id]; !in {
					missing++
				}
			}
			if missing <= d.live/4 && d.deadCount() <= d.live/4 {
				d.graph = g
			} else {
				d = newVecData(dim)
			}
		}
	}
	for _, id := range order {
		if _, in := d.pos[id]; in {
			continue
		}
		if i := d.add(byID[id]); i >= 0 && d.graph != nil {
			d.graph.Add()
		}
	}
	return d, nil
}

// applyChanges relit la liste des vecteurs (sans les vecteurs eux-mêmes),
// marque morts ceux qui ont disparu ou changé, et ajoute les nouveaux.
func (s *Store) applyChanges(model string) error {
	ix := &s.vec
	d := ix.d
	rows, err := s.db.Query(`
		SELECT v.id, v.hash, v.updated, d.lang, d.product, d.tags, d.superseded_by != '' FROM vectors v
		JOIN docs d ON d.id = v.id AND d.hash = v.hash
		WHERE v.model = ?`, model)
	if err != nil {
		return err
	}
	seen := make([]bool, len(d.ids))
	var changed []vecRow
	for rows.Next() {
		var r vecRow
		if err := rows.Scan(&r.id, &r.hash, &r.updated, &r.meta.lang, &r.meta.product, &r.meta.tags, &r.meta.superseded); err != nil {
			rows.Close()
			return err
		}
		if i, ok := d.pos[r.id]; ok && d.hashes[i] == r.hash && d.updated[i] == r.updated {
			seen[i] = true
			d.meta[i] = r.meta
			continue
		}
		changed = append(changed, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range seen {
		if !seen[i] {
			d.kill(i)
		}
	}
	for _, r := range changed {
		var blob []byte
		err := s.db.QueryRow(`SELECT vec FROM vectors WHERE id = ? AND model = ?`, r.id, model).Scan(&blob)
		if errors.Is(err, sql.ErrNoRows) {
			continue // supprimé entre-temps
		} else if err != nil {
			return err
		}
		r.vec = decodeVec(blob)
		if i := d.add(r); i >= 0 && d.graph != nil {
			d.graph.Add()
			ix.dirty = true
		}
	}
	return nil
}

// maybeBuildLocked lance la construction du graphe s'il manque ou si trop de
// nœuds sont morts. wait : construire tout de suite, dans ce goroutine.
func (s *Store) maybeBuildLocked(wait bool) bool {
	ix := &s.vec
	d := ix.d
	if hnswMin == 0 || d == nil || d.live < hnswMin || ix.building {
		return false
	}
	if d.graph != nil && d.deadCount() <= d.live/4 {
		return false
	}
	snap := d.compacted()
	ix.building = true
	epoch, model := ix.epoch, ix.model
	run := func() {
		t0 := time.Now()
		graphBuilds.Add(1)
		g := hnsw.Build(snap.store, snap.store.Len(), hnsw.DefaultM, hnsw.DefaultEfConstruction, 0, nil)
		snap.graph = g
		ix.mu.Lock()
		ix.building = false
		if ix.closed || ix.epoch != epoch || ix.model != model {
			ix.mu.Unlock()
			return // l'index a été remplacé pendant la construction
		}
		ix.d, ix.dirty = snap, true
		ix.epoch++
		ix.generation = "" // la prochaine recherche rattrape ce qui a changé entre-temps
		log.Printf("index HNSW : %d vecteurs en %v", snap.live, time.Since(t0).Round(time.Second))
		s.saveGraphLocked()
		ix.mu.Unlock()
	}
	if wait {
		ix.mu.Unlock()
		run()
		ix.mu.Lock()
		return true
	}
	ix.buildWG.Add(1)
	go func() {
		defer ix.buildWG.Done()
		run()
	}()
	return true
}

// BuildVectorIndex construit le graphe tout de suite s'il en faut un : au-delà
// du seuil, sans graphe à jour. Renvoie le nombre de vecteurs indexés (0 :
// rien à faire).
func (s *Store) BuildVectorIndex(model string) (int, error) {
	ix := &s.vec
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if err := s.refresh(model); err != nil {
		return 0, err
	}
	if !s.maybeBuildLocked(true) {
		return 0, nil
	}
	if ix.d.graph == nil {
		return 0, nil
	}
	return ix.d.live, s.refresh(model)
}

// VectorIndexStats décrit l'index en mémoire.
type VectorIndexStats struct {
	Vectors int  `json:"vectors"`
	Graph   bool `json:"graph"`
	Dead    int  `json:"dead,omitempty"`
	Bytes   int  `json:"bytes"` // mémoire des vecteurs compressés
}

func (s *Store) VectorIndex(model string) (VectorIndexStats, error) {
	ix := &s.vec
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if err := s.refresh(model); err != nil {
		return VectorIndexStats{}, err
	}
	return VectorIndexStats{Vectors: ix.d.live, Graph: ix.d.graph != nil, Dead: ix.d.deadCount(), Bytes: ix.d.store.Bytes()}, nil
}

// Nearest renvoie les fiches les plus proches du vecteur q (similarité cosinus).
func (s *Store) Nearest(model string, q []float32, f Filter, limit int) ([]scored, error) {
	ix := &s.vec
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if err := s.refresh(model); err != nil {
		return nil, err
	}
	d := ix.d
	q = normalize(q)
	if len(q) != d.dim || d.live == 0 || limit <= 0 {
		return nil, nil
	}
	filtered := f.Lang != "" || f.Product != "" || f.Tag != "" || f.Kind != ""
	accept := func(i int) bool {
		if d.dead[i] || d.meta[i].superseded && !f.History {
			return false
		}
		if !filtered {
			return true
		}
		m := d.meta[i]
		return !(f.Lang != "" && m.lang != f.Lang || f.Product != "" && m.product != f.Product ||
			f.Tag != "" && !strings.Contains(", "+m.tags+", ", ", "+f.Tag+", ") ||
			f.Kind != "" && kindOf(d.ids[i]) != f.Kind)
	}
	qq := d.store.Query(q)

	if d.graph != nil && d.live >= hnswMin {
		ef := max(hnswEf, limit)
		matches := d.live
		if filtered {
			matches = 0
			for i := range d.ids {
				if accept(i) {
					matches++
				}
			}
			// Le graphe parcourt environ ef / part retenue nœuds pour en
			// trouver ef qui passent le filtre.
			ef = min(ef*d.live/max(matches, 1), d.live)
		}
		if matches*matches > exactFilterFactor*d.live {
			var out []scored
			for _, r := range d.graph.Search(qq.Sim, limit, ef, func(i uint32) bool { return accept(int(i)) }) {
				out = append(out, scored{d.ids[r.ID], r.Similarity})
			}
			return out, nil
		}
	}
	return topSlots(d, qq, accept, limit), nil
}

// topSlots compare la requête à tous les codes (recherche exacte sur les
// codes) et garde les k meilleurs, du plus proche au plus lointain.
func topSlots(d *vecData, q *quant.Query, accept func(int) bool, k int) []scored {
	h := make(slotHeap, 0, k+1)
	for i := range d.ids {
		if !accept(i) {
			continue
		}
		sim := q.Sim(uint32(i))
		if len(h) < k {
			h.push(slotScore{i, sim})
		} else if sim > h[0].sim {
			h[0] = slotScore{i, sim}
			h.down(0)
		}
	}
	out := make([]scored, len(h))
	for i, x := range h {
		out[i] = scored{d.ids[x.slot], x.sim}
	}
	sort.Slice(out, func(a, b int) bool {
		if out[a].Similarity != out[b].Similarity {
			return out[a].Similarity > out[b].Similarity
		}
		return out[a].ID < out[b].ID
	})
	return out
}

type slotScore struct {
	slot int
	sim  float32
}

// slotHeap : le moins bon en tête.
type slotHeap []slotScore

func (h *slotHeap) push(x slotScore) {
	*h = append(*h, x)
	a := *h
	for i := len(a) - 1; i > 0; {
		p := (i - 1) / 2
		if a[p].sim <= a[i].sim {
			break
		}
		a[p], a[i] = a[i], a[p]
		i = p
	}
}

func (h slotHeap) down(i int) {
	for {
		l, r, m := 2*i+1, 2*i+2, i
		if l < len(h) && h[l].sim < h[m].sim {
			m = l
		}
		if r < len(h) && h[r].sim < h[m].sim {
			m = r
		}
		if m == i {
			return
		}
		h[i], h[m] = h[m], h[i]
		i = m
	}
}

// docVectors renvoie les vecteurs float32 des fiches (mémoires exclues), lus
// dans kb.db : l'analyse a besoin de la pleine précision.
func (s *Store) docVectors(model string) (map[string][]float32, error) {
	rows, err := s.db.Query(`
		SELECT v.id, v.vec FROM vectors v
		JOIN docs d ON d.id = v.id AND d.hash = v.hash
		WHERE v.model = ?`, model)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]float32{}
	for rows.Next() {
		var id string
		var blob []byte
		if err := rows.Scan(&id, &blob); err != nil {
			return nil, err
		}
		if kindOf(id) == KindDoc {
			out[id] = normalize(decodeVec(blob))
		}
	}
	return out, rows.Err()
}

// Enregistrement du graphe : la liste des nœuds (identifiant et empreinte de
// la fiche, pour reconnaître un vecteur qui a changé) puis le graphe.
//
//	"KBG" 1 | n | n × (id, hash) en chaînes préfixées par leur longueur | graphe

const graphMagic = "KBG\x01"

// saveGraphLocked enregistre le graphe ; ix.mu doit être tenu.
func (s *Store) saveGraphLocked() {
	ix := &s.vec
	d := ix.d
	if d == nil || d.graph == nil {
		return
	}
	b := []byte(graphMagic)
	b = binary.AppendUvarint(b, uint64(len(d.ids)))
	for i := range d.ids {
		id, hash := d.ids[i], d.hashes[i]
		if !d.store.Has(uint32(i)) || d.dead[i] {
			id, hash = "", "" // nœud mort : au rechargement, il n'aura pas de vecteur
		}
		b = binary.AppendUvarint(b, uint64(len(id)))
		b = append(b, id...)
		b = binary.AppendUvarint(b, uint64(len(hash)))
		b = append(b, hash...)
	}
	b = append(b, d.graph.MarshalBinary()...)
	_, err := s.db.Exec(`INSERT INTO vector_graphs (model, updated, data) VALUES (?, ?, ?)
		ON CONFLICT(model) DO UPDATE SET updated = excluded.updated, data = excluded.data`,
		ix.model, time.Now().UnixNano(), b)
	if err != nil {
		log.Printf("enregistrement de l'index HNSW : %v", err)
		return
	}
	ix.dirty, ix.savedAt = false, time.Now()
}

// loadGraph relit le graphe enregistré pour model et range ses nœuds dans d,
// dans l'ordre : un nœud dont le vecteur a disparu ou changé y entre sans
// vecteur (mort). nil, nil : pas de graphe enregistré.
func (s *Store) loadGraph(model string, d *vecData, byID map[string]vecRow) (*hnsw.Graph, error) {
	var data []byte
	err := s.db.QueryRow(`SELECT data FROM vector_graphs WHERE model = ?`, model).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(string(data[:min(len(data), len(graphMagic))]), graphMagic) {
		return nil, errors.New("format inconnu")
	}
	b := data[len(graphMagic):]
	next := func() (string, bool) {
		n, k := binary.Uvarint(b)
		if k <= 0 || uint64(len(b)-k) < n {
			return "", false
		}
		v := string(b[k : k+int(n)])
		b = b[k+int(n):]
		return v, true
	}
	n, k := binary.Uvarint(b)
	if k <= 0 || n > uint64(len(b)) {
		return nil, errors.New("en-tête illisible")
	}
	b = b[k:]
	for i := uint64(0); i < n; i++ {
		id, ok1 := next()
		hash, ok2 := next()
		if !ok1 || !ok2 {
			return nil, errors.New("liste des nœuds illisible")
		}
		r := vecRow{id: id, hash: hash}
		if cur, ok := byID[id]; ok && id != "" && cur.hash == hash {
			if _, dup := d.pos[id]; !dup {
				r = cur
			}
		}
		if d.add(r) < 0 {
			return nil, errors.New("dimension différente")
		}
	}
	g, err := hnsw.UnmarshalGraph(b, d.store, int(n))
	if err != nil {
		return nil, err
	}
	if !g.Healthy() {
		return nil, errors.New("point d'entrée disparu")
	}
	return g, nil
}

// flushVectors enregistre le graphe s'il a changé ; appelé à la fermeture.
// Une construction en cours est abandonnée : elle reprendra au prochain
// lancement.
func (s *Store) flushVectors() {
	ix := &s.vec
	ix.mu.Lock()
	if ix.dirty {
		s.saveGraphLocked()
	}
	ix.closed = true
	ix.mu.Unlock()
}
