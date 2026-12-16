package orcafleet

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/RainLib/open-review-platform/internal/skillset"
)

// An attempt keeps its own file link. Removing a node cache entry cannot
// invalidate an already handed-off ticket. A full cache falls back to a
// private attempt copy, without mutating active or historical evidence.
func publishTicket(dir string, t Ticket) error {
	if len(t.Skills) == 0 {
		return publish(dir, TicketFile, t)
	}
	if !t.Skills.Valid() {
		return errors.New("invalid skill material")
	}
	cache := filepath.Join(filepath.Dir(dir), ".skill-cache")
	if err := os.Mkdir(cache, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if err := privateDirectory(cache); err != nil {
		return err
	}
	t.Skills = append(skillset.Bundle(nil), t.Skills...)
	for i, m := range t.Skills {
		name := "skill-" + m.SHA + ".json"
		entry := filepath.Join(cache, name)
		local := filepath.Join(dir, name)
		if _, err := os.Lstat(entry); errors.Is(err, os.ErrNotExist) {
			entries, e := os.ReadDir(cache)
			if e != nil {
				return e
			}
			if len(entries) >= 128 {
				if e = publish(dir, name, m.Text); e != nil && !errors.Is(e, os.ErrExist) {
					return e
				}
			} else if e = publish(cache, name, m.Text); e != nil && !errors.Is(e, os.ErrExist) {
				return e
			}
		}
		if !exists(dir, name) {
			if err := os.Link(entry, local); err != nil {
				return err
			}
		}
		var stored string
		if err := readJSON(local, 256<<10, &stored); err != nil || stored != m.Text {
			return fmt.Errorf("invalid pinned skill %s", m.Name)
		}
		t.Skills[i].Text = ""
	}
	return publish(dir, TicketFile, t)
}

func hydrateTicket(dir string, t *Ticket) error {
	for i, m := range t.Skills {
		if m.Text != "" {
			continue
		}
		if len(m.SHA) != 64 || !sha.MatchString(m.SHA) {
			return errors.New("invalid skill digest")
		}
		if err := readJSON(filepath.Join(dir, "skill-"+m.SHA+".json"), 256<<10, &t.Skills[i].Text); err != nil {
			return err
		}
	}
	if !t.Skills.Valid() {
		return errors.New("invalid skill digest")
	}
	return nil
}
