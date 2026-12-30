package kb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"math/rand"
	"sort"
	"strings"
	"time"
)

// L'analyse range les fiches en sujets (deux niveaux), mesure la demande de
// chaque sujet à partir des recherches enregistrées, et repère les trous :
// recherches sans bonne réponse, questions de l'agent restées sans réponse,
// sujets très demandés mais mal couverts.
//
// Stratégie unique de regroupement, déterministe :
//
//  1. Si un modèle d'embeddings est configuré, qu'au moins 4 fiches ont un
//     vecteur et qu'elles couvrent au moins 90 % des fiches publiées, les
//     sujets sont des groupes par le sens (k-means, ids triés, graines fixes).
//  2. Sinon, chaque fiche est rangée sous son premier tag.
//
// Un même passage n'utilise jamais les deux méthodes. Mode vaut "sens" ou
// "tags" ; ModeWhy explique laquelle s'applique et pourquoi. Le résultat est
// un instantané rangé dans l'index : comme le reste de kb.db, il se recalcule,
// et les fichiers Markdown ne sont jamais réécrits.

const analysisWindowDays = 30

type Topic struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Docs       []string `json:"docs"`       // fiches du sujet, sous-sujets compris
	Demand     int      `json:"demand"`     // recherches rattachées sur la fenêtre
	Unanswered int      `json:"unanswered"` // dont sans bonne réponse
	Children   []*Topic `json:"children,omitempty"`

	centroid []float32
}

type Gap struct {
	Key       string   `json:"key"`
	Kind      string   `json:"kind"` // search | question | topic
	Label     string   `json:"label"`
	Count     int      `json:"count"`
	Examples  []string `json:"examples,omitempty"`
	TopicID   string   `json:"topic_id,omitempty"`
	TopicName string   `json:"topic_name,omitempty"`
	Ref       string   `json:"ref,omitempty"` // proposition (question) ou sujet concerné
	Last      string   `json:"last,omitempty"`
}

type Analysis struct {
	ComputedAt   string   `json:"computed_at"`
	Mode         string   `json:"mode"`     // "sens" ou "tags"
	ModeWhy      string   `json:"mode_why"` // pourquoi cette stratégie, en une phrase
	WindowDays   int      `json:"window_days"`
	Docs         int      `json:"docs"`
	Queries      int      `json:"queries"`
	Unclassified int      `json:"unclassified"` // recherches rattachées à aucun sujet
	Topics       []*Topic `json:"topics"`
	Gaps         []Gap    `json:"gaps"`
}

var ErrBusy = errors.New("une analyse est déjà en cours")

