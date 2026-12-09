package protocol

import (
	"errors"
	"strings"
)

// ErrOldSDK marks a plugin whose Hello carries no manifest identity because it was built with an older pluginsdk.
var ErrOldSDK = errors.New("plugin: built with an older pluginsdk")

var (
	ErrUnavailable          = errors.New("plugin: subsystem not available")
	ErrNotFound             = errors.New("plugin: not installed")
	ErrConsentRequired      = errors.New("plugin: consent required")
	ErrUnverifiedDisallowed = errors.New("plugin: unverified plugins are disabled by plugins.allow_unverified")
	ErrIncompatible         = errors.New("plugin: incompatible host_api")
	ErrRevoked              = errors.New("plugin: revoked by the registry")
	ErrPermissionDenied     = errors.New("plugin: permission denied")
	ErrDeadline             = errors.New("plugin: call deadline exceeded")
	ErrTooLarge             = errors.New("plugin: message too large")
	ErrBusy                 = errors.New("plugin: too many calls in flight")
	ErrNotRunning           = errors.New("plugin: not running")
	ErrBadSignature         = errors.New("plugin: signature does not verify")
	ErrNoRegistryKeys       = errors.New("plugin: registry not configured in this build")
	ErrCatalogStale         = errors.New("plugin: catalog is stale; refresh before installing registry plugins")
	ErrProvider             = errors.New("plugin: capability provider failed")
	ErrRateLimited          = errors.New("plugin: rate limit exceeded")
	ErrNoLogFile            = errors.New("plugin: log file does not exist")
	ErrRemoveGuard          = errors.New("plugin: removal blocked")
	ErrRiskCapped           = errors.New("plugin: above this host's risk cap")
	ErrPushedControl        = errors.New("plugin: pushed control refused")
	ErrTicket               = errors.New("plugin: action ticket refused")
	ErrNeedsRoot            = errors.New("plugin: needs root")
	ErrNotAvailable         = errors.New("plugin: not available on this host")
	ErrReauthRequired       = errors.New("this action needs a fresh passkey confirmation")
	ErrTypedHost            = errors.New("typed host name does not match")
	ErrUnknownJob           = errors.New("unknown job")
	ErrProbeInstance        = errors.New("probe: unknown instance")
	ErrActionMismatch       = errors.New("this node runs a different version of the plugin; reload the page")
)

// Sentinels lists every error above, for control's wire-error reconstruction.
var Sentinels = []error{ErrUnavailable, ErrNotFound, ErrConsentRequired, ErrUnverifiedDisallowed, ErrIncompatible,
	ErrRevoked, ErrPermissionDenied, ErrDeadline, ErrTooLarge, ErrBusy, ErrNotRunning, ErrBadSignature,
	ErrNoRegistryKeys, ErrCatalogStale, ErrProvider, ErrRateLimited, ErrNoLogFile, ErrRemoveGuard, ErrRiskCapped, ErrPushedControl,
	ErrTicket, ErrNeedsRoot, ErrNotAvailable, ErrReauthRequired, ErrTypedHost, ErrActionMismatch, ErrUnknownJob, ErrProbeInstance}

type wireError struct {
	msg    string
	target error
}

func (e *wireError) Error() string { return e.msg }
func (e *wireError) Unwrap() error { return e.target }

// WireError rebuilds an error from its text, so errors.Is matches the sentinel whose text starts (or, failing that, ends) msg.
func WireError(msg string) error { return RebuildError(msg, Sentinels) }

// RebuildError is WireError over a caller-chosen sentinel list; prefix matches win over suffix matches.
func RebuildError(msg string, sentinels []error) error {
	if msg == "" {
		return nil
	}
	for _, s := range sentinels {
		if strings.HasPrefix(msg, s.Error()) {
			return &wireError{msg: msg, target: s}
		}
	}
	for _, s := range sentinels {
		if strings.HasSuffix(msg, s.Error()) {
			return &wireError{msg: msg, target: s}
		}
	}
	return errors.New(msg)
}
