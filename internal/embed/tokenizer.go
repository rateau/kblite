package embed

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// Tokenizer lit le format tokenizer.json de Hugging Face, pour la partie
// dont les modèles statiques ont besoin : texte → identifiants de tokens,
// sans tokens spéciaux ajoutés. Pris en charge :
//
//	normalisation : BertNormalizer, Sequence, Replace, Strip, Lowercase,
//	                NFC/NFD/NFKC/NFKD, StripAccents, Prepend, Precompiled
//	pré-découpage : BertPreTokenizer, Metaspace, Whitespace, WhitespaceSplit,
//	                Sequence
//	modèles       : WordPiece, Unigram
//
// Un tokenizer qui utilise autre chose (BPE, ByteLevel…) est refusé au
// chargement plutôt que mal découpé.
type Tokenizer struct {
	added      []addedToken // tokens ajoutés, reconnus tels quels avant normalisation
	normalizer normalizer
	pre        preTokenizer
	model      tokenModel
	vocab      []string // tous les tokens, ajoutés compris (longueur médiane)
	unkID      int      // -1 : aucun
}

type addedToken struct {
	ID         int    `json:"id"`
	Content    string `json:"content"`
	Normalized bool   `json:"normalized"`
}

type normalizer interface{ normalize(string) string }

type preTokenizer interface{ split([]string) []string }

type tokenModel interface {
	tokenize(word string, out []int) []int
}