// Analyze recalcule les sujets, la demande et les trous, et range le résultat.
func (k *KB) Analyze(ctx context.Context) (*Analysis, error) {
	if !k.anaMu.TryLock() {
		return nil, ErrBusy
	}
	defer k.anaMu.Unlock()

	if err := k.Store.purgeQueries(k.Cfg.Analysis.RetentionDays); err != nil {
		return nil, err
	}
	if k.Embedder != nil {
		missing, err := k.Store.MissingVectors(k.Embedder.Model, 1)
		if err != nil {
			return nil, err
		}
		if len(missing) > 0 {
			if _, err := k.SyncVectors(ctx); err != nil {
				log.Printf("analyse : vecteurs incomplets : %v", err)
			}
		}
	}
	docs, err := k.Store.List(Filter{Kind: KindDoc})
	if err != nil {
		return nil, err
	}
	a := &Analysis{
		ComputedAt: time.Now().UTC().Format(time.RFC3339),
		WindowDays: analysisWindowDays, Docs: len(docs), Topics: []*Topic{}, Gaps: []Gap{},
	}

	titles := map[string]string{}
	tags := map[string][]string{}
	for _, d := range docs {
		titles[d.ID], tags[d.ID] = d.Title, d.Tags
	}
	var vecs map[string][]float32
	if k.Embedder != nil {
		if vecs, err = k.docVectorsCached(); err != nil {
			return nil, err
		}
	}

	// 1. Sujets : une seule stratégie, documentée ci-dessus.
	if k.Embedder != nil && len(vecs) >= 4 && len(vecs)*10 >= len(docs)*9 {
		a.Mode = "sens"
		a.ModeWhy = "regroupés par le sens : au moins 4 fiches ont un vecteur et elles couvrent au moins 90 % des fiches"
		a.Topics = k.topicsBySense(ctx, vecs, titles, tags)
	} else {
		a.Mode = "tags"
		switch {
		case k.Embedder == nil:
			a.ModeWhy = "regroupés par tag : aucun modèle d'embeddings n'est configuré"
		case len(docs) == 0:
			a.ModeWhy = "regroupés par tag : aucune fiche à classer"
		case len(vecs) < 4:
			a.ModeWhy = fmt.Sprintf("regroupés par tag : moins de 4 fiches vectorisées (%d/%d)", len(vecs), len(docs))
		default:
			a.ModeWhy = fmt.Sprintf("regroupés par tag : vecteurs incomplets (%d/%d fiches)", len(vecs), len(docs))
		}
		vecs = nil
		a.Topics = topicsByTags(docs)
	}
	leafOf := map[string]*Topic{}
	var leaves []*Topic
	for _, t := range a.Topics {
		if len(t.Children) == 0 {
			leaves = append(leaves, t)
		}
		leaves = append(leaves, t.Children...)
	}
	for _, l := range leaves {
		for _, id := range l.Docs {
			leafOf[id] = l
		}
	}

	// 2. Demande : chaque recherche récente est rattachée à un sujet, et jugée
	// avec ou sans bonne réponse.
	queries, err := k.recentQueriesWithVectors(ctx, vecs != nil)
	if err != nil {
		return nil, err
	}
	a.Queries = len(queries)
	threshold := float32(k.Cfg.Analysis.GapThreshold)
	type unanswered struct {
		q    loggedQuery
		leaf *Topic
	}
	var missed []unanswered
	for _, q := range queries {
		var leaf *Topic
		answered := q.Hits > 0
		if vecs != nil && q.Vec != nil {
			answered = bestSimilarity(q.Vec, vecs) >= threshold
			leaf = nearestTopic(q.Vec, leaves)
		} else if l, ok := leafOf[q.TopID]; ok && answered {
			leaf = l
		}
		if leaf == nil {
			a.Unclassified++
		} else {
			leaf.Demand++
			if !answered {
				leaf.Unanswered++
			}
		}
		if !answered {
			missed = append(missed, unanswered{q, leaf})
		}
	}
	for _, t := range a.Topics {
		for _, c := range t.Children {
			t.Demand += c.Demand
			t.Unanswered += c.Unanswered
		}
	}

	// 3. Trous.
	dismissed := k.Store.dismissedGaps()
	type cluster struct {
		seed   []float32
		key    string
		texts  map[string]int
		order  []string
		count  int
		last   time.Time
		topics map[*Topic]int
	}
	var clusters []*cluster
	for i := len(missed) - 1; i >= 0; i-- { // les plus récentes d'abord
		m := missed[i]
		norm := normalizeQuery(m.q.Q)
		var c *cluster
		for _, x := range clusters {
			if m.q.Vec != nil && x.seed != nil && dot(m.q.Vec, x.seed) >= 0.85 || x.key == norm {
				c = x
				break
			}
		}
		if c == nil {
			c = &cluster{seed: m.q.Vec, key: norm, texts: map[string]int{}, topics: map[*Topic]int{}, last: m.q.At}
			clusters = append(clusters, c)
		}
		if c.texts[m.q.Q] == 0 {
			c.order = append(c.order, m.q.Q)
		}
		c.texts[m.q.Q]++
		c.count++
		if m.leaf != nil {
			c.topics[m.leaf]++
		}
	}
	for _, c := range clusters {
		label := c.order[0]
		for _, t := range c.order {
			if c.texts[t] > c.texts[label] {
				label = t
			}
		}
		g := Gap{Key: "search:" + normalizeQuery(label), Kind: "search", Label: label, Count: c.count,
			Last: c.last.UTC().Format(time.RFC3339)}
		if dismissed[g.Key] {
			continue
		}
		for _, t := range c.order {
			if t != label && len(g.Examples) < 4 {
				g.Examples = append(g.Examples, t)
			}
		}
		var best *Topic
		for t, n := range c.topics {
			if best == nil || n > c.topics[best] {
				best = t
			}
		}
		if best != nil {
			g.TopicID, g.TopicName = best.ID, best.Name
		}
		a.Gaps = append(a.Gaps, g)
	}

	if items, err := k.Inbox(); err == nil {
		limit := time.Now().AddDate(0, 0, -7)
		for _, it := range items {
			created, _ := time.Parse(time.RFC3339, it.Created)
			if it.Kind != KindQuestion || created.After(limit) {
				continue
			}
			g := Gap{Key: "question:" + it.ID, Kind: "question", Label: it.Doc.Title, Count: 1, Ref: it.ID, Last: it.Created}
			if !dismissed[g.Key] {
				a.Gaps = append(a.Gaps, g)
			}
		}
	}

	for _, l := range leaves {
		if l.Demand >= 5 && float64(l.Unanswered) >= 0.4*float64(l.Demand) {
			g := Gap{Key: "topic:" + normalizeQuery(l.Name), Kind: "topic", Label: l.Name, Count: l.Unanswered,
				TopicID: l.ID, TopicName: l.Name, Ref: l.ID}
			if !dismissed[g.Key] {
				a.Gaps = append(a.Gaps, g)
			}
		}
	}
	sort.SliceStable(a.Gaps, func(i, j int) bool {
		if a.Gaps[i].Count != a.Gaps[j].Count {
			return a.Gaps[i].Count > a.Gaps[j].Count
		}
		return a.Gaps[i].Last > a.Gaps[j].Last
	})
	if len(a.Gaps) > 50 {
		a.Gaps = a.Gaps[:50]
	}

	sortTopics(a.Topics)
	if err := k.saveAnalysis(a); err != nil {
		return nil, err
	}
	return a, nil
}

