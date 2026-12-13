package kb

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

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
// modèle rédige à partir des fiches trouvées, en citant ses sources. Sans
// modèle, ou s'il ne répond pas, Ask renvoie la fiche la plus pertinente.
// La question est journalisée comme une recherche ; si la base n'a pas la
// réponse, elle compte comme une recherche sans bonne réponse (carte des
// sujets et trous).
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

	if len(docs) == 0 {
		ans.Mode, ans.Answer = "best_match", "La base ne contient rien sur ce sujet."
		k.LogQuery(question, source, nil)
		return ans, nil
	}

	if k.Agent != nil {
		passages := make([]agent.Passage, len(docs))
		for i, d := range docs {
			body := d.Body
			if r := []rune(body); len(r) > askBodyChars {
				body = string(r[:askBodyChars]) + "…"
			}
			passages[i] = agent.Passage{Title: d.Title, Body: body}
		}
		r, err := k.Agent.Answer(ctx, question, passages)
		if err == nil {
			ans.Mode, ans.Found = "llm", r.Found
			used := map[int]bool{}
			for _, n := range r.Used {
				used[n] = true
				ans.Sources = append(ans.Sources, src(docs[n-1]))
			}
			// [2] devient [facturation/resilier] : la citation reste valable
			// hors de cette réponse.
			ans.Answer = citation.ReplaceAllStringFunc(r.Answer, func(m string) string {
				n, _ := strconv.Atoi(m[1 : len(m)-1])
				if n < 1 || n > len(docs) {
					return ""
				}
				return "[" + docs[n-1].ID + "]"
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
