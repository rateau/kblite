package kb

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/rateau/kblite/internal/agent"
)

// Answer est la réponse à une question posée à la base.
type Answer struct {
	Question string `json:"question"`
	// Answer est la réponse en Markdown. Rédigée par le modèle, elle cite ses
	// sources par leur identifiant entre crochets ; sans modèle, c'est le
	// texte de la fiche la plus pertinente.
	Answer string `json:"answer"`
	// Found est faux quand la base ne contient pas la réponse.
	Found bool `json:"found"`
	// Mode vaut "llm" (réponse rédigée) ou "best_match" (meilleure fiche).
	Mode    string   `json:"mode"`
	Sources []Source `json:"sources"`
	// Related : autres fiches proches, non citées.
	Related []Source `json:"related,omitempty"`
	// Warning signale un repli (modèle injoignable).
	Warning string `json:"warning,omitempty"`
}

type Source struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Kind  string `json:"kind"`
}

const (
	askPassages  = 8    // fiches données au modèle
	askBodyChars = 4000 // par fiche
)

var citation = regexp.MustCompile(`\[(\d+)\]`)

// Ask trouve la meilleure réponse à une question : recherche hybride, puis le
// modèle rédige à partir des fiches trouvées, en citant ses sources.
//
// Quand la recherche ne trouve rien de pertinent, Ask répond que la base ne
// contient pas la réponse sans appeler le modèle : aucun token dépensé, et
// pas de réponse inventée à partir de fiches hors sujet. Sans modèle, ou s'il
// ne répond pas, Ask renvoie la fiche la plus pertinente.
//
// Les mémoires remplacées par celles trouvées sont données au modèle avec
// leur date, marquées comme anciennes : il répond avec le fait actuel, et
// peut dire ce qui était vrai avant si la question le demande.
//
// La question est journalisée comme une recherche ; sans réponse, elle compte
// comme une recherche sans bonne réponse (carte des sujets et trous).
func (k *KB) Ask(ctx context.Context, question, source string, f Filter) (Answer, error) {
	question = strings.TrimSpace(question)
	ans := Answer{Question: question, Sources: []Source{}}
	if question == "" {
		return ans, fmt.Errorf("%w : question vide", ErrInvalid)
	}
	hits, err := k.Search(ctx, question, f, askPassages)
	if err != nil {
		return ans, err
	}
	docs := make([]Doc, 0, len(hits))
	for _, h := range hits {
		if d, ok, err := k.Store.Get(h.ID); err == nil && ok {
			docs = append(docs, d)
		}
	}
	src := func(d Doc) Source { return Source{ID: d.ID, Title: d.Title, Kind: kindOf(d.ID)} }

	if len(docs) == 0 || !relevant(question, hits, docs, minSimilarity()) {
		ans.Mode, ans.Answer = "abstain", "La base ne contient pas la réponse à cette question."
		k.LogQuery(question, source, nil)
		return ans, nil
	}

	if k.Agent != nil {
		// Fiches trouvées, puis les mémoires qu'elles ont remplacées.
		all := append([]Doc{}, docs...)
		notes := make([]string, len(docs))
		pos := map[string]int{}
		for i, d := range docs {
			pos[d.ID] = i
			if kindOf(d.ID) == KindMemory && d.Created != "" {
				notes[i] = "mémoire du " + dateOf(d.Created) + ", actuelle"
			}
		}
		for i := 0; i < len(all) && len(all) < 2*askPassages; i++ {
			for _, old := range all[i].Supersedes {
				if _, seen := pos[old]; seen {
					continue
				}
				d, ok, err := k.Store.Get(old)
				if err != nil || !ok {
					continue
				}
				pos[old] = len(all)
				all = append(all, d)
				notes = append(notes, fmt.Sprintf("ANCIENNE mémoire du %s, remplacée le %s par [%d] : décrit le passé",
					dateOf(d.Created), dateOf(d.Superseded), i+1))
			}
		}
		passages := make([]agent.Passage, len(all))
		for i, d := range all {
			body := d.Body
			if r := []rune(body); len(r) > askBodyChars {
				body = string(r[:askBodyChars]) + "…"
			}
			passages[i] = agent.Passage{Title: d.Title, Body: body, Note: notes[i]}
		}
		r, err := k.Agent.Answer(ctx, question, passages)
		if err == nil {
			ans.Mode, ans.Found = "llm", r.Found
			used := map[int]bool{}
			for _, n := range r.Used {
				used[n] = true
				ans.Sources = append(ans.Sources, src(all[n-1]))
			}
			// [2] devient [facturation/resilier] : la citation reste valable
			// hors de cette réponse.
			ans.Answer = citation.ReplaceAllStringFunc(r.Answer, func(m string) string {
				n, _ := strconv.Atoi(m[1 : len(m)-1])
				if n < 1 || n > len(all) {
					return ""
				}
				return "[" + all[n-1].ID + "]"
			})
			for i, d := range docs {
				if !used[i+1] && len(ans.Related) < 3 {
					ans.Related = append(ans.Related, src(d))
				}
			}
			if ans.Found {
				k.LogQuery(question, source, hits)
			} else {
				k.LogQuery(question, source, nil)
			}
			return ans, nil
		}
		// Le modèle n'a pas répondu : repli sur la meilleure fiche.
		ans.Warning = "réponse rédigée indisponible : " + err.Error()
	}

	best := docs[0]
	ans.Mode, ans.Found = "best_match", true
	ans.Answer = "**" + best.Title + "**\n\n" + strings.TrimSpace(best.Body)
	ans.Sources = []Source{src(best)}
	for _, d := range docs[1:] {
		if len(ans.Related) < 3 {
			ans.Related = append(ans.Related, src(d))
		}
	}
	k.LogQuery(question, source, hits)
	return ans, nil
}

