package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/switchyard-hq/team-manager/internal/domain/tenancy"
	"github.com/switchyard-hq/team-manager/internal/infra/postgres/queries"
)

// TenancyTopic is the topic tenancy events are published on. Its messages
// follow resources/contracts/events/tenancy-event.v1.json.
const TenancyTopic = "switchyard.tenancy.v1"

var errUnknownEvent = errors.New("unknown event type")

// Outbox hands queued events to a publisher and marks them published.
type Outbox struct {
	pool *pgxpool.Pool
	now  func() time.Time
}

// OutboxMessage is one queued event.
type OutboxMessage struct {
	ID         int64
	Topic      string
	Key        string // the team ID
	EventType  string // such as team.created
	Payload    []byte // JSON
	OccurredAt time.Time
}

// eventPayload is the JSON body of every tenancy event; fields an event does
// not have are left out.
type eventPayload struct {
	Type         string     `json:"type"`
	TeamID       string     `json:"team_id"`
	KeyID        string     `json:"key_id,omitempty"`
	Slug         string     `json:"slug,omitempty"`
	Name         string     `json:"name,omitempty"`
	RPS          int        `json:"rps,omitempty"`
	Burst        int        `json:"burst,omitempty"`
	BudgetMicros *int64     `json:"budget_micros,omitempty"`
	Prefix       string     `json:"prefix,omitempty"`
	ExpiresAt    *time.Time `json:"expires_at,omitempty"`
	OccurredAt   time.Time  `json:"occurred_at"`
}

// NewOutbox returns the outbox on pool; now stamps published rows.
func NewOutbox(pool *pgxpool.Pool, now func() time.Time) *Outbox {
	return &Outbox{pool: pool, now: now}
}

// Relay takes up to limit of the oldest unpublished messages, passes them to
// publish in order, and marks them published once publish returns nil, all
// in one transaction. If publish fails nothing is marked, so the messages are
// sent again later: consumers must tolerate duplicates (at-least-once).
// Rows another relay holds are skipped. It returns how many were published.
func (o *Outbox) Relay(
	ctx context.Context, limit int, publish func(context.Context, []OutboxMessage) error,
) (int, error) {
	published := 0
	err := pgx.BeginFunc(ctx, o.pool, func(tx pgx.Tx) error {
		query := queries.New(tx)
		rows, err := query.UnpublishedOutboxMessages(ctx, int32(limit)) //nolint:gosec // a small configured batch size
		if err != nil {
			return fmt.Errorf("load outbox: %w", err)
		}
		if len(rows) == 0 {
			return nil
		}
		messages := make([]OutboxMessage, 0, len(rows))
		ids := make([]int64, 0, len(rows))
		for _, row := range rows {
			messages = append(messages, OutboxMessage{
				ID: row.ID, Topic: row.Topic, Key: row.MessageKey, EventType: row.EventType,
				Payload: row.Payload, OccurredAt: row.OccurredAt.UTC(),
			})
			ids = append(ids, row.ID)
		}
		if err := publish(ctx, messages); err != nil {
			return fmt.Errorf("publish outbox: %w", err)
		}
		publishedAt := o.now().UTC()
		if err := query.MarkOutboxMessagesPublished(ctx, queries.MarkOutboxMessagesPublishedParams{
			PublishedAt: &publishedAt, Ids: ids,
		}); err != nil {
			return fmt.Errorf("mark outbox published: %w", err)
		}
		published = len(messages)
		return nil
	})
	if err != nil {
		return 0, err //nolint:wrapcheck // wrapped inside the transaction
	}
	return published, nil
}

// saveEvents queues each event in the outbox and records it in the audit log.
func saveEvents(ctx context.Context, query *queries.Queries, events []tenancy.Event, actor string) error {
	for _, event := range events {
		payload, subject, err := encodeEvent(event)
		if err != nil {
			return err
		}
		if err := query.InsertOutboxMessage(ctx, queries.InsertOutboxMessageParams{
			Topic: TenancyTopic, MessageKey: event.AggregateID(), EventType: event.EventName(),
			Payload: payload, OccurredAt: event.OccurredAt(),
		}); err != nil {
			return fmt.Errorf("queue %s: %w", event.EventName(), err)
		}
		teamID := event.AggregateID()
		if err := query.InsertAuditEvent(ctx, queries.InsertAuditEventParams{
			Actor: actor, Action: event.EventName(), TeamID: &teamID, SubjectID: &subject, OccurredAt: event.OccurredAt(),
		}); err != nil {
			return fmt.Errorf("audit %s: %w", event.EventName(), err)
		}
	}
	return nil
}

// encodeEvent returns the event's JSON payload and the ID of what it is about
// (the key for key events, else the team).
func encodeEvent(event tenancy.Event) ([]byte, string, error) {
	payload := eventPayload{Type: event.EventName(), TeamID: event.AggregateID(), OccurredAt: event.OccurredAt()}
	subject := event.AggregateID()
	switch typed := event.(type) {
	case tenancy.TeamCreated:
		payload.Slug, payload.Name, payload.RPS, payload.Burst = typed.Slug, typed.Name, typed.Limits.RPS, typed.Limits.Burst
		payload.BudgetMicros = &typed.BudgetMicros
	case tenancy.TeamLimitsChanged:
		payload.RPS, payload.Burst = typed.Limits.RPS, typed.Limits.Burst
	case tenancy.TeamBudgetChanged:
		payload.BudgetMicros = &typed.BudgetMicros
	case tenancy.TeamArchived:
	case tenancy.KeyIssued:
		payload.KeyID, payload.Name = typed.KeyID, typed.Name
		payload.Prefix, payload.ExpiresAt = typed.Prefix, typed.ExpiresAt
		subject = typed.KeyID
	case tenancy.KeyRevoked:
		payload.KeyID = typed.KeyID
		subject = typed.KeyID
	default:
		return nil, "", fmt.Errorf("encode %s: %w", event.EventName(), errUnknownEvent)
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, "", fmt.Errorf("encode %s: %w", event.EventName(), err)
	}
	return body, subject, nil
}