// LoadAnalysis renvoie la dernière analyse, ou nil s'il n'y en a pas encore.
func (k *KB) LoadAnalysis() (*Analysis, error) {
	raw, ok := k.Store.getMeta("analysis")
	if !ok {
		return nil, nil
	}
	var a Analysis
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		return nil, err
	}
	return &a, nil
}

func (k *KB) saveAnalysis(a *Analysis) error {
	b, err := json.Marshal(a)
	if err != nil {
		return err
	}
	return k.Store.setMeta("analysis", string(b))
}

// DismissGap écarte un trou : il ne réapparaîtra plus, même après une
// nouvelle analyse.
func (k *KB) DismissGap(key string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return fmt.Errorf("%w : clé de trou vide", ErrInvalid)
	}
	if _, err := k.Store.db.Exec(`INSERT INTO dismissed_gaps (key, at) VALUES (?, ?) ON CONFLICT(key) DO NOTHING`,
		key, time.Now().Unix()); err != nil {
		return err
	}
	a, err := k.LoadAnalysis()
	if err != nil || a == nil {
		return err
	}
	kept := a.Gaps[:0]
	for _, g := range a.Gaps {
		if g.Key != key {
			kept = append(kept, g)
		}
	}
	a.Gaps = kept
	return k.saveAnalysis(a)
}

// docVectorsCached returns published-doc vectors, reusing the last load while
// the vector table generation is unchanged. Analyze must not re-read blobs
// or call the embedder when every fiche is already stored.
func (k *KB) docVectorsCached() (map[string][]float32, error) {
	if k.Embedder == nil {
		return nil, nil
	}
	var gen int
	if err := k.Store.db.QueryRow(`SELECT gen FROM vector_gen WHERE id = 1`).Scan(&gen); err != nil {
		return nil, err
	}
	k.docVecMu.Lock()
	defer k.docVecMu.Unlock()
	if k.docVecs != nil && k.docVecGen == gen && k.docVecModel == k.Embedder.Model {
		return k.docVecs, nil
	}
	vecs, err := k.Store.docVectors(k.Embedder.Model)
	if err != nil {
		return nil, err
	}
	k.docVecs, k.docVecGen, k.docVecModel = vecs, gen, k.Embedder.Model
	return vecs, nil
}

