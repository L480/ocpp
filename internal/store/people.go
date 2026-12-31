package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/mail"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

type Person struct {
	ID             int64      `json:"id"`
	Name           string     `json:"name"`
	Note           string     `json:"note"`
	Active         bool       `json:"active"`
	MonthlyLimitWh *int64     `json:"monthly_limit_wh"`
	Email          string     `json:"email"`
	MonthlyEmail   bool       `json:"monthly_email"`
	RecordOnly     bool       `json:"record_only"`       // statements are proof, for an employer for example, and ask for no payment
	Details        string     `json:"statement_details"` // printed below the name on new statements
	ArchivedAt     *time.Time `json:"archived_at"`
	CreatedAt      time.Time  `json:"created_at"`
	PriceE4        *int64     `json:"price_e4"`
	Deletable      bool       `json:"deletable"`
}

type Card struct {
	ID         int64      `json:"id"`
	UID        string     `json:"uid"`
	Label      string     `json:"label"`
	Kind       string     `json:"kind"`
	PersonID   int64      `json:"person_id"`
	PersonName string     `json:"person_name"`
	Status     string     `json:"status"`
	ValidUntil *time.Time `json:"valid_until"`
	ArchivedAt *time.Time `json:"archived_at"`
	CreatedAt  time.Time  `json:"created_at"`
	PriceE4    *int64     `json:"price_e4"`
	Link       *CardLink  `json:"link"`
	// null = no maximum / default / charging schedule
	MaxCurrent     *int64    `json:"max_current"`
	DefaultCurrent *int64    `json:"default_current"`
	Schedule       *Schedule `json:"schedule"`
}

// Runs tells whether the session is this card's own: a digital card can be handed to another person while a charge with it runs.
func (c Card) Runs(x Session) bool {
	return strings.EqualFold(x.UID, c.UID) && (x.PersonID == nil || *x.PersonID == c.PersonID)
}

var dateRe = regexp.MustCompile(`^\d{4}-\d\d-\d\d$`)

// ParseWhen accepts a local date (start or last second of that day) or an RFC3339 time.
func ParseWhen(v string, loc *time.Location, endOfDay bool) (time.Time, error) {
	v = strings.TrimSpace(v)
	if dateRe.MatchString(v) {
		d, err := time.ParseInLocation("2006-01-02", v, loc)
		if err != nil {
			return time.Time{}, Bad("Invalid date: %s", v)
		}
		if endOfDay {
			return d.AddDate(0, 0, 1).Add(-time.Second).UTC(), nil
		}
		return d.UTC(), nil
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return time.Time{}, Bad("Invalid date or time: %s", v)
	}
	return t.UTC(), nil
}

// ParseUntil is the end of a card's validity: a date means the whole day, so the instant stored is the exclusive start of the next one.
func ParseUntil(v string, loc *time.Location) (time.Time, error) {
	t, err := ParseWhen(v, loc, true)
	if err == nil && dateRe.MatchString(strings.TrimSpace(v)) {
		t = t.Add(time.Second)
	}
	return t, err
}

func (s *Store) ListPeople(ctx context.Context, archived bool) ([]Person, error) {
	pb, err := s.PriceBook(ctx)
	if err != nil {
		return nil, err
	}
	q := `SELECT id,name,note,active,monthly_limit_wh,email,monthly_email,record_only,statement_details,archived_at,created_at,NOT ` + personUsed + ` FROM people`
	if !archived {
		q += ` WHERE archived_at IS NULL`
	}
	return collect(func(r scanner) (p Person, err error) {
		var lim sql.NullInt64
		var arch sql.NullString
		var cr string
		err = r.Scan(&p.ID, &p.Name, &p.Note, &p.Active, &lim, &p.Email, &p.MonthlyEmail, &p.RecordOnly, &p.Details, &arch, &cr, &p.Deletable)
		p.MonthlyLimitWh, p.ArchivedAt, p.CreatedAt = nullInt(lim), ptp(arch), pt(cr)
		_, p.PriceE4 = pb.lookup("person", p.ID, s.Now())
		return
	})(s.r.QueryContext(ctx, q+` ORDER BY name`))
}

