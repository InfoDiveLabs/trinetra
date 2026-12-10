package pluginhost

import (
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

// ReportError records a plugin's error report in the error journal.
func (h *Host) ReportError(id string, r protocol.ErrorReport) error {
	if err := h.need(id, protocol.MethodReportError); err != nil {
		return err
	}
	return protocol.ErrUnavailable
}

// Errors returns the newest error groups for an errors.read holder.
func (h *Host) Errors(id string, q protocol.ErrorsQuery) (protocol.ErrorsResponse, error) {
	if err := h.need(id, protocol.MethodErrors, manifest.PermErrorsRead); err != nil {
		return protocol.ErrorsResponse{}, err
	}
	return protocol.ErrorsResponse{}, protocol.ErrUnavailable
}

// Error returns one error group with its stack for an errors.read holder.
func (h *Host) Error(id string, r protocol.ErrorRequest) (protocol.ErrorDetail, error) {
	if err := h.need(id, protocol.MethodError, manifest.PermErrorsRead); err != nil {
		return protocol.ErrorDetail{}, err
	}
	return protocol.ErrorDetail{}, protocol.ErrUnavailable
}
