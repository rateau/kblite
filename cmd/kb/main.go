package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/rateau/kblite/internal/kb"
	"github.com/rateau/kblite/internal/server"
)

var version = "dev"

const usage = `kb : base de connaissances pour humains et agents

Usage : kb [-root dossier] <commande>

  init                      crée une base dans le dossier courant (ou -root)
      -encrypt              chiffrée (identité par défaut, ou -recipient kbpub1…)
  resync                    réindexe docs/ après des modifications à la main
  add <fichier|url|->       confie du texte brut à l'agent (- = entrée standard)
      -source <texte>       d'où vient le texte (ticket, page…)
  ask <question>            la meilleure réponse, rédigée avec ses sources (-json)
  search <mots>             cherche dans la base (-lang, -product, -tag, -n)
  show <id>                 affiche une fiche ou une mémoire
  remember <texte|->        enregistre une mémoire, sans validation (-title, -tags a,b)
  analyze                   recalcule la carte des sujets et les trous
  gaps                      liste les trous de la dernière analyse
  inbox                     liste les propositions à valider
  inbox show <id>           affiche une proposition
  inbox approve <id>        publie (-answer "…" pour une question, -body fichier pour corriger)
  inbox reject <id>         rejette
  serve                     API REST (/api) et MCP HTTP (/mcp)
  mcp                       serveur MCP sur stdio, pour Claude, Cursor…

  encrypt                   chiffre une base en clair (ou termine une migration)
  keys                      liste les destinataires qui peuvent ouvrir la base
  keys new [-o fichier]     crée une identité et affiche sa clé publique
  keys public               affiche la clé publique des identités disponibles
  keys add <kbpub1…>        donne l'accès à un destinataire (-label nom)
  keys remove <empreinte>   retire un destinataire
  keys rotate               change la clé de données et rechiffre tout
  export <dossier>          copie les fiches et mémoires en clair, noms lisibles

  host create               crée la base d'un client, chiffrée, avec son token
      -dir, -domain         dossier des bases, domaine (<id>.<domaine>)
      -recipient kbpub1…    clé publique du client, pour qu'il ouvre sa base lui-même
  host serve                sert toutes les bases du dossier, une par sous-domaine
  host list                 liste les bases du dossier

  setup                     branche la base dans Claude Desktop, Claude Code et Cursor,
                            avec des consignes de mémoire automatique (-dry-run, -no-rules)
  doctor                    vérifie la base, les modèles et le serveur MCP (-offline)

  model pull [auteur/nom]   télécharge un modèle d'embeddings local (défaut :
                            minishlab/potion-multilingual-128M) ; puis
                            "embed": {"model": "local"} dans kb.json
  version

La base est cherchée dans -root, sinon dans $KB_ROOT, sinon dans le dossier courant.
Une base chiffrée s'ouvre avec KB_IDENTITY_KEY (clé kbsec1…), KB_IDENTITY (fichier),
ou l'identité par défaut (~/.config/kb/identity.key).
`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "erreur :", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	global := flag.NewFlagSet("kb", flag.ContinueOnError)
	global.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	root := global.String("root", os.Getenv("KB_ROOT"), "dossier de la base")
	if err := global.Parse(args); err != nil {
		return nil
	}
	if *root == "" {
		*root = "."
	}
	args = global.Args()
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return nil
	}
	cmd, args := args[0], args[1:]

	switch cmd {
	case "version":
		fmt.Println(version)
		return nil
	case "init":
		return cmdInit(*root, args)
	case "encrypt":
		return cmdEncrypt(*root, args)
	case "keys":
		return cmdKeys(*root, args)
	case "host":
		return cmdHost(args)
	case "model":
		return cmdModel(args)
	case "setup":
		return cmdSetup(*root, args)
	case "doctor":
		return cmdDoctor(*root, args)
	case "resync":
		return cmdResync(*root)
	case "help", "-h", "--help":
		fmt.Print(usage)
		return nil
	}

	k, err := kb.Open(*root)
	if err != nil {
		return err
	}
	defer k.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch cmd {
	case "add":
		return cmdAdd(ctx, k, args)
	case "search":
		return cmdSearch(ctx, k, args)
	case "ask":
		return cmdAsk(ctx, k, args)
	case "remember":
		return cmdRemember(ctx, k, args)
	case "analyze":
		a, err := k.Analyze(ctx)
		if err != nil {
			return err
		}
		printAnalysis(a)
	case "gaps":
		a, err := k.LoadAnalysis()
		if err != nil {
			return err
		}
		if a == nil {
			fmt.Println("Pas encore d'analyse : lance `kb analyze`.")
			return nil
		}
		printGaps(a)
	case "show":
		if len(args) != 1 {
			return errors.New("usage : kb show <id>")
		}
		d, ok, err := k.Store.Get(args[0])
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("fiche introuvable : %s", args[0])
		}
		os.Stdout.Write(d.Markdown())
	case "inbox":
		return cmdInbox(k, args)
	case "export":
		return cmdExport(k, args)
	case "serve":
		k.Store.SetBackgroundIndex(true)
		return server.Serve(ctx, k, version)
	case "mcp":
		k.Store.SetBackgroundIndex(true)
		go server.Background(ctx, k)
		return server.NewMCP(k, version).Run(ctx, &mcp.StdioTransport{})
	default:
		return fmt.Errorf("commande inconnue : %s (kb help)", cmd)
	}
	return nil
}

