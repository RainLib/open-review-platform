package main

import (
	"context"
	"errors"
	"log"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/RainLib/open-review-platform/internal/agentmerge"
	"github.com/RainLib/open-review-platform/internal/config"
	"github.com/RainLib/open-review-platform/internal/credentials"
	"github.com/RainLib/open-review-platform/internal/health"
	"github.com/RainLib/open-review-platform/internal/store"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	cfg, err := config.Load()
	if err != nil {
		log.Fatal(err)
	}
	db, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	backend, ok := any(db).(agentmerge.Store)
	if !ok {
		log.Fatal("agent merge store contract is unavailable")
	}
	resolver, err := credentials.New(cfg, db)
	if err != nil {
		log.Fatal(err)
	}
	if resolver.GitHubApp == nil {
		log.Fatal("GitHub App installation credential is required")
	}
	id := health.EnvironmentWorkerID("AGENT_MERGE_WORKER_ID", "agent-merge-worker")
	reporter := &health.Reporter{Store: db, WorkerID: id, Kind: "agent-merge-worker", Version: health.EnvironmentBuildVersion(), Capacity: 1}
	go reporter.Run(ctx)
	processor := agentmerge.Processor{Store: backend, Resolver: resolver, WorkerID: id, TrustedAPIBase: cfg.GitHub.APIURL}
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		release := reporter.BeginTask()
		worked, err := processor.RunOnce(ctx)
		release()
		if err != nil && !errors.Is(err, context.Canceled) {
			slog.Error("agent merge processing failed", "error", err)
		}
		if worked && err == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