// recentQueriesWithVectors charge les recherches de la fenêtre et calcule, si
// besoin, les vecteurs qui manquent (2 000 au plus par analyse).
func (k *KB) recentQueriesWithVectors(ctx context.Context, withVectors bool) ([]loggedQuery, error) {
	model := ""
	if withVectors {
		model = k.Embedder.Model
	}
	qs, err := k.Store.recentQueries(time.Now().AddDate(0, 0, -analysisWindowDays), model)
	if err != nil || !withVectors {
		return qs, err
	}
	var idx []int
	for i := range qs {
		if qs[i].Vec == nil && len(idx) < 2000 {
			idx = append(idx, i)
		}
	}
	for start := 0; start < len(idx); start += 32 {
		batch := idx[start:min(start+32, len(idx))]
		texts := make([]string, len(batch))
		ids := make([]int64, len(batch))
		for j, i := range batch {
			texts[j], ids[j] = qs[i].Q, qs[i].ID
		}
		vecs, err := k.Embedder.Embed(ctx, texts)
		if err != nil {
			log.Printf("analyse : vecteurs des recherches : %v", err)
			break
		}
		if err := k.Store.setQueryVectors(model, ids, vecs); err != nil {
			return nil, err
		}
		for j, i := range batch {
			qs[i].Vec = normalize(vecs[j])
		}
	}
	return qs, nil
}

// topicsBySense regroupe les fiches par le sens : une dizaine de thèmes au
// plus, puis des sous-sujets dans les thèmes d'au moins 8 fiches.
func (k *KB) topicsBySense(ctx context.Context, vecs map[string][]float32, titles map[string]string, tags map[string][]string) []*Topic {
	ids := make([]string, 0, len(vecs))
	for id := range vecs {
		ids = append(ids, id)
	}
	sort.Strings(ids) // résultat reproductible
	points := make([][]float32, len(ids))
	for i, id := range ids {
		points[i] = vecs[id]
	}

	var topics []*Topic
	k1 := clampInt(int(math.Round(math.Sqrt(float64(len(ids))/2))), 2, 12)
	assign, centroids := kmeans(points, k1, 42)
	for c := range centroids {
		var members []int
		for i, a := range assign {
			if a == c {
				members = append(members, i)
			}
		}
		if len(members) == 0 {
			continue
		}
		t := &Topic{centroid: centroids[c]}
		for _, i := range members {
			t.Docs = append(t.Docs, ids[i])
		}
		if len(members) >= 8 {
			sub := make([][]float32, len(members))
			for j, i := range members {
				sub[j] = points[i]
			}
			k2 := clampInt(int(math.Round(math.Sqrt(float64(len(members))/2))), 2, 6)
			sa, sc := kmeans(sub, k2, 7)
			for s := range sc {
				child := &Topic{centroid: sc[s]}
				for j, a := range sa {
					if a == s {
						child.Docs = append(child.Docs, ids[members[j]])
					}
				}
				if len(child.Docs) > 0 {
					child.ID = topicID(child.Docs)
					child.Name = k.topicName(ctx, "sub", child, vecs, titles, tags)
					t.Children = append(t.Children, child)
				}
			}
			if len(t.Children) == 1 { // un seul sous-sujet : il n'apporte rien
				t.Children = nil
			}
		}
		t.ID = topicID(t.Docs)
		t.Name = k.topicName(ctx, "theme", t, vecs, titles, tags)
		topics = append(topics, t)
	}
	return topics
}

// topicName nomme un sujet : par le modèle s'il est configuré (nom mis en
// cache tant que le sujet garde les mêmes fiches), sinon d'après les tags ou
// le titre le plus central.
func (k *KB) topicName(ctx context.Context, level string, t *Topic, vecs map[string][]float32, titles map[string]string, tags map[string][]string) string {
	central := append([]string(nil), t.Docs...)
	sort.SliceStable(central, func(i, j int) bool {
		return dot(vecs[central[i]], t.centroid) > dot(vecs[central[j]], t.centroid)
	})
	key := level + ":" + t.ID
	if name, ok := k.Store.cachedTopicName(key); ok {
		return name
	}
	if k.Agent != nil {
		var list []string
		for _, id := range central[:min(12, len(central))] {
			list = append(list, titles[id])
		}
		if name, err := k.Agent.NameTopic(ctx, list); err == nil {
			k.Store.cacheTopicName(key, name)
			return name
		} else {
			log.Printf("analyse : nommage d'un sujet : %v", err)
		}
	}
	count := map[string]int{}
	best := ""
	for _, id := range t.Docs {
		for _, tag := range tags[id] {
			count[tag]++
			if count[tag] > count[best] || count[tag] == count[best] && tag < best {
				best = tag
			}
		}
	}
	if best != "" && count[best] >= 2 && count[best]*2 >= len(t.Docs) {
		return strings.ToUpper(best[:1]) + best[1:]
	}
	return excerpt(titles[central[0]], 40)
}