// cmdResync ouvre la base sans réindexation préalable, pour que le premier
// passage compte vraiment les fiches ajoutées.
func cmdResync(root string) error {
	k, err := kb.OpenWithoutResync(root)
	if err != nil {
		return err
	}
	defer k.Close()
	warnKeywordFallback(k)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	st, err := k.Resync()
	if err != nil {
		return err
	}
	fmt.Printf("%d ajoutée(s), %d modifiée(s), %d supprimée(s)\n", st.Added, st.Updated, st.Removed)
	if st.Sealed > 0 {
		fmt.Printf("%d fichier(s) déposé(s) en clair, chiffré(s) au passage\n", st.Sealed)
	}
	if k.Embedder != nil {
		n, err := k.SyncVectors(ctx)
		if err != nil {
			return err
		}
		fmt.Printf("%d vecteur(s) calculé(s)\n", n)
		t0 := time.Now()
		if n, err := k.Store.BuildVectorIndex(k.Embedder.Model); err != nil {
			return err
		} else if n > 0 {
			fmt.Printf("Index HNSW construit sur %d vecteurs en %v\n", n, time.Since(t0).Round(time.Second))
		}
	}
	return nil
}

func cmdAdd(ctx context.Context, k *kb.KB, args []string) error {
	fs := flag.NewFlagSet("add", flag.ContinueOnError)
	source := fs.String("source", "", "origine du texte")
	if err := fs.Parse(reorder(args)); err != nil || fs.NArg() != 1 {
		return errors.New("usage : kb add <fichier|url|-> [-source texte]")
	}
	arg := fs.Arg(0)
	raw, err := readInput(ctx, arg)
	if err != nil {
		return err
	}
	if *source == "" && arg != "-" {
		*source = arg
	}
	fmt.Fprintln(os.Stderr, "Analyse en cours…")
	res, err := k.Add(ctx, raw, *source)
	if err != nil {
		return err
	}
	for _, it := range res.Items {
		fmt.Printf("%-9s %s\n          %s\n", label(it.Kind), it.Doc.Title, it.ID)
	}
	for _, d := range res.Duplicates {
		fmt.Printf("%-9s %s (déjà couvert par %s)\n", "doublon", d.Title, d.Target)
	}
	fmt.Printf("\n%d proposition(s) à valider : kb inbox.\n", len(res.Items))
	return nil
}

func printAnalysis(a *kb.Analysis) {
	mode := a.ModeWhy
	if mode == "" {
		mode = "regroupés par le sens"
		if a.Mode == "tags" {
			mode = "regroupés par tag"
		}
	}
	fmt.Printf("%d fiches, %d recherches sur %d jours, sujets %s\n\n", a.Docs, a.Queries, a.WindowDays, mode)
	for _, t := range a.Topics {
		fmt.Printf("%-40s %3d fiches  %4d recherches  %s\n", t.Name, len(t.Docs), t.Demand, coverage(t))
		for _, c := range t.Children {
			fmt.Printf("  %-38s %3d fiches  %4d recherches  %s\n", c.Name, len(c.Docs), c.Demand, coverage(c))
		}
	}
	if a.Unclassified > 0 {
		fmt.Printf("%-40s %14d recherches\n", "(hors sujets)", a.Unclassified)
	}
	fmt.Println()
	printGaps(a)
}

func coverage(t *kb.Topic) string {
	if t.Demand == 0 {
		return ""
	}
	return fmt.Sprintf("%d %% sans bonne réponse", t.Unanswered*100/t.Demand)
}

func printGaps(a *kb.Analysis) {
	if len(a.Gaps) == 0 {
		fmt.Println("Aucun trou repéré.")
		return
	}
	label := map[string]string{"search": "recherche", "question": "question", "topic": "sujet"}
	fmt.Printf("%d trou(s) :\n", len(a.Gaps))
	for _, g := range a.Gaps {
		fmt.Printf("  %-9s %3d×  %s", label[g.Kind], g.Count, g.Label)
		if g.TopicName != "" && g.Kind != "topic" {
			fmt.Printf("  [%s]", g.TopicName)
		}
		fmt.Println()
	}
}

