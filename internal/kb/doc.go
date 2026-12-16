package kb

import (
	"bytes"
	"fmt"
	"path"
	"strings"
	"unicode"
)

// Doc est une entrée de la base : un fichier Markdown avec un frontmatter plat.
//
//	---
//	title: Comment résilier mon abonnement ?
//	aliases: [annuler mon contrat, mettre fin à l'abonnement]
//	tags: [facturation]
//	lang: fr
//	product: talk
//	---
//	Corps de la réponse en Markdown.
//
// Le frontmatter n'accepte que "clé: valeur" et "clé: [a, b]". Les clés
// inconnues sont conservées telles quelles à la réécriture.
type Doc struct {
	ID      string   `json:"id"` // chemin relatif sans .md, ex. "facturation/resilier"
	Title   string   `json:"title"`
	Aliases []string `json:"aliases,omitempty"`
	Tags    []string `json:"tags,omitempty"`
	Lang    string   `json:"lang,omitempty"`
	Product string   `json:"product,omitempty"`
	Body    string   `json:"body"`

	// Created est la date d'enregistrement d'une mémoire (RFC 3339).
	Created string `json:"created,omitempty"`
	// Une mémoire peut en remplacer d'autres : « Atul habite maintenant à
	// Bangalore » remplace « Atul habite à Delhi ». La remplacée reste dans la
	// base comme historique, avec SupersededBy et la date Superseded ; les
	// recherches ne la renvoient plus, sauf si l'on demande l'historique.
	Supersedes   []string `json:"supersedes,omitempty"`
	SupersededBy string   `json:"superseded_by,omitempty"`
	Superseded   string   `json:"superseded,omitempty"`

	Extra [][2]string `json:"-"` // clés de frontmatter non gérées, dans l'ordre
}

// ParseDoc lit un document. Sans frontmatter, le titre vient du premier "# ".
func ParseDoc(id string, data []byte) Doc {
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	d := Doc{ID: id}

	if rest, ok := strings.CutPrefix(text, "---\n"); ok {
		if end := strings.Index(rest, "\n---"); end >= 0 {
			for _, line := range strings.Split(rest[:end], "\n") {
				key, val, ok := strings.Cut(line, ":")
				if !ok {
					continue
				}
				key, val = strings.TrimSpace(key), strings.TrimSpace(val)
				switch key {
				case "title":
					d.Title = unquote(val)
				case "aliases":
					d.Aliases = parseList(val)
				case "tags":
					d.Tags = parseList(val)
				case "lang":
					d.Lang = unquote(val)
				case "product":
					d.Product = unquote(val)
				case "created":
					d.Created = unquote(val)
				case "supersedes":
					d.Supersedes = parseList(val)
				case "superseded_by":
					d.SupersededBy = unquote(val)
				case "superseded":
					d.Superseded = unquote(val)
				default:
					d.Extra = append(d.Extra, [2]string{key, val})
				}
			}
			text = rest[end+len("\n---"):]
			text = strings.TrimPrefix(text, "\n")
		}
	}

	d.Body = strings.TrimSpace(text)
	if d.Title == "" {
		for _, line := range strings.Split(d.Body, "\n") {
			if t, ok := strings.CutPrefix(line, "# "); ok {
				d.Title = strings.TrimSpace(t)
				break
			}
		}
	}
	if d.Title == "" {
		d.Title = path.Base(id)
	}
	return d
}

// Markdown rend le document au format fichier.
func (d Doc) Markdown() []byte {
	var b bytes.Buffer
	b.WriteString("---\n")
	fmt.Fprintf(&b, "title: %s\n", oneLine(d.Title))
	if len(d.Aliases) > 0 {
		fmt.Fprintf(&b, "aliases: %s\n", renderList(d.Aliases))
	}
	if len(d.Tags) > 0 {
		fmt.Fprintf(&b, "tags: %s\n", renderList(d.Tags))
	}
	if d.Lang != "" {
		fmt.Fprintf(&b, "lang: %s\n", oneLine(d.Lang))
	}
	if d.Product != "" {
		fmt.Fprintf(&b, "product: %s\n", oneLine(d.Product))
	}
	if d.Created != "" {
		fmt.Fprintf(&b, "created: %s\n", oneLine(d.Created))
	}
	if len(d.Supersedes) > 0 {
		fmt.Fprintf(&b, "supersedes: %s\n", renderList(d.Supersedes))
	}
	if d.SupersededBy != "" {
		fmt.Fprintf(&b, "superseded_by: %s\n", oneLine(d.SupersededBy))
	}
	if d.Superseded != "" {
		fmt.Fprintf(&b, "superseded: %s\n", oneLine(d.Superseded))
	}
	for _, kv := range d.Extra {
		fmt.Fprintf(&b, "%s: %s\n", kv[0], oneLine(kv[1]))
	}
	b.WriteString("---\n\n")
	b.WriteString(strings.TrimSpace(d.Body))
	b.WriteString("\n")
	return b.Bytes()
}

func (d Doc) extra(key string) string {
	for _, kv := range d.Extra {
		if kv[0] == key {
			return unquote(kv[1])
		}
	}
	return ""
}

func parseList(v string) []string {
	v = strings.TrimSpace(v)
	v = strings.TrimSuffix(strings.TrimPrefix(v, "["), "]")
	var out []string
	for _, s := range strings.Split(v, ",") {
		if s = unquote(strings.TrimSpace(s)); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func renderList(items []string) string {
	clean := make([]string, 0, len(items))
	for _, s := range items {
		s = strings.ReplaceAll(oneLine(s), ",", " ")
		s = strings.Trim(s, "[] ")
		if s != "" {
			clean = append(clean, s)
		}
	}
	return "[" + strings.Join(clean, ", ") + "]"
}

func unquote(s string) string {
	if len(s) >= 2 && (s[0] == '"' && s[len(s)-1] == '"' || s[0] == '\'' && s[len(s)-1] == '\'') {
		return s[1 : len(s)-1]
	}
	return s
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

var accents = strings.NewReplacer(
	"à", "a", "â", "a", "ä", "a", "á", "a", "ã", "a", "å", "a",
	"ç", "c", "é", "e", "è", "e", "ê", "e", "ë", "e",
	"í", "i", "ì", "i", "î", "i", "ï", "i", "ñ", "n",
	"ó", "o", "ò", "o", "ô", "o", "ö", "o", "õ", "o",
	"ú", "u", "ù", "u", "û", "u", "ü", "u", "ý", "y", "ÿ", "y",
	"œ", "oe", "æ", "ae", "ß", "ss",
)

// Slugify transforme un titre en nom de fichier : "Résilier l'offre ?" → "resilier-l-offre".
func Slugify(s string) string {
	s = accents.Replace(strings.ToLower(s))
	var b strings.Builder
	dash := false
	for _, r := range s {
		if r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			b.WriteRune(r)
			dash = false
		} else if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 60 {
		out = strings.Trim(out[:60], "-")
	}
	if out == "" {
		out = "doc"
	}
	return out
}

// checkID refuse les identifiants qui sortiraient du dossier (.., chemin absolu).
func checkID(id string) error {
	if id == "" || strings.HasPrefix(id, "/") || strings.Contains(id, "\\") || path.Clean(id) != id || strings.HasPrefix(id, "..") {
		return fmt.Errorf("%w : identifiant %q", ErrInvalid, id)
	}
	for _, part := range strings.Split(id, "/") {
		if part == ".." || part == "." || strings.HasPrefix(part, ".") {
			return fmt.Errorf("%w : identifiant %q", ErrInvalid, id)
		}
	}
	return nil
}
