package protocol

// Error journal methods.
const (
	MethodReportError = "Plugin.ReportError"
	MethodErrors      = "Plugin.Errors"
	MethodError       = "Plugin.Error"
)

// Error journal limits.
const (
	MaxErrorGroups        = 100
	MaxErrorOccurrences   = 5
	MaxErrorStack         = 16 << 10
	MaxErrorMessage       = 2048
	MaxErrorFields        = 16
	ErrorReportsPerMinute = 60
	ErrorReadsPerMinute   = 120
)

// ErrorReport is an error or panic a plugin sends to the journal.
type ErrorReport struct {
	Message string            `json:"message"`
	Stack   string            `json:"stack,omitempty"`
	Frame   string            `json:"frame,omitempty"`
	Fields  map[string]string `json:"fields,omitempty"`
}

// ErrorsQuery selects error groups last seen at or after Since, optionally of one Component; Limit is capped at MaxErrorGroups.
type ErrorsQuery struct {
	Since     int64  `json:"since,omitempty"`
	Component string `json:"component,omitempty"`
	Limit     int    `json:"limit,omitempty"`
}

// ErrorGroup is every occurrence of one err_id, without its stack.
type ErrorGroup struct {
	ErrID     string   `json:"err_id"`
	Component string   `json:"component"`
	Level     string   `json:"level"`
	Message   string   `json:"message"`
	Hosts     []string `json:"hosts,omitempty"`
	Count     int      `json:"count"`
	First     int64    `json:"first"`
	Last      int64    `json:"last"`
	Panic     bool     `json:"panic,omitempty"`
}

// ErrorEnv is the Trinetra version, OS, architecture and plugin isolation tier of the host.
type ErrorEnv struct {
	Version   string `json:"version"`
	OS        string `json:"os"`
	Arch      string `json:"arch"`
	Isolation string `json:"isolation"`
}

// ErrorsResponse holds the newest error groups; Truncated is set when more matched than fit.
type ErrorsResponse struct {
	Groups    []ErrorGroup `json:"groups"`
	Truncated bool         `json:"truncated,omitempty"`
	Env       ErrorEnv     `json:"env"`
}

// ErrorRequest names one error group.
type ErrorRequest struct {
	ErrID string `json:"err_id"`
}

// ErrorOccurrence is one recent occurrence of an error.
type ErrorOccurrence struct {
	Time   int64             `json:"time"`
	Host   string            `json:"host"`
	Count  int               `json:"count"`
	Fields map[string]string `json:"fields,omitempty"`
}

// ErrorDetail is one error group with its stack and up to MaxErrorOccurrences recent occurrences.
type ErrorDetail struct {
	ErrorGroup
	Stack         string            `json:"stack,omitempty"`
	Version       string            `json:"version"`
	PluginVersion string            `json:"plugin_version,omitempty"`
	Occurrences   []ErrorOccurrence `json:"occurrences"`
}
