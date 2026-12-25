// Package host sert plusieurs bases depuis un seul processus : une base par
// client, chacune dans son propre dossier, avec son propre index, son propre
// token et, si elle est chiffrée, sa propre clé de données. Rien n'est
// partagé entre deux bases : ni table, ni fichier, ni clé.
//
// La base est désignée par le sous-domaine : https://k7m2-9qdx-h4fn.kblite.ai
// sert le dossier <dir>/k7m2-9qdx-h4fn. Une requête ne peut atteindre que la
// base de son sous-domaine, et seulement avec le token de cette base.
//
// Les bases sont ouvertes à la première requête et refermées quand elles ne
// servent plus : un serveur peut en héberger des milliers en n'en gardant que
// quelques-unes en mémoire.
package host

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rateau/kblite/internal/config"
	"github.com/rateau/kblite/internal/kb"
	"github.com/rateau/kblite/internal/server"
	"github.com/rateau/kblite/internal/vault"
)

type Host struct {
	Dir     string // un sous-dossier par base, nommé par son identifiant
	Domain  string // les bases sont servies sur <id>.<Domain>
	Version string
	// Une base sans requête depuis IdleTimeout est refermée ; au-delà de
	// MaxOpen bases ouvertes, la moins récemment utilisée l'est aussi.
	IdleTimeout time.Duration
	MaxOpen     int

	mu   sync.Mutex
	open map[string]*tenant
}

type tenant struct {
	id       string
	ready    chan struct{} // fermé une fois la base ouverte (ou en échec)
	err      error
	k        *kb.KB
	handler  http.Handler
	cancel   context.CancelFunc
	last     time.Time
	inflight int
}

func New(dir, domain, version string) (*Host, error) {
	if os.Getenv("KB_TOKEN") != "" {
		// KB_TOKEN remplacerait le token de chaque base par le même : plus
		// aucune séparation entre clients.
		return nil, errors.New("KB_TOKEN est défini : en mode hébergé, chaque base a son propre token, retirez cette variable")
	}
	domain = strings.Trim(strings.ToLower(domain), ".")
	if domain == "" {
		return nil, errors.New("domaine manquant (-domain kblite.ai)")
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return nil, fmt.Errorf("dossier des bases introuvable : %s", dir)
	}
	return &Host{Dir: dir, Domain: domain, Version: version, IdleTimeout: 10 * time.Minute, MaxOpen: 200, open: map[string]*tenant{}}, nil
}

// baseID extrait l'identifiant de la base du nom d'hôte, ou "".
func (h *Host) baseID(hostport string) string {
	host := strings.ToLower(hostport)
	if hh, _, err := net.SplitHostPort(host); err == nil {
		host = hh
	}
	sub, ok := strings.CutSuffix(host, "."+h.Domain)
	if !ok || sub == "" || strings.Contains(sub, ".") {
		return ""
	}
	id, err := kb.ParseBaseID(sub)
	if err != nil {
		return ""
	}
	return id
}

func (h *Host) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id := h.baseID(r.Host)
	if id == "" {
		http.Error(w, "base inconnue", http.StatusNotFound)
		return
	}
	t, err := h.acquire(id)
	if errors.Is(err, os.ErrNotExist) {
		http.Error(w, "base inconnue", http.StatusNotFound)
		return
	} else if err != nil {
		log.Printf("base %s : %v", id, err)
		http.Error(w, "base indisponible", http.StatusServiceUnavailable)
		return
	}
	defer h.release(t)
	t.handler.ServeHTTP(w, r)
}

