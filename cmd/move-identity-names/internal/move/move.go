// Package move holds the rules of the one-time move of the names typed at
// sign-up from Zitadel to the User's full name (OpenSpec change
// separate-display-name-from-legal-name, design decision 6). Nothing it
// prints holds a name.
package move

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/zitadel"
)

// Placeholder is the value the sign-up pages write into all three name fields
// of an identity. An identity that holds it has no name.
const Placeholder = "Fan"

// Run is which of the two runs to do.
type Run string

// The two runs. Copy writes the full name where a User has none; Overwrite
// sets the name fields of the identities whose User has a full name to
// [Placeholder], which cannot be undone.
const (
	Copy      Run = "copy"
	Overwrite Run = "overwrite"
)

// Identities are the names at Zitadel.
type Identities interface {
	List(ctx context.Context, orgID string) ([]zitadel.IdentityName, error)
	Overwrite(ctx context.Context, id, name string) error
}

// The outcomes counted for each identity.
const (
	outcomeNoUser      = "identity without a User"
	outcomePlaceholder = "identity already holds the placeholder"
	outcomeHasFullName = "User already has a full name"
	outcomeUnusable    = "User without a full name and an unusable typed name, left as it is"
	outcomeNoFullName  = "User without a full name, identity left as it is"
	outcomeCopied      = "full name copied"
	outcomeOverwritten = "identity overwritten"
)

// DB is the part of a database connection the runs use.
type DB interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

const (
	userQuery = `SELECT id, full_name IS NOT NULL FROM users WHERE provider_user_id = $1`
	// copyQuery writes only where no full name is stored, so a name the fan
	// gives meanwhile is kept.
	copyQuery = `UPDATE users SET full_name = $2 WHERE id = $1 AND full_name IS NULL RETURNING id`
)

// Do runs run over every identity of the organization and prints to out the
// count of each outcome and the ids of its Users. With dryRun it changes
// nothing and reports what it would do.
func Do(ctx context.Context, run Run, dryRun bool, orgID string, identities Identities, db DB, out io.Writer) error {
	if run != Copy && run != Overwrite {
		return fmt.Errorf("unknown run %q", run)
	}
	names, err := identities.List(ctx, orgID)
	if err != nil {
		return fmt.Errorf("list identities: %w", err)
	}

	m := &mover{run: run, dryRun: dryRun, identities: identities, db: db, counts: map[string]int{}, users: map[string][]string{}}
	// A run that fails midway still says what it changed.
	defer m.report(out, len(names))
	for _, n := range names {
		if err := m.move(ctx, n); err != nil {
			return err
		}
	}
	return nil
}

// mover is one run and what it has done so far.
type mover struct {
	run        Run
	dryRun     bool
	identities Identities
	db         DB
	counts     map[string]int
	users      map[string][]string
}

func (m *mover) move(ctx context.Context, n zitadel.IdentityName) error {
	var userID string
	var hasFullName bool
	err := m.db.QueryRow(ctx, userQuery, n.ID).Scan(&userID, &hasFullName)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		m.counts[outcomeNoUser]++
		return nil
	case err != nil:
		return fmt.Errorf("read the User of an identity: %w", err)
	}

	var outcome string
	switch {
	case n.GivenName == Placeholder && n.FamilyName == Placeholder:
		outcome = outcomePlaceholder
	case m.run == Copy:
		outcome, err = m.copyName(ctx, userID, hasFullName, n)
	default:
		outcome, err = m.overwrite(ctx, userID, hasFullName, n.ID)
	}
	if err != nil {
		return err
	}
	m.counts[outcome]++
	m.users[outcome] = append(m.users[outcome], userID)
	return nil
}

func (m *mover) copyName(ctx context.Context, userID string, hasFullName bool, n zitadel.IdentityName) (string, error) {
	if hasFullName {
		return outcomeHasFullName, nil
	}
	name, ok := FullName(n.GivenName, n.FamilyName)
	if !ok {
		return outcomeUnusable, nil
	}
	if m.dryRun {
		return outcomeCopied, nil
	}
	var updated string
	err := m.db.QueryRow(ctx, copyQuery, userID, name).Scan(&updated)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return outcomeHasFullName, nil
	case err != nil:
		// The error of the store can quote the value it refused.
		return "", fmt.Errorf("store the full name of user %s failed", userID)
	}
	return outcomeCopied, nil
}

func (m *mover) overwrite(ctx context.Context, userID string, hasFullName bool, identityID string) (string, error) {
	// Without a full name the identity holds the only copy of the typed name.
	if !hasFullName {
		return outcomeNoFullName, nil
	}
	if !m.dryRun {
		if err := m.identities.Overwrite(ctx, identityID, Placeholder); err != nil {
			return "", fmt.Errorf("overwrite the identity of user %s: %w", userID, err)
		}
	}
	return outcomeOverwritten, nil
}

func (m *mover) report(out io.Writer, identities int) {
	suffix := ""
	if m.dryRun {
		suffix = " (dry run: nothing changed)"
	}
	_, _ = fmt.Fprintf(out, "%s run over %d identities%s\n", m.run, identities, suffix)
	for _, o := range slices.Sorted(maps.Keys(m.counts)) {
		_, _ = fmt.Fprintf(out, "%s: %d\n", o, m.counts[o])
		for _, id := range m.users[o] {
			_, _ = fmt.Fprintf(out, "  user %s\n", id)
		}
	}
}

// FullName joins the two names typed at sign-up into a full name: the family
// name first, as in 山田 花子, or the given name first when both are written in
// Latin letters. It reports false when the result breaks the User's full name
// rule, a blank one included.
func FullName(given, family string) (string, bool) {
	given, family = strings.TrimSpace(given), strings.TrimSpace(family)
	first, second := family, given
	if latin(given) && latin(family) {
		first, second = given, family
	}
	name := strings.TrimSpace(first + " " + second)
	if name == "" || entity.ValidatePersonalDetails(&name, nil) != nil {
		return "", false
	}
	return name, true
}

// latin reports whether s has a letter and every letter of it is Latin.
func latin(s string) bool {
	found := false
	for _, r := range s {
		if !unicode.IsLetter(r) {
			continue
		}
		if !unicode.Is(unicode.Latin, r) {
			return false
		}
		found = true
	}
	return found
}
