package botconnector

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// The queue belongs to one connector process. Acknowledge only after the
// encrypted event and its directory entry have both reached stable storage.
type spool struct {
	dir    string
	box    cipher.AEAD
	mu     sync.Mutex
	busy   map[string]bool
	retry  map[string]retryWindow
	cursor string
}
type retryWindow struct {
	after time.Time
	delay time.Duration
}
type queued struct {
	Body            []byte
	Event, Delivery string
	Generation      int
}

func (c *Connector) EnableQueue(root string) error {
	if !filepath.IsAbs(root) {
		return errRequest
	}
	dir := filepath.Join(root, c.cfg.ID.String())
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	st, e := os.Lstat(dir)
	if e != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return errRequest
	}
	key := hmac.New(sha256.New, []byte(c.cfg.Key))
	fmt.Fprint(key, "openreview-spool-v1/", c.cfg.ID, "/", c.cfg.Tenant, "/", c.cfg.API, "/", c.cfg.Repository, "/", c.cfg.External)
	b, e := aes.NewCipher(key.Sum(nil))
	if e != nil {
		return e
	}
	box, e := cipher.NewGCMWithRandomNonce(b)
	if e != nil {
		return e
	}
	c.queue = &spool{dir: dir, box: box, busy: map[string]bool{}, retry: map[string]retryWindow{}}
	return nil
}
func (s *spool) put(q queued) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, e := json.Marshal(q)
	if e != nil {
		return "", false, e
	}
	name := fmt.Sprintf("%x.msg", sha256.Sum256(raw))
	path := filepath.Join(s.dir, name)
	if _, e = os.Stat(path); e == nil {
		return name, false, nil
	}
	entries, e := os.ReadDir(s.dir)
	if e != nil || len(entries) >= 512 {
		return "", false, errRequest
	}
	f, e := os.CreateTemp(s.dir, ".incoming-")
	if e != nil {
		return "", false, e
	}
	defer os.Remove(f.Name())
	_, e = f.Write(s.box.Seal(nil, nil, raw, []byte(name)))
	if e == nil {
		e = f.Sync()
	}
	if ce := f.Close(); e == nil {
		e = ce
	}
	if e == nil {
		e = os.Rename(f.Name(), path)
	}
	if e != nil {
		return "", false, e
	}
	dir, e := os.Open(s.dir)
	if e != nil {
		return "", false, e
	}
	defer dir.Close()
	if e = dir.Sync(); e != nil {
		return "", false, e
	}
	s.busy[name] = true
	return name, true, nil
}
func (s *spool) finish(name string, code int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.busy, name)
	if code < 500 && code != 408 && code != 429 && code != 409 {
		delete(s.retry, name)
	}
	path := filepath.Join(s.dir, name)
	switch {
	case code >= 200 && code < 300:
		_ = os.Remove(path)
	case code >= 500 || code == 408 || code == 429 || code == 409:
		return http.StatusAccepted
	default:
		_ = os.Rename(path, path+".failed")
	}
	return code
}
func (s *spool) counts() (int, int) {
	entries, e := os.ReadDir(s.dir)
	if e != nil {
		return 0, 1
	}
	n, f := 0, 0
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".msg") {
			n++
		} else if strings.HasSuffix(entry.Name(), ".failed") {
			f++
		}
	}
	return n, f
}
func (c *Connector) replay(ctx context.Context, generation int) {
	s := c.queue
	entries, _ := os.ReadDir(s.dir)
	// Start beyond the last attempted file even if a slow event used the entire budget.
	s.mu.Lock()
	start := 0
	for i, e := range entries {
		if e.Name() > s.cursor {
			start = i
			break
		}
	}
	s.mu.Unlock()
	for i := range entries {
		entry := entries[(i+start)%len(entries)]
		if ctx.Err() != nil {
			return
		}
		name := entry.Name()
		if !entry.Type().IsRegular() || !strings.HasSuffix(name, ".msg") {
			continue
		}
		s.mu.Lock()
		if s.busy[name] || generation > 0 && time.Now().Before(s.retry[name].after) {
			s.mu.Unlock()
			continue
		}
		s.busy[name] = true
		s.cursor = name
		s.mu.Unlock()
		raw, e := os.ReadFile(filepath.Join(s.dir, name))
		if e != nil {
			s.finish(name, 500)
			continue
		}
		data, e := s.box.Open(nil, nil, raw, []byte(name))
		var q queued
		if e != nil || json.Unmarshal(data, &q) != nil || q.Generation != generation || generation == 0 {
			s.finish(name, 403)
			continue
		}
		code := c.forward(ctx, q)
		s.finish(name, code)
		if code >= 500 || code == 408 || code == 429 || code == 409 {
			s.mu.Lock()
			delay := min(5*time.Minute, max(time.Second, s.retry[name].delay*2))
			s.retry[name] = retryWindow{time.Now().Add(delay), delay}
			s.mu.Unlock()
			if code == 429 || code == 502 {
				return
			}
		}
	}
}
func (c *Connector) flush(ctx context.Context, generation int) {
	if c.queue == nil {
		return
	}
	bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	c.replay(bounded, generation)
}
