package web

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
)

const (
	nonceTTL        = 15 * time.Minute
	nonceMax        = 4096
	nonceSessionMax = 1024
)

// nonceBind is what an action nonce is bound to: the session's CSRF token, the form's plugin and action, the action's declared permission and verb, and the form's node, container and param.target.
type nonceBind struct {
	CSRF, Plugin, Action, Perm, Verb, Node, Container, Target string
}

type spentEntry struct {
	csrf string
	exp  time.Time
}

// nonceSet mints stateless action nonces and remembers only the spent ones, until they would have expired.
type nonceSet struct {
	key   [32]byte
	now   func() time.Time
	mu    sync.Mutex
	spent map[string]spentEntry
	per   map[string]int
}

func newNonceSet() *nonceSet {
	s := &nonceSet{now: time.Now, spent: map[string]spentEntry{}, per: map[string]int{}}
	_, _ = rand.Read(s.key[:])
	return s
}

// actionNonces holds the key and the spent set of the one-use tokens carried by the forms of ticketed actions.
var actionNonces = newNonceSet()

func (s *nonceSet) sign(sec int64, salt string, b nonceBind) string {
	ts := strconv.FormatInt(sec, 10)
	m := hmac.New(sha256.New, s.key[:])
	for _, f := range []string{ts, salt, b.CSRF, b.Plugin, b.Action, b.Perm, b.Verb, b.Node, b.Container, b.Target} {
		var l [8]byte
		binary.BigEndian.PutUint64(l[:], uint64(len(f)))
		m.Write(l[:])
		m.Write([]byte(f))
	}
	return ts + "." + salt + "." + hex.EncodeToString(m.Sum(nil))
}

func (s *nonceSet) mint(b nonceBind) string {
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	return s.sign(s.now().Unix(), hex.EncodeToString(salt), b)
}

// take accepts n once if it was minted for b and is still fresh; with the spent set, or the session's share of it, full it refuses.
func (s *nonceSet) take(n string, b nonceBind) bool {
	ts, rest, ok := strings.Cut(n, ".")
	salt, _, ok2 := strings.Cut(rest, ".")
	sec, err := strconv.ParseInt(ts, 10, 64)
	if !ok || !ok2 || err != nil || len(salt) != 32 || !hmac.Equal([]byte(s.sign(sec, salt, b)), []byte(n)) {
		return false
	}
	now, at := s.now(), time.Unix(sec, 0)
	if at.After(now) || now.Sub(at) > nonceTTL {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, dup := s.spent[n]; dup {
		return false
	}
	if len(s.spent) >= nonceMax || s.per[b.CSRF] >= nonceSessionMax {
		s.sweep(now)
		if len(s.spent) >= nonceMax || s.per[b.CSRF] >= nonceSessionMax {
			return false
		}
	}
	s.spent[n] = spentEntry{csrf: b.CSRF, exp: at.Add(nonceTTL)}
	s.per[b.CSRF]++
	return true
}

func (s *nonceSet) sweep(now time.Time) {
	for k, e := range s.spent {
		if now.After(e.exp) {
			delete(s.spent, k)
			if s.per[e.csrf]--; s.per[e.csrf] <= 0 {
				delete(s.per, e.csrf)
			}
		}
	}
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
