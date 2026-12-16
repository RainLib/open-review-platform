package agentnode

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

type packet struct {
	ID     json.RawMessage
	Method string
	Error  json.RawMessage
	Result struct {
		Thread struct{ ID string }
		Turn   struct{ ID string }
	}
	Params struct {
		ThreadID, TurnID string
		Turn             struct{ ID, Status string }
		Item             struct{ Type, Text string }
	}
}

// A stalled consumer must not close the shared transport or lose the
// completion event of another thread. Overflow invalidates this turn only.
type threadStream struct {
	events   chan packet
	overflow chan struct{}
}

type Pool struct {
	broker  *broker
	cmd     *exec.Cmd
	input   io.WriteCloser
	home    string
	writes  sync.Mutex
	mu      sync.Mutex
	replies map[string]chan packet
	threads map[string]*threadStream
	done    chan struct{}
}

var errOffline = errors.New("analysis runtime unavailable")

func Start(binary, home string, model Model) (*Pool, error) {
	if !filepath.IsAbs(binary) || !filepath.IsAbs(home) {
		return nil, errors.New("dedicated absolute codex binary and state paths required")
	}
	if err := os.MkdirAll(home, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(home)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("analysis home must be a private directory")
	}
	b, err := newBroker(model)
	if err != nil {
		return nil, err
	}
	return startWithBroker(b, home, binary, nil)
}

// StartPatch runs a separate text-only pool. The launcher receives only a
// broker capability and fixed Codex flags, never upstream credentials.
func StartPatch(m Model, host string, launch func(string, []string) *exec.Cmd) (*Pool, error) {
	if launch == nil {
		return nil, errors.New("missing patch launcher")
	}
	b, err := listenBroker(m, host)
	if err != nil {
		return nil, err
	}
	b.patch = true
	args := []string{"app-server", "--listen", "stdio://"}
	for _, setting := range []string{`model_provider="openreview"`, fmt.Sprintf("model=%q", m.Name), `web_search="disabled"`, `features.multi_agent=false`, `model_providers.openreview.name="Patch"`, fmt.Sprintf("model_providers.openreview.base_url=%q", b.url), `model_providers.openreview.env_key="OPENREVIEW_MODEL_CAPABILITY"`, `model_providers.openreview.wire_api="responses"`, `model_providers.openreview.request_max_retries=0`, `model_providers.openreview.stream_max_retries=0`} {
		args = append(args, "-c", setting)
	}
	return startWithBroker(b, "/tmp", "", launch(b.token, args))
}

func startWithBroker(b *broker, home, binary string, cmd *exec.Cmd) (*Pool, error) {
	var err error
	p := &Pool{broker: b, home: home, done: make(chan struct{}), threads: map[string]*threadStream{}, replies: map[string]chan packet{}}
	if cmd != nil {
		err = p.connect(cmd)
	} else if b.patch {
		err = errors.New("invalid launcher")
	} else {
		err = p.launch(binary)
	}
	if err != nil {
		b.server.Close()
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_, err = p.call(ctx, "initialize", map[string]any{"clientInfo": map[string]string{"name": "openreview", "version": "1.0.0"}})
	if err == nil {
		err = p.write(map[string]string{"method": "initialized"})
	}
	if err != nil {
		p.Close()
		return nil, err
	}
	return p, nil
}

func (p *Pool) launch(binary string) error {
	config := fmt.Sprintf(`model_provider = "openreview"
model = %q
approval_policy = "never"
sandbox_mode = "read-only"
web_search = "disabled"
[features]
multi_agent = false
[model_providers.openreview]
name = "Analysis"
base_url = %q
env_key = "OPENREVIEW_MODEL_CAPABILITY"
wire_api = "responses"
request_max_retries = 0
stream_max_retries = 0
`, p.broker.model.Name, p.broker.url)
	if err := os.WriteFile(filepath.Join(p.home, "config.toml"), []byte(config), 0600); err != nil {
		return err
	}
	cmd := exec.Command(binary, "app-server", "--listen", "stdio://")
	cmd.Env = []string{"HOME=" + p.home, "CODEX_HOME=" + p.home, "PATH=/usr/bin:/bin", "OPENREVIEW_MODEL_CAPABILITY=" + p.broker.token}
	cmd.Dir = p.home
	return p.connect(cmd)
}
func (p *Pool) connect(cmd *exec.Cmd) error {
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		in.Close()
		return err
	}
	if err = cmd.Start(); err != nil {
		in.Close()
		out.Close()
		return err
	}
	p.cmd = cmd
	p.input = in
	go func() {
		p.read(out)
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		close(p.done)
	}()
	return nil
}

// Done closes after the runtime process has exited.
func (p *Pool) Done() <-chan struct{} { return p.done }
func (p *Pool) Close() {
	_ = p.broker.server.Close()
	_ = p.input.Close()
	select {
	case <-p.done:
	case <-time.After(3 * time.Second):
		_ = p.cmd.Process.Kill()
		<-p.done
	}
}

