package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// The identity provider remains the issuer. Do not put credentials in argv,
// panel messages or logs. Verify a replacement login before committing it.
func personalLogin(ctx context.Context, args []string, input io.Reader) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	dir := filepath.Join(home, ".config", "openreview")
	path := filepath.Join(dir, "personal.json")
	if len(args) == 1 && args[0] == "logout" {
		return os.Remove(path)
	}
	var p personalProfile
	switch {
	case len(args) == 3 && args[0] == "login":
		p.API = args[1]
		p.Workspace = args[2]
	case len(args) == 1 && args[0] == "refresh":
		p, err = loadPersonalProfile()
		if err != nil {
			return err
		}
		if p.Subject == "" || p.Tenant == uuid.Nil {
			return errors.New("login required to bind workspace identity")
		}
	default:
		return errors.New("personal login API WORKSPACE | refresh (read a new user token from stdin) | logout")
	}
	b, e := io.ReadAll(io.LimitReader(input, 16385))
	if e != nil || len(b) > 16384 {
		return errors.New("invalid input")
	}
	p.Token = strings.TrimSpace(string(b))
	out, e := p.call(ctx, map[string]any{"action": "list"})
	if e != nil {
		return e
	}
	var page personalPage
	if json.Unmarshal(out, &page) != nil || page.Subject == "" || page.Tenant == uuid.Nil || (p.Subject != "" && (p.Subject != page.Subject || p.Tenant != page.Tenant)) {
		return errors.New("login identity mismatch")
	}
	p.Subject = page.Subject
	p.Tenant = page.Tenant
	if e = os.MkdirAll(dir, 0700); e != nil {
		return e
	}
	info, e := os.Lstat(dir)
	if e != nil || !info.IsDir() || info.Mode().Perm()&0022 != 0 {
		return errors.New("personal directory must be private")
	}
	f, e := os.CreateTemp(dir, ".login-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	e = json.NewEncoder(f).Encode(p)
	if closeErr := f.Close(); e != nil || closeErr != nil {
		return errors.New("cannot save login")
	}
	return os.Rename(f.Name(), path)
}