func cmdRemember(ctx context.Context, k *kb.KB, args []string) error {
	fs := flag.NewFlagSet("remember", flag.ContinueOnError)
	title := fs.String("title", "", "titre court")
	tags := fs.String("tags", "", "tags séparés par des virgules")
	replaces := fs.String("replaces", "", "mémoires que ce fait remplace, séparées par des virgules")
	if err := fs.Parse(reorder(args)); err != nil || fs.NArg() == 0 {
		return errors.New(`usage : kb remember "le fait à retenir" [-title titre] [-tags a,b] [-replaces memories/…]`)
	}
	text := strings.Join(fs.Args(), " ")
	if text == "-" {
		b, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		text = string(b)
	}
	var tagList []string
	for _, t := range strings.Split(*tags, ",") {
		if t = strings.TrimSpace(t); t != "" {
			tagList = append(tagList, t)
		}
	}
	var rep []string
	for _, r := range strings.Split(*replaces, ",") {
		if r = strings.TrimSpace(r); r != "" {
			rep = append(rep, r)
		}
	}
	res, err := k.Remember(ctx, kb.Memory{Text: text, Title: *title, Tags: tagList, Source: "cli", Replaces: rep})
	if err != nil {
		return err
	}
	if res.Existed {
		fmt.Printf("Déjà en mémoire : docs/%s.md\n", res.ID)
		return nil
	}
	fmt.Printf("Mémoire enregistrée : docs/%s.md\n", res.ID)
	for _, old := range res.Replaced {
		fmt.Printf("  remplace %s, gardée dans l'historique\n", old)
	}
	return nil
}

func cmdAsk(ctx context.Context, k *kb.KB, args []string) error {
	fs := flag.NewFlagSet("ask", flag.ContinueOnError)
	var f kb.Filter
	fs.StringVar(&f.Lang, "lang", "", "")
	fs.StringVar(&f.Product, "product", "", "")
	fs.StringVar(&f.Tag, "tag", "", "")
	asJSON := fs.Bool("json", false, "sortie JSON")
	if err := fs.Parse(reorder(args)); err != nil || fs.NArg() == 0 {
		return errors.New("usage : kb ask <question> [-lang fr] [-product x] [-tag y] [-json]")
	}
	a, err := k.Ask(ctx, strings.Join(fs.Args(), " "), kb.SourceCLI, f)
	if err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(a)
	}
	fmt.Println(a.Answer)
	if a.Warning != "" {
		fmt.Printf("\n(%s)\n", a.Warning)
	}
	if len(a.Sources) > 0 {
		fmt.Println("\nSources :")
		for _, s := range a.Sources {
			fmt.Printf("  %s  %s\n", s.ID, s.Title)
		}
	}
	if len(a.Related) > 0 {
		fmt.Println("\nVoir aussi :")
		for _, s := range a.Related {
			fmt.Printf("  %s  %s\n", s.ID, s.Title)
		}
	}
	return nil
}

func warnKeywordFallback(k *kb.KB) {
	if err := k.Cfg.CheckLLM(); err != nil {
		fmt.Fprintf(os.Stderr, "attention : %v ; recherche par mots-clés seulement\n", err)
	}
	if err := k.Cfg.CheckEmbed(); err != nil {
		fmt.Fprintf(os.Stderr, "attention : %v ; recherche par mots-clés seulement\n", err)
	}
}

func cmdSearch(ctx context.Context, k *kb.KB, args []string) error {
	warnKeywordFallback(k)
	fs := flag.NewFlagSet("search", flag.ContinueOnError)
	var f kb.Filter
	fs.StringVar(&f.Lang, "lang", "", "")
	fs.StringVar(&f.Product, "product", "", "")
	fs.StringVar(&f.Tag, "tag", "", "")
	fs.BoolVar(&f.History, "history", false, "inclure les mémoires remplacées")
	n := fs.Int("n", 5, "nombre de résultats")
	if err := fs.Parse(reorder(args)); err != nil || fs.NArg() == 0 {
		return errors.New("usage : kb search <mots> [-lang fr] [-product x] [-tag y] [-n 5] [-history]")
	}
	hits, err := k.Search(ctx, strings.Join(fs.Args(), " "), f, *n)
	if err != nil {
		return err
	}
	if len(hits) == 0 {
		fmt.Println("Aucune fiche trouvée.")
	}
	for _, h := range hits {
		how := map[string]string{"keyword": "mots-clés", "semantic": "sens", "both": "mots-clés + sens"}[h.Match]
		fmt.Printf("%s\n  %s  (%s)\n  %s\n\n", h.Title, h.ID, how, strings.ReplaceAll(h.Snippet, "\n", " "))
	}
	return nil
}

