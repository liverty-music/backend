package rdb

import (
	"context"
	"database/sql"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// TicketRepository implements entity.TicketRepository for PostgreSQL.
type TicketRepository struct {
	db        *Database
	announcer Announcer
}

// Compile-time interface compliance check.
var _ entity.TicketRepository = (*TicketRepository)(nil)

const (
	ticketSelectColumns = `
		id, order_id, user_id, event_id,
		identity_verification_id, resale_without_consent_prohibited, status, issue_time, admit_time
	`
	ticketListByUserQuery         = `SELECT ` + ticketSelectColumns + ` FROM tickets WHERE user_id = $1 ORDER BY issue_time DESC, id`
	ticketListByUserAndEventQuery = `SELECT ` + ticketSelectColumns + ` FROM tickets WHERE user_id = $1 AND event_id = $2 ORDER BY issue_time, id`
	ticketListByOrderQuery        = `SELECT ` + ticketSelectColumns + ` FROM tickets WHERE order_id = $1 ORDER BY issue_time, id`
	ticketGetQuery                = `SELECT ` + ticketSelectColumns + ` FROM tickets WHERE id = $1`

	// ticketAdmitLockQuery takes the ticket's row lock, which a draw takes
	// before it allocates a listing of the ticket and Issue before it voids
	// it. Admit reads everything it decides on in later statements: under
	// READ COMMITTED a statement that waited for the lock re-checks only the
	// locked row, so its read of the listings would be from before the wait.
	ticketAdmitLockQuery = `SELECT id FROM tickets WHERE id = $1 FOR UPDATE`

	// ticketBeingSold is true when a listing of the ticket is being sold
	// (entity.ResaleListing.IsBeingSold): Listed and allocated to a Won entry.
	ticketBeingSold = `EXISTS (
		SELECT 1 FROM resale_listings rl
		JOIN resale_entries re ON re.id = rl.resale_entry_id
		WHERE rl.ticket_id = $1 AND rl.status = 1 AND re.state = 2
	)`

	// ticketAdmitQuery admits the locked ticket, and the Admission is inserted
	// from the UPDATE's RETURNING rows, so the admitted time and the Admission
	// are stored together or not at all. The Scanner row is share-locked and
	// must not be Revoked, so a Revoke either commits first (nothing is
	// admitted) or waits until the admission is decided.
	ticketAdmitQuery = `
		WITH scanner AS (
			SELECT id FROM scanners WHERE id = $2::uuid AND status <> 3 FOR SHARE
		), admitted AS (
			UPDATE tickets SET admit_time = $3
			WHERE id = $1 AND status = 1 AND admit_time IS NULL AND EXISTS (SELECT 1 FROM scanner)
				AND NOT ` + ticketBeingSold + `
			RETURNING id, event_id, admit_time
		), recorded AS (
			INSERT INTO admissions (ticket_id, event_id, scanner_id, admit_time)
			SELECT id, event_id, $2::uuid, admit_time FROM admitted
			RETURNING ticket_id
		)
		SELECT count(*) FROM recorded
	`

	// ticketAdmitStateQuery explains why ticketAdmitQuery admitted nothing.
	ticketAdmitStateQuery = `
		SELECT t.status, t.admit_time,
		       EXISTS (SELECT 1 FROM scanners WHERE id = $2::uuid AND status <> 3),
		       ` + ticketBeingSold + `
		FROM tickets t WHERE t.id = $1
	`
)

// NewTicketRepository creates a new ticket repository instance.
func NewTicketRepository(db *Database, announcer Announcer) *TicketRepository {
	return &TicketRepository{db: db, announcer: announcer}
}

// ListByUser returns every ticket bound to the given user, Issued and Voided
// alike, most recently issued first.
func (r *TicketRepository) ListByUser(ctx context.Context, userID entity.UserID) ([]*entity.Ticket, error) {
	rows, err := r.db.Pool.Query(ctx, ticketListByUserQuery, string(userID))
	if err != nil {
		return nil, toAppErr(err, "failed to list tickets by user", slog.String("user_id", string(userID)))
	}
	defer rows.Close()
	return scanTickets(rows)
}

// ListByUserAndEvent returns the user's tickets for the event, Issued and
// Voided alike, in issue order.
func (r *TicketRepository) ListByUserAndEvent(ctx context.Context, userID entity.UserID, eventID string) ([]*entity.Ticket, error) {
	rows, err := r.db.Pool.Query(ctx, ticketListByUserAndEventQuery, string(userID), eventID)
	if err != nil {
		return nil, toAppErr(err, "failed to list tickets by user and event",
			slog.String("user_id", string(userID)), slog.String("event_id", eventID))
	}
	defer rows.Close()
	return scanTickets(rows)
}

// ListByOrder returns the tickets the Order issued, in issue order.
func (r *TicketRepository) ListByOrder(ctx context.Context, orderID entity.OrderID) ([]*entity.Ticket, error) {
	rows, err := r.db.Pool.Query(ctx, ticketListByOrderQuery, string(orderID))
	if err != nil {
		return nil, toAppErr(err, "failed to list tickets by order", slog.String("order_id", string(orderID)))
	}
	defer rows.Close()
	return scanTickets(rows)
}

// Admit admits the ticket through the Scanner at admittedTime, at most once,
// storing its Admission in the same statement.
//
// # Announces
//
// TICKET.admitted with the Ticket and its admit time, in the
// transaction of the admission, when the outcome is Admitted. Nothing on
// AlreadyAdmitted or Voided.
func (r *TicketRepository) Admit(ctx context.Context, ticketID entity.TicketID, scannerID entity.ScannerID, admittedTime time.Time) (entity.AdmitResult, error) {
	attrs := []slog.Attr{slog.String("ticket_id", string(ticketID)), slog.String("scanner_id", string(scannerID))}

	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return entity.AdmitResult{}, toAppErr(err, "failed to begin admit transaction", attrs...)
	}
	// Rollback is a no-op after a successful Commit.
	defer func() { _ = tx.Rollback(ctx) }()

	var locked string
	if err := tx.QueryRow(ctx, ticketAdmitLockQuery, string(ticketID)).Scan(&locked); err != nil {
		return entity.AdmitResult{}, toAppErr(err, "failed to lock the ticket", attrs...)
	}
	var admittedCount int
	if err := tx.QueryRow(ctx, ticketAdmitQuery, string(ticketID), string(scannerID), admittedTime).Scan(&admittedCount); err != nil {
		return entity.AdmitResult{}, toAppErr(err, "failed to admit ticket", attrs...)
	}
	if admittedCount != 1 {
		return refusedAdmission(ctx, tx, ticketID, scannerID, attrs)
	}
	if err := r.announceAdmitted(ctx, tx, ticketID, attrs); err != nil {
		return entity.AdmitResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return entity.AdmitResult{}, toAppErr(err, "failed to commit admit transaction", attrs...)
	}
	return entity.AdmitResult{Outcome: entity.AdmitOutcomeAdmitted, AdmitTime: admittedTime}, nil
}

