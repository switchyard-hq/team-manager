//	@title			Switchyard team manager API
//	@version		1.0
//	@description	Teams, their limits and budgets, their API keys, and the internal key-snapshot API.
//	@license.name	Apache-2.0
//	@BasePath		/

//	@securityDefinitions.apikey	AdminToken
//	@in							header
//	@name						Authorization
//	@description				"Bearer " and the admin token. The console sends its session cookie instead.

//	@securityDefinitions.apikey	ServiceToken
//	@in							header
//	@name						Authorization
//	@description				"Bearer " followed by the service token other Switchyard services share.

// Package rest is team-manager's HTTP layer: the admin API for teams and
// keys, the internal key-snapshot API, health checks, metrics and the API
// docs. Handlers translate between HTTP and the use cases; they hold no
// business rules.
package rest

import (
	"crypto/rand"
	"log/slog"
	"net/http"
	"regexp"
	"runtime/debug"

	"github.com/switchyard-hq/team-manager/internal/platform"
)

// headerRequestID carries the request's ID, kept from the caller when sane.
const headerRequestID = "X-Request-ID"

// Controllers are the handlers the routes call.
type Controllers struct {
	Health      *HealthController
	Docs        *DocsController
	Metrics     *MetricsController
	Admin       *AdminController
	KeySnapshot *KeySnapshotController
	People      *PeopleController
	SignIn      *SignInController
	// Requests is told about every request; nil observes nothing.
	Requests RequestObserver
	// Tracing traces every request; the zero value traces nothing.
	Tracing Tracing
}

// route is one entry of the routing table.
type route struct {
	Method  string
	Path    string
	Handler http.HandlerFunc
	// Quiet routes (probes, scrapes) stay out of the access log.
	Quiet bool
}

// NewHandler serves the routes, giving every request an ID, an access-log
// line (except quiet routes), a trace span and metrics.
func NewHandler(logger *slog.Logger, controllers Controllers) http.Handler {
	mux := http.NewServeMux()
	var quiet []string
	for _, entry := range routes(controllers) {
		mux.HandleFunc(entry.Method+" "+entry.Path, entry.Handler)
		if entry.Quiet {
			quiet = append(quiet, entry.Path)
		}
	}
	handler := withRecovery(logger, withJSONRefusals(mux))
	return observe(controllers.Requests, controllers.Tracing, withRequestID(platform.AccessLog(logger, quiet...)(handler)))
}

