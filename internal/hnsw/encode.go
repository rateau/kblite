package hnsw

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// Le format sérialisé ne contient que la structure du graphe : les vecteurs
// restent là où ils sont stockés, et UnmarshalGraph reçoit le Space qui les
// donne, dans l'ordre des nœuds.
//
//	"HNSW" 1 | m | efc | seed (8 octets) | n | entry+1 | maxLevel
//	puis pour chaque nœud : niveaux, et par niveau : nombre de voisins, voisins
//
// Entiers en varint non signé, voisins en uint32 petit-boutiste.
const magic = "HNSW\x01"

func (g *Graph) MarshalBinary() []byte {
	g.mu.RLock()
	entry, maxLevel := g.entry, g.maxLevel
	g.mu.RUnlock()
	size := 64
	for _, n := range g.nodes {
		size += 2
		for _, l := range n.links {
			size += 2 + 4*len(l)
		}
	}
	b := make([]byte, 0, size)
	b = append(b, magic...)
	b = binary.AppendUvarint(b, uint64(g.m))
	b = binary.AppendUvarint(b, uint64(g.efc))
	b = binary.LittleEndian.AppendUint64(b, g.seed)
	b = binary.AppendUvarint(b, uint64(len(g.nodes)))
	b = binary.AppendUvarint(b, uint64(entry+1))
	b = binary.AppendUvarint(b, uint64(maxLevel))
	for _, n := range g.nodes {
		n.mu.Lock()
		b = binary.AppendUvarint(b, uint64(len(n.links)))
		for _, l := range n.links {
			b = binary.AppendUvarint(b, uint64(len(l)))
			for _, id := range l {
				b = binary.LittleEndian.AppendUint32(b, id)
			}
		}
		n.mu.Unlock()
	}
	return b
}

var errCorrupt = errors.New("hnsw : graphe sérialisé illisible")

// UnmarshalGraph relit un graphe de n nœuds sur space. Un nœud sans vecteur
// (Has faux) est contourné par les recherches.
func UnmarshalGraph(data []byte, space Space, n int) (*Graph, error) {
	if len(data) < len(magic) || string(data[:len(magic)]) != magic {
		return nil, errCorrupt
	}
	r := reader{b: data[len(magic):]}
	m, efc := int(r.uvarint()), int(r.uvarint())
	seed := r.uint64()
	count := int(r.uvarint())
	entry := int32(r.uvarint()) - 1
	maxLevel := int(r.uvarint())
	if r.err != nil || m < 2 || m > 1024 || count != n || int(entry) >= n || maxLevel > 30 {
		return nil, fmt.Errorf("%w (%d nœuds pour %d vecteurs)", errCorrupt, count, n)
	}
	g := New(space, m, efc)
	g.seed, g.entry, g.maxLevel = seed, entry, maxLevel
	g.nodes = make([]*node, n)
	for i := range g.nodes {
		levels := int(r.uvarint())
		if levels < 1 || levels > 31 {
			return nil, errCorrupt
		}
		nd := &node{links: make([][]uint32, levels)}
		for l := range nd.links {
			c := int(r.uvarint())
			if c > 2*g.m0 || r.err != nil {
				return nil, errCorrupt
			}
			nd.links[l] = make([]uint32, c, max(c, g.m)+1)
			for j := range nd.links[l] {
				id := r.uint32()
				if int(id) >= n {
					return nil, errCorrupt
				}
				nd.links[l][j] = id
			}
		}
		g.nodes[i] = nd
	}
	if r.err != nil || len(r.b) != 0 {
		return nil, errCorrupt
	}
	return g, nil
}

type reader struct {
	b   []byte
	err error
}

func (r *reader) uvarint() uint64 {
	v, k := binary.Uvarint(r.b)
	if k <= 0 {
		r.err = errCorrupt
		r.b = nil
		return 0
	}
	r.b = r.b[k:]
	return v
}

func (r *reader) uint64() uint64 {
	if len(r.b) < 8 {
		r.err, r.b = errCorrupt, nil
		return 0
	}
	v := binary.LittleEndian.Uint64(r.b)
	r.b = r.b[8:]
	return v
}

func (r *reader) uint32() uint32 {
	if len(r.b) < 4 {
		r.err, r.b = errCorrupt, nil
		return 0
	}
	v := binary.LittleEndian.Uint32(r.b)
	r.b = r.b[4:]
	return v
}
