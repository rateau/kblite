package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/rateau/kblite/internal/kb"
)

// Handler expose l'API REST sous /api et le MCP sous /mcp. kblite n'a pas
// d'interface : memor.to en est une, construite sur cette API. La racine
// décrit simplement le service.
func Handler(k *kb.KB, version string) http.Handler {
	api := http.NewServeMux()

	api.HandleFunc("GET /api/search", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		limit, _ := strconv.Atoi(q.Get("limit"))
		hits, err := k.Search(r.Context(), q.Get("q"), filter(r), limit)
		if err == nil && q.Get("log") != "0" {
			k.LogQuery(q.Get("q"), kb.SourceAPI, hits)
		}
		reply(w, hits, err)
	})

	// La meilleure réponse à une question, rédigée à partir des fiches avec
	// leurs sources (ou la meilleure fiche sans modèle).
	api.HandleFunc("POST /api/ask", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Question string `json:"question"`
			Lang     string `json:"lang"`
			Product  string `json:"product"`
			Tag      string `json:"tag"`
			Kind     string `json:"kind"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
			reply(w, nil, fmt.Errorf("%w : JSON attendu {\"question\": \"…\"}", kb.ErrInvalid))
			return
		}
		a, err := k.Ask(r.Context(), in.Question, kb.SourceAPI, kb.Filter{Lang: in.Lang, Product: in.Product, Tag: in.Tag, Kind: in.Kind})
		reply(w, a, err)
	})
	api.HandleFunc("GET /api/ask", func(w http.ResponseWriter, r *http.Request) {
		a, err := k.Ask(r.Context(), r.URL.Query().Get("q"), kb.SourceAPI, filter(r))
		reply(w, a, err)
	})

	api.HandleFunc("GET /api/map", func(w http.ResponseWriter, r *http.Request) {
		a, err := k.LoadAnalysis()
		if a == nil && err == nil {
			reply(w, map[string]any{"computed_at": nil, "topics": []any{}, "gaps": []any{}}, nil)
			return
		}
		reply(w, a, err)
	})

	api.HandleFunc("POST /api/analyze", func(w http.ResponseWriter, r *http.Request) {
		a, err := k.Analyze(r.Context())
		reply(w, a, err)
	})

	api.HandleFunc("POST /api/gaps/dismiss", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Key string `json:"key"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		reply(w, map[string]bool{"ok": true}, k.DismissGap(in.Key))
	})

	api.HandleFunc("GET /api/docs", func(w http.ResponseWriter, r *http.Request) {
		hits, err := k.Store.List(filter(r))
		reply(w, hits, err)
	})

	api.HandleFunc("GET /api/docs/{id...}", func(w http.ResponseWriter, r *http.Request) {
		d, ok, err := k.Store.Get(r.PathValue("id"))
		if err == nil && !ok {
			err = fmt.Errorf("%w : fiche %s", kb.ErrNotFound, r.PathValue("id"))
		}
		reply(w, d, err)
	})

	// "dir" range la fiche dans un dossier de docs/ (créé au besoin).
	api.HandleFunc("POST /api/docs", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			kb.Doc
			Dir string `json:"dir"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			http.Error(w, `JSON attendu : {"title": "...", "body": "...", "tags": [...], "dir": "..."}`, http.StatusBadRequest)
			return
		}
		id, err := k.CreateDocIn(in.Dir, in.Doc)
		reply(w, map[string]string{"id": id}, err)
	})

	api.HandleFunc("POST /api/memories", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Text     string   `json:"text"`
			Title    string   `json:"title"`
			Tags     []string `json:"tags"`
			Replaces []string `json:"replaces"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			http.Error(w, `JSON attendu : {"text": "...", "title": "...", "tags": [...], "replaces": [...]}`, http.StatusBadRequest)
			return
		}
		res, err := k.Remember(r.Context(), kb.Memory{Text: in.Text, Title: in.Title, Tags: in.Tags, Source: "web", Replaces: in.Replaces})
		reply(w, res, err)
	})

	// Fichiers bruts de docs/, en-tête compris.
	api.HandleFunc("GET /api/files", func(w http.ResponseWriter, r *http.Request) {
		files, err := k.Files()
		reply(w, files, err)
	})

	api.HandleFunc("GET /api/files/{id...}", func(w http.ResponseWriter, r *http.Request) {
		content, err := k.ReadFile(r.PathValue("id"))
		reply(w, map[string]string{"id": r.PathValue("id"), "content": content}, err)
	})

	api.HandleFunc("PUT /api/files/{id...}", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Content string `json:"content"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&in); err != nil {
			http.Error(w, `JSON attendu : {"content": "..."}`, http.StatusBadRequest)
			return
		}
		reply(w, map[string]bool{"ok": true}, k.WriteFile(r.PathValue("id"), in.Content))
	})

	api.HandleFunc("DELETE /api/files/{id...}", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]bool{"ok": true}, k.DeleteFile(r.PathValue("id")))
	})

	api.HandleFunc("POST /api/add", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Text   string `json:"text"`
			Source string `json:"source"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			http.Error(w, "JSON attendu : {\"text\": \"...\", \"source\": \"...\"}", http.StatusBadRequest)
			return
		}
		res, err := k.Add(r.Context(), in.Text, in.Source)
		reply(w, res, err)
	})

	api.HandleFunc("GET /api/facets", func(w http.ResponseWriter, r *http.Request) {
		f, err := k.Store.Facets()
		reply(w, f, err)
	})

	api.HandleFunc("GET /api/inbox", func(w http.ResponseWriter, r *http.Request) {
		items, err := k.Inbox()
		reply(w, items, err)
	})

	api.HandleFunc("POST /api/inbox/{id}/approve", func(w http.ResponseWriter, r *http.Request) {
		var in kb.Edits
		_ = json.NewDecoder(r.Body).Decode(&in)
		id, err := k.Approve(r.PathValue("id"), in)
		reply(w, map[string]string{"doc": id}, err)
	})

	api.HandleFunc("POST /api/inbox/{id}/reject", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]bool{"ok": true}, k.Reject(r.PathValue("id")))
	})

	api.HandleFunc("POST /api/resync", func(w http.ResponseWriter, r *http.Request) {
		st, err := k.Resync()
		if err == nil {
			_, err = k.SyncVectors(r.Context())
		}
		reply(w, st, err)
	})

	srv := NewMCP(k, version)
	// La protection du SDK contre le DNS rebinding refuse, sur une écoute
	// locale, tout nom d'hôte qui n'est pas localhost : elle bloquerait un
	// serveur derrière un proxy inverse (Caddy, nginx) ou servi sur
	// <id>.kblite.ai. Elle protège un serveur local sans authentification ;
	// quand un token est exigé, une page piégée ne peut rien appeler sans lui.
	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv },
		&mcp.StreamableHTTPOptions{DisableLocalhostProtection: k.Cfg.Token != ""})

	root := http.NewServeMux()
	root.Handle("/api/", auth(k.Cfg.Token, api))
	root.Handle("/mcp", auth(k.Cfg.Token, mcpHandler))
	root.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]string{"name": "kblite", "version": version, "id": k.Cfg.ID, "api": "/api", "mcp": "/mcp"}, nil)
	})
	return root
}