// routes is the routing table; a nil controller leaves its routes out.
func routes(c Controllers) []route { //nolint:varnamelen // c is read once per line of the table
	table := []route{
		{Method: http.MethodGet, Path: "/health", Handler: c.Health.live, Quiet: true},
		{Method: http.MethodGet, Path: "/ready", Handler: c.Health.ready, Quiet: true},
		{Method: http.MethodGet, Path: "/openapi.yaml", Handler: c.Docs.spec},
		{Method: http.MethodGet, Path: "/docs", Handler: c.Docs.swaggerUI},
	}
	if c.Metrics != nil {
		table = append(table, route{Method: http.MethodGet, Path: "/metrics", Handler: c.Metrics.scrape, Quiet: true})
	}
	if c.Admin != nil {
		guard := c.Admin.auth.guard
		table = append(table,
			route{Method: http.MethodGet, Path: "/admin/v1/teams", Handler: guard(c.Admin.listTeams)},
			route{Method: http.MethodPost, Path: "/admin/v1/teams", Handler: guard(c.Admin.createTeam)},
			route{Method: http.MethodGet, Path: "/admin/v1/teams/{id}", Handler: guard(c.Admin.getTeam)},
			route{Method: http.MethodPatch, Path: "/admin/v1/teams/{id}", Handler: guard(c.Admin.updateTeam)},
			route{Method: http.MethodPost, Path: "/admin/v1/teams/{id}/archive", Handler: guard(c.Admin.archiveTeam)},
			route{Method: http.MethodGet, Path: "/admin/v1/teams/{id}/keys", Handler: guard(c.Admin.listKeys)},
			route{Method: http.MethodPost, Path: "/admin/v1/teams/{id}/keys", Handler: guard(c.Admin.issueKey)},
			route{Method: http.MethodPost, Path: "/admin/v1/keys/{id}/revoke", Handler: guard(c.Admin.revokeKey)},
		)
	}
	if c.People != nil {
		guard := c.People.auth.guard
		table = append(table,
			route{Method: http.MethodGet, Path: "/admin/v1/people", Handler: guard(c.People.listPeople)},
			route{Method: http.MethodPost, Path: "/admin/v1/people", Handler: guard(c.People.addPerson)},
			route{Method: http.MethodPatch, Path: "/admin/v1/people/{id}", Handler: guard(c.People.changeRole)},
			route{Method: http.MethodPost, Path: "/admin/v1/people/{id}/remove", Handler: guard(c.People.removePerson)},
			route{
				Method: http.MethodPost, Path: "/admin/v1/people/{id}/password-link",
				Handler: guard(c.People.createPasswordLink),
			},
		)
	}
	if c.SignIn != nil {
		table = append(table,
			route{Method: http.MethodGet, Path: "/admin/v1/me", Handler: c.SignIn.adminAuth.guard(c.SignIn.me)},
			route{Method: http.MethodPost, Path: "/admin/v1/sign-up", Handler: c.SignIn.signUp},
			route{Method: http.MethodPost, Path: "/admin/v1/sign-in", Handler: c.SignIn.signIn},
			route{Method: http.MethodPost, Path: "/admin/v1/password", Handler: c.SignIn.choosePassword},
			route{Method: http.MethodPost, Path: "/admin/v1/sign-out", Handler: c.SignIn.signOut},
			route{
				Method: http.MethodPost, Path: "/internal/v1/session-check",
				Handler: c.SignIn.serviceAuth.guard(c.SignIn.checkSession),
			},
		)
	}
	if c.KeySnapshot != nil {
		table = append(table, route{
			Method: http.MethodGet, Path: "/internal/v1/key-snapshot",
			Handler: c.KeySnapshot.auth.guard(c.KeySnapshot.keySnapshot),
		})
	}
	return table
}

// withRequestID keeps a sane X-Request-ID from the caller, or makes one,
// and echoes it on the response.
func withRequestID(next http.Handler) http.Handler {
	saneID := regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(headerRequestID)
		if !saneID.MatchString(id) {
			id = rand.Text()
			r.Header.Set(headerRequestID, id)
		}
		w.Header().Set(headerRequestID, id)
		next.ServeHTTP(w, r)
	})
}

// withRecovery logs a handler's panic and answers 500, so the request is still
// counted and traced. An answer already begun is cut off instead.
func withRecovery(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recorder := &statusWriter{ResponseWriter: w}
		defer func() {
			if cause := recover(); cause != nil {
				answerPanic(logger, recorder, r, cause)
			}
		}()
		next.ServeHTTP(recorder, r)
	})
}

func answerPanic(logger *slog.Logger, w *statusWriter, r *http.Request, cause any) {
	logger.ErrorContext(r.Context(), "request handler panicked",
		slog.Any("error", cause), slog.String("stack", string(debug.Stack())))
	if w.status != 0 {
		panic(http.ErrAbortHandler)
	}
	writeError(w, http.StatusInternalServerError, codeInternal, "internal error")
}

// withJSONRefusals answers what no route serves, 404 or 405, in the shape of
// every other error; the mux alone answers in plain text.
func withJSONRefusals(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		refuse, pattern := mux.Handler(r)
		if pattern != "" {
			mux.ServeHTTP(w, r)
			return
		}
		refusal := &statusOnly{ResponseWriter: w}
		refuse.ServeHTTP(refusal, r) // sets Allow on a 405
		if refusal.status == http.StatusMethodNotAllowed {
			writeError(w, refusal.status, codeMethodNotAllowed, "this path does not take "+r.Method)
			return
		}
		writeError(w, http.StatusNotFound, codeNotFound, "no such path")
	})
}

// statusOnly keeps an answer's status and headers, and drops its body.
type statusOnly struct {
	http.ResponseWriter

	status int
}

// WriteHeader keeps the status for the caller to send.
func (s *statusOnly) WriteHeader(status int) { s.status = status }

// Write drops the body.
func (s *statusOnly) Write(body []byte) (int, error) { return len(body), nil }
