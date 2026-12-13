package store

import (
	"context"
	"fmt"
	"time"

	kitstore "github.com/agentkourier/agent-kourier/addons/kit/store"
)

// ClaimKind is the kind of Claude Managed Agents object a claimed ID names. An agent's and an environment's claims of
// one ID are two claims.
type ClaimKind string

// The kinds a claim may be of.
const (
	// ClaimAgent is an agent's ID.
	ClaimAgent ClaimKind = "agent"
	// ClaimEnvironment is an environment's ID.
	ClaimEnvironment ClaimKind = "environment"
)

// Claim is a Claude Managed Agents ID held by a namespace: the first that claimed it.
type Claim struct {
	Kind      ClaimKind
	ID        string
	Namespace string
	// FirstSeen is when the namespace claimed the ID.
	FirstSeen time.Time
	// LastSeen is the holder's latest claim of the ID: when the namespace was last seen carrying it.
	LastSeen time.Time
}

// Claim claims id, of kind, for namespace at now, and returns the namespace that holds it. An ID no namespace holds
// becomes namespace's; the holder's own claim moves the claim's LastSeen forward to now, never back (a leader whose
// clock lags leaves it); another namespace's changes nothing. A claim with no ID or namespace, or of a kind other than
// ClaimAgent and ClaimEnvironment, is refused. An error names neither the ID nor the namespace: the caller logs it, and a
// log does not say who holds an ID.
func (s *Store) Claim(ctx context.Context, kind ClaimKind, id, namespace string, now time.Time) (string, error) {
	if id == "" || namespace == "" || (kind != ClaimAgent && kind != ClaimEnvironment) {
		return "", fmt.Errorf("claim an ID: it needs an ID, a namespace and the kind %s or %s, not %q", ClaimAgent, ClaimEnvironment, kind)
	}
	var holder string
	err := s.Write(ctx, func(q kitstore.Querier) error {
		if _, err := q.Exec(ctx, `INSERT INTO id_claims (id, kind, namespace, first_seen, last_seen) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (id, kind) DO UPDATE SET last_seen = excluded.last_seen
			WHERE id_claims.namespace = excluded.namespace AND excluded.last_seen > id_claims.last_seen`,
			id, string(kind), namespace, now.UnixNano(), now.UnixNano()); err != nil {
			return err
		}
		return q.QueryRow(ctx, `SELECT namespace FROM id_claims WHERE id = ? AND kind = ?`, id, string(kind)).Scan(&holder)
	})
	if err != nil {
		return "", fmt.Errorf("claim an ID of kind %s: %w", kind, err)
	}
	return holder, nil
}

// Claims returns every claim, by kind and ID.
func (s *Store) Claims(ctx context.Context) ([]Claim, error) {
	var out []Claim
	err := s.Reader().Query(ctx, `SELECT kind, id, namespace, first_seen, last_seen FROM id_claims ORDER BY kind, id`, nil,
		func(scan func(...any) error) error {
			var c Claim
			var kind string
			var first, last int64
			if err := scan(&kind, &c.ID, &c.Namespace, &first, &last); err != nil {
				return err
			}
			c.Kind, c.FirstSeen, c.LastSeen = ClaimKind(kind), fromNanos(first), fromNanos(last)
			out = append(out, c)
			return nil
		})
	if err != nil {
		return nil, fmt.Errorf("list claims: %w", err)
	}
	return out, nil
}

// LapseClaims deletes the claims of kind last seen before before, so that their IDs are free to claim again, and returns
// how many it deleted.
func (s *Store) LapseClaims(ctx context.Context, kind ClaimKind, before time.Time) (int, error) {
	var n int64
	err := s.Write(ctx, func(q kitstore.Querier) (err error) {
		n, err = q.Exec(ctx, `DELETE FROM id_claims WHERE kind = ? AND last_seen < ?`, string(kind), before.UnixNano())
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("lapse the %s claims last seen before %s: %w", kind, before.Format(time.RFC3339), err)
	}
	return int(n), nil
}

// fromNanos is a time the store keeps as Unix nanoseconds, in UTC, as the kit reads its own.
func fromNanos(n int64) time.Time { return time.Unix(0, n).UTC() }
