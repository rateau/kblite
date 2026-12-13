package server

import (
	"context"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/rateau/kblite/internal/agent"
	"github.com/rateau/kblite/internal/kb"
)

const instructions = `Base de connaissances, faite de fiches (une question, une réponse validée) et de
mémoires (notes courtes, un fait chacune, dont l'id commence par memories/). Pour répondre à une question :
appelle search avec la question ou des mots-clés (plusieurs essais avec des synonymes si besoin), puis get sur
les résultats pertinents et réponds à partir de leur contenu en citant leur id. Pour garder un fait utile pour
plus tard (une décision, une préférence, un contexte), appelle remember. Pour ajouter une réponse complète à
une question, appelle propose.`

type searchIn struct {
	Query   string `json:"query" jsonschema:"mots-clés ou question"`
	Lang    string `json:"lang,omitempty" jsonschema:"filtre de langue, ex. fr"`
	Product string `json:"product,omitempty" jsonschema:"filtre de produit"`
	Tag     string `json:"tag,omitempty" jsonschema:"filtre de tag"`
	Kind    string `json:"kind,omitempty" jsonschema:"doc pour les fiches seulement, memory pour les mémoires seulement"`
	Limit   int    `json:"limit,omitempty" jsonschema:"nombre de résultats, 10 par défaut"`
}

type hitsOut struct {
	Results []kb.Hit `json:"results"`
}

type getIn struct {
	ID string `json:"id" jsonschema:"identifiant de la fiche ou de la mémoire, tel que renvoyé par search"`
}

type listIn struct {
	Lang    string `json:"lang,omitempty"`
	Product string `json:"product,omitempty"`
	Tag     string `json:"tag,omitempty"`
	Kind    string `json:"kind,omitempty" jsonschema:"doc ou memory"`
}

type rememberIn struct {
	Text  string   `json:"text" jsonschema:"le fait à retenir, en une à quelques phrases autonomes"`
	Title string   `json:"title,omitempty" jsonschema:"titre court ; tiré du texte s'il est absent"`
	Tags  []string `json:"tags,omitempty"`
}

type rememberOut struct {
	ID      string `json:"id"`
	Existed bool   `json:"existed"` // vrai si une mémoire identique existait déjà
}

type proposeIn struct {
	Title   string   `json:"title" jsonschema:"la question à laquelle la fiche répond"`
	Body    string   `json:"body" jsonschema:"la réponse en Markdown"`
	Aliases []string `json:"aliases,omitempty" jsonschema:"autres formulations de la question"`
	Tags    []string `json:"tags,omitempty"`
	Lang    string   `json:"lang,omitempty"`
	Product string   `json:"product,omitempty"`
}

type askIn struct {
	Question string `json:"question" jsonschema:"la question, en langage naturel"`
	Lang     string `json:"lang,omitempty" jsonschema:"filtrer par langue"`
	Product  string `json:"product,omitempty" jsonschema:"filtrer par produit"`
	Tag      string `json:"tag,omitempty" jsonschema:"filtrer par tag"`
	Kind     string `json:"kind,omitempty" jsonschema:"doc ou memory"`
}

