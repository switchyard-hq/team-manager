package rest

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/switchyard-hq/go-service-kit/httpapi"

	"github.com/switchyard-hq/team-manager/internal/app/peopleadmin"
	"github.com/switchyard-hq/team-manager/internal/domain/people"
)

// peopleService runs the people use cases; peopleadmin.Service is one.
type peopleService interface {
	AddPerson(ctx context.Context, actor, email, role string) (*people.Person, error)
	ChangeRole(ctx context.Context, actor, id, role string) (*people.Person, error)
	CreatePasswordLink(ctx context.Context, actor, id string) (peopleadmin.PasswordLink, error)
	RemovePerson(ctx context.Context, actor, id string) error
	People(ctx context.Context) ([]*people.Person, error)
}

// PeopleController handles who may use the console. Every handler sits
// behind AdminAuth.
type PeopleController struct {
	service peopleService
	auth    *AdminAuth
	log     *slog.Logger
}

// NewPeopleController returns the people controller.
func NewPeopleController(service peopleService, auth *AdminAuth, log *slog.Logger) *PeopleController {
	return &PeopleController{service: service, auth: auth, log: log}
}

// listPeople answers GET /admin/v1/people.
//
//	@Summary	List the people who may use the console, and who is waiting to
//	@Tags		people
//	@Produce	json
//	@Security	AdminToken
//	@Success	200	{object}	personList
//	@Failure	401	{object}	errorBody	"not signed in, or wrong admin token"
//	@Failure	429	{object}	errorBody	"too many failed logins from this IP"
//	@Router		/admin/v1/people [get]
func (c *PeopleController) listPeople(w http.ResponseWriter, r *http.Request) {
	found, err := c.service.People(r.Context())
	if err != nil {
		c.writeError(w, r, err)
		return
	}
	list := personList{Data: make([]personResponse, 0, len(found))}
	for _, person := range found {
		list.Data = append(list.Data, toPersonResponse(person))
	}
	httpapi.WriteJSON(w, http.StatusOK, list)
}