// refusedAdmission reads, inside tx and so under the ticket's lock, why the
// ticket was not admitted.
func refusedAdmission(ctx context.Context, tx pgx.Tx, ticketID entity.TicketID, scannerID entity.ScannerID, attrs []slog.Attr) (entity.AdmitResult, error) {
	var (
		status                   int16
		admittedAt               sql.NullTime
		scannerUsable, beingSold bool
	)
	if err := tx.QueryRow(ctx, ticketAdmitStateQuery, string(ticketID), string(scannerID)).Scan(&status, &admittedAt, &scannerUsable, &beingSold); err != nil {
		return entity.AdmitResult{}, toAppErr(err, "failed to read ticket admission state", attrs...)
	}
	ticket := &entity.Ticket{ID: ticketID, Status: entity.TicketStatus(status), AdmitTime: optionalTime(admittedAt)}
	return ticket.AdmitOutcome(scannerUsable, beingSold)
}

// announceAdmitted records TICKET.admitted with the admitted Ticket, inside tx.
func (r *TicketRepository) announceAdmitted(ctx context.Context, tx pgx.Tx, ticketID entity.TicketID, attrs []slog.Attr) error {
	rows, err := tx.Query(ctx, ticketGetQuery, string(ticketID))
	if err != nil {
		return toAppErr(err, "failed to read the admitted ticket", attrs...)
	}
	tickets, err := scanTickets(rows)
	rows.Close()
	if err != nil {
		return err
	}
	if len(tickets) != 1 {
		return apperr.New(codes.Internal, "admitted ticket not found", attrs...)
	}
	return announce(ctx, r.announcer, tx, entity.SubjectTicketAdmitted, tickets[0])
}

// scanTickets maps a multi-row result into a slice of entity.Ticket; the slice
// is empty, never nil, when there are no rows.
func scanTickets(rows interface {
	Next() bool
	Scan(dest ...any) error
	Err() error
}) ([]*entity.Ticket, error) {
	tickets := []*entity.Ticket{}
	for rows.Next() {
		var (
			t                      entity.Ticket
			id                     string
			orderID                string
			userID                 string
			eventID                string
			identityVerificationID sql.NullString
			status                 int16
			admittedAt             sql.NullTime
		)
		if err := rows.Scan(
			&id, &orderID, &userID, &eventID,
			&identityVerificationID, &t.ResaleWithoutConsentProhibited, &status, &t.IssueTime, &admittedAt,
		); err != nil {
			return nil, toAppErr(err, "failed to scan ticket")
		}
		t.ID = entity.TicketID(id)
		t.OrderID = entity.OrderID(orderID)
		t.UserID = entity.UserID(userID)
		t.EventID = eventID
		if identityVerificationID.Valid {
			t.IdentityVerificationID = identityVerificationID.String
		}
		t.Status = entity.TicketStatus(status)
		if admittedAt.Valid {
			admitted := admittedAt.Time
			t.AdmitTime = &admitted
		}
		tickets = append(tickets, &t)
	}
	if err := rows.Err(); err != nil {
		return nil, toAppErr(err, "error iterating ticket rows")
	}
	return tickets, nil
}
