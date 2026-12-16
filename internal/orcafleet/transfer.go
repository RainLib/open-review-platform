package orcafleet

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
)

// A receiver belongs to exactly one route and node. The collector never
// receives the ticket, model input, control credentials or exchange mount.
type sample struct {
	Pending []transfer
	Metrics *Metrics
}

func (v *Vault) Receiver(q *Queue, token string) (http.Handler, error) {
	if v == nil || q.fleet != nil || len(token) < 32 {
		return nil, errSnapshot
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			w.WriteHeader(401)
			return
		}
		if r.Method != http.MethodPost {
			w.WriteHeader(405)
			return
		}
		raw, e := io.ReadAll(http.MaxBytesReader(w, r.Body, maxResultBytes))
		if e != nil {
			w.WriteHeader(413)
			return
		}
		switch r.URL.Path {
		case "/poll":
			var s sample
			if json.Unmarshal(raw, &s) != nil || len(s.Pending) != 0 {
				w.WriteHeader(400)
				return
			}
			if s.Metrics != nil {
				if q.node == nil || !s.Metrics.valid() || replaceJSON(q.root, "metrics.json", s.Metrics) != nil {
					w.WriteHeader(400)
					return
				}
			}
			s.Metrics = nil
			dirs, e := os.ReadDir(q.root)
			if e != nil {
				w.WriteHeader(500)
				return
			}
			for _, d := range dirs {
				if !d.IsDir() {
					continue
				}
				dir, t, _, e := q.liveTransfer(d.Name())
				if e != nil {
					continue
				}
				h, e := head(dir)
				if e != nil || h.Final {
					continue
				}
				x := transfer{Attempt: t.AttemptID, Ticket: t.hash(), Generation: h.Generation + 1, Previous: h.SHA, Final: exists(dir, finalRequest)}
				if exists(dir, restoreFile) && !exists(dir, "restored.json") {
					data, e := v.restoreData(dir, t)
					if e == nil {
						e = x.unpack(data)
					}
					if e != nil {
						w.WriteHeader(409)
						return
					}
					s.Pending = append(s.Pending, x)
					break
				}
				s.Pending = append(s.Pending, x)
			}
			json.NewEncoder(w).Encode(s)
		case "/restored":
			var x transfer
			if json.Unmarshal(raw, &x) != nil {
				w.WriteHeader(400)
				return
			}
			dir, t, _, e := q.liveTransfer(x.Attempt)
			if e != nil || x.Ticket != t.hash() || !exists(dir, restoreFile) {
				w.WriteHeader(409)
				return
			}
			if e = publish(dir, "restored.json", x.Ticket); e != nil && !errors.Is(e, os.ErrExist) {
				w.WriteHeader(500)
				return
			}
			w.WriteHeader(204)
		case "/checkpoint":
			var x transfer
			if json.Unmarshal(raw, &x) != nil {
				w.WriteHeader(400)
				return
			}
			h, e := v.save(q, x)
			if e != nil {
				w.WriteHeader(409)
				return
			}
			json.NewEncoder(w).Encode(h)
		default:
			w.WriteHeader(404)
		}
	}), nil
}

type Collector struct {
	Endpoint, Root, Token, MetricsFile string
	Client                             *http.Client
}

func (c Collector) post(ctx context.Context, path string, in, out any) error {
	body, e := json.Marshal(in)
	if e != nil {
		return e
	}
	req, e := http.NewRequestWithContext(ctx, "POST", c.Endpoint+path, bytes.NewReader(body))
	if e != nil {
		return e
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Timeout: 15 * time.Second}
	if c.Client != nil {
		client.Transport = c.Client.Transport
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, e := client.Do(req)
	if e != nil {
		return e
	}
	defer res.Body.Close()
	if res.StatusCode == 204 && out == nil {
		return nil
	}
	if res.StatusCode != 200 || out == nil {
		return fmt.Errorf("collector response %d", res.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(out)
}
func (c Collector) Collect(ctx context.Context) error {
	u, e := url.Parse(c.Endpoint)
	if e != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || len(c.Token) < 32 {
		return errSnapshot
	}
	root, e := filepath.EvalSymlinks(c.Root)
	if e != nil || !filepath.IsAbs(root) || root != c.Root || root == "/" {
		return errSnapshot
	}
	var s sample
	if c.MetricsFile != "" {
		s.Metrics = readMetrics(c.MetricsFile)
	}
	if e = c.post(ctx, "/poll", s, &s); e != nil {
		return e
	}
	var failures []error
	for _, x := range s.Pending {
		id, e := uuid.Parse(x.Attempt)
		if e != nil || id.String() != x.Attempt || !profileHash.MatchString(x.Ticket) {
			return errSnapshot
		}
		name := worktreeName(Ticket{AttemptID: x.Attempt})
		if len(x.Patch) > 0 {
			if len(x.Patch) > MaxPatchBytes || !strings.HasPrefix(string(x.Patch), "diff --git ") {
				return errSnapshot
			}
			if x.Progress != nil {
				raw, _ := json.Marshal(x.Progress)
				if !x.Progress.valid() {
					return errSnapshot
				}
				if e = writeRecoveryFile(root, name, ".openreview-recovery.json", raw); e != nil {
					failures = append(failures, e)
					continue
				}
			}
			if e = writeRecoveryFile(root, name, ".openreview-recovery.patch", x.Patch); e != nil {
				failures = append(failures, e)
				continue
			}
			x.Patch = nil
			x.Progress = nil
			if e = c.post(ctx, "/restored", x, nil); e != nil {
				failures = append(failures, e)
			}
			continue
		}
		x.Patch, e = readCandidate(root, name)
		if errors.Is(e, os.ErrNotExist) && !x.Final {
			continue
		}
		if e != nil {
			failures = append(failures, e)
			continue
		}
		if raw, e := readArtifact(root, name, ".openreview-progress.json"); e == nil && len(raw) <= 16384 {
			var p progress
			if json.Unmarshal(raw, &p) == nil && p.valid() {
				x.Progress = &p
			}
		}
		var h checkpoint
		if !x.Final && digest(x.payload()) == x.Previous {
			continue
		}
		if e = c.post(ctx, "/checkpoint", x, &h); e != nil || h.Attempt != x.Attempt || h.Ticket != x.Ticket || h.SHA != digest(x.payload()) || h.Final != x.Final {
			failures = append(failures, errSnapshot)
		}
	}
	return errors.Join(failures...)
}