// acquire ouvre la base si besoin et la marque en cours d'utilisation.
// L'ouverture (qui réindexe la base) se fait hors du verrou global : une base
// lente à ouvrir ne bloque pas les autres.
func (h *Host) acquire(id string) (*tenant, error) {
	h.mu.Lock()
	if t, ok := h.open[id]; ok {
		t.inflight++
		t.last = time.Now()
		h.mu.Unlock()
		<-t.ready
		if t.err != nil {
			h.release(t)
			return nil, t.err
		}
		return t, nil
	}
	dir := filepath.Join(h.Dir, id)
	if _, err := os.Stat(filepath.Join(dir, config.FileName)); err != nil {
		h.mu.Unlock()
		return nil, os.ErrNotExist
	}
	t := &tenant{id: id, ready: make(chan struct{}), last: time.Now(), inflight: 1}
	h.open[id] = t
	h.mu.Unlock()

	k, err := openTenant(dir, id)
	var handler http.Handler
	var cancel context.CancelFunc
	if err == nil {
		k.Store.SetBackgroundIndex(true)
		var ctx context.Context
		ctx, cancel = context.WithCancel(context.Background())
		go server.Background(ctx, k)
		handler = server.Handler(k, h.Version)
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	t.k, t.err, t.handler, t.cancel = k, err, handler, cancel
	close(t.ready)
	if t.err != nil {
		delete(h.open, id) // la prochaine requête réessaiera
		t.inflight--
		return nil, t.err
	}
	h.evictLocked(h.MaxOpen)
	return t, nil
}

func openTenant(dir, id string) (*kb.KB, error) {
	k, err := kb.Open(dir)
	if err != nil {
		return nil, err
	}
	if k.Cfg.ID != id {
		k.Close()
		return nil, fmt.Errorf("le dossier %s contient la base %q", id, k.Cfg.ID)
	}
	if k.Cfg.Token == "" {
		k.Close()
		return nil, errors.New("base sans token : refusée en mode hébergé")
	}
	return k, nil
}

func (h *Host) release(t *tenant) {
	h.mu.Lock()
	t.inflight--
	t.last = time.Now()
	h.mu.Unlock()
}

// Reap referme les bases inactives depuis IdleTimeout.
func (h *Host) Reap() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for id, t := range h.open {
		if t.inflight == 0 && t.k != nil && time.Since(t.last) >= h.IdleTimeout {
			h.closeLocked(id)
		}
	}
}

// evictLocked referme les bases inactives les plus anciennes au-delà de max.
func (h *Host) evictLocked(max int) {
	if max <= 0 || len(h.open) <= max {
		return
	}
	idle := make([]*tenant, 0, len(h.open))
	for _, t := range h.open {
		if t.inflight == 0 && t.k != nil {
			idle = append(idle, t)
		}
	}
	sort.Slice(idle, func(a, b int) bool { return idle[a].last.Before(idle[b].last) })
	for _, t := range idle {
		if len(h.open) <= max {
			return
		}
		h.closeLocked(t.id)
	}
}

func (h *Host) closeLocked(id string) {
	t := h.open[id]
	delete(h.open, id)
	t.cancel()
	if err := t.k.Close(); err != nil {
		log.Printf("fermeture de la base %s : %v", id, err)
	}
}

// Open renvoie le nombre de bases ouvertes.
func (h *Host) Open() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.open)
}

// Close referme toutes les bases.
func (h *Host) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for id, t := range h.open {
		if t.k != nil {
			h.closeLocked(id)
		}
	}
}

// Serve écoute sur addr jusqu'à l'annulation de ctx.
func (h *Host) Serve(ctx context.Context, addr string) error {
	hs := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				hs.Shutdown(sctx)
				cancel()
				return
			case <-t.C:
				h.Reap()
			}
		}
	}()
	log.Printf("kb host sur %s : bases de %s servies sur https://<id>.%s", addr, h.Dir, h.Domain)
	err := hs.ListenAndServe()
	h.Close()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Created décrit une base créée pour un client.
type Created struct {
	ID    string `json:"id"`
	Dir   string `json:"dir"`
	Token string `json:"token"`
}

