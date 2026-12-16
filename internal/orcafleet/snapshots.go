package orcafleet

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
)

// A checkpoint is untrusted work in progress, never a publication receipt.
// Objects are immutable. Only an acknowledged manifest advances the head.
type Vault struct{ aead cipher.AEAD }

func NewVault(key string) (*Vault, error) {
	raw, e := hex.DecodeString(key)
	if e != nil || len(raw) != 32 {
		return nil, errors.New("32-byte hex snapshot key required")
	}
	c, e := aes.NewCipher(raw)
	if e != nil {
		return nil, e
	}
	a, e := cipher.NewGCMWithRandomNonce(c)
	if e != nil {
		return nil, e
	}
	return &Vault{a}, nil
}

type checkpoint struct {
	Attempt, Ticket, Dispatch, SHA string
	Generation                     int
	Final                          bool
	At                             time.Time
}
type progress struct {
	Decisions []string `json:"decisions"`
	Checks    []string `json:"checks"`
	Next      string   `json:"next"`
}

func (p *progress) valid() bool {
	if p == nil {
		return true
	}
	raw, e := json.Marshal(p)
	return e == nil && len(raw) <= 16384 && len(p.Decisions) <= 32 && len(p.Checks) <= 32
}

type transfer struct {
	Progress        *progress `json:",omitempty"`
	Attempt, Ticket string
	Previous        string
	Generation      int
	Final           bool
	Patch           []byte `json:",omitempty"`
}

// Keep notes and patch in a single authenticated object. Only the patch may
// enter verification. Notes are unauthoritative input for the next worker.
func (x transfer) payload() []byte {
	if x.Progress == nil {
		return x.Patch
	}
	raw, _ := json.Marshal(x.Progress)
	return append(append(binary.BigEndian.AppendUint32(nil, uint32(len(raw))), raw...), x.Patch...)
}
func (x *transfer) unpack(data []byte) error {
	if bytes.HasPrefix(data, []byte("diff --git ")) {
		x.Patch = data
		return nil
	}
	if len(data) < 4 {
		return errSnapshot
	}
	n := int(binary.BigEndian.Uint32(data[:4]))
	if n < 1 || n > 16384 || n > len(data)-4 || json.Unmarshal(data[4:4+n], &x.Progress) != nil || x.Progress == nil || !x.Progress.valid() {
		return errSnapshot
	}
	x.Patch = data[4+n:]
	if !bytes.HasPrefix(x.Patch, []byte("diff --git ")) {
		return errSnapshot
	}
	return nil
}

var errSnapshot = errors.New("invalid or stale Orca checkpoint")

const headFile = "checkpoint-head.json"
const finalRequest = "collect-final.json"
const restoreFile = "restore.json"

func (q *Queue) transferTicket(id string) (string, Ticket, Receipt, error) {
	u, e := uuid.Parse(id)
	if e != nil || u.String() != id || u == uuid.Nil {
		return "", Ticket{}, Receipt{}, errSnapshot
	}
	dir := q.AttemptDir(id)
	t, e := loadTicket(dir)
	if e != nil || t.RouteSHA != q.route.hash() || !q.assigned(t) {
		return "", Ticket{}, Receipt{}, errSnapshot
	}
	r, e := loadReceipt(dir, t)
	return dir, t, r, e
}
func (q *Queue) liveTransfer(id string) (string, Ticket, Receipt, error) {
	dir, t, r, e := q.transferTicket(id)
	if e != nil || !q.enabled() || exists(dir, resultFile) || exists(dir, "settled.json") || requireActiveTicket(dir, t, time.Now()) != nil {
		return "", Ticket{}, Receipt{}, errSnapshot
	}
	return dir, t, r, nil
}

