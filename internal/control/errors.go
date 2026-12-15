package control

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/InfoDiveLabs/trinetra/internal/core"
)

var errNoErrors = errors.New("error journal not available on this daemon")

func dispatchErrors(api core.API, method string, params json.RawMessage) (json.RawMessage, error) {
	prov, ok := api.(core.ErrorsProvider)
	if !ok || prov.Errors() == nil {
		return nil, errNoErrors
	}
	e := prov.Errors()
	var p struct {
		Query   core.ErrorQuery    `json:"query"`
		ErrID   string             `json:"err_id"`
		Name    string             `json:"name"`
		Records []core.ErrorRecord `json:"records"`
	}
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
	}
	var v any
	var err error
	switch method {
	case "Errors.Groups":
		v, err = e.Groups(p.Query)
	case "Errors.Get":
		v, err = e.Get(p.ErrID)
	case "Errors.Crashes":
		v, err = e.Crashes()
	case "Errors.Crash":
		v, err = e.Crash(p.Name)
	case "Errors.Report":
		err = e.Report(p.Records)
	default:
		return nil, fmt.Errorf("unknown method %q", method)
	}
	if err != nil {
		return nil, err
	}
	if v == nil {
		return emptyResult, nil
	}
	return json.Marshal(v)
}

// Errors returns the daemon's error journal API over the socket.
func (c *Client) Errors() core.ErrorsAPI {
	return errorsClient{c: &Client{clientConn: c.clientConn}}
}

type errorsClient struct{ c *Client }

func (e errorsClient) Groups(q core.ErrorQuery) (out []core.ErrorGroup, err error) {
	err = e.c.call("Errors.Groups", map[string]any{"query": q}, &out)
	return
}

func (e errorsClient) Get(errID string) (out core.ErrorDetail, err error) {
	err = e.c.call("Errors.Get", map[string]any{"err_id": errID}, &out)
	return
}

func (e errorsClient) Crashes() (out []core.CrashInfo, err error) {
	err = e.c.call("Errors.Crashes", nil, &out)
	return
}

func (e errorsClient) Crash(name string) (out core.CrashReport, err error) {
	err = e.c.call("Errors.Crash", map[string]any{"name": name}, &out)
	return
}

func (e errorsClient) Report(recs []core.ErrorRecord) error {
	return e.c.call("Errors.Report", map[string]any{"records": recs}, nil)
}