func nullInt(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	return &n.Int64
}

// PersonIn is everything a new person is created with; it is validated completely before anything is written.
type PersonIn struct {
	Name           string `json:"name"`
	Note           string `json:"note"`
	MonthlyLimitWh *int64 `json:"monthly_limit_wh"`
	Email          string `json:"email"`
	MonthlyEmail   bool   `json:"monthly_email"`
	RecordOnly     bool   `json:"record_only"`
	Details        string `json:"statement_details"`
}

func cleanEmail(e string) (string, error) {
	e = strings.TrimSpace(e)
	if a, err := mail.ParseAddress(e); e != "" && (err != nil || a.Address != e) {
		return "", Bad("Invalid email address: %s", e)
	}
	return e, nil
}

// cleanDetails keeps the line breaks. The limits keep the head of a statement to a few lines.
func cleanDetails(v string) (string, error) {
	lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(v, "\r\n", "\n")), "\n")
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	v = strings.Join(lines, "\n")
	if len(lines) > 5 || utf8.RuneCountInString(v) > 300 {
		return "", Bad("Details on statements can have up to 300 characters and 5 lines")
	}
	return v, nil
}

func (s *Store) CreatePerson(ctx context.Context, in PersonIn) (int64, error) {
	in.Name = strings.TrimSpace(in.Name)
	var err error
	if in.Email, err = cleanEmail(in.Email); err != nil {
		return 0, err
	}
	if in.Details, err = cleanDetails(in.Details); err != nil {
		return 0, err
	}
	switch {
	case in.Name == "":
		return 0, Bad("Name is required")
	case in.MonthlyLimitWh != nil && *in.MonthlyLimitWh <= 0:
		return 0, Bad("Monthly limit must be positive")
	}
	var id int64
	err = s.tx(ctx, func(tx *sql.Tx) error {
		// the id of a deleted person is never given out again: the change log, events and emails still name it
		r, err := tx.ExecContext(ctx, `INSERT INTO people(id,name,note,monthly_limit_wh,email,monthly_email,record_only,statement_details,created_at) VALUES(
			1+MAX((SELECT COALESCE(MAX(id),0) FROM people),(SELECT COALESCE(MAX(CAST(entity_id AS INTEGER)),0) FROM changes WHERE entity='person')),?,?,?,?,?,?,?,?)`,
			in.Name, in.Note, in.MonthlyLimitWh, in.Email, in.MonthlyEmail, in.RecordOnly, in.Details, ts(s.Now()))
		if err != nil {
			return err
		}
		id, _ = r.LastInsertId()
		return audit(ctx, tx, s.Now(), "person", id, "create", in)
	})
	if isUnique(err) {
		return 0, Conflict("A person named %q already exists", in.Name)
	}
	return id, err
}

type PersonPatch struct {
	Name           *string    `json:"name"`
	Note           *string    `json:"note"`
	Active         *bool      `json:"active"`
	MonthlyLimitWh Opt[int64] `json:"monthly_limit_wh"`
	Email          *string    `json:"email"`
	MonthlyEmail   *bool      `json:"monthly_email"`
	RecordOnly     *bool      `json:"record_only"`
	Details        *string    `json:"statement_details"`
	Archived       *bool      `json:"archived"`
}

