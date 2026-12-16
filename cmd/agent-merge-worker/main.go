package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/RainLib/open-review-platform/internal/agentmerge"
	"github.com/RainLib/open-review-platform/internal/botlink"
	"github.com/RainLib/open-review-platform/internal/config"
	"github.com/RainLib/open-review-platform/internal/credentials"
	"github.com/RainLib/open-review-platform/internal/health"
	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/google/uuid"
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
	resolver, err := credentials.New(cfg, db)
	if err != nil {
		log.Fatal(err)
	}
	githubEnabled := enabled("AGENT_MERGE_GITHUB_ENABLED")
	gitlabEnabled := enabled("AGENT_MERGE_GITLAB_ENABLED")
	if !githubEnabled && !gitlabEnabled {
		log.Fatal("no merge provider enabled")
	}
	ids, err := managedMergeIDs(os.Getenv("OPEN_REVIEW_BOT_MERGE_IDENTITIES"))
	if err != nil {
		log.Fatal(err)
	}
	if githubEnabled && len(ids) == 0 && resolver.GitHubApp == nil {
		log.Fatal("GitHub App installation credential is required")
	}
	if gitlabEnabled && (len(ids) == 0 && resolver.OAuthCipher == nil || strings.TrimSpace(os.Getenv("GITLAB_API_URL")) == "") {
		log.Fatal("GitLab requires an explicit API origin and OAuth credential encryption key")
	}
	id := health.EnvironmentWorkerID("AGENT_MERGE_WORKER_ID", "agent-merge-worker")
	reporter := &health.Reporter{Store: db, WorkerID: id, Kind: "agent-merge-worker", Version: health.EnvironmentBuildVersion(), Capacity: 1}
	go reporter.Run(ctx)
	processor := agentmerge.Processor{ManagedConnections: ids, Store: db, Resolver: resolver, WorkerID: id, AllowPrivateNetworks: enabled("AGENT_MERGE_ALLOW_PRIVATE_NETWORKS")}
	if githubEnabled {
		processor.TrustedAPIBase = cfg.GitHub.APIURL
	}
	if gitlabEnabled {
		processor.TrustedGitLabAPIBase = cfg.GitLab.APIURL
		processor.TrustedGitLabVersion = strings.TrimSpace(os.Getenv("AGENT_MERGE_GITLAB_VERSION"))
		if processor.TrustedGitLabVersion == "" {
			log.Fatal("GitLab requires a pinned AGENT_MERGE_GITLAB_VERSION")
		}
		if err := json.Unmarshal([]byte(os.Getenv("AGENT_MERGE_GITLAB_PROJECT_IDS")), &processor.TrustedGitLabProjectIDs); err != nil || len(processor.TrustedGitLabProjectIDs) == 0 {
			log.Fatal("GitLab requires operator-pinned repository project IDs")
		}
		for path, id := range processor.TrustedGitLabProjectIDs {
			if strings.TrimSpace(path) != path || path == "" || id <= 0 {
				log.Fatal("invalid operator-pinned GitLab project ID")
			}
		}
	}
	writer := writerFor(processor)
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		release := reporter.BeginTask()
		var worked bool
		var err error
		if writer.TrustedAPIBase != "" || writer.TrustedGitLabAPIBase != "" {
			worked, err = writer.RunOnce(ctx)
		}
		if err == nil && !worked {
			worked, err = processor.PreviewOnce(ctx)
		}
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

func enabled(name string) bool {
	value, err := strconv.ParseBool(strings.TrimSpace(os.Getenv(name)))
	return err == nil && value
}

func writerFor(processor agentmerge.Processor) agentmerge.Processor {
	// Observing a provider must not turn on the writer for it or any other provider.
	writer := processor
	if !enabled("AGENT_MERGE_GITHUB_WRITE_ENABLED") {
		writer.TrustedAPIBase = ""
	}
	if !enabled("AGENT_MERGE_GITLAB_WRITE_ENABLED") {
		writer.TrustedGitLabAPIBase = ""
	}
	return writer
}

// Select managed connections at startup. Ordinary App and OAuth workers
// must not acquire a lease belonging to a managed deployment or vice versa.
func managedMergeIDs(path string) ([]uuid.UUID, error) {
	if path == "" {
		return nil, nil
	}
	var list []credentials.BotIdentity
	if botlink.Read(path, &list) != nil || len(list) == 0 {
		return nil, botlink.ErrProfile
	}
	var ids []uuid.UUID
	seen := map[uuid.UUID]bool{}
	for _, v := range list {
		if !v.Valid() || seen[v.ID] {
			return nil, botlink.ErrProfile
		}
		seen[v.ID] = true
		ids = append(ids, v.ID)
	}
	return ids, nil
}
