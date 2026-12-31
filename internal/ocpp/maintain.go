package ocpp

import (
	"context"
	"log"
	"time"
)

// Maintain runs the lost-stop sweep every 15 seconds and prunes the raw log daily.
func (s *Server) Maintain(ctx context.Context, logDays int) {
	prune := func() {
		if n, err := s.St.PruneLog(ctx, logDays); err != nil {
			log.Printf("log prune: %v", err)
		} else if n > 0 {
			log.Printf("log prune: removed %d frames", n)
		}
	}
	prune()
	s.St.Connected = s.Online
	sweep := time.NewTicker(15 * time.Second)
	day := time.NewTicker(24 * time.Hour)
	defer sweep.Stop()
	defer day.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-sweep.C:
			s.St.CheckList() // a new month starts the limits over
			s.reconcileAll()
			if n, err := s.St.SweepLostStops(ctx); err != nil {
				log.Printf("sweep: %v", err)
			} else if n > 0 {
				log.Printf("sweep: closed %d sessions without a stop", n)
			}
		case <-day.C:
			prune()
		}
	}
}