func (s *Store) UpdatePerson(ctx context.Context, id int64, p PersonPatch) error {
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM people WHERE id=?`, id).Scan(&n); err != nil || n == 0 {
			return notFound(sql.ErrNoRows)
		}
		r := &run{ctx: ctx, tx: tx}
		set := func(col string, v any) { r.x(`UPDATE people SET `+col+`=? WHERE id=?`, v, id) }
		if p.Name != nil {
			if strings.TrimSpace(*p.Name) == "" {
				return Bad("Name is required")
			}
			set("name", strings.TrimSpace(*p.Name))
		}
		if p.Note != nil {
			set("note", *p.Note)
		}
		if p.Active != nil {
			set("active", *p.Active)
		}
		if p.MonthlyLimitWh.Set {
			if p.MonthlyLimitWh.V != nil && *p.MonthlyLimitWh.V <= 0 {
				return Bad("Monthly limit must be positive")
			}
			set("monthly_limit_wh", p.MonthlyLimitWh.arg())
		}
		if p.Email != nil {
			e, err := cleanEmail(*p.Email)
			if err != nil {
				return err
			}
			set("email", e)
		}
		if p.MonthlyEmail != nil {
			set("monthly_email", *p.MonthlyEmail)
		}
		if p.RecordOnly != nil {
			set("record_only", *p.RecordOnly)
		}
		if p.Details != nil {
			d, err := cleanDetails(*p.Details)
			if err != nil {
				return err
			}
			set("statement_details", d)
		}
		if r.err != nil {
			return r.err
		}
		if p.Archived != nil {
			var v any
			if *p.Archived {
				var open int
				var name string
				_ = tx.QueryRowContext(ctx, `SELECT count(*),COALESCE(MAX(p.name),'') FROM sessions s JOIN people p ON p.id=s.person_id WHERE s.person_id=? AND s.ignored=0 AND (s.state='active' OR s.statement_id IS NULL)`, id).Scan(&open, &name)
				if open > 0 {
					return Conflict("%s still has %d unbilled or running sessions: bill them first", name, open)
				}
				v = ts(s.Now())
			}
			set("archived_at", v)
			if r.err != nil {
				return r.err
			}
			// the cards of an archived person are nobody's; they belong to the person again when they come back
			cards, err := ids2(ctx, tx, `SELECT uid,label FROM cards WHERE person_id=? AND archived_at IS NULL`, id)
			if err != nil {
				return err
			}
			for _, c := range cards {
				who := id
				if *p.Archived {
					who = 0
				}
				if err := s.setOwner(ctx, tx, c[0], who, c[1], ts(s.Now())); err != nil {
					return err
				}
			}
		}
		return audit(ctx, tx, s.Now(), "person", id, "update", p)
	})
	if isUnique(err) {
		return Conflict("A person with this name already exists")
	}
	return err
}

// personUsed is true for a person with any session or statement, also one that is ignored, was moved to someone else or
// only falls into the time the person owned the card.
const personUsed = `(EXISTS(SELECT 1 FROM sessions WHERE person_id=people.id)
	OR EXISTS(SELECT 1 FROM statements WHERE person_id=people.id)
	OR EXISTS(SELECT 1 FROM corrections WHERE person_id=people.id)
	OR EXISTS(SELECT 1 FROM card_owners o JOIN sessions s ON s.owner_id=o.id OR o.uid=s.uid AND s.started_at>=o.from_at AND (o.until_at IS NULL OR s.started_at<o.until_at) WHERE o.person_id=people.id)
	OR EXISTS(SELECT 1 FROM card_owners o JOIN corrections c ON c.owner_id=o.id WHERE o.person_id=people.id))`

// DeletePerson removes a person who never charged, with their cards, prices and the start hooks and links that use the cards.
func (s *Store) DeletePerson(ctx context.Context, id int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var name string
		var used bool
		if err := tx.QueryRowContext(ctx, `SELECT name,`+personUsed+` FROM people WHERE id=?`, id).Scan(&name, &used); err != nil {
			return notFound(err)
		}
		if used {
			return Conflict("%s has sessions or statements and can only be archived", name)
		}
		var other bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM cards c JOIN sessions s ON s.uid=c.uid AND s.person_id IS NOT c.person_id AND s.statement_id IS NULL
			WHERE c.person_id=? AND EXISTS(SELECT 1 FROM prices WHERE scope='card' AND ref_id=c.id))`, id).Scan(&other); err != nil {
			return err
		}
		if other { // the card's price goes with it and would change what the other person still owes
			return Conflict("A card of %s has a price and unbilled sessions of someone else: archive %s instead", name, name)
		}
		r := &run{ctx: ctx, tx: tx}
		channels, err := collect(scanChannel)(tx.QueryContext(ctx, `SELECT `+chCols+` FROM channels WHERE deleted_at IS NULL`))
		if err != nil {
			return err
		}
		for _, c := range channels {
			rest := slices.DeleteFunc(slices.Clone(c.PersonIDs), func(p int64) bool { return p == id })
			if len(rest) == len(c.PersonIDs) {
				continue
			}
			if len(rest) == 0 { // an empty list means everybody
				return Conflict("The notification channel %q is only for %s: change or delete it first", c.Name, name)
			}
			pe, _ := json.Marshal(rest)
			r.x(`UPDATE channels SET person_ids=? WHERE id=?`, string(pe), c.ID)
		}
		hooks, err := collect(func(r scanner) (h [2]any, err error) { err = r.Scan(&h[0], &h[1]); return })(tx.QueryContext(ctx, `SELECT h.id,h.name FROM start_hooks h JOIN cards c ON c.id=h.card_id WHERE c.person_id=?`, id))
		if err != nil {
			return err
		}
		for _, h := range hooks {
			r.x(`DELETE FROM start_hooks WHERE id=?`, h[0])
			if err := audit(ctx, tx, s.Now(), "start_hook", h[0], "delete", map[string]any{"name": h[1], "reason": "person deleted"}); err != nil {
				return err
			}
		}
		cards, err := collect(func(r scanner) (uid string, err error) { err = r.Scan(&uid); return })(tx.QueryContext(ctx, `SELECT uid FROM cards WHERE person_id=? ORDER BY id`, id))
		if err != nil {
			return err
		}
		if err := s.dropLinks(ctx, tx, `card_id IN (SELECT id FROM cards WHERE person_id=?)`, id); err != nil {
			return err
		}
		r.x(`DELETE FROM prices WHERE scope='person' AND ref_id=?1 OR scope='card' AND ref_id IN (SELECT id FROM cards WHERE person_id=?1)`, id)
		r.x(`DELETE FROM card_owners WHERE person_id=?`, id)
		r.x(`DELETE FROM cards WHERE person_id=?`, id)
		r.x(`DELETE FROM people WHERE id=?`, id)
		if r.err != nil {
			return r.err
		}
		return audit(ctx, tx, s.Now(), "person", id, "delete", map[string]any{"name": name, "cards": cards})
	})
}

