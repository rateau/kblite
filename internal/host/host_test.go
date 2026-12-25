package host

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/rateau/kblite/internal/kb"
	"github.com/rateau/kblite/internal/vault"
)

func request(t *testing.T, h http.Handler, method, host, path, token, body string) (int, string) {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, "http://"+host+path, r)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

func TestIsolation(t *testing.T) {
	for _, encrypted := range []bool{false, true} {
		name := "en clair"
		if encrypted {
			name = "chiffré"
		}
		t.Run(name, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			t.Setenv("HOME", t.TempDir())
			t.Setenv("KB_LLM_MODEL", "")
			t.Setenv("KB_EMBED_MODEL", "")
			t.Setenv("KB_LLM_API_KEY", "sk-secret-du-serveur")
			var rs []vault.Recipient
			var labels []string
			if encrypted {
				id, err := vault.GenerateIdentity()
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("KB_IDENTITY_KEY", id.String())
				rs, labels = []vault.Recipient{id.Recipient()}, []string{"serveur"}
			}
			dir := t.TempDir()
			a, err := Create(dir, rs, labels)
			if err != nil {
				t.Fatal(err)
			}
			b, err := Create(dir, rs, labels)
			if err != nil {
				t.Fatal(err)
			}
			if a.ID == b.ID || a.Token == b.Token || !strings.HasPrefix(a.Token, "kbt_") {
				t.Fatalf("bases : %+v %+v", a, b)
			}
			if data, _ := os.ReadFile(filepath.Join(a.Dir, "kb.json")); strings.Contains(string(data), "sk-secret") {
				t.Fatal("clé d'API du serveur recopiée dans la base du client")
			}
			if encrypted {
				ka, _ := vault.LoadKeyring(filepath.Join(a.Dir, vault.KeyringFile))
				kb, _ := vault.LoadKeyring(filepath.Join(b.Dir, vault.KeyringFile))
				if ka.Current().ID == kb.Current().ID {
					t.Fatal("deux clients partagent la même clé de données")
				}
			}
			if ids, _ := List(dir); len(ids) != 2 {
				t.Fatalf("List : %v", ids)
			}

			h, err := New(dir, "kblite.test", "test")
			if err != nil {
				t.Fatal(err)
			}
			defer h.Close()
			hostA, hostB := a.ID+".kblite.test", strings.ToUpper(strings.ReplaceAll(b.ID, "-", ""))+".kblite.test:8443"

			code, _ := request(t, h, "POST", hostA, "/api/docs", a.Token, `{"title":"Tarif Acme","body":"Remise négociée de 18 %."}`)
			if code != 200 {
				t.Fatalf("écriture chez A : %d", code)
			}
			if code, body := request(t, h, "GET", hostA, "/api/search?q=remise+Acme", a.Token, ""); code != 200 || !strings.Contains(body, "Tarif Acme") {
				t.Fatalf("A ne retrouve pas sa fiche : %d %s", code, body)
			}
			// B ne voit rien de A, même en cherchant exactement.
			if code, body := request(t, h, "GET", hostB, "/api/search?q=remise+Acme", b.Token, ""); code != 200 || strings.Contains(body, "Acme") {
				t.Fatalf("fuite de A vers B : %d %s", code, body)
			}
			// Le token de A n'ouvre pas B, ni l'inverse.
			for _, c := range []struct{ host, token string }{{hostB, a.Token}, {hostA, b.Token}, {hostA, ""}} {
				if code, _ := request(t, h, "GET", c.host, "/api/docs", c.token, ""); code != 401 {
					t.Fatalf("%s avec un autre token : %d", c.host, code)
				}
			}
			// Hôtes inconnus, mal formés ou détournés.
			for _, bad := range []string{"kblite.test", "zzzz-zzzz-zzzz.kblite.test", "x." + hostA, a.ID + ".autre.test", "..kblite.test", "../" + a.ID + ".kblite.test"} {
				if code, _ := request(t, h, "GET", bad, "/api/docs", a.Token, ""); code != 404 {
					t.Fatalf("hôte %q : %d", bad, code)
				}
			}
			if encrypted {
				data, _ := os.ReadFile(filepath.Join(a.Dir, "kb.db"))
				if strings.Contains(string(data), "Acme") {
					t.Fatal("index de A en clair")
				}
			}

			// Fermeture des bases inactives, puis réouverture à la demande.
			if h.Open() != 2 {
				t.Fatalf("%d base(s) ouverte(s)", h.Open())
			}
			h.IdleTimeout = 0
			h.Reap()
			if h.Open() != 0 {
				t.Fatal("bases inactives non refermées")
			}
			if code, body := request(t, h, "GET", hostA, "/api/search?q=remise", a.Token, ""); code != 200 || !strings.Contains(body, "Tarif Acme") {
				t.Fatalf("après réouverture : %d %s", code, body)
			}

			// Requêtes concurrentes sur des bases qui s'ouvrent.
			h.Reap()
			var wg sync.WaitGroup
			for i := 0; i < 20; i++ {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					host, tok := hostA, a.Token
					if i%2 == 1 {
						host, tok = hostB, b.Token
					}
					if code, _ := request(t, h, "GET", host, "/api/docs", tok, ""); code != 200 {
						t.Errorf("requête concurrente : %d", code)
					}
				}(i)
			}
			wg.Wait()
			h.MaxOpen = 1
			h.mu.Lock()
			h.evictLocked(h.MaxOpen)
			h.mu.Unlock()
			if h.Open() != 1 {
				t.Fatalf("MaxOpen non respecté : %d", h.Open())
			}
		})
	}
}

