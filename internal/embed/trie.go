package embed

import "sort"

// trie est un arbre des préfixes en octets, stocké à plat : les arêtes de
// chaque nœud sont contiguës et triées, ce qui tient 500 000 tokens en
// quelques dizaines de Mo et trouve tous les tokens qui commencent une
// position en une seule descente.
type trie struct {
	first []int32 // première arête du nœud
	count []uint16
	id    []int32 // token qui se termine au nœud, ou -1
	label []byte  // octet de chaque arête
	next  []int32 // nœud d'arrivée de chaque arête
}

func newTrie(pieces []string) *trie {
	order := make([]int, len(pieces))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return pieces[order[a]] < pieces[order[b]] })

	t := &trie{id: []int32{-1}}
	type edge struct {
		parent int32
		b      byte
		child  int32
	}
	var edges []edge
	stack := []int32{0} // nœuds du chemin de la pièce précédente
	prev := ""
	for _, i := range order {
		p := pieces[i]
		lcp := 0
		for lcp < len(p) && lcp < len(prev) && p[lcp] == prev[lcp] {
			lcp++
		}
		stack = stack[:lcp+1]
		for j := lcp; j < len(p); j++ {
			child := int32(len(t.id))
			t.id = append(t.id, -1)
			edges = append(edges, edge{stack[len(stack)-1], p[j], child})
			stack = append(stack, child)
		}
		if n := stack[len(p)]; t.id[n] < 0 && p != "" {
			t.id[n] = int32(i) // premier identifiant pour une pièce en double
		}
		prev = p
	}
	// Regroupe les arêtes par parent ; l'ordre de création les laisse déjà
	// triées par octet pour un même parent.
	n := len(t.id)
	t.first = make([]int32, n)
	t.count = make([]uint16, n)
	for _, e := range edges {
		t.count[e.parent]++
	}
	pos := int32(0)
	for i := range t.first {
		t.first[i] = pos
		pos += int32(t.count[i])
	}
	t.label = make([]byte, len(edges))
	t.next = make([]int32, len(edges))
	fill := make([]int32, n)
	copy(fill, t.first)
	for _, e := range edges {
		k := fill[e.parent]
		t.label[k], t.next[k] = e.b, e.child
		fill[e.parent]++
	}
	return t
}

func (t *trie) child(n int32, b byte) int32 {
	lo, hi := t.first[n], t.first[n]+int32(t.count[n])
	for lo < hi {
		m := (lo + hi) / 2
		switch l := t.label[m]; {
		case l == b:
			return t.next[m]
		case l < b:
			lo = m + 1
		default:
			hi = m
		}
	}
	return -1
}

// prefixes appelle f(fin, id) pour chaque token qui est un préfixe de
// s[start:], du plus court au plus long.
func (t *trie) prefixes(s string, start int, f func(end int, id int)) {
	n := int32(0)
	for i := start; i < len(s); i++ {
		if n = t.child(n, s[i]); n < 0 {
			return
		}
		if id := t.id[n]; id >= 0 {
			f(i+1, int(id))
		}
	}
}
