package middleware

import (
	"net"
	"net/http"
	"net/url"
	"strings"
)

// LocalOrigins returns middleware that rejects browser requests from other
// websites: requests whose Origin is neither a loopback host nor in allowed.
// Any page can otherwise make its visitor's browser call a server on the
// visitor's machine. The Host header is not trusted, because DNS rebinding
// lets a page choose it. Clients other than browsers send no Origin.
func LocalOrigins(allowed []string) func(http.Handler) http.Handler {
	ok := make(map[string]bool, len(allowed))
	for _, o := range allowed {
		ok[normalizeOrigin(o)] = true
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if o := r.Header.Get("Origin"); o != "" && !loopbackOrigin(o) && !ok[normalizeOrigin(o)] {
				writeAuthError(w, http.StatusForbidden,
					"requests from this web origin are not allowed; add it to ALLOWED_ORIGINS or set API_KEY")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func normalizeOrigin(o string) string {
	return strings.ToLower(strings.TrimRight(strings.TrimSpace(o), "/"))
}

func loopbackOrigin(o string) bool {
	u, err := url.Parse(o)
	if err != nil {
		return false
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