// minSimilarity est la similarité en dessous de laquelle une fiche trouvée
// par le sens seul ne suffit pas à répondre (KB_MIN_SIMILARITY, 0,25 par
// défaut). Elle dépend du modèle d'embeddings : avec un modèle qui donne des
// similarités élevées même entre textes sans rapport, montez-la ; si des
// questions pertinentes reçoivent « pas de réponse », baissez-la.
func minSimilarity() float32 {
	if v, err := strconv.ParseFloat(os.Getenv("KB_MIN_SIMILARITY"), 32); err == nil {
		return float32(v)
	}
	return 0.25
}

// relevant dit si les résultats de la recherche ont une chance de répondre :
// une fiche qui contient au moins la moitié des mots porteurs de la question
// (ou trois d'entre eux), ou une fiche assez proche par le sens.
func relevant(question string, hits []Hit, docs []Doc, minSim float32) bool {
	terms := contentTerms(question)
	for i, h := range hits {
		if (h.Match == "semantic" || h.Match == "both") && h.Similarity >= minSim {
			return true
		}
		if h.Match == "semantic" || i >= len(docs) {
			continue
		}
		if len(terms) == 0 {
			return true // question sans mot porteur (« IP ? ») : on laisse le modèle juger
		}
		d := docs[i]
		text := fold(d.Title + " " + strings.Join(d.Aliases, " ") + " " + strings.Join(d.Tags, " ") + " " + d.Body)
		found := 0
		for _, t := range terms {
			if strings.Contains(text, t) {
				found++
			}
		}
		if 2*found >= len(terms) || found >= 3 {
			return true
		}
	}
	return false
}

// contentTerms garde les mots porteurs d'une question, sans accents ni
// marque du pluriel, sans les mots vides courants en français et en anglais.
func contentTerms(q string) []string {
	var out []string
	seen := map[string]bool{}
	for _, w := range strings.FieldsFunc(fold(q), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if len(w) < 3 || stopWords[w] {
			continue
		}
		if len(w) > 4 {
			w = strings.TrimRight(w, "sx")
		}
		if !seen[w] {
			seen[w] = true
			out = append(out, w)
		}
	}
	return out
}

func fold(s string) string { return accents.Replace(strings.ToLower(s)) }

var stopWords = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`
		les des une est sont pour par avec dans sur sous mon mes ton tes son ses notre nos votre vos leur leurs
		que qui quoi quel quelle quels quelles comment pourquoi quand combien ou est-ce faire fait faut peut
		peux puis veux voudrais aux cette ces cet celui celle ceux elle elles ils nous vous lui moi toi
		pas plus moins tres bien tout tous toute toutes etre avoir ont avez avons suis etes sera
		the and for with from that this these those what which who whom whose when where why how
		does did done can could would should will shall have has had are was were been being
		you your yours our ours their theirs its his her him she they them into onto about there here
		not any all some more most much many very just also than then`) {
		m[w] = true
	}
	return m
}()
