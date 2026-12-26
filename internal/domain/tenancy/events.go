package tenancy

import "time"

// Event is something that happened to a team or key. The aggregates record
// events as they change; the app layer saves them with the change (in the
// same transaction, through the outbox) so they are published exactly when
// the change is committed.
type Event interface {
	// EventName is the event's stable name, such as "team.created". It is
	// part of the published contract: never rename one.
	EventName() string
	// AggregateID is the ID of the team the event concerns. Messages are
	// keyed by it, so one team's events stay in order.
	AggregateID() string
	// OccurredAt is when the change happened, in UTC.
	OccurredAt() time.Time
}

// TeamCreated records that a team was created.
type TeamCreated struct {
	TeamID       string
	Slug         string
	Name         string
	Limits       Limits
	BudgetMicros int64
	At           time.Time
}

// TeamLimitsChanged records that a team's rate limits changed.
type TeamLimitsChanged struct {
	TeamID string
	Limits Limits
	At     time.Time
}

// TeamBudgetChanged records that a team's monthly budget changed.
type TeamBudgetChanged struct {
	TeamID       string
	BudgetMicros int64
	At           time.Time
}

// TeamArchived records that a team was archived; its keys stop working.
type TeamArchived struct {
	TeamID string
	At     time.Time
}

// KeyIssued records that an API key was issued to a team. It carries the key's display
// prefix, never the key or its hash.
type KeyIssued struct {
	KeyID     string
	TeamID    string
	Name      string
	Prefix    string
	ExpiresAt *time.Time
	At        time.Time
}

// KeyRevoked records that an API key was revoked.
type KeyRevoked struct {
	KeyID  string
	TeamID string
	At     time.Time
}

// EventName returns "team.created".
func (TeamCreated) EventName() string { return "team.created" }

// EventName returns "team.limits_changed".
func (TeamLimitsChanged) EventName() string { return "team.limits_changed" }

// EventName returns "team.budget_changed".
func (TeamBudgetChanged) EventName() string { return "team.budget_changed" }

// EventName returns "team.archived".
func (TeamArchived) EventName() string { return "team.archived" }

// EventName returns "key.issued".
func (KeyIssued) EventName() string { return "key.issued" }

// EventName returns "key.revoked".
func (KeyRevoked) EventName() string { return "key.revoked" }

// AggregateID returns the team's ID.
func (e TeamCreated) AggregateID() string { return e.TeamID }

// AggregateID returns the team's ID.
func (e TeamLimitsChanged) AggregateID() string { return e.TeamID }

// AggregateID returns the team's ID.
func (e TeamBudgetChanged) AggregateID() string { return e.TeamID }

// AggregateID returns the team's ID.
func (e TeamArchived) AggregateID() string { return e.TeamID }

// AggregateID returns the ID of the team the key belongs to.
func (e KeyIssued) AggregateID() string { return e.TeamID }

// AggregateID returns the ID of the team the key belongs to.
func (e KeyRevoked) AggregateID() string { return e.TeamID }

// OccurredAt returns when the team was created.
func (e TeamCreated) OccurredAt() time.Time { return e.At }

// OccurredAt returns when the limits changed.
func (e TeamLimitsChanged) OccurredAt() time.Time { return e.At }

// OccurredAt returns when the budget changed.
func (e TeamBudgetChanged) OccurredAt() time.Time { return e.At }

// OccurredAt returns when the team was archived.
func (e TeamArchived) OccurredAt() time.Time { return e.At }

// OccurredAt returns when the key was issued.
func (e KeyIssued) OccurredAt() time.Time { return e.At }

// OccurredAt returns when the key was revoked.
func (e KeyRevoked) OccurredAt() time.Time { return e.At }

// recorder collects an aggregate's events until the app layer takes them.
type recorder struct {
	events []Event
}

// PullEvents returns the events recorded since the last call, and forgets
// them, so each is saved once.
func (r *recorder) PullEvents() []Event {
	events := r.events
	r.events = nil
	return events
}

// record adds an event.
func (r *recorder) record(event Event) {
	r.events = append(r.events, event)
}
