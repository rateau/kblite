package kb

import (
	"context"
	"log"
	"time"
)

// NightlyDue dit si la routine de nuit doit tourner maintenant : à l'heure
// réglée, une fois par jour, ou tout de suite si aucune analyse n'existe.
func (k *KB) NightlyDue(now time.Time) bool {
	h := k.Cfg.Analysis.NightlyHour
	if h < 0 {
		return false
	}
	last, _ := k.Store.getMeta("nightly_day")
	if last == now.Format("2006-01-02") {
		return false
	}
	_, done := k.Store.getMeta("analysis")
	return !done || now.Hour() == h
}

// RunNightly purge le journal, réindexe et recalcule la carte et les trous.
func (k *KB) RunNightly(ctx context.Context, now time.Time) {
	if err := k.Store.setMeta("nightly_day", now.Format("2006-01-02")); err != nil {
		log.Printf("routine de nuit : %v", err)
		return
	}
	if _, err := k.Resync(); err != nil {
		log.Printf("routine de nuit : resync : %v", err)
	}
	if k.Embedder != nil {
		// Compacte l'index vectoriel même si personne n'a cherché depuis
		// les suppressions.
		if _, err := k.Store.BuildVectorIndex(k.Embedder.Model); err != nil {
			log.Printf("routine de nuit : index vectoriel : %v", err)
		}
	}
	a, err := k.Analyze(ctx)
	if err != nil {
		log.Printf("routine de nuit : analyse : %v", err)
		return
	}
	log.Printf("routine de nuit : %d sujets, %d trous, %d recherches sur %d jours", len(a.Topics), len(a.Gaps), a.Queries, a.WindowDays)
}
