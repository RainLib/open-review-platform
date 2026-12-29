package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
)

type desktopConfig struct {
	Active   string                     `json:"active"`
	Profiles map[string]personalProfile `json:"profiles"`
}

var errDevice = errors.New("check device pairing, identity and workspace")

func desktopFile() (string, error) {
	home, e := os.UserHomeDir()
	return filepath.Join(home, ".config", "openreview", "desktop.json"), e
}
func readDesktop() (desktopConfig, error) {
	d := desktopConfig{Profiles: map[string]personalProfile{}}
	path, e := desktopFile()
	if e != nil {
		return d, e
	}
	st, e := os.Lstat(path)
	if os.IsNotExist(e) {
		return d, nil
	}
	if e != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Size() > 1<<20 {
		return d, errDevice
	}
	b, e := os.ReadFile(path)
	if e != nil || json.Unmarshal(b, &d) != nil || d.Profiles == nil {
		return d, errDevice
	}
	for id, p := range d.Profiles {
		if id == "" || p.Device != id || p.Tenant == uuid.Nil || p.Subject == "" || !regexp.MustCompile("^ord1_[a-f0-9]{64}$").MatchString(p.Token) {
			return d, errDevice
		}
	}
	if d.Active != "" && (d.Profiles[d.Active].Device == "" || d.Profiles[d.Active].Pending) {
		return d, errDevice
	}
	return d, nil
}

func redeemDevice(ctx context.Context, input io.Reader) (personalProfile, error) {
	var in struct{ API, Workspace, Code string }
	var p personalProfile
	raw, e := io.ReadAll(io.LimitReader(input, 4097))
	if e != nil || len(raw) > 4096 || json.Unmarshal(raw, &in) != nil || !regexp.MustCompile("^[a-f0-9]{32}$").MatchString(in.Code) {
		return p, errDevice
	}
	p.API, p.Workspace = in.API, in.Workspace
	base, e := url.Parse(p.API)
	if e != nil || !validPersonalEndpoint(base, p.Workspace) {
		return p, errDevice
	}
	b, _ := json.Marshal(map[string]string{"action": "redeem", "code": in.Code})
	req, e := http.NewRequestWithContext(ctx, "POST", base.JoinPath("v1", "tenants", p.Workspace, "orca-devices").String(), bytes.NewReader(b))
	if e != nil {
		return p, errDevice
	}
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	r, e := client.Do(req)
	if e != nil {
		return p, errDevice
	}
	defer r.Body.Close()
	var out struct {
		ID, Tenant            uuid.UUID
		Subject, Label, Token string
	}
	if r.StatusCode != 200 || json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&out) != nil || out.ID == uuid.Nil || out.Tenant == uuid.Nil || out.Subject == "" || !regexp.MustCompile("^ord1_[a-f0-9]{64}$").MatchString(out.Token) {
		return p, errDevice
	}
	p.Device, p.Tenant, p.Subject, p.Label, p.Token = out.ID.String(), out.Tenant, out.Subject, out.Label, out.Token
	return p, nil
}

func desktop(ctx context.Context, args []string, input io.Reader) (any, error) {
	if len(args) == 1 && args[0] == "context" {
		root, e := gitValue(ctx, "rev-parse", "--show-toplevel")
		if e != nil {
			return nil, e
		}
		branch, e := gitValue(ctx, "symbolic-ref", "--short", "HEAD")
		if e != nil {
			return nil, e
		}
		remote, e := gitValue(ctx, "remote", "get-url", "origin")
		if e != nil {
			return nil, e
		}
		if strings.HasPrefix(remote, "git@") {
			h, r, ok := strings.Cut(remote[4:], ":")
			if !ok {
				return nil, errDevice
			}
			remote = "ssh://git@" + h + "/" + r
		}
		u, e := url.Parse(remote)
		if e != nil || u.Host == "" || (u.Scheme != "ssh" && u.Scheme != "https") || u.RawQuery != "" || u.Fragment != "" {
			return nil, errDevice
		}
		head, e := gitValue(ctx, "rev-parse", "--verify", "HEAD^{commit}")
		if e != nil {
			return nil, e
		}
		return map[string]string{"head": head, "branch": branch, "root": root, "repository": strings.ToLower(u.Host) + strings.TrimSuffix(u.Path, ".git")}, nil
	}
	if len(args) == 0 {
		return nil, errDevice
	}
	path, e := desktopFile()
	if e != nil {
		return nil, e
	}
	dir := filepath.Dir(path)
	mut := args[0] != "profiles" && args[0] != "pulse"
	if mut {
		if e = os.MkdirAll(dir, 0700); e != nil {
			return nil, e
		}
		st, e := os.Lstat(dir)
		if e != nil || !st.IsDir() || st.Mode().Perm()&0022 != 0 {
			return nil, errDevice
		}
		lock, e := os.Open(dir)
		if e != nil {
			return nil, e
		}
		defer lock.Close()
		if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
			return nil, errDevice
		}
	}
	d, e := readDesktop()
	if e != nil {
		return nil, e
	}
	switch {
	case len(args) == 1 && args[0] == "profiles":
	case len(args) == 1 && args[0] == "pair":
		if len(d.Profiles) >= 64 {
			return nil, errDevice
		}
		p, e := redeemDevice(ctx, input)
		if e != nil {
			return nil, e
		}
		p.Pending = true
		d.Profiles[p.Device] = p
		if e = saveDesktop(path, d); e != nil {
			return nil, e
		}
		d.Active = p.Device
	case len(args) == 2 && args[0] == "switch" && args[1] != "" && d.Profiles[args[1]].Device != "":
		d.Active = args[1]
	case len(args) == 2 && args[0] == "forget" && d.Profiles[args[1]].Device != "":
		delete(d.Profiles, args[1])
		if d.Active == args[1] {
			d.Active = ""
		}
	case len(args) == 1 && args[0] == "pulse":
	default:
		return nil, errDevice
	}
	if args[0] == "switch" || args[0] == "pulse" || args[0] == "pair" {
		p := d.Profiles[d.Active]
		if p.Device == "" {
			return nil, errDevice
		}
		var page personalPage
		raw, e := p.call(ctx, map[string]any{"action": "pulse"})
		if e != nil || json.Unmarshal(raw, &page) != nil || page.Tenant != p.Tenant || page.Subject != p.Subject {
			if p.Pending {
				return nil, errors.New("device awaiting confirmation: retry desktop switch before pairing expires")
			}
			return nil, errDevice
		}
		p.Pending = false
		d.Profiles[p.Device] = p
	}
	if mut {
		if e = saveDesktop(path, d); e != nil {
			return nil, e
		}
	}
	profiles := []map[string]any{}
	for id, p := range d.Profiles {
		profiles = append(profiles, map[string]any{"pending": p.Pending, "id": id, "workspace": p.Workspace, "subject": p.Subject, "label": p.Label, "api": p.API})
	}
	return map[string]any{"active": d.Active, "profiles": profiles}, nil
}

func saveDesktop(path string, d desktopConfig) error {
	dir := filepath.Dir(path)
	f, e := os.CreateTemp(dir, ".desktop-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	e = json.NewEncoder(f).Encode(d)
	if e == nil {
		e = f.Sync()
	}
	if ce := f.Close(); e != nil || ce != nil {
		return errDevice
	}
	if e = os.Rename(f.Name(), path); e != nil {
		return e
	}
	return nil
}