func (p *Pool) read(out io.Reader) {
	scan := bufio.NewScanner(out)
	scan.Buffer(make([]byte, 65536), 4<<20)
	for scan.Scan() {
		var msg packet
		if json.Unmarshal(scan.Bytes(), &msg) != nil {
			return
		}
		if len(msg.ID) > 0 && msg.Method != "" {
			// No server-initiated tool calls or approval requests in analysis.
			if p.write(map[string]any{"id": msg.ID, "error": map[string]any{"code": -32601, "message": "unsupported"}}) != nil {
				return
			}
			continue
		}
		p.mu.Lock()
		var ch chan packet
		var stream *threadStream
		if len(msg.ID) > 0 {
			ch = p.replies[string(msg.ID)]
		} else if msg.Method == "turn/completed" || msg.Method == "item/completed" && msg.Params.Item.Type == "agentMessage" {
			stream = p.threads[msg.Params.ThreadID]
			if stream != nil {
				ch = stream.events
			}
		}
		p.mu.Unlock()
		if ch != nil {
			select {
			case ch <- msg:
			default:
				// Duplicate replies are ignored. Only this reader signals overflow.
				if stream != nil {
					select {
					case <-stream.overflow:
					default:
						close(stream.overflow)
					}
				}
			}
		}
	}
}
func (p *Pool) write(v any) error {
	p.writes.Lock()
	defer p.writes.Unlock()
	return json.NewEncoder(p.input).Encode(v)
}
func (p *Pool) call(ctx context.Context, method string, params any) (packet, error) {
	id := uuid.NewString()
	key := `"` + id + `"`
	ch := make(chan packet, 1)
	p.mu.Lock()
	p.replies[key] = ch
	p.mu.Unlock()
	defer func() { p.mu.Lock(); delete(p.replies, key); p.mu.Unlock() }()
	if err := ctx.Err(); err != nil {
		return packet{}, err
	}
	timer := time.AfterFunc(15*time.Second, func() { _ = p.cmd.Process.Kill() })
	writeErr := p.write(map[string]any{"id": id, "method": method, "params": params})
	timer.Stop()
	if writeErr != nil {
		return packet{}, errOffline
	}
	select {
	case <-p.done:
		return packet{}, errOffline
	case <-time.After(15 * time.Second):
		// A missing RPC reply is local to its request. A blocked write, above,
		// still requires replacing the shared transport.
		return packet{}, fmt.Errorf("%s: %w", method, context.DeadlineExceeded)
	case msg := <-ch:
		if len(msg.Error) != 0 {
			return packet{}, fmt.Errorf("%s refused", method)
		}
		return msg, nil
	}
}

// Bind persists native identities before dispatch and before accepting output.
type Bind func(thread, turn string) error

func (p *Pool) Run(ctx context.Context, j domain.AnalysisJob, bind Bind) (string, string) {
	if len(j.Plan) > 128<<10 || !json.Valid([]byte(j.Plan)) {
		return "failed", ""
	}
	input, _ := json.Marshal(map[string]any{"purpose": j.Purpose, "source_sha": j.BaseSHA, "plan": json.RawMessage(j.Plan), "previous_analysis": j.Previous, "clarification": j.Instruction})
	cwd := filepath.Join(p.home, "work", j.SessionID.String())
	if !p.broker.patch && os.MkdirAll(cwd, 0700) != nil {
		return "failed", ""
	}
	method := "thread/start"
	params := map[string]any{"cwd": cwd, "approvalPolicy": "never", "sandbox": "read-only"}
	if p.broker.patch {
		if j.Purpose != "patch" || j.ThreadID != "" {
			return "failed", ""
		}
		params["ephemeral"] = true
		params["cwd"] = "/tmp"
	}
	if j.ThreadID != "" {
		method = "thread/resume"
		params["threadId"] = j.ThreadID
	}
	resp, err := p.call(ctx, method, params)
	thread := resp.Result.Thread.ID
	if err != nil || thread == "" || j.ThreadID != "" && thread != j.ThreadID {
		return "failed", ""
	}
	events := make(chan packet, 16)
	p.mu.Lock()
	if p.threads[thread] != nil {
		p.mu.Unlock()
		return "failed", ""
	}
	stream := &threadStream{events: events, overflow: make(chan struct{})}
	p.threads[thread] = stream
	p.mu.Unlock()
	defer func() {
		_, _ = p.call(context.Background(), "thread/unsubscribe", map[string]string{"threadId": thread})
		p.mu.Lock()
		delete(p.threads, thread)
		p.mu.Unlock()
	}()
	if bind(thread, "") != nil || ctx.Err() != nil {
		return "interrupted", ""
	}
	marker, revoke := p.broker.allow(ctx, string(input))
	defer revoke()
	resp, err = p.call(ctx, "turn/start", map[string]any{"threadId": thread, "input": []any{map[string]any{"type": "text", "text": marker}}})
	turn := resp.Result.Turn.ID
	if err != nil || turn == "" {
		return "lost", ""
	}
	stop := ctx.Done()
	if bind(thread, turn) != nil {
		closed := make(chan struct{})
		close(closed)
		stop = closed
	}
	var text string
	var deadline <-chan time.Time
	for {
		select {
		case <-stream.overflow:
			revoke()
			if stop != nil {
				_, _ = p.call(context.Background(), "turn/interrupt", map[string]string{"threadId": thread, "turnId": turn})
			}
			return "lost", ""
		case <-stop:
			revoke()
			stop = nil
			_, _ = p.call(context.Background(), "turn/interrupt", map[string]string{"threadId": thread, "turnId": turn})
			deadline = time.After(5 * time.Second)
		case <-deadline:
			return "lost", ""
		case <-p.done:
			return "lost", ""
		case e := <-events:
			if e.Method == "item/completed" && e.Params.TurnID == turn {
				text = e.Params.Item.Text
			}
			if e.Method == "turn/completed" && e.Params.Turn.ID == turn {
				select {
				case <-stream.overflow:
					return "lost", ""
				default:
				}
				switch e.Params.Turn.Status {
				case "interrupted":
					return "interrupted", ""
				case "completed":
					if ctx.Err() != nil || stop == nil {
						return "interrupted", ""
					}
					if text != "" && len(text) <= 16384 {
						return "completed", text
					}
				}
				return "failed", ""
			}
		}
	}
}