// Background réindexe les fichiers modifiés à la main et calcule les
// vecteurs manquants, au démarrage puis toutes les 10 s, et lance la routine
// de nuit (carte des sujets et trous) à l'heure réglée.
func Background(ctx context.Context, k *kb.KB) {
	tick := func() {
		if st, err := k.Resync(); err != nil {
			log.Printf("resync : %v", err)
		} else if st != (kb.SyncStats{}) {
			log.Printf("resync : %d ajoutée(s), %d modifiée(s), %d supprimée(s)", st.Added, st.Updated, st.Removed)
		}
		if n, err := k.SyncVectors(ctx); err != nil {
			log.Printf("calcul des vecteurs : %v", err)
		} else if n > 0 {
			log.Printf("%d vecteur(s) calculé(s)", n)
		}
	}
	tick()
	nightly := func() {
		if now := time.Now(); k.NightlyDue(now) {
			go k.RunNightly(ctx, now)
		}
	}
	nightly()
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			tick()
			nightly()
		}
	}
}

// Serve démarre l'API REST et le MCP HTTP.
func Serve(ctx context.Context, k *kb.KB, version string) error {
	if k.Cfg.Token == "" && !loopback(k.Cfg.Listen) {
		return fmt.Errorf("écoute sur %s sans token : définis \"token\" dans kb.json (ou KB_TOKEN)", k.Cfg.Listen)
	}
	go Background(ctx, k)
	hs := &http.Server{Addr: k.Cfg.Listen, Handler: Handler(k, version), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		hs.Shutdown(sctx)
	}()
	mode := "mots-clés"
	if k.Embedder != nil {
		mode = "mots-clés + sens (" + k.Embedder.Model + ")"
	}
	log.Printf("kb sur http://%s  (API /api, MCP /mcp), recherche : %s", k.Cfg.Listen, mode)
	if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func auth(token string, next http.Handler) http.Handler {
	if token == "" {
		return next
	}
	want := []byte("Bearer " + token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), want) != 1 {
			http.Error(w, "token manquant ou invalide", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func filter(r *http.Request) kb.Filter {
	q := r.URL.Query()
	return kb.Filter{Lang: q.Get("lang"), Product: q.Get("product"), Tag: q.Get("tag"), Kind: q.Get("kind"),
		History: q.Get("history") == "1" || q.Get("history") == "true"}
}

func reply(w http.ResponseWriter, v any, err error) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err != nil {
		status := http.StatusInternalServerError
		switch {
		case errors.Is(err, kb.ErrNoAgent):
			status = http.StatusServiceUnavailable
		case errors.Is(err, kb.ErrNotFound):
			status = http.StatusNotFound
		case errors.Is(err, kb.ErrInvalid):
			status = http.StatusBadRequest
		case errors.Is(err, kb.ErrBusy):
			status = http.StatusConflict
		}
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	json.NewEncoder(w).Encode(v)
}

func loopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
