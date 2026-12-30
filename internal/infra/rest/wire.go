package rest

import (
	"time"

	"github.com/switchyard-hq/team-manager/internal/app/keysnapshot"
	"github.com/switchyard-hq/team-manager/internal/app/teamadmin"
	"github.com/switchyard-hq/team-manager/internal/domain/people"
	"github.com/switchyard-hq/team-manager/internal/domain/tenancy"
)

// createTeamRequest creates a team.
type createTeamRequest struct {
	// Unique short name: 3-40 lowercase letters, digits and hyphens, starting with a letter.
	Slug string `example:"support-assist" json:"slug" validate:"required"`
	// Display name, 1-100 characters.
	Name string `example:"Support Assist" json:"name" validate:"required"`
	// Requests per second the team may send, 1-10000.
	RPS int `example:"20" json:"rps" maximum:"10000" minimum:"1"`
	// Most requests in a burst; at least rps, at most 20000.
	Burst int `example:"40" json:"burst" maximum:"20000" minimum:"1"`
	// Monthly budget in micro-dollars (1 USD = 1000000).
	BudgetMicros int64 `example:"300000000" json:"budget_micros" minimum:"0"`
} //	@name	CreateTeamRequest

// updateTeamRequest changes a team; fields left out stay as they are.
type updateTeamRequest struct {
	// New requests per second; give burst with it.
	RPS *int `example:"50" json:"rps,omitempty" maximum:"10000" minimum:"1"`
	// New burst; give rps with it.
	Burst *int `example:"100" json:"burst,omitempty" maximum:"20000" minimum:"1"`
	// New monthly budget in micro-dollars.
	BudgetMicros *int64 `example:"150000000" json:"budget_micros,omitempty" minimum:"0"`
} //	@name	UpdateTeamRequest

// teamResponse is a team.
type teamResponse struct {
	ID           string     `example:"0193f1c2-7b1e-7cc0-9a3e-1f2d3c4b5a69" json:"id"`
	Slug         string     `example:"support-assist"                       json:"slug"`
	Name         string     `example:"Support Assist"                       json:"name"`
	RPS          int        `example:"20"                                   json:"rps"`
	Burst        int        `example:"40"                                   json:"burst"`
	BudgetMicros int64      `example:"300000000"                            json:"budget_micros"`
	CreatedAt    time.Time  `json:"created_at"`
	ArchivedAt   *time.Time `json:"archived_at,omitempty"` // set once archived
} //	@name	Team

// teamList is every team, oldest first.
type teamList struct {
	Data []teamResponse `json:"data"`
} //	@name	TeamList

// issueKeyRequest issues an API key.
type issueKeyRequest struct {
	// What the team calls the key, 1-100 characters.
	Name string `example:"ci" json:"name" validate:"required"`
	// When the key stops working (RFC 3339, in the future); left out, it never expires.
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
} //	@name	IssueKeyRequest

