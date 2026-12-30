package rest

import (
	"encoding/json"
	"net/http"
)

// Error codes the team manager returns, in the shape every Switchyard
// service uses (OpenAI's error shape).
const (
	codeInvalidRequest      = "invalid_request"
	codeInternal            = "internal_error"
	codeUnauthorized        = "unauthorized"
	codeForbidden           = "forbidden"
	codeTooManyAttempts     = "too_many_attempts"
	codeInvalidServiceToken = "invalid_service_token"
	codeNotFound            = "not_found"
	codeConflict            = "conflict"
	codeWrongCredentials    = "wrong_credentials" //nolint:gosec // an error code
	codeWaitingForAdmin     = "waiting_for_admin"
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
	// wrong_credentials, waiting_for_admin or internal_error.
	Code string `json:"code"`
} //	@name	Error

// writeError writes an error answer.
func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, errorBody{Error: wireError{Message: message, Type: errorType(status), Code: code}})
}

// errorType is the error type for an HTTP status.
func errorType(status int) string {
	if status < http.StatusInternalServerError {
		return typeInvalidRequest
	}
	return typeServer
}

// writeJSON writes body as JSON with status.
func writeJSON(w http.ResponseWriter, status int, body any) {
	data, err := json.Marshal(body)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(data, '\n')) // the client may have gone; nothing else to do
}