const cardCols = `c.id,c.uid,c.label,c.kind,c.person_id,p.name,c.status,c.valid_until,c.archived_at,c.created_at,l.cp_id,l.created_at,l.last_used_at,c.max_a,c.default_a,c.schedule_from,c.schedule_to,c.schedule_days,c.schedule_enforced`
const cardFrom = ` FROM cards c JOIN people p ON p.id=c.person_id LEFT JOIN card_links l ON l.card_id=c.id`

func scanCard(r interface{ Scan(...any) error }) (Card, error) {
	var c Card
	var vu, arch, lcp, lcr, lu, hf, ht, hd sql.NullString
	var mx, df sql.NullInt64
	var cr string
	var enforced bool
	err := r.Scan(&c.ID, &c.UID, &c.Label, &c.Kind, &c.PersonID, &c.PersonName, &c.Status, &vu, &arch, &cr, &lcp, &lcr, &lu, &mx, &df, &hf, &ht, &hd, &enforced)
	c.MaxCurrent, c.DefaultCurrent, c.Schedule = nullInt(mx), nullInt(df), scheduleOf(hf, ht, hd, enforced)
	if lcp.Valid {
		c.Link = &CardLink{CP: lcp.String, CreatedAt: pt(lcr.String), LastUsedAt: ptp(lu)}
	}
	c.ValidUntil, c.ArchivedAt, c.CreatedAt = ptp(vu), ptp(arch), pt(cr)
	return c, err
}

func (s *Store) ListCards(ctx context.Context, archived bool) ([]Card, error) {
	pb, err := s.PriceBook(ctx)
	if err != nil {
		return nil, err
	}
	q := `SELECT ` + cardCols + cardFrom
	if !archived {
		q += ` WHERE c.archived_at IS NULL`
	}
	return collect(func(r scanner) (Card, error) {
		c, err := scanCard(r)
		_, c.PriceE4 = pb.lookup("card", c.ID, s.Now())
		return c, err
	})(s.r.QueryContext(ctx, q+` ORDER BY p.name, c.id`))
}

