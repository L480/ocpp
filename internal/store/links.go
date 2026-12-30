package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"time"
)

// Results of a charging link besides the Hook* ones.
const (
	LinkStopped    = "stopped"
	LinkNotRunning = "not_running" // no session, or one of another card
	LinkWait       = "wait"        // too soon after the last command
	LinkChanged    = "changed"
)

// CardLink lets its holder start and stop a charge with one digital card on one charger. Only the hash of the token is stored.
type CardLink struct {
	CP         string     `json:"charge_point"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
}

const linkTokenLen = 43 // 32 random bytes in base64url

// SetLink gives a digital card a new link; the token of an earlier one stops working. Without a charger it keeps the one of the
// earlier link or takes the only one there is.
func (s *Store) SetLink(ctx context.Context, cardID int64, cp string) (CardLink, string, error) {
	tok, hash, err := newToken()
	if err != nil {
		return CardLink{}, "", err
	}
	var l CardLink
	err = s.tx(ctx, func(tx *sql.Tx) error {
		c, err := scanCard(tx.QueryRowContext(ctx, `SELECT `+cardCols+cardFrom+` WHERE c.id=? AND c.archived_at IS NULL AND p.archived_at IS NULL`, cardID))
		if err != nil {
			return notFound(err)
		}
		if c.Kind != "digital" {
			return Bad("Only a digital card can have a charging link")
		}
		if cp == "" && c.Link != nil {
			cp = c.Link.CP
		}
		cps, err := s.loadCP(ctx, tx, "")
		if err != nil {
			return err
		}
		if cp == "" && len(cps) == 1 {
			cp = cps[0].ID
		}
		known := false
		for _, k := range cps {
			known = known || k.ID == cp
		}
		if !known {
			return Bad("Unknown charger")
		}
		now := ts(s.Now())
		if _, err := tx.ExecContext(ctx, `INSERT INTO card_links(card_id,cp_id,token_hash,created_at) VALUES(?,?,?,?)
			ON CONFLICT(card_id) DO UPDATE SET cp_id=excluded.cp_id,token_hash=excluded.token_hash,created_at=excluded.created_at,last_used_at=NULL`, cardID, cp, hash, now); err != nil {
			return err
		}
		l = CardLink{CP: cp, CreatedAt: pt(now)}
		return audit(ctx, tx, s.Now(), "card", cardID, "link:create", map[string]any{"charge_point": cp, "replaced": c.Link != nil})
	})
	return l, tok, err
}

func (s *Store) DeleteLink(ctx context.Context, cardID int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		return s.dropLinks(ctx, tx, `card_id=?`, cardID)
	})
}

func (s *Store) dropLinks(ctx context.Context, tx *sql.Tx, where string, arg any) error {
	cards, err := ids(ctx, tx, `DELETE FROM card_links WHERE `+where+` RETURNING card_id`, arg)
	if err != nil {
		return err
	}
	for _, id := range cards {
		if err := audit(ctx, tx, s.Now(), "card", id, "link:delete", nil); err != nil {
			return err
		}
	}
	return nil
}

// LinkCard finds the card of a link token. The token is 256 random bits, so the lookup by its hash needs no rate limit.
func (s *Store) LinkCard(ctx context.Context, token string) (Card, error) {
	if len(token) != linkTokenLen {
		return Card{}, ErrNotFound
	}
	sum := sha256.Sum256([]byte(token))
	c, err := scanCard(s.r.QueryRowContext(ctx, `SELECT `+cardCols+cardFrom+` WHERE l.token_hash=? AND c.kind='digital' AND c.archived_at IS NULL AND p.archived_at IS NULL`, sum[:]))
	return c, notFound(err)
}

// RecordLinkCall notes a command that went to the charger.
func (s *Store) RecordLinkCall(ctx context.Context, cardID int64, action, result string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE card_links SET last_used_at=? WHERE card_id=?`, ts(s.Now()), cardID); err != nil {
			return err
		}
		return audit(ctx, tx, s.Now(), "card", cardID, "link:"+action, map[string]string{"result": result})
	})
}
