package manifest

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
)

// Limits of static.headers, those of Glue for the response headers of a
// router.
const (
	MaxStaticHeaders      = 32
	MaxStaticHeadersBytes = 8 << 10
)

var headerNameRe = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_`|~-]+$")

// reservedHeaders describe one answer, or belong to the connection or the
// platform: Glue refuses them in a router.
var reservedHeaders = map[string]bool{
	"Content-Length": true, "Content-Encoding": true, "Content-Range": true, "Transfer-Encoding": true, "Trailer": true,
	"Etag": true, "Last-Modified": true,
	"Connection": true, "Keep-Alive": true, "Proxy-Authenticate": true, "Proxy-Authorization": true, "Proxy-Connection": true, "Te": true, "Upgrade": true,
	"Set-Cookie": true, "Set-Cookie2": true, "Clear-Site-Data": true,
}

// ValidateHeaders checks the response headers of static. The key of the
// result is the name of the header ("" for the whole map).
func ValidateHeaders(headers map[string]string) map[string]string {
	errs := map[string]string{}
	seen := map[string]string{}
	size := 0
	for _, name := range SortedKeys(headers) {
		value := headers[name]
		size += len(name) + len(value)
		key := http.CanonicalHeaderKey(name)
		switch {
		case !headerNameRe.MatchString(name):
			errs[name] = "invalid header name"
		case reservedHeaders[key] || strings.HasPrefix(key, "X-Hola-") || strings.HasPrefix(key, "X-Glue-") || strings.HasPrefix(key, "X-Holacloud-"):
			errs[name] = "this header can not be set for a static site"
		case seen[key] != "":
			errs[name] = "repeated: it is the same header as " + seen[key]
		case strings.TrimSpace(value) == "":
			errs[name] = "the value is empty (remove the header instead)"
		case strings.IndexFunc(value, func(r rune) bool { return r < ' ' && r != '\t' || r == 0x7f }) >= 0:
			errs[name] = "the value has line breaks or other control characters"
		}
		seen[key] = name
	}
	if len(headers) > MaxStaticHeaders {
		errs[""] = fmt.Sprintf("at most %d headers", MaxStaticHeaders)
	} else if size > MaxStaticHeadersBytes {
		errs[""] = fmt.Sprintf("at most %d bytes in total", MaxStaticHeadersBytes)
	}
	return errs
}