// keyResponse is an API key, without the key itself.
type keyResponse struct {
	ID     string `example:"0193f1c2-8c2f-7dd1-8b4f-2e3d4c5b6a70" json:"id"`
	TeamID string `example:"0193f1c2-7b1e-7cc0-9a3e-1f2d3c4b5a69" json:"team_id"`
	Name   string `example:"ci"                                   json:"name"`
	// The key's first characters, to tell keys apart.
	Prefix    string     `example:"sk-sy-4fK2"        json:"prefix"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
	// Whether the key works now: not revoked and not expired.
	Active bool `example:"true" json:"active"`
} //	@name	APIKey

// issuedKeyResponse is a new key with the key itself, shown this once.
type issuedKeyResponse struct {
	keyResponse

	// The key. Store it now: it is never shown again.
	Key string `example:"sk-sy-4fK2..." json:"key"`
} //	@name	IssuedAPIKey

// keyList is a team's keys, oldest first.
type keyList struct {
	Data []keyResponse `json:"data"`
} //	@name	APIKeyList

// addPersonRequest gives a person access before they ask.
type addPersonRequest struct {
	Email string `example:"sara@example.com" json:"email" validate:"required"`
	// member and approver may look at everything; admin may also change it.
	Role string `enums:"member,approver,admin" json:"role" validate:"required"`
} //	@name	AddPersonRequest

// changeRoleRequest gives a person another role.
type changeRoleRequest struct {
	Role string `enums:"member,approver,admin" json:"role" validate:"required"`
} //	@name	ChangeRoleRequest

// personResponse is a person who may use the console.
type personResponse struct {
	ID    string `example:"0193f1c2-9d3e-7ee2-8c5a-3f4e5d6c7b8a" json:"id"`
	Email string `example:"sara@example.com"                     json:"email"`
	// Left out while they wait for an admin.
	Role string `enums:"member,approver,admin" json:"role,omitempty"`
	// waiting: signed up, and an admin has to give them a role; invited: added by an admin, and has to choose
	// a password with a link; active: can sign in.
	Status string `enums:"waiting,invited,active" json:"status"`
	// When they signed up or were added.
	AddedAt time.Time `json:"added_at"`
} //	@name	Person

// personList is everyone who may use the console, by email.
type personList struct {
	Data []personResponse `json:"data"`
} //	@name	PersonList

// meResponse is the caller.
type meResponse struct {
	// The person's email; left out for the admin token.
	Email string `example:"sara@example.com"    json:"email,omitempty"`
	Role  string `enums:"member,approver,admin" json:"role"`
} //	@name	Me

// credentialsRequest is what a person signs up or in with.
type credentialsRequest struct {
	Email    string `example:"sara@example.com"    json:"email"    validate:"required"`
	Password string `example:"four words in a row" json:"password" validate:"required"`
} //	@name	Credentials

// choosePasswordRequest sets a password through a link.
type choosePasswordRequest struct {
	// The link's secret, as the admin got it.
	Secret   string `json:"secret"                 validate:"required"`
	Password string `example:"four words in a row" json:"password"     validate:"required"`
} //	@name	ChoosePasswordRequest

// passwordLinkResponse is a new password link; its secret is shown only once.
type passwordLinkResponse struct {
	Secret    string    `json:"secret"`
	ExpiresAt time.Time `json:"expires_at"`
} //	@name	PasswordLink

// sessionCheckRequest asks who a session belongs to.
type sessionCheckRequest struct {
	// The value of the switchyard_session cookie.
	Session string `json:"session" validate:"required"`
} //	@name	SessionCheck

// checkedSessionResponse answers a session check.
type checkedSessionResponse struct {
	// Null when nobody is signed in with the session.
	Person *checkedPerson `extensions:"x-nullable" json:"person"`
} //	@name	CheckedSession

// checkedPerson is who a session belongs to.
type checkedPerson struct {
	ID    string `json:"id"`
	Email string `json:"email"`
	Role  string `enums:"member,approver,admin" json:"role"`
} //	@name	CheckedPerson

func toPersonResponse(person *people.Person) personResponse {
	state := person.State()
	return personResponse{
		ID: state.ID, Email: state.Email, Role: string(state.Role),
		Status: string(person.Status()), AddedAt: state.AddedAt,
	}
}

func (u updateTeamRequest) toChanges() (teamadmin.TeamChanges, error) {
	changes := teamadmin.TeamChanges{BudgetMicros: u.BudgetMicros}
	switch {
	case u.RPS != nil && u.Burst != nil:
		changes.Limits = &tenancy.Limits{RPS: *u.RPS, Burst: *u.Burst}
	case u.RPS != nil || u.Burst != nil:
		return teamadmin.TeamChanges{}, errLimitsTogether
	}
	return changes, nil
}

func toTeamResponse(team *tenancy.Team) teamResponse {
	limits := team.Limits()
	return teamResponse{
		ID: team.ID(), Slug: team.Slug(), Name: team.Name(), RPS: limits.RPS, Burst: limits.Burst,
		BudgetMicros: team.BudgetMicros(), CreatedAt: team.CreatedAt(), ArchivedAt: optionalTime(team.ArchivedAt()),
	}
}

func toKeyResponse(key *tenancy.APIKey, now time.Time) keyResponse {
	return keyResponse{
		ID: key.ID(), TeamID: key.TeamID(), Name: key.Name(), Prefix: key.Prefix(), CreatedAt: key.CreatedAt(),
		ExpiresAt: optionalTime(key.ExpiresAt()), RevokedAt: optionalTime(key.RevokedAt()), Active: key.Active(now),
	}
}

// optionalTime leaves a zero time out of the JSON.
func optionalTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// keySnapshotResponse is every active key with its team (the internal API,
// as resources/contracts/http/team-manager-internal.v1.yaml has it).
type keySnapshotResponse struct {
	GeneratedAt time.Time            `json:"generated_at"`
	Credentials []snapshotCredential `json:"credentials"`
} //	@name	KeySnapshot

// snapshotCredential is one active key, known by its hash.
type snapshotCredential struct {
	KeyID string `example:"0193f1c2-8c2f-7dd1-8b4f-2e3d4c5b6a70" json:"key_id"`
	// Hex SHA-256 of the plaintext key; the key itself is never stored or sent.
	KeyHash   string       `example:"00000000000000000000000000000000000000000000000000000000000000aa" json:"key_hash"`
	ExpiresAt *time.Time   `json:"expires_at"` // null: never expires
	Team      snapshotTeam `json:"team"`
} //	@name	Credential

// snapshotTeam is what a gateway needs to know about a key's team.
type snapshotTeam struct {
	ID             string `example:"0193f1c2-7b1e-7cc0-9a3e-1f2d3c4b5a69" json:"id"`
	Slug           string `example:"support-assist"                       json:"slug"`
	RateLimitRPS   int    `example:"20"                                   json:"rate_limit_rps"`
	RateLimitBurst int    `example:"40"                                   json:"rate_limit_burst"`
	// Monthly budget in micro-dollars; 0 means none.
	BudgetMicros int64 `example:"300000000" json:"budget_micros"`
} //	@name	SnapshotTeam

func toKeySnapshotResponse(snapshot keysnapshot.Snapshot) keySnapshotResponse {
	credentials := make([]snapshotCredential, 0, len(snapshot.Credentials))
	for _, credential := range snapshot.Credentials {
		team := credential.Team
		credentials = append(credentials, snapshotCredential{
			KeyID: credential.KeyID, KeyHash: credential.KeyHash, ExpiresAt: credential.ExpiresAt,
			Team: snapshotTeam{
				ID: team.ID, Slug: team.Slug, RateLimitRPS: team.Limits.RPS, RateLimitBurst: team.Limits.Burst,
				BudgetMicros: team.BudgetMicros,
			},
		})
	}
	return keySnapshotResponse{GeneratedAt: snapshot.GeneratedAt, Credentials: credentials}
}
