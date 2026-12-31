package notify

import (
	"context"
	"strings"

	"github.com/L480/plugkeeper/internal/store"
)

// RetryDelivery puts a delivery back on the queue. One whose rendering failed is rendered again from the frozen
// statement or the original event first; if it still does not render it stays failed with the new reason.
func (s *Service) RetryDelivery(ctx context.Context, id int64) error {
	d, err := s.St.GetDelivery(ctx, id)
	if err != nil {
		return err
	}
	if d.Body == "" {
		if err := s.render(ctx, &d); err != nil {
			return store.Conflict("The message does not render: %v", err)
		}
		if err := s.St.UpdateRendered(ctx, &d); err != nil {
			return err
		}
	}
	return s.St.Retry(ctx, id)
}

func (s *Service) render(ctx context.Context, d *store.Delivery) error {
	switch {
	case d.Purpose == "statement" && d.StatementID != nil:
		st, err := s.St.GetStatement(ctx, *d.StatementID)
		if err != nil {
			return err
		}
		if p, err := s.St.PreviewStatement(ctx, st.PersonID, st.PeriodEnd); err == nil {
			st.Skipped = p.ExcludedReview + p.ExcludedNoPrice
		}
		x := s.statementDelivery(ctx, s.emailSettings(ctx), st, d.Recipient, d.Trigger)
		if x.State == "failed" {
			return errf("%s", x.LastError)
		}
		if x.Body == "" {
			return errf("body is empty")
		}
		d.Subject, d.Body, d.RenderedPaid = x.Subject, x.Body, x.RenderedPaid
		return nil
	case d.Purpose == "notification" && d.ChannelID != nil && d.EventID != "":
		c, err := s.St.GetChannel(ctx, *d.ChannelID)
		if err != nil {
			return err
		}
		e, err := s.St.GetEvent(ctx, d.EventID)
		if err != nil {
			return err
		}
		for _, x := range s.deliveriesFor(c, e, d.Trigger, d.Purpose) {
			if x.Recipient != d.Recipient {
				continue
			}
			if x.State == "failed" {
				return errf("%s", x.LastError)
			}
			d.Subject, d.Body, d.ContentType = x.Subject, x.Body, x.ContentType
			return nil
		}
	}
	return errf("%s", strings.TrimSpace("nothing to render this delivery from"))
}