func loadTokenizer(data []byte) (*Tokenizer, error) {
	var raw struct {
		Added      []addedToken    `json:"added_tokens"`
		Normalizer json.RawMessage `json:"normalizer"`
		Pre        json.RawMessage `json:"pre_tokenizer"`
		Model      json.RawMessage `json:"model"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("tokenizer.json : %w", err)
	}
	t := &Tokenizer{unkID: -1}
	var err error
	if t.normalizer, err = parseNormalizer(raw.Normalizer); err != nil {
		return nil, err
	}
	if t.pre, err = parsePreTokenizer(raw.Pre); err != nil {
		return nil, err
	}
	var head struct {
		Type string `json:"type"`
	}
	json.Unmarshal(raw.Model, &head)
	seen := map[string]bool{}
	switch head.Type {
	case "WordPiece":
		var m struct {
			Unk      string         `json:"unk_token"`
			Prefix   string         `json:"continuing_subword_prefix"`
			MaxChars int            `json:"max_input_chars_per_word"`
			Vocab    map[string]int `json:"vocab"`
		}
		if err := json.Unmarshal(raw.Model, &m); err != nil {
			return nil, fmt.Errorf("tokenizer.json : modèle WordPiece : %w", err)
		}
		unk, ok := m.Vocab[m.Unk]
		if !ok {
			return nil, fmt.Errorf("tokenizer.json : token inconnu %q absent du vocabulaire", m.Unk)
		}
		if m.MaxChars == 0 {
			m.MaxChars = 100
		}
		t.model = &wordPiece{vocab: m.Vocab, unk: unk, prefix: m.Prefix, maxChars: m.MaxChars}
		t.unkID = unk
		for tok := range m.Vocab {
			t.vocab = append(t.vocab, tok)
			seen[tok] = true
		}
	case "Unigram":
		var m struct {
			UnkID        *int                 `json:"unk_id"`
			Vocab        [][2]json.RawMessage `json:"vocab"`
			ByteFallback bool                 `json:"byte_fallback"`
		}
		if err := json.Unmarshal(raw.Model, &m); err != nil {
			return nil, fmt.Errorf("tokenizer.json : modèle Unigram : %w", err)
		}
		u, err := newUnigram(m.Vocab, m.UnkID, m.ByteFallback)
		if err != nil {
			return nil, err
		}
		t.model = u
		t.unkID = u.unk
		for _, p := range u.pieces {
			t.vocab = append(t.vocab, p)
			seen[p] = true
		}
	default:
		return nil, fmt.Errorf("tokenizer.json : modèle %q non pris en charge (WordPiece ou Unigram attendu)", head.Type)
	}
	for _, a := range raw.Added {
		t.added = append(t.added, a)
		if !seen[a.Content] {
			t.vocab = append(t.vocab, a.Content)
			seen[a.Content] = true
		}
	}
	// Le plus long d'abord : "[MASK]" avant "[M" si les deux existaient.
	sort.SliceStable(t.added, func(i, j int) bool { return len(t.added[i].Content) > len(t.added[j].Content) })
	return t, nil
}

// Encode renvoie les identifiants des tokens de text, sans token spécial
// ajouté.
func (t *Tokenizer) Encode(text string) []int {
	var ids []int
	for _, seg := range t.splitAdded(text) {
		if seg.id >= 0 {
			ids = append(ids, seg.id)
			continue
		}
		s := seg.text
		if t.normalizer != nil {
			s = t.normalizer.normalize(s)
		}
		if s == "" {
			continue // rien à découper : pas même le « ▁ » de Metaspace
		}
		words := []string{s}
		if t.pre != nil {
			words = t.pre.split(words)
		}
		for _, w := range words {
			if w != "" {
				ids = t.model.tokenize(w, ids)
			}
		}
	}
	return ids
}

type segment struct {
	text string
	id   int // >= 0 : token ajouté
}

// splitAdded isole les tokens ajoutés ([MASK], [UNK]…) écrits tels quels
// dans le texte.
func (t *Tokenizer) splitAdded(text string) []segment {
	if len(t.added) == 0 {
		return []segment{{text, -1}}
	}
	var out []segment
	start := 0
	for i := 0; i < len(text); {
		matched := false
		for _, a := range t.added {
			if a.Content != "" && strings.HasPrefix(text[i:], a.Content) {
				if start < i {
					out = append(out, segment{text[start:i], -1})
				}
				out = append(out, segment{"", a.ID})
				i += len(a.Content)
				start = i
				matched = true
				break
			}
		}
		if !matched {
			_, size := utf8.DecodeRuneInString(text[i:])
			i += size
		}
	}
	if start < len(text) {
		out = append(out, segment{text[start:], -1})
	}
	return out
}

// --- normalisation ----------------------------------------------------------

func parseNormalizer(raw json.RawMessage) (normalizer, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return nil, err
	}
	switch head.Type {
	case "Sequence":
		var s struct {
			Normalizers []json.RawMessage `json:"normalizers"`
		}
		json.Unmarshal(raw, &s)
		var seq normSequence
		for _, r := range s.Normalizers {
			n, err := parseNormalizer(r)
			if err != nil {
				return nil, err
			}
			if n != nil {
				seq = append(seq, n)
			}
		}
		return seq, nil
	case "BertNormalizer":
		var b struct {
			Clean   bool  `json:"clean_text"`
			Chinese bool  `json:"handle_chinese_chars"`
			Strip   *bool `json:"strip_accents"`
			Lower   bool  `json:"lowercase"`
		}
		json.Unmarshal(raw, &b)
		strip := b.Lower // non précisé : suit lowercase, comme Hugging Face
		if b.Strip != nil {
			strip = *b.Strip
		}
		return bertNorm{clean: b.Clean, chinese: b.Chinese, strip: strip, lower: b.Lower}, nil
	case "Replace":
		var r struct {
			Pattern struct {
				String *string `json:"String"`
				Regex  *string `json:"Regex"`
			} `json:"pattern"`
			Content string `json:"content"`
		}
		json.Unmarshal(raw, &r)
		switch {
		case r.Pattern.String != nil:
			return replaceString{*r.Pattern.String, r.Content}, nil
		case r.Pattern.Regex != nil:
			re, err := compileOnig(*r.Pattern.Regex)
			if err != nil {
				return nil, fmt.Errorf("tokenizer.json : Replace %q : %w", *r.Pattern.Regex, err)
			}
			return replaceRegex{re, r.Content}, nil
		}
		return nil, errors.New("tokenizer.json : Replace sans motif")
	case "Strip":
		var s struct {
			Left  bool `json:"strip_left"`
			Right bool `json:"strip_right"`
		}
		json.Unmarshal(raw, &s)
		return strip{s.Left, s.Right}, nil
	case "Lowercase":
		return funcNorm(lowercase), nil
	case "NFC":
		return funcNorm(norm.NFC.String), nil
	case "NFD":
		return funcNorm(norm.NFD.String), nil
	case "NFKC":
		return funcNorm(norm.NFKC.String), nil
	case "NFKD":
		return funcNorm(norm.NFKD.String), nil
	case "StripAccents":
		return funcNorm(func(s string) string {
			return strings.Map(func(r rune) rune {
				if unicode.Is(unicode.M, r) {
					return -1
				}
				return r
			}, s)
		}), nil
	case "Prepend":
		var p struct {
			Prepend string `json:"prepend"`
		}
		json.Unmarshal(raw, &p)
		return funcNorm(func(s string) string {
			if s == "" {
				return s
			}
			return p.Prepend + s
		}), nil
	case "Precompiled":
		var p struct {
			Map json.RawMessage `json:"precompiled_charsmap"`
		}
		json.Unmarshal(raw, &p)
		return parsePrecompiled(p.Map)
	}
	return nil, fmt.Errorf("tokenizer.json : normalisation %q non prise en charge", head.Type)
}

type normSequence []normalizer

func (q normSequence) normalize(s string) string {
	for _, n := range q {
		s = n.normalize(s)
	}
	return s
}

type funcNorm func(string) string

func (f funcNorm) normalize(s string) string { return f(s) }

// lowercase applique la minuscule Unicode complète, comme Rust
// (char::to_lowercase) : « İ » devient « i̇ ».
func lowercase(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == 'İ' {
			b.WriteString("i̇")
			continue
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

type bertNorm struct{ clean, chinese, strip, lower bool }

func (n bertNorm) normalize(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 8)
	for _, r := range s {
		if n.clean {
			if r == 0 || r == 0xfffd || isControl(r) {
				continue
			}
			if isWhitespace(r) {
				b.WriteByte(' ')
				continue
			}
		}
		if n.chinese && isChinese(r) {
			b.WriteByte(' ')
			b.WriteRune(r)
			b.WriteByte(' ')
			continue
		}
		b.WriteRune(r)
	}
	out := b.String()
	if n.strip {
		out = strings.Map(func(r rune) rune {
			if unicode.Is(unicode.Mn, r) {
				return -1
			}
			return r
		}, norm.NFD.String(out))
	}
	if n.lower {
		out = lowercase(out)
	}
	return out
}

func isWhitespace(r rune) bool { return unicode.IsSpace(r) }

// isControl : catégorie Unicode « Other » (Cc, Cf, Co, Cs, et non attribué),
// sauf tabulation et fins de ligne.
func isControl(r rune) bool {
	if r == '\t' || r == '\n' || r == '\r' {
		return false
	}
	return unicode.Is(unicode.C, r) || !assigned(r)
}

func assigned(r rune) bool {
	return unicode.In(r, unicode.L, unicode.M, unicode.N, unicode.P, unicode.S, unicode.Z, unicode.C)
}

func isChinese(r rune) bool {
	return r >= 0x4E00 && r <= 0x9FFF || r >= 0x3400 && r <= 0x4DBF || r >= 0x20000 && r <= 0x2A6DF ||
		r >= 0x2A700 && r <= 0x2B73F || r >= 0x2B740 && r <= 0x2B81F || r >= 0x2B920 && r <= 0x2CEAF ||
		r >= 0xF900 && r <= 0xFAFF || r >= 0x2F800 && r <= 0x2FA1F
}

type replaceString struct{ old, new string }

func (r replaceString) normalize(s string) string { return strings.ReplaceAll(s, r.old, r.new) }

type replaceRegex struct {
	re  *regexp.Regexp
	new string
}

func (r replaceRegex) normalize(s string) string { return r.re.ReplaceAllLiteralString(s, r.new) }

// compileOnig traduit les motifs courants d'Oniguruma (le moteur de Hugging
// Face) vers RE2 : \s y désigne les espaces Unicode, pas seulement ASCII.
func compileOnig(p string) (*regexp.Regexp, error) {
	p = strings.ReplaceAll(p, `\s`, `[\s\p{Z}\x{85}]`)
	return regexp.Compile(p)
}

type strip struct{ left, right bool }

func (s strip) normalize(x string) string {
	if s.left {
		x = strings.TrimLeftFunc(x, unicode.IsSpace)
	}
	if s.right {
		x = strings.TrimRightFunc(x, unicode.IsSpace)
	}
	return x
}

// --- pré-découpage ----------------------------------------------------------

func parsePreTokenizer(raw json.RawMessage) (preTokenizer, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return nil, err
	}
	switch head.Type {
	case "Sequence":
		var s struct {
			Pre []json.RawMessage `json:"pretokenizers"`
		}
		json.Unmarshal(raw, &s)
		var seq preSequence
		for _, r := range s.Pre {
			p, err := parsePreTokenizer(r)
			if err != nil {
				return nil, err
			}
			if p != nil {
				seq = append(seq, p)
			}
		}
		return seq, nil
	case "BertPreTokenizer":
		return preFunc(bertSplit), nil
	case "WhitespaceSplit":
		return preFunc(strings.Fields), nil
	case "Whitespace":
		return preFunc(whitespaceSplit), nil
	case "Metaspace":
		var m struct {
			Replacement    string `json:"replacement"`
			PrependScheme  string `json:"prepend_scheme"`
			AddPrefixSpace *bool  `json:"add_prefix_space"`
			Split          *bool  `json:"split"`
		}
		json.Unmarshal(raw, &m)
		if m.Replacement == "" {
			m.Replacement = "▁"
		}
		if m.PrependScheme == "" {
			m.PrependScheme = "always"
			if m.AddPrefixSpace != nil && !*m.AddPrefixSpace {
				m.PrependScheme = "never"
			}
		}
		split := m.Split == nil || *m.Split
		return metaspace{repl: m.Replacement, scheme: m.PrependScheme, cut: split}, nil
	}
	return nil, fmt.Errorf("tokenizer.json : pré-découpage %q non pris en charge", head.Type)
}

type preSequence []preTokenizer

func (q preSequence) split(ws []string) []string {
	for _, p := range q {
		ws = p.split(ws)
	}
	return ws
}

type preFunc func(string) []string

func (f preFunc) split(ws []string) []string {
	var out []string
	for _, w := range ws {
		out = append(out, f(w)...)
	}
	return out
}

// bertSplit coupe sur les espaces (retirés) et isole chaque ponctuation.
func bertSplit(s string) []string {
	var out []string
	start := -1
	for i, r := range s {
		switch {
		case unicode.IsSpace(r):
			if start >= 0 {
				out = append(out, s[start:i])
				start = -1
			}
		case isBertPunct(r):
			if start >= 0 {
				out = append(out, s[start:i])
				start = -1
			}
			out = append(out, s[i:i+utf8.RuneLen(r)])
		default:
			if start < 0 {
				start = i
			}
		}
	}
	if start >= 0 {
		out = append(out, s[start:])
	}
	return out
}

func isBertPunct(r rune) bool {
	return r < 0x80 && (r >= '!' && r <= '/' || r >= ':' && r <= '@' || r >= '[' && r <= '`' || r >= '{' && r <= '~') ||
		unicode.IsPunct(r)
}

// whitespaceSplit : \w+|[^\w\s]+ au sens Unicode.
func whitespaceSplit(s string) []string {
	var out []string
	start, kind := -1, 0 // 1 : mot, 2 : autre
	for i, r := range s {
		k := 2
		if unicode.IsSpace(r) {
			k = 0
		} else if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.Is(unicode.M, r) || unicode.Is(unicode.Pc, r) {
			k = 1
		}
		if k != kind {
			if start >= 0 {
				out = append(out, s[start:i])
			}
			start = -1
			if k != 0 {
				start = i
			}
			kind = k
		}
	}
	if start >= 0 {
		out = append(out, s[start:])
	}
	return out
}

// metaspace remplace les espaces par « ▁ », en préfixe le mot, et coupe
// éventuellement devant chaque « ▁ ».
type metaspace struct {
	repl   string
	scheme string // always, first, never
	cut    bool
}

func (m metaspace) split(ws []string) []string {
	var out []string
	for i, w := range ws {
		if w == "" {
			continue
		}
		w = strings.ReplaceAll(w, " ", m.repl)
		if (m.scheme == "always" || m.scheme == "first" && i == 0) && !strings.HasPrefix(w, m.repl) {
			w = m.repl + w
		}
		if !m.cut {
			out = append(out, w)
			continue
		}
		// Coupe devant chaque « ▁ », qui reste attaché au mot suivant.
		last := 0
		for i := 0; i < len(w); {
			if i > 0 && strings.HasPrefix(w[i:], m.repl) {
				out = append(out, w[last:i])
				last = i
			}
			_, size := utf8.DecodeRuneInString(w[i:])
			i += size
		}
		out = append(out, w[last:])
	}
	return out
}

// --- WordPiece --------------------------------------------------------------

type wordPiece struct {
	vocab    map[string]int
	unk      int
	prefix   string
	maxChars int
}

// tokenize découpe un mot par le plus long préfixe connu, puis le plus long
// suffixe (préfixé « ## ») ; un mot dont un morceau est introuvable devient
// le token inconnu.
func (m *wordPiece) tokenize(word string, out []int) []int {
	if utf8.RuneCountInString(word) > m.maxChars {
		return append(out, m.unk)
	}
	n := len(out)
	start := 0
	for start < len(word) {
		end := len(word)
		found := -1
		for end > start {
			sub := word[start:end]
			if start > 0 {
				sub = m.prefix + sub
			}
			if id, ok := m.vocab[sub]; ok {
				found = id
				break
			}
			_, size := utf8.DecodeLastRuneInString(word[start:end])
			end -= size
		}
		if found < 0 {
			return append(out[:n], m.unk)
		}
		out = append(out, found)
		start = end
	}
	return out
}

// --- Unigram ----------------------------------------------------------------

type unigram struct {
	pieces       []string
	scores       []float64
	ids          map[string]int
	trie         *trie
	unk          int
	unkScore     float64
	byteFallback bool
}

func newUnigram(vocab [][2]json.RawMessage, unkID *int, byteFallback bool) (*unigram, error) {
	u := &unigram{ids: map[string]int{}, unk: -1, byteFallback: byteFallback}
	minScore := math.Inf(1)
	for i, v := range vocab {
		var p string
		var s float64
		if err := json.Unmarshal(v[0], &p); err != nil {
			return nil, fmt.Errorf("tokenizer.json : vocabulaire Unigram : %w", err)
		}
		if err := json.Unmarshal(v[1], &s); err != nil {
			return nil, fmt.Errorf("tokenizer.json : vocabulaire Unigram : %w", err)
		}
		u.pieces = append(u.pieces, p)
		u.scores = append(u.scores, s)
		if _, dup := u.ids[p]; !dup {
			u.ids[p] = i
		}
		minScore = min(minScore, s)
	}
	if unkID == nil {
		return nil, errors.New("tokenizer.json : modèle Unigram sans unk_id")
	}
	if *unkID < 0 || *unkID >= len(u.pieces) {
		return nil, errors.New("tokenizer.json : unk_id hors du vocabulaire")
	}
	u.unk = *unkID
	u.unkScore = minScore - 10 // K_UNK_PENALTY de Hugging Face
	u.trie = newTrie(u.pieces)
	return u, nil
}

// tokenize cherche le découpage de score maximal (Viterbi), dans l'ordre de
// Hugging Face : par position de départ, puis par longueur, en ne remplaçant
// un meilleur chemin que par un score strictement supérieur. Les caractères
// inconnus consécutifs sont fusionnés.
func (u *unigram) tokenize(s string, out []int) []int {
	type node struct {
		score  float64
		start  int // -1 : pas encore atteint
		id     int
		filled bool
	}
	best := make([]node, len(s)+1)
	for i := range best {
		best[i].start = -1
	}
	best[0].filled = true
	for start := 0; start < len(s); {
		if !best[start].filled {
			_, size := utf8.DecodeRuneInString(s[start:])
			start += size
			continue
		}
		base := best[start].score
		_, charLen := utf8.DecodeRuneInString(s[start:])
		single := false
		u.trie.prefixes(s, start, func(end, id int) {
			if !utf8.RuneStart(byteAt(s, end)) {
				return // un token ne coupe pas un caractère
			}
			cand := base + u.scores[id]
			if t := &best[end]; !t.filled || cand > t.score {
				*t = node{score: cand, start: start, id: id, filled: true}
			}
			if end-start == charLen {
				single = true
			}
		})
		if !single {
			end := start + charLen
			cand := base + u.unkScore
			if t := &best[end]; !t.filled || cand > t.score {
				*t = node{score: cand, start: start, id: u.unk, filled: true}
			}
		}
		start += charLen
	}
	// Remonte le meilleur chemin, en fusionnant les inconnus consécutifs.
	type piece struct {
		text string
		unk  bool
	}
	var rev []piece
	for end := len(s); end > 0; {
		n := best[end]
		if n.start < 0 {
			break
		}
		text := s[n.start:end]
		if n.id == u.unk && len(rev) > 0 && rev[len(rev)-1].unk {
			rev[len(rev)-1].text = text + rev[len(rev)-1].text
		} else {
			rev = append(rev, piece{text, n.id == u.unk})
		}
		end = n.start
	}
	for i := len(rev) - 1; i >= 0; i-- {
		p := rev[i]
		if id, ok := u.ids[p.text]; ok {
			out = append(out, id)
			continue
		}
		if u.byteFallback {
			okAll := true
			var bytesIDs []int
			for _, b := range []byte(p.text) {
				id, ok := u.ids[fmt.Sprintf("<0x%02X>", b)]
				if !ok {
					okAll = false
					break
				}
				bytesIDs = append(bytesIDs, id)
			}
			if okAll {
				out = append(out, bytesIDs...)
				continue
			}
		}
		out = append(out, u.unk)
	}
	return out
}

// byteAt renvoie l'octet i de s, ou un début de caractère en fin de chaîne.
func byteAt(s string, i int) byte {
	if i >= len(s) {
		return 0
	}
	return s[i]
}

// --- Precompiled (normalisation SentencePiece) ------------------------------

// precompiled applique la table de normalisation compilée d'un modèle
// SentencePiece : un trie double-array (darts-clone) qui associe des suites
// d'octets à leur forme normalisée.
type precompiled struct {
	trie       []uint32
	normalized []byte
}

func parsePrecompiled(raw json.RawMessage) (normalizer, error) {
	var b []byte
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		var err error
		if b, err = base64.StdEncoding.DecodeString(s); err != nil {
			return nil, fmt.Errorf("tokenizer.json : Precompiled : %w", err)
		}
	} else if err := json.Unmarshal(raw, &b); err != nil {
		var arr []int
		if err := json.Unmarshal(raw, &arr); err != nil {
			return nil, errors.New("tokenizer.json : Precompiled illisible")
		}
		b = make([]byte, len(arr))
		for i, x := range arr {
			b[i] = byte(x)
		}
	}
	if len(b) == 0 {
		return nil, nil
	}
	if len(b) < 4 {
		return nil, errors.New("tokenizer.json : Precompiled tronqué")
	}
	size := int(uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24)
	if size%4 != 0 || 4+size > len(b) {
		return nil, errors.New("tokenizer.json : Precompiled invalide")
	}
	p := &precompiled{trie: make([]uint32, size/4), normalized: b[4+size:]}
	for i := range p.trie {
		o := 4 + 4*i
		p.trie[i] = uint32(b[o]) | uint32(b[o+1])<<8 | uint32(b[o+2])<<16 | uint32(b[o+3])<<24
	}
	return p, nil
}

// transform renvoie la forme normalisée du plus court préfixe de key présent
// dans la table, comme spm_precompiled.
func (p *precompiled) transform(key string) (string, bool) {
	if len(p.trie) == 0 {
		return "", false
	}
	offset := func(u uint32) uint32 { return (u >> 10) << ((u & (1 << 9)) >> 6) }
	label := func(u uint32) uint32 { return u & ((1 << 31) | 0xff) }
	hasLeaf := func(u uint32) bool { return (u>>8)&1 == 1 }
	value := func(u uint32) uint32 { return u & ((1 << 31) - 1) }
	pos := uint32(0)
	unit := p.trie[pos]
	pos ^= offset(unit)
	for i := 0; i < len(key); i++ {
		c := uint32(key[i])
		pos ^= c
		if int(pos) >= len(p.trie) {
			return "", false
		}
		unit = p.trie[pos]
		if label(unit) != c {
			return "", false
		}
		pos ^= offset(unit)
		if hasLeaf(unit) {
			if int(pos) >= len(p.trie) {
				return "", false
			}
			v := int(value(p.trie[pos]))
			if v >= len(p.normalized) {
				return "", false
			}
			end := v
			for end < len(p.normalized) && p.normalized[end] != 0 {
				end++
			}
			return string(p.normalized[v:end]), true
		}
	}
	return "", false
}

func (p *precompiled) normalize(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, g := range graphemes(s) {
		if len(g) < 6 {
			if n, ok := p.transform(g); ok {
				b.WriteString(n)
				continue
			}
		}
		for _, r := range g {
			part := string(r)
			if n, ok := p.transform(part); ok {
				b.WriteString(n)
			} else {
				b.WriteString(part)
			}
		}
	}
	return b.String()
}

// graphemes découpe en groupes : un caractère suivi de ses marques
// combinantes, sélecteurs de variante et jonctions (ZWJ). C'est une
// approximation des groupes de graphèmes Unicode, exacte pour les écritures
// latines, grecques, cyrilliques et les emoji courants.
func graphemes(s string) []string {
	var out []string
	start := 0
	prevZWJ := false
	for i, r := range s {
		if i == 0 {
			continue
		}
		extend := unicode.Is(unicode.M, r) || r == 0x200D || (r >= 0xFE00 && r <= 0xFE0F) ||
			(r >= 0x1F3FB && r <= 0x1F3FF) || prevZWJ || r == '\n' && s[i-1] == '\r'
		prevZWJ = r == 0x200D
		if !extend {
			out = append(out, s[start:i])
			start = i
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}