// setOwner makes a person the owner of a card UID from the given time (card ownership is history, like prices) and
// recomputes the sessions that started since. An empty person closes the ownership.
func (s *Store) setOwner(ctx context.Context, tx *sql.Tx, uid string, person int64, label, from string) error {
	var cur int64
	_ = tx.QueryRowContext(ctx, `SELECT person_id FROM card_owners WHERE uid=? AND until_at IS NULL`, uid).Scan(&cur)
	if cur == person && person != 0 {
		return nil
	}
	// whoever got the charging link must not charge for the next owner
	if err := s.dropLinks(ctx, tx, `card_id IN (SELECT id FROM cards WHERE uid=?)`, uid); err != nil {
		return err
	}
	if cur != 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE card_owners SET until_at=? WHERE uid=? AND until_at IS NULL`, ts(s.Now()), uid); err != nil {
			return err
		}
	}
	if person != 0 {
		if _, err := tx.ExecContext(ctx, `INSERT INTO card_owners(uid,person_id,label,from_at) VALUES(?,?,?,?)`, uid, person, label, from); err != nil {
			if strings.Contains(err.Error(), "card ownership overlaps") {
				return Conflict("The card already belonged to someone in that period")
			}
			return err
		}
	}
	list, err := ids(ctx, tx, `SELECT id FROM sessions WHERE uid=? AND orphan_key='' AND started_at>=? AND statement_id IS NULL`, uid, ts(pt(from).Add(-clockSkew)))
	if err != nil {
		return err
	}
	for _, i := range list { // the owner changes, the neighbours do not
		if _, err := s.derive1(ctx, tx, i); err != nil {
			return err
		}
	}
	return nil
}

func NormUID(uid string) string { return strings.ToUpper(strings.TrimSpace(uid)) }

// Earlier as the start of ownership means: the owner starts now, and the earlier sessions of the card that nobody owns
// get this person as a correction. Existing ownership is never touched.
var Earlier = time.Unix(1, 0)

// CreateCard adds a card; an archived card with the same UID is revived instead. The card belongs to the person from `from`
// (zero: now). Earlier sessions of the UID stay unassigned unless the ownership reaches back to them.
func (s *Store) CreateCard(ctx context.Context, uid, label, kind string, personID int64, validUntil *time.Time, from time.Time) (int64, error) {
	uid = NormUID(uid)
	if uid == "" || len(uid) > 20 {
		return 0, Bad("The card UID must be 1 to 20 characters")
	}
	if kind != "rfid" && kind != "digital" {
		return 0, Bad("Invalid card type")
	}
	var id int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var pn int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM people WHERE id=? AND archived_at IS NULL`, personID).Scan(&pn); err != nil || pn == 0 {
			return Bad("Unknown person")
		}
		var arch sql.NullString
		var ownerGone bool
		err := tx.QueryRowContext(ctx, `SELECT c.id,c.archived_at,p.archived_at IS NOT NULL FROM cards c JOIN people p ON p.id=c.person_id WHERE c.uid=?`, uid).Scan(&id, &arch, &ownerGone)
		switch {
		case err == nil && (arch.Valid || ownerGone): // a card whose owner is archived is free again
			if _, err := tx.ExecContext(ctx, `UPDATE cards SET archived_at=NULL,label=?,kind=?,person_id=?,status='active',valid_until=? WHERE id=?`,
				label, kind, personID, nts(validUntil), id); err != nil {
				return err
			}
		case err == nil:
			return Conflict("This card already exists")
		case err == sql.ErrNoRows:
			r, err := tx.ExecContext(ctx, `INSERT INTO cards(uid,label,kind,person_id,valid_until,created_at) VALUES(?,?,?,?,?,?)`,
				uid, label, kind, personID, nts(validUntil), ts(s.Now()))
			if err != nil {
				return err
			}
			id, _ = r.LastInsertId()
		default:
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM rejected_tags WHERE uid=?`, uid); err != nil {
			return err
		}
		since := ts(s.Now())
		if !from.IsZero() && !from.Equal(Earlier) {
			since = ts(from)
		}
		if err := s.setOwner(ctx, tx, uid, personID, label, since); err != nil {
			return err
		}
		if from.Equal(Earlier) {
			orphans, err := ids(ctx, tx, `SELECT id FROM sessions WHERE uid=? AND orphan_key='' AND person_id IS NULL AND ignored=0 AND statement_id IS NULL`, uid)
			if err != nil {
				return err
			}
			for _, i := range orphans {
				if _, err := tx.ExecContext(ctx, `INSERT INTO corrections(session_id,set_person,person_id,owner_id) VALUES(?,1,?,(SELECT id FROM card_owners WHERE uid=? AND until_at IS NULL))
					ON CONFLICT(session_id) DO UPDATE SET set_person=1,person_id=excluded.person_id,owner_id=excluded.owner_id`, i, personID, uid); err != nil {
					return err
				}
				if _, err := s.rederive(ctx, tx, i); err != nil {
					return err
				}
			}
		}
		return audit(ctx, tx, s.Now(), "card", id, "create", map[string]any{"uid": uid, "label": label, "kind": kind, "person_id": personID, "valid_until": validUntil})
	})
	return id, err
}

// CreateDigital makes a card with a random UID for remote start.
func (s *Store) CreateDigital(ctx context.Context, personID int64, label string) (Card, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return Card{}, err
	}
	uid := strings.ToUpper(fmt.Sprintf("D%x", b))[:16]
	id, err := s.CreateCard(ctx, uid, label, "digital", personID, nil, time.Time{})
	if err != nil {
		return Card{}, err
	}
	return s.GetCard(ctx, id)
}

func (s *Store) GetCard(ctx context.Context, id int64) (Card, error) {
	c, err := scanCard(s.r.QueryRowContext(ctx, `SELECT `+cardCols+cardFrom+` WHERE c.id=?`, id))
	return c, notFound(err)
}

type CardPatch struct {
	Label      *string     `json:"label"`
	PersonID   *int64      `json:"person_id"`
	Status     *string     `json:"status"`
	ValidUntil Opt[string] `json:"valid_until"`
	Archived   *bool       `json:"archived"`

	MaxCurrent     Opt[int64]    `json:"max_current,omitzero"`
	DefaultCurrent Opt[int64]    `json:"default_current,omitzero"`
	Schedule       Opt[Schedule] `json:"schedule,omitzero"`
}

func checkAmps(name string, v int64) error {
	if v < minAmps || v > maxAmps {
		return Bad("%s must be between %d and %d A", name, minAmps, maxAmps)
	}
	return nil
}

func (s *Store) UpdateCard(ctx context.Context, id int64, p CardPatch) error {
	var vu any
	if p.ValidUntil.Set && p.ValidUntil.V != nil && *p.ValidUntil.V != "" {
		t, err := ParseUntil(*p.ValidUntil.V, s.Loc)
		if err != nil {
			return err
		}
		vu = ts(t)
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		var uid, label string
		var owner int64
		var arch sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT uid,label,person_id,archived_at FROM cards WHERE id=?`, id).Scan(&uid, &label, &owner, &arch); err != nil {
			return notFound(err)
		}
		r := &run{ctx: ctx, tx: tx}
		set := func(col string, v any) { r.x(`UPDATE cards SET `+col+`=? WHERE id=?`, v, id) }
		if p.Label != nil {
			set("label", *p.Label)
		}
		if p.Status != nil {
			if *p.Status != "active" && *p.Status != "blocked" {
				return Bad("Invalid status")
			}
			set("status", *p.Status)
		}
		if p.ValidUntil.Set {
			set("valid_until", vu)
		}
		if p.MaxCurrent.Set || p.DefaultCurrent.Set || p.Schedule.Set {
			var mx, df sql.NullInt64
			if err := tx.QueryRowContext(ctx, `SELECT max_a,default_a FROM cards WHERE id=?`, id).Scan(&mx, &df); err != nil {
				return err
			}
			newMax, newDef := nullInt(mx), nullInt(df)
			if p.MaxCurrent.Set {
				newMax = p.MaxCurrent.V
			}
			if p.DefaultCurrent.Set {
				newDef = p.DefaultCurrent.V
			}
			if newMax != nil {
				if err := checkAmps("Maximum current", *newMax); err != nil {
					return err
				}
			}
			if newDef != nil {
				if err := checkAmps("Default current", *newDef); err != nil {
					return err
				}
			}
			if newMax != nil && newDef != nil && *newDef > *newMax {
				return Bad("The default current cannot be above the maximum")
			}
			if p.Schedule.Set && p.Schedule.V != nil {
				if err := p.Schedule.V.Check(); err != nil {
					return err
				}
			}
			if p.MaxCurrent.Set {
				set("max_a", p.MaxCurrent.arg())
			}
			if p.DefaultCurrent.Set {
				set("default_a", p.DefaultCurrent.arg())
			}
			if p.Schedule.Set {
				var f, t, d any
				if p.Schedule.V != nil {
					p.Schedule.V.normalize()
					f, t = p.Schedule.V.From, p.Schedule.V.To
					if len(p.Schedule.V.Days) > 0 {
						d = daysText(p.Schedule.V.Days)
					}
				}
				set("schedule_from", f)
				set("schedule_to", t)
				set("schedule_days", d)
				set("schedule_enforced", p.Schedule.V != nil && p.Schedule.V.Enforced)
			}
		}
		who := owner
		if p.PersonID != nil {
			var pn int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM people WHERE id=? AND archived_at IS NULL`, *p.PersonID).Scan(&pn); err != nil || pn == 0 {
				return Bad("Unknown person")
			}
			set("person_id", *p.PersonID)
			who = *p.PersonID
		}
		if p.Archived != nil {
			var v any
			if *p.Archived {
				v, who = ts(s.Now()), 0
			}
			set("archived_at", v)
			arch.Valid = *p.Archived
		}
		if arch.Valid {
			who = 0 // an archived card never owns anything, whoever it is assigned to
		}
		if r.err != nil {
			return r.err
		}
		if p.Label != nil {
			label = *p.Label // a new owner starts with the new name
		}
		if p.PersonID != nil || p.Archived != nil {
			if err := s.setOwner(ctx, tx, uid, who, label, ts(s.Now())); err != nil {
				return err
			}
		}
		if p.Label != nil { // a rename belongs to the period that is open now; the earlier ones keep their name
			r.x(`UPDATE card_owners SET label=? WHERE uid=? AND until_at IS NULL`, label, uid)
			if r.err != nil {
				return r.err
			}
		}
		return audit(ctx, tx, s.Now(), "card", id, "update", p)
	})
}

type RejectedTag struct {
	UID      string    `json:"uid"`
	CP       string    `json:"charge_point"`
	Reason   string    `json:"reason"`
	LastSeen time.Time `json:"last_seen"`
	Count    int       `json:"count"`
	Sessions int       `json:"sessions"` // earlier sessions of this card that nobody owns
}

// RejectedTags lists presentations of cards that are not stored yet (candidates for "assign card").
func (s *Store) RejectedTags(ctx context.Context) ([]RejectedTag, error) {
	return collect(func(r scanner) (t RejectedTag, err error) {
		var seen string
		err = r.Scan(&t.UID, &t.CP, &t.Reason, &seen, &t.Count, &t.Sessions)
		t.LastSeen = pt(seen)
		return
	})(s.r.QueryContext(ctx, `SELECT uid,cp_id,reason,last_seen,count,(SELECT count(*) FROM sessions WHERE uid=rejected_tags.uid AND person_id IS NULL AND ignored=0 AND orphan_key='') FROM rejected_tags WHERE uid NOT IN (SELECT c.uid FROM cards c JOIN people p ON p.id=c.person_id WHERE c.archived_at IS NULL AND p.archived_at IS NULL) ORDER BY last_seen DESC`))
}

func (s *Store) DismissRejected(ctx context.Context, uid string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM rejected_tags WHERE uid=?`, NormUID(uid)); err != nil {
			return err
		}
		return audit(ctx, tx, s.Now(), "rejected_tag", NormUID(uid), "dismiss", nil)
	})
}
