package agentnode

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/google/uuid"
)

type Config struct {
	Scope                 domain.AnalysisNode
	Binary, Root, Account string
	Model                 Model
}

// One node registration owns one app-server. Never re-use personal CODEX_HOME.
func Serve(ctx context.Context, s *store.PostgresStore, c Config) error {
	n := c.Scope
	if c.Account == "" || !filepath.IsAbs(c.Root) || !filepath.IsAbs(c.Binary) || n.Capacity < 1 || n.Capacity > 32 {
		return errors.New("invalid analysis node configuration")
	}
	binary, err := os.Open(c.Binary)
	if err != nil {
		return err
	}
	digest := sha256.New()
	poolDigest := sha256.New()
	_, err = io.Copy(io.MultiWriter(digest, poolDigest), binary)
	binary.Close()
	if err != nil {
		return err
	}
	fmt.Fprintf(poolDigest, "%q", []string{n.TenantID.String(), n.InstallationID.String(), n.Repository, c.Model.BaseURL, c.Model.Name, c.Account, "readonly-v2"})
	n.PoolKey = fmt.Sprintf("%x", poolDigest.Sum(nil))
	fmt.Fprintf(digest, "%q", []string{n.Name, n.TenantID.String(), n.InstallationID.String(), n.Repository, c.Binary, c.Root, c.Model.BaseURL, c.Model.Name, c.Account, "readonly-v1"})
	n.Profile = fmt.Sprintf("%x", digest.Sum(nil))
	n.InstanceID = uuid.New()
	if err := s.RegisterAnalysisNode(ctx, n); err != nil {
		return err
	}
	defer func() {
		end, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		if err := s.HeartbeatAnalysis(end, n, true); err != nil {
			log.Print("node lease expired during shutdown")
		}
	}()
	pool, err := Start(c.Binary, filepath.Join(c.Root, n.Profile), c.Model)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err = s.HeartbeatAnalysis(ctx, n, false); err != nil {
		return err
	}
	log.Printf("analysis node %s ready capacity=%d", n.Name, n.Capacity)
	work, cancel := context.WithCancel(ctx)
	var group sync.WaitGroup
	defer func() { cancel(); group.Wait() }()
	slots := make(chan struct{}, n.Capacity)
	beat := time.NewTicker(4 * time.Second)
	defer beat.Stop()
	poll := time.NewTicker(500 * time.Millisecond)
	defer poll.Stop()
	failures := make(chan error, n.Capacity)
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-pool.done:
			return errOffline
		case err := <-failures:
			return err
		case <-beat.C:
			timed, stop := context.WithTimeout(ctx, 4*time.Second)
			err = s.HeartbeatAnalysis(timed, n, false)
			stop()
			if err != nil {
				return err
			}
		case <-poll.C:
			for len(slots) < cap(slots) {
				timed, stop := context.WithTimeout(ctx, 3*time.Second)
				j, err := s.ClaimAnalysis(timed, n)
				stop()
				if errors.Is(err, store.ErrNoQueuedAgentTask) {
					break
				}
				if err != nil {
					return err
				}
				slots <- struct{}{}
				group.Add(1)
				go func() {
					defer group.Done()
					defer func() { <-slots }()
					if err := pool.execute(work, s, n, j); err != nil && !errors.Is(err, store.ErrAgentTaskClaimLost) {
						select {
						case failures <- err:
						case <-work.Done():
						}
					}
				}()
			}
		}
	}
}

func (p *Pool) execute(parent context.Context, s *store.PostgresStore, n domain.AnalysisNode, j domain.AnalysisJob) error {
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		poll := time.NewTicker(500 * time.Millisecond)
		defer poll.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-poll.C:
				timed, stop := context.WithTimeout(ctx, 3*time.Second)
				active, err := s.AnalysisActive(timed, n, j)
				stop()
				if err != nil || !active {
					cancel()
					return
				}
			}
		}
	}()
	state, text := p.Run(ctx, j, func(thread, turn string) error {
		timed, stop := context.WithTimeout(ctx, 4*time.Second)
		defer stop()
		return s.BindAnalysis(timed, n, j, thread, turn)
	})
	cancel()
	<-done
	end, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	return s.FinishAnalysis(end, n, j, state, text)
}
