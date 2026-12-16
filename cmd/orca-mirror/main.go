package main

import (
	"context"
	"flag"
	"github.com/RainLib/open-review-platform/internal/botlink"
	"github.com/RainLib/open-review-platform/internal/store"
	"log"
	"os"
	"time"
)

func main() {
	path := flag.String("config", "", "private list of mirror sources")
	local := flag.Bool("local-only", false, "accept only local fixtures")
	verify := flag.Bool("verify-personal", false, "compare current personal receipts to mirror")
	every := flag.Duration("interval", 0, "repeat interval, zero runs once")
	flag.Parse()
	if *every != 0 && *every < time.Minute {
		log.Fatal("minimum interval is one minute")
	}
	ctx := context.Background()
	var db *store.PostgresStore
	if *verify {
		if *local {
			log.Fatal("local fixture mode cannot attest platform receipts")
		}
		var err error
		db, err = store.Open(ctx, os.Getenv("CONTROL_DATABASE_URL"))
		if err != nil {
			log.Fatal("database unavailable")
		}
		defer db.Close()
	}
	for {
		var sources []store.MirrorSource
		if botlink.Read(*path, &sources) != nil || len(sources) == 0 {
			log.Fatal("invalid mirror catalog")
		}
		failed := false
		for i, source := range sources {
			if err := store.SyncOrcaMirror(ctx, os.Getenv("OPEN_REVIEW_SKILL_MIRRORS"), source, *local, db); err != nil {
				failed = true
				log.Printf("mirror %d failed", i)
			} else {
				log.Printf("mirror %d synchronized", i)
			}
		}
		if *every == 0 {
			if failed {
				os.Exit(1)
			}
			return
		}
		time.Sleep(*every)
	}
}
