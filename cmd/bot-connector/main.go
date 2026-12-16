package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/RainLib/open-review-platform/internal/botconnector"
	"github.com/RainLib/open-review-platform/internal/botlink"
)

// Only an operator file controls the two outbound origins. Removed profiles
// disappear from the local listener before the next reconciliation starts.
type registry struct {
	mu     sync.RWMutex
	routes map[string]*botconnector.Connector
	queue  string
}

func (reg *registry) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	reg.mu.RLock()
	c := reg.routes[r.URL.Path]
	reg.mu.RUnlock()
	if c == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	c.ServeHTTP(w, r)
}
func (reg *registry) reload(path string) error {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	var list []botconnector.Config
	previous := reg.routes
	reg.routes = nil
	if botlink.Read(path, &list) != nil {
		return botlink.ErrProfile
	}
	routes := make(map[string]*botconnector.Connector, len(list))
	keys := map[string]bool{}
	for _, cfg := range list {
		c, e := botconnector.New(cfg, nil)
		if e != nil || routes[c.Path()] != nil || keys[cfg.Key] || strings.ContainsAny(cfg.Key, " \t\r\n") {
			return botlink.ErrProfile
		}
		keys[cfg.Key] = true
		if old := previous[c.Path()]; old != nil && old.Matches(cfg) {
			c = old
		} else if reg.queue != "" {
			if e = c.EnableQueue(reg.queue); e != nil {
				return e
			}
		}
		routes[c.Path()] = c
	}
	reg.routes = routes
	return nil
}
func (reg *registry) reconcile() {
	reg.mu.RLock()
	defer reg.mu.RUnlock()
	var tasks sync.WaitGroup
	for _, c := range reg.routes {
		tasks.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
			defer cancel()
			if err := c.Sync(ctx); err != nil {
				log.Printf("sync %s: %v", c.Path(), err)
			}
		})
	}
	tasks.Wait()
}
func main() {
	file := flag.String("config", "", "private connector JSON")
	addr := flag.String("listen", "127.0.0.1:8097", "webhook listener behind the provider-facing TLS ingress")
	queue := flag.String("queue", "/var/lib/openreview/bot-queue", "absolute private durable queue directory")
	flag.Parse()
	if *queue == "" {
		log.Fatal("queue directory required")
	}
	reg := registry{queue: *queue}
	if e := reg.reload(*file); e != nil {
		log.Fatal(e)
	}
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			reg.reconcile()
			<-ticker.C
			if e := reg.reload(*file); e != nil {
				log.Print(e)
			}
		}
	}()
	srv := &http.Server{Addr: *addr, Handler: &reg, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 20 * time.Second}
	log.Fatal(srv.ListenAndServe())
}