// addPerson answers POST /admin/v1/people.
//
//	@Summary		Give a person access before they ask
//	@Description	They choose their password with a link from /admin/v1/people/{id}/password-link.
//	@Tags			people
//	@Accept			json
//	@Produce		json
//	@Security		AdminToken
//	@Param			request	body		addPersonRequest	true	"the person"
//	@Success		201		{object}	personResponse
//	@Failure		400		{object}	errorBody	"invalid email or role"
//	@Failure		401		{object}	errorBody	"not signed in, or wrong admin token"
//	@Failure		403		{object}	errorBody	"only an admin may do this"
//	@Failure		409		{object}	errorBody	"email already added"
//	@Failure		429		{object}	errorBody	"too many failed logins from this IP"
//	@Router			/admin/v1/people [post]
func (c *PeopleController) addPerson(w http.ResponseWriter, r *http.Request) {
	var body addPersonRequest
	if !decodeAdminBody(w, r, &body) {
		return
	}
	person, err := c.service.AddPerson(r.Context(), callerOf(r.Context()).name(), body.Email, body.Role)
	if err != nil {
		c.writeError(w, r, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusCreated, toPersonResponse(person))
}

// changeRole answers PATCH /admin/v1/people/{id}.
//
//	@Summary		Change a person's role, or let in who is waiting
//	@Description	It counts from their next request on. Anyone can sign up with any address, so check with the
//	@Description	person that it was them before letting them in.
//	@Tags			people
//	@Accept			json
//	@Produce		json
//	@Security		AdminToken
//	@Param			id		path		string				true	"person ID"
//	@Param			request	body		changeRoleRequest	true	"the role"
//	@Success		200		{object}	personResponse
//	@Failure		400		{object}	errorBody	"invalid role"
//	@Failure		401		{object}	errorBody	"not signed in, or wrong admin token"
//	@Failure		403		{object}	errorBody	"only an admin may do this"
//	@Failure		404		{object}	errorBody	"no such person"
//	@Failure		409		{object}	errorBody	"person is removed"
//	@Failure		429		{object}	errorBody	"too many failed logins from this IP"
//	@Router			/admin/v1/people/{id} [patch]
func (c *PeopleController) changeRole(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, peopleadmin.ErrPersonNotFound)
	if !ok {
		return
	}
	var body changeRoleRequest
	if !decodeAdminBody(w, r, &body) {
		return
	}
	person, err := c.service.ChangeRole(r.Context(), callerOf(r.Context()).name(), id, body.Role)
	if err != nil {
		c.writeError(w, r, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, toPersonResponse(person))
}

// createPasswordLink answers POST /admin/v1/people/{id}/password-link.
//
//	@Summary		Make a link to choose a password with
//	@Description	For a person who has none yet or forgot theirs. It works once, for 24 hours, and replaces an
//	@Description	earlier one. Whoever has it can sign in as that person, so give it to nobody else.
//	@Tags			people
//	@Produce		json
//	@Security		AdminToken
//	@Param			id	path		string	true	"person ID"
//	@Success		201	{object}	passwordLinkResponse
//	@Failure		401	{object}	errorBody	"not signed in, or wrong admin token"
//	@Failure		403	{object}	errorBody	"only an admin may do this"
//	@Failure		404	{object}	errorBody	"no such person"
//	@Failure		409	{object}	errorBody	"person is removed"
//	@Failure		429	{object}	errorBody	"too many failed logins from this IP"
//	@Router			/admin/v1/people/{id}/password-link [post]
func (c *PeopleController) createPasswordLink(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, peopleadmin.ErrPersonNotFound)
	if !ok {
		return
	}
	link, err := c.service.CreatePasswordLink(r.Context(), callerOf(r.Context()).name(), id)
	if err != nil {
		c.writeError(w, r, err)
		return
	}
	w.Header().Set(cacheControl, neverCached)
	httpapi.WriteJSON(w, http.StatusCreated, passwordLinkResponse{Secret: link.Secret, ExpiresAt: link.ExpiresAt})
}

// removePerson answers POST /admin/v1/people/{id}/remove.
//
//	@Summary		Take a person's access away and sign them out, or turn down who is waiting
//	@Description	Their email and password are erased for good; the audit log calls them by their ID from then on.
//	@Tags			people
//	@Security		AdminToken
//	@Param			id	path	string	true	"person ID"
//	@Success		204
//	@Failure		401	{object}	errorBody	"not signed in, or wrong admin token"
//	@Failure		403	{object}	errorBody	"only an admin may do this"
//	@Failure		404	{object}	errorBody	"no such person"
//	@Failure		409	{object}	errorBody	"person is already removed"
//	@Failure		429	{object}	errorBody	"too many failed logins from this IP"
//	@Router			/admin/v1/people/{id}/remove [post]
func (c *PeopleController) removePerson(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, peopleadmin.ErrPersonNotFound)
	if !ok {
		return
	}
	if err := c.service.RemovePerson(r.Context(), callerOf(r.Context()).name(), id); err != nil {
		c.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// writeError maps a use-case error to its status; unknown errors are logged
// and answered 500 without detail.
func (c *PeopleController) writeError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, people.ErrInvalidEmail), errors.Is(err, people.ErrInvalidRole):
		writeError(w, http.StatusBadRequest, codeInvalidRequest, err.Error())
	case errors.Is(err, peopleadmin.ErrPersonNotFound):
		writeError(w, http.StatusNotFound, httpapi.CodeNotFound, err.Error())
	case errors.Is(err, peopleadmin.ErrEmailTaken), errors.Is(err, people.ErrRemoved):
		writeError(w, http.StatusConflict, codeConflict, err.Error())
	default:
		writeInternalError(w, r, c.log, "people request failed", err)
	}
}
