package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestIsNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{{"v3.0.1", "v3.0.0", true}, {"v3.10.0", "v3.9.9", true}, {"v3.0.0", "v3.0.0", false}, {"v2.9.9", "v3.0.0", false},
		{"v3.1.0-rc1", "v3.0.0", false}, {"", "v3.0.0", false}, {"v9.9.9", "dev", false}} {
		if isNewer(c.a, c.b) != c.want {
			t.Errorf("isNewer(%q, %q) = %v", c.a, c.b, !c.want)
		}
	}
}

func TestLatest(t *testing.T) {
	body := `{"tag_name":"v3.2.1"}`
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(body)) }))
	defer s.Close()
	if v := latest(context.Background(), s.URL); v != "v3.2.1" {
		t.Errorf("got %q", v)
	}
	body = "not json"
	if v := latest(context.Background(), s.URL); v != "" {
		t.Errorf("got %q", v)
	}
}

func TestLogStaysSmall(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rap.log")
	l, err := openLog(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.file.Close()
	other, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0) // a viewer process
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	line := append(bytes.Repeat([]byte("x"), 1<<16), '\n')
	for range 3 * maxLog / len(line) {
		if _, err := l.Write(line); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{path, path + ".1"} {
		if st, err := os.Stat(p); err != nil || st.Size() > maxLog+int64(2*len(line)) || st.Size() == 0 {
			t.Errorf("%s: %v %v", p, st, err)
		}
	}
}
