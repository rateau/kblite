// Package hnsw est un index de plus proches voisins approché (Hierarchical
// Navigable Small World, Malkov et Yashunin 2016) pour des vecteurs comparés
// par similarité (produit scalaire de vecteurs normalisés, en pratique).
//
// Le graphe ne contient que les liens : les vecteurs restent dans un Space
// fourni par l'appelant (float32 avec Vectors, int8 avec quant.Store), qui
// donne la similarité entre deux nœuds. Le nœud i du graphe est le vecteur i
// du Space.
package hnsw

import (
	"math"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
)

// Paramètres par défaut : 16 voisins par niveau (32 au niveau 0) et 100
// candidats à la construction. Mesuré sur des vecteurs en grappes, passer à
// 200 candidats double le temps de construction sans gain de rappel visible.
const (
	DefaultM              = 16
	DefaultEfConstruction = 100
)

// Space donne accès aux vecteurs des nœuds. Le vecteur d'un nœud ne doit plus
// changer une fois le nœud ajouté ; Has faux marque un nœud sans vecteur
// (disparu depuis l'enregistrement du graphe), que les parcours contournent.
type Space interface {
	Has(i uint32) bool
	Sim(i, j uint32) float32
}

// Un Space peut fournir une fonction de similarité optimisée pour comparer
// un nœud à beaucoup d'autres (l'insertion fait des centaines de comparaisons
// depuis le même nœud).
type nodeScorer interface {
	Scorer(i uint32) func(j uint32) float32
}

// Vectors est un Space de vecteurs float32 (nil : pas de vecteur).
type Vectors [][]float32

func (v Vectors) Has(i uint32) bool       { return v[i] != nil }
func (v Vectors) Sim(i, j uint32) float32 { return dot(v[i], v[j]) }

// Query renvoie la similarité de q à chaque nœud, pour Search.
func (v Vectors) Query(q []float32) func(uint32) float32 {
	return func(j uint32) float32 { return dot(q, v[j]) }
}

type Graph struct {
	space      Space
	m, m0, efc int
	ml         float64
	seed       uint64

	mu       sync.RWMutex // entry et maxLevel
	entry    int32        // -1 : graphe vide
	maxLevel int

	nodes []*node
	pool  sync.Pool // *searcher
}

type node struct {
	mu    sync.Mutex
	links [][]uint32 // un tableau de voisins par niveau
}

type Result struct {
	ID         uint32
	Similarity float32
}

// New crée un graphe vide sur space.
func New(space Space, m, efConstruction int) *Graph {
	if m < 2 {
		m = DefaultM
	}
	if efConstruction < m {
		efConstruction = DefaultEfConstruction
	}
	return &Graph{space: space, m: m, m0: 2 * m, efc: efConstruction, ml: 1 / math.Log(float64(m)), seed: 0x6b626c697465, entry: -1}
}

func (g *Graph) Len() int { return len(g.nodes) }

// level tire le niveau d'un nœud de façon déterministe à partir de son numéro :
// deux constructions sur les mêmes vecteurs donnent le même graphe à l'ordre
// d'insertion près.
func (g *Graph) level(i uint32) int {
	x := g.seed ^ uint64(i)*0x9e3779b97f4a7c15
	x ^= x >> 30
	x *= 0xbf58476d1ce4e5b9
	x ^= x >> 27
	x *= 0x94d049bb133111eb
	x ^= x >> 31
	u := (float64(x>>11) + 0.5) / (1 << 53)
	l := int(-math.Log(u) * g.ml)
	if l > 30 {
		l = 30
	}
	return l
}

func (g *Graph) newNode(i uint32) *node {
	l := g.level(i)
	n := &node{links: make([][]uint32, l+1)}
	for j := range n.links {
		c := g.m
		if j == 0 {
			c = g.m0
		}
		n.links[j] = make([]uint32, 0, c+1)
	}
	return n
}

