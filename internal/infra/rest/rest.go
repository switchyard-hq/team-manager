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
	"log/slog"
	"net/http"

	"github.com/switchyard-hq/go-service-kit/httpapi"
)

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
	Requests httpapi.RequestObserver
	// Tracing traces every request; the zero value traces nothing.
	Tracing httpapi.Tracing
}

// NewHandler serves the routes.
func NewHandler(logger *slog.Logger, controllers Controllers) http.Handler {
	return httpapi.NewHandler(routes(controllers), httpapi.HandlerOptions{
		Logger: logger, WriteError: writeError, Requests: controllers.Requests, Tracing: controllers.Tracing,
	})
}

// routes is the routing table; a nil controller leaves its routes out.
func routes(c Controllers) []httpapi.Route { //nolint:varnamelen // c is read once per line of the table
	table := []httpapi.Route{
		{Method: http.MethodGet, Path: "/health", Handler: c.Health.live, Quiet: true},
		{Method: http.MethodGet, Path: "/ready", Handler: c.Health.ready, Quiet: true},
		{Method: http.MethodGet, Path: "/openapi.yaml", Handler: c.Docs.spec},
		{Method: http.MethodGet, Path: "/docs", Handler: c.Docs.swaggerUI},
	}
	if c.Metrics != nil {
		table = append(table, httpapi.Route{Method: http.MethodGet, Path: "/metrics", Handler: c.Metrics.scrape, Quiet: true})
	}
	if c.Admin != nil {
		guard := c.Admin.auth.guard
		table = append(table,
			httpapi.Route{Method: http.MethodGet, Path: "/admin/v1/teams", Handler: guard(c.Admin.listTeams)},
			httpapi.Route{Method: http.MethodPost, Path: "/admin/v1/teams", Handler: guard(c.Admin.createTeam)},
			httpapi.Route{Method: http.MethodGet, Path: "/admin/v1/teams/{id}", Handler: guard(c.Admin.getTeam)},
			httpapi.Route{Method: http.MethodPatch, Path: "/admin/v1/teams/{id}", Handler: guard(c.Admin.updateTeam)},
			httpapi.Route{Method: http.MethodPost, Path: "/admin/v1/teams/{id}/archive", Handler: guard(c.Admin.archiveTeam)},
			httpapi.Route{Method: http.MethodGet, Path: "/admin/v1/teams/{id}/keys", Handler: guard(c.Admin.listKeys)},
			httpapi.Route{Method: http.MethodPost, Path: "/admin/v1/teams/{id}/keys", Handler: guard(c.Admin.issueKey)},
			httpapi.Route{Method: http.MethodPost, Path: "/admin/v1/keys/{id}/revoke", Handler: guard(c.Admin.revokeKey)},
		)
	}
	if c.People != nil {
		guard := c.People.auth.guard
		table = append(table,
			httpapi.Route{Method: http.MethodGet, Path: "/admin/v1/people", Handler: guard(c.People.listPeople)},
			httpapi.Route{Method: http.MethodPost, Path: "/admin/v1/people", Handler: guard(c.People.addPerson)},
			httpapi.Route{Method: http.MethodPatch, Path: "/admin/v1/people/{id}", Handler: guard(c.People.changeRole)},
			httpapi.Route{Method: http.MethodPost, Path: "/admin/v1/people/{id}/remove", Handler: guard(c.People.removePerson)},
			httpapi.Route{
				Method: http.MethodPost, Path: "/admin/v1/people/{id}/password-link",
				Handler: guard(c.People.createPasswordLink),
			},
		)
	}
	if c.SignIn != nil {
		table = append(table,
			httpapi.Route{
				Method: http.MethodGet, Path: "/admin/v1/me",
				Handler: c.SignIn.adminAuth.guard(c.SignIn.currentPerson),
			},
			httpapi.Route{Method: http.MethodPost, Path: "/admin/v1/sign-up", Handler: c.SignIn.signUp},
			httpapi.Route{Method: http.MethodPost, Path: "/admin/v1/sign-in", Handler: c.SignIn.signIn},
			httpapi.Route{Method: http.MethodPost, Path: "/admin/v1/password", Handler: c.SignIn.choosePassword},
			httpapi.Route{Method: http.MethodPost, Path: "/admin/v1/sign-out", Handler: c.SignIn.signOut},
			httpapi.Route{
				Method: http.MethodPost, Path: "/internal/v1/session-check",
				Handler: c.SignIn.serviceAuth.Guard(writeError, c.SignIn.checkSession),
			},
		)
	}
	if c.KeySnapshot != nil {
		table = append(table, httpapi.Route{
			Method: http.MethodGet, Path: "/internal/v1/key-snapshot",
			Handler: c.KeySnapshot.auth.Guard(writeError, c.KeySnapshot.keySnapshot),
		})
	}
	return table
}
