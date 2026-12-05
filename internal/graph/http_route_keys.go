package graph

import (
	"crypto/sha256"
	"encoding/hex"
	"path"
	"regexp"
)

var simpleHTTPPath = regexp.MustCompile("^/[A-Za-z0-9._/-]{0,254}$")

// Use the same literal key for a route and a test request. Test URLs and
// request arguments need never be written to the graph.
func routePathKey(value string) string {
	if !simpleHTTPPath.MatchString(value) || path.Clean(value) != value {
		return ""
	}
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}