// Add insère le nœud suivant, dont le vecteur doit déjà être dans le Space,
// et renvoie son numéro (le nombre de nœuds avant l'appel). Add n'est pas sûr
// en concurrence avec Add ou Search : c'est à l'appelant de sérialiser.
// Build, lui, insère en parallèle.
func (g *Graph) Add() uint32 {
	i := uint32(len(g.nodes))
	g.nodes = append(g.nodes, g.newNode(i))
	s := g.getSearcher()
	g.insert(i, s)
	g.pool.Put(s)
	return i
}

// Build construit en parallèle un graphe sur les n premiers nœuds de space
// (workers <= 0 : un par cœur). Le résultat est de même qualité qu'avec Add,
// sans être identique bit à bit (l'ordre des insertions concurrentes varie).
func Build(space Space, n, m, efConstruction, workers int, progress func(done int)) *Graph {
	g := New(space, m, efConstruction)
	g.nodes = make([]*node, n)
	for i := range g.nodes {
		g.nodes[i] = g.newNode(uint32(i))
	}
	if n == 0 {
		return g
	}
	if workers <= 0 {
		workers = runtime.GOMAXPROCS(0)
	}
	g.insert(0, g.getSearcher())
	var next, done atomic.Int64
	next.Store(1)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := g.getSearcher()
			defer g.pool.Put(s)
			for {
				i := next.Add(1) - 1
				if i >= int64(n) {
					return
				}
				g.insert(uint32(i), s)
				if d := done.Add(1); progress != nil && d%10000 == 0 {
					progress(int(d))
				}
			}
		}()
	}
	wg.Wait()
	return g
}

// insert relie le nœud i, déjà présent dans g.nodes, au reste du graphe.
func (g *Graph) insert(i uint32, s *searcher) {
	n := g.nodes[i]
	if !g.space.Has(i) {
		return
	}
	level := len(n.links) - 1

	g.mu.RLock()
	ep, top := g.entry, g.maxLevel
	g.mu.RUnlock()
	if ep < 0 {
		g.mu.Lock()
		if g.entry < 0 {
			g.entry, g.maxLevel = int32(i), level
			g.mu.Unlock()
			return
		}
		ep, top = g.entry, g.maxLevel
		g.mu.Unlock()
	}

	q := func(j uint32) float32 { return g.space.Sim(i, j) }
	if ns, ok := g.space.(nodeScorer); ok {
		q = ns.Scorer(i)
	}
	cur := uint32(ep)
	curSim := q(cur)
	for l := top; l > level; l-- {
		cur, curSim = g.greedy(q, cur, curSim, l)
	}
	eps := []Result{{cur, curSim}}
	for l := min(level, top); l >= 0; l-- {
		cands := s.searchLayer(g, q, eps, g.efc, l, nil)
		cands = slicesDeleteID(cands, i)
		maxN := g.m
		if l == 0 {
			maxN = g.m0
		}
		chosen := g.selectNeighbors(cands, g.m)
		n.mu.Lock()
		for _, c := range chosen {
			n.links[l] = append(n.links[l], c.ID)
		}
		n.mu.Unlock()
		for _, c := range chosen {
			g.link(c.ID, i, l, maxN)
		}
		eps = cands
	}

	if level > top {
		g.mu.Lock()
		if level > g.maxLevel {
			g.entry, g.maxLevel = int32(i), level
		}
		g.mu.Unlock()
	}
}

// link ajoute to aux voisins de from au niveau l, et élague si la liste déborde.
func (g *Graph) link(from, to uint32, l, maxN int) {
	f := g.nodes[from]
	f.mu.Lock()
	defer f.mu.Unlock()
	if l >= len(f.links) {
		return
	}
	f.links[l] = append(f.links[l], to)
	if len(f.links[l]) <= maxN {
		return
	}
	cands := make([]Result, 0, len(f.links[l]))
	for _, id := range f.links[l] {
		if g.space.Has(id) {
			cands = append(cands, Result{id, g.space.Sim(from, id)})
		}
	}
	sort.Slice(cands, func(a, b int) bool { return cands[a].Similarity > cands[b].Similarity })
	kept := g.selectNeighbors(cands, maxN)
	f.links[l] = f.links[l][:0]
	for _, c := range kept {
		f.links[l] = append(f.links[l], c.ID)
	}
}

