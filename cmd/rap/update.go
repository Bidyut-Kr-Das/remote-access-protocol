package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const releases = "https://github.com/Bidyut-Kr-Das/remote-access-protocol/releases"

// updates looks for a newer release once a day. It only tells: nothing is downloaded or run, so a
// forged answer can at worst show a menu line that opens the project's own page.
type updates struct{ found atomic.Pointer[string] }

func (u *updates) newer() string {
	if v := u.found.Load(); v != nil {
		return *v
	}
	return ""
}

func (u *updates) watch(ctx context.Context) {
	if parseVersion(version) == nil {
		return // not a release build
	}
	for wait := time.Minute; ; wait = 24 * time.Hour {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if v := latest(ctx, "https://api.github.com/repos/Bidyut-Kr-Das/remote-access-protocol/releases/latest"); isNewer(v, version) {
			u.found.Store(&v)
		}
	}
}

func latest(ctx context.Context, url string) string {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("User-Agent", "rap")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return ""
	}
	defer res.Body.Close()
	var r struct {
		Tag string `json:"tag_name"`
	}
	if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&r) != nil {
		return ""
	}
	return r.Tag
}

// parseVersion reads v1.2.3; anything else gives nil.
func parseVersion(s string) []int {
	parts := strings.Split(strings.TrimPrefix(s, "v"), ".")
	if len(parts) != 3 {
		return nil
	}
	var out []int
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return nil
		}
		out = append(out, n)
	}
	return out
}

func isNewer(a, b string) bool {
	x, y := parseVersion(a), parseVersion(b)
	if x == nil || y == nil {
		return false
	}
	for i := range x {
		if x[i] != y[i] {
			return x[i] > y[i]
		}
	}
	return false
}
