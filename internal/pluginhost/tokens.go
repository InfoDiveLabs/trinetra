package pluginhost

import (
	"crypto/rand"
	"encoding/hex"
	"slices"
	"sync"

	"github.com/InfoDiveLabs/trinetra/internal/control"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type entry struct {
	token   string
	granted []manifest.Permission
	dev     bool
	hello   bool
}

// Registrar mints and revokes the per-plugin tokens accepted on the host socket.
type Registrar struct {
	tokens *control.Tokens
	mu     sync.Mutex
	byID   map[string]entry
}

// NewRegistrar returns a Registrar that installs its grants into t.
func NewRegistrar(t *control.Tokens) *Registrar {
	return &Registrar{tokens: t, byID: map[string]entry{}}
}

// Register mints a 32-byte hex token scoped to the methods granted allows, replacing any previous token for id.
func (r *Registrar) Register(id string, granted []manifest.Permission, dev bool) (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	tok := hex.EncodeToString(b[:])
	r.mu.Lock()
	defer r.mu.Unlock()
	if old, ok := r.byID[id]; ok {
		r.tokens.Remove(old.token)
	}
	methods := protocol.AllowedMethods(granted)
	methods[protocol.MethodErrors], methods[protocol.MethodError] = true, true
	r.tokens.Set(tok, control.Grant{Name: "plugin:" + id, PluginID: id, Methods: methods})
	r.byID[id] = entry{token: tok, granted: append([]manifest.Permission(nil), granted...), dev: dev}
	return tok, nil
}

// Unregister revokes id's token.
func (r *Registrar) Unregister(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if old, ok := r.byID[id]; ok {
		r.tokens.Remove(old.token)
		delete(r.byID, id)
	}
}

// MarkHello records that id's registration completed Hello; it does nothing, and reports false, when session is not the registration's token. An empty session skips that binding (in-process callers).
func (r *Registrar) MarkHello(id, session string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.byID[id]
	if !ok || (session != "" && e.token != session) {
		return false
	}
	e.hello = true
	r.byID[id] = e
	return true
}

// ClearHello forgets id's completed hello when session is its registration's token and reports whether it did.
func (r *Registrar) ClearHello(id, session string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.byID[id]
	if !ok || (session != "" && e.token != session) {
		return false
	}
	e.hello = false
	r.byID[id] = e
	return true
}

// ResetHello forgets id's completed hello whatever the session.
func (r *Registrar) ResetHello(id string) { r.ClearHello(id, "") }

// Helloed reports whether id's current registration completed Hello.
func (r *Registrar) Helloed(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.byID[id].hello
}

// Granted returns id's permissions, whether it is a dev session, and whether id is registered.
func (r *Registrar) Granted(id string) ([]manifest.Permission, bool, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.byID[id]
	if !ok {
		return nil, false, false
	}
	return append([]manifest.Permission(nil), e.granted...), e.dev, true
}

// Token returns id's current token.
func (r *Registrar) Token(id string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.byID[id]
	return e.token, ok
}

// Holders lists the plugins whose registration completed Hello and was granted perm.
func (r *Registrar) Holders(perm manifest.Permission) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for id, e := range r.byID {
		if e.hello && slices.Contains(e.granted, perm) {
			out = append(out, id)
		}
	}
	return out
}
