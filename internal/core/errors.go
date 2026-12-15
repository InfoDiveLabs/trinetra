package core

import "github.com/InfoDiveLabs/trinetra/internal/errlog"

// Error journal types, shared with internal/errlog.
type (
	ErrorRecord = errlog.Record
	ErrorQuery  = errlog.Query
	ErrorGroup  = errlog.Group
	ErrorDetail = errlog.Detail
	CrashInfo   = errlog.CrashInfo
	CrashReport = errlog.CrashReport
)

// ErrorsAPI reads the daemon's error journal and accepts records forwarded by trinetra-web.
type ErrorsAPI interface {
	Groups(q ErrorQuery) ([]ErrorGroup, error)
	Get(errID string) (ErrorDetail, error)
	Crashes() ([]CrashInfo, error)
	Crash(name string) (CrashReport, error)
	Report(recs []ErrorRecord) error
}

// ErrorsProvider is implemented by the daemon's served API and by control.Client.
type ErrorsProvider interface{ Errors() ErrorsAPI }