// selectNeighbors est l'heuristique de l'article (algorithme 4) : un candidat
// n'est retenu que s'il est plus proche de la cible que de tous les voisins
// déjà retenus. Le graphe garde ainsi des liens dans toutes les directions au
// lieu de s'agglutiner dans une grappe. cands est trié du plus proche au plus
// lointain.
func (g *Graph) selectNeighbors(cands []Result, m int) []Result {
	if len(cands) <= m {
		return cands
	}
	out := make([]Result, 0, m)
	for _, c := range cands {
		good := true
		for _, r := range out {
			if g.space.Sim(c.ID, r.ID) > c.Similarity {
				good = false
				break
			}
		}
		if good {
			out = append(out, c)
			if len(out) == m {
				break
			}
		}
	}
	return out
}

// greedy descend vers le voisin le plus proche tant qu'il y en a un meilleur.
func (g *Graph) greedy(q func(uint32) float32, cur uint32, curSim float32, l int) (uint32, float32) {
	var buf []uint32
	for changed := true; changed; {
		changed = false
		buf = g.neighbors(cur, l, buf[:0])
		for _, nb := range buf {
			if !g.space.Has(nb) {
				continue
			}
			if s := q(nb); s > curSim {
				cur, curSim, changed = nb, s, true
			}
		}
	}
	return cur, curSim
}

func (g *Graph) neighbors(i uint32, l int, buf []uint32) []uint32 {
	n := g.nodes[i]
	n.mu.Lock()
	if l < len(n.links) {
		buf = append(buf, n.links[l]...)
	}
	n.mu.Unlock()
	return buf
}

// Search renvoie les k nœuds les plus proches de la requête parmi ceux
// qu'accept retient (nil : tous), du plus proche au plus lointain. q donne la
// similarité de la requête à un nœud (Vectors.Query, quant.Store.Query). ef règle le
// compromis : plus il est grand, meilleur est le rappel et plus la recherche
// est lente. Le filtre est appliqué pendant le parcours : les nœuds refusés
// servent de passage mais ne sont jamais renvoyés. Pour un filtre très
// sélectif, une recherche exacte sur les nœuds retenus est plus rapide.
func (g *Graph) Search(q func(uint32) float32, k, ef int, accept func(uint32) bool) []Result {
	g.mu.RLock()
	ep, top := g.entry, g.maxLevel
	g.mu.RUnlock()
	if ep < 0 || !g.space.Has(uint32(ep)) {
		return nil
	}
	if ef < k {
		ef = k
	}
	cur := uint32(ep)
	curSim := q(cur)
	for l := top; l > 0; l-- {
		cur, curSim = g.greedy(q, cur, curSim, l)
	}
	s := g.getSearcher()
	defer g.pool.Put(s)
	res := s.searchLayer(g, q, []Result{{cur, curSim}}, ef, 0, accept)
	if len(res) > k {
		res = res[:k]
	}
	return res
}

func (g *Graph) getSearcher() *searcher {
	if s, ok := g.pool.Get().(*searcher); ok {
		return s
	}
	return &searcher{}
}

// searcher garde les tampons d'une recherche pour éviter les allocations.
type searcher struct {
	marks []uint32 // marks[i] == stamp : nœud déjà vu
	stamp uint32
	cand  maxHeap
	res   minHeap
	buf   []uint32
}

func (s *searcher) reset(n int) {
	if len(s.marks) < n {
		s.marks = make([]uint32, n+n/4)
		s.stamp = 0
	}
	s.stamp++
	if s.stamp == 0 {
		clear(s.marks)
		s.stamp = 1
	}
}