func TestRefuseSharedToken(t *testing.T) {
	t.Setenv("KB_TOKEN", "commun")
	if _, err := New(t.TempDir(), "kblite.test", ""); err == nil {
		t.Fatal("KB_TOKEN accepté en mode hébergé")
	}
}

// Le MCP répond derrière un proxy inverse local, sur le sous-domaine de la base.
func TestMCPBehindProxy(t *testing.T) {
	t.Setenv("KB_LLM_MODEL", "")
	t.Setenv("KB_EMBED_MODEL", "")
	dir := t.TempDir()
	a, err := Create(dir, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	h, err := New(dir, "kblite.test", "test")
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	srv := httptest.NewServer(h) // écoute sur 127.0.0.1, comme derrière Caddy
	defer srv.Close()
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`
	req, _ := http.NewRequest("POST", srv.URL+"/mcp", strings.NewReader(body))
	req.Host = a.ID + ".kblite.test"
	req.Header.Set("Authorization", "Bearer "+a.Token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || !strings.Contains(string(out), "serverInfo") {
		t.Fatalf("MCP derrière le proxy : %d %s", res.StatusCode, out)
	}
}

// ServeBase sert la base désignée par le frontal, avec le jeton de la base à
// la place de celui reçu ; Remove referme la base et efface son dossier.
func TestServeBaseAndRemove(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("KB_LLM_MODEL", "")
	t.Setenv("KB_EMBED_MODEL", "")
	dir := t.TempDir()
	a, err := Create(dir, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	h, err := New(dir, "kblite.test", "test")
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()

	serve := func(id, method, path, body string) (int, string) {
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		req := httptest.NewRequest(method, "http://4821-mira-lumia.memor.test"+path, rd)
		req.Header.Set("Authorization", "Bearer mk_cle_du_frontal")
		w := httptest.NewRecorder()
		h.ServeBase(w, req, id)
		return w.Code, w.Body.String()
	}
	if code, body := serve(a.ID, "POST", "/api/docs", `{"title": "Stack", "body": "Go et SQLite."}`); code != http.StatusOK {
		t.Fatalf("écriture par le frontal : %d %s", code, body)
	}
	if code, body := serve(a.ID, "GET", "/api/docs/stack", ""); code != http.StatusOK || !strings.Contains(body, "SQLite") {
		t.Fatalf("lecture par le frontal : %d %s", code, body)
	}
	if code, _ := serve("zzzz-zzzz-zzzz", "GET", "/api/docs", ""); code != http.StatusNotFound {
		t.Fatalf("base absente : %d", code)
	}

	var n int
	if err := h.With(a.ID, func(k *kb.KB) error { n = len(k.Cfg.Token); return nil }); err != nil || n == 0 {
		t.Fatalf("With : %v", err)
	}
	if err := h.Remove(a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(a.Dir); !os.IsNotExist(err) {
		t.Fatalf("dossier encore là : %v", err)
	}
	if code, _ := serve(a.ID, "GET", "/api/docs", ""); code != http.StatusNotFound {
		t.Fatalf("base supprimée encore servie : %d", code)
	}
	if err := h.Remove("../etc"); err == nil {
		t.Fatal("identifiant invalide accepté")
	}
}
