package rest

import (
	"log/slog"
	"net/http"

	"github.com/switchyard-hq/go-service-kit/httpapi"
)

// Error codes the team manager returns, in the shape every Switchyard
// service uses (OpenAI's error shape).
const (
	codeInvalidRequest   = "invalid_request"
	codeForbidden        = "forbidden"
	codeRequestTooLarge  = "request_too_large"
	codeConflict         = "conflict"
	codeWrongCredentials = "wrong_credentials" //nolint:gosec // an error code
	codeWaitingForAdmin  = "waiting_for_admin"
)

// Error types, by status class.
const (
	typeInvalidRequest = "invalid_request_error"
	typeServer         = "server_error"
)

// errorBody is every error answer.
type errorBody struct {
	Error wireError `json:"error"`
} //	@name	ErrorResponse

// wireError says what went wrong.
type wireError struct {
	Message string `json:"message"`
	Type    string `enums:"invalid_request_error,server_error" json:"type"`
	// invalid_request, unauthorized, forbidden, too_many_attempts, invalid_service_token, not_found, conflict,
	// method_not_allowed, request_too_large, wrong_credentials, waiting_for_admin or internal_error.
	Code string `json:"code"`
} //	@name	Error

// writeError writes an error answer.
func writeError(w http.ResponseWriter, status int, code, message string) {
	httpapi.WriteJSON(w, status, errorBody{Error: wireError{Message: message, Type: errorType(status), Code: code}})
}

// writeInternalError answers 500 and logs the cause, which it keeps from the
// client. A client that left first is no failure: that is recorded as 499.
func writeInternalError(w http.ResponseWriter, r *http.Request, log *slog.Logger, failed string, err error) {
	if r.Context().Err() != nil {
		w.WriteHeader(httpapi.StatusClientClosed)
		return
	}
	log.ErrorContext(r.Context(), failed, slog.Any("error", err))
	writeError(w, http.StatusInternalServerError, httpapi.CodeInternal, "internal error")
}

// errorType is the error type for an HTTP status.
func errorType(status int) string {
	if status < http.StatusInternalServerError {
		return typeInvalidRequest
	}
	return typeServer
}
