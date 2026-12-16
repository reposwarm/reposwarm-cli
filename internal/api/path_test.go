package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestPathSegment(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"jonschlinkert/is-odd", "jonschlinkert%2Fis-odd"},
		{"a%2Fb", "a%252Fb"},
		{"a b", "a%20b"},
		{"a?b", "a%3Fb"},
		{"a#b", "a%23b"},
		{".", "%2E"},
		{"..", "%2E%2E"},
		{"...", "..."},
		{"é", "%C3%A9"},
		{"github.com~o~r", "github.com~o~r"},
		{"", ""},
	} {
		got := PathSegment(c.in)
		if got != c.want {
			t.Errorf("PathSegment(%q) = %q, want %q", c.in, got, c.want)
		}
		if back, err := url.PathUnescape(got); err != nil || back != c.in {
			t.Errorf("PathSegment(%q) does not decode back: %q %v", c.in, back, err)
		}
		if strings.Contains(got, "/") {
			t.Errorf("PathSegment(%q) = %q has a /", c.in, got)
		}
	}
}

// The escaped segment goes out as written (Go keeps a valid RawPath), and an
// empty segment is refused before any request.
func TestClientSendsSegmentAndRefusesEmpty(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.URL.EscapedPath())
		_, _ = w.Write([]byte(`{"data":{}}`))
	}))
	defer srv.Close()
	c := New(srv.URL, "t")
	if err := c.Get(context.Background(), "/wiki/"+PathSegment("o/r")+"/"+PathSegment("s"), nil); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "/wiki/o%2Fr/s" {
		t.Errorf("sent %q", got)
	}
	for _, p := range []string{"/wiki/", "/wiki//x", "/repos/?x=1", "/workflows//history"} {
		if err := c.Get(context.Background(), p, nil); err == nil || !strings.Contains(err.Error(), "empty name") {
			t.Errorf("%s: %v", p, err)
		}
	}
	if len(got) != 1 {
		t.Errorf("a refused path was sent: %q", got)
	}
	for _, p := range []string{"/wiki", "/health", "/workflows?pageSize=5&nextPageToken=a%2F%2Fb"} {
		if emptySegment(p) {
			t.Errorf("%s refused", p)
		}
	}
}

func TestRefusalIsErrRefused(t *testing.T) {
	err := New("http://127.0.0.1:1", "t").Get(context.Background(), "/wiki/", nil)
	if !errors.Is(err, ErrRefused) || err.Error() != "refused: empty name in API path /wiki/" {
		t.Errorf("%v", err)
	}
}
