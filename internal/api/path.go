package api

import (
	"errors"
	"net/url"
	"strings"
)

// ErrRefused wraps a request the client refused before sending it (an empty
// name in the path). Retrying cannot help, so poll loops stop on it.
var ErrRefused = errors.New("refused")

// PathSegment returns name escaped as exactly one URL path segment, for a
// repo name, section name or workflow id put into an API path. '/', '%', '?',
// '#', spaces and non-ASCII bytes are percent-encoded, so "owner/repo" reaches
// the API as one segment (the API decodes it back). "." and ".." are encoded
// too, so no client, proxy or server treats the name as a dot segment.
func PathSegment(name string) string {
	switch name {
	case ".":
		return "%2E"
	case "..":
		return "%2E%2E"
	}
	return url.PathEscape(name)
}

// emptySegment reports whether the path part of p has an empty segment
// ("/wiki/" or "/wiki//x"), which is what an empty name gives.
func emptySegment(p string) bool {
	if i := strings.IndexByte(p, '?'); i >= 0 {
		p = p[:i]
	}
	return strings.HasSuffix(p, "/") || strings.Contains(p, "//")
}
