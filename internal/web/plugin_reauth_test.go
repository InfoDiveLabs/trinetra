package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type reauthRig struct {
	e         *pluginEnv
	m         *fakeManager
	c         *http.Cookie
	csrf      string
	cred      []byte
	uid       string
	sign      func(challenge string, counter uint32) string
	signTouch func(challenge string, counter uint32) string
}

func newReauthRig(t *testing.T) *reauthRig {
	t.Helper()
	e, m := actionSlotEnv(t, manifest.PermHostPower, "reboot")
	cfg := config.Default()
	cfg.Name = "attic-pi"
	cfg.Web.RPID, cfg.Web.Origin = testRPID, testOrigin
	e.d.Cfg = func() *config.Config { return cfg }
	e.h = newHandler(e.d)
	wa := testWebAuthn(t, testRPID, testOrigin)
	u := &User{ID: mustNewUserID(t), Name: "root-user", Role: RoleAdmin, Created: 1}
	credID, priv := registerVirtualCredentialDirect(t, wa, e.users, newCeremonyStore(t.TempDir()), u, testOrigin, testRPID)
	sess, err := e.sessions.New(u.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	touch := func(ch string, n uint32) string {
		return string(assertionResponseBody(t, priv, ch, testOrigin, testRPID, credID, []byte(u.ID), n, 0x01))
	}
	return &reauthRig{signTouch: touch, e: e, m: m, c: &http.Cookie{Name: sessionCookieName, Value: sess.ID}, csrf: sess.CSRF, cred: credID, uid: u.ID,
		sign: func(ch string, n uint32) string {
			return string(assertionResponseBody(t, priv, ch, testOrigin, testRPID, credID, []byte(u.ID), n, 0x05))
		}}
}

func (r *reauthRig) nonce(t *testing.T) string {
	req := httptest.NewRequest(http.MethodGet, "/plugins/slot?slot=container.section&plugin=demo&slot_id=sec", nil)
	req.AddCookie(r.c)
	rr := httptest.NewRecorder()
	r.e.h.ServeHTTP(rr, req)
	return nonceFrom(t, rr.Body.String())
}

func (r *reauthRig) begin(t *testing.T, action string) (ceremony, challenge string) {
	t.Helper()
	rr := r.e.postRaw(r.c, "/plugins/action/reauth", map[string][]string{"csrf_token": {r.csrf}, "plugin": {"demo"}, "action": {action}})
	if rr.Code != http.StatusOK {
		t.Fatalf("begin: %d %s", rr.Code, rr.Body.String())
	}
	var out struct {
		Ceremony string `json:"ceremony"`
		Options  struct {
			PublicKey struct {
				Challenge string `json:"challenge"`
			} `json:"publicKey"`
		} `json:"options"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil || out.Ceremony == "" || out.Options.PublicKey.Challenge == "" {
		t.Fatalf("begin body %q: %v", rr.Body.String(), err)
	}
	return out.Ceremony, out.Options.PublicKey.Challenge
}

func TestReauthRejectsTouchOnlyAssertion(t *testing.T) {
	r := newReauthRig(t)
	cer, ch := r.begin(t, "act")
	rr := r.act(r.nonce(t), cer, r.signTouch(ch, 5))
	if len(r.m.actions) != 0 || !strings.Contains(rr.Body.String(), "passkey") {
		t.Fatalf("touch-only assertion accepted (%d actions)", len(r.m.actions))
	}
}

func TestReauthRequiresUserVerification(t *testing.T) {
	r := newReauthRig(t)
	rr := r.e.postRaw(r.c, "/plugins/action/reauth", map[string][]string{"csrf_token": {r.csrf}, "plugin": {"demo"}, "action": {"act"}})
	if !strings.Contains(rr.Body.String(), `"userVerification":"required"`) {
		t.Errorf("options: %s", rr.Body.String())
	}
}

func (r *reauthRig) act(nonce, ceremony, assertion string) *httptest.ResponseRecorder {
	return r.e.postRaw(r.c, "/plugins/action", map[string][]string{"csrf_token": {r.csrf}, "plugin": {"demo"}, "action": {"act"}, "confirmed": {"1"},
		"nonce": {nonce}, "typed_host": {"attic-pi"}, "reauth_ceremony": {ceremony}, "reauth_assertion": {assertion}})
}

func TestCriticalActionSetsReauthFromFreshAssertion(t *testing.T) {
	r := newReauthRig(t)
	cer, ch := r.begin(t, "act")
	before := time.Now().Unix()
	if rr := r.act(r.nonce(t), cer, r.sign(ch, 5)); rr.Code != http.StatusOK || len(r.m.actions) != 1 {
		t.Fatalf("act: %d %s", rr.Code, rr.Body.String())
	}
	if got := r.m.actions[0]; got.Reauth < before || got.Reauth > time.Now().Unix() || got.TypedHost != "attic-pi" {
		t.Errorf("request: %+v", got)
	}
}

func TestCriticalAssertionIsSingleUse(t *testing.T) {
	r := newReauthRig(t)
	cer, ch := r.begin(t, "act")
	a := r.sign(ch, 5)
	r.act(r.nonce(t), cer, a)
	rr := r.act(r.nonce(t), cer, a)
	if len(r.m.actions) != 1 || !strings.Contains(rr.Body.String(), "passkey") {
		t.Fatalf("replayed assertion ran again (%d actions): %s", len(r.m.actions), rr.Body.String())
	}
}

func TestCriticalAssertionBoundToAction(t *testing.T) {
	r := newReauthRig(t)
	cer, ch := r.begin(t, "other")
	rr := r.act(r.nonce(t), cer, r.sign(ch, 5))
	if len(r.m.actions) != 0 || !strings.Contains(rr.Body.String(), "passkey") {
		t.Fatalf("assertion for another action accepted (%d)", len(r.m.actions))
	}
}

func TestCriticalWithoutAssertionSendsNoReauth(t *testing.T) {
	r := newReauthRig(t)
	r.m.actionFn = func(plugin.UIActionRequest) (protocol.ActionResult, error) {
		return protocol.ActionResult{}, protocol.ErrReauthRequired
	}
	rr := r.act(r.nonce(t), "", "")
	mustContain(t, rr.Body.String(), "fresh passkey confirmation", "data-reauth")
	if len(r.m.actions) > 0 && r.m.actions[0].Reauth != 0 {
		t.Errorf("reauth filled without an assertion: %d", r.m.actions[0].Reauth)
	}
}

func TestReauthBeginNeedsAdminAndCSRF(t *testing.T) {
	r := newReauthRig(t)
	if rr := r.e.postRaw(r.c, "/plugins/action/reauth", map[string][]string{"plugin": {"demo"}, "action": {"act"}}); rr.Code != http.StatusForbidden {
		t.Errorf("no csrf: %d", rr.Code)
	}
	if rr := r.e.post(RoleResponder, "/plugins/action/reauth", map[string][]string{"plugin": {"demo"}, "action": {"act"}}); rr.Code != http.StatusForbidden {
		t.Errorf("responder: %d", rr.Code)
	}
}
