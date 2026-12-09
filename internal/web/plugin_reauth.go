package web

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
)

const (
	nonceTTL = 15 * time.Minute
	nonceMax = 4096
)

type nonceEntry struct {
	csrf string
	at   time.Time
}

type nonceSet struct {
	mu sync.Mutex
	m  map[string]nonceEntry
}

// actionNonces holds the one-use tokens carried by the forms of ticketed actions, so a posted action cannot be replayed.
var actionNonces = &nonceSet{m: map[string]nonceEntry{}}

func (s *nonceSet) mint(csrf string) string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	n, now := hex.EncodeToString(b), time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.m) >= nonceMax {
		oldest, ot := "", now
		for k, e := range s.m {
			if now.Sub(e.at) > nonceTTL {
				delete(s.m, k)
			} else if e.at.Before(ot) {
				oldest, ot = k, e.at
			}
		}
		if len(s.m) >= nonceMax {
			delete(s.m, oldest)
		}
	}
	s.m[n] = nonceEntry{csrf: csrf, at: now}
	return n
}

// take spends n if it was minted for the session holding csrf and is still fresh.
func (s *nonceSet) take(n, csrf string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.m[n]
	if !ok {
		return false
	}
	delete(s.m, n)
	return e.csrf == csrf && time.Since(e.at) <= nonceTTL
}

type reauthCeremony struct {
	SD   webauthn.SessionData `json:"sd"`
	Bind string               `json:"bind"`
}

// reauthBind names the action a passkey assertion is for.
func reauthBind(f url.Values) string {
	return strings.Join([]string{f.Get("plugin"), f.Get("action"), f.Get("node"), f.Get("container"), f.Get("param.target")}, "\x00")
}

var reauthMu sync.Mutex

// reauthBeginHandler starts a passkey assertion for one critical action of the signed-in admin.
func reauthBeginHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, ok := sessionFromContext(r)
		if !ok {
			http.Error(w, "forbidden: no session", http.StatusForbidden)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "invalid form", http.StatusBadRequest)
			return
		}
		u, ok := newUserStore(d.StateDir).Get(sess.UserID)
		if !ok {
			http.Error(w, "unknown user", http.StatusForbidden)
			return
		}
		wa, err := webAuthnReauthConfig(d.Cfg(), r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		assertion, sd, err := wa.BeginLogin(u)
		if err != nil {
			http.Error(w, "could not start the passkey check", http.StatusInternalServerError)
			return
		}
		data, err := json.Marshal(reauthCeremony{SD: *sd, Bind: reauthBind(r.PostForm)})
		if err != nil {
			http.Error(w, "could not start the passkey check", http.StatusInternalServerError)
			return
		}
		ceremonies := newCeremonyStore(d.StateDir)
		c, err := ceremonies.New(sess.UserID, ceremonyTTL)
		if err != nil {
			http.Error(w, "could not start the passkey check", http.StatusInternalServerError)
			return
		}
		c.Data = data
		if err := ceremonies.Put(c); err != nil {
			http.Error(w, "could not start the passkey check", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ceremony": c.ID, "options": assertion})
	}
}

var errReauth = errors.New("the passkey confirmation was not accepted")

// consumeReauth verifies the assertion for the ceremony begun for this very action, and spends the ceremony whether or not it verifies.
func consumeReauth(d Deps, r *http.Request, sess *Session, id, assertion, bind string) error {
	ceremonies := newCeremonyStore(d.StateDir)
	reauthMu.Lock()
	c, ok := ceremonies.Get(id)
	if ok && ceremonies.Delete(id) != nil {
		ok = false
	}
	reauthMu.Unlock()
	if !ok || c.UserID != sess.UserID {
		return errReauth
	}
	var rc reauthCeremony
	if json.Unmarshal(c.Data, &rc) != nil || rc.Bind != bind {
		return errReauth
	}
	users := newUserStore(d.StateDir)
	u, ok := users.Get(sess.UserID)
	if !ok {
		return errReauth
	}
	wa, err := webAuthnReauthConfig(d.Cfg(), r)
	if err != nil {
		return errReauth
	}
	parsed, err := protocol.ParseCredentialRequestResponseBody(strings.NewReader(assertion))
	if err != nil {
		return errReauth
	}
	cred, err := wa.ValidateLogin(u, rc.SD, parsed)
	if err != nil || recordAssertion(users, u, cred, parsed) != nil {
		return errReauth
	}
	return nil
}