type proposeOut struct {
	Status  string `json:"status"` // queued | published | duplicate
	InboxID string `json:"inbox_id,omitempty"`
	DocID   string `json:"doc_id,omitempty"`
	Kind    string `json:"kind,omitempty"`
	Target  string `json:"target,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

func NewMCP(k *kb.KB, version string) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "kb", Version: version}, &mcp.ServerOptions{Instructions: instructions})

	mcp.AddTool(s, &mcp.Tool{
		Name: "search",
		Description: "Cherche dans la base, par mots-clés et par le sens quand c'est activé. Accepte une question " +
			"en langage naturel. Renvoie les fiches les plus pertinentes avec un extrait (passages trouvés entre **) ; " +
			"match indique si la fiche a été trouvée par les mots, par le sens ou les deux.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in searchIn) (*mcp.CallToolResult, hitsOut, error) {
		hits, err := k.Search(ctx, in.Query, kb.Filter{Lang: in.Lang, Product: in.Product, Tag: in.Tag, Kind: in.Kind}, in.Limit)
		if err == nil {
			k.LogQuery(in.Query, kb.SourceMCP, hits)
		}
		return nil, hitsOut{Results: hits}, err
	})

	mcp.AddTool(s, &mcp.Tool{
		Name: "ask",
		Description: "Pose une question à la base et renvoie la meilleure réponse, rédigée uniquement à partir des fiches " +
			"et des mémoires, avec ses sources (identifiants entre crochets dans le texte, détail avec get). found vaut " +
			"false quand la base ne contient pas la réponse : ne pas inventer dans ce cas. Pour une liste de fiches à " +
			"lire soi-même, utiliser search.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in askIn) (*mcp.CallToolResult, kb.Answer, error) {
		a, err := k.Ask(ctx, in.Question, kb.SourceMCP, kb.Filter{Lang: in.Lang, Product: in.Product, Tag: in.Tag, Kind: in.Kind})
		return nil, a, err
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get",
		Description: "Renvoie une fiche ou une mémoire complète.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in getIn) (*mcp.CallToolResult, kb.Doc, error) {
		d, ok, err := k.Store.Get(in.ID)
		if err == nil && !ok {
			err = fmt.Errorf("fiche introuvable : %s", in.ID)
		}
		return nil, d, err
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "list",
		Description: "Liste les fiches et les mémoires (id, titre, tags), avec filtres optionnels.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in listIn) (*mcp.CallToolResult, hitsOut, error) {
		hits, err := k.Store.List(kb.Filter{Lang: in.Lang, Product: in.Product, Tag: in.Tag, Kind: in.Kind})
		return nil, hitsOut{Results: hits}, err
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "propose",
		Description: proposeDescription(k.Cfg.AgentsPublish),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in proposeIn) (*mcp.CallToolResult, proposeOut, error) {
		it, dup, err := k.Propose(ctx, agent.Entry{
			Title: in.Title, Body: in.Body, Aliases: in.Aliases, Tags: in.Tags, Lang: in.Lang, Product: in.Product,
		}, "mcp")
		if err != nil {
			return nil, proposeOut{}, err
		}
		if dup != nil {
			return nil, proposeOut{Status: "duplicate", Target: dup.Target, Reason: dup.Reason}, nil
		}
		if k.Cfg.AgentsPublish && it.Kind == kb.KindNew {
			docID, err := k.Approve(it.ID, kb.Edits{})
			if err != nil {
				return nil, proposeOut{}, err
			}
			return nil, proposeOut{Status: "published", DocID: docID, Kind: it.Kind, Reason: it.Reason}, nil
		}
		return nil, proposeOut{Status: "queued", InboxID: it.ID, Kind: it.Kind, Target: it.Target, Reason: it.Reason}, nil
	})

	mcp.AddTool(s, &mcp.Tool{
		Name: "remember",
		Description: "Enregistre une mémoire : un fait court à retrouver plus tard (décision, préférence, contexte). " +
			"Elle est écrite tout de suite, sans validation, et devient cherchable avec search. " +
			"Un texte identique à une mémoire existante n'est pas dupliqué.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in rememberIn) (*mcp.CallToolResult, rememberOut, error) {
		id, existed, err := k.Remember(in.Text, in.Title, in.Tags, "mcp")
		return nil, rememberOut{ID: id, Existed: existed}, err
	})

	mcp.AddTool(s, &mcp.Tool{
		Name: "topics",
		Description: "Renvoie la carte des sujets de la base : thèmes et sous-sujets, avec leurs fiches, la demande " +
			"(recherches des 30 derniers jours) et le nombre de recherches restées sans bonne réponse.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, topicsOut, error) {
		a, err := k.LoadAnalysis()
		out := topicsOut{Topics: []mcpTopic{}}
		if err != nil || a == nil {
			return nil, out, err
		}
		out.ComputedAt = a.ComputedAt
		for _, t := range a.Topics {
			mt := mcpTopic{mcpSubtopic: subtopic(t)}
			for _, c := range t.Children {
				mt.Subtopics = append(mt.Subtopics, subtopic(c))
			}
			out.Topics = append(out.Topics, mt)
		}
		return nil, out, nil
	})

	mcp.AddTool(s, &mcp.Tool{
		Name: "gaps",
		Description: "Renvoie les trous de la base : recherches fréquentes sans bonne réponse, questions de l'agent " +
			"restées sans réponse, sujets très demandés mais mal couverts. Utile pour savoir quelles fiches proposer.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, gapsOut, error) {
		a, err := k.LoadAnalysis()
		if err != nil || a == nil {
			return nil, gapsOut{Gaps: []kb.Gap{}}, err
		}
		return nil, gapsOut{ComputedAt: a.ComputedAt, Gaps: a.Gaps}, nil
	})

	return s
}

// Le schéma de sortie MCP ne peut pas être récursif : la carte y est donnée
// sur ses deux niveaux, thèmes et sous-sujets.
type topicsOut struct {
	ComputedAt string     `json:"computed_at,omitempty"`
	Topics     []mcpTopic `json:"topics"`
}

type mcpSubtopic struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Docs       []string `json:"docs"`
	Demand     int      `json:"demand" jsonschema:"recherches des 30 derniers jours"`
	Unanswered int      `json:"unanswered" jsonschema:"dont sans bonne réponse"`
}

type mcpTopic struct {
	mcpSubtopic
	Subtopics []mcpSubtopic `json:"subtopics,omitempty"`
}

func subtopic(t *kb.Topic) mcpSubtopic {
	return mcpSubtopic{ID: t.ID, Name: t.Name, Docs: t.Docs, Demand: t.Demand, Unanswered: t.Unanswered}
}

type gapsOut struct {
	ComputedAt string   `json:"computed_at,omitempty"`
	Gaps       []kb.Gap `json:"gaps"`
}

func proposeDescription(agentsPublish bool) string {
	if agentsPublish {
		return "Ajoute une fiche (une question et sa réponse complète). Elle est d'abord comparée aux fiches existantes : " +
			"un doublon n'est pas écrit, une fiche nouvelle est publiée tout de suite, une mise à jour d'une fiche existante " +
			"attend la relecture d'un humain."
	}
	return "Propose une nouvelle fiche ou une correction. Rien n'est publié directement : " +
		"la proposition est vérifiée contre les doublons puis relue par un humain."
}
