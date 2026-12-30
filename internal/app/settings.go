package app

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"io/fs"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"rap/internal/tailnet"
	"rap/internal/ui"
)

const maxSaved, maxName = 3, 40

// settings is what RAP remembers. The password is stored encrypted for this Windows user.
type settings struct {
	path string

	ID         string     `json:"id"`
	Secret     []byte     `json:"secret"`
	SharingOff bool       `json:"sharingOff,omitempty"`
	Saved      []ui.Saved `json:"saved,omitempty"` // latest first

	password string
}

func loadSettings(path string) (*settings, error) {
	s := &settings{path: path}
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		if json.Unmarshal(b, s) != nil {
			os.Rename(path, path+".bad")
			*s = settings{path: path}
		}
	}
	if p, err := unprotect(s.Secret); err == nil {
		s.password = string(p)
	}
	s.Saved = slices.DeleteFunc(s.Saved, func(p ui.Saved) bool { return !tailnet.ValidID(p.ID) })
	s.Saved = s.Saved[:min(len(s.Saved), maxSaved)]
	if tailnet.ValidID(s.ID) && s.password != "" {
		return s, nil
	}
	if !tailnet.ValidID(s.ID) {
		s.ID = random("123456789", 1) + random("0123456789", 8)
	}
	if s.password == "" {
		return s, s.newPassword()
	}
	return s, s.save()
}

func random(from string, n int) string {
	b := make([]byte, n)
	for i := range b {
		k, err := rand.Int(rand.Reader, big.NewInt(int64(len(from))))
		if err != nil {
			panic(err) // no random numbers, no security
		}
		b[i] = from[k.Int64()]
	}
	return string(b)
}

func (s *settings) newPassword() error {
	const letters = "abcdefghjkmnpqrstuvwxyz23456789" // without i, l, o, 0, 1: easy to mix up
	p := random(letters, 4) + "-" + random(letters, 4)
	secret, err := protect([]byte(p))
	if err != nil {
		return err
	}
	s.Secret, s.password = secret, p
	return s.save()
}

func (s *settings) save() error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp := s.path + ".tmp" // a crash while writing must not lose the ID
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// remember puts id first. Named PCs stay; the oldest unnamed one makes room. The list is replaced,
// never changed in place, because the window reads it.
func remember(list []ui.Saved, id string) []ui.Saved {
	at := slices.IndexFunc(list, func(p ui.Saved) bool { return p.ID == id })
	pc := ui.Saved{ID: id}
	out := slices.Clone(list)
	if at >= 0 {
		pc = out[at]
		out = slices.Delete(out, at, at+1)
	}
	for i := len(out) - 1; i >= 0 && len(out) >= maxSaved; i-- {
		if out[i].Name == "" {
			out = slices.Delete(out, i, i+1)
		}
	}
	if len(out) >= maxSaved {
		return list
	}
	return append([]ui.Saved{pc}, out...)
}

func rename(list []ui.Saved, id, name string) []ui.Saved {
	out := slices.Clone(list)
	for i := range out {
		if out[i].ID == id {
			r := []rune(strings.TrimSpace(name))
			out[i].Name = string(r[:min(len(r), maxName)])
		}
	}
	return out
}

func forget(list []ui.Saved, id string) []ui.Saved {
	return slices.DeleteFunc(slices.Clone(list), func(p ui.Saved) bool { return p.ID == id })
}