// searchLayer est l'algorithme 2 de l'article, avec un filtre facultatif.
// Résultat trié du plus proche au plus lointain, alloué à neuf.
func (s *searcher) searchLayer(g *Graph, q func(uint32) float32, eps []Result, ef, l int, accept func(uint32) bool) []Result {
	s.reset(len(g.nodes))
	s.cand = s.cand[:0]
	s.res = s.res[:0]
	for _, e := range eps {
		if s.marks[e.ID] == s.stamp {
			continue
		}
		s.marks[e.ID] = s.stamp
		s.cand.push(e)
		if accept == nil || accept(e.ID) {
			s.res.push(e)
		}
	}
	for len(s.res) > ef {
		s.res.pop()
	}
	for len(s.cand) > 0 {
		c := s.cand.pop()
		if len(s.res) >= ef && c.Similarity < s.res[0].Similarity {
			break
		}
		s.buf = g.neighbors(c.ID, l, s.buf[:0])
		for _, nb := range s.buf {
			if s.marks[nb] == s.stamp {
				continue
			}
			s.marks[nb] = s.stamp
			if !g.space.Has(nb) {
				continue
			}
			sim := q(nb)
			if len(s.res) < ef || sim > s.res[0].Similarity {
				s.cand.push(Result{nb, sim})
				if accept == nil || accept(nb) {
					s.res.push(Result{nb, sim})
					if len(s.res) > ef {
						s.res.pop()
					}
				}
			}
		}
	}
	out := make([]Result, len(s.res))
	for i := len(out) - 1; i >= 0; i-- {
		out[i] = s.res.pop()
	}
	return out
}

func slicesDeleteID(rs []Result, id uint32) []Result {
	out := rs[:0]
	for _, r := range rs {
		if r.ID != id {
			out = append(out, r)
		}
	}
	return out
}

// Healthy dit si le point d'entrée a un vecteur : un graphe rechargé dont
// l'entrée a disparu doit être reconstruit.
func (g *Graph) Healthy() bool {
	return g.entry >= 0 && int(g.entry) < len(g.nodes) && g.space.Has(uint32(g.entry))
}

// Dot est le produit scalaire de deux vecteurs de même longueur.
func Dot(a, b []float32) float32 { return dot(a, b) }

func dot(a, b []float32) float32 {
	b = b[:len(a)]
	var s0, s1, s2, s3 float32
	i := 0
	for ; i+8 <= len(a); i += 8 {
		s0 += a[i]*b[i] + a[i+4]*b[i+4]
		s1 += a[i+1]*b[i+1] + a[i+5]*b[i+5]
		s2 += a[i+2]*b[i+2] + a[i+6]*b[i+6]
		s3 += a[i+3]*b[i+3] + a[i+7]*b[i+7]
	}
	for ; i < len(a); i++ {
		s0 += a[i] * b[i]
	}
	return s0 + s1 + s2 + s3
}

// maxHeap : le plus proche en tête (candidats à explorer).
type maxHeap []Result

func (h *maxHeap) push(r Result) {
	*h = append(*h, r)
	a := *h
	for i := len(a) - 1; i > 0; {
		p := (i - 1) / 2
		if a[p].Similarity >= a[i].Similarity {
			break
		}
		a[p], a[i] = a[i], a[p]
		i = p
	}
}

func (h *maxHeap) pop() Result {
	a := *h
	top := a[0]
	n := len(a) - 1
	a[0] = a[n]
	a = a[:n]
	for i := 0; ; {
		l, r, m := 2*i+1, 2*i+2, i
		if l < n && a[l].Similarity > a[m].Similarity {
			m = l
		}
		if r < n && a[r].Similarity > a[m].Similarity {
			m = r
		}
		if m == i {
			break
		}
		a[i], a[m] = a[m], a[i]
		i = m
	}
	*h = a
	return top
}

// minHeap : le plus lointain en tête (résultats, pour évincer le pire).
type minHeap []Result

func (h *minHeap) push(r Result) {
	*h = append(*h, r)
	a := *h
	for i := len(a) - 1; i > 0; {
		p := (i - 1) / 2
		if a[p].Similarity <= a[i].Similarity {
			break
		}
		a[p], a[i] = a[i], a[p]
		i = p
	}
}

func (h *minHeap) pop() Result {
	a := *h
	top := a[0]
	n := len(a) - 1
	a[0] = a[n]
	a = a[:n]
	for i := 0; ; {
		l, r, m := 2*i+1, 2*i+2, i
		if l < n && a[l].Similarity < a[m].Similarity {
			m = l
		}
		if r < n && a[r].Similarity < a[m].Similarity {
			m = r
		}
		if m == i {
			break
		}
		a[i], a[m] = a[m], a[i]
		i = m
	}
	*h = a
	return top
}
