package opengent

import (
	"encoding/json"
	"fmt"
	"net/http"
)

type APIError struct {
	Status    int
	Code      string
	Message   string
	Details   map[string]any
	RequestID string
}

func (e *APIError) Error() string {
	if e.RequestID != "" {
		return fmt.Sprintf("opengent: %d %s: %s (request %s)", e.Status, e.Code, e.Message, e.RequestID)
	}
	return fmt.Sprintf("opengent: %d %s: %s", e.Status, e.Code, e.Message)
}

func newAPIError(resp *http.Response, body []byte) *APIError {
	var payload struct {
		Error *struct {
			Code      string         `json:"code"`
			Message   string         `json:"message"`
			Details   map[string]any `json:"details"`
			RequestID string         `json:"request_id"`
		} `json:"error"`
	}
	e := &APIError{Status: resp.StatusCode, RequestID: resp.Header.Get("X-Request-Id"), Details: map[string]any{}}
	if json.Unmarshal(body, &payload) == nil && payload.Error != nil && payload.Error.Code != "" {
		e.Code, e.Message = payload.Error.Code, payload.Error.Message
		if payload.Error.Details != nil {
			e.Details = payload.Error.Details
		}
		if payload.Error.RequestID != "" {
			e.RequestID = payload.Error.RequestID
		}
		return e
	}
	e.Code = "UNKNOWN"
	if resp.StatusCode >= 500 {
		e.Code = CodeInternal
	}
	e.Message = http.StatusText(resp.StatusCode)
	return e
}

type OperationError struct {
	OperationID string
	Code        string
	Message     string
}

func (e *OperationError) Error() string {
	return fmt.Sprintf("opengent: operation %s failed: %s: %s", e.OperationID, e.Code, e.Message)
}