// Create crée la base d'un client dans dir. Avec des destinataires, elle est
// chiffrée : sa clé de données, tirée pour elle seule, est enveloppée pour
// chacun (le serveur, et le client s'il a donné sa clé publique pour pouvoir
// ouvrir sa base lui-même). Le token, tiré au hasard, n'est montré qu'ici.
func Create(dir string, recipients []vault.Recipient, labels []string) (Created, error) {
	tmp, err := os.MkdirTemp(dir, ".new-")
	if err != nil {
		return Created{}, err
	}
	defer os.RemoveAll(tmp)
	if len(recipients) == 0 {
		err = kb.Init(tmp)
	} else {
		err = kb.InitEncrypted(tmp, recipients[0], labels[0])
	}
	if err != nil {
		return Created{}, err
	}
	if len(recipients) > 1 {
		box, kr, err := kb.Unlock(tmp)
		if err != nil {
			return Created{}, err
		}
		for i, r := range recipients[1:] {
			if err := kr.AddRecipient(box, r, labels[i+1]); err != nil {
				return Created{}, err
			}
		}
		if err := kr.Save(filepath.Join(tmp, vault.KeyringFile)); err != nil {
			return Created{}, err
		}
	}
	// Lecture brute de kb.json : config.Load y mêlerait les variables
	// d'environnement du serveur (clés d'API), qu'il ne faut pas recopier
	// dans la base d'un client.
	data, err := os.ReadFile(filepath.Join(tmp, config.FileName))
	if err != nil {
		return Created{}, err
	}
	cfg := config.Default()
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Created{}, err
	}
	var raw [24]byte
	rand.Read(raw[:])
	cfg.Token = "kbt_" + hex.EncodeToString(raw[:])
	cfg.Listen = ""
	if err := config.Write(tmp, cfg); err != nil {
		return Created{}, err
	}
	final := filepath.Join(dir, cfg.ID)
	if err := os.Rename(tmp, final); err != nil {
		return Created{}, err
	}
	return Created{ID: cfg.ID, Dir: final, Token: cfg.Token}, nil
}

// List renvoie les identifiants des bases de dir.
func List(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if id, err := kb.ParseBaseID(e.Name()); err == nil && id == e.Name() {
			if _, err := os.Stat(filepath.Join(dir, id, config.FileName)); err == nil {
				ids = append(ids, id)
			}
		}
	}
	return ids, nil
}

// ServeBase sert la requête avec la base id, pour un frontal qui a déjà
// authentifié l'appelant (memor.to). Le jeton de la base remplace l'en-tête
// Authorization reçu : l'appelant n'a jamais besoin de le connaître.
// L'identifiant n'est pas lu dans le nom d'hôte.
func (h *Host) ServeBase(w http.ResponseWriter, r *http.Request, id string) {
	t, err := h.acquire(id)
	if errors.Is(err, os.ErrNotExist) {
		http.Error(w, "base inconnue", http.StatusNotFound)
		return
	} else if err != nil {
		log.Printf("base %s : %v", id, err)
		http.Error(w, "base indisponible", http.StatusServiceUnavailable)
		return
	}
	defer h.release(t)
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+t.k.Cfg.Token)
	t.handler.ServeHTTP(w, r)
}

// With ouvre la base id si besoin et appelle fn avec elle (export,
// maintenance). La base reste marquée en cours d'utilisation pendant fn.
func (h *Host) With(id string, fn func(*kb.KB) error) error {
	t, err := h.acquire(id)
	if err != nil {
		return err
	}
	defer h.release(t)
	return fn(t.k)
}

// Remove referme la base id si elle est ouverte et supprime son dossier :
// données, index et trousseau. Une requête en cours la garde ouverte
// jusqu'à sa fin ; Remove renvoie une erreur plutôt que de l'interrompre.
func (h *Host) Remove(id string) error {
	if _, err := kb.ParseBaseID(id); err != nil {
		return err
	}
	h.mu.Lock()
	if t, ok := h.open[id]; ok {
		if t.inflight > 0 || t.k == nil {
			h.mu.Unlock()
			return errors.New("base en cours d'utilisation, réessayer")
		}
		h.closeLocked(id)
	}
	h.mu.Unlock()
	dir := filepath.Join(h.Dir, id)
	// Renommer d'abord : une requête qui arriverait pendant l'effacement ne
	// trouve plus la base au lieu d'en ouvrir une moitié.
	gone := filepath.Join(h.Dir, ".deleted-"+id)
	if err := os.Rename(dir, gone); err != nil {
		return err
	}
	return os.RemoveAll(gone)
}