func cmdInbox(k *kb.KB, args []string) error {
	if len(args) == 0 {
		items, err := k.Inbox()
		if err != nil {
			return err
		}
		if len(items) == 0 {
			fmt.Println("Rien à valider.")
		}
		for _, it := range items {
			fmt.Printf("%-9s %s\n          %s\n", label(it.Kind), it.Doc.Title, it.ID)
		}
		return nil
	}
	sub, rest := args[0], args[1:]
	fs := flag.NewFlagSet("inbox", flag.ContinueOnError)
	answer := fs.String("answer", "", "réponse à une question")
	bodyFile := fs.String("body", "", "fichier contenant le texte corrigé")
	if err := fs.Parse(reorder(rest)); err != nil || fs.NArg() != 1 {
		return errors.New("usage : kb inbox show|approve|reject <id>")
	}
	id := fs.Arg(0)
	switch sub {
	case "show":
		it, err := k.InboxItem(id)
		if err != nil {
			return err
		}
		fmt.Printf("%s : %s\n", label(it.Kind), it.Doc.Title)
		if it.Target != "" {
			fmt.Printf("fiche visée : %s\n", it.Target)
		}
		if it.Reason != "" {
			fmt.Printf("raison : %s\n", it.Reason)
		}
		if it.Current != nil {
			fmt.Printf("\n--- actuel\n%s\n", it.Current.Body)
		}
		fmt.Printf("\n--- proposé\n%s\n", it.Doc.Body)
	case "approve":
		body := ""
		if *bodyFile != "" {
			b, err := os.ReadFile(*bodyFile)
			if err != nil {
				return err
			}
			body = string(b)
		}
		docID, err := k.Approve(id, kb.Edits{Body: body, Answer: *answer})
		if err != nil {
			return err
		}
		fmt.Printf("Publié : docs/%s.md\n", docID)
	case "reject":
		if err := k.Reject(id); err != nil {
			return err
		}
		fmt.Println("Rejeté.")
	default:
		return fmt.Errorf("sous-commande inconnue : inbox %s", sub)
	}
	return nil
}

func label(kind string) string {
	switch kind {
	case kb.KindNew:
		return "nouvelle"
	case kb.KindMerge:
		return "fusion"
	case kb.KindQuestion:
		return "question"
	}
	return kind
}

// reorder place les drapeaux avant les arguments, pour accepter
// "kb add ticket.txt -source x" comme "kb add -source x ticket.txt".
func reorder(args []string) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") && a != "-" {
			flags = append(flags, a)
			if !strings.Contains(a, "=") && i+1 < len(args) {
				flags = append(flags, args[i+1])
				i++
			}
			continue
		}
		pos = append(pos, a)
	}
	return append(flags, pos...)
}

func readInput(ctx context.Context, arg string) (string, error) {
	switch {
	case arg == "-":
		b, err := io.ReadAll(os.Stdin)
		return string(b), err
	case strings.HasPrefix(arg, "http://") || strings.HasPrefix(arg, "https://"):
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, arg, nil)
		if err != nil {
			return "", err
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return "", fmt.Errorf("%s : HTTP %d", arg, resp.StatusCode)
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, 5<<20))
		if err != nil {
			return "", err
		}
		if strings.Contains(resp.Header.Get("Content-Type"), "html") {
			return htmlToText(string(b)), nil
		}
		return string(b), nil
	default:
		b, err := os.ReadFile(arg)
		return string(b), err
	}
}

var (
	reDrop   = regexp.MustCompile(`(?is)<(script|style|nav|footer|header|svg)\b.*?</(script|style|nav|footer|header|svg)>`)
	reBreak  = regexp.MustCompile(`(?i)<(br|/p|/li|/h[1-6]|/div|/tr)\b[^>]*>`)
	reTag    = regexp.MustCompile(`<[^>]+>`)
	reBlanks = regexp.MustCompile(`\n[ \t]*(\n[ \t]*)+`)
)

// htmlToText suffit pour une page d'aide ou un article ; l'agent fait le tri.
func htmlToText(s string) string {
	s = reDrop.ReplaceAllString(s, " ")
	s = reBreak.ReplaceAllString(s, "\n")
	s = reTag.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	s = reBlanks.ReplaceAllString(s, "\n\n")
	return strings.TrimSpace(s)
}
