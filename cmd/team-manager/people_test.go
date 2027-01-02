//go:build e2e

package main_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPeople_RolesDecideWhoMayChangeThings: everyone signed in may look;
// only an admin may change teams, keys or people. A new role counts from the
// next request.
func TestPeople_RolesDecideWhoMayChangeThings(t *testing.T) {
	t.Parallel()
	teamID := createTeam(t, "Roles", `"rps":5,"burst":5`)
	changes := map[string]string{
		"/admin/v1/teams":                        `{"slug":"` + uniqueSlug(t) + `","name":"x","rps":1,"burst":1}`,
		"/admin/v1/teams/" + teamID + "/keys":    `{"name":"ci"}`,
		"/admin/v1/people":                       `{"email":"friend@example.com","role":"admin"}`,
		"/admin/v1/teams/" + teamID + "/archive": ``,
	}
	for _, role := range []string{"member", "approver"} {
		t.Run(role, func(t *testing.T) {
			t.Parallel()
			omar, id, email := signedIn(t, role)
			for _, path := range []string{"/admin/v1/teams", "/admin/v1/teams/" + teamID + "/keys", "/admin/v1/people"} {
				assert.Equal(t, http.StatusOK, omar.console(t, http.MethodGet, path, "").code, path)
			}
			for path, body := range changes {
				refused := omar.console(t, http.MethodPost, path, body)
				assert.Equal(t, http.StatusForbidden, refused.code, path)
				assert.Contains(t, refused.body, `"code":"forbidden"`)
			}
			assert.Equal(t, http.StatusForbidden,
				omar.console(t, http.MethodPatch, "/admin/v1/people/"+id, `{"role":"admin"}`).code, "their own role")
			assert.Equal(t, http.StatusForbidden,
				omar.console(t, http.MethodPost, "/admin/v1/people/"+id+"/password-link", "").code)
			assert.Equal(t, []string{"person.signed_up", "person.signed_in: " + role}, auditOf(t, openDatabase(t), email))

			promoted := admin(t, http.MethodPatch, "/admin/v1/people/"+id, `{"role":"admin"}`)
			require.Equal(t, http.StatusOK, promoted.code, promoted.body)
			issued := omar.console(t, http.MethodPost, "/admin/v1/teams/"+teamID+"/keys", `{"name":"ci"}`)
			assert.Equal(t, http.StatusCreated, issued.code, issued.body)
		})
	}
}

// TestPeople_RemovedPersonIsOutAtOnce: removing a person ends their session
// and stops them signing in, until they are added again; the audit log keeps
// who added, changed and removed them.
func TestPeople_RemovedPersonIsOutAtOnce(t *testing.T) {
	t.Parallel()
	pool := openDatabase(t)
	sara, _, saraEmail := signedIn(t, "admin")
	omar, omarID, omarEmail := signedIn(t, "member")

	listed := sara.console(t, http.MethodGet, "/admin/v1/people", "")
	assert.Contains(t, listed.body, `"email":"`+omarEmail+`","role":"member","status":"active"`)
	require.Equal(t, http.StatusConflict,
		sara.console(t, http.MethodPost, "/admin/v1/people", `{"email":"`+omarEmail+`","role":"member"}`).code)
	require.Equal(t, http.StatusOK,
		sara.console(t, http.MethodPatch, "/admin/v1/people/"+omarID, `{"role":"approver"}`).code)
	remove := "/admin/v1/people/" + omarID + "/remove"
	require.Equal(t, http.StatusNoContent, sara.console(t, http.MethodPost, remove, "").code)
	assert.Equal(t, http.StatusConflict, sara.console(t, http.MethodPost, remove, "").code)

	assert.Equal(t, http.StatusUnauthorized, omar.console(t, http.MethodGet, "/admin/v1/me", "").code)
	assert.Equal(t, http.StatusUnauthorized, omar.signIn(t, omarEmail, goodPassword).code)
	assert.NotContains(t, sara.console(t, http.MethodGet, "/admin/v1/people", "").body, omarEmail)
	require.Equal(t, http.StatusCreated,
		sara.console(t, http.MethodPost, "/admin/v1/people", `{"email":"`+omarEmail+`","role":"member"}`).code)
	assert.Contains(t, sara.console(t, http.MethodGet, "/admin/v1/people", "").body,
		`"email":"`+omarEmail+`","role":"member","status":"invited"`)
	assert.Equal(t, http.StatusUnauthorized, omar.signIn(t, omarEmail, goodPassword).code, "the old password is gone")
	require.Equal(t, http.StatusNoContent,
		omar.choosePassword(t, passwordLink(t, personID(t, omarEmail)), goodPassword).code)
	assert.Equal(t, http.StatusNoContent, omar.signIn(t, omarEmail, goodPassword).code)

	assert.Equal(t, []string{
		"person.signed_up", "person.signed_in: admin",
		"person.role_changed: approver", "person.removed: approver", "person.added: member",
	}, auditOf(t, pool, saraEmail))
}

// TestPeople_RemovingSomeoneErasesTheirPersonalData: the email and password
// are gone from every table, even for an admin who removes themselves; the
// audit log still shows that one removed person did it all.
func TestPeople_RemovingSomeoneErasesTheirPersonalData(t *testing.T) {
	t.Parallel()
	pool := openDatabase(t)
	sara, saraID, saraEmail := signedIn(t, "admin")
	created := sara.console(t, http.MethodPost, "/admin/v1/teams",
		`{"slug":"`+uniqueSlug(t)+`","name":"x","rps":1,"burst":1}`)
	require.Equal(t, http.StatusCreated, created.code, created.body)
	passwordLink(t, saraID) // left open

	removed := sara.console(t, http.MethodPost, "/admin/v1/people/"+saraID+"/remove", "")
	require.Equal(t, http.StatusNoContent, removed.code, removed.body)

	var mentions, secrets int
	require.NoError(t, pool.QueryRow(t.Context(), `
		SELECT (SELECT count(*) FROM people WHERE people::text LIKE '%' || $1 || '%')
		     + (SELECT count(*) FROM audit_events WHERE audit_events::text LIKE '%' || $1 || '%'),
		       (SELECT count(*) FROM people WHERE id = $2 AND num_nonnulls(password_hash, password_link_hash) > 0)`,
		saraEmail, saraID).Scan(&mentions, &secrets))
	assert.Zero(t, mentions, "rows that still hold the email")
	assert.Zero(t, secrets, "password hashes kept")
	assert.Equal(t, []string{"person.signed_up", "person.signed_in: admin", "team.created", "person.removed: admin"},
		auditOf(t, pool, "removed person "+saraID))
}

func TestPeople_RefuseBadRequests(t *testing.T) {
	t.Parallel()
	const nobody = "/admin/v1/people/0193f1c2-9d3e-7ee2-8c5a-3f4e5d6c7b8a"
	assert.Equal(t, http.StatusBadRequest,
		admin(t, http.MethodPost, "/admin/v1/people", `{"email":"sara","role":"owner"}`).code)
	assert.Equal(t, http.StatusBadRequest, admin(t, http.MethodPatch, nobody, `{"role":"owner"}`).code)
	assert.Equal(t, http.StatusNotFound, admin(t, http.MethodPatch, nobody, `{"role":"admin"}`).code)
	assert.Equal(t, http.StatusNotFound, admin(t, http.MethodPost, nobody+"/remove", "").code)
	assert.Equal(t, http.StatusNotFound, admin(t, http.MethodPost, nobody+"/password-link", "").code)
}