func (h checkpoint) aad() []byte {
	return []byte(fmt.Sprintf("%s/%s/%s/%s/%d/%t", h.Attempt, h.Ticket, h.Dispatch, h.SHA, h.Generation, h.Final))
}
func (h checkpoint) name() string { return fmt.Sprintf("snapshot-%06d-%s.json", h.Generation, h.SHA) }
func (v *Vault) read(dir string, h checkpoint) ([]byte, error) {
	var encrypted []byte
	if v == nil || !profileHash.MatchString(h.SHA) || h.Generation < 1 || readJSON(filepath.Join(dir, h.name()), maxResultBytes, &encrypted) != nil {
		return nil, errSnapshot
	}
	raw, e := v.aead.Open(nil, nil, encrypted, h.aad())
	if e != nil || digest(raw) != h.SHA {
		return nil, errSnapshot
	}
	return raw, nil
}
func head(dir string) (checkpoint, error) {
	var h checkpoint
	if !exists(dir, headFile) {
		return h, nil
	}
	e := readJSON(filepath.Join(dir, headFile), 4096, &h)
	return h, e
}
func (v *Vault) save(q *Queue, x transfer) (checkpoint, error) {
	dir, t, r, e := q.liveTransfer(x.Attempt)
	if e != nil || x.Ticket != t.hash() || !x.Progress.valid() || len(x.Patch) > MaxPatchBytes || !bytes.HasPrefix(x.Patch, []byte("diff --git ")) {
		return checkpoint{}, errSnapshot
	}
	lock, e := os.Open(dir)
	if e != nil {
		return checkpoint{}, e
	}
	defer lock.Close()
	if e = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); e != nil {
		return checkpoint{}, e
	}
	old, e := head(dir)
	if e != nil || x.Final != exists(dir, finalRequest) {
		return checkpoint{}, errSnapshot
	}
	payload := x.payload()
	sha := digest(payload)
	if old.Generation > 0 {
		if old.Ticket != x.Ticket || old.Dispatch != r.Dispatch || old.Attempt != x.Attempt {
			return checkpoint{}, errSnapshot
		}
		if old.SHA == sha && old.Final == x.Final {
			_, e = v.read(dir, old)
			return old, e
		}
	}
	if old.SHA != x.Previous || old.Final || x.Generation != old.Generation+1 || x.Generation > 2048 {
		return checkpoint{}, errSnapshot
	}
	h := checkpoint{x.Attempt, x.Ticket, r.Dispatch, sha, x.Generation, x.Final, time.Now().UTC()}
	if e = publish(dir, h.name(), v.aead.Seal(nil, nil, payload, h.aad())); e != nil && !errors.Is(e, os.ErrExist) {
		return checkpoint{}, e
	}
	if _, e = v.read(dir, h); e != nil {
		return checkpoint{}, e
	}
	if _, _, _, e = q.liveTransfer(x.Attempt); e != nil {
		return checkpoint{}, e
	}
	if e = replaceJSON(dir, headFile, h); e != nil {
		return checkpoint{}, e
	}
	return h, lock.Sync()
}
func (v *Vault) final(dir string, t Ticket, dispatch string) ([]byte, error) {
	h, e := head(dir)
	if e != nil {
		return nil, e
	}
	if !h.Final {
		if e = publish(dir, finalRequest, t.hash()); e != nil && !errors.Is(e, os.ErrExist) {
			return nil, e
		}
		return nil, nil
	}
	if h.Attempt != t.AttemptID || h.Ticket != t.hash() || h.Dispatch != dispatch {
		return nil, errSnapshot
	}
	data, e := v.read(dir, h)
	if e != nil {
		return nil, e
	}
	var x transfer
	if e = x.unpack(data); e != nil {
		return nil, e
	}
	return x.Patch, nil
}

// Restore requires an explicit operator decision, a withdrawn previous lease
// and a distinct live approval. Never apply a patch in the trusted bridge.
func (v *Vault) Restore(from, to *Queue, oldID, newID, sha string) error {
	src, a, r, e := from.transferTicket(oldID)
	var settled string
	if e != nil || oldID == newID || exists(src, resultFile) || exists(src, liveFile) || readJSON(filepath.Join(src, "settled.json"), 1024, &settled) != nil || settled != "revoked" {
		return errSnapshot
	}
	h, e := head(src)
	if e != nil || h.SHA != sha || h.Ticket != a.hash() || h.Dispatch != r.Dispatch || h.Attempt != oldID {
		return errSnapshot
	}
	dst, b, _, e := to.liveTransfer(newID)
	if e != nil || from.route.Installation != to.route.Installation || from.route.Verifier != to.route.Verifier || from.route.Model != to.route.Model || exists(dst, finalRequest) {
		return errSnapshot
	}
	a.AttemptID, a.RouteSHA, a.Deadline = b.AttemptID, b.RouteSHA, b.Deadline
	if !reflect.DeepEqual(a, b) {
		return errSnapshot
	}
	data, e := v.read(src, h)
	if e != nil {
		return e
	}
	// Bind the recovery material to the new lease, including its exact predecessor.
	return publish(dst, restoreFile, recovery{h, b.hash(), v.aead.Seal(nil, nil, data, append(h.aad(), b.hash()...))})
}

type recovery struct {
	Source checkpoint
	Target string
	Object []byte
}

func (v *Vault) restoreData(dir string, t Ticket) ([]byte, error) {
	var d recovery
	if readJSON(filepath.Join(dir, restoreFile), maxResultBytes, &d) != nil || d.Target != t.hash() || strings.TrimSpace(d.Source.SHA) == "" {
		return nil, errSnapshot
	}
	raw, e := v.aead.Open(nil, nil, d.Object, append(d.Source.aad(), d.Target...))
	if e != nil || digest(raw) != d.Source.SHA {
		return nil, errSnapshot
	}
	return raw, nil
}
