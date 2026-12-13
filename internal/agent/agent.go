package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// Entry est une fiche proposée par l'agent.
type Entry struct {
	Title   string   `json:"title"`
	Aliases []string `json:"aliases"`
	Tags    []string `json:"tags"`
	Lang    string   `json:"lang"`
	Product string   `json:"product"`
	Body    string   `json:"body"`
}

// Question est une information manquante ou contradictoire à faire trancher par un humain.
type Question struct {
	Question string `json:"question"`
	Context  string `json:"context"`
}

type Extraction struct {
	Entries   []Entry    `json:"entries"`
	Questions []Question `json:"questions"`
}

// Candidate est une fiche existante proche d'une proposition.
type Candidate struct {
	ID      string   `json:"id"`
	Title   string   `json:"title"`
	Aliases []string `json:"aliases,omitempty"`
	Body    string   `json:"body"`
}

type Decision struct {
	Decision string `json:"decision"` // new | duplicate | merge
	Target   string `json:"target"`
	Body     string `json:"body"` // corps fusionné si merge
	Reason   string `json:"reason"`
}

type Agent struct {
	LLM *Client
}

const extractPrompt = `You turn raw support material (tickets, notes, emails, docs) into knowledge-base entries.

Rules:
- Use only facts present in the input. Never invent or generalize beyond it.
- One entry answers one question a customer or support agent would ask. The answer must be complete and understandable on its own.
- Write in the language of the input.
- Remove personal data: names of customers, emails, phone numbers, account or ticket ids.
- Skip content that has no reusable value (greetings, one-off account issues).
- When the input lacks information needed for a correct answer, or contradicts itself, add a question for a human instead of guessing.

Return only JSON:
{"entries":[{"title":"the canonical question","aliases":["3 to 6 other ways people ask it, with synonyms"],"tags":["1 to 4 short lowercase topics"],"lang":"fr","product":"","body":"markdown answer"}],
 "questions":[{"question":"what a human must clarify","context":"why, quoting the input briefly"}]}`

const judgePrompt = `You maintain a knowledge base. Compare a proposed entry with existing entries.

Return only JSON: {"decision":"new|duplicate|merge","target":"id of the existing entry, empty if new","body":"merged markdown body, only for merge","reason":"one sentence"}

- duplicate: an existing entry already answers the same question with the same information.
- merge: same question, but the proposal adds or corrects information. Write a merged body that keeps every correct piece of information from both. If they contradict each other, keep the existing wording and name the contradiction in reason.
- new: the proposal answers a different question.`

func (a *Agent) Extract(ctx context.Context, raw string) (Extraction, error) {
	var x Extraction
	err := a.LLM.JSON(ctx, extractPrompt, raw, &x)
	return x, err
}

// Judge décide si une proposition est nouvelle, en double, ou à fusionner.
// Une cible inconnue est traitée comme "new" pour ne jamais écrire au mauvais endroit.
func (a *Agent) Judge(ctx context.Context, e Entry, candidates []Candidate) (Decision, error) {
	payload, _ := json.MarshalIndent(map[string]any{"proposal": e, "existing": candidates}, "", "  ")
	var d Decision
	if err := a.LLM.JSON(ctx, judgePrompt, string(payload), &d); err != nil {
		return d, err
	}
	d.Decision = strings.ToLower(strings.TrimSpace(d.Decision))
	valid := false
	for _, c := range candidates {
		if c.ID == d.Target {
			valid = true
		}
	}
	if (d.Decision == "merge" || d.Decision == "duplicate") && !valid {
		d.Decision, d.Target = "new", ""
	}
	if d.Decision == "merge" && strings.TrimSpace(d.Body) == "" {
		d.Decision, d.Target = "new", ""
	}
	if d.Decision != "merge" && d.Decision != "duplicate" {
		d.Decision, d.Target, d.Body = "new", "", ""
	}
	return d, nil
}

const namePrompt = `You name a group of knowledge-base entries for a topic map.

You receive the titles of entries that belong together. Return only JSON: {"name":"..."}

- 1 to 4 words, in the language of the titles, no final punctuation.
- Name what the entries have in common, as a support team would label it (e.g. "Facturation", "Export des factures").
- For a broad group, name the theme; for a narrow group, name the precise subject.`

// NameTopic donne un nom court à un groupe de fiches, d'après leurs titres.
func (a *Agent) NameTopic(ctx context.Context, titles []string) (string, error) {
	var out struct {
		Name string `json:"name"`
	}
	if err := a.LLM.JSON(ctx, namePrompt, strings.Join(titles, "\n"), &out); err != nil {
		return "", err
	}
	name := strings.TrimSpace(strings.Trim(out.Name, ".\"«» "))
	if name == "" {
		return "", fmt.Errorf("nom de sujet vide")
	}
	if r := []rune(name); len(r) > 48 {
		name = string(r[:48])
	}
	return name, nil
}

// Passage est une fiche donnée au modèle pour répondre.
type Passage struct {
	Title string
	Body  string
}

// Reply est la réponse rédigée par le modèle. Used numérote les passages
// effectivement utilisés, à partir de 1.
type Reply struct {
	Answer string `json:"answer"`
	Used   []int  `json:"used"`
	Found  bool   `json:"found"`
}

const answerPrompt = `You answer a question using only the numbered knowledge-base entries you are given.

Return only JSON: {"answer":"...","used":[1,3],"found":true}

- answer: the best answer to the question, in the language of the question, in Markdown. Complete enough to act on, without filler. Cite the entries you rely on with their numbers in brackets, like [1] or [2][3], right after the sentence they support.
- Use only facts stated in the entries. Never add facts from general knowledge, never guess.
- If entries contradict each other, say so and cite both.
- If the entries only partly answer, answer that part and say plainly what is missing.
- If no entry answers the question, set found to false and say in one sentence that the knowledge base does not contain the answer; leave used empty.
- used: the numbers of the entries cited in answer.`

// Answer rédige la réponse à question à partir des passages.
func (a *Agent) Answer(ctx context.Context, question string, passages []Passage) (Reply, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "Question: %s\n\nEntries:\n", question)
	for i, p := range passages {
		fmt.Fprintf(&b, "\n[%d] %s\n%s\n", i+1, p.Title, p.Body)
	}
	var r Reply
	if err := a.LLM.JSON(ctx, answerPrompt, b.String(), &r); err != nil {
		return r, err
	}
	r.Answer = strings.TrimSpace(r.Answer)
	if r.Answer == "" {
		return r, fmt.Errorf("réponse vide")
	}
	seen := map[int]bool{}
	used := r.Used[:0]
	for _, n := range r.Used {
		if n >= 1 && n <= len(passages) && !seen[n] {
			seen[n] = true
			used = append(used, n)
		}
	}
	r.Used = used
	if !r.Found {
		r.Used = nil
	}
	return r, nil
}