// topicsByTags range les fiches par leur premier tag, faute de vecteurs.
func topicsByTags(docs []Hit) []*Topic {
	byTag := map[string]*Topic{}
	var topics []*Topic
	for _, d := range docs {
		name := "Sans tag"
		if len(d.Tags) > 0 {
			name = d.Tags[0]
			name = strings.ToUpper(name[:1]) + name[1:]
		}
		t := byTag[strings.ToLower(name)]
		if t == nil {
			t = &Topic{Name: name}
			byTag[strings.ToLower(name)] = t
			topics = append(topics, t)
		}
		t.Docs = append(t.Docs, d.ID)
	}
	for _, t := range topics {
		t.ID = topicID([]string{"tag:" + strings.ToLower(t.Name)})
		sort.Strings(t.Docs)
	}
	sort.Slice(topics, func(i, j int) bool { return topics[i].Name < topics[j].Name })
	return topics
}

func sortTopics(ts []*Topic) {
	sort.SliceStable(ts, func(i, j int) bool {
		if ts[i].Demand != ts[j].Demand {
			return ts[i].Demand > ts[j].Demand
		}
		return len(ts[i].Docs) > len(ts[j].Docs)
	})
	for _, t := range ts {
		sortTopics(t.Children)
	}
}

func topicID(docs []string) string {
	s := append([]string(nil), docs...)
	sort.Strings(s)
	sum := sha256.Sum256([]byte(strings.Join(s, "\n")))
	return "t" + hex.EncodeToString(sum[:5])
}

func normalizeQuery(q string) string {
	return normalizeSpace(accents.Replace(strings.ToLower(strings.Trim(q, " ?!.,;:"))))
}

func dot(a, b []float32) float32 {
	if len(a) != len(b) {
		return -1
	}
	var s float32
	for i := range a {
		s += a[i] * b[i]
	}
	return s
}

func bestSimilarity(q []float32, vecs map[string][]float32) float32 {
	best := float32(-1)
	for _, v := range vecs {
		if s := dot(q, v); s > best {
			best = s
		}
	}
	return best
}

func nearestTopic(q []float32, leaves []*Topic) *Topic {
	var best *Topic
	bestSim := float32(-2)
	for _, l := range leaves {
		if s := dot(q, l.centroid); s > bestSim {
			best, bestSim = l, s
		}
	}
	return best
}

func clampInt(v, lo, hi int) int {
	return max(lo, min(hi, v))
}

// kmeans regroupe des vecteurs normalisés par similarité cosinus (k-means++
// pour l'initialisation, graine fixe pour un résultat reproductible).
func kmeans(points [][]float32, k int, seed int64) ([]int, [][]float32) {
	n := len(points)
	if k >= n {
		assign := make([]int, n)
		centroids := make([][]float32, n)
		for i := range points {
			assign[i], centroids[i] = i, points[i]
		}
		return assign, centroids
	}
	r := rand.New(rand.NewSource(seed))
	centroids := [][]float32{points[r.Intn(n)]}
	dist := make([]float64, n)
	for len(centroids) < k {
		var total float64
		for i, p := range points {
			d := math.MaxFloat64
			for _, c := range centroids {
				d = math.Min(d, float64(1-dot(p, c)))
			}
			dist[i] = d * d
			total += dist[i]
		}
		if total == 0 {
			break
		}
		x := r.Float64() * total
		next := n - 1
		for i, d := range dist {
			if x -= d; x <= 0 {
				next = i
				break
			}
		}
		centroids = append(centroids, points[next])
	}

	assign := make([]int, n)
	for iter := 0; iter < 30; iter++ {
		changed := false
		for i, p := range points {
			best, bestSim := 0, float32(-2)
			for c, ctr := range centroids {
				if s := dot(p, ctr); s > bestSim {
					best, bestSim = c, s
				}
			}
			if assign[i] != best {
				assign[i], changed = best, true
			}
		}
		next := make([][]float32, len(centroids))
		counts := make([]int, len(centroids))
		for i, p := range points {
			c := assign[i]
			if next[c] == nil {
				next[c] = make([]float32, len(p))
			}
			for j := range p {
				next[c][j] += p[j]
			}
			counts[c]++
		}
		for c := range next {
			if counts[c] == 0 {
				next[c] = centroids[c]
				continue
			}
			next[c] = normalize(next[c])
		}
		centroids = next
		if !changed && iter > 0 {
			break
		}
	}
	return assign, centroids
}
